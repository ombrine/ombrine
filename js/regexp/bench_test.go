package regexp

import (
	"strings"
	"testing"
)

// Short-subject benchmarks: per-exec overhead dominates (typical of site
// code: validation, routing, tokenizing with a global regexp).

var (
	benchUA   = FromString("Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0.0.0 Safari/537.36")
	benchCode = FromString(strings.Repeat("function foo(a, b) { var x = a + b * 2; // comment\n return x > 10 ? 'big' : \"small\"; } /* block */ let y = 0x1F;\n", 50))
	benchLog  = FromString(strings.Repeat(`10.1.2.3 - - [2024-01-02T03:04:05Z] "GET /api/v1/users?q=x HTTP/1.1" 200 1234 "curl/8.4.0"`+"\n", 200))
)

func benchShort(b *testing.B, pat, flags string, in []uint16) {
	re := MustCompile(pat, flags)
	var m Match
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		if _, err := re.ExecInto(&m, in, 0); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkShortTest(b *testing.B) { benchShort(b, `Chrome\/(\d+)`, "", benchUA) }
func BenchmarkShortAnchored(b *testing.B) {
	benchShort(b, `^[^\s@]+@[^\s@]+\.[^\s@]+$`, "", FromString("x.y+z@sub.example.co.uk"))
}
func BenchmarkShortFail(b *testing.B) { benchShort(b, `firefox`, "i", benchUA) }

// benchGlobal iterates all matches like a /g exec loop.
func benchGlobal(b *testing.B, pat, flags string, in []uint16) {
	re := MustCompile(pat, flags)
	var m Match
	b.SetBytes(int64(len(in) * 2))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		pos := 0
		for pos <= len(in) {
			ok, err := re.ExecInto(&m, in, pos)
			if err != nil {
				b.Fatal(err)
			}
			if !ok {
				break
			}
			e := m.Indices[0][1]
			if e == m.Indices[0][0] {
				e++
			}
			pos = e
		}
	}
}

func BenchmarkGlobalTokenize(b *testing.B) {
	benchGlobal(b, `\s+|\/\/[^\n]*|\/\*[\s\S]*?\*\/|[A-Za-z_$][\w$]*|0x[0-9a-fA-F]+|\d+(?:\.\d+)?|'(?:[^'\\]|\\.)*'|"(?:[^"\\]|\\.)*"|[{}()\[\];,.<>=!+\-*\/%?:&|^~]+`, "", benchCode)
}
func BenchmarkGlobalWord(b *testing.B)   { benchGlobal(b, `\b\w+\b`, "", benchCode) }
func BenchmarkGlobalEscape(b *testing.B) { benchGlobal(b, `[&<>"']`, "", benchCode) }
func BenchmarkGlobalLogLine(b *testing.B) {
	benchGlobal(b, `^(?<ip>\d{1,3}(?:\.\d{1,3}){3}) - - \[(?<ts>[^\]]+)\] "(?<method>[A-Z]+) (?<path>\S+) HTTP\/[\d.]+" (?<status>\d{3}) (?<bytes>\d+)`, "m", benchLog)
}
func BenchmarkGlobalIC(b *testing.B) { benchGlobal(b, `\b(?:error|timeout|users)\b`, "gi", benchLog) }
