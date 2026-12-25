package pdfrender

import (
	"bytes"
	"container/list"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

func sec4BuildPDF(objs []string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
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
	return b.Bytes()
}

// PDF-R1 [Critical]: 2^32 * 2^32 signed int64 overflow in decodeGrayMask
// bypassed MaxImagePixels and ChargePixels and entered a 2^64 loop.
func TestSec4DecodeGrayMaskOverflowNoHang(t *testing.T) {
	content := "q 100 0 0 100 0 0 cm /Im1 Do Q"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceGray /Mask 6 0 R /Length 1 >>\nstream\n\xff\nendstream",
		"<< /Type /XObject /Subtype /Image /Width 4294967296 /Height 4294967296 /ImageMask true /Length 1 >>\nstream\n\x00\nendstream",
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	done := make(chan error, 1)
	go func() {
		_, err := r.RenderPage(0, RenderOptions{
			Scale:  1,
			Budget: &pdfread.Budget{Deadline: time.Now().Add(500 * time.Millisecond)},
		})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil && strings.Contains(err.Error(), "panic") {
			t.Fatalf("unexpected panic error: %v", err)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("RenderPage hung on 2^32 x 2^32 decodeGrayMask integer overflow")
	}
}

// PDF-R2 [High]: 2^32 x 2^32 tilePaint integer overflow bypassed maxTilePixels
// and panicked image.NewRGBA.
func TestSec4TilePaintOverflowNoPanic(t *testing.T) {
	content := "/Pattern cs /P1 scn 0 0 100 100 re f"
	pat := "0 0 1 1 re f"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Pattern << /P1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		fmt.Sprintf("<< /Type /Pattern /PatternType 1 /PaintType 1 /TilingType 1 /BBox [0 0 1 1] /XStep 1 /YStep 1 /Matrix [4294967296 0 0 4294967296 0 0] /Length %d >>\nstream\n%s\nendstream", len(pat), pat),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	_, err = r.RenderPage(0, RenderOptions{Scale: 1, Budget: &pdfread.Budget{}})
	if err != nil && strings.Contains(err.Error(), "panic") {
		t.Fatalf("tilePaint overflow caused panic: %v", err)
	}
}

// PDF-R3 [High]: repeated indirect array references in Type 0 /W must not
// amplify unboundedly.
func TestSec4Type0WArrayAmplificationBounded(t *testing.T) {
	var arr strings.Builder
	arr.WriteByte('[')
	for i := 0; i < 4000; i++ {
		arr.WriteString("500 ")
	}
	arr.WriteByte(']')
	var wArr strings.Builder
	wArr.WriteByte('[')
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&wArr, "%d 7 0 R ", i)
	}
	wArr.WriteByte(']')
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		"<< /Length 22 >>\nstream\nBT /F1 12 Tf <0041> Tj ET\nendstream",
		"<< /Type /Font /Subtype /Type0 /BaseFont /F /Encoding /Identity-H /DescendantFonts [6 0 R] >>",
		fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /F /W %s >>", wArr.String()),
		arr.String(),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	f := r.loadFont(pdfread.Ref{Num: 5, Gen: 0}, &pdfread.Budget{})
	total := 0
	for _, cw := range f.cidWidths {
		total += len(cw.w)
	}
	t.Logf("Type 0 /W loaded %d total widths", total)
	if total > maxCMapEntries {
		t.Errorf("Type 0 /W total widths %d exceeds maxCMapEntries (%d)", total, maxCMapEntries)
	}
}

// PDF-R4 [High]: usecmap must respect maxCodespaces.
func TestSec4UseCMapCodespaceCap(t *testing.T) {
	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString("/Identity-H usecmap\n")
	}
	r := &Renderer{}
	c := r.parseCMap([]byte(sb.String()), 0)
	if len(c.spaces) > maxCodespaces {
		t.Errorf("usecmap produced %d codespaces, exceeding maxCodespaces (%d)", len(c.spaces), maxCodespaces)
	}
}

