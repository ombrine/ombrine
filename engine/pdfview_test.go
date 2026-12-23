package engine

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"browser/dom"
	"browser/pdfread"
	"browser/pdfrender"
)

// testPDF builds a small PDF: n pages of text with a red box, an outline
// and a link on page 1 to the last page.
func testPDF(n int) []byte {
	var objs []string
	add := func(s string) int { objs = append(objs, s); return len(objs) }
	add("") // 1 catalog (filled below)
	add("") // 2 pages
	font := add("<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>")
	var kids []string
	var pageRefs []int
	for i := 0; i < n; i++ {
		content := fmt.Sprintf("1 0 0 rg 72 600 200 100 re f BT /F1 24 Tf 72 720 Td (Hello PDF page %d) Tj ET", i+1)
		c := add(fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content))
		pageRefs = append(pageRefs, len(objs)+1)
		annots := ""
		if i == 0 {
			annots = fmt.Sprintf(" /Annots [<< /Type /Annot /Subtype /Link /Rect [72 600 272 700] /Border [0 0 0] /Dest [%d 0 R /XYZ 0 792 0] >>"+
				" << /Type /Annot /Subtype /Link /Rect [300 600 400 700] /A << /S /URI /URI (https://example.com/x) >> >>"+
				" << /Type /Annot /Subtype /Link /Rect [400 600 500 700] /A << /S /JavaScript /JS (app.alert(1)) >> >>]", 5+2*(n-1))
		}
		add(fmt.Sprintf("<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents %d 0 R /Resources << /Font << /F1 %d 0 R >> >>%s >>", c, font, annots))
		kids = append(kids, fmt.Sprintf("%d 0 R", len(objs)))
	}
	_ = pageRefs
	outlines := add("") // outline root
	o1 := add(fmt.Sprintf("<< /Title (Chapter One) /Parent %d 0 R /Dest [%s /Fit] /Next %d 0 R >>", outlines, kids[0], outlines+2))
	o2 := add(fmt.Sprintf("<< /Title (Last chapter) /Parent %d 0 R /Dest [%s /Fit] /Prev %d 0 R >>", outlines, kids[n-1], o1))
	objs[outlines-1] = fmt.Sprintf("<< /Type /Outlines /First %d 0 R /Last %d 0 R /Count 2 >>", o1, o2)
	objs[0] = fmt.Sprintf("<< /Type /Catalog /Pages 2 0 R /Outlines %d 0 R /OpenAction << /S /JavaScript /JS (app.alert(2)) >> >>", outlines)
	objs[1] = fmt.Sprintf("<< /Type /Pages /Kids [%s] /Count %d >>", strings.Join(kids, " "), n)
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
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Info << /Title (Test Document) >> >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func pdfServer(t *testing.T, body []byte) *httptest.Server {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/pdf")
		w.Write(body)
	}))
	t.Cleanup(s.Close)
	return s
}

