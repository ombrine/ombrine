package profile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	filePerm = 0o600
	dirPerm  = 0o700
	// maxStateFile bounds a JSON state file read back from disk.
	maxStateFile = 64 << 20
)

// writeFileAtomic writes data to path via a temporary file in the same
// directory, fsync and rename, so readers see either the old or the new
// contents, never a partial file.
func writeFileAtomic(path string, data []byte) error {
	return writeFileAtomicOpt(path, data, true)
}

// writeFileAtomicOpt is writeFileAtomic; without sync it skips both
// fsyncs (the rename stays atomic, but the new contents may be lost in a
// crash: for data that can be fetched again, such as cache entries).
func writeFileAtomicOpt(path string, data []byte, sync bool) error {
	if err := writeFileAtomicFile(path, data, sync); err != nil {
		return err
	}
	if sync {
		syncDir(filepath.Dir(path))
	}
	return nil
}

// writeFileAtomicNoDirSync writes data atomically with a file fsync before
// rename, leaving the directory fsync to the caller (for batching many files
// in one directory with a single syncDir call).
func writeFileAtomicNoDirSync(path string, data []byte) error {
	return writeFileAtomicFile(path, data, true)
}

func writeFileAtomicFile(path string, data []byte, sync bool) error {
	dir := filepath.Dir(path)
	var rnd [8]byte
	rand.Read(rnd[:])
	tmp := filepath.Join(dir, "."+filepath.Base(path)+".tmp-"+hex.EncodeToString(rnd[:]))
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil && sync {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, path)
	}
	if err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync() // best effort: persist the rename(s)
		d.Close()
	}
}

// readFileLimited reads a state file, refusing files larger than limit.
// A missing file yields (nil, nil).
func readFileLimited(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, &os.PathError{Op: "read", Path: path, Err: errTooLarge}
	}
	return b, nil
}

// readState reads the state file of a store that saves over it. data
// nil with save true: no file (the store starts empty). A file too large
// to load is set aside (keepAside); on any other read error it is left
// as it is and save is false: the store must not write it in this run
// (its in-memory state was never loaded).
func readState(path string, limit int64) (data []byte, save bool) {
	b, err := readFileLimited(path, limit)
	if err == nil {
		return b, true
	}
	if errors.Is(err, errTooLarge) {
		return nil, keepAside(path, nil, "too large")
	}
	Logf("%s could not be read (%v): it will not be written in this run", path, err)
	return nil, false
}

// saverIf returns a saver for save, or nil (a no-op saver: mark, flush
// and close do nothing) when the state may not be written.
func saverIf(ok bool, delay time.Duration, save func() error) *saver {
	if !ok {
		return nil
	}
	return newSaver(delay, save)
}

// errTooLarge: a state file is larger than its reader accepts.
var errTooLarge = errors.New("profile: state file too large")

// Logf reports profile problems that must not pass silently: a state
// file that could not be loaded and was set aside, or a store that will
// not be saved in this run. The default writes to standard error.
var Logf = func(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "profile: "+format+"\n", args...)
}

// maxAside is how many set-aside copies of one state file are kept.
const maxAside = 3

// asideSuffix marks a copy of a state file that could not be loaded
// (path + asideSuffix + UTC time).
const asideSuffix = ".corrupt-"

// keepAside preserves a state file that could not be loaded before the
// store that owns it starts empty and saves over it: data (what was read)
// is written to path.corrupt-<time>, or, with data nil (unreadable or too
// large), the file is renamed there. The newest maxAside copies are
// kept. ok is false when nothing could be preserved: the caller must then
// never write path in this run (the data stays on disk as it was).
func keepAside(path string, data []byte, why string) bool {
	dst := path + asideSuffix + time.Now().UTC().Format("20060102T150405.000000000")
	var err error
	if data != nil {
		err = writeFileAtomic(dst, data)
	} else {
		err = os.Rename(path, dst)
	}
	if err != nil {
		Logf("%s could not be loaded (%s) nor set aside (%v): it will not be written in this run", path, why, err)
		return false
	}
	Logf("%s could not be loaded (%s); kept as %s", path, why, filepath.Base(dst))
	pruneAside(path)
	return true
}

// pruneAside removes all but the newest maxAside set-aside copies of
// path (the names sort by time).
func pruneAside(path string) {
	dir, base := filepath.Split(path)
	ents, err := os.ReadDir(filepath.Clean(dir))
	if err != nil {
		return
	}
	var copies []string
	for i, e := range ents {
		if i >= maxStorageFiles {
			break
		}
		if strings.HasPrefix(e.Name(), base+asideSuffix) && e.Type().IsRegular() {
			copies = append(copies, e.Name())
		}
	}
	sort.Strings(copies)
	for len(copies) > maxAside {
		os.Remove(filepath.Join(dir, copies[0]))
		copies = copies[1:]
	}
}

// removeAside removes every set-aside copy in dir (clearing all site
// data: the copies hold site data too).
func removeAside(dir string) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for i, e := range ents {
		if i >= maxStorageFiles {
			break
		}
		if strings.Contains(e.Name(), asideSuffix) && e.Type().IsRegular() {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// ensureDir creates dir (and parents) with 0700 permissions and tightens
// an existing directory to 0700.
func ensureDir(dir string) error {
	if err := os.MkdirAll(dir, dirPerm); err != nil {
		return err
	}
	return os.Chmod(dir, dirPerm)
}

// saver debounces writes of one piece of state: mark schedules a save
// after delay; flush saves immediately if anything is pending. The save
// function takes its own snapshot, so marks are cheap.
type saver struct {
	delay time.Duration
	save  func() error

	mu      sync.Mutex
	pending bool
	timer   *time.Timer
	closed  bool
	saveMu  sync.Mutex // serializes save calls
}

func newSaver(delay time.Duration, save func() error) *saver {
	return &saver{delay: delay, save: save}
}

func (s *saver) mark() {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.pending = true
	if s.timer == nil {
		s.timer = time.AfterFunc(s.delay, func() { s.flush() })
	}
}

func (s *saver) flush() error {
	if s == nil {
		return nil
	}
	// saveMu first: a flush waits for a save already running (it may
	// have taken the pending state), and close cannot slip in between
	// the check below and the save
	s.saveMu.Lock()
	defer s.saveMu.Unlock()
	s.mu.Lock()
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	if !s.pending || s.closed {
		s.mu.Unlock()
		return nil
	}
	s.pending = false
	s.mu.Unlock()
	err := s.save()
	if err != nil {
		// keep the state dirty: a later flush or close retries
		s.mu.Lock()
		if !s.closed {
			s.pending = true
		}
		s.mu.Unlock()
	}
	return err
}

// close flushes, stops accepting marks and waits for an in-flight save
// (e.g. from a timer) to finish, so nothing is written afterwards.
func (s *saver) close() error {
	if s == nil {
		return nil
	}
	s.saveMu.Lock() // also waits for a save already running
	defer s.saveMu.Unlock()
	s.mu.Lock()
	s.closed = true
	pending := s.pending
	s.pending = false
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.mu.Unlock()
	if pending {
		return s.save()
	}
	return nil
}

// renameNeedsClose: Windows does not rename over (or away) a file that
// is open, so a journal kept open is closed for its rewrite.
const renameNeedsClose = runtime.GOOS == "windows"
