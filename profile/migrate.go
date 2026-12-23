package profile

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"browser/internal/appdirs"
)

// Migration of the default profile from where older versions kept it.
//
// Older versions used ~/.local/share/browser-go/profile (or
// $XDG_DATA_HOME/browser-go/profile) on every OS, with the disk cache
// inside the profile. On macOS and Windows the default profile now lives
// in the OS's application data folder (DefaultDir) and on every OS the
// default profile's disk cache in the OS's cache folder
// (DefaultCacheDir). Open moves the old data once:
//
//   - the profile, when the new profile directory does not exist yet and
//     the old one is a real directory (not a symlink) holding profile
//     files: with the old profile locked (an older version still running
//     makes Open fail with ErrLocked), it is renamed into place; if that
//     fails (another volume) it is copied to a temporary sibling that is
//     then renamed into place, leaving the old directory as it was. If
//     neither works the old directory stays the profile, so no data is
//     ever lost or split;
//   - the disk cache directory of the default profile (Dir/cache), when
//     the new cache directory does not exist yet: renamed, else left
//     where it is (it is disposable).

// profileMarkers are files and directories only a profile has.
var profileMarkers = []string{"cookies.json", "history.jsonl", "bookmarks.json", prefsFileName,
	"session.json", "hsts.json", "localstorage", "storage"}

func looksLikeProfile(dir string) bool {
	if fi, err := os.Lstat(dir); err != nil || !fi.IsDir() {
		return false // a symlink is never followed (as migrateLegacy)
	}
	for _, m := range profileMarkers {
		if _, err := os.Lstat(filepath.Join(dir, m)); err == nil {
			return true
		}
	}
	return false
}

// defaultDirForRead returns the default profile directory for reading
// without opening it: the old location while the profile there has not
// been migrated yet ("" if there is no home directory).
func defaultDirForRead() string {
	d, err := DefaultDir()
	if err != nil {
		return ""
	}
	if _, err := os.Lstat(d); errors.Is(err, fs.ErrNotExist) {
		if old := appdirs.LegacyProfileDir(); old != "" && looksLikeProfile(old) {
			return old
		}
	}
	return d
}

// migrateLegacy moves the profile at oldDir to newDir if newDir does not
// exist yet. It returns the directory to use as the profile (newDir, or
// oldDir if it could not be moved) and, when the lock taken on the old
// profile is still held and now belongs to that directory, its file.
func migrateLegacy(newDir, oldDir string) (dir string, held *os.File, err error) {
	if oldDir == "" || filepath.Clean(oldDir) == filepath.Clean(newDir) {
		return newDir, nil, nil
	}
	if _, err := os.Lstat(newDir); !errors.Is(err, fs.ErrNotExist) {
		return newDir, nil, nil // exists (or cannot tell): nothing to do
	}
	fi, err := os.Lstat(oldDir)
	if err != nil || !fi.IsDir() || !looksLikeProfile(oldDir) {
		return newDir, nil, nil
	}
	lf, err := lockDir(oldDir)
	if errors.Is(err, ErrLocked) {
		return "", nil, err // an older version is using it
	}
	if err != nil {
		return oldDir, nil, nil // let Open report why the old profile is unusable
	}
	if err := ensureDir(filepath.Dir(newDir)); err != nil {
		lf.Close()
		return oldDir, nil, nil
	}
	if !lockSurvivesRename {
		// the open lock file would keep the directory from being renamed
		lf.Close()
		lf = nil
	}
	if renameProfile(oldDir, newDir) == nil {
		return newDir, lf, nil // the lock file moved along
	}
	tmp := newDir + ".migrating"
	if fi, err := os.Lstat(tmp); err == nil && fi.IsDir() {
		os.RemoveAll(tmp) // left by an interrupted copy
	}
	if err := copyProfile(oldDir, tmp); err != nil || os.Rename(tmp, newDir) != nil {
		os.RemoveAll(tmp)
		return oldDir, lf, nil
	}
	if lf != nil {
		lf.Close()
	}
	return newDir, nil, nil
}

// renameProfile is os.Rename (tests make it fail as across volumes).
var renameProfile = os.Rename

// Limits of copyProfile (a profile is far smaller).
const (
	copyMaxDepth   = 32
	copyMaxEntries = 1 << 20
)

// copyProfile copies the profile at src into the new directory dst:
// regular files and directories only (no symlinks or devices), without
// the lock file and the disk cache.
func copyProfile(src, dst string) error {
	type job struct {
		src, dst string
		depth    int
	}
	if err := os.Mkdir(dst, dirPerm); err != nil {
		return err
	}
	stack := []job{{src, dst, 0}}
	entries := 0
	for len(stack) > 0 {
		j := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		des, err := os.ReadDir(j.src)
		if err != nil {
			return err
		}
		for _, de := range des {
			if entries++; entries > copyMaxEntries {
				return errors.New("profile: too many files to copy")
			}
			name := de.Name()
			if j.depth == 0 && (name == "lock" || name == "cache") {
				continue
			}
			s, d := filepath.Join(j.src, name), filepath.Join(j.dst, name)
			switch t := de.Type(); {
			case t.IsDir():
				if j.depth+1 > copyMaxDepth {
					return errors.New("profile: directories nested too deeply to copy")
				}
				if err := os.Mkdir(d, dirPerm); err != nil {
					return err
				}
				stack = append(stack, job{s, d, j.depth + 1})
			case t.IsRegular():
				if err := copyFile(s, d); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if fi, err := in.Stat(); err != nil || !fi.Mode().IsRegular() {
		return errors.New("profile: not a regular file: " + src) // changed since ReadDir
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, filePerm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// migrateCache moves the disk cache of the default profile at dir from
// dir/cache to cacheDir if cacheDir does not exist yet (call with the
// profile locked).
func migrateCache(dir, cacheDir string) {
	old := filepath.Join(dir, "cache")
	if filepath.Clean(old) == filepath.Clean(cacheDir) {
		return
	}
	if fi, err := os.Lstat(old); err != nil || !fi.IsDir() {
		return
	}
	if _, err := os.Lstat(cacheDir); !errors.Is(err, fs.ErrNotExist) {
		return
	}
	if ensureDir(filepath.Dir(cacheDir)) != nil {
		return
	}
	_ = os.Rename(old, cacheDir) // else it stays (another volume): a cache is disposable
}