func TestPDFViewer(t *testing.T) {
	var fmu sync.Mutex
	var frame *image.RGBA
	rec := &findRec{}
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, true, func(c *Config) {
		c.OnFind = rec.add
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			fmu.Lock()
			frame = image.NewRGBA(img.Rect)
			copy(frame.Pix, img.Pix)
			fmu.Unlock()
		}
	})
	tp.load(s.URL + "/doc.pdf")
	tp.do(func(d *Doc) {
		ds := d.ds
		if ds.pdf == nil || ds.pdf.doc == nil {
			t.Fatalf("no PDF viewer; logs %v", tp.logs.get(""))
		}
		if _, ok := ds.win.(nullWindow); !ok || ds.scripting {
			t.Errorf("PDF viewer document has a script window")
		}
		if got := ds.doc.Title(); got != "Test Document" {
			t.Errorf("title %q", got)
		}
		pages := 0
		for c := ds.doc.GetElementByID("pages").FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode && c.HasClass("page") {
				pages++
			}
		}
		if pages != 3 {
			t.Errorf("%d page boxes", pages)
		}
		sb := ds.doc.GetElementByID("sb")
		var titles []string
		if sb != nil {
			for _, a := range sb.GetElementsByTagName("a") {
				if !a.HasClass("th") {
					titles = append(titles, a.GetAttr("data-t"))
				}
			}
		}
		if strings.Join(titles, "|") != "Chapter One|Last chapter" {
			t.Errorf("outline %q", titles)
		}
	})
	// page 1 renders (lazily, in the background)
	tp.waitFor("page 1 bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.bitmaps[0]
		return bm != nil && bm.img != nil
	})
	tp.do(func(d *Doc) {
		img := d.ds.pdf.bitmaps[0].img
		// the red box at (72..272, 92..192) points from the top
		sc := d.ds.pdf.bitmaps[0].scale
		c := img.RGBAAt(int(150*sc), int(140*sc))
		if c.R < 200 || c.G > 60 || c.B > 60 {
			t.Errorf("red box pixel %v", c)
		}
	})
	// text layers (all pages) and links
	tp.waitFor("text layers", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		for i := range v.textBuilt {
			if !v.textBuilt[i] {
				return false
			}
		}
		return true
	})
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if got := v.textDivs[1].TextContent(); !strings.Contains(got, "Hello PDF page 2") {
			t.Errorf("text layer of page 2: %q", got)
		}
		var hrefs []string
		for a := v.linkDivs[0].FirstChild; a != nil; a = a.NextSibling {
			hrefs = append(hrefs, a.GetAttr("href"))
		}
		if len(hrefs) != 2 || !strings.HasPrefix(hrefs[0], "#page=3") || hrefs[1] != "https://example.com/x" {
			t.Errorf("links %q (the JavaScript action must be dropped)", hrefs)
		}
	})
	// find in page searches the text layers
	r := tp.find(rec, "pdf page", FindOptions{})
	if r.Total != 3 {
		t.Errorf("find: %+v, want 3 matches", r)
	}
	tp.StopFind(false)
	// toolbar: zoom in
	var z0 float64
	tp.do(func(d *Doc) { z0 = d.ds.pdf.zoom })
	clickPDFButton(tp, "zoom-in")
	tp.idle()
	tp.do(func(d *Doc) {
		if z := d.ds.pdf.zoom; !(z > z0) {
			t.Errorf("zoom-in: %v -> %v", z0, z)
		}
		if v := d.ds.pdf.zoomBox.Value(); v != zoomLabel(d.ds.pdf.zoom) {
			t.Errorf("zoom box %q", v)
		}
	})
	// printing lays the pages out one per sheet, rendered at print resolution
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	out, info, err := tp.PrintToPDF(ctx, PrintSettings{})
	cancel()
	if err != nil || info.Pages != 3 || !bytes.HasPrefix(out, []byte("%PDF-")) {
		t.Errorf("print: %d pages, %v", info.Pages, err)
	}
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		os.WriteFile(filepath.Join(dir, "pdfviewer-print.pdf"), out, 0o644)
	}
	// #page=3 fragment navigation scrolls to the last page
	tp.load(s.URL + "/doc.pdf#page=3")
	tp.waitFor("page 3", func(d *Doc) bool { return d.ds.pdf != nil && d.ds.pdf.currentPage() == 2 })
	// rotate
	clickPDFButton(tp, "rotate")
	tp.idle()
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if v.rotate != 270 || v.geom[0].W != 792 {
			t.Errorf("rotate: %d %v", v.rotate, v.geom[0])
		}
	})
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		tp.load(s.URL + "/doc.pdf")
		tp.waitFor("bitmap", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf.bitmaps[0] != nil })
		tp.idle()
		tp.do(func(d *Doc) { d.ds.p.dirty = true })
		tp.idle()
		fmu.Lock()
		if frame != nil {
			f, err := os.Create(filepath.Join(dir, "pdfviewer.png"))
			if err == nil {
				png.Encode(f, frame)
				f.Close()
			}
		}
		fmu.Unlock()
	}
}

// clickPDFButton clicks the toolbar button with data-pdfv=act.
func clickPDFButton(tp *testPage, act string) {
	tp.t.Helper()
	tp.do(func(d *Doc) {
		for _, b := range d.ds.doc.Node.GetElementsByTagName("button") {
			if b.GetAttr("data-pdfv") == act {
				b.SetAttribute("id", "pdfv-btn-"+act)
			}
		}
	})
	tp.click("pdfv-btn-" + act)
}

