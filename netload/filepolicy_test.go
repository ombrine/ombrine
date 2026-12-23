package netload

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"browser/internal/appdirs"
)

func fileReq(t *testing.T, path string) *url.URL {
	t.Helper()
	u, err := url.Parse(FilePathToURL(path))
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// fetch()/XHR (DestEmpty) of file: URLs fail from file: documents; their
// subresources and frames load (cross-origin: the engine taints them).
func TestFileFetchFromFileDocument(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "secret.txt"), []byte("SECRET"), 0o600)
	os.WriteFile(filepath.Join(dir, "a.html"), []byte("<p>"), 0o600)
	doc := fileReq(t, filepath.Join(dir, "a.html"))
	target := FilePathToURL(filepath.Join(dir, "secret.txt"))
	l := &Loader{}
	if _, err := get(t, l, target, func(r *Request) { r.Initiator = doc; r.Dest = DestEmpty }); !errors.Is(err, ErrFileNotAllowed) {
		t.Errorf("file: fetch from file: document: err = %v", err)
	}
	for _, d := range []Destination{DestImage, DestScript, DestStyle, DestIframe, DestFont} {
		resp, err := get(t, l, target, func(r *Request) { r.Initiator = doc; r.Dest = d })
		if err != nil || string(resp.Body) != "SECRET" {
			t.Errorf("file: %v from file: document: %v", d, err)
		}
	}
	for _, ini := range []string{"http://evil.example/", "https://evil.example/", "data:text/html,x", "about:blank"} {
		for _, d := range []Destination{DestEmpty, DestImage, DestIframe} {
			if _, err := get(t, l, target, func(r *Request) { r.Initiator = mustURL(t, ini); r.Dest = d }); !errors.Is(err, ErrFileNotAllowed) {
				t.Errorf("file: %v from %s: err = %v", d, ini, err)
			}
		}
	}
	if _, err := get(t, l, target); err != nil {
		t.Errorf("browser-initiated file: load: %v", err)
	}
}

// Pages never reach the profile directory or /proc, /sys, /dev through
// file: URLs, whatever the path trick.
func TestFileProtectedPaths(t *testing.T) {
	dir := t.TempDir()
	prof := filepath.Join(dir, "profile")
	os.MkdirAll(filepath.Join(prof, "sub"), 0o700)
	os.WriteFile(filepath.Join(prof, "cookies.json"), []byte("COOKIES"), 0o600)
	os.WriteFile(filepath.Join(dir, "ok.png"), []byte("PNG"), 0o600)
	os.MkdirAll(filepath.Join(dir, "x"), 0o700)
	doc := fileReq(t, filepath.Join(dir, "a.html"))
	l := &Loader{ProtectedPaths: []string{prof}}
	page := func(r *Request) { r.Initiator = doc; r.Dest = DestImage }

	symlinks := runtime.GOOS != "windows"
	if symlinks {
		os.Symlink(prof, filepath.Join(dir, "plink"))                                // dir link
		os.Symlink(filepath.Join(prof, "cookies.json"), filepath.Join(dir, "c.png")) // file link
		os.Symlink(filepath.Join(dir, "plink"), filepath.Join(dir, "chain"))         // link to a link
		os.Symlink("../profile/cookies.json", filepath.Join(dir, "x", "rel.png"))    // relative link
	}
	denied := []string{
		filepath.Join(prof, "cookies.json"),
		prof,
		filepath.Join(prof, "sub"),
	}
	if symlinks {
		denied = append(denied,
			filepath.Join(dir, "plink", "cookies.json"),
			filepath.Join(dir, "plink"),
			filepath.Join(dir, "c.png"),
			filepath.Join(dir, "chain", "cookies.json"),
			filepath.Join(dir, "x", "rel.png"),
		)
	}
	for _, p := range denied {
		if _, err := get(t, l, FilePathToURL(p), page); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("%s: err = %v, want ErrProtectedPath", p, err)
		}
	}
	// ".." in the URL path (net/url keeps it when built by hand).
	dotdot := &url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, "x")) + "/../profile/cookies.json"}
	if _, err := l.Fetch(t.Context(), Request{URL: dotdot, Initiator: doc, Dest: DestImage}); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("dot-dot path: err = %v", err)
	}
	if runtime.GOOS == "linux" {
		for _, p := range []string{"/proc/self/environ", "/proc/self/cmdline", "/proc/self/root" + filepath.Join(prof, "cookies.json"),
			"/proc/self/cwd/x", "/sys/kernel/hostname", "/dev/null", "/proc", "/dev/"} {
			if _, err := get(t, l, "file://"+p, page); !errors.Is(err, ErrProtectedPath) {
				t.Errorf("%s: err = %v, want ErrProtectedPath", p, err)
			}
		}
	}
	// Allowed neighbours, and the parent's directory listing.
	if resp, err := get(t, l, FilePathToURL(filepath.Join(dir, "ok.png")), page); err != nil || string(resp.Body) != "PNG" {
		t.Errorf("ok.png: %v", err)
	}
	if _, err := get(t, l, FilePathToURL(dir)+"/", func(r *Request) { r.Initiator = doc; r.Dest = DestIframe }); err != nil {
		t.Errorf("directory listing: %v", err)
	}
	// The user may still open any file themselves (browser-initiated).
	if resp, err := get(t, l, FilePathToURL(filepath.Join(prof, "cookies.json"))); err != nil || string(resp.Body) != "COOKIES" {
		t.Errorf("typed file: URL: %v", err)
	}
}

