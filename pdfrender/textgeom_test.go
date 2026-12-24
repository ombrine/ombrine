package pdfrender

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

// geomCFFIndex builds a CFF INDEX with 4-byte offsets.
func geomCFFIndex(xs ...[]byte) []byte {
	b := []byte{byte(len(xs) >> 8), byte(len(xs)), 4}
	off := uint32(1)
	b = binary.BigEndian.AppendUint32(b, off)
	for _, x := range xs {
		off += uint32(len(x))
		b = binary.BigEndian.AppendUint32(b, off)
	}
	for _, x := range xs {
		b = append(b, x...)
	}
	return b
}

// geomCFF is a bare CFF font whose glyph 1 is a path of lines+1 points.
func geomCFF(lines int) []byte {
	cs := []byte{139, 139, 21}
	for i := 0; i < lines; i++ {
		cs = append(cs, 140, 139, 5)
	}
	cs = append(cs, 14)
	head := []byte{1, 0, 4, 4}
	head = append(head, geomCFFIndex([]byte("Review"))...)
	top := []byte{29, 0, 0, 0, 0, 17} // CharStrings offset
	tmp := append(append([]byte(nil), head...), geomCFFIndex(top)...)
	tmp = append(tmp, 0, 0, 0, 0)
	binary.BigEndian.PutUint32(top[1:5], uint32(len(tmp)))
	head = append(head, geomCFFIndex(top)...)
	head = append(head, 0, 0, 0, 0) // empty string and subr INDEXes
	return append(head, geomCFFIndex([]byte{14}, cs)...)
}

func geomDoc(font []byte, content string) []byte {
	stream := func(dict string, data []byte) string {
		return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		stream("", []byte(content)),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Review /FontDescriptor 6 0 R /Encoding << /Differences [65 /space] >> /FirstChar 65 /LastChar 65 /Widths [0] >>",
		"<< /Type /FontDescriptor /FontName /Review /Flags 4 /FontBBox [0 0 1000 1000] /FontFile3 7 0 R >>",
		stream("/Subtype /Type1C", font),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offs := []int{}
	for i, o := range objs {
		offs = append(offs, b.Len())
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(offs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(offs)+1, x)
	return b.Bytes()
}

// Glyph outlines used to be appended to the text path (and copied into
// the text clip) without any charge: a 5 KB file allocated hundreds of
// MB under tiny budgets. Each mode keeps allocation bounded and fails
// with ErrBudget.
func TestTextGeometryBounded(t *testing.T) {
	font := geomCFF(1000)                             // ~2000 units per glyph
	show := "(" + strings.Repeat("A", 4096) + ") Tj " // ~8 M units per Tj
	for _, tc := range []struct {
		name, content string
		budget        *pdfread.Budget
	}{
		{"clip, live cap", "BT /F1 1 Tf 7 Tr " + strings.Repeat(show, 8) + "ET", nil},
		{"clip over many Tj", "BT /F1 1 Tf 7 Tr " + strings.Repeat("(AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA) Tj ", 400) + "ET", nil},
		{"fill", "BT /F1 1 Tf 0 Tr " + show + "ET", nil},
		{"stroke", "BT /F1 1 Tf 1 Tr " + show + "ET", nil},
		{"fill+clip, tiny budget", "BT /F1 1 Tf 4 Tr (" + strings.Repeat("A", 200) + ") Tj ET",
			&pdfread.Budget{MaxOps: 1000, MaxGeometry: 100000, Deadline: time.Now().Add(10 * time.Second)}},
		{"clip over many Tj, unclosed BT, small budget", "BT /F1 1 Tf 7 Tr " + strings.Repeat("(AAAAAAAAAA) Tj ", 40),
			&pdfread.Budget{MaxOps: 1000, MaxDecoded: 16 << 10, MaxPixels: 1000, MaxPaint: 1000, MaxGeometry: 200000, Deadline: time.Now().Add(10 * time.Second)}},
		{"many small Tj, budget", strings.Repeat("BT /F1 1 Tf 0 Tr (AAAAAAAAAA) Tj ET ", 200),
			&pdfread.Budget{MaxGeometry: 1 << 20}},
	} {
		d, err := pdfread.Open(geomDoc(font, tc.content), pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		r := New(d, Options{})
		runtime.GC()
		var a, b runtime.MemStats
		runtime.ReadMemStats(&a)
		start := time.Now()
		_, err = r.RenderPage(0, RenderOptions{Scale: 0.1, Budget: tc.budget})
		runtime.ReadMemStats(&b)
		alloc := b.TotalAlloc - a.TotalAlloc
		t.Logf("%s: alloc %d KiB in %v: %v", tc.name, alloc>>10, time.Since(start), err)
		if !errors.Is(err, pdfread.ErrBudget) {
			t.Errorf("%s: err = %v, want ErrBudget", tc.name, err)
		}
		if alloc > 128<<20 {
			t.Errorf("%s: allocated %d MiB", tc.name, alloc>>20)
		}
	}
	// ordinary text under the caps still renders
	d, _ := pdfread.Open(geomDoc(geomCFF(20), "BT /F1 1 Tf 7 Tr (AAAA) Tj (AAAA) Tj ET BT 0 Tr (AAAA) Tj ET"), pdfread.Options{})
	if _, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1, Budget: &pdfread.Budget{}}); err != nil {
		t.Errorf("small text: %v", err)
	}
}