func TestPDFViewerUntrustedClickIgnored(t *testing.T) {
	s := pdfServer(t, testPDF(1))
	tp := newTestPage(t, false)
	tp.load(s.URL + "/doc.pdf")
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		z := v.zoom
		for _, b := range d.ds.doc.Node.GetElementsByTagName("button") {
			if b.GetAttr("data-pdfv") == "zoom-in" {
				ev := dom.NewEvent("click", true, true)
				dom.Dispatch(b, ev, nil) // untrusted (as from a script)
			}
		}
		if v.zoom != z {
			t.Errorf("untrusted click changed the zoom")
		}
	})
}

func TestPDFViewerBroken(t *testing.T) {
	s := pdfServer(t, []byte("%PDF-1.4\ngarbage that is not a pdf"))
	tp := newTestPage(t, false)
	tp.load(s.URL + "/bad.pdf")
	tp.do(func(d *Doc) {
		if !strings.Contains(d.ds.doc.Body().TextContent(), "could not be displayed") {
			t.Errorf("broken PDF: %q", d.ds.doc.Body().TextContent())
		}
	})
}

func TestSafeLinkURI(t *testing.T) {
	for in, want := range map[string]string{
		"https://a.example/b":  "https://a.example/b",
		"mailto:x@example.com": "mailto:x@example.com",
		"javascript:alert(1)":  "",
		"JavaScript:alert(1)":  "",
		"file:///etc/passwd":   "",
		"data:text/html,<b>x":  "",
		"www.example.com/x":    "http://www.example.com/x",
		" http://a.example/  ": "http://a.example/",
		"about:blank":          "",
		"chrome://settings":    "",
	} {
		if got := safeLinkURI(in); got != want {
			t.Errorf("safeLinkURI(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestPDFViewerShots renders PDFVIEW_FILE in the viewer and saves
// screenshots to PDFVIEW_SHOTS (dev only): the first page, find
// highlights, and a selection of all text.
func TestPDFViewerShots(t *testing.T) {
	file, dir := os.Getenv("PDFVIEW_FILE"), os.Getenv("PDFVIEW_SHOTS")
	if file == "" || dir == "" {
		t.Skip("PDFVIEW_FILE / PDFVIEW_SHOTS not set")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var fmu sync.Mutex
	var frame *image.RGBA
	rec := &findRec{}
	s := pdfServer(t, data)
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1100, 800
		c.OnFind = rec.add
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			fmu.Lock()
			frame = image.NewRGBA(img.Rect)
			copy(frame.Pix, img.Pix)
			fmu.Unlock()
		}
	})
	shot := func(name string) {
		tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
		tp.idle()
		fmu.Lock()
		defer fmu.Unlock()
		if frame == nil {
			return
		}
		f, err := os.Create(filepath.Join(dir, name))
		if err == nil {
			png.Encode(f, frame)
			f.Close()
		}
		t.Logf("wrote %s", filepath.Join(dir, name))
	}
	tp.load(s.URL + "/" + filepath.Base(file) + os.Getenv("PDFVIEW_FRAG")) // e.g. #page=8
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bitmaps[d.ds.pdf.firstPage] != nil
	})
	tp.waitFor("text", func(d *Doc) bool {
		d.ds.p.dirty = true
		for _, b := range d.ds.pdf.textBuilt {
			if !b {
				return false
			}
		}
		return true
	})
	shot("pdfview-1.png")
	q := os.Getenv("PDFVIEW_FIND")
	if q == "" {
		q = "the"
	}
	r := tp.find(rec, q, FindOptions{})
	t.Logf("find %q: %+v", q, r)
	shot("pdfview-find.png")
	tp.StopFind(false)
	tp.do(func(d *Doc) { d.ds.selectAll() })
	shot("pdfview-select.png")
	tp.do(func(d *Doc) {
		txt := d.ds.selectedText()
		if len(txt) > 300 {
			txt = txt[:300]
		}
		t.Logf("selected text: %q", txt)
	})
	tp.do(func(d *Doc) { d.ds.doc.Selection().RemoveAllRanges() })
	clickPDFButton(tp, "rotate")
	tp.waitFor("rotated bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.bitmaps[d.ds.pdf.currentPage()]
		return bm != nil && bm.rotate == 270
	})
	shot("pdfview-rotate.png")
	clickPDFButton(tp, "fit")
	tp.waitFor("fit bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.bitmaps[d.ds.pdf.currentPage()]
		return bm != nil && bm.scale == d.ds.pdf.pageScale(d.ds.pdf.currentPage())
	})
	shot("pdfview-fit.png")
	hasOutline := false
	tp.do(func(d *Doc) { hasOutline = d.ds.doc.GetElementByID("sbt") != nil })
	if hasOutline {
		clickPDFButton(tp, "sb-outline")
		shot("pdfview-outline.png")
	}
}

