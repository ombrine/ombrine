package release

import (
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"browser/internal/brand"
	"browser/internal/buildinfo"
)

// Product is the product name in manifests.
const Product = brand.ID

// LegacyProduct is the product name in manifests made before the rename;
// Validate still accepts it.
const LegacyProduct = brand.LegacyName

// Payload types of the signed files.
const (
	ManifestType = "application/vnd.ombrine.update-manifest+json"
	HSTSType     = "application/vnd.ombrine.hsts-preload+json"
)

// Payload types used before the product was renamed (browser-go). Open
// still accepts them for ManifestType and HSTSType (the signature covers
// the type, so this changes nothing about what a key can sign); new files
// are signed with the types above.
const (
	LegacyManifestType = "application/vnd.browser-go.update-manifest+json"
	LegacyHSTSType     = "application/vnd.browser-go.hsts-preload+json"
)

// legacyType returns the pre-rename payload type equivalent to t, or "".
func legacyType(t string) string {
	switch t {
	case ManifestType:
		return LegacyManifestType
	case HSTSType:
		return LegacyHSTSType
	}
	return ""
}

// Limits.
const (
	// MaxManifestSize bounds a signed manifest file.
	MaxManifestSize = 256 << 10
	// MaxAssetSize bounds a release download.
	MaxAssetSize = 2 << 30
	// MaxHSTSFileSize bounds a signed HSTS preload file.
	MaxHSTSFileSize = 12 << 20
	// maxAssets bounds the downloads one manifest lists.
	maxAssets = 64
	// maxManifestLifetime bounds expires - released: a mirror that stops
	// updating is noticed within this time.
	maxManifestLifetime = 180 * 24 * time.Hour
)

// Manifest describes the latest release of a channel.
type Manifest struct {
	Schema   int       `json:"schema"`  // 1
	Product  string    `json:"product"` // Product
	Channel  string    `json:"channel"` // "stable", "beta", ...
	Version  string    `json:"version"` // semantic version of the release
	Released time.Time `json:"released"`
	// Expires is when this manifest stops being accepted; the publisher
	// re-signs it before then even without a new release.
	Expires time.Time `json:"expires"`
	// MinimumVersion, if set, marks older versions as needing the update
	// urgently (a security fix).
	MinimumVersion string    `json:"minimumVersion,omitempty"`
	NotesURL       string    `json:"notesURL,omitempty"`
	Assets         []Asset   `json:"assets"`
	HSTSPreload    *DataFile `json:"hstsPreload,omitempty"`
}

// Asset is one downloadable build.
type Asset struct {
	OS      string `json:"os"`   // GOOS
	Arch    string `json:"arch"` // GOARCH
	Variant string `json:"variant,omitempty"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"` // lowercase hex
	Size    int64  `json:"size"`
	// Name is the file name to save as (default: the URL's last path
	// segment).
	Name string `json:"name,omitempty"`
}

// DataFile is a signed data file referenced by the manifest.
type DataFile struct {
	URL      string    `json:"url"`
	SHA256   string    `json:"sha256"`
	Size     int64     `json:"size"`
	Released time.Time `json:"released"`
}

// ParseManifest parses and validates a manifest payload (the signature
// is checked by OpenManifest).
func ParseManifest(b []byte) (*Manifest, error) {
	if len(b) == 0 || len(b) > MaxManifestSize {
		return nil, errors.New("release: manifest too large")
	}
	var m Manifest
	if err := decodeStrict(b, &m); err != nil {
		return nil, fmt.Errorf("release: manifest: %w", err)
	}
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return &m, nil
}

// OpenManifest verifies a signed manifest file with keys and parses it.
func OpenManifest(envelope []byte, keys []PublicKey) (*Manifest, error) {
	payload, _, err := Open(envelope, ManifestType, keys, MaxManifestSize)
	if err != nil {
		return nil, err
	}
	return ParseManifest(payload)
}

// Validate checks the manifest's fields.
func (m *Manifest) Validate() error {
	bad := func(what string) error { return errors.New("release: manifest: invalid " + what) }
	if m.Schema != 1 {
		return bad("schema")
	}
	if m.Product != Product && m.Product != LegacyProduct {
		return bad("product")
	}
	if !token(m.Channel, 1, 32, true) {
		return bad("channel")
	}
	v, err := buildinfo.ParseVersion(m.Version)
	if err != nil {
		return bad("version")
	}
	if m.MinimumVersion != "" {
		mv, err := buildinfo.ParseVersion(m.MinimumVersion)
		if err != nil || mv.Compare(v) > 0 {
			return bad("minimumVersion")
		}
	}
	if m.Released.IsZero() || m.Expires.IsZero() || !m.Expires.After(m.Released) || m.Expires.Sub(m.Released) > maxManifestLifetime ||
		m.Released.Year() < 2000 || m.Released.Year() > 9000 {
		return bad("released/expires")
	}
	if m.NotesURL != "" && checkHTTPSURL(m.NotesURL) != nil {
		return bad("notesURL")
	}
	if len(m.Assets) > maxAssets {
		return bad("assets (too many)")
	}
	seen := map[string]bool{}
	for i := range m.Assets {
		a := &m.Assets[i]
		if !token(a.OS, 1, 16, false) || !token(a.Arch, 1, 16, false) || !token(a.Variant, 0, 32, true) {
			return bad("asset platform")
		}
		k := a.OS + "/" + a.Arch + "/" + a.Variant
		if seen[k] {
			return bad("asset (duplicate " + k + ")")
		}
		seen[k] = true
		if checkHTTPSURL(a.URL) != nil || !validSHA256(a.SHA256) || a.Size <= 0 || a.Size > MaxAssetSize {
			return bad("asset " + k)
		}
		if a.Name != "" && SafeFileName(a.Name) != a.Name {
			return bad("asset name " + k)
		}
	}
	if d := m.HSTSPreload; d != nil {
		if checkHTTPSURL(d.URL) != nil || !validSHA256(d.SHA256) || d.Size <= 0 || d.Size > MaxHSTSFileSize || d.Released.IsZero() {
			return bad("hstsPreload")
		}
	}
	return nil
}

// AssetFor returns the build for a platform, nil if the release has none.
func (m *Manifest) AssetFor(goos, goarch, variant string) *Asset {
	for i := range m.Assets {
		a := &m.Assets[i]
		if a.OS == goos && a.Arch == goarch && a.Variant == variant {
			return a
		}
	}
	return nil
}

// token checks s is [a-z0-9] (plus '-' and '.' when dash) of n bytes,
// min <= n <= max.
func token(s string, min, max int, dash bool) bool {
	if len(s) < min || len(s) > max {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || dash && (c == '-' || c == '.')) {
			return false
		}
	}
	return true
}

func validSHA256(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// SafeFileName reduces name to a file name that is safe in any download
// folder: [A-Za-z0-9._+-] only, no leading dot or dash, at most 128
// bytes, not a Windows device name. It returns "" if nothing is left.
func SafeFileName(name string) string {
	var b strings.Builder
	for i := 0; i < len(name) && b.Len() < 128; i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '+' || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	s := strings.TrimLeft(b.String(), ".-")
	s = strings.TrimRight(s, ". ")
	if s == "" {
		return ""
	}
	stem := strings.ToUpper(s)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		s = "_" + s
	}
	return s
}
