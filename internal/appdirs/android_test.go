package appdirs

import (
	"path/filepath"
	"slices"
	"testing"
)

// Under the Android shell the profile goes to the app's files directory
// and the disk cache to its cache directory, whatever HOME and XDG_*
// say; the cache directory (socket, TMPDIR) and the shell's own data
// are protected.
func TestAndroidDirs(t *testing.T) {
	const files, cache = "/data/user/0/org.ombrine.browser/files", "/data/user/0/org.ombrine.browser/cache"
	for _, goos := range []string{"android", "linux"} { // the x86_64 build is GOOS=linux
		e := testEnv(goos, "/data/local/tmp", map[string]string{"XDG_DATA_HOME": "/x/data"})
		e.androidFiles, e.androidCache = files, cache
		if p, err := e.profileDir(); err != nil || p != filepath.Join(files, Name, "profile") {
			t.Errorf("%s profile = %q %v", goos, p, err)
		}
		if c, err := e.cacheDir(); err != nil || c != filepath.Join(cache, Name, "cache") {
			t.Errorf("%s cache = %q %v", goos, c, err)
		}
		pr := e.protectedRoots()
		for _, want := range []string{filepath.Join(files, Name), cache, "/data/user/0/org.ombrine.browser/shared_prefs"} {
			if !slices.Contains(pr, want) {
				t.Errorf("%s: %s not protected: %v", goos, want, pr)
			}
		}
	}
	// no shell directories: the desktop layout
	e := testEnv("linux", "/home/u", nil)
	if p, _ := e.profileDir(); p != filepath.Join("/home/u", ".local", "share", Name, "profile") {
		t.Errorf("linux profile = %q", p)
	}
}
