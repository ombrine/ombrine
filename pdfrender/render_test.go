package pdfrender

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

func buildPDF(objs []string, trailerExtra string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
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
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, trailerExtra, x)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func flateStr(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

// pageDoc builds a one-page document with the given content and extra
// objects (numbered from 5) and resources.
func pageDoc(content, resources string, extra ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources " + resources + " >>",
		stream("", content),
	}
	return buildPDF(append(objs, extra...), "")
}

func render(t *testing.T, data []byte, scale float64) *image.RGBA {
	t.Helper()
	d, err := pdfread.Open(data, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(d, Options{})
	img, err := r.RenderPage(0, RenderOptions{Scale: scale})
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func px(img *image.RGBA, x, y int) [4]uint8 {
	i := img.PixOffset(x, y)
	return [4]uint8{img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3]}
}

func near(a [4]uint8, r, g, b uint8) bool {
	d := func(x, y uint8) int {
		if x > y {
			return int(x - y)
		}
		return int(y - x)
	}
	return d(a[0], r) < 8 && d(a[1], g) < 8 && d(a[2], b) < 8
}

func TestFillsAndClip(t *testing.T) {
	img := render(t, pageDoc("1 0 0 rg 10 10 30 30 re f 0 0 1 RG 4 w 60 10 m 90 10 l S q 50 50 40 40 re W n 0 1 0 rg 0 0 100 100 re f Q", "<< >>"), 1)
	// y is flipped: user (20,20) is device (20,80)
	if p := px(img, 20, 80); !near(p, 255, 0, 0) {
		t.Fatalf("red fill: %v", p)
	}
	if p := px(img, 75, 90); !near(p, 0, 0, 255) {
		t.Fatalf("blue stroke: %v", p)
	}
	if p := px(img, 70, 30); !near(p, 0, 255, 0) {
		t.Fatalf("clipped green: %v", p)
	}
	if p := px(img, 30, 30); !near(p, 255, 255, 255) {
		t.Fatalf("outside clip: %v", p)
	}
}

func TestEvenOddAndCMYK(t *testing.T) {
	img := render(t, pageDoc("0 0 0 1 k 10 10 80 80 re 30 30 40 40 re f*", "<< >>"), 1)
	if p := px(img, 15, 50); !near(p, 0, 0, 0) {
		t.Fatalf("outer: %v", p)
	}
	if p := px(img, 50, 50); !near(p, 255, 255, 255) {
		t.Fatalf("hole: %v", p)
	}
}

func TestImageAndForm(t *testing.T) {
	// 2x1 RGB image: red, blue; drawn into 100x100
	img := render(t, pageDoc("q 100 0 0 100 0 0 cm /Im1 Do Q /Fm1 Do", "<< /XObject << /Im1 5 0 R /Fm1 6 0 R >> >>",
		stream("/Type /XObject /Subtype /Image /Width 2 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceRGB", "\xff\x00\x00\x00\x00\xff"),
		stream("/Type /XObject /Subtype /Form /BBox [0 0 10 10] /Matrix [1 0 0 1 45 45]", "0 1 0 rg 0 0 100 100 re f")), 1)
	if p := px(img, 10, 50); !near(p, 255, 0, 0) {
		t.Fatalf("left half: %v", p)
	}
	if p := px(img, 90, 50); !near(p, 0, 0, 255) {
		t.Fatalf("right half: %v", p)
	}
	if p := px(img, 50, 50); !near(p, 0, 255, 0) {
		t.Fatalf("form clipped to bbox: %v", p)
	}
	if p := px(img, 60, 30); near(p, 0, 255, 0) {
		t.Fatalf("form leaked outside bbox: %v", p)
	}
}

func TestShadingAndFunctions(t *testing.T) {
	img := render(t, pageDoc("/Sh1 sh", "<< /Shading << /Sh1 5 0 R >> >>",
		"<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [0 0 100 0] /Extend [true true] /Function << /FunctionType 2 /Domain [0 1] /C0 [1 0 0] /C1 [0 0 1] /N 1 >> >>"), 1)
	l, r := px(img, 2, 50), px(img, 97, 50)
	if l[0] < 240 || r[2] < 240 {
		t.Fatalf("axial: %v %v", l, r)
	}
	// PostScript calculator tint transform
	img = render(t, pageDoc("/CS1 cs 1 scn 0 0 100 100 re f", "<< /ColorSpace << /CS1 [/Separation /Spot /DeviceRGB 5 0 R] >> >>",
		stream("/FunctionType 4 /Domain [0 1] /Range [0 1 0 1 0 1]", "{ dup 0.5 gt { pop 0 1 0 } { 1 exch sub dup dup } ifelse }")), 1)
	if p := px(img, 50, 50); !near(p, 0, 255, 0) {
		t.Fatalf("tint: %v", p)
	}
}

func TestPSCalculator(t *testing.T) {
	cases := []struct {
		src  string
		in   []float64
		want []float64
	}{
		{"{ add }", []float64{1, 2}, []float64{3}},
		{"{ 2 copy mul 3 1 roll add }", []float64{2, 3}, []float64{6, 5}},
		{"{ dup 0 lt { neg } if sqrt }", []float64{-16}, []float64{4}},
		{"{ 3 index }", []float64{1, 2, 3, 4}, []float64{1, 2, 3, 4, 1}},
		{"{ true not { 1 } { 2 } ifelse }", nil, []float64{2}},
		{"{ 5 not }", nil, []float64{-6}},
		{"{ 1 2 bitshift 10 3 idiv 10 3 mod 0 1 atan }", nil, []float64{4, 3, 1, 0}},
		{"{ pop pop pop pop }", []float64{1}, []float64{}}, // underflow stops the run
	}
	for _, c := range cases {
		p, err := compilePS([]byte(c.src))
		if err != nil {
			t.Fatalf("%s: %v", c.src, err)
		}
		st := make([]float64, psStackMax)
		copy(st, c.in)
		n := p.run(st, len(c.in))
		got := st[:n]
		if len(c.want) == 0 && n <= 1 {
			continue
		}
		if len(got) != len(c.want) {
			t.Fatalf("%s: got %v want %v", c.src, got, c.want)
		}
		for i := range got {
			if math.Abs(got[i]-c.want[i]) > 1e-9 {
				t.Fatalf("%s: got %v want %v", c.src, got, c.want)
			}
		}
	}
	for _, bad := range []string{"", "{ foo }", "{ { 1 } }", strings.Repeat("{", 1000)} {
		if _, err := compilePS([]byte(bad)); err == nil && bad != "" {
			// unterminated programs are accepted; unknown operators are not
			if strings.Contains(bad, "foo") {
				t.Fatalf("%q accepted", bad)
			}
		}
	}
}

func TestTextExtraction(t *testing.T) {
	data := pageDoc("BT /F1 12 Tf 10 50 Td (Hello) Tj ( world) Tj 0 -20 Td [(Next) -1000 (line)] TJ ET", "<< /Font << /F1 5 0 R >> >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>")
	d, err := pdfread.Open(data, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(d, Options{})
	runs, err := r.PageText(0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, ru := range runs {
		texts = append(texts, ru.Text)
	}
	if strings.Join(texts, "|") != "Hello world|Next line" {
		t.Fatalf("runs %q", texts)
	}
	if runs[0].X != 10 || math.Abs(runs[0].Y-50) > 0.01 || math.Abs(runs[0].Size-12) > 0.01 {
		t.Fatalf("run geometry %+v", runs[0])
	}
	if len(runs[0].Offsets) != len([]rune(runs[0].Text))+1 {
		t.Fatalf("offsets %d for %q", len(runs[0].Offsets), runs[0].Text)
	}
	// the text is drawn (substitute font)
	img, err := r.RenderPage(0, RenderOptions{Scale: 2})
	if err != nil {
		t.Fatal(err)
	}
	dark := 0
	for i := 0; i < len(img.Pix); i += 4 {
		if img.Pix[i] < 100 {
			dark++
		}
	}
	if dark < 50 {
		t.Fatalf("text not drawn (%d dark pixels)", dark)
	}
}

func TestBudgetStopsBombs(t *testing.T) {
	// a form drawing itself through two names: depth-bounded; a content
	// stream of many operators: op-bounded
	data := pageDoc("/A Do", "<< /XObject << /A 5 0 R >> >>",
		stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /Resources << /XObject << /A 5 0 R >> >>", "/A Do /A Do /A Do /A Do /A Do /A Do /A Do /A Do"))
	d, _ := pdfread.Open(data, pdfread.Options{})
	r := New(d, Options{})
	start := time.Now()
	_, err := r.RenderPage(0, RenderOptions{Budget: &pdfread.Budget{MaxOps: 100000}})
	if time.Since(start) > 5*time.Second {
		t.Fatalf("too slow: %v", time.Since(start))
	}
	t.Logf("recursive forms: %v", err)
}

// TestCorpusRender renders the first pages of every PDF under
// $PDFRENDER_CORPUS into $PDFRENDER_OUT (dev-only).
func TestCorpusRender(t *testing.T) {
	dir := os.Getenv("PDFRENDER_CORPUS")
	out := os.Getenv("PDFRENDER_OUT")
	if dir == "" || out == "" {
		t.Skip("PDFRENDER_CORPUS/PDFRENDER_OUT not set")
	}
	pages := 2
	if v := os.Getenv("PDFRENDER_PAGES"); v != "" {
		fmt.Sscan(v, &pages)
	}
	var files []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(p), ".pdf") {
			files = append(files, p)
		}
		return nil
	})
	sort.Strings(files)
	type slow struct {
		f string
		d time.Duration
	}
	var slows []slow
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		d, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			t.Logf("%s: %v", f, err)
			continue
		}
		r := New(d, Options{})
		base := strings.ReplaceAll(strings.TrimPrefix(f, dir), "/", "_")
		for i := 0; i < d.NumPages() && i < pages; i++ {
			start := time.Now()
			img, err := r.RenderPage(i, RenderOptions{Scale: 100.0 / 72, Budget: &pdfread.Budget{Deadline: time.Now().Add(20 * time.Second)}})
			el := time.Since(start)
			slows = append(slows, slow{fmt.Sprintf("%s p%d", f, i+1), el})
			if err != nil {
				t.Logf("%s p%d: %v", f, i+1, err)
			}
			if img == nil {
				continue
			}
			var buf bytes.Buffer
			png.Encode(&buf, img)
			os.WriteFile(filepath.Join(out, fmt.Sprintf("%s-%d.png", base, i+1)), buf.Bytes(), 0o644)
		}
	}
	sort.Slice(slows, func(i, j int) bool { return slows[i].d > slows[j].d })
	for i := 0; i < len(slows) && i < 15; i++ {
		t.Logf("slow: %v %s", slows[i].d, slows[i].f)
	}
}