// PDF-R5 [High]: endbfrange array elements must count toward maxCMapEntries
// and fontCost, and FormFonts.build must not be O(65535 * len(bf)).
func TestSec4CMapBFRangeAndFormFontBounded(t *testing.T) {
	// 1. bfrange array element cap + cost accounting
	var sb strings.Builder
	sb.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	// 200 ranges each with 1000-element array = 200,000 entries (> maxCMapEntries=131072)
	var elemArr strings.Builder
	elemArr.WriteByte('[')
	for i := 0; i < 1000; i++ {
		elemArr.WriteString("<0041004200430044> ")
	}
	elemArr.WriteByte(']')
	arrStr := elemArr.String()
	for r := 0; r < 200; r++ {
		fmt.Fprintf(&sb, "1 beginbfrange\n<0000> <03E7> %s\nendbfrange\n", arrStr)
	}
	rnd := &Renderer{}
	cm := rnd.parseCMap([]byte(sb.String()), 0)
	totalElems := 0
	for _, br := range cm.bf {
		if len(br.arr) > 0 {
			totalElems += len(br.arr)
		} else {
			totalElems++
		}
	}
	if totalElems > maxCMapEntries {
		t.Errorf("bfrange parsed %d total array elements (> maxCMapEntries %d)", totalElems, maxCMapEntries)
	}
	f := &pdfFont{toUnicode: cm}
	if cost := f.fontCost(); cost < int64(totalElems)*16 {
		t.Errorf("fontCost()=%d severely undercounts %d bfrange elements", cost, totalElems)
	}

	// 2. FormFonts build speed with 40,000 bfchar entries
	var bfc strings.Builder
	bfc.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for base := 0; base < 40000; base += 100 {
		bfc.WriteString("100 beginbfchar\n")
		for k := 0; k < 100; k++ {
			c := base + k + 1
			fmt.Fprintf(&bfc, "<%04X> <%04X>\n", c, 0x0041+(c%26))
		}
		bfc.WriteString("endbfchar\n")
	}
	z := sec3Z([]byte(bfc.String()))
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Type /Font /Subtype /Type0 /BaseFont /F /Encoding /Identity-H /DescendantFonts [5 0 R] /ToUnicode 6 0 R >>",
		"<< /Type /Font /Subtype /CIDFontType2 /BaseFont /F >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(z), z),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	start := time.Now()
	_, _, _ = r.FormFonts().Encode(pdfread.Ref{Num: 4, Gen: 0}, "A")
	elapsed := time.Since(start)
	t.Logf("FormFonts.Encode with 40k bfchar took %v", elapsed)
	if elapsed > 500*time.Millisecond {
		t.Errorf("FormFonts.Encode took %v (O(65535*N) linear scan)", elapsed)
	}
}

// PDF-R6 [High]: PageText must not perform O(N^2) string concatenation.
func TestSec4PageTextLinearConcat(t *testing.T) {
	var cs bytes.Buffer
	cs.WriteString("BT /F1 10 Tf 10 10 Td\n")
	chunk := strings.Repeat("a", 30000)
	for i := 0; i < 4; i++ {
		fmt.Fprintf(&cs, "(%s) Tj\n", chunk)
	}
	cs.WriteString("ET\n")
	z := sec3Z(cs.Bytes())
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 1000 100] /Contents 4 0 R /Resources << /Font << /F1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(z), z),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	start := time.Now()
	runs, err := r.PageText(0, 0, &pdfread.Budget{})
	elapsed := time.Since(start)
	runtime.ReadMemStats(&m2)
	if err != nil {
		t.Fatalf("PageText: %v", err)
	}
	allocMiB := (m2.TotalAlloc - m1.TotalAlloc) >> 20
	t.Logf("PageText (120k chars, %d runs) took %v, allocated %d MiB", len(runs), elapsed, allocMiB)
	if allocMiB > 256 || elapsed > 1500*time.Millisecond {
		t.Errorf("PageText O(N^2) concat: took %v, allocated %d MiB", elapsed, allocMiB)
	}
}

