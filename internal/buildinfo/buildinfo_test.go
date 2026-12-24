package buildinfo

import (
	"runtime/debug"
	"strings"
	"testing"
	"time"
)

func TestParseVersion(t *testing.T) {
	good := []string{"0.0.0", "1.2.3", "v1.2.3", "1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-0.3.7", "1.0.0-x.7.z.92", "1.0.0+20130313144700", "1.0.0-beta+exp.sha.5114f85"}
	for _, s := range good {
		if _, err := ParseVersion(s); err != nil {
			t.Errorf("ParseVersion(%q): %v", s, err)
		}
	}
	bad := []string{"", "1", "1.2", "1.2.3.4", "01.2.3", "1.02.3", "1.2.3-", "1.2.3-01", "1.2.3+", "1.2.3-a..b", "a.b.c", "1.2.3 ", "-1.2.3", "1.2.99999999999", strings.Repeat("1", 70) + ".0.0", "1.2.3-é"}
	for _, s := range bad {
		if _, err := ParseVersion(s); err == nil {
			t.Errorf("ParseVersion(%q) accepted", s)
		}
	}
}

func TestVersionOrder(t *testing.T) {
	// semver.org §11 example, ascending
	order := []string{"1.0.0-alpha", "1.0.0-alpha.1", "1.0.0-alpha.beta", "1.0.0-beta", "1.0.0-beta.2", "1.0.0-beta.11", "1.0.0-rc.1", "1.0.0", "1.0.1", "1.1.0", "2.0.0", "10.0.0"}
	for i := range order {
		for j := range order {
			c, ok := CompareVersions(order[i], order[j])
			want := 0
			if i < j {
				want = -1
			} else if i > j {
				want = 1
			}
			if !ok || c != want {
				t.Errorf("Compare(%s, %s) = %d, %v; want %d", order[i], order[j], c, ok, want)
			}
		}
	}
	if c, _ := CompareVersions("1.0.0+a", "1.0.0+b"); c != 0 {
		t.Error("build metadata must not order")
	}
}

// Numeric pre-release identifiers of any length compare numerically and
// below alphanumeric ones.
func TestLongNumericPreRelease(t *testing.T) {
	for _, c := range []struct {
		a, b string
		want int
	}{
		{"1.0.0-90000000000", "1.0.0-100000000000", -1},
		{"1.0.0-10000000000", "1.0.0--", -1},
		{"1.0.0-10000000000", "1.0.0-0a", -1},
		{"1.0.0-202612230000", "1.0.0-202612230000", 0},
		{"1.0.0-202612230001", "1.0.0-202612230000", 1},
		{"1.0.0-2", "1.0.0-10", -1},
	} {
		if got, ok := CompareVersions(c.a, c.b); !ok || got != c.want {
			t.Errorf("Compare(%s, %s) = %d, %v; want %d", c.a, c.b, got, ok, c.want)
		}
	}
}

// The toolchain's records fill what the linker did not set.
func TestFromBuildInfo(t *testing.T) {
	bi := &debug.BuildInfo{GoVersion: "go1.99", Main: debug.Module{Version: "v1.4.0"}, Settings: []debug.BuildSetting{
		{Key: "-tags", Value: "novaapi,foo"}, {Key: "vcs.revision", Value: "0123456789abcdef0123"},
		{Key: "vcs.time", Value: "2026-06-01T12:00:00Z"}, {Key: "vcs.modified", Value: "true"}, {Key: "CGO_ENABLED", Value: "0"},
	}}
	b := fromBuildInfo(bi, true)
	if b.Version != "1.4.0" || b.GoVersion != "go1.99" || b.ShortCommit() != "0123456789ab" || !b.Modified || b.CGO ||
		b.Variant != "novaapi" || !b.HasTag("foo") || b.BuildDate != "2026-06-01T12:00:00Z" {
		t.Fatalf("%+v", b)
	}
	if d := fromBuildInfo(&debug.BuildInfo{Main: debug.Module{Version: "(devel)"}}, true); d.DisplayVersion() != "development build" {
		t.Fatalf("devel: %q", d.DisplayVersion())
	}
	if d := fromBuildInfo(nil, false); d.Version != "" || d.GOOS == "" {
		t.Fatalf("no build info: %+v", d)
	}
}

// The old-build note is computed from the build date alone.
func TestStale(t *testing.T) {
	now := time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		date  string
		stale bool
	}{
		{"2026-12-01T00:00:00Z", false},
		{"2026-06-01T00:00:00Z", true},
		{"2026-06-01", true},
		{"2026-07-01", false}, // 176 days
		{"2027-03-01T00:00:00Z", false},
		{"", false},
		{"yesterday", false},
		{"1970-01-01T00:00:00Z", false}, // a zero vcs.time is not a date
	} {
		b := Info{BuildDate: c.date}
		if got := b.Stale(now); got != c.stale {
			t.Errorf("Stale(%q) = %v, want %v", c.date, got, c.stale)
		}
	}
	if _, ok := (Info{BuildDate: "2026-06-01T00:00:00+02:00"}).Time(); !ok {
		t.Error("RFC 3339 with an offset refused")
	}
}

func FuzzParseVersion(f *testing.F) {
	for _, s := range []string{"1.2.3", "v0.0.1-rc.1+b", "1.0.0-alpha.beta.1", "01.1.1", "1.2.3-0a.00"} {
		f.Add(s, "1.2.3")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		va, err1 := ParseVersion(a)
		vb, err2 := ParseVersion(b)
		if err1 != nil || err2 != nil {
			return
		}
		if va.Compare(vb) != -vb.Compare(va) || va.Compare(va) != 0 {
			t.Fatalf("Compare not antisymmetric for %q %q", a, b)
		}
		if vr, err := ParseVersion(va.String()); err != nil || vr.Compare(va) != 0 {
			t.Fatalf("String round trip of %q: %q %v", a, va.String(), err)
		}
	})
}
