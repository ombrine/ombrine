package pdfrender

// Regression tests for security review 3: PDF-2 (parsed-font cache bounded
// by entry count only, every font object decoding its own copy of a shared
// font program, padding retained) and PDF-3 (deadline and interrupt polled
// per 4096 operators, so a short stream of expensive paints ignores them).

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/pdfread"
)

func sec3Z(b []byte) []byte {
	var out bytes.Buffer
	w := zlib.NewWriter(&out)
	w.Write(b)
	w.Close()
	return out.Bytes()
}

// sec3PadTable returns ttf with an extra table of n zero bytes listed in
// its table directory (so truncating to the directory's extent keeps it).
func sec3PadTable(t *testing.T, ttf []byte, n int) []byte {
	nt := int(binary.BigEndian.Uint16(ttf[4:]))
	dirEnd := 12 + 16*nt
	if len(ttf) < dirEnd {
		t.Fatal("short font")
	}
	out := make([]byte, 0, len(ttf)+16+n)
	out = append(out, ttf[:12]...)
	binary.BigEndian.PutUint16(out[4:], uint16(nt+1))
	for i := 0; i < nt; i++ {
		rec := append([]byte(nil), ttf[12+16*i:28+16*i]...)
		binary.BigEndian.PutUint32(rec[8:], binary.BigEndian.Uint32(rec[8:])+16)
		out = append(out, rec...)
	}
	rec := make([]byte, 16)
	copy(rec, "zpad")
	binary.BigEndian.PutUint32(rec[8:], uint32(len(ttf)+16))
	binary.BigEndian.PutUint32(rec[12:], uint32(n))
	out = append(out, rec...)
	out = append(out, ttf[dirEnd:]...)
	return append(out, make([]byte, n)...)
}

// sec3FontDoc builds pages x fontsPerPage TrueType font objects; with
// shared they all use one FontFile2 stream, else one stream each (same
// bytes).
func sec3FontDoc(prog []byte, pages, fontsPerPage int, shared bool) []byte {
	stream := sec3Z(sec3Z(prog))
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("<< /Type /Catalog /Pages 2 0 R >>")
	add("")
	ffObj := fmt.Sprintf("<< /Length %d /Filter [/FlateDecode /FlateDecode] >>\nstream\n%s\nendstream", len(stream), stream)
	desc := 0
	if shared {
		ff := add(ffObj)
		desc = add(fmt.Sprintf("<< /Type /FontDescriptor /FontName /F /Flags 32 /FontFile2 %d 0 R >>", ff))
	}
	var kids []string
	for p := 0; p < pages; p++ {
		var fonts, content strings.Builder
		for k := 0; k < fontsPerPage; k++ {
			d := desc
			if !shared {
				ff := add(ffObj)
				d = add(fmt.Sprintf("<< /Type /FontDescriptor /FontName /F /Flags 32 /FontFile2 %d 0 R >>", ff))
			}
			n := add(fmt.Sprintf("<< /Type /Font /Subtype /TrueType /BaseFont /F /FontDescriptor %d 0 R >>", d))
			fmt.Fprintf(&fonts, "/F%d %d 0 R ", k, n)
			fmt.Fprintf(&content, "BT /F%d 12 Tf 10 %d Td (a) Tj ET ", k, 20+20*k)
		}
		c := add(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", content.Len(), content.String()))
		pg := add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] /Contents %d 0 R /Resources << /Font << %s>> >> >>", c, fonts.String()))
		kids = append(kids, fmt.Sprintf("%d 0 R", pg))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), pages)
	return buildPDF(objs, "")
}

func sec3Heap() int64 {
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc)
}

