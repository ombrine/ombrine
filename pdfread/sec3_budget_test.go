package pdfread

// Regression tests for security review 3 (PDF-1, PDF-5): object streams
// decoded with no budget inside Open and retained without a byte bound;
// Outline() costing items x name-tree entries and recomputed per call.

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
)

func sec3Deflate(b []byte) []byte {
	var out bytes.Buffer
	w := zlib.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

// sec3ObjStmBomb builds a PDF without cross-reference data (Open recovers
// by scanning and registers every object stream) holding k object streams
// that each inflate, through two chained FlateDecode filters, to mib MiB
// of mostly padding.
func sec3ObjStmBomb(k, mib int) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>\nendobj\n")
	plain := bytes.Repeat([]byte{' '}, mib<<20)
	for i := 0; i < k; i++ {
		hdr := fmt.Sprintf("%d 0 ", 1000+i)
		copy(plain, hdr+"<< /X 1 >> ")
		body := sec3Deflate(sec3Deflate(plain))
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /ObjStm /N 1 /First %d /Filter [/FlateDecode /FlateDecode] /Length %d >>\nstream\n", 10+i, len(hdr), len(body))
		b.Write(body)
		b.WriteString("\nendstream\nendobj\n")
	}
	b.WriteString("trailer\n<< /Root 1 0 R >>\n%%EOF\n")
	return b.Bytes()
}

func sec3Heap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

func sec3Retained(t *testing.T, file []byte) (int64, *Document) {
	t.Helper()
	before := sec3Heap()
	doc, err := Open(file, Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	doc.NumPages()
	return sec3Heap() - before, doc
}

// An object stream far larger than any real one fails to decode instead
// of being inflated and retained (it used to be decoded with a nil budget,
// up to 256 MiB per stream).
func TestSec3ObjStmOversizedNotRetained(t *testing.T) {
	file := sec3ObjStmBomb(4, 24)
	held, doc := sec3Retained(t, file)
	t.Logf("file %d bytes: Document retains %d MiB", len(file), held>>20)
	if held > 24<<20 {
		t.Errorf("Open(%d-byte file) retains %d MiB of decoded object streams", len(file), held>>20)
	}
	if doc.NumPages() != 1 {
		t.Errorf("pages %d", doc.NumPages())
	}
	runtime.KeepAlive(doc)
}

// Object streams under the per-stream cap are kept in a cache bounded by
// bytes, not by entry count.
func TestSec3ObjStmCacheBounded(t *testing.T) {
	file := sec3ObjStmBomb(10, 12)
	held, doc := sec3Retained(t, file)
	t.Logf("file %d bytes: Document retains %d MiB", len(file), held>>20)
	if held > maxObjStmCacheBytes+16<<20 {
		t.Errorf("Open(%d-byte file) retains %d MiB of decoded object streams (cache cap %d MiB)", len(file), held>>20, maxObjStmCacheBytes>>20)
	}
	// every object is still reachable (evicted streams decode again)
	for i := 0; i < 10; i++ {
		if d := doc.Dict(Ref{1000 + i, 0}); d == nil || d["X"] == nil {
			t.Errorf("object %d from object stream %d not loaded", 1000+i, 10+i)
		}
	}
	runtime.KeepAlive(doc)
}

func sec3OutlinePDF(items, names int) []byte {
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("") // 1 catalog
	add("<< /Type /Pages /Kids [3 0 R] /Count 1 >>")
	add("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>")
	nt := add("<< /Names [" + strings.Repeat("(a)0 ", names) + "(hit)[3 0 R /XYZ 0 50 0]] >>")
	root := add("")
	first := len(objs) + 1
	for k := 0; k < items; k++ {
		next := ""
		if k+1 < items {
			next = fmt.Sprintf("/Next %d 0 R", first+k+1)
		}
		dest := "(zz)"
		if k == 0 {
			dest = "(hit)"
		}
		add(fmt.Sprintf("<</Title(t)/Dest%s%s>>", dest, next))
	}
	objs[root-1] = fmt.Sprintf("<< /Type /Outlines /First %d 0 R /Count %d >>", first, items)
	objs[0] = fmt.Sprintf("<< /Type /Catalog /Pages 2 0 R /Outlines %d 0 R /Names << /Dests %d 0 R >> >>", root, nt)
	return buildPDF(objs, "")
}

// Outline() resolves named destinations through an index built once (it
// scanned the whole /Dests name tree per item) and is computed once.
func TestSec3OutlineLinear(t *testing.T) {
	const items, names = 5000, 200000
	doc, err := Open(sec3OutlinePDF(items, names), Options{})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	ol := doc.Outline()
	el := time.Since(t0)
	t.Logf("%d outline items x %d names: Outline() took %v", items, names, el.Round(time.Millisecond))
	if len(ol) != items {
		t.Fatalf("outline has %d items, want %d", len(ol), items)
	}
	if ol[0].Dest.Page != 0 || ol[1].Dest.Page != -1 {
		t.Errorf("destinations: first %+v second %+v", ol[0].Dest, ol[1].Dest)
	}
	if el > time.Second {
		t.Errorf("Outline() took %v (items x names)", el.Round(time.Millisecond))
	}
	t0 = time.Now()
	ol2 := doc.Outline()
	if len(ol2) == 0 || ol2[0] != ol[0] {
		t.Errorf("Outline() recomputed on the second call (%v)", time.Since(t0))
	}
}
