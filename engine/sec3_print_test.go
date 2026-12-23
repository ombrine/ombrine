package engine

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Security review 3, print (PS-2, PS-4, PS-5).

// PS-4: preview bitmaps are bounded per page and in total, also for a
// huge @page size (the UI asks for its thumbnail scale of the dialog's
// paper; before the fix: 30 bitmaps of 3387x3387 = 1.3 GiB).
func TestSec3PreviewBitmapBudget(t *testing.T) {
	tp := newWebPage(t)
	var sb strings.Builder
	sb.WriteString(`<!doctype html><title>big</title><style>@page{size:50in 50in;margin:0}</style><body>`)
	for i := 0; i < 12; i++ {
		fmt.Fprintf(&sb, `<div style="break-after:page">p%d</div>`, i)
	}
	s := newServer(t, map[string]string{"/p": sb.String()})
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	imgs, info, err := tp.PrintPreview(ctx, PrintSettings{PaperWidth: PaperA4W, PaperHeight: PaperA4H, PreferCSSPageSize: true}, 560/PaperA4W, 30)
	if err != nil {
		t.Fatal(err)
	}
	total := 0
	for _, im := range imgs {
		px := im.Rect.Dx() * im.Rect.Dy()
		if px > 4<<20+2*(im.Rect.Dx()+im.Rect.Dy()) || im.Rect.Dx() > 2400 {
			t.Fatalf("preview bitmap %dx%d exceeds the per-page budget", im.Rect.Dx(), im.Rect.Dy())
		}
		total += len(im.Pix)
	}
	if total > 192<<20 {
		t.Fatalf("preview holds %d MiB of bitmaps", total>>20)
	}
	if info.Pages != 12 || len(imgs) == 0 {
		t.Fatalf("pages=%d images=%d", info.Pages, len(imgs))
	}
}

// PS-4: the aggregate budget cuts the number of pages, never below one.
func TestSec3PreviewScaleClamp(t *testing.T) {
	if s := previewScale(50*96, 50*96, 1.34); 50*96*s > maxPreviewW+1e-6 || (50*96*s)*(50*96*s) > maxPreviewPixels+1 {
		t.Errorf("scale %v for a 50in page", s)
	}
	if s := previewScale(PaperA4W, PaperA4H, 0.7); s != 0.7 {
		t.Errorf("A4 thumbnail scale changed to %v", s)
	}
	if s := previewScale(96, 100*96, 2); (96*s)*(100*96*s) > maxPreviewPixels+1 {
		t.Errorf("tall page scale %v", s)
	}
}

