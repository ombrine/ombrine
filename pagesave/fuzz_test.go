package pagesave

import (
	"bytes"
	"testing"
)

func FuzzParseMHTML(f *testing.F) {
	f.Add([]byte(chromeSample))
	f.Add([]byte("Content-Type: multipart/related; boundary=B\n\n--B\nContent-Transfer-Encoding: base64\n\n!!!!\n--B--"))
	f.Add([]byte("Content-Type: multipart/related; boundary=B\r\n\r\n--B\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=ZZ=\r\n--B"))
	f.Fuzz(func(t *testing.T, data []byte) {
		a, err := ParseMHTML(data, Limits{MaxParts: 100, MaxPartBytes: 1 << 20, MaxBytes: 4 << 20})
		if err != nil {
			return
		}
		_ = a.Main()
		for _, p := range a.Parts {
			_ = a.Lookup(p.Location)
			_ = a.Lookup("cid:" + p.ContentID)
		}
		// what we parsed must write and parse back to the same parts
		var buf bytes.Buffer
		if err := WriteMHTML(&buf, a); err != nil {
			return
		}
		b, err := ParseMHTML(buf.Bytes(), Limits{})
		if err != nil {
			t.Fatalf("re-parse: %v", err)
		}
		if len(b.Parts) != len(a.Parts) {
			t.Fatalf("re-parse: %d parts, want %d", len(b.Parts), len(a.Parts))
		}
		for i := range a.Parts {
			if !bytes.Equal(a.Parts[i].Data, b.Parts[i].Data) {
				t.Fatalf("part %d data differs", i)
			}
		}
	})
}

func FuzzRewriteCSSURLs(f *testing.F) {
	for _, s := range []string{`a{b:url(x)}`, `@import "a";`, `url("\`, `/*`, `url(\`, `@import '`, "url(\x00)"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, css string) {
		n := 0
		out := RewriteCSSURLs(css, func(raw string) (string, bool) {
			n++
			return "R", true
		})
		if n == 0 && out != css {
			t.Fatalf("changed without a replacement: %q -> %q", css, out)
		}
		if len(out) > len(css)+n*16 {
			t.Fatalf("output grew too much: %d -> %d", len(css), len(out))
		}
	})
}
