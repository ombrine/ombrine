package androidenv

import (
	"encoding/binary"
	"errors"
	"os"
	"strings"
	"time"
)

// Time zone. The shell passes TZ (java.util.TimeZone.getDefault().getID(),
// e.g. "Europe/Paris"). A GOOS=android binary finds Android's zone
// database itself, but the GOOS=linux x86_64 build looks for
// /usr/share/zoneinfo, which Android does not have: there the zone is
// read from Android's packed tzdata file here, and time.Local is set at
// package initialisation, before anything formats a local time.

// tzdataFiles are Android's packed zone databases, the updatable APEX
// copy first.
var tzdataFiles = []string{
	"/apex/com.android.tzdata/etc/tz/tzdata",
	"/system/usr/share/zoneinfo/tzdata",
}

func init() {
	if !Active() {
		return
	}
	tz := os.Getenv("TZ")
	if tz == "" || len(tz) > 64 || strings.Contains(tz, "..") || strings.HasPrefix(tz, "/") {
		return
	}
	if loc, err := time.LoadLocation(tz); err == nil {
		time.Local = loc
		return
	}
	for _, f := range tzdataFiles {
		b, err := readCapped(f, 8<<20)
		if err != nil {
			continue
		}
		if data, err := lookupTZData(b, tz); err == nil {
			if loc, err := time.LoadLocationFromTZData(tz, data); err == nil {
				time.Local = loc
				return
			}
		}
	}
}

func readCapped(name string, max int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if st.Size() > max || st.Size() < 0 {
		return nil, errors.New("androidenv: tzdata file too large")
	}
	b := make([]byte, st.Size())
	n, err := f.Read(b)
	for err == nil && n < len(b) {
		var m int
		m, err = f.Read(b[n:])
		n += m
	}
	return b[:n], nil
}

// lookupTZData returns the TZif data of zone name in an Android packed
// tzdata file (bionic's format: a 24-byte header "tzdataYYYYx\0" plus the
// big-endian offsets of the index, the data and the final section; the
// index is 52-byte entries of a 40-byte NUL-padded name, the data
// offset, the length and an unused raw offset).
func lookupTZData(b []byte, name string) ([]byte, error) {
	bad := errors.New("androidenv: bad tzdata file")
	if len(b) < 24 || !strings.HasPrefix(string(b[:6]), "tzdata") {
		return nil, bad
	}
	idx := int64(binary.BigEndian.Uint32(b[12:]))
	data := int64(binary.BigEndian.Uint32(b[16:]))
	end := int64(binary.BigEndian.Uint32(b[20:]))
	if idx < 24 || data < idx || end < data || end > int64(len(b)) {
		return nil, bad
	}
	const entry = 52
	for off := idx; off+entry <= data; off += entry {
		e := b[off : off+entry]
		n := e[:40]
		if i := indexByte(n, 0); i >= 0 {
			n = n[:i]
		}
		if string(n) != name {
			continue
		}
		start := data + int64(binary.BigEndian.Uint32(e[40:]))
		l := int64(binary.BigEndian.Uint32(e[44:]))
		if start < data || l <= 0 || start+l > end {
			return nil, bad
		}
		return b[start : start+l], nil
	}
	return nil, errors.New("androidenv: unknown time zone")
}

func indexByte(b []byte, c byte) int {
	for i, x := range b {
		if x == c {
			return i
		}
	}
	return -1
}