// PDF-R7 [High]: per-pixel PS calculator in convertSamples must obey Budget.Deadline.
func TestSec4ConvertSamplesPSDeadline(t *testing.T) {
	// 5-component DeviceN bypasses color cache; tint transform runs 10,000 PS ops per pixel.
	var ps strings.Builder
	ps.WriteString("{ pop pop ")
	for i := 0; i < 5000; i++ {
		ps.WriteString("dup pop ")
	}
	ps.WriteString("}")
	psZ := sec3Z([]byte(ps.String()))
	// 200x200 x 5 bytes = 200,000 zero bytes -> 2 billion PS ops if unbudgeted.
	imgZ := sec3Z(make([]byte, 200*200*5))
	content := "q 200 0 0 200 0 0 cm /Im1 Do Q"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 200 /Height 200 /BitsPerComponent 8 /ColorSpace [/DeviceN [/A /B /C /D /E] /DeviceRGB 6 0 R] /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(imgZ), imgZ),
		fmt.Sprintf("<< /FunctionType 4 /Domain [0 1 0 1 0 1 0 1 0 1] /Range [0 1 0 1 0 1] /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(psZ), psZ),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	start := time.Now()
	_, err = r.RenderPage(0, RenderOptions{
		Scale:  1,
		Budget: &pdfread.Budget{Deadline: time.Now().Add(80 * time.Millisecond)},
	})
	elapsed := time.Since(start)
	t.Logf("convertSamples PS deadline: elapsed=%v err=%v", elapsed, err)
	if elapsed > 600*time.Millisecond {
		t.Errorf("convertSamples ignored deadline: took %v", elapsed)
	}
}

// PDF-R8 [High]: drawForm transparency groups and cached drawImage must charge ChargePaint.
func TestSec4ChargePaintFormAndCachedImage(t *testing.T) {
	// 1. Transparency group Form XObject
	var cs strings.Builder
	for i := 0; i < 60; i++ {
		cs.WriteString("/Fm1 Do\n")
	}
	objs1 := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 500 500] /Contents 4 0 R /Resources << /XObject << /Fm1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", cs.Len(), cs.String()),
		"<< /Type /XObject /Subtype /Form /BBox [0 0 500 500] /Group << /S /Transparency /K true >> /Length 0 >>\nstream\n\nendstream",
	}
	doc1, err := pdfread.Open(sec4BuildPDF(objs1), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open1: %v", err)
	}
	r1 := New(doc1, Options{})
	// 60 * 500 * 500 = 15,000,000 > MaxPaint 1,000,000
	_, err = r1.RenderPage(0, RenderOptions{Scale: 1, Budget: &pdfread.Budget{MaxPaint: 1_000_000}})
	if !errors.Is(err, pdfread.ErrBudget) {
		t.Errorf("drawForm transparency group bypassed MaxPaint: err=%v, want ErrBudget", err)
	}

	// 2. Cached 1x1 image drawn 60 times at 500x500
	var cs2 strings.Builder
	cs2.WriteString("q 500 0 0 500 0 0 cm\n")
	for i := 0; i < 60; i++ {
		cs2.WriteString("/Im1 Do\n")
	}
	cs2.WriteString("Q\n")
	objs2 := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 500 500] /Contents 4 0 R /Resources << /XObject << /Im1 5 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", cs2.Len(), cs2.String()),
		"<< /Type /XObject /Subtype /Image /Width 1 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceGray /Length 1 >>\nstream\n\x80\nendstream",
	}
	doc2, err := pdfread.Open(sec4BuildPDF(objs2), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open2: %v", err)
	}
	r2 := New(doc2, Options{})
	_, err = r2.RenderPage(0, RenderOptions{Scale: 1, Budget: &pdfread.Budget{MaxPaint: 1_000_000}})
	if !errors.Is(err, pdfread.ErrBudget) {
		t.Errorf("cached drawImage bypassed MaxPaint: err=%v, want ErrBudget", err)
	}
}

