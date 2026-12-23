package profile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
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
	if !sync {
		return nil
	}
	if d, err := os.Open(dir); err == nil {
		d.Sync() // best effort: persist the rename
		d.Close()
	}
	return nil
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
		return nil, errors.New("profile: state file too large: " + path)
	}
	return b, nil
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
