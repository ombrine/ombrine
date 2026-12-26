// Package appdirs computes the browser's default directories on each OS:
// the profile (cookies, history, bookmarks, site storage, settings), the
// HTTP disk cache, the profile locations of older versions (migrated by
// package profile) and the roots that page file: loads may never reach
// (package netload).
//
//	           profile                                       disk cache
//	Linux/BSD  $XDG_DATA_HOME/ombrine/profile                $XDG_CACHE_HOME/ombrine/cache
//	           (~/.local/share/ombrine/profile)              (~/.cache/ombrine/cache)
//	macOS      ~/Library/Application Support/Ombrine/profile
//	                                                         ~/Library/Caches/Ombrine/cache
//	Windows    %LOCALAPPDATA%\Ombrine\User Data             %LOCALAPPDATA%\Ombrine\Cache
//	Android    <filesDir>/ombrine/profile                    <cacheDir>/ombrine/cache
//
// Android (under the Java shell: internal/androidenv) uses the app's
// private files and cache directories (Context.getFilesDir/getCacheDir),
// so the system can clear the disk cache when storage runs low.
//
// Windows uses the local (not roaming) application data folder, as
// Chrome does, because of the cache and site storage sizes.
//
// Older versions were named browser-go (brand.LegacyName) and used the
// same folders under that name; before that, they used the Linux layout
// on every OS ($XDG_DATA_HOME or ~/.local/share) and kept the disk cache
// inside the profile. LegacyProfileDirs lists those locations.
package appdirs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"

	"browser/internal/androidenv"
	"browser/internal/brand"
	"browser/internal/iosenv"
)

// Name is the browser's directory name on Linux and BSDs (lowercase, as
// is usual there); macOS and Windows use brand.Name ("Ombrine").
const Name = brand.ID

// LegacyName is the directory name of versions released before the
// rename, on every OS.
const LegacyName = brand.LegacyName

// env is what the paths depend on (injected by tests).
type env struct {
	goos   string
	getenv func(string) string
	home   string // "" if unknown
	// androidFiles and androidCache are the app's private directories
	// under the Android shell ("" elsewhere).
	androidFiles, androidCache string
	// iosData and iosCache are the app's directories passed to
	// OmbrineStart on iOS ("" elsewhere).
	iosData, iosCache string
}

func osEnv() env {
	h, _ := os.UserHomeDir()
	e := env{goos: runtime.GOOS, getenv: os.Getenv, home: h}
	if androidenv.Active() {
		e.androidFiles, e.androidCache = androidenv.FilesDir(), androidenv.CacheDir()
	}
	if iosenv.Active() {
		e.iosData, e.iosCache = iosenv.DataDir(), iosenv.CacheDir()
	}
	return e
}

var errNoHome = errors.New("appdirs: no home directory")

// absEnv returns the environment variable k if it is an absolute path.
func (e env) absEnv(k string) string {
	if v := e.getenv(k); v != "" && filepath.IsAbs(v) {
		return v
	}
	return ""
}

func (e env) homeJoin(elem ...string) (string, error) {
	if e.home == "" || !filepath.IsAbs(e.home) { // (a relative $HOME: unknown, like a relative XDG_*)
		return "", errNoHome
	}
	return filepath.Join(append([]string{e.home}, elem...)...), nil
}

// windowsLocal returns %LOCALAPPDATA% (what SHGetKnownFolderPath(
// FOLDERID_LocalAppData) returns; set by Windows for every session).
func (e env) windowsLocal() (string, error) {
	if v := e.absEnv("LOCALAPPDATA"); v != "" {
		return v, nil
	}
	if v := e.absEnv("USERPROFILE"); v != "" {
		return filepath.Join(v, "AppData", "Local"), nil
	}
	return e.homeJoin("AppData", "Local")
}

func (e env) nativeLayout() bool {
	switch e.goos {
	case "darwin", "ios", "windows":
		return true
	}
	return false
}

// name is the current directory name on this OS.
func (e env) name() string {
	if e.nativeLayout() {
		return brand.Name
	}
	return Name
}

// dataRoot is the browser's data folder (the profile's parent) named n.
func (e env) dataRoot(n string) (string, error) {
	if e.androidFiles != "" {
		return filepath.Join(e.androidFiles, n), nil
	}
	if e.iosData != "" && n == e.name() {
		return e.iosData, nil
	}
	switch e.goos {
	case "darwin", "ios":
		return e.homeJoin("Library", "Application Support", n)
	case "windows":
		l, err := e.windowsLocal()
		return filepath.Join(l, n), err
	}
	return e.xdgDataRoot(n)
}

