package engine

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/url"
	"strings"
	"testing"
	"time"
)

func printDataURL(body string) string {
	return "data:text/html," + url.PathEscape(body)
}

func longDoc(paras int) string {
	var sb strings.Builder
	sb.WriteString(`<!doctype html><title>Print test</title><style>body{font:16px/20px sans-serif}</style>`)
	for i := 0; i < paras; i++ {
		fmt.Fprintf(&sb, "<p>Paragraph %d: the quick brown fox jumps over the lazy dog, again and again, to fill the page.</p>", i)
	}
	return sb.String()
}

func TestPrintPreviewPages(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load(printDataURL(longDoc(120)))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	imgs, info, err := tp.PrintPreview(ctx, PrintSettings{HeaderFooter: true}, 0.5, 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Pages < 3 || len(imgs) != info.Pages {
		t.Fatalf("pages %d, images %d", info.Pages, len(imgs))
	}
	if info.PageWidth != PaperLetterW || info.PageHeight != PaperLetterH {
		t.Errorf("page size %vx%v", info.PageWidth, info.PageHeight)
	}
	if info.Title != "Print test" {
		t.Errorf("title %q", info.Title)
	}
	// the first page has ink in the content area
	img := imgs[0]
	dark := 0
	for y := img.Rect.Min.Y; y < img.Rect.Max.Y; y++ {
		for x := img.Rect.Min.X; x < img.Rect.Max.X; x++ {
			if img.RGBAAt(x, y).R < 128 {
				dark++
			}
		}
	}
	if dark < 100 {
		t.Errorf("first page looks blank (%d dark pixels)", dark)
	}
	// the screen rendering is back to screen media afterwards
	tp.do(func(d *Doc) {
		if d.ds.printMedia != nil {
			t.Errorf("print media still set")
		}
	})
}

func TestPrintToPDF(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load(printDataURL(longDoc(80) + `<p><a href="https://example.com/">a link</a></p>`))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	out, info, err := tp.PrintToPDF(ctx, PrintSettings{PaperWidth: PaperA4W, PaperHeight: PaperA4H})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.HasPrefix(out, []byte("%PDF-")) || !bytes.Contains(out, []byte("%%EOF")) {
		t.Fatalf("not a PDF: %q", out[:min(len(out), 20)])
	}
	if n := bytes.Count(out, []byte("/Type /Page\n")) + bytes.Count(out, []byte("/Type /Page ")) + bytes.Count(out, []byte("/Type/Page")); n == 0 {
		t.Logf("page objects not found by simple scan (format may differ)")
	}
	if info.Pages < 2 {
		t.Errorf("pages = %d", info.Pages)
	}
	if !bytes.Contains(out, []byte("https://example.com/")) {
		t.Errorf("link annotation missing")
	}
}

func TestPrintForcedBreaksAndRanges(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load(printDataURL(`<div>one</div><div style="break-before:page">two</div><div style="break-before:page">three</div>`))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, info, err := tp.PrintPreview(ctx, PrintSettings{}, 0.25, 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Pages != 3 {
		t.Fatalf("pages = %d, want 3", info.Pages)
	}
	imgs, info, err := tp.PrintPreview(ctx, PrintSettings{PageRanges: "2-"}, 0.25, 0)
	if err != nil || len(imgs) != 2 || len(info.Selected) != 2 || info.Selected[0] != 1 {
		t.Fatalf("ranges: %v %v %v", err, len(imgs), info.Selected)
	}
	if _, _, err := tp.PrintPreview(ctx, PrintSettings{PageRanges: "7"}, 0.25, 0); err == nil {
		t.Errorf("out of range page accepted")
	}
}

func TestPrintMediaAndPageRule(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load(printDataURL(`<style>@media print{.scr{display:none}} @page{size:A5 landscape;margin:0}</style>
<div class=scr style="height:5000px">screen only</div><p>printed</p>`))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	_, info, err := tp.PrintPreview(ctx, PrintSettings{PreferCSSPageSize: true}, 0.25, 0)
	if err != nil {
		t.Fatal(err)
	}
	if info.Pages != 1 {
		t.Errorf("pages = %d, want 1 (screen-only block hidden)", info.Pages)
	}
	if info.PageWidth < info.PageHeight || math.Abs(info.PageWidth-PaperA5H) > 0.5 {
		t.Errorf("page size %vx%v, want A5 landscape", info.PageWidth, info.PageHeight)
	}
}

func TestPrintEvents(t *testing.T) {
	opened := make(chan struct{}, 4)
	tp := newWebPage(t, func(c *Config) { c.OnPrint = func() { opened <- struct{}{} } })
	tp.load(printDataURL(`<script>
addEventListener('beforeprint',()=>console.log('before:'+matchMedia('print').matches));
addEventListener('afterprint',()=>console.log('after:'+matchMedia('print').matches));
matchMedia('print').addEventListener('change', e=>console.log('mq:'+e.matches));
</script>`))
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	if _, _, err := tp.PrintPreview(ctx, PrintSettings{}, 0.25, 0); err != nil {
		t.Fatal(err)
	}
	tp.waitFor("print events", func(d *Doc) bool {
		return tp.logs.has("log before:false") && tp.logs.has("log mq:true") && tp.logs.has("log mq:false") && tp.logs.has("log after:false")
	})
	tp.Eval(`window.print()`)
	select {
	case <-opened:
	case <-time.After(testTimeout):
		t.Fatal("window.print() did not reach OnPrint")
	}
	// a second call right away is throttled
	tp.Eval(`window.print()`)
	tp.idle()
	select {
	case <-opened:
		t.Errorf("print() not throttled")
	default:
	}
}
