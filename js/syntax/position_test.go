package syntax

import (
	"math/rand"
	"strings"
	"testing"
	"unicode/utf16"
)

// naivePosition is the reference: scan from the start of the text.
func naivePosition(t string, off int) (int, int) {
	line, start := 1, 0
	for i := 0; i < off; {
		c := t[i]
		switch {
		case c == '\n':
			line, start = line+1, i+1
			i++
		case c == '\r':
			if i+1 < len(t) && t[i+1] == '\n' {
				if i+1 >= off {
					i++
					continue
				}
				i++
			}
			line, start = line+1, i+1
			i++
		case strings.HasPrefix(t[i:], "\u2028") || strings.HasPrefix(t[i:], "\u2029"):
			line, start = line+1, i+3
			i += 3
		default:
			i++
		}
	}
	return line, len(utf16.Encode([]rune(t[start:off]))) + 1
}

func TestPositionUTF16(t *testing.T) {
	pieces := []string{"a", "bc", " ", "\u00e9", "\u4e2d", "\U0001F600", "\n", "\r\n", "\r", "\u2028", "xxxxxxxxxxxxxxxxxxxxxxxxxxxx"}
	r := rand.New(rand.NewSource(1))
	for _, long := range []bool{false, true} {
		var sb strings.Builder
		for sb.Len() < 20000 {
			p := pieces[r.Intn(len(pieces))]
			if long && (p == "\n" || p == "\r\n" || p == "\r" || p == "\u2028") && r.Intn(50) != 0 {
				continue
			}
			sb.WriteString(p)
		}
		text := sb.String()
		src := NewSource("t.js", text)
		// rune-boundary offsets only (positions are token starts)
		for off := 0; off <= len(text); off++ {
			if off < len(text) && text[off]&0xC0 == 0x80 {
				continue
			}
			if off > 0 && off < len(text) && text[off-1] == '\r' && text[off] == '\n' {
				continue // inside a CRLF
			}
			l, c := src.Position(off)
			wl, wc := naivePosition(text, off)
			if l != wl || c != wc {
				t.Fatalf("long=%v off %d: got %d:%d want %d:%d", long, off, l, c, wl, wc)
			}
		}
	}
	// pure ASCII fast path
	src := NewSource("a.js", "ab\ncd")
	if l, c := src.Position(4); l != 2 || c != 2 {
		t.Fatalf("ascii: %d:%d", l, c)
	}
	if l, c := src.Position(-5); l != 1 || c != 1 {
		t.Fatalf("negative: %d:%d", l, c)
	}
	if l, c := src.Position(99); l != 2 || c != 3 {
		t.Fatalf("past end: %d:%d", l, c)
	}
}

func BenchmarkPositionLongLine(b *testing.B) {
	text := strings.Repeat("var a='\u00e9';", 500000)
	src := NewSource("big.js", text)
	src.Position(len(text) - 1)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		src.Position(len(text) - 1 - i%1000000)
	}
}