// xdgDataRoot is $XDG_DATA_HOME/n (~/.local/share/n).
func (e env) xdgDataRoot(n string) (string, error) {
	if x := e.absEnv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, n), nil
	}
	return e.homeJoin(".local", "share", n)
}

// cacheRoot is the browser's cache folder named n.
func (e env) cacheRoot(n string) (string, error) {
	if e.androidCache != "" {
		return filepath.Join(e.androidCache, n), nil
	}
	if e.iosCache != "" && n == e.name() {
		return e.iosCache, nil
	}
	switch e.goos {
	case "darwin", "ios":
		return e.homeJoin("Library", "Caches", n)
	case "windows":
		l, err := e.windowsLocal()
		return filepath.Join(l, n), err
	}
	if x := e.absEnv("XDG_CACHE_HOME"); x != "" {
		return filepath.Join(x, n), nil
	}
	return e.homeJoin(".cache", n)
}

func (e env) profileIn(r string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if e.goos == "windows" {
		return filepath.Join(r, "User Data"), nil
	}
	return filepath.Join(r, "profile"), nil
}

func (e env) cacheIn(r string, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if e.goos == "windows" {
		return filepath.Join(r, "Cache"), nil
	}
	return filepath.Join(r, "cache"), nil
}

func (e env) profileDir() (string, error) { return e.profileIn(e.dataRoot(e.name())) }

func (e env) cacheDir() (string, error) { return e.cacheIn(e.cacheRoot(e.name())) }

// legacyProfileDirs returns where older versions kept the default
// profile, most recent first: the OS folder under the previous name, then
// (macOS and Windows) the Linux layout under the previous name.
func (e env) legacyProfileDirs() []string {
	var out []string
	if p, err := e.profileIn(e.dataRoot(LegacyName)); err == nil {
		out = append(out, p)
	}
	if e.nativeLayout() {
		if r, err := e.xdgDataRoot(LegacyName); err == nil {
			out = append(out, filepath.Join(r, "profile"))
		}
	}
	return out
}

// legacyCacheDir returns the default profile's disk cache directory under
// the previous name ("" if unknown).
func (e env) legacyCacheDir() string {
	c, err := e.cacheIn(e.cacheRoot(LegacyName))
	if err != nil {
		return ""
	}
	return c
}

func (e env) protectedRoots() []string {
	var out []string
	add := func(p string, err error) {
		if err != nil || p == "" {
			return
		}
		for _, q := range out {
			if q == p {
				return
			}
		}
		out = append(out, p)
	}
	add(e.dataRoot(e.name()))
	add(e.cacheRoot(e.name()))
	if !e.nativeLayout() {
		add(e.homeJoin(".local", "share", Name)) // ($XDG_DATA_HOME changed later)
	}
	// the locations of older versions, which may still hold a profile
	add(e.dataRoot(LegacyName))
	add(e.cacheRoot(LegacyName))
	add(e.xdgDataRoot(LegacyName))
	add(e.homeJoin(".local", "share", LegacyName))
	// Android: the whole cache directory (the shell's socket, TMPDIR)
	// and the Java shell's own data next to the files directory
	if e.androidCache != "" {
		add(e.androidCache, nil)
	}
	if e.androidFiles != "" {
		app := filepath.Dir(e.androidFiles)
		for _, d := range []string{"shared_prefs", "databases", "no_backup", "code_cache"} {
			add(filepath.Join(app, d), nil)
		}
	}
	if e.iosData != "" {
		add(e.iosData, nil)
	}
	if e.iosCache != "" {
		add(e.iosCache, nil)
	}
	return out
}

// ProfileDir returns the default profile directory (absolute; it may not
// exist yet).
func ProfileDir() (string, error) { return osEnv().profileDir() }

// CacheDir returns the default profile's disk cache directory (absolute;
// it may not exist yet).
func CacheDir() (string, error) { return osEnv().cacheDir() }

// LegacyProfileDirs returns where older versions kept the default profile
// (absolute, most recent first; none of them is ProfileDir). Package
// profile moves the first one holding a profile to ProfileDir.
func LegacyProfileDirs() []string { return osEnv().legacyProfileDirs() }

// LegacyCacheDir returns where older versions kept the default profile's
// disk cache ("" if unknown).
func LegacyCacheDir() string { return osEnv().legacyCacheDir() }

// ProtectedRoots returns the folders holding the browser's own data on
// this OS (current and older default locations, including the cache).
func ProtectedRoots() []string { return osEnv().protectedRoots() }