// encryptedPDF builds an AES-256 (R5) document opened by password pw.
func encryptedPDF(pw string) []byte {
	sum := func(parts ...[]byte) []byte {
		h := sha256.New()
		for _, p := range parts {
			h.Write(p)
		}
		return h.Sum(nil)
	}
	fileKey := bytes.Repeat([]byte{9}, 32)
	vs, ks := []byte("vsaltvsa"), []byte("ksaltksa")
	u := append(append(sum([]byte(pw), vs), vs...), ks...)
	blk, _ := aes.NewCipher(sum([]byte(pw), ks))
	ue := make([]byte, 32)
	cipher.NewCBCEncrypter(blk, make([]byte, 16)).CryptBlocks(ue, fileKey)
	o := bytes.Repeat([]byte{1}, 48)
	oe := bytes.Repeat([]byte{2}, 32)
	enc := func(plain string) string {
		pad := 16 - len(plain)%16
		p := append([]byte(plain), bytes.Repeat([]byte{byte(pad)}, pad)...)
		iv := []byte("IVIVIVIVIVIVIVIV")
		b, _ := aes.NewCipher(fileKey)
		out := make([]byte, len(p))
		cipher.NewCBCEncrypter(b, iv).CryptBlocks(out, p)
		return string(iv) + string(out)
	}
	content := enc("0 0 1 rg 72 600 200 100 re f BT /F1 24 Tf 72 720 Td (Secret text) Tj ET")
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 4 0 R /Resources << /Font << /F1 6 0 R >> >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		fmt.Sprintf("<< /Filter /Standard /V 5 /R 5 /Length 256 /CF << /StdCF << /CFM /AESV3 /AuthEvent /DocOpen /Length 32 >> >> /StmF /StdCF /StrF /StdCF /O <%x> /U <%x> /OE <%x> /UE <%x> /P -4 >>", o, u, oe, ue),
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica >>",
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offs := make([]int, len(objs))
	for i, ob := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, ob)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, of := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", of)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /Encrypt 5 0 R /ID [<0102> <0102>] >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func TestPDFViewerPassword(t *testing.T) {
	s := pdfServer(t, encryptedPDF("sesame"))
	tp := newTestPage(t, false)
	tp.load(s.URL + "/secret.pdf")
	tp.do(func(d *Doc) {
		if d.ds.pdf == nil || !d.ds.pdf.needPW || d.ds.doc.GetElementByID("pdfv-password") == nil {
			t.Fatalf("no password prompt")
		}
	})
	// a wrong password keeps the prompt
	tp.click("pdfv-password")
	tp.typeText("wrong")
	tp.key("Enter", 0)
	tp.idle()
	tp.do(func(d *Doc) {
		if d.ds.pdf.doc != nil || !strings.Contains(d.ds.doc.GetElementByID("pdfv-msg").TextContent(), "Incorrect") {
			t.Errorf("wrong password accepted")
		}
	})
	tp.click("pdfv-password")
	tp.typeText("sesame")
	tp.key("Enter", 0)
	tp.idle()
	tp.waitFor("viewer", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		return v.doc != nil && v.bind() && v.bitmaps[0] != nil
	})
	tp.waitFor("text", func(d *Doc) bool { return d.ds.pdf.textBuilt[0] })
	tp.do(func(d *Doc) {
		if got := d.ds.pdf.textDivs[0].TextContent(); !strings.Contains(got, "Secret text") {
			t.Errorf("decrypted text layer %q", got)
		}
		img := d.ds.pdf.bitmaps[0].img
		sc := d.ds.pdf.bitmaps[0].scale
		if c := img.RGBAAt(int(150*sc), int(140*sc)); c.B < 200 || c.R > 60 {
			t.Errorf("blue box pixel %v", c)
		}
	})
}

