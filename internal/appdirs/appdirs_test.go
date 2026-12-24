package appdirs

import (
	"path/filepath"
	"reflect"
	"testing"

	"browser/internal/brand"
)

func testEnv(goos, home string, vars map[string]string) env {
	return env{goos: goos, home: home, getenv: func(k string) string { return vars[k] }}
}

func TestDirs(t *testing.T) {
	j := filepath.Join
	N, M, L := Name, brand.Name, LegacyName // Linux, macOS/Windows, older versions
	for _, c := range []struct {
		name           string
		e              env
		profile, cache string
		legacy         []string
		legacyCache    string
		protected      []string
	}{
		{"linux", testEnv("linux", "/home/u", nil),
			j("/home/u", ".local", "share", N, "profile"), j("/home/u", ".cache", N, "cache"),
			[]string{j("/home/u", ".local", "share", L, "profile")}, j("/home/u", ".cache", L, "cache"),
			[]string{j("/home/u", ".local", "share", N), j("/home/u", ".cache", N), j("/home/u", ".local", "share", L), j("/home/u", ".cache", L)}},
		{"linux-xdg", testEnv("linux", "/home/u", map[string]string{"XDG_DATA_HOME": "/x/data", "XDG_CACHE_HOME": "/x/cache"}),
			j("/x/data", N, "profile"), j("/x/cache", N, "cache"),
			[]string{j("/x/data", L, "profile")}, j("/x/cache", L, "cache"),
			[]string{j("/x/data", N), j("/x/cache", N), j("/home/u", ".local", "share", N), j("/x/data", L), j("/x/cache", L), j("/home/u", ".local", "share", L)}},
		{"linux-relative-xdg", testEnv("freebsd", "/home/u", map[string]string{"XDG_DATA_HOME": "rel", "XDG_CACHE_HOME": "rel"}),
			j("/home/u", ".local", "share", N, "profile"), j("/home/u", ".cache", N, "cache"),
			[]string{j("/home/u", ".local", "share", L, "profile")}, j("/home/u", ".cache", L, "cache"),
			[]string{j("/home/u", ".local", "share", N), j("/home/u", ".cache", N), j("/home/u", ".local", "share", L), j("/home/u", ".cache", L)}},
		{"darwin", testEnv("darwin", "/Users/u", map[string]string{"XDG_CACHE_HOME": "/x/cache"}),
			j("/Users/u", "Library", "Application Support", M, "profile"), j("/Users/u", "Library", "Caches", M, "cache"),
			[]string{j("/Users/u", "Library", "Application Support", L, "profile"), j("/Users/u", ".local", "share", L, "profile")},
			j("/Users/u", "Library", "Caches", L, "cache"),
			[]string{j("/Users/u", "Library", "Application Support", M), j("/Users/u", "Library", "Caches", M),
				j("/Users/u", "Library", "Application Support", L), j("/Users/u", "Library", "Caches", L), j("/Users/u", ".local", "share", L)}},
		{"darwin-xdg-legacy", testEnv("darwin", "/Users/u", map[string]string{"XDG_DATA_HOME": "/x/data"}),
			j("/Users/u", "Library", "Application Support", M, "profile"), j("/Users/u", "Library", "Caches", M, "cache"),
			[]string{j("/Users/u", "Library", "Application Support", L, "profile"), j("/x/data", L, "profile")},
			j("/Users/u", "Library", "Caches", L, "cache"),
			[]string{j("/Users/u", "Library", "Application Support", M), j("/Users/u", "Library", "Caches", M),
				j("/Users/u", "Library", "Application Support", L), j("/Users/u", "Library", "Caches", L), j("/x/data", L), j("/Users/u", ".local", "share", L)}},
		{"windows", testEnv("windows", "/C/Users/u", map[string]string{"LOCALAPPDATA": "/C/Users/u/AppData/Local", "USERPROFILE": "/C/Users/u"}),
			j("/C/Users/u/AppData/Local", M, "User Data"), j("/C/Users/u/AppData/Local", M, "Cache"),
			[]string{j("/C/Users/u/AppData/Local", L, "User Data"), j("/C/Users/u", ".local", "share", L, "profile")},
			j("/C/Users/u/AppData/Local", L, "Cache"),
			[]string{j("/C/Users/u/AppData/Local", M), j("/C/Users/u/AppData/Local", L), j("/C/Users/u", ".local", "share", L)}},
		{"windows-no-localappdata", testEnv("windows", "/C/Users/u", map[string]string{"USERPROFILE": "/D/profile"}),
			j("/D/profile", "AppData", "Local", M, "User Data"), j("/D/profile", "AppData", "Local", M, "Cache"),
			[]string{j("/D/profile", "AppData", "Local", L, "User Data"), j("/C/Users/u", ".local", "share", L, "profile")},
			j("/D/profile", "AppData", "Local", L, "Cache"),
			[]string{j("/D/profile", "AppData", "Local", M), j("/D/profile", "AppData", "Local", L), j("/C/Users/u", ".local", "share", L)}},
	} {
		p, err := c.e.profileDir()
		if err != nil || p != c.profile {
			t.Errorf("%s: profileDir = %q, %v; want %q", c.name, p, err, c.profile)
		}
		cd, err := c.e.cacheDir()
		if err != nil || cd != c.cache {
			t.Errorf("%s: cacheDir = %q, %v; want %q", c.name, cd, err, c.cache)
		}
		if l := c.e.legacyProfileDirs(); !reflect.DeepEqual(l, c.legacy) {
			t.Errorf("%s: legacyProfileDirs = %q; want %q", c.name, l, c.legacy)
		}
		if l := c.e.legacyCacheDir(); l != c.legacyCache {
			t.Errorf("%s: legacyCacheDir = %q; want %q", c.name, l, c.legacyCache)
		}
		if got := c.e.protectedRoots(); !reflect.DeepEqual(got, c.protected) {
			t.Errorf("%s: protectedRoots = %q; want %q", c.name, got, c.protected)
		}
	}
}

func TestNoHome(t *testing.T) {
	e := testEnv("darwin", "", nil)
	if _, err := e.profileDir(); err == nil {
		t.Error("profileDir without a home: no error")
	}
	if got := e.protectedRoots(); len(got) != 0 {
		t.Errorf("protectedRoots without a home = %q", got)
	}
	// Linux with absolute XDG variables needs no home
	e = testEnv("linux", "", map[string]string{"XDG_DATA_HOME": "/d", "XDG_CACHE_HOME": "/c"})
	if p, err := e.profileDir(); err != nil || p != filepath.Join("/d", Name, "profile") {
		t.Errorf("profileDir = %q, %v", p, err)
	}
}
