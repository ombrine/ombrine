package idb

import (
	"encoding/hex"
	"strings"
	"unicode/utf8"
)

// Names (databases, object stores, indexes) are JS strings, which may
// hold lone surrogates. The backend keeps them as WTF-8 Go strings (lone
// surrogates encoded like other code points), which the bindings convert
// with WTF8FromUTF16 and UTF16FromWTF8.

// WTF8FromUTF16 encodes UTF-16 code units, lone surrogates included.
func WTF8FromUTF16(u []uint16) string {
	b := make([]byte, 0, len(u))
	for i := 0; i < len(u); i++ {
		c := rune(u[i])
		if c >= 0xD800 && c < 0xDC00 && i+1 < len(u) && u[i+1] >= 0xDC00 && u[i+1] < 0xE000 {
			c = 0x10000 + (c-0xD800)<<10 + rune(u[i+1]-0xDC00)
			i++
		}
		if c >= 0xD800 && c < 0xE000 {
			b = append(b, 0xE0|byte(c>>12), 0x80|byte(c>>6)&0x3F, 0x80|byte(c)&0x3F)
			continue
		}
		b = utf8.AppendRune(b, c)
	}
	return string(b)
}

// UTF16FromWTF8 decodes WTF-8 (other invalid bytes become U+FFFD).
func UTF16FromWTF8(s string) []uint16 {
	u := make([]uint16, 0, len(s))
	for i := 0; i < len(s); {
		if s[i] == 0xED && i+2 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2]&0xC0 == 0x80 {
			u = append(u, uint16(0xD000|rune(s[i+1]&0x3F)<<6|rune(s[i+2]&0x3F)))
			i += 3
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if r >= 0x10000 {
			r -= 0x10000
			u = append(u, uint16(0xD800+(r>>10)), uint16(0xDC00+(r&0x3FF)))
		} else {
			u = append(u, uint16(r))
		}
	}
	return u
}

// escName makes a name safe for JSON (which would replace lone
// surrogates): names that are not valid UTF-8, or start with NUL, are
// stored as NUL + hex.
func escName(s string) string {
	if utf8.ValidString(s) && !strings.HasPrefix(s, "\x00") {
		return s
	}
	return "\x00" + hex.EncodeToString([]byte(s))
}

func unescName(s string) string {
	if !strings.HasPrefix(s, "\x00") {
		return s
	}
	b, err := hex.DecodeString(s[1:])
	if err != nil {
		return s
	}
	return string(b)
}