func TestPDFViewerDownload(t *testing.T) {
	body := testPDF(1)
	s := pdfServer(t, body)
	m, _ := newDownloadManager(t)
	tp := newTestPage(t, false, func(c *Config) { c.Downloads = m })
	tp.load(s.URL + "/files/report.pdf")
	clickPDFButton(tp, "download")
	items := waitDownloads(t, m, 1)
	if got := readDownload(t, items[0]); got != string(body) {
		t.Errorf("downloaded %d bytes, want the %d bytes shown", len(got), len(body))
	}
	if filepath.Base(items[0].Path) != "report.pdf" {
		t.Errorf("file name %q", filepath.Base(items[0].Path))
	}
}

func TestPDFEmbedFrame(t *testing.T) {
	body := testPDF(2)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/doc.pdf", "/noext":
			w.Header().Set("Content-Type", "application/pdf")
			w.Write(body)
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<embed id=e1 src="doc.pdf" width=400 height=300><object id=o1 data="noext" type="application/pdf" width=400 height=300></object><embed id=e2 src="x.swf">`))
		}
	}))
	t.Cleanup(srv.Close)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/")
	tp.waitFor("embedded viewers", func(d *Doc) bool {
		n := 0
		for el, child := range d.ds.frames {
			if child.pdf != nil && child.pdf.doc != nil && (el.GetAttr("id") == "e1" || el.GetAttr("id") == "o1") {
				n++
			}
		}
		return n == 2
	})
	tp.do(func(d *Doc) {
		if len(d.ds.frames) != 2 {
			t.Errorf("%d frames (plugin content must not get one)", len(d.ds.frames))
		}
	})
}

func TestPDFViewerHugePage(t *testing.T) {
	// 200 x 200 inch pages: the bitmap is capped, the page still shows
	body := bytes.ReplaceAll(testPDF(1), []byte("/MediaBox [0 0 612 792]"), []byte("/MediaBox [0 0 14400 14400]"))
	s := pdfServer(t, body)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/huge.pdf#zoom=500")
	tp.waitFor("bitmap", func(d *Doc) bool {
		d.ds.p.dirty = true
		bm := d.ds.pdf.bitmaps[0]
		return bm != nil
	})
	tp.do(func(d *Doc) {
		img := d.ds.pdf.bitmaps[0].img
		if px := img.Rect.Dx() * img.Rect.Dy(); px > pdfMaxBitmapPixels {
			t.Errorf("bitmap %v exceeds the cap", img.Rect)
		}
		if d.ds.pdf.zoom != 5 {
			t.Errorf("zoom %v", d.ds.pdf.zoom)
		}
	})
}

// TestPDFViewerReadsPrintOutput opens the print path's own PDF output
// (gfx/pdf: subset TrueType/CFF fonts, ToUnicode, shadings, images) in
// pdfread/pdfrender.
func TestPDFViewerReadsPrintOutput(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!doctype html><title>Printed</title>
<style>body{font:16px serif} h1{color:#c00} .g{height:40px;background:linear-gradient(90deg,#00f,#0f0)} .b{font-family:sans-serif;font-weight:bold}</style>
<h1>Quarterly report</h1><p>The quick brown fox jumps over the lazy dog.</p><div class=g></div><p class=b>Bold sans text</p><a href="https://example.com/">a link</a>`})
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	out, _, err := tp.PrintToPDF(ctx, PrintSettings{Background: true})
	cancel()
	if err != nil {
		t.Fatal(err)
	}
	doc, err := pdfread.Open(out, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	r := pdfrender.New(doc, pdfrender.Options{})
	img, err := r.RenderPage(0, pdfrender.RenderOptions{Scale: 1})
	if err != nil || img == nil {
		t.Fatalf("render: %v", err)
	}
	runs, err := r.PageText(0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, run := range runs {
		all.WriteString(run.Text)
		all.WriteString("\n")
	}
	for _, want := range []string{"Quarterly report", "The quick brown fox jumps over the lazy dog.", "Bold sans text"} {
		if !strings.Contains(all.String(), want) {
			t.Errorf("text %q missing from %q", want, all.String())
		}
	}
	// the gradient's blue end is drawn
	blue := false
	for y := 0; y < img.Rect.Dy() && !blue; y++ {
		c := img.RGBAAt(60, y)
		blue = c.B > 200 && c.R < 60 && c.G < 90
	}
	if !blue {
		t.Errorf("gradient not drawn")
	}
	p, _ := doc.Page(0)
	links := 0
	for _, a := range doc.Annotations(p) {
		if a.Subtype == "Link" && a.Action != nil && a.Action.URI == "https://example.com/" {
			links++
		}
	}
	if links != 1 {
		t.Errorf("%d links", links)
	}
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		f, err := os.Create(filepath.Join(dir, "print-output-render.png"))
		if err == nil {
			png.Encode(f, img)
			f.Close()
		}
	}
}

