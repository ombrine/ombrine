package release

import (
	"bufio"
	"errors"
	"fmt"
	"strings"
	"time"
)

// HSTSList is a signed copy of an HSTS preload list (the format of the
// manifest's hstsPreload file). The browser no longer reads it: its list
// is compiled in (netload/hsts_preload.txt) and changes with each
// release.
type HSTSList struct {
	Schema   int         `json:"schema"` // 1
	Released time.Time   `json:"released"`
	Entries  []HSTSEntry `json:"entries"`
}

// HSTSEntry is one preloaded host.
type HSTSEntry struct {
	Host              string `json:"host"`
	IncludeSubdomains bool   `json:"includeSubdomains,omitempty"`
}

// maxHSTSEntries bounds a list (Chromium's full list has ~170k hosts).
const maxHSTSEntries = 250_000

// ParseHSTSList parses and validates an HSTS list payload.
func ParseHSTSList(b []byte) (*HSTSList, error) {
	if len(b) == 0 || len(b) > MaxHSTSFileSize {
		return nil, errors.New("release: HSTS list too large")
	}
	var l HSTSList
	if err := decodeStrict(b, &l); err != nil {
		return nil, fmt.Errorf("release: HSTS list: %w", err)
	}
	if l.Schema != 1 || l.Released.IsZero() || l.Released.Year() < 2000 || l.Released.Year() > 9000 {
		return nil, errors.New("release: HSTS list: invalid schema or release time")
	}
	if len(l.Entries) > maxHSTSEntries {
		return nil, errors.New("release: HSTS list: too many entries")
	}
	for _, e := range l.Entries {
		if !ValidHSTSHost(e.Host) {
			return nil, fmt.Errorf("release: HSTS list: invalid host %q", truncate(e.Host, 64))
		}
	}
	return &l, nil
}

// OpenHSTSList verifies a signed HSTS list file and parses it.
func OpenHSTSList(envelope []byte, keys []PublicKey) (*HSTSList, error) {
	payload, _, err := Open(envelope, HSTSType, keys, MaxHSTSFileSize)
	if err != nil {
		return nil, err
	}
	return ParseHSTSList(payload)
}

// ValidHSTSHost accepts lower-case ASCII (punycode) domain names: labels
// of [a-z0-9-] not starting or ending with '-', 1-63 bytes each, at most
// 253 bytes in all, not an IPv4 address. A single label (a TLD) is valid.
func ValidHSTSHost(h string) bool {
	if h == "" || len(h) > 253 {
		return false
	}
	allNumeric := true
	for _, label := range strings.Split(h, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for i := 0; i < len(label); i++ {
			c := label[i]
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z' || c == '-':
				allNumeric = false
			default:
				return false
			}
		}
	}
	return !allNumeric
}

// HSTSListFromText converts the text format of netload/hsts_preload.txt
// ("host [include_subdomains]" per line, '#' comments) to a list
// (cmd/release-sign).
func HSTSListFromText(text string, released time.Time) (*HSTSList, error) {
	l := &HSTSList{Schema: 1, Released: released.UTC()}
	sc := bufio.NewScanner(strings.NewReader(text))
	n := 0
	for sc.Scan() {
		n++
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		f := strings.Fields(line)
		host := strings.TrimSuffix(strings.ToLower(f[0]), ".")
		if !ValidHSTSHost(host) || len(f) > 2 || (len(f) == 2 && f[1] != "include_subdomains") {
			return nil, fmt.Errorf("line %d: invalid entry %q", n, truncate(line, 80))
		}
		l.Entries = append(l.Entries, HSTSEntry{Host: host, IncludeSubdomains: len(f) == 2})
		if len(l.Entries) > maxHSTSEntries {
			return nil, errors.New("too many entries")
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return l, nil
}
