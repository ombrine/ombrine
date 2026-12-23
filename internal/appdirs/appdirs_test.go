package appdirs

import (
	"path/filepath"
	"reflect"
	"testing"
)

func testEnv(goos, home string, vars map[string]string) env {
	return env{goos: goos, home: home, getenv: func(k string) string { return vars[k] }}
}

func TestDirs(t *testing.T) {
	j := filepath.Join
	for _, c := range []struct {
		name                   string
		e                      env
		profile, cache, legacy string
		protected              []string
	}{
		{"linux", testEnv("linux", "/home/u", nil),
			j("/home/u", ".local", "share", Name, "profile"), j("/home/u", ".cache", Name, "cache"), "",
			[]string{j("/home/u", ".local", "share", Name), j("/home/u", ".cache", Name)}},
		{"linux-xdg", testEnv("linux", "/home/u", map[string]string{"XDG_DATA_HOME": "/x/data", "XDG_CACHE_HOME": "/x/cache"}),
			j("/x/data", Name, "profile"), j("/x/cache", Name, "cache"), "",
			[]string{j("/x/data", Name), j("/x/cache", Name), j("/home/u", ".local", "share", Name)}},
		{"linux-relative-xdg", testEnv("freebsd", "/home/u", map[string]string{"XDG_DATA_HOME": "rel", "XDG_CACHE_HOME": "rel"}),
			j("/home/u", ".local", "share", Name, "profile"), j("/home/u", ".cache", Name, "cache"), "",
			[]string{j("/home/u", ".local", "share", Name), j("/home/u", ".cache", Name)}},
		{"darwin", testEnv("darwin", "/Users/u", map[string]string{"XDG_CACHE_HOME": "/x/cache"}),
			j("/Users/u", "Library", "Application Support", Name, "profile"), j("/Users/u", "Library", "Caches", Name, "cache"),
			j("/Users/u", ".local", "share", Name, "profile"),
			[]string{j("/Users/u", "Library", "Application Support", Name), j("/Users/u", "Library", "Caches", Name), j("/Users/u", ".local", "share", Name)}},
		{"darwin-xdg-legacy", testEnv("darwin", "/Users/u", map[string]string{"XDG_DATA_HOME": "/x/data"}),
			j("/Users/u", "Library", "Application Support", Name, "profile"), j("/Users/u", "Library", "Caches", Name, "cache"),
			j("/x/data", Name, "profile"),
			[]string{j("/Users/u", "Library", "Application Support", Name), j("/Users/u", "Library", "Caches", Name), j("/x/data", Name), j("/Users/u", ".local", "share", Name)}},
		{"windows", testEnv("windows", "/C/Users/u", map[string]string{"LOCALAPPDATA": "/C/Users/u/AppData/Local", "USERPROFILE": "/C/Users/u"}),
			j("/C/Users/u/AppData/Local", Name, "User Data"), j("/C/Users/u/AppData/Local", Name, "Cache"),
			j("/C/Users/u", ".local", "share", Name, "profile"),
			[]string{j("/C/Users/u/AppData/Local", Name), j("/C/Users/u", ".local", "share", Name)}},
		{"windows-no-localappdata", testEnv("windows", "/C/Users/u", map[string]string{"USERPROFILE": "/D/profile"}),
			j("/D/profile", "AppData", "Local", Name, "User Data"), j("/D/profile", "AppData", "Local", Name, "Cache"),
			j("/C/Users/u", ".local", "share", Name, "profile"),
			[]string{j("/D/profile", "AppData", "Local", Name), j("/C/Users/u", ".local", "share", Name)}},
	} {
		p, err := c.e.profileDir()
		if err != nil || p != c.profile {
			t.Errorf("%s: profileDir = %q, %v; want %q", c.name, p, err, c.profile)
		}
		cd, err := c.e.cacheDir()
		if err != nil || cd != c.cache {
			t.Errorf("%s: cacheDir = %q, %v; want %q", c.name, cd, err, c.cache)
		}
		if l := c.e.legacyProfileDir(); l != c.legacy {
			t.Errorf("%s: legacyProfileDir = %q; want %q", c.name, l, c.legacy)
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
