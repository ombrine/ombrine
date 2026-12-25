package pdfread

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// PDF-C1: cyclic /JBIG2Globals stream reference must not overflow the stack.
func TestSec4CyclicJBIG2GlobalsNoStackOverflow(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Filter /JBIG2Decode /DecodeParms << /JBIG2Globals 4 0 R >> /Length 4 >>\nstream\n1234\nendstream",
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)

	doc, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	s := doc.Stream(Ref{4, 0})
	if s == nil {
		t.Fatal("missing stream 4")
	}
	_, _ = doc.Decode(s, &Budget{MaxDecoded: 1 << 20})
}

// PDF-C2: concurrent Resolve triggering lazy recovery while reading Trailer/Catalog must not race.
func TestSec4TrailerConcurrentRecoveryRace(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Foo /Bar >>",
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	// Corrupt offset for object 4 so lazy recovery fires on Resolve(Ref{4,0}).
	offs[3] = 5
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)

	for iter := 0; iter < 10; iter++ {
		doc, err := Open(b.Bytes(), Options{})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = doc.Resolve(Ref{4, 0})
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				_ = doc.Catalog()
				_ = doc.Trailer()["Root"]
			}
		}()
		wg.Wait()
	}
}

// PDF-C3: unclosed strings during recovery must not cause O(N^2) scan or multi-GiB d.cache retention.
func TestSec4RecoveryUnclosedStringQuadratic(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	for i := 1; i <= 4000; i++ {
		fmt.Fprintf(&b, "%d 0 obj (\n", i)
	}
	// Also append repeated unclosed trailers.
	for i := 0; i < 2000; i++ {
		b.WriteString("trailer << /a (\n")
	}
	data := b.Bytes()

	before := sec3Heap()
	start := time.Now()
	_, _ = Open(data, Options{})
	elapsed := time.Since(start)
	after := sec3Heap()
	t.Logf("recovery on %d-byte unclosed-string file took %v, heap delta %d MiB", len(data), elapsed, (after-before)>>20)
	if elapsed > 2*time.Second {
		t.Errorf("recovery took %v (quadratic scan)", elapsed)
	}
	if after-before > 48<<20 {
		t.Errorf("recovery retained %d MiB", (after-before)>>20)
	}
}