// sec3TextAll extracts the text of every page with the viewer's
// text-worker budget and returns the bytes the renderer retains.
func sec3TextAll(t *testing.T, file []byte) (int64, int) {
	doc, err := pdfread.Open(file, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(doc, Options{})
	before := sec3Heap()
	nruns := 0
	for i := 0; i < doc.NumPages(); i++ {
		bd := &pdfread.Budget{MaxDecoded: 128 << 20, MaxPixels: 64 << 20, Deadline: time.Now().Add(20 * time.Second)}
		runs, err := r.PageText(i, 0, bd)
		if err != nil {
			t.Logf("page %d: %v", i, err)
		}
		nruns += len(runs)
	}
	held := sec3Heap() - before
	runtime.KeepAlive(r)
	return held, nruns
}

func TestSec3FontCacheBytes(t *testing.T) {
	ttf, err := os.ReadFile("../pdffont/testdata/dejavusub.ttf")
	if err != nil {
		t.Skip(err)
	}
	const pages, perPage, padMiB = 8, 2, 12
	t.Run("shared program with trailing padding", func(t *testing.T) {
		prog := append(append([]byte{}, ttf...), make([]byte, padMiB<<20)...)
		held, runs := sec3TextAll(t, sec3FontDoc(prog, pages, perPage, true))
		t.Logf("%d font objects sharing one stream: renderer retains %d MiB, %d runs", pages*perPage, held>>20, runs)
		if runs != pages*perPage {
			t.Errorf("text runs %d, want %d", runs, pages*perPage)
		}
		if held > 24<<20 {
			t.Errorf("renderer retains %d MiB (padding kept, program decoded per font object)", held>>20)
		}
	})
	t.Run("distinct programs with a padded table", func(t *testing.T) {
		prog := sec3PadTable(t, ttf, padMiB<<20)
		held, runs := sec3TextAll(t, sec3FontDoc(prog, pages, perPage, false))
		t.Logf("%d distinct %d MiB font programs: renderer retains %d MiB, %d runs", pages*perPage, padMiB, held>>20, runs)
		if runs != pages*perPage {
			t.Errorf("text runs %d, want %d", runs, pages*perPage)
		}
		if held > maxFontCacheBytes+2*padMiB<<20 {
			t.Errorf("renderer retains %d MiB of font programs (cap %d MiB)", held>>20, maxFontCacheBytes>>20)
		}
	})
}

// sec3BigPage is a 3000 x 3000 pt page with blend-mode and shading
// resources.
func sec3BigPage(content string) []byte {
	return buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 3000 3000] /Contents 4 0 R /Resources << " +
			"/ExtGState << /GS << /BM /Luminosity /ca 0.5 /CA 0.5 >> >> " +
			"/Shading << /Sh1 << /ShadingType 3 /ColorSpace /DeviceRGB /Coords [1500 1500 0 1500 1500 2500] /Function << /FunctionType 2 /Domain [0 1] /C0 [1 1 0] /C1 [0 1 1] /N 1 >> /Extend [true true] >> >> >> >>",
		stream("", content),
	}, "")
}

func TestSec3RenderStopsPromptly(t *testing.T) {
	limit := 1500 * time.Millisecond // the deadline plus about one paint
	if raceBuild {
		limit *= 10
	}
	cases := []struct{ name, unit string }{
		{"blended full-page fill", "/GS gs 0 0 1 rg 0 0 3000 3000 re f\n"},
		{"blended radial shading", "/GS gs /Sh1 sh\n"},
	}
	for _, c := range cases {
		doc, err := pdfread.Open(sec3BigPage(strings.Repeat(c.unit, 60)), pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		r := New(doc, Options{})
		// 2000 x 2000 px
		opts := func(b *pdfread.Budget) RenderOptions { return RenderOptions{Scale: 2.0 / 3, Budget: b} }
		t.Run(c.name+"/deadline", func(t *testing.T) {
			b := &pdfread.Budget{MaxDecoded: 256 << 20, MaxPixels: 64 << 20, Deadline: time.Now().Add(150 * time.Millisecond)}
			t0 := time.Now()
			_, err := r.RenderPage(0, opts(b))
			el := time.Since(t0)
			t.Logf("render took %v (err %v)", el.Round(time.Millisecond), err)
			if el > limit {
				t.Errorf("render ran %v with a 150ms deadline", el.Round(time.Millisecond))
			}
		})
		t.Run(c.name+"/interrupt", func(t *testing.T) {
			var stop, polls atomic.Int64
			b := &pdfread.Budget{MaxDecoded: 256 << 20, MaxPixels: 64 << 20,
				Interrupt: func() bool { polls.Add(1); return stop.Load() != 0 }}
			time.AfterFunc(150*time.Millisecond, func() { stop.Store(1) })
			t0 := time.Now()
			_, err := r.RenderPage(0, opts(b))
			el := time.Since(t0)
			t.Logf("render took %v (err %v, %d polls)", el.Round(time.Millisecond), err, polls.Load())
			if el > limit {
				t.Errorf("render ran %v after an interrupt at 150ms", el.Round(time.Millisecond))
			}
		})
	}
}

// The paint-cost budget stops a page that paints far more device pixels
// than any real page (no deadline needed).
func TestSec3PaintBudget(t *testing.T) {
	doc, err := pdfread.Open(sec3BigPage(strings.Repeat("0 0 1 rg 0 0 3000 3000 re f\n", 400)), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := New(doc, Options{})
	b := &pdfread.Budget{MaxPaint: 50 << 20}
	img, err := r.RenderPage(0, RenderOptions{Scale: 1.0 / 3, Budget: b}) // 1000 x 1000 px
	if err == nil {
		t.Errorf("400 full-page fills of 1 M pixels charged nothing against a 50 M pixel paint budget")
	}
	if img == nil {
		t.Errorf("no partial bitmap")
	}
}