// The default profile location is protected even when the loader was
// not configured with the profile.
func TestFileDefaultProfileProtected(t *testing.T) {
	data := t.TempDir()
	t.Setenv("XDG_DATA_HOME", data)
	p := filepath.Join(data, "browser-go", "profile", "cookies.json")
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte("COOKIES"), 0o600)
	doc := fileReq(t, filepath.Join(data, "a.html"))
	if _, err := get(t, &Loader{}, FilePathToURL(p), func(r *Request) { r.Initiator = doc; r.Dest = DestImage }); !errors.Is(err, ErrProtectedPath) {
		t.Errorf("default profile: err = %v", err)
	}
}

// The OS's default profile and disk cache folders (internal/appdirs:
// ~/Library on macOS, %LOCALAPPDATA% on Windows, XDG elsewhere) are
// protected too.
func TestFileNativeProfileAndCacheProtected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "AppData", "Local"))
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	pd, err1 := appdirs.ProfileDir()
	cd, err2 := appdirs.CacheDir()
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	doc := fileReq(t, filepath.Join(home, "a.html"))
	for _, d := range []string{pd, cd, filepath.Join(home, ".local", "share", "browser-go", "profile")} {
		p := filepath.Join(d, "x.json")
		os.MkdirAll(d, 0o700)
		os.WriteFile(p, []byte("SECRET"), 0o600)
		if _, err := get(t, &Loader{}, FilePathToURL(p), func(r *Request) { r.Initiator = doc; r.Dest = DestImage }); !errors.Is(err, ErrProtectedPath) {
			t.Errorf("%s: err = %v", p, err)
		}
	}
}

// A file or directory swapped for a symlink between the check and the
// open is detected: openResolved never follows a symlink (the old
// post-open os.Stat(real) followed the swapped link too and compared the
// protected file with itself).
func TestFileProtectedSwap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	dir := t.TempDir()
	prof := filepath.Join(dir, "profile")
	os.MkdirAll(filepath.Join(prof, "sub"), 0o700)
	secret := filepath.Join(prof, "sub", "a")
	os.WriteFile(secret, []byte("SECRET"), 0o600)
	os.MkdirAll(filepath.Join(dir, "sub"), 0o700)
	a := filepath.Join(dir, "sub", "a")
	os.WriteFile(a, []byte("A"), 0o600)
	l := &Loader{ProtectedPaths: []string{prof}}
	real, err := l.checkProtectedPath(a, l.protectedRoots())
	if err != nil || real == "" {
		t.Fatalf("check: %q %v", real, err)
	}
	f, err := openResolved(real, os.O_RDONLY)
	if err != nil {
		t.Fatalf("unswapped open: %v", err)
	}
	f.Close()
	// the file itself becomes a symlink to the protected file
	os.Rename(a, a+".old")
	if err := os.Symlink(secret, a); err != nil {
		t.Skip(err)
	}
	if f, err := openResolved(real, os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		if f != nil {
			f.Close()
		}
		t.Errorf("swapped file accepted: %v", err)
	}
	// a parent directory becomes a symlink to the protected directory
	os.Rename(a+".old", a) // replaces the symlink
	sub := filepath.Join(dir, "sub")
	os.Rename(sub, sub+".old")
	os.Symlink(filepath.Join(prof, "sub"), sub)
	if f, err := openResolved(real, os.O_RDONLY); !errors.Is(err, ErrProtectedPath) {
		if f != nil {
			f.Close()
		}
		t.Errorf("swapped directory accepted: %v", err)
	}
	// a path that did not exist when checked is not opened
	if _, err := get(t, l, FilePathToURL(filepath.Join(dir, "missing")), func(r *Request) {
		r.Initiator = fileReq(t, filepath.Join(dir, "x.html"))
		r.Dest = DestImage
	}); err == nil {
		t.Error("missing file loaded")
	}
}
