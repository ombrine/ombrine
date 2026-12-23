package pdfrender

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"browser/pdfread"
)

// readPBM reads a binary PBM (P4): rows packed MSB first, 1 = black.
func readPBM(t *testing.T, path string) (w, h int, bits []byte) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Skip(err)
	}
	r := bufio.NewReader(bytes.NewReader(data))
	var fields []int
	var magic string
	for len(fields) < 2 {
		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal("bad pbm")
		}
		if line[0] == '#' {
			continue
		}
		if magic == "" {
			magic = line[:2]
			line = line[2:]
		}
		var a, b int
		if n, _ := fmt.Sscan(line, &a, &b); n == 2 {
			fields = append(fields, a, b)
		}
	}
	rest, _ := io.ReadAll(r)
	return fields[0], fields[1], rest
}

// TestCCITTImage renders a Group 4 image through CCITTFaxDecode and
// compares it with the reference bitmap.
func TestCCITTImage(t *testing.T) {
	w, h, want := readPBM(t, "../pdfread/ccitt/testdata/page.pbm")
	g4, err := os.ReadFile("../pdfread/ccitt/testdata/page-tiffg4.bin")
	if err != nil {
		t.Skip(err)
	}
	data := pageDocSized(w, h, fmt.Sprintf("q %d 0 0 %d 0 0 cm /Im Do Q", w, h), "<< /XObject << /Im 5 0 R >> >>",
		stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width %d /Height %d /ImageMask false /ColorSpace /DeviceGray /BitsPerComponent 1 /Filter /CCITTFaxDecode /DecodeParms << /K -1 /Columns %d /Rows %d >>", w, h, w, h), string(g4)))
	img := render(t, data, 1)
	stride := (w + 7) / 8
	bad := 0
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			black := want[y*stride+x/8]>>(7-uint(x%8))&1 == 1
			p := px(img, x, y)
			if black != (p[0] < 128) {
				bad++
			}
		}
	}
	if bad > w*h/1000 {
		t.Errorf("%d of %d pixels differ", bad, w*h)
	}
}

// TestJPXImage renders the JPEG 2000 samples of pdfread/jpx.
func TestJPXImage(t *testing.T) {
	files, _ := filepath.Glob("../pdfread/jpx/testdata/*.jp2")
	if len(files) == 0 {
		t.Skip("no JPX test files")
	}
	for _, f := range files {
		j, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		data := pageDoc("q 100 0 0 100 0 0 cm /Im Do Q", "<< /XObject << /Im 5 0 R >> >>",
			stream("/Type /XObject /Subtype /Image /Width 1 /Height 1 /Filter /JPXDecode", string(j)))
		d, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		img, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1})
		if err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		// something other than the white page was drawn
		drawn := false
		for i := 0; i < len(img.Pix) && !drawn; i += 4 {
			drawn = img.Pix[i] < 250 || img.Pix[i+1] < 250 || img.Pix[i+2] < 250
		}
		if !drawn {
			t.Errorf("%s: blank render", filepath.Base(f))
		}
	}
}

func pageDocSized(w, h int, content, resources string, extra ...string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents 4 0 R /Resources %s >>", w, h, resources),
		stream("", content),
	}
	return buildPDF(append(objs, extra...), "")
}

// TestJBIG2Corpus renders the PDFs written by pdfread/jbig2's
// TestExportOracleCorpus (PDFRENDER_JBIG2DIR, dev only) and compares
// them with the expected bitmaps (polarity, globals, partial pages).
func TestJBIG2Corpus(t *testing.T) {
	dir := os.Getenv("PDFRENDER_JBIG2DIR")
	if dir == "" {
		t.Skip("PDFRENDER_JBIG2DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.pdf"))
	bad := 0
	for _, f := range files {
		data, _ := os.ReadFile(f)
		w, h, want := readPBM(t, f[:len(f)-4]+".want.pbm")
		d, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			t.Errorf("%s: %v", f, err)
			continue
		}
		g, _ := New(d, Options{}).Geometry(0, 0)
		scale := float64(w) / g.W
		img, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: scale})
		if err != nil || img == nil {
			t.Errorf("%s: %v", filepath.Base(f), err)
			continue
		}
		if img.Rect.Dx() != w || img.Rect.Dy() != h {
			t.Errorf("%s: %v, want %dx%d", filepath.Base(f), img.Rect, w, h)
			continue
		}
		stride := (w + 7) / 8
		diff := 0
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				black := want[y*stride+x/8]>>(7-uint(x%8))&1 == 1
				if black != (px(img, x, y)[0] < 128) {
					diff++
				}
			}
		}
		if diff > w*h/200 {
			bad++
			t.Errorf("%s: %d of %d pixels differ", filepath.Base(f), diff, w*h)
		}
	}
	t.Logf("%d files, %d differ", len(files), bad)
}
