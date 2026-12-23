package appdirs

import (
	"path/filepath"
	"testing"
)

// A relative $HOME (like a relative XDG_* variable) is not a home
// directory: the directories are absolute or unknown, never relative to
// the working directory (netload's file: policy compares absolute paths
// against ProtectedRoots).
func TestRelativeHomeIsUnknown(t *testing.T) {
	t.Setenv("HOME", "relhome")
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if pd, err := ProfileDir(); err == nil && !filepath.IsAbs(pd) {
		t.Errorf("ProfileDir = %q with a relative HOME", pd)
	}
	if cd, err := CacheDir(); err == nil && !filepath.IsAbs(cd) {
		t.Errorf("CacheDir = %q with a relative HOME", cd)
	}
	for _, r := range ProtectedRoots() {
		if !filepath.IsAbs(r) {
			t.Errorf("ProtectedRoots holds relative %q", r)
		}
	}
}
