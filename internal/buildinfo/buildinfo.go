// Package buildinfo identifies the running binary: release version,
// commit, build date, toolchain, build tags and platform. about:version
// shows it, and netload takes the product version of the User-Agent
// token and the client hints from it.
//
// Release builds set the version with the linker:
//
//	go build -ldflags "-X browser/internal/buildinfo.Version=0.2.0 \
//	  -X browser/internal/buildinfo.Commit=$(git rev-parse HEAD) \
//	  -X browser/internal/buildinfo.BuildDate=2026-12-24T10:00:00Z" ./cmd/browser
//
// Unset values fall back to what the Go toolchain records (module
// version, VCS revision and time).
//
// Ombrine has no updater (owner decision, 2026-12-24): nothing in the
// browser contacts a release server. People download new versions from
// brand.ReleasesURL themselves (docs/updates.md); about:version links
// there and, offline, notes a build older than StaleAfter. The release
// signing formats live in internal/release, which only cmd/release-sign
// imports.
package buildinfo

import (
	"runtime"
	"runtime/debug"
	"sort"
	"strings"
	"sync"
	"time"
)

// Build-time settings, set with the linker (see the package comment).
var (
	// Version is the release version (semantic versioning, "0.2.0").
	Version string
	// Commit is the source revision.
	Commit string
	// BuildDate is the build time (RFC 3339, or a date "2006-01-02").
	BuildDate string
	// Variant names one of several builds for one OS/arch (default: ""
	// or, for a build with -tags novaapi, "novaapi"), so that people
	// pick the matching release archive.
	Variant string
)

// StaleAfter is the build age past which about:version quietly notes
// that a newer version may be available. It is computed from the build
// date only: nothing is fetched.
const StaleAfter = 180 * 24 * time.Hour

// Info identifies the running binary.
type Info struct {
	Version   string // release version, or "" for a development build
	Commit    string // source revision ("" if unknown)
	Modified  bool   // built from a tree with uncommitted changes
	BuildDate string
	GoVersion string
	Tags      []string // build tags (e.g. "novaapi")
	GOOS      string
	GOARCH    string
	Variant   string
	CGO       bool
	Race      bool
	Module    string // main module version as recorded by the toolchain
	// Experiments lists the GOEXPERIMENT settings the binary was built
	// with (e.g. "simd" for the experimental SIMD video decode build).
	Experiments []string
	// GOAMD64 is the amd64 microarchitecture level ("v1".."v4"), "" on
	// other architectures.
	GOAMD64 string
}

var buildOnce = sync.OnceValue(func() Info { return fromBuildInfo(debug.ReadBuildInfo()) })

// Build returns the running binary's build information.
func Build() Info { return buildOnce() }

func fromBuildInfo(bi *debug.BuildInfo, ok bool) Info {
	b := Info{
		Version:   strings.TrimSpace(Version),
		Commit:    strings.TrimSpace(Commit),
		BuildDate: strings.TrimSpace(BuildDate),
		GoVersion: runtime.Version(),
		GOOS:      runtime.GOOS,
		GOARCH:    runtime.GOARCH,
		Variant:   strings.TrimSpace(Variant),
	}
	if ok && bi != nil {
		if bi.GoVersion != "" {
			b.GoVersion = bi.GoVersion
		}
		b.Module = bi.Main.Version
		for _, s := range bi.Settings {
			switch s.Key {
			case "-tags":
				for _, t := range strings.FieldsFunc(s.Value, func(r rune) bool { return r == ',' || r == ' ' }) {
					if t != "" {
						b.Tags = append(b.Tags, t)
					}
				}
			case "GOEXPERIMENT":
				for _, e := range strings.Split(s.Value, ",") {
					if e = strings.TrimSpace(e); e != "" {
						b.Experiments = append(b.Experiments, e)
					}
				}
			case "GOAMD64":
				b.GOAMD64 = s.Value
			case "CGO_ENABLED":
				b.CGO = s.Value == "1"
			case "-race":
				b.Race = s.Value == "true"
			case "vcs.revision":
				if b.Commit == "" {
					b.Commit = s.Value
				}
			case "vcs.time":
				if b.BuildDate == "" {
					b.BuildDate = s.Value
				}
			case "vcs.modified":
				b.Modified = s.Value == "true"
			}
		}
		if b.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
			if _, err := ParseVersion(bi.Main.Version); err == nil {
				b.Version = strings.TrimPrefix(bi.Main.Version, "v")
			}
		}
	}
	sort.Strings(b.Tags)
	if b.Variant == "" && b.HasTag("novaapi") {
		b.Variant = "novaapi"
	}
	return b
}

// HasTag reports whether the binary was built with tag.
func (b Info) HasTag(tag string) bool {
	for _, t := range b.Tags {
		if t == tag {
			return true
		}
	}
	return false
}

// HasExperiment reports whether the binary was built with
// GOEXPERIMENT=exp (among others).
func (b Info) HasExperiment(exp string) bool {
	for _, e := range b.Experiments {
		if e == exp {
			return true
		}
	}
	return false
}

// DisplayVersion is the version for people: the release version, or
// "development build".
func (b Info) DisplayVersion() string {
	if b.Version != "" {
		return b.Version
	}
	return "development build"
}

// ShortCommit is the first 12 hex digits of the revision.
func (b Info) ShortCommit() string {
	if len(b.Commit) > 12 {
		return b.Commit[:12]
	}
	return b.Commit
}

// Time is the build time parsed from BuildDate (RFC 3339 or a plain
// date); ok is false when it is unknown or malformed.
func (b Info) Time() (t time.Time, ok bool) {
	s := b.BuildDate
	if s == "" || len(s) > 64 {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02"} {
		if t, err := time.Parse(layout, s); err == nil && t.Year() >= 2000 && t.Year() < 10000 {
			return t, true
		}
	}
	return time.Time{}, false
}

// Stale reports whether the build is older than StaleAfter at now. A
// build of unknown date, or one dated after now (a wrong clock), is not
// stale.
func (b Info) Stale(now time.Time) bool {
	t, ok := b.Time()
	return ok && now.Sub(t) > StaleAfter
}