// PDF-C4: /ObjStm with huge /N and tiny /First must not pre-allocate a huge map.
func TestSec4ObjStmMapPreallocBounded(t *testing.T) {
	plain := bytes.Repeat([]byte{' '}, 16<<20)
	body := sec3Deflate(plain)
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		fmt.Sprintf("<< /Type /ObjStm /N 8000000 /First 0 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(body), string(body)),
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	// XRef stream placing object 5 inside ObjStm 4.
	x := b.Len()
	var xdata []byte
	xdata = append(xdata, 0, 0, 0, 0, 0, 0xff, 0xff)
	for _, o := range offs {
		xdata = append(xdata, 1, byte(o>>24), byte(o>>16), byte(o>>8), byte(o), 0, 0)
	}
	// obj 5: type 2, in objStm 4, index 0
	xdata = append(xdata, 2, 0, 0, 0, 4, 0, 0)
	// obj 6: xref stream itself
	xdata = append(xdata, 1, byte(x>>24), byte(x>>16), byte(x>>8), byte(x), 0, 0)
	fmt.Fprintf(&b, "6 0 obj\n<< /Type /XRef /Size 7 /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", len(xdata))
	b.Write(xdata)
	fmt.Fprintf(&b, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", x)

	doc, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	_ = doc.Resolve(Ref{5, 0})
	runtime.ReadMemStats(&m2)
	allocDelta := m2.TotalAlloc - m1.TotalAlloc
	t.Logf("ObjStm /First 0 /N 8000000 allocated %d MiB", allocDelta>>20)
	if allocDelta > 48<<20 {
		t.Errorf("ObjStm pre-allocated %d MiB for /First 0 /N 8000000", allocDelta>>20)
	}
	runtime.KeepAlive(doc)
}

// PDF-C8: Catalog /URI /Base concatenation must honor the 8192-byte URI cap.
func TestSec4URIBaseConcatBounded(t *testing.T) {
	base := "https://example.com/" + strings.Repeat("a", 20000)
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{
		fmt.Sprintf("<< /Type /Catalog /Pages 2 0 R /URI << /Base (%s) >> >>", base),
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /S /URI /URI (page.html) >>",
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)

	doc, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if act, ok := doc.ResolveAction(Ref{4, 0}); ok && len(act.URI) > 8192 {
		t.Errorf("ResolveAction returned %d-byte URI bypassing 8192 cap", len(act.URI))
	}
}

// Review finding #5: finishRecoveryLocked must bound actual lexed bytes for
// dictionary indirect objects with unclosed strings (N 0 obj << /a ().
func TestSec4FinishRecoveryDictUnclosedStringBounded(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	for i := 1; i <= 20000; i++ {
		fmt.Fprintf(&b, "%d 0 obj << /a (\n", i)
	}
	data := b.Bytes()

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	start := time.Now()
	_, _ = Open(data, Options{})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("recovery on %d-byte 'N 0 obj << /a (' file took %v, TotalAlloc=%d MiB", len(data), elapsed, allocMiB)
	if elapsed > 500*time.Millisecond {
		t.Errorf("recovery took %v (quadratic unclosed-string scan in finishRecoveryLocked)", elapsed)
	}
	if allocMiB > 48 {
		t.Errorf("recovery allocated %d MiB (> 48 MiB)", allocMiB)
	}
}

// Review-2 finding #4: finishRecoveryLocked must budget actual lexed bytes for
// compressed objects inside /ObjStm (e.kind == 2) as well as indirect objects,
// while still recovering a valid Catalog inside an /ObjStm.
func TestSec4FinishRecoveryObjStmUnclosedStringBounded(t *testing.T) {
	for _, tc := range []struct {
		name string
		body func(n int) []byte
	}{
		{
			name: "nested_open_parens",
			body: func(n int) []byte {
				var buf bytes.Buffer
				buf.Write(bytes.Repeat([]byte{'('}, n))
				buf.Write(bytes.Repeat([]byte{'a'}, 4<<20))
				return buf.Bytes()
			},
		},
		{
			name: "dict_unclosed_string",
			body: func(n int) []byte {
				var buf bytes.Buffer
				for i := 0; i < n; i++ {
					buf.WriteString("<< /a (")
				}
				buf.Write(bytes.Repeat([]byte{'a'}, 4<<20))
				return buf.Bytes()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const n = 500
			var hdr bytes.Buffer
			stride := 1
			if tc.name == "dict_unclosed_string" {
				stride = len("<< /a (")
			}
			for i := 0; i < n; i++ {
				fmt.Fprintf(&hdr, "%d %d ", 10+i, i*stride)
			}
			first := hdr.Len()
			plain := append(hdr.Bytes(), tc.body(n)...)
			z := sec3Deflate(plain)

			var b bytes.Buffer
			b.WriteString("%PDF-1.7\n")
			fmt.Fprintf(&b, "1 0 obj\n<< /Type /ObjStm /N %d /First %d /Filter /FlateDecode /Length %d >>\nstream\n", n, first, len(z))
			b.Write(z)
			b.WriteString("\nendstream\nendobj\n")
			data := b.Bytes()

			var m1, m2 runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&m1)
			start := time.Now()
			_, _ = Open(data, Options{})
			elapsed := time.Since(start)
			runtime.ReadMemStats(&m2)
			allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
			t.Logf("%s (%d-byte PDF): elapsed=%v, TotalAlloc=%d MiB", tc.name, len(data), elapsed, allocMiB)
			if elapsed > 1500*time.Millisecond {
				t.Errorf("%s recovery took %v (> 1.5s)", tc.name, elapsed)
			}
			if allocMiB > 64 {
				t.Errorf("%s recovery allocated %d MiB (> 64 MiB)", tc.name, allocMiB)
			}
		})
	}

	// Positive check: a valid Catalog inside an /ObjStm with no xref/trailer is still recovered.
	cat := "<< /Type /Catalog /Pages 3 0 R >>"
	hdr := "2 0 "
	z := sec3Deflate([]byte(hdr + cat))
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	fmt.Fprintf(&b, "1 0 obj\n<< /Type /ObjStm /N 1 /First %d /Filter /FlateDecode /Length %d >>\nstream\n", len(hdr), len(z))
	b.Write(z)
	b.WriteString("\nendstream\nendobj\n")
	b.WriteString("3 0 obj\n<< /Type /Pages /Kids [] /Count 0 >>\nendobj\n")
	doc, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatalf("valid /ObjStm catalog recovery failed: %v", err)
	}
	if doc.Catalog().Name("Type") != "Catalog" {
		t.Errorf("recovered catalog = %v, want /Type /Catalog", doc.Catalog())
	}
}