// pdfFrameRec records the last presented frame.
type pdfFrameRec struct {
	mu    sync.Mutex
	frame *image.RGBA
}

func (r *pdfFrameRec) onFrame(img *image.RGBA, _ image.Rectangle) {
	r.mu.Lock()
	r.frame = image.NewRGBA(img.Rect)
	copy(r.frame.Pix, img.Pix)
	r.mu.Unlock()
}

// waitPDFText waits for every page's text layer.
func waitPDFText(tp *testPage) {
	tp.t.Helper()
	tp.waitFor("text layers", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		if v == nil || v.textBuilt == nil {
			return false
		}
		for _, b := range v.textBuilt {
			if !b {
				return false
			}
		}
		return true
	})
}

// TestPDFViewerFindPageTextOnly: find in page searches the pages, not
// the sidebar (outline titles, thumbnail numbers) or the toolbar, and a
// new search starts at the current page (dogfood: "attention" matched
// the outline first and walked it before page 1).
func TestPDFViewerFindPageTextOnly(t *testing.T) {
	rec := &findRec{}
	s := pdfServer(t, testPDF(6))
	tp := newTestPage(t, false, func(c *Config) { c.OnFind = rec.add; c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf#page=5")
	waitPDFText(tp)
	tp.waitFor("page 5", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf.currentPage() == 4 })
	// the outline is shown and has these titles, but they are not page text
	if r := tp.find(rec, "chapter", FindOptions{}); r.Total != 0 {
		t.Errorf("find matched the outline: %+v", r)
	}
	if r := tp.find(rec, "Test Document", FindOptions{}); r.Total != 0 {
		t.Errorf("find matched the toolbar title: %+v", r)
	}
	r := tp.find(rec, "pdf page", FindOptions{})
	if r.Total != 6 || r.Active != 5 {
		t.Errorf("find: %+v, want 6 matches with the 5th (current page) active", r)
	}
	tp.StopFind(false)
	// select all copies the page text, not the outline
	tp.do(func(d *Doc) {
		d.ds.selectAll()
		if txt := d.ds.selectedText(); strings.Contains(txt, "Chapter One") || !strings.Contains(txt, "Hello PDF page 3") {
			t.Errorf("select all: %q", txt)
		}
	})
}

// TestPDFViewerFindHighlightReadable: a find highlight over page text
// keeps the text readable (the transparent text layer multiplies the
// highlight with the page bitmap: the glyphs' colour on orange, not an
// opaque box hiding them).
func TestPDFViewerFindHighlightReadable(t *testing.T) {
	rec := &findRec{}
	fr := &pdfFrameRec{}
	s := pdfServer(t, testPDF(2))
	tp := newTestPage(t, false, func(c *Config) { c.OnFind = rec.add; c.OnFrame = fr.onFrame })
	tp.load(s.URL + "/doc.pdf")
	waitPDFText(tp)
	tp.waitFor("bitmap", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf.bitmaps[0] != nil })
	r := tp.find(rec, "Hello", FindOptions{})
	if r.Total != 2 {
		t.Fatalf("find: %+v", r)
	}
	tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
	tp.idle()
	var rect image.Rectangle
	tp.do(func(d *Doc) {
		rs, ok := matchRects(d.ds.layoutTree(), r.Total)
		if !ok[r.Active-1] {
			t.Fatalf("no highlight rect")
		}
		m := rs[r.Active-1]
		rect = image.Rect(int(m.Min.X-d.ds.scrollX), int(m.Min.Y-d.ds.scrollY), int(m.Max.X-d.ds.scrollX), int(m.Max.Y-d.ds.scrollY))
	})
	fr.mu.Lock()
	defer fr.mu.Unlock()
	if fr.frame == nil {
		t.Fatal("no frame")
	}
	dark, hl := 0, 0
	for y := rect.Min.Y; y < rect.Max.Y; y++ {
		for x := rect.Min.X; x < rect.Max.X; x++ {
			c := fr.frame.RGBAAt(x, y)
			switch {
			case c.G < 70 && c.B < 70: // the glyphs (red in testPDF) show through
				dark++
			case c.R > 200 && c.G > 120 && c.B < 80:
				hl++
			}
		}
	}
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		if f, err := os.Create(filepath.Join(dir, "pdfviewer-findhl.png")); err == nil {
			png.Encode(f, fr.frame)
			f.Close()
		}
	}
	if dark < 20 || hl < 50 {
		t.Errorf("active highlight %v: %d dark text pixels, %d highlight pixels", rect, dark, hl)
	}
}

