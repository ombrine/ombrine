package pdfread

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Regression tests for an external review (incremental updates).

// brokenDoc has a bad startxref (the document is recovered); extra is
// added as more objects.
func brokenDoc(extra string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>\nendobj\n")
	b.WriteString(extra)
	b.WriteString("startxref\n999999\n%%EOF\n")
	return b.Bytes()
}

// A typed nil stream (a generated appearance that could not be made) is
// an error, not a nil dereference.
func TestWriteUpdateNilStream(t *testing.T) {
	d, err := Open(brokenDoc(""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	var s *Stream
	_, err = d.WriteUpdate(map[Ref]Object{{Num: 6}: s})
	if !errors.Is(err, ErrWrite) {
		t.Errorf("err = %v", err)
	}
}

// Recovered table: a free entry is written free, never in use at 0.
func TestWriteUpdateRecoveredFree(t *testing.T) {
	d, err := Open(brokenDoc(""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !d.recovered {
		t.Fatal("not recovered")
	}
	d.xref[5] = xrefEntry{kind: 0, gen: 1}
	out, err := d.WriteUpdate(map[Ref]Object{{Num: 1}: Dict{"Type": Name("Catalog"), "Pages": Ref{Num: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	tail := string(out[bytes.LastIndex(out, []byte("\nxref\n")):])
	if strings.Contains(tail, "0000000000 00001 n") {
		t.Errorf("free object written in use:\n%s", tail)
	}
	if !strings.Contains(tail, "0000000000 00001 f") {
		t.Errorf("free object missing:\n%s", tail)
	}
}

// A recovered object stream that claims object 0: the update's xref
// stream lists object 0 once (the free list head).
func TestWriteUpdateRecoveredObjStmZero(t *testing.T) {
	hdr := "0 0 5 5 "
	body := "<<>> <</A 1>>"
	data := hdr + body
	objstm := fmt.Sprintf("4 0 obj\n<< /Type /ObjStm /N 2 /First %d /Length %d >>\nstream\n%s\nendstream\nendobj\n", len(hdr), len(data), data)
	d, err := Open(brokenDoc(objstm), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.xref[0]; ok {
		t.Error("object 0 registered from an object stream")
	}
	out, err := d.WriteUpdate(map[Ref]Object{{Num: 1}: Dict{"Type": Name("Catalog"), "Pages": Ref{Num: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`/Index\s*\[([^\]]*)\]`).FindAllSubmatch(out, -1)
	if len(m) == 0 {
		t.Fatalf("no xref stream /Index in update")
	}
	f := strings.Fields(string(m[len(m)-1][1]))
	seen := map[int]bool{}
	for i := 0; i+1 < len(f); i += 2 {
		start, _ := strconv.Atoi(f[i])
		n, _ := strconv.Atoi(f[i+1])
		for k := start; k < start+n; k++ {
			if seen[k] {
				t.Errorf("object %d listed twice: /Index [%s]", k, m[len(m)-1][1])
			}
			seen[k] = true
		}
	}
	if _, err := Open(out, Options{}); err != nil {
		t.Errorf("update unreadable: %v", err)
	}
}

// Names are capped (hex escapes of a huge name made huge values).
func TestNameCapped(t *testing.T) {
	for _, src := range []string{"/" + strings.Repeat("a", 100000), "/" + strings.Repeat("#FF", 30000)} {
		l := lexer{data: []byte(src + " ")}
		tok := l.next()
		if tok.kind != tokName || len(tok.b) > maxNameBytes {
			t.Errorf("name of %d bytes kept %d", len(src), len(tok.b))
		}
		if l.pos < len(src) {
			t.Errorf("name not consumed: pos %d of %d", l.pos, len(src))
		}
	}
}
