package engine

// Regression tests for security review 3, PDF viewer: PDF-4 (viewer
// bitmaps not charged to the page image budget, rendered at full size in
// invisible frames, embedder-chosen zoom), PDF-6 (link targets keep
// credentials; outline links carry a referrer), PDF-7 (Download button
// ignores sandbox allow-downloads).

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

func TestSec3PDFFrameBitmapsBudgeted(t *testing.T) {
	const frames = 4
	body := testPDFPages(2, "0 0 3000 3000")
	var page strings.Builder
	page.WriteString(`<!DOCTYPE html><body><p>page</p>`)
	for i := 0; i < frames; i++ {
		fmt.Fprintf(&page, `<iframe id=f%d src="{B}/p.pdf?%d#zoom=500" width=1 height=1 style="border:0"></iframe>`, i, i)
	}
	s := newReSites(t, map[string]reRoute{"A/": {body: page.String()}, "B/p.pdf": {fn: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(body)
	}}})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	var total, bitmaps int
	var charged int64
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		total, bitmaps = 0, 0
		tp.do(func(d *Doc) {
			for _, child := range d.ds.frames {
				if v := child.pdf; v != nil {
					total += v.cacheUse
					bitmaps += len(v.bitmaps)
				}
			}
			charged = d.ds.p.mem.imgBytes.Load()
		})
		if bitmaps >= 2*frames {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("%d 1x1 frames: %d bitmaps, %d MiB, page image account %d MiB", frames, bitmaps, total>>20, charged>>20)
	if bitmaps == 0 {
		t.Fatal("no page bitmap rendered")
	}
	if total > frames*2*pdfMinBitmapPixels*4 {
		t.Errorf("%d MiB of page bitmaps for %d invisible frames", total>>20, frames)
	}
	if charged < int64(total) {
		t.Errorf("viewer bitmaps (%d bytes) not charged to the page image budget (%d bytes)", total, charged)
	}
}

// testPDFPages is a text-only PDF of n pages with the given media box.
func testPDFPages(n int, mediaBox string) []byte {
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("<< /Type /Catalog /Pages 2 0 R >>")
	add("")
	font := add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	var kids []string
	for i := 0; i < n; i++ {
		content := fmt.Sprintf("BT /F1 24 Tf 72 720 Td (page %d) Tj ET", i+1)
		c := add(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
		kids = append(kids, fmt.Sprintf("%d 0 R", add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [%s] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >> >>", mediaBox, c, font))))
	}
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
	var b strings.Builder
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
	return []byte(b.String())
}

func TestSec3PDFLinkTargets(t *testing.T) {
	for in, want := range map[string]string{
		"http://user:pw@evil.example/x": "",
		"https://user@evil.example/":    "",
		"http:javascript:alert(1)":      "",
		`https:/\evil.example`:          "",
		"https://ok.example/p?q#f":      "https://ok.example/p?q#f",
		"mailto:a@example.com":          "mailto:a@example.com",
	} {
		if got := safeLinkURI(in); got != want {
			t.Errorf("safeLinkURI(%q) = %q, want %q", in, got, want)
		}
	}
	var b strings.Builder
	writeOutline(&b, []*pdfread.OutlineItem{{Title: "x", URI: "https://ok.example/", Dest: pdfread.Dest{Page: -1}}}, 0)
	if !strings.Contains(b.String(), `rel="noopener noreferrer"`) {
		t.Errorf("outline link without rel=noopener noreferrer: %s", b.String())
	}
}

func TestSec3PDFDownloadSandboxed(t *testing.T) {
	body := testPDF(1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.pdf":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(body)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<iframe id=f sandbox="allow-scripts" src="doc.pdf" width=400 height=300></iframe>`))
		}
	}))
	t.Cleanup(srv.Close)
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(srv.URL + "/")
	tp.waitFor("framed viewer", func(d *Doc) bool {
		for _, child := range d.ds.frames {
			if child.pdf != nil && child.pdf.doc != nil {
				return true
			}
		}
		return false
	})
	tp.do(func(d *Doc) {
		for _, child := range d.ds.frames {
			child.pdf.download()
		}
	})
	time.Sleep(100 * time.Millisecond)
	if n := len(m.List()); n != 0 {
		t.Errorf("viewer in a frame sandboxed without allow-downloads started %d downloads", n)
	}
}