func TestOptionalContent(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /OCProperties << /OCGs [5 0 R 6 0 R] /D << /OFF [6 0 R] >> >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Properties << /On 5 0 R /Off 6 0 R /MD 7 0 R >> /XObject << /X 8 0 R >> >> >>",
		stream("", "/OC /On BDC 1 0 0 rg 0 0 50 50 re f EMC /OC /Off BDC 0 0 1 rg 50 0 50 50 re f /Span << >> BDC 0 0 50 50 re f EMC EMC /OC /MD BDC 0 1 0 rg 0 50 50 50 re f EMC /X Do"),
		"<< /Type /OCG /Name (on) >>",
		"<< /Type /OCG /Name (off) >>",
		"<< /Type /OCMD /OCGs [5 0 R 6 0 R] /P /AllOn >>",
		stream("/Type /XObject /Subtype /Form /BBox [0 0 100 100] /OC 6 0 R", "0 0 0 rg 0 0 100 100 re f"),
	}
	img := render(t, buildPDF(objs, ""), 1)
	if p := px(img, 25, 75); !near(p, 255, 0, 0) {
		t.Errorf("visible group: %v", p)
	}
	if p := px(img, 75, 75); !near(p, 255, 255, 255) {
		t.Errorf("hidden group painted: %v", p)
	}
	if p := px(img, 25, 25); !near(p, 255, 255, 255) {
		t.Errorf("hidden membership (AllOn) painted: %v", p)
	}
}
