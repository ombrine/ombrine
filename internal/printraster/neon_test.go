package printraster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"browser/pdfrender"
)

// FitDPI never returns a resolution whose bitmap is above the limits,
// however big the page (it used to stop lowering at 18 dpi).
func TestFitDPIHugePages(t *testing.T) {
	for _, c := range [][2]float64{{500000, 500000}, {14400, 14400}, {1e9, 10}, {10, 1e9}, {612, 792}, {200000, 300}} {
		for _, in := range []float64{72, 300, 1200} {
			d := FitDPI(c[0], c[1], in)
			w, h := math.Ceil(c[0]*d/72), math.Ceil(c[1]*d/72)
			if !(d > 0) || w*h > pdfrender.MaxRenderPixels || w > 1<<15 || h > 1<<15 {
				t.Errorf("FitDPI(%v, %v, %v) = %v: %vx%v px", c[0], c[1], in, d, w, h)
			}
		}
	}
	if d := FitDPI(612, 792, 300); d != 300 {
		t.Errorf("Letter at 300 dpi lowered to %v", d)
	}
}

func heavyPDF(ops int) []byte {
	var stream bytes.Buffer
	for i := 0; i < ops; i++ {
		stream.WriteString("0 0 1 1 re f\n")
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, 5)
	offs[1] = b.Len()
	b.WriteString("1 0 obj\n<< /Type /Catalog /Pages 2 0 R >>\nendobj\n")
	offs[2] = b.Len()
	b.WriteString("2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n")
	offs[3] = b.Len()
	b.WriteString("3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R >>\nendobj\n")
	offs[4] = b.Len()
	fmt.Fprintf(&b, "4 0 obj\n<< /Length %d >>\nstream\n", stream.Len())
	b.Write(stream.Bytes())
	b.WriteString("\nendstream\nendobj\n")
	xref := b.Len()
	b.WriteString("xref\n0 5\n0000000000 65535 f \n")
	for i := 1; i <= 4; i++ {
		fmt.Fprintf(&b, "%010d 00000 n \n", offs[i])
	}
	fmt.Fprintf(&b, "trailer\n<< /Size 5 /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", xref)
	return b.Bytes()
}

// Cancelling the context stops a page in the middle of rendering.
func TestRenderCancelMidPage(t *testing.T) {
	pdf := heavyPDF(1_500_000)
	full := time.Now()
	if err := RenderOpts(context.Background(), pdf, Options{DPI: 72}, func(Page) error { return nil }); err != nil {
		t.Fatal(err)
	}
	fullTime := time.Since(full)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(fullTime/10, cancel)
	start := time.Now()
	pages := 0
	err := RenderOpts(ctx, pdf, Options{DPI: 72}, func(Page) error { pages++; return nil })
	el := time.Since(start)
	if !errors.Is(err, context.Canceled) || pages != 0 {
		t.Fatalf("err=%v pages=%d (full render %v, cancelled one %v)", err, pages, fullTime, el)
	}
	if el > fullTime/2 {
		t.Errorf("cancelled render took %v of a full %v", el, fullTime)
	}
}