// PS-5: page links with schemes a web page cannot navigate to are not
// written into the PDF.
func TestSec3PDFLinkSchemes(t *testing.T) {
	tp := newWebPage(t)
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>links</title><body style="font:20px sans-serif">
<p><a href="file:///etc/passwd">local file</a></p>
<p><a href="file://attacker.example/share/doc.docx">unc</a></p>
<p><a href="ftp://ftp.example/x">ftp</a></p>
<p><a href="tel:+123">tel</a></p>
<p><a href="https://ok.example/a">web</a></p>
<p><a href="mailto:a@example.org">mail</a></p>
<p><a id="x" href="#x">frag</a></p>`})
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	out, _, err := tp.PrintToPDF(ctx, PrintSettings{})
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`/URI\s*\(((?:\\.|[^\\)])*)\)`)
	var got []string
	for _, m := range re.FindAllSubmatch(out, -1) {
		got = append(got, string(m[1]))
	}
	for _, u := range got {
		if strings.HasPrefix(u, "file:") || strings.HasPrefix(u, "ftp:") || strings.HasPrefix(u, "tel:") {
			t.Errorf("PDF carries link action %q", u)
		}
	}
	j := strings.Join(got, " ")
	if !strings.Contains(j, "https://ok.example/a") || !strings.Contains(j, "mailto:a@example.org") {
		t.Errorf("web links lost: %q", got)
	}
}

// PS-2: printing from a preview prints the previewed job, even if the
// page replaced its document content after the preview was shown.
func TestSec3PrintIsPreview(t *testing.T) {
	tp := newWebPage(t)
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>Receipt</title><body><h1 id=h>One harmless page</h1>
<script>
addEventListener('beforeprint', () => setTimeout(() => {
  document.title = 'SWAPPED';
  let s = '';
  for (let i = 0; i < 30; i++) s += '<div style="break-after:page">page '+i+'</div>';
  document.body.innerHTML = s;
}, 300));
</script>`})
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tp.BeginPrint()
	defer tp.EndPrint()
	set := PrintSettings{PreferCSSPageSize: true, HeaderFooter: true}
	_, pinfo, err := tp.PrintPreview(ctx, set, 0.25, 30)
	if err != nil {
		t.Fatal(err)
	}
	if pinfo.PreviewJob == 0 || pinfo.Pages != 1 {
		t.Fatalf("preview info %+v", pinfo)
	}
	tp.waitFor("swap", func(d *Doc) bool { return d.Document().Title() == "SWAPPED" })
	set.PreviewJob = pinfo.PreviewJob
	out, info, err := tp.PrintToPDF(ctx, set)
	if err != nil {
		t.Fatal(err)
	}
	if info.Pages != 1 || info.Title != "Receipt" || len(out) == 0 {
		t.Fatalf("printed %d pages titled %q, previewed %d titled %q", info.Pages, info.Title, pinfo.Pages, pinfo.Title)
	}
	// other settings than the preview's, or an old job: stale
	set2 := set
	set2.Landscape = true
	if _, _, err := tp.PrintToPDF(ctx, set2); !errors.Is(err, ErrPrintPreviewStale) {
		t.Errorf("changed settings: err = %v", err)
	}
	_, pinfo2, err := tp.PrintPreview(ctx, PrintSettings{PreferCSSPageSize: true, HeaderFooter: true}, 0.25, 1)
	if err != nil || pinfo2.Pages != 30 {
		t.Fatalf("second preview: %v %+v", err, pinfo2)
	}
	if _, _, err := tp.PrintToPDF(ctx, set); !errors.Is(err, ErrPrintPreviewStale) {
		t.Errorf("old preview job: err = %v", err)
	}
}

// PS-2: a print session stays bound to its document: after the page
// navigates, printing fails (the UI closes the preview), the old document
// gets no afterprint and the new one can print later.
func TestSec3PrintSessionNavigates(t *testing.T) {
	tp := newWebPage(t)
	s := newServer(t, map[string]string{
		"/p": `<!doctype html><title>Coupon</title><body><h1>Coupon</h1>
<script>addEventListener('afterprint', () => console.log('afterprint-A'));</script>`,
		"/statement": `<!doctype html><title>Other document</title><h1>other</h1>`})
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tp.BeginPrint()
	_, pinfo, err := tp.PrintPreview(ctx, PrintSettings{}, 0.25, 30)
	if err != nil {
		t.Fatal(err)
	}
	tp.load(s.URL + "/statement")
	if _, _, err := tp.PrintToPDF(ctx, PrintSettings{PreviewJob: pinfo.PreviewJob}); !errors.Is(err, ErrPrintDocumentChanged) {
		t.Fatalf("print of the previewed job after navigation: err = %v", err)
	}
	if _, _, err := tp.PrintPreview(ctx, PrintSettings{}, 0.25, 1); !errors.Is(err, ErrPrintDocumentChanged) {
		t.Fatalf("preview after navigation: err = %v", err)
	}
	tp.EndPrint()
	tp.idle()
	var sess int
	tp.do(func(d *Doc) { sess = d.ds.printSession })
	if sess != 0 || tp.logs.has("log afterprint-A") {
		t.Errorf("after EndPrint: new document printSession=%d, afterprint to the old document=%v", sess, tp.logs.has("log afterprint-A"))
	}
	// the new document prints normally
	tp.BeginPrint()
	_, info, err := tp.PrintPreview(ctx, PrintSettings{}, 0.25, 1)
	tp.EndPrint()
	if err != nil || info.Title != "Other document" {
		t.Errorf("new document preview: %v %q", err, info.Title)
	}
}
