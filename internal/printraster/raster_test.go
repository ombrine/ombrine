package printraster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
)

func testPDF(pages int, w, h int) []byte {
	content := fmt.Sprintf("0 0 0 rg 0 %d %d %d re f", h/2, w/2, h/2) // black top-left quarter
	var objs []string
	kids := ""
	for i := 0; i < pages; i++ {
		kids += fmt.Sprintf("%d 0 R ", 3+i)
	}
	objs = append(objs, "<< /Type /Catalog /Pages 2 0 R >>", fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", kids, pages))
	cref := 3 + pages
	for i := 0; i < pages; i++ {
		objs = append(objs, fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 %d %d] /Contents %d 0 R >>", w, h, cref))
	}
	objs = append(objs, fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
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

func TestFitDPI(t *testing.T) {
	if d := FitDPI(612, 792, 300); d != 300 {
		t.Error(d)
	}
	if d := FitDPI(72, 72, 5000); d != MaxDPI {
		t.Error(d)
	}
	if d := FitDPI(612, 792, 10); d != MinDPI {
		t.Error(d)
	}
	// a 50-inch page at 600 dpi would be 900M pixels: lowered
	d := FitDPI(3600, 3600, 600)
	if px := (3600 * d / 72) * (3600 * d / 72); d >= 600 || px > 64<<20 {
		t.Error(d, px)
	}
}

func TestRender(t *testing.T) {
	var got []Page
	err := Render(context.Background(), testPDF(2, 144, 72), 72, func(p Page) error {
		got = append(got, p)
		return nil
	})
	if err != nil || len(got) != 2 {
		t.Fatal(len(got), err)
	}
	p := got[0]
	if p.Img.Rect.Dx() != 144 || p.Img.Rect.Dy() != 72 || p.NPages != 2 || p.Index != 0 {
		t.Fatalf("%v %+v", p.Img.Rect, p)
	}
	if p.Img.Pix[(5*p.Img.Stride)+5*4] > 10 || p.Img.Pix[(60*p.Img.Stride)+130*4] < 245 {
		t.Fatal("content")
	}
	// Portrait turns the landscape page: the black corner goes bottom-left
	got = nil
	err = RenderOpts(context.Background(), testPDF(1, 144, 72), Options{DPI: 72, Portrait: true}, func(p Page) error {
		got = append(got, p)
		return nil
	})
	if err != nil || len(got) != 1 {
		t.Fatal(err)
	}
	p = got[0]
	if p.Img.Rect.Dx() != 72 || p.Img.Rect.Dy() != 144 || p.WPt != 72 || p.HPt != 144 {
		t.Fatalf("%v %+v", p.Img.Rect, p)
	}
	if p.Img.Pix[(140*p.Img.Stride)+5*4] > 10 || p.Img.Pix[(5*p.Img.Stride)+5*4] < 245 {
		t.Fatal("rotation")
	}
	// errors stop it; garbage is an error, never a panic
	stop := errors.New("stop")
	if err := Render(context.Background(), testPDF(3, 72, 72), 72, func(Page) error { return stop }); err != stop {
		t.Fatal(err)
	}
	if err := Render(context.Background(), []byte("not a pdf"), 72, func(Page) error { return nil }); err == nil {
		t.Fatal("garbage accepted")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Render(ctx, testPDF(1, 72, 72), 72, func(Page) error { return nil }); err == nil {
		t.Fatal("canceled render ran")
	}
}
