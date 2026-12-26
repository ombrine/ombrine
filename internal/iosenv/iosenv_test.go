package iosenv

import (
	"math"
	"reflect"
	"testing"
)

func TestConfigureAndGetters(t *testing.T) {
	defer SetActiveForTest(true)()
	if !Active() {
		t.Fatal("Active() = false after SetActiveForTest(true)")
	}
	Configure("/var/mobile/data/", "/var/mobile/cache", "fr_FR, en-US, bad!tag", 512<<20, 3.0)
	if got := DataDir(); got != "/var/mobile/data" {
		t.Errorf("DataDir = %q", got)
	}
	if got := CacheDir(); got != "/var/mobile/cache" {
		t.Errorf("CacheDir = %q", got)
	}
	if got := Locales(); !reflect.DeepEqual(got, []string{"fr-FR", "en-US"}) {
		t.Errorf("Locales = %v", got)
	}
	if got := MemLimitBytes(); got != 512<<20 {
		t.Errorf("MemLimitBytes = %d", got)
	}
	if got := Scale(); got != 3.0 {
		t.Errorf("Scale = %v", got)
	}

	SetMemLimitBytes(768 << 20)
	if got := MemLimitBytes(); got != 768<<20 {
		t.Errorf("updated MemLimitBytes = %d", got)
	}
	SetMemLimitBytes(-1) // ignored
	if got := MemLimitBytes(); got != 768<<20 {
		t.Errorf("negative MemLimitBytes overwrote limit: %d", got)
	}

	// Invalid dirs and scale are sanitized to empty/0.
	Configure("relative/path", "/bad\x00path", "", -5, math.NaN())
	if DataDir() != "" || CacheDir() != "" || MemLimitBytes() != 0 || Scale() != 0 {
		t.Errorf("invalid inputs not rejected: data=%q cache=%q mem=%d scale=%v", DataDir(), CacheDir(), MemLimitBytes(), Scale())
	}
}

func TestStartFDAndNetworkNotify(t *testing.T) {
	defer SetActiveForTest(true)()
	if _, ok := TakeStartFD(); ok {
		t.Fatal("TakeStartFD succeeded before SetStartFD")
	}
	SetStartFD(42)
	fd, ok := TakeStartFD()
	if !ok || fd != 42 {
		t.Fatalf("TakeStartFD = %d, %v", fd, ok)
	}
	if _, ok := TakeStartFD(); ok {
		t.Fatal("TakeStartFD succeeded twice")
	}

	called := 0
	OnNetworkChange(func() { called++ })
	NotifyNetworkChange()
	if called != 1 {
		t.Errorf("network callback called %d times, want 1", called)
	}
}
