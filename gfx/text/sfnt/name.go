package sfnt

import (
	"strings"
	"unicode/utf16"
)

// Name IDs.
const (
	NameFamily        = 1
	NameSubfamily     = 2
	NameFull          = 4
	NamePostScript    = 6
	NameTypoFamily    = 16
	NameTypoSubfamily = 17
	NameWWSFamily     = 21
	NameWWSSubfamily  = 22
	maxNameRecordsOut = 256
	// maxNameRecordTries caps the decode attempts of ParseNameRecords.
	maxNameRecordTries = 2 * maxNameRecordsOut
)

// Names are the preferred (English, else Unicode, else Macintosh Roman)
// strings of the name IDs used for font matching. Empty when absent.
type Names struct {
	Family, Subfamily         string // IDs 1, 2
	Full, PostScript          string // IDs 4, 6
	TypoFamily, TypoSubfamily string // IDs 16, 17
}

// NameRecord is one decoded name string.
type NameRecord struct {
	PlatformID, EncodingID, LanguageID uint16
	Value                              string
}

// nameScore ranks a record's platform/encoding/language; 0 = not decodable.
func nameScore(pid, eid, lang uint16) int {
	switch {
	case pid == 3 && (eid == 1 || eid == 10 || eid == 0):
		if lang == 0x409 {
			return 4
		}
		return 2
	case pid == 0:
		return 3
	case pid == 1 && eid == 0:
		if lang == 0 {
			return 2
		}
		return 1
	}
	return 0
}

// nameTable validates the header of a name table and returns the record
// count (clamped to the bytes present) and the string storage.
func nameTable(t view) (count int, storage view, ok bool) {
	if len(t) < 6 {
		return 0, nil, false
	}
	count = int(t.u16(2))
	if max := (len(t) - 6) / 12; count > max {
		count = max
	}
	storage, ok = t.tail(int(t.u16(4)))
	if !ok {
		return 0, nil, false
	}
	return count, storage, true
}

func decodeName(storage view, pid uint16, off, n int) (string, bool) {
	raw, ok := storage.sub(off, n)
	if !ok {
		return "", false
	}
	if len(raw) > MaxNameLen {
		raw = raw[:MaxNameLen]
	}
	var s string
	if pid == 1 {
		s = decodeMacRoman(raw)
	} else {
		s = decodeUTF16BE(raw)
	}
	s = strings.TrimSpace(s)
	return s, s != ""
}

// ParseNames returns the preferred strings of the matching name IDs of a
// raw name table. Malformed records are skipped.
func ParseNames(t []byte) Names {
	count, storage, ok := nameTable(view(t))
	if !ok {
		return Names{}
	}
	v := view(t)
	var best [7]struct {
		score int
		val   string
	}
	slot := func(id uint16) int {
		switch id {
		case NameFamily:
			return 1
		case NameSubfamily:
			return 2
		case NameFull:
			return 3
		case NamePostScript:
			return 4
		case NameTypoFamily:
			return 5
		case NameTypoSubfamily:
			return 6
		}
		return 0
	}
	// Only records that improve on the best score so far are decoded, and
	// at most maxNameDecodes per ID (failed or blank decodes count too).
	const maxNameDecodes = 8
	var tries [7]int
	for i := 0; i < count; i++ {
		r := 6 + 12*i
		k := slot(v.u16(r + 6))
		if k == 0 {
			continue
		}
		pid := v.u16(r)
		sc := nameScore(pid, v.u16(r+2), v.u16(r+4))
		if sc <= best[k].score || tries[k] >= maxNameDecodes {
			continue
		}
		tries[k]++
		if s, ok := decodeName(storage, pid, int(v.u16(r+10)), int(v.u16(r+8))); ok {
			best[k].score, best[k].val = sc, s
		}
	}
	return Names{
		Family: best[1].val, Subfamily: best[2].val,
		Full: best[3].val, PostScript: best[4].val,
		TypoFamily: best[5].val, TypoSubfamily: best[6].val,
	}
}

