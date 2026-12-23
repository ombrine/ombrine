// Package appdirs computes the browser's default directories on each OS:
// the profile (cookies, history, bookmarks, site storage, settings), the
// HTTP disk cache, the profile location of older versions (migrated by
// package profile) and the roots that page file: loads may never reach
// (package netload).
//
//	           profile                                       disk cache
//	Linux/BSD  $XDG_DATA_HOME/browser-go/profile             $XDG_CACHE_HOME/browser-go/cache
//	           (~/.local/share/browser-go/profile)           (~/.cache/browser-go/cache)
//	macOS      ~/Library/Application Support/browser-go/profile
//	                                                         ~/Library/Caches/browser-go/cache
//	Windows    %LOCALAPPDATA%\browser-go\User Data          %LOCALAPPDATA%\browser-go\Cache
//
// Windows uses the local (not roaming) application data folder, as
// Chrome does, because of the cache and site storage sizes. Older
// versions used the Linux layout on every OS ($XDG_DATA_HOME or
// ~/.local/share), and kept the disk cache inside the profile.
package appdirs

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// Name is the browser's directory name.
const Name = "browser-go"

// env is what the paths depend on (injected by tests).
type env struct {
	goos   string
	getenv func(string) string
	home   string // "" if unknown
}

func osEnv() env {
	h, _ := os.UserHomeDir()
	return env{goos: runtime.GOOS, getenv: os.Getenv, home: h}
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

// dataRoot is the browser's data folder (the profile's parent).
func (e env) dataRoot() (string, error) {
	switch e.goos {
	case "darwin", "ios":
		return e.homeJoin("Library", "Application Support", Name)
	case "windows":
		l, err := e.windowsLocal()
		return filepath.Join(l, Name), err
	}
	return e.xdgDataRoot()
}

// xdgDataRoot is $XDG_DATA_HOME/browser-go (~/.local/share/browser-go).
func (e env) xdgDataRoot() (string, error) {
	if x := e.absEnv("XDG_DATA_HOME"); x != "" {
		return filepath.Join(x, Name), nil
	}
	return e.homeJoin(".local", "share", Name)
}

// cacheRoot is the browser's cache folder.
func (e env) cacheRoot() (string, error) {
	switch e.goos {
	case "darwin", "ios":
		return e.homeJoin("Library", "Caches", Name)
	case "windows":
		l, err := e.windowsLocal()
		return filepath.Join(l, Name), err
	}
	if x := e.absEnv("XDG_CACHE_HOME"); x != "" {
		return filepath.Join(x, Name), nil
	}
	return e.homeJoin(".cache", Name)
}

func (e env) profileDir() (string, error) {
	r, err := e.dataRoot()
	if err != nil {
		return "", err
	}
	if e.goos == "windows" {
		return filepath.Join(r, "User Data"), nil
	}
	return filepath.Join(r, "profile"), nil
}

func (e env) cacheDir() (string, error) {
	r, err := e.cacheRoot()
	if err != nil {
		return "", err
	}
	if e.goos == "windows" {
		return filepath.Join(r, "Cache"), nil
	}
	return filepath.Join(r, "cache"), nil
}

func (e env) legacyProfileDir() string {
	switch e.goos {
	case "darwin", "ios", "windows":
		if r, err := e.xdgDataRoot(); err == nil {
			return filepath.Join(r, "profile")
		}
	}
	return ""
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
	add(e.dataRoot())
	add(e.cacheRoot())
	// the locations of older versions, which may still hold a profile
	add(e.xdgDataRoot())
	add(e.homeJoin(".local", "share", Name))
	return out
}

// ProfileDir returns the default profile directory (absolute; it may not
// exist yet).
func ProfileDir() (string, error) { return osEnv().profileDir() }

// CacheDir returns the default profile's disk cache directory (absolute;
// it may not exist yet).
func CacheDir() (string, error) { return osEnv().cacheDir() }

// LegacyProfileDir returns where older versions kept the default profile
// when that differs from ProfileDir (macOS and Windows), else "".
func LegacyProfileDir() string { return osEnv().legacyProfileDir() }

// ProtectedRoots returns the folders holding the browser's own data on
// this OS (current and older default locations, including the cache).
func ProtectedRoots() []string { return osEnv().protectedRoots() }