// TestPDFViewerSidebarThumbnails: the sidebar shows lazily rendered page
// thumbnails (also without an outline), marks the current page, switches
// to the outline, and the viewer opens at fit width capped at 100%.
func TestPDFViewerSidebarThumbnails(t *testing.T) {
	fr := &pdfFrameRec{}
	s := pdfServer(t, testPDF(40))
	tp := newTestPage(t, false, func(c *Config) { c.OnFrame = fr.onFrame; c.Width, c.Height = 1200, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("first thumbnail", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		return v != nil && v.thumbs[0] != nil
	})
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if !v.side || !d.ds.doc.Body().HasClass("side") {
			t.Errorf("sidebar closed")
		}
		if len(v.thumbLinks) != 40 || len(v.thumbCanvases) != 40 {
			t.Errorf("%d thumbnails, %d canvases", len(v.thumbLinks), len(v.thumbCanvases))
		}
		if v.zoom != 1 {
			t.Errorf("initial zoom %v, want 100%% (fit width capped)", v.zoom)
		}
		bm := v.thumbs[0].img
		if bm.Rect.Dx() < 100 || bm.Rect.Dx() > 120 {
			t.Errorf("thumbnail size %v", bm.Rect)
		}
		// lazily: only the thumbnails in the sidebar's view
		if n := len(v.thumbs) + len(v.thumbPend); n > 12 {
			t.Errorf("%d thumbnails rendered or queued at the top of the sidebar", n)
		}
		if !v.thumbLinks[0].HasClass("cur") {
			t.Errorf("page 1 thumbnail not current")
		}
	})
	// scrolling to page 30 marks its thumbnail and scrolls the sidebar to it
	tp.load(s.URL + "/doc.pdf#page=30")
	tp.waitFor("thumbnail 30", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		return v != nil && v.curThumb == 29 && v.thumbs[29] != nil
	})
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if v.thumbLinks[0].HasClass("cur") || !v.thumbLinks[29].HasClass("cur") {
			t.Errorf("current thumbnail not moved")
		}
		if _, y := d.ds.layoutTree().ScrollPosition(d.ds.doc.GetElementByID("th")); y <= 0 {
			t.Errorf("sidebar not scrolled to the current thumbnail")
		}
	})
	// outline switch
	clickPDFButton(tp, "sb-outline")
	tp.idle()
	tp.do(func(d *Doc) {
		sb := d.ds.doc.GetElementByID("sb")
		if !sb.HasClass("ol") {
			t.Errorf("outline not shown: %q", sb.GetAttr("class"))
		}
	})
	clickPDFButton(tp, "sb-thumbs")
	tp.idle()
	tp.do(func(d *Doc) {
		if d.ds.doc.GetElementByID("sb").HasClass("ol") {
			t.Errorf("thumbnails not shown again")
		}
	})
	// closing the sidebar refits nothing at 100% (still under fit width)
	clickPDFButton(tp, "sidebar")
	tp.idle()
	tp.do(func(d *Doc) {
		if d.ds.pdf.side || d.ds.doc.Body().HasClass("side") {
			t.Errorf("sidebar still open")
		}
	})
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		clickPDFButton(tp, "sidebar")
		tp.waitFor("thumbnails", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf.thumbs[29] != nil })
		tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
		tp.idle()
		fr.mu.Lock()
		if f, err := os.Create(filepath.Join(dir, "pdfviewer-thumbs.png")); err == nil {
			png.Encode(f, fr.frame)
			f.Close()
		}
		fr.mu.Unlock()
	}
}