// PDF-R9 [Medium]: Type 4 shading decodeMesh must charge ops/budget during decoding.
func TestSec4MeshType4BudgetCharged(t *testing.T) {
	// 1-bit flag/coord/comp = 1+1+1+3 = 6 bits per vertex; 40,000 bytes -> ~53k vertices.
	meshZ := sec3Z(make([]byte, 40000))
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Shading << /Sh1 5 0 R >> >> >>",
		"<< /Length 7 >>\nstream\n/Sh1 sh\nendstream",
		fmt.Sprintf("<< /ShadingType 4 /ColorSpace /DeviceRGB /BBox [0 0 0 0] /BitsPerCoordinate 1 /BitsPerComponent 1 /BitsPerFlag 2 /Decode [0 1 0 1 0 1 0 1 0 1] /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(meshZ), meshZ),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	_, err = r.RenderPage(0, RenderOptions{Scale: 1, Budget: &pdfread.Budget{MaxOps: 5000}})
	if !errors.Is(err, pdfread.ErrBudget) {
		t.Errorf("Type 4 mesh with empty BBox bypassed MaxOps: err=%v, want ErrBudget", err)
	}
}

type denyMem struct{}

func (denyMem) Reserve(int64) bool { return false }
func (denyMem) Release(int64)      {}

// PDF-R10 [Medium]: a font rejected by cacheFontLocked (memory denied) must not
// allow uncharged glyph caching in chargeGlyph.
func TestSec4RejectedFontNoUnchargedGlyphs(t *testing.T) {
	r := &Renderer{
		opts:    Options{Memory: denyMem{}},
		fonts:   map[pdfread.Object]*pdfFont{},
		fontLRU: list.New(),
	}
	f := &pdfFont{}
	r.mu.Lock()
	cached := r.cacheFontLocked(pdfread.Ref{Num: 1, Gen: 0}, f)
	r.mu.Unlock()
	if cached {
		t.Fatal("expected cacheFontLocked to refuse when Memory denies")
	}
	if r.chargeGlyph(f, &glyph{uni: "A"}) {
		t.Errorf("chargeGlyph allowed uncharged glyph caching on a font rejected by cacheFontLocked")
	}
}

// Review finding #4: a single overlapping CMap range must not disable O(log N)
// bf lookup or restore the O(65535*N) CPU hang in FormFonts.build.
func TestSec4CMapOverlappingRangeAndFormFontBounded(t *testing.T) {
	var bfc strings.Builder
	bfc.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	// 40,000 disjoint bfchar entries...
	for base := 0; base < 40000; base += 100 {
		bfc.WriteString("100 beginbfchar\n")
		for k := 0; k < 100; k++ {
			c := base + k + 1
			fmt.Fprintf(&bfc, "<%04X> <%04X>\n", c, 0x0041+(c%26))
		}
		bfc.WriteString("endbfchar\n")
	}
	// ...plus an overlapping bfrange and duplicate bfchar (last-wins).
	bfc.WriteString("1 beginbfrange\n<0010> <0020> <0061>\nendbfrange\n")
	bfc.WriteString("1 beginbfrange\n<0015> <0017> <0041>\nendbfrange\n")
	bfc.WriteString("1 beginbfchar\n<0001> <005A>\nendbfchar\n")

	raw := []byte(bfc.String())
	rnd := &Renderer{}
	cm := rnd.parseCMap(raw, 0)
	if !cm.bfFast {
		t.Errorf("parseCMap with overlapping ranges left bfFast=false")
	}
	for _, tc := range []struct {
		code uint32
		want string
	}{
		{0x0001, "Z"},
		{0x0010, "a"},
		{0x0014, "e"},
		{0x0015, "A"},
		{0x0017, "C"},
		{0x0018, "i"},
		{0x0020, "q"},
	} {
		got, ok := cm.toUnicode(tc.code)
		if !ok || got != tc.want {
			t.Errorf("toUnicode(0x%04X) = (%q, %v), want (%q, true)", tc.code, got, ok, tc.want)
		}
	}

	z := sec3Z(raw)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Type /Font /Subtype /Type0 /BaseFont /F /Encoding /Identity-H /DescendantFonts [5 0 R] /ToUnicode 6 0 R >>",
		"<< /Type /Font /Subtype /CIDFontType2 /BaseFont /F >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(z), z),
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	r := New(doc, Options{})
	start := time.Now()
	codes, _, ok := r.FormFonts().Encode(pdfread.Ref{Num: 4, Gen: 0}, "Z")
	elapsed := time.Since(start)
	t.Logf("FormFonts.Encode with 40k overlapping bfchar took %v", elapsed)
	if !ok || len(codes) != 2 || codes[0] != 0x00 || codes[1] != 0x01 {
		t.Errorf("Encode(\"Z\") = (%x, %v), want (0001, true)", codes, ok)
	}
	if elapsed > 2*time.Second {
		t.Errorf("FormFonts.Encode took %v (> 2s)", elapsed)
	}
}

// Review-2 finding #3a: splitting a wide bfrange with a large dst across many
// overlapping bfchar entries must share dst via an offset rather than copying
// r.dst per split (preventing 512B -> 49 MiB amplification).
func TestSec4CMapSplitNoDstAmplification(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	// Wide bfrange with a 512-byte (256-uint16) dst ending in 0x0041 ('A').
	dstHex := strings.Repeat("0041", 256)
	fmt.Fprintf(&sb, "1 beginbfrange\n<0000> <FFFF> <%s>\nendbfrange\n", dstHex)
	// 30,000 even bfchar overrides split the wide range 30,000 times.
	for base := 0; base < 30000; base += 100 {
		sb.WriteString("100 beginbfchar\n")
		for k := 0; k < 100; k++ {
			c := (base + k) * 2
			fmt.Fprintf(&sb, "<%04X> <005A>\n", c)
		}
		sb.WriteString("endbfchar\n")
	}
	raw := []byte(sb.String())

	var m1, m2 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m1)
	rnd := &Renderer{}
	cm := rnd.parseCMap(raw, 0)
	runtime.ReadMemStats(&m2)

	t.Logf("split wide bfrange: len(bf)=%d, cm.bytes=%d KiB, TotalAlloc=%d MiB",
		len(cm.bf), cm.bytes>>10, (m2.TotalAlloc-m1.TotalAlloc)>>20)
	if cm.bytes > 512<<10 {
		t.Errorf("cm.bytes = %d KiB (> 512 KiB; sliceBFRange copied r.dst per split)", cm.bytes>>10)
	}
	if !cm.bfFast {
		t.Errorf("expected bfFast=true")
	}
	// Verify even codes use bfchar ('Z') and odd codes use the split wide bfrange
	// with the last UTF-16 code unit incremented by the code offset.
	if got, ok := cm.toUnicode(0x0002); !ok || got != "Z" {
		t.Errorf("toUnicode(0x0002) = (%q, %v), want (\"Z\", true)", got, ok)
	}
	wantOdd := strings.Repeat("A", 255) + string(rune(0x0041+5))
	if got, ok := cm.toUnicode(0x0005); !ok || got != wantOdd {
		t.Errorf("toUnicode(0x0005) len=%d ok=%v, want last rune %q", len(got), ok, rune(0x0041+5))
	}
	wantLate := strings.Repeat("A", 255) + string(rune(0x0041+0x1235))
	if got, ok := cm.toUnicode(0x1235); !ok || got != wantLate {
		t.Errorf("toUnicode(0x1235) len=%d ok=%v, want last rune %q", len(got), ok, rune(0x0041+0x1235))
	}
}

