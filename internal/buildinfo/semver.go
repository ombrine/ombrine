package buildinfo

import (
	"errors"
	"strconv"
	"strings"
)

// SemVer is a parsed semantic version (semver.org 2.0.0): MAJOR.MINOR.PATCH
// with an optional pre-release ("-rc.1") and build metadata ("+abc",
// ignored for ordering). A leading "v" is accepted.
type SemVer struct {
	Major, Minor, Patch uint64
	Pre                 []string // pre-release identifiers
}

const (
	maxVersionLen   = 64
	maxVersionPart  = 1_000_000_000 // numeric components above this are refused
	maxPreReleaseID = 16
)

var errVersion = errors.New("buildinfo: invalid version")

// ParseVersion parses s.
func ParseVersion(s string) (SemVer, error) {
	var v SemVer
	if len(s) == 0 || len(s) > maxVersionLen {
		return v, errVersion
	}
	s = strings.TrimPrefix(s, "v")
	if i := strings.IndexByte(s, '+'); i >= 0 {
		if !validIdents(s[i+1:], false) {
			return v, errVersion
		}
		s = s[:i]
	}
	if i := strings.IndexByte(s, '-'); i >= 0 {
		pre := s[i+1:]
		if !validIdents(pre, true) {
			return v, errVersion
		}
		v.Pre = strings.Split(pre, ".")
		if len(v.Pre) > maxPreReleaseID {
			return SemVer{}, errVersion
		}
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return SemVer{}, errVersion
	}
	var nums [3]uint64
	for i, p := range parts {
		n, ok := numericID(p)
		if !ok || n > maxVersionPart {
			return SemVer{}, errVersion
		}
		nums[i] = n
	}
	v.Major, v.Minor, v.Patch = nums[0], nums[1], nums[2]
	return v, nil
}

// numericID parses a numeric identifier without leading zeros.
func numericID(p string) (uint64, bool) {
	if p == "" || len(p) > 10 || (len(p) > 1 && p[0] == '0') {
		return 0, false
	}
	for i := 0; i < len(p); i++ {
		if p[i] < '0' || p[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseUint(p, 10, 64)
	return n, err == nil
}

// validIdents checks dot-separated identifiers [0-9A-Za-z-]+; numeric
// pre-release identifiers must not have leading zeros.
func validIdents(s string, pre bool) bool {
	if s == "" {
		return false
	}
	for _, id := range strings.Split(s, ".") {
		if id == "" {
			return false
		}
		allDigits := true
		for i := 0; i < len(id); i++ {
			c := id[i]
			switch {
			case c >= '0' && c <= '9':
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '-':
				allDigits = false
			default:
				return false
			}
		}
		if pre && allDigits && len(id) > 1 && id[0] == '0' {
			return false
		}
	}
	return true
}

// Compare returns -1, 0 or +1 as v is lower than, equal to or higher than
// w in semver precedence.
func (v SemVer) Compare(w SemVer) int {
	for _, d := range [3][2]uint64{{v.Major, w.Major}, {v.Minor, w.Minor}, {v.Patch, w.Patch}} {
		if d[0] != d[1] {
			if d[0] < d[1] {
				return -1
			}
			return 1
		}
	}
	// a pre-release is lower than the release
	switch {
	case len(v.Pre) == 0 && len(w.Pre) == 0:
		return 0
	case len(v.Pre) == 0:
		return 1
	case len(w.Pre) == 0:
		return -1
	}
	for i := 0; i < len(v.Pre) && i < len(w.Pre); i++ {
		if c := compareIdent(v.Pre[i], w.Pre[i]); c != 0 {
			return c
		}
	}
	switch {
	case len(v.Pre) < len(w.Pre):
		return -1
	case len(v.Pre) > len(w.Pre):
		return 1
	}
	return 0
}

func compareIdent(a, b string) int {
	aNum, bNum := allDigits(a), allDigits(b)
	switch {
	case aNum && bNum:
		// any length: no leading zeros (ParseVersion), so the longer is
		// larger, else compare digit by digit
		if len(a) != len(b) {
			if len(a) < len(b) {
				return -1
			}
			return 1
		}
		return strings.Compare(a, b)
	case aNum:
		return -1 // numeric identifiers sort before alphanumeric ones
	case bNum:
		return 1
	}
	return strings.Compare(a, b)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// String formats v (without build metadata).
func (v SemVer) String() string {
	s := strconv.FormatUint(v.Major, 10) + "." + strconv.FormatUint(v.Minor, 10) + "." + strconv.FormatUint(v.Patch, 10)
	if len(v.Pre) > 0 {
		s += "-" + strings.Join(v.Pre, ".")
	}
	return s
}

// CompareVersions compares two version strings; ok is false if either
// does not parse.
func CompareVersions(a, b string) (c int, ok bool) {
	va, err1 := ParseVersion(a)
	vb, err2 := ParseVersion(b)
	if err1 != nil || err2 != nil {
		return 0, false
	}
	return va.Compare(vb), true
}