// Review-2 finding #5: recoverLocked must charge skipped comment bytes against
// scanBudget so single-line '%' comments cannot trigger O(N^2) scanning.
func TestSec4RecoverSingleLineCommentBounded(t *testing.T) {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7 ")
	for i := 1; i <= 30000; i++ {
		fmt.Fprintf(&b, "%d 0 obj %% ", i)
	}
	data := b.Bytes()

	start := time.Now()
	_, _ = Open(data, Options{})
	elapsed := time.Since(start)
	t.Logf("single-line comment recovery (%d bytes) took %v", len(data), elapsed)
	if elapsed > 1500*time.Millisecond {
		t.Errorf("single-line comment recovery took %v (> 1.5s; O(N^2) scan)", elapsed)
	}

	// Also verify fake /ObjStm headers with unclosed strings cannot trigger O(N^2).
	var b2 bytes.Buffer
	b2.WriteString("%PDF-1.7\n")
	for i := 1; i <= 5000; i++ {
		fmt.Fprintf(&b2, "%d 0 obj << /Type /ObjStm /a (\n", i)
	}
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	start = time.Now()
	_, _ = Open(b2.Bytes(), Options{})
	elapsed = time.Since(start)
	runtime.ReadMemStats(&m2)
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("fake /ObjStm unclosed-string recovery (%d bytes) took %v, TotalAlloc=%d MiB", b2.Len(), elapsed, allocMiB)
	if elapsed > 1500*time.Millisecond || allocMiB > 64 {
		t.Errorf("fake /ObjStm recovery took %v, alloc %d MiB", elapsed, allocMiB)
	}
}

// Review-2 finding #6: recoverLocked must reset d.cacheBytes when clearing d.cache.
func TestSec4RecoverResetsCacheBytes(t *testing.T) {
	bigStr := strings.Repeat("x", 128<<10)
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Foo /Bar >>",
		fmt.Sprintf("(%s)", bigStr),
	}
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)

	doc, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if _, ok := doc.Resolve(Ref{5, 0}).(String); !ok {
		t.Fatal("failed to resolve object 5")
	}
	doc.mu.Lock()
	before := doc.cacheBytes
	doc.mu.Unlock()
	if before < 128<<10 {
		t.Fatalf("expected cacheBytes >= 128 KiB after loading object 5, got %d", before)
	}
	if err := doc.recover(); err != nil {
		t.Fatalf("recover: %v", err)
	}
	doc.mu.Lock()
	after := doc.cacheBytes
	_, hasBig := doc.cache[5]
	doc.mu.Unlock()
	if hasBig {
		t.Fatal("expected object 5 to be cleared from cache by recover")
	}
	if after >= 128<<10 {
		t.Errorf("recoverLocked cleared d.cache without resetting d.cacheBytes: before=%d after=%d", before, after)
	}
}