// Review-2 finding #3b: r.formFonts must enforce a byte budget and must not
// retain fonts refused by cacheFontLocked (noCache / Options.Memory).
func TestSec4FormFontsMemoryBounded(t *testing.T) {
	// 1. 16 Type 0 form fonts sharing a large ToUnicode CMap (20,000 128-byte
	// bfchar entries -> ~4.5 MiB per parsed font, ~72 MiB if all 16 retained).
	var sb strings.Builder
	sb.WriteString("1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	sb.WriteString("1 beginbfchar\n<0001> <0041>\nendbfchar\n")
	dst128 := strings.Repeat("0042", 64) // 128 bytes (64 uint16s)
	for base := 0; base < 20000; base += 100 {
		sb.WriteString("100 beginbfchar\n")
		for k := 0; k < 100; k++ {
			fmt.Fprintf(&sb, "<%04X> <%s>\n", 2+base+k, dst128)
		}
		sb.WriteString("endbfchar\n")
	}
	z := sec3Z([]byte(sb.String()))

	const nFonts = 16
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] >>",
		"<< /Type /Font /Subtype /CIDFontType2 /BaseFont /F >>",
		fmt.Sprintf("<< /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", len(z), z),
	}
	for i := 0; i < nFonts; i++ {
		objs = append(objs, "<< /Type /Font /Subtype /Type0 /BaseFont /F /Encoding /Identity-H /DescendantFonts [4 0 R] /ToUnicode 5 0 R >>")
	}
	doc, err := pdfread.Open(sec4BuildPDF(objs), pdfread.Options{})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	r := New(doc, Options{})
	for i := 0; i < nFonts; i++ {
		ref := pdfread.Ref{Num: 6 + i, Gen: 0}
		codes, _, ok := r.FormFonts().Encode(ref, "A")
		if !ok || len(codes) != 2 || codes[0] != 0 || codes[1] != 1 {
			t.Fatalf("font %d Encode(\"A\") = (%x, %v), want (0001, true)", i, codes, ok)
		}
	}
	r.mu.Lock()
	cachedCount := len(r.formFonts)
	cachedBytes := r.formFontBytes
	r.mu.Unlock()
	t.Logf("after %d large form fonts (~4.5 MiB each): len(r.formFonts)=%d, formFontBytes=%d MiB", nFonts, cachedCount, cachedBytes>>20)
	if cachedCount >= nFonts {
		t.Errorf("r.formFonts cached all %d large fonts without byte eviction", cachedCount)
	}
	if cachedBytes > maxFormFontBytes {
		t.Errorf("r.formFontBytes = %d (> maxFormFontBytes %d)", cachedBytes, maxFormFontBytes)
	}
	r.Flush()
	r.mu.Lock()
	afterFlushCount := len(r.formFonts)
	afterFlushBytes := r.formFontBytes
	r.mu.Unlock()
	if afterFlushCount != 0 || afterFlushBytes != 0 {
		t.Errorf("Flush left formFonts=%d, formFontBytes=%d", afterFlushCount, afterFlushBytes)
	}

	// 2. A font refused by Options.Memory (noCache) must still encode on demand
	// without being retained in r.formFonts.
	rDeny := New(doc, Options{Memory: denyMem{}})
	codes, _, ok := rDeny.FormFonts().Encode(pdfread.Ref{Num: 6, Gen: 0}, "A")
	if !ok || len(codes) != 2 || codes[0] != 0 || codes[1] != 1 {
		t.Fatalf("denyMem Encode(\"A\") = (%x, %v), want (0001, true)", codes, ok)
	}
	rDeny.mu.Lock()
	denyCount := len(rDeny.formFonts)
	rDeny.mu.Unlock()
	if denyCount != 0 {
		t.Errorf("r.formFonts retained %d font(s) despite Options.Memory denying cache", denyCount)
	}
}