// TestPDFViewerNarrowFitWidth: a narrow window opens at fit width
// (below 100%) with the sidebar closed.
func TestPDFViewerNarrowFitWidth(t *testing.T) {
	s := pdfServer(t, testPDF(3))
	tp := newTestPage(t, false, func(c *Config) { c.Width, c.Height = 600, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil })
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if v.side {
			t.Errorf("sidebar open in a narrow window")
		}
		if want := v.fitZoom("width"); v.zoom >= 1 || v.zoom != want {
			t.Errorf("zoom %v, want fit width %v", v.zoom, want)
		}
	})
}

func TestDownscaleRGBA(t *testing.T) {
	src := image.NewRGBA(image.Rect(10, 20, 110, 220))
	for i := range src.Pix {
		src.Pix[i] = 200
	}
	d := downscaleRGBA(src, 0.25)
	if d.Rect.Dx() != 25 || d.Rect.Dy() != 50 || d.RGBAAt(12, 30).R != 200 {
		t.Errorf("downscale %v %v", d.Rect, d.RGBAAt(12, 30))
	}
	if downscaleRGBA(image.NewRGBA(image.Rect(0, 0, 0, 0)), 0.5) != nil {
		t.Errorf("empty source")
	}
	if d := downscaleRGBA(src, 1e-9); d.Rect.Dx() != 1 {
		t.Errorf("tiny factor %v", d.Rect)
	}
}

// TestPDFViewerPageCounterMostVisible: the toolbar's page number (and
// the current thumbnail) is the most visible page, as Chromium's viewer
// (dogfood: the counter said 1 while page 2 filled 70% of the view).
func TestPDFViewerPageCounterMostVisible(t *testing.T) {
	fr := &pdfFrameRec{}
	s := pdfServer(t, testPDF(4))
	tp := newTestPage(t, false, func(c *Config) { c.OnFrame = fr.onFrame; c.Width, c.Height = 1000, 700 })
	tp.load(s.URL + "/doc.pdf")
	tp.waitFor("bitmap", func(d *Doc) bool { d.ds.p.dirty = true; return d.ds.pdf != nil && d.ds.pdf.bitmaps[0] != nil })
	// page 2's top at 30% of the area under the toolbar: page 2 covers
	// 70% of the view, page 1 the rest
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		bb, ok := d.ds.layoutTree().BorderBox(v.pageDivs[1])
		if !ok {
			t.Fatal("no page 2 box")
		}
		visH := d.ds.viewport().H - pdfToolbarH
		d.ds.scrollTo(d.ds.scrollX, bb.Min.Y-pdfToolbarH-0.3*visH)
		d.ds.p.dirty = true
	})
	if dir := os.Getenv("PDFVIEW_SHOTS"); dir != "" {
		for i := 0; i < 3; i++ { // paint, then the posted afterPaint, then paint again
			tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
			tp.idle()
		}
		fr.mu.Lock()
		if f, err := os.Create(filepath.Join(dir, "pdfviewer-counter.png")); err == nil {
			png.Encode(f, fr.frame)
			f.Close()
		}
		fr.mu.Unlock()
	}
	tp.waitFor("counter 2", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		return v.pageBox.Value() == "2" && v.curThumb == 1
	})
	// a page 2 that only peeks in at the bottom leaves the counter at 1
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		bb, _ := d.ds.layoutTree().BorderBox(v.pageDivs[1])
		visH := d.ds.viewport().H - pdfToolbarH
		d.ds.scrollTo(d.ds.scrollX, bb.Min.Y-pdfToolbarH-0.9*visH)
		d.ds.p.dirty = true
	})
	tp.waitFor("counter 1", func(d *Doc) bool {
		d.ds.p.dirty = true
		v := d.ds.pdf
		return v.pageBox.Value() == "1" && v.curThumb == 0
	})
}
