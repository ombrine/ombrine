package appdirs

import (
	"path/filepath"
	"testing"

	"browser/internal/iosenv"
)

func TestIOSDirs(t *testing.T) {
	defer iosenv.SetActiveForTest(true)()
	data := "/var/mobile/Containers/Data/Application/UUID/Library/Application Support/Ombrine"
	cache := "/var/mobile/Containers/Data/Application/UUID/Library/Caches/Ombrine"
	iosenv.Configure(data, cache, "en-US", 512<<20, 3.0)

	gotProf, err := ProfileDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(data, "profile"); gotProf != want {
		t.Errorf("ProfileDir = %q, want %q", gotProf, want)
	}
	gotCache, err := CacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, "cache"); gotCache != want {
		t.Errorf("CacheDir = %q, want %q", gotCache, want)
	}
	roots := ProtectedRoots()
	hasData, hasCache := false, false
	for _, r := range roots {
		if r == data {
			hasData = true
		}
		if r == cache {
			hasCache = true
		}
	}
	if !hasData || !hasCache {
		t.Errorf("ProtectedRoots missing iOS dirs: %v", roots)
	}
}