// Review-3 finding #2: approxObjBytes must not undercount deep (>8) or wide
// (>64) containers, which let a small /ObjStm PDF bypass maxObjCacheBytes.
func TestSec4ObjCacheApproxBytesDeepAndWide(t *testing.T) {
	const numAliases = 20
	const strBytes = 8 << 20

	runCase := func(t *testing.T, name string, objText string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			var hdr bytes.Buffer
			for i := 0; i < numAliases; i++ {
				fmt.Fprintf(&hdr, "%d 0 ", 10+i)
			}
			first := hdr.Len()
			plain := append(hdr.Bytes(), []byte(objText)...)
			z := sec3Deflate(plain)

			var b bytes.Buffer
			b.WriteString("%PDF-1.7\n")
			objs := []string{
				"<< /Type /Catalog /Pages 2 0 R >>",
				"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
				"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
				fmt.Sprintf("<< /Type /ObjStm /N %d /First %d /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream",
					numAliases, first, len(z), string(z)),
			}
			offs := make([]int, len(objs))
			for i, o := range objs {
				offs[i] = b.Len()
				fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
			}
			x := b.Len()
			size := 10 + numAliases + 1
			var xdata []byte
			// obj 0: free
			xdata = append(xdata, 0, 0, 0, 0, 0, 0xff, 0xff)
			for _, o := range offs {
				xdata = append(xdata, 1, byte(o>>24), byte(o>>16), byte(o>>8), byte(o), 0, 0)
			}
			// objs 5..9: free
			for i := 5; i < 10; i++ {
				xdata = append(xdata, 0, 0, 0, 0, 0, 0, 0)
			}
			// objs 10..10+numAliases-1: compressed in ObjStm 4
			for i := 0; i < numAliases; i++ {
				xdata = append(xdata, 2, 0, 0, 0, 4, byte(i>>8), byte(i))
			}
			// xref stream object itself
			xrefNum := 10 + numAliases
			xdata = append(xdata, 1, byte(x>>24), byte(x>>16), byte(x>>8), byte(x), 0, 0)
			fmt.Fprintf(&b, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n",
				xrefNum, size, len(xdata))
			b.Write(xdata)
			fmt.Fprintf(&b, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", x)

			doc, err := Open(b.Bytes(), Options{})
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			before := sec3Heap()
			for i := 0; i < numAliases; i++ {
				if doc.Resolve(Ref{10 + i, 0}) == nil {
					t.Fatalf("Resolve(%d 0 R) returned nil", 10+i)
				}
			}
			after := sec3Heap()
			doc.mu.Lock()
			cached := len(doc.cache)
			cacheBytes := doc.cacheBytes
			doc.mu.Unlock()
			runtime.KeepAlive(doc)

			deltaMiB := (after - before) >> 20
			t.Logf("%s: pdf=%d B, cached=%d/%d, cacheBytes=%d MiB, liveHeapDelta=%d MiB",
				name, b.Len(), cached, numAliases, cacheBytes>>20, deltaMiB)
			if cached > 10 {
				t.Errorf("d.cache retained %d copies of 8 MiB object (bypassed maxObjCacheBytes)", cached)
			}
			if after-before > 112<<20 {
				t.Errorf("live heap retained %d MiB (> 112 MiB)", deltaMiB)
			}
		})
	}

	payload := "(" + strings.Repeat("A", strBytes) + ")"
	// Nesting depth 9 (above old cutoff of 8, well below maxNesting=64).
	runCase(t, "depth9_array", strings.Repeat("[", 9)+payload+strings.Repeat("]", 9))
	// Array index 64 (above old cutoff of 64 elements).
	runCase(t, "index64_array", "["+strings.Repeat("null ", 64)+payload+"]")
	// Dict with >64 entries totaling >8 MiB.
	var dictObj strings.Builder
	dictObj.WriteString("<<")
	chunk := strings.Repeat("B", 100<<10)
	for i := 0; i < 100; i++ {
		fmt.Fprintf(&dictObj, " /k%d (%s)", i, chunk)
	}
	dictObj.WriteString(" >>")
	runCase(t, "wide_dict", dictObj.String())

	t.Run("depth_overflow_refused", func(t *testing.T) {
		var o Object = String("x")
		for i := 0; i < maxNesting+10; i++ {
			o = Array{o}
		}
		if got := approxObjBytes(o, maxObjCacheBytes/2); got <= maxObjCacheBytes/2 {
			t.Errorf("approxObjBytes on depth>%d = %d, want > %d", maxNesting+2, got, maxObjCacheBytes/2)
		}
	})
}