// ParseNameRecords returns every decodable string with name ID id (at most
// 256 records), e.g. the localized family names.
func ParseNameRecords(t []byte, id uint16) []NameRecord {
	count, storage, ok := nameTable(view(t))
	if !ok {
		return nil
	}
	v := view(t)
	var out []NameRecord
	// Bound decode attempts, not just results: records that decode blank
	// (or are duplicates of one whitespace string) would otherwise all be
	// decoded. Each attempt reads at most MaxNameLen bytes.
	tries := 0
	for i := 0; i < count && len(out) < maxNameRecordsOut && tries < maxNameRecordTries; i++ {
		r := 6 + 12*i
		if v.u16(r+6) != id {
			continue
		}
		pid, eid, lang := v.u16(r), v.u16(r+2), v.u16(r+4)
		if nameScore(pid, eid, lang) == 0 {
			continue
		}
		tries++
		if s, ok := decodeName(storage, pid, int(v.u16(r+10)), int(v.u16(r+8))); ok {
			out = append(out, NameRecord{pid, eid, lang, s})
		}
	}
	return out
}

func decodeUTF16BE(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
	}
	return string(utf16.Decode(u))
}

func decodeMacRoman(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		if c < 0x80 {
			r[i] = rune(c)
		} else {
			r[i] = macRomanHigh[c-0x80]
		}
	}
	return string(r)
}

// macRomanHigh maps Mac OS Roman bytes 0x80..0xFF to Unicode.
var macRomanHigh = [128]rune{
	0x00C4, 0x00C5, 0x00C7, 0x00C9, 0x00D1, 0x00D6, 0x00DC, 0x00E1, 0x00E0, 0x00E2, 0x00E4, 0x00E3, 0x00E5, 0x00E7, 0x00E9, 0x00E8,
	0x00EA, 0x00EB, 0x00ED, 0x00EC, 0x00EE, 0x00EF, 0x00F1, 0x00F3, 0x00F2, 0x00F4, 0x00F6, 0x00F5, 0x00FA, 0x00F9, 0x00FB, 0x00FC,
	0x2020, 0x00B0, 0x00A2, 0x00A3, 0x00A7, 0x2022, 0x00B6, 0x00DF, 0x00AE, 0x00A9, 0x2122, 0x00B4, 0x00A8, 0x2260, 0x00C6, 0x00D8,
	0x221E, 0x00B1, 0x2264, 0x2265, 0x00A5, 0x00B5, 0x2202, 0x2211, 0x220F, 0x03C0, 0x222B, 0x00AA, 0x00BA, 0x03A9, 0x00E6, 0x00F8,
	0x00BF, 0x00A1, 0x00AC, 0x221A, 0x0192, 0x2248, 0x2206, 0x00AB, 0x00BB, 0x2026, 0x00A0, 0x00C0, 0x00C3, 0x00D5, 0x0152, 0x0153,
	0x2013, 0x2014, 0x201C, 0x201D, 0x2018, 0x2019, 0x00F7, 0x25CA, 0x00FF, 0x0178, 0x2044, 0x20AC, 0x2039, 0x203A, 0xFB01, 0xFB02,
	0x2021, 0x00B7, 0x201A, 0x201E, 0x2030, 0x00C2, 0x00CA, 0x00C1, 0x00CB, 0x00C8, 0x00CD, 0x00CE, 0x00CF, 0x00CC, 0x00D3, 0x00D4,
	0xF8FF, 0x00D2, 0x00DA, 0x00DB, 0x00D9, 0x0131, 0x02C6, 0x02DC, 0x00AF, 0x02D8, 0x02D9, 0x02DA, 0x00B8, 0x02DD, 0x02DB, 0x02C7,
}

// macRomanEncode maps a rune to its Mac OS Roman byte.
func macRomanEncode(r rune) (byte, bool) {
	if r >= 0 && r < 0x80 {
		return byte(r), true
	}
	for i, m := range macRomanHigh {
		if m == r {
			return byte(0x80 + i), true
		}
	}
	return 0, false
}
