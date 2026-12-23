package engine

import (
	"errors"
	"fmt"
	"html"
	"image"
	"math"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/download"
	"browser/gfx/text"
	htmlp "browser/html"
	"browser/internal/geom"
	"browser/netload"
	"browser/pdfread"
	"browser/pdfrender"
)

// Built-in PDF viewer.
//
// A navigation response of type application/pdf (or a body sniffed as
// one) becomes a viewer document built by the engine: a toolbar (page
// number box, zoom, fit, rotate, download, print), an outline sidebar and
// one box per page holding a <canvas> (the rendered page), a text layer
// (transparent, absolutely positioned runs of the page's text, so that
// selection, copy and find in page work through the ordinary DOM
// machinery) and a link layer (<a> elements over the link annotations).
//
//   - No JavaScript runs, ever: PDF scripts and actions other than links
//     and go-to destinations are ignored, and the viewer document itself
//     contains no script. Toolbar buttons and the page box are handled by
//     the engine on trusted input only (click and implicit submission,
//     not script-dispatched events).
//   - Pages render lazily on worker goroutines (pdfrender) when their
//     canvas is painted (provider.Canvas), at zoom x device pixel ratio,
//     against a pdfread.Budget that is interrupted when the document goes
//     away. Rendered bitmaps live in an LRU bounded by pdfCacheBytes.
//   - Text layers are extracted in the background for every page (bounded
//     in runs per page and per document) so that find in page searches
//     the whole document; they are built at zoom 1 and scaled with a CSS
//     transform, so zooming only rewrites a few style attributes per page.
//   - Text and link targets come from the hostile PDF: text is inserted
//     as DOM text, link URIs are limited to http(s) and mailto, and
//     internal destinations become #page=N fragments.

const (
	pdfCacheBytes      = 192 << 20 // rendered page bitmaps per viewer
	pdfMaxViewPages    = 20000     // pages shown (larger documents are truncated)
	pdfMaxRunsPerPage  = 4000
	pdfMaxRunsTotal    = 200000
	pdfMaxLinksPerPage = 500
	pdfPageGap         = 12.0 // CSS px between pages
	pdfToolbarH        = 48.0
	pdfSidebarW        = 260.0
	pdfPt              = 4.0 / 3 // CSS px per point at 100%
	pdfRenderDeadline  = 60 * time.Second
	pdfMaxBitmapPixels = 16 << 20 // one page bitmap (64 MiB)
	pdfFirstPageWait   = 5 * time.Second
	// per-render budgets, below pdfread's defaults: up to three renders
	// (two workers and the text worker) run at once per viewer
	pdfMaxDecoded     = 256 << 20 // decoded stream bytes
	pdfMaxImagePixels = 64 << 20  // decoded image pixels
)

var pdfZoomSteps = []float64{0.25, 0.333, 0.5, 0.667, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2, 2.5, 3, 4, 5}

// isPDFMIME reports whether a navigation response type is shown by the
// PDF viewer (downloads.go canRender, doc.go loadResponse).
func isPDFMIME(ct string) bool {
	switch ct {
	case "application/pdf", "application/x-pdf", "application/acrobat", "text/pdf", "text/x-pdf":
		return true
	}
	return false
}

type pdfViewer struct {
	ds    *docState
	data  []byte
	url   *url.URL
	doc   *pdfread.Document
	r     *pdfrender.Renderer
	title string

	geom   []pdfrender.PageGeometry // per page at the current rotation
	rotate int
	zoom   float64
	fit    string // "width", "page", "auto" or "" (explicit zoom)

	pageDivs []*dom.Node
	canvases map[*dom.Node]int
	textDivs []*dom.Node
	linkDivs []*dom.Node
	pageBox  *dom.Node // page number input
	zoomBox  *dom.Node // zoom percentage input

	textBuilt   []bool
	textQueued  bool
	paintQueued bool
	lastVP      [2]float64
	curPage     int

	// print: bitmaps rendered synchronously at print resolution while
	// the document is laid out for print (ds.printMedia)
	printBM  map[int]*image.RGBA
	printUse int

	// rendering (bitmaps are only touched on the event loop; workers
	// receive immutable job descriptions)
	bitmaps   map[int]*pdfBitmap
	cacheUse  int
	useClock  uint64
	pending   map[int]*pdfJob
	jobsMu    sync.Mutex
	jobs      []*pdfJob  // stack: the most recent request last (jobsMu)
	jobsCond  *sync.Cond // signalled on new jobs and on close (jobsMu)
	workers   int
	closed    atomic.Bool
	textQ     chan int
	textGen   atomic.Int64 // bumped when text layers are rebuilt (rotation): older workers stop
	needPW    bool
	blocking  bool // holds a load blocker until the first page is rendered
	firstPage int  // the page shown first (#page=, #nameddest=)
}

type pdfBitmap struct {
	img    *image.RGBA
	scale  float64
	rotate int
	used   uint64
}

type pdfJob struct {
	page   int
	scale  float64
	rotate int
	cancel atomic.Bool
}

// loadPDF shows resp as a PDF viewer document.
func (ds *docState) loadPDF(resp *netload.Response) {
	// no JavaScript: the viewer document has no script window at all
	// (as internal pages), so neither the PDF nor a same-origin opener
	// or parent can script it
	ds.scripting = false
	ds.doc.ScriptingEnabled = false
	if _, ok := ds.win.(nullWindow); !ok {
		ds.p.safely("window close", ds.win.Close)
		ds.win = nullWindow{doc: ds.doc}
	}
	v := &pdfViewer{ds: ds, data: resp.Body, url: ds.url, canvases: map[*dom.Node]int{}, bitmaps: map[int]*pdfBitmap{},
		pending: map[int]*pdfJob{}, fit: "auto", zoom: 1}
	v.jobsCond = sync.NewCond(&v.jobsMu)
	ds.pdf = v
	if html, ok := v.open(""); ok {
		ds.loadString(html, ds.url)
	}
	if v.doc != nil {
		// the load event waits for the first page (headless screenshots,
		// print), at most pdfFirstPageWait
		ds.addBlocker()
		v.blocking = true
		time.AfterFunc(pdfFirstPageWait, func() { ds.post("rendering", v.unblock) })
	}
}

// unblock releases the load blocker of the first page.
func (v *pdfViewer) unblock() {
	if v.blocking {
		v.blocking = false
		v.ds.removeBlocker()
	}
}

// open parses the document (with a password) and returns the viewer
// HTML; ok is false (and nothing is returned) when a password was given
// and does not open the document.
func (v *pdfViewer) open(password string) (string, bool) {
	ds := v.ds
	doc, err := pdfread.Open(v.data, pdfread.Options{Password: password})
	if errors.Is(err, pdfread.ErrPassword) {
		if password != "" {
			return "", false
		}
		v.needPW = true
		return v.passwordHTML(), true
	}
	if err != nil || doc.NumPages() == 0 {
		msg := "This PDF document could not be displayed."
		if err != nil {
			msg += " (" + err.Error() + ")"
		}
		v.close()
		return `<!DOCTYPE html><title>` + html.EscapeString(lastPathSegment(ds.url)) + `</title><body style="font-family:sans-serif;padding:2em;background:#525659;color:#fff">` +
			html.EscapeString(msg) + `</body>`, true
	}
	v.needPW = false
	v.doc = doc
	v.r = pdfrender.New(doc, pdfrender.Options{Fonts: ds.fontDB()})
	v.title = doc.Title()
	if v.title == "" {
		v.title = lastPathSegment(ds.url)
	}
	n := min(doc.NumPages(), pdfMaxViewPages)
	v.geom = make([]pdfrender.PageGeometry, n)
	v.textBuilt = make([]bool, n)
	for i := range v.geom {
		g, err := v.r.Geometry(i, 0)
		if err != nil {
			g = pdfrender.PageGeometry{W: 612, H: 792}
		}
		v.geom[i] = g
	}
	v.zoom = v.fitZoom("auto")
	if frag := ds.url.Fragment; frag != "" {
		v.applyViewParams(frag, false) // zoom and view; the page when parsed (scrollToFragment)
	}
	v.startWorkers()
	// the first pages render while the viewer document is parsed
	v.firstPage = v.fragmentPage(ds.url.Fragment)
	for i := min(v.firstPage+2, n) - 1; i >= v.firstPage; i-- { // the first page on top of the stack
		v.request(i, v.pageScale(i))
	}
	return v.viewerHTML(), true
}

// close stops the workers and drops the bitmaps (document unload).
func (v *pdfViewer) close() {
	if v == nil || v.closed.Swap(true) {
		return
	}
	v.jobsMu.Lock()
	for _, j := range v.jobs {
		j.cancel.Store(true)
	}
	for _, j := range v.pending {
		j.cancel.Store(true)
	}
	v.jobs = nil
	v.jobsCond.Broadcast()
	v.jobsMu.Unlock()
	v.bitmaps = map[int]*pdfBitmap{}
	v.cacheUse = 0
	if v.r != nil {
		v.r.Flush()
	}
}

// ---- HTML ----

const pdfViewerCSS = `
html,body{margin:0;padding:0;background:#525659;color:#fff;font-family:sans-serif}
#tb{position:fixed;top:0;left:0;right:0;height:48px;background:#323639;color:#f1f1f1;display:flex;align-items:center;
 box-shadow:0 1px 4px rgba(0,0,0,.5);z-index:10;font-size:13px;white-space:nowrap;overflow:hidden;user-select:none}
#tb .grp{display:flex;align-items:center;margin:0 6px}
#tb .ttl{flex:1 1 0;overflow:hidden;text-overflow:ellipsis;margin-left:6px;font-size:14px}
#tb .ttl::before,#pdfv-count::before{content:attr(data-t)}
#tb .sep{width:1px;height:20px;background:#5f6368;margin:0 8px}
#tb button{background:transparent;border:0;color:#f1f1f1;width:34px;height:34px;border-radius:17px;padding:7px;margin:0 1px;cursor:pointer}
#tb button:hover{background:#4a4d51}
#tb button svg{width:20px;height:20px;fill:#f1f1f1;display:block}
#tb form{margin:0;display:flex;align-items:center}
#tb input{background:#191b1c;color:#f1f1f1;border:0;border-radius:2px;height:22px;text-align:center;font-size:13px;padding:0 2px;margin:0 4px}
#tb input.pg{width:36px}
#tb input.zm{width:48px}
#sb{position:fixed;top:48px;left:0;bottom:0;width:260px;background:#323639;overflow:auto;display:none;z-index:9;font-size:13px;user-select:none}
body.side #sb{display:block}
#sb ul{list-style:none;margin:0;padding:0 0 0 14px}
#sb>ul{padding:8px 4px 8px 8px}
#sb li{margin:0}
#sb a{display:block;color:#e8eaed;text-decoration:none;padding:5px 6px;border-radius:3px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
#sb a:hover{background:#4a4d51}
#pages{padding:60px 0 12px 0;display:flex;flex-direction:column;align-items:center}
body.side #pages{margin-left:260px}
.page{position:relative;margin:0 auto 12px auto;background:#fff;box-shadow:0 2px 6px rgba(0,0,0,.45);overflow:hidden;flex:none}
.page>canvas{position:absolute;left:0;top:0;width:100%;height:100%}
.tl,.al{position:absolute;left:0;top:0;transform-origin:0 0}
.tl{mix-blend-mode:multiply;line-height:1;font-family:sans-serif;font-size:1px}
.tl span{position:absolute;white-space:pre;color:transparent;transform-origin:0 0;cursor:text}
.tl span::selection{background:#8ab4f8;color:transparent}
.al a{position:absolute;display:block}
@page{margin:0}
@media print{html,body{background:#fff}#tb,#sb,.tl,.al{display:none!important}#pages{padding:0!important;margin:0!important;display:block}
 .page{box-shadow:none;margin:0 auto!important;width:var(--w)!important;height:var(--h)!important;break-after:page;break-inside:avoid}}
`

const (
	icoMenu   = `<svg viewBox="0 0 24 24"><path d="M3 6h18v2H3zm0 5h18v2H3zm0 5h18v2H3z"/></svg>`
	icoMinus  = `<svg viewBox="0 0 24 24"><path d="M5 11h14v2H5z"/></svg>`
	icoPlus   = `<svg viewBox="0 0 24 24"><path d="M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6z"/></svg>`
	icoFit    = `<svg viewBox="0 0 24 24"><path d="M4 4h6v2H6v4H4zm10 0h6v6h-2V6h-4zM4 14h2v4h4v2H4zm14 0h2v6h-6v-2h4z"/></svg>`
	icoRotate = `<svg viewBox="0 0 24 24"><path d="M7.1 8.5 5.7 7.1A8 8 0 0 0 4 11h2a6 6 0 0 1 1.1-2.5zM6 13H4a8 8 0 0 0 1.7 3.9l1.4-1.4A6 6 0 0 1 6 13zm1.1 5.3A8 8 0 0 0 11 20v-2a6 6 0 0 1-2.5-1.1zM13 4V1L8.5 5.5 13 10V6a6 6 0 0 1 0 12v2a8 8 0 0 0 0-16z"/></svg>`
	icoSave   = `<svg viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7zM5 18v2h14v-2z"/></svg>`
	icoPrint  = `<svg viewBox="0 0 24 24"><path d="M19 8H5a3 3 0 0 0-3 3v6h4v4h12v-4h4v-6a3 3 0 0 0-3-3zm-3 11H8v-5h8zm3-7a1 1 0 1 1 0-2 1 1 0 0 1 0 2zM18 3H6v4h12z"/></svg>`
)

func pdfButton(act, title, icon string) string {
	return `<button type="button" data-pdfv="` + act + `" title="` + title + `" aria-label="` + title + `">` + icon + `</button>`
}

func (v *pdfViewer) viewerHTML() string {
	var b strings.Builder
	b.Grow(4096 + 256*len(v.geom))
	b.WriteString(`<!DOCTYPE html><html><head><meta charset="utf-8"><title>`)
	b.WriteString(html.EscapeString(v.title))
	b.WriteString(`</title><style>`)
	b.WriteString(pdfViewerCSS)
	b.WriteString(`</style></head><body`)
	outline := v.doc.Outline()
	if len(outline) > 0 {
		b.WriteString(` class="side"`)
	}
	b.WriteString(`><div id="tb" role="toolbar"><div class="grp">`)
	b.WriteString(pdfButton("sidebar", "Toggle outline", icoMenu))
	// the title and page count are generated content: not found by find
	// in page, not selected with the document text
	b.WriteString(`</div><div class="ttl" role="heading" aria-label="` + html.EscapeString(v.title) + `" data-t="` + html.EscapeString(v.title) + `"></div>`)
	b.WriteString(`<div class="grp"><form data-pdfv="page"><input class="pg" id="pdfv-page" name="page" value="1" aria-label="Page number"></form><span id="pdfv-count" data-t="/ `)
	b.WriteString(strconv.Itoa(len(v.geom)))
	b.WriteString(`"></span><div class="sep"></div>`)
	b.WriteString(pdfButton("zoom-out", "Zoom out", icoMinus))
	b.WriteString(`<form data-pdfv="zoom"><input class="zm" id="pdfv-zoom" name="zoom" value="` + zoomLabel(v.zoom) + `" aria-label="Zoom level"></form>`)
	b.WriteString(pdfButton("zoom-in", "Zoom in", icoPlus))
	b.WriteString(`<div class="sep"></div>`)
	b.WriteString(pdfButton("fit", "Fit to page / width", icoFit))
	b.WriteString(pdfButton("rotate", "Rotate counterclockwise", icoRotate))
	b.WriteString(`</div><div class="grp">`)
	b.WriteString(pdfButton("download", "Download", icoSave))
	b.WriteString(pdfButton("print", "Print", icoPrint))
	b.WriteString(`</div></div><nav id="sb" aria-label="Outline">`)
	writeOutline(&b, outline, 0)
	b.WriteString(`</nav><div id="pages">`)
	for i, g := range v.geom {
		w, h := g.W*pdfPt*v.zoom, g.H*pdfPt*v.zoom
		fmt.Fprintf(&b, `<div class="page" id="page%d" data-page-number="%d" style="%s"><canvas aria-hidden="true"></canvas><div class="tl" style="width:%.2fpx;height:%.2fpx;transform:scale(%.4f)"></div><div class="al" style="width:%.2fpx;height:%.2fpx;transform:scale(%.4f)"></div></div>`,
			i+1, i+1, pageStyle(g, w, h), g.W*pdfPt, g.H*pdfPt, v.zoom, g.W*pdfPt, g.H*pdfPt, v.zoom)
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

// pageStyle is the style attribute of a page box: its size at the zoom
// and, for print, its real size.
func pageStyle(g pdfrender.PageGeometry, w, h float64) string {
	return fmt.Sprintf("width:%.2fpx;height:%.2fpx;--w:%.2fpx;--h:%.2fpx", w, h, g.W*pdfPt, g.H*pdfPt)
}

func writeOutline(b *strings.Builder, items []*pdfread.OutlineItem, depth int) {
	if len(items) == 0 || depth > 32 {
		return
	}
	b.WriteString("<ul>")
	for _, it := range items {
		b.WriteString("<li>")
		href := ""
		switch {
		case it.Dest.Page >= 0:
			href = destFragment(it.Dest)
		case it.URI != "":
			href = safeLinkURI(it.URI)
		}
		title := strings.TrimSpace(it.Title)
		if title == "" {
			title = "(untitled)"
		}
		if href != "" {
			b.WriteString(`<a href="` + html.EscapeString(href) + `" title="` + html.EscapeString(title) + `">`)
		} else {
			b.WriteString(`<a>`)
		}
		b.WriteString(html.EscapeString(title))
		b.WriteString("</a>")
		writeOutline(b, it.Children, depth+1)
		b.WriteString("</li>")
	}
	b.WriteString("</ul>")
}

// destFragment encodes a destination as a viewer fragment.
func destFragment(d pdfread.Dest) string {
	f := "#page=" + strconv.Itoa(d.Page+1)
	if !math.IsNaN(d.Y) && d.Y > -1e6 && d.Y < 1e6 {
		f += "&y=" + strconv.FormatFloat(math.Round(d.Y*10)/10, 'f', -1, 64)
	}
	if !math.IsNaN(d.X) && d.X > -1e6 && d.X < 1e6 {
		f += "&x=" + strconv.FormatFloat(math.Round(d.X*10)/10, 'f', -1, 64)
	}
	return f
}

// safeLinkURI returns uri if it is an http(s) or mailto URL, else "".
func safeLinkURI(uri string) string {
	uri = strings.TrimSpace(uri)
	if len(uri) > 4096 {
		return ""
	}
	u, err := url.Parse(uri)
	if err != nil {
		// "www.example.com" style targets
		if strings.HasPrefix(strings.ToLower(uri), "www.") {
			if u2, err2 := url.Parse("http://" + uri); err2 == nil {
				return u2.String()
			}
		}
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "mailto":
		return u.String()
	case "":
		if strings.HasPrefix(strings.ToLower(uri), "www.") {
			return "http://" + uri
		}
	}
	return ""
}

func zoomLabel(z float64) string { return strconv.Itoa(int(math.Round(z*100))) + "%" }

func (v *pdfViewer) passwordHTML() string {
	msg := "This document is password protected. Please enter a password."
	return `<!DOCTYPE html><html><head><meta charset="utf-8"><title>` + html.EscapeString(lastPathSegment(v.ds.url)) + `</title><style>
body{margin:0;background:#525659;font-family:sans-serif;color:#202124}
.box{width:360px;margin:20vh auto;background:#fff;border-radius:8px;padding:24px;box-shadow:0 2px 10px rgba(0,0,0,.4)}
h1{font-size:16px;margin:0 0 16px} p{font-size:13px;color:#5f6368;margin:0 0 12px}
input{width:100%;box-sizing:border-box;padding:6px 8px;font-size:14px;border:1px solid #dadce0;border-radius:4px}
button{margin-top:16px;background:#1a73e8;color:#fff;border:0;border-radius:4px;padding:8px 20px;font-size:14px;cursor:pointer;float:right}
</style></head><body><div class="box"><h1>Password required</h1><p id="pdfv-msg">` + html.EscapeString(msg) + `</p>
<form data-pdfv="password"><input type="password" name="password" id="pdfv-password" autofocus aria-label="Password"><button type="button" data-pdfv="submit-password">Submit</button></form><div style="clear:both"></div></div></body></html>`
}

// ---- after parsing: element lookup ----

// bind locates the viewer elements once the document is parsed (lazy).
func (v *pdfViewer) bind() bool {
	if v.doc == nil {
		return false
	}
	if v.pageDivs != nil {
		return true
	}
	d := v.ds.doc
	pages := d.GetElementByID("pages")
	if pages == nil {
		return false
	}
	var pageDivs, textDivs, linkDivs []*dom.Node
	canvases := map[*dom.Node]int{}
	for c := pages.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != dom.ElementNode || !c.HasClass("page") {
			continue
		}
		var cv, tl, al *dom.Node
		for k := c.FirstChild; k != nil; k = k.NextSibling {
			switch {
			case k.IsHTMLElement("canvas"):
				cv = k
			case k.HasClass("tl"):
				tl = k
			case k.HasClass("al"):
				al = k
			}
		}
		i := len(pageDivs)
		pageDivs = append(pageDivs, c)
		textDivs = append(textDivs, tl)
		linkDivs = append(linkDivs, al)
		if cv != nil {
			canvases[cv] = i
		}
	}
	if len(pageDivs) != len(v.geom) || !v.ds.parseDone {
		return false // still parsing
	}
	v.pageDivs, v.textDivs, v.linkDivs, v.canvases = pageDivs, textDivs, linkDivs, canvases
	v.pageBox = d.GetElementByID("pdfv-page")
	v.zoomBox = d.GetElementByID("pdfv-zoom")
	return true
}

// ---- rendering ----

// canvas is the provider hook: the bitmap of a page canvas (nil while
// it renders). It schedules renders for missing or stale bitmaps.
func (v *pdfViewer) canvas(n *dom.Node) (*image.RGBA, bool) {
	if v.doc == nil {
		return nil, false
	}
	if v.pageDivs == nil && !v.bind() {
		return nil, false
	}
	i, ok := v.canvases[n]
	if !ok {
		return nil, false
	}
	if v.ds.printMedia != nil {
		return v.printBitmap(i), true
	}
	v.printBM, v.printUse = nil, 0
	want := v.pageScale(i)
	bm := v.bitmaps[i]
	if bm == nil || math.Abs(bm.scale-want) > 1e-6 || bm.rotate != v.rotate {
		v.request(i, want)
	}
	if bm != nil && bm.rotate == v.rotate {
		v.useClock++
		bm.used = v.useClock
		v.notePainted(i)
		return bm.img, true
	}
	v.notePainted(i)
	return nil, true
}

// notePainted records a visible page: updates the page box and queues
// text layers around it (outside paint, as a task).
func (v *pdfViewer) notePainted(i int) {
	if v.closed.Load() || v.paintQueued {
		return
	}
	v.paintQueued = true
	v.ds.post("rendering", func() {
		v.paintQueued = false
		v.afterPaint()
	})
}

// renderScale returns bitmap pixels per point.
func (v *pdfViewer) renderScale() float64 {
	s := v.zoom * pdfPt * v.ds.p.dpr
	// quantize so that tiny dpr changes do not re-render everything
	return math.Round(s*64) / 64
}

// pageScale is renderScale limited so that a page bitmap stays under
// pdfMaxBitmapPixels (deeper zooms are upscaled when painted).
func (v *pdfViewer) pageScale(i int) float64 {
	s := v.renderScale()
	if i < len(v.geom) {
		if px := v.geom[i].W * v.geom[i].H * s * s; px > pdfMaxBitmapPixels {
			s *= math.Sqrt(pdfMaxBitmapPixels / px)
			s = math.Floor(s*64) / 64
		}
	}
	return math.Max(s, 1.0/64)
}

func (v *pdfViewer) request(i int, scale float64) {
	if v.closed.Load() {
		return
	}
	v.jobsMu.Lock()
	defer v.jobsMu.Unlock()
	if j := v.pending[i]; j != nil {
		if j.scale == scale && j.rotate == v.rotate {
			// move to the front of the stack
			for k, q := range v.jobs {
				if q == j {
					copy(v.jobs[k:], v.jobs[k+1:])
					v.jobs[len(v.jobs)-1] = j
					break
				}
			}
			return
		}
		j.cancel.Store(true)
	}
	j := &pdfJob{page: i, scale: scale, rotate: v.rotate}
	v.pending[i] = j
	v.jobs = append(v.jobs, j)
	// drop requests far down the stack (pages scrolled past quickly)
	if len(v.jobs) > 64 {
		old := v.jobs[0]
		old.cancel.Store(true)
		if v.pending[old.page] == old {
			delete(v.pending, old.page)
		}
		v.jobs = v.jobs[1:]
	}
	v.jobsCond.Signal()
}

func (v *pdfViewer) startWorkers() {
	v.workers = max(1, min(runtime.NumCPU()/2, 2))
	v.textQ = make(chan int, len(v.geom))
	for i := 0; i < v.workers; i++ {
		go v.worker()
	}
	go v.textWorker(v.textQ, v.rotate, v.textGen.Load())
}

// nextJob waits for the most recent job; nil once the viewer is closed.
func (v *pdfViewer) nextJob() *pdfJob {
	v.jobsMu.Lock()
	defer v.jobsMu.Unlock()
	for !v.closed.Load() {
		for len(v.jobs) > 0 {
			j := v.jobs[len(v.jobs)-1]
			v.jobs = v.jobs[:len(v.jobs)-1]
			if !j.cancel.Load() {
				return j
			}
		}
		v.jobsCond.Wait()
	}
	return nil
}

func (v *pdfViewer) worker() {
	for {
		j := v.nextJob()
		if j == nil {
			return
		}
		v.render(j)
	}
}

func (v *pdfViewer) render(j *pdfJob) {
	defer func() {
		if r := recover(); r != nil {
			v.finish(j, nil)
		}
	}()
	b := &pdfread.Budget{MaxDecoded: pdfMaxDecoded, MaxPixels: pdfMaxImagePixels,
		Interrupt: func() bool { return j.cancel.Load() || v.closed.Load() }, Deadline: time.Now().Add(pdfRenderDeadline)}
	img, err := v.r.RenderPage(j.page, pdfrender.RenderOptions{Scale: j.scale, Rotate: j.rotate, Budget: b})
	if j.cancel.Load() || v.closed.Load() {
		return
	}
	if err != nil && img == nil {
		msg := "PDF page " + strconv.Itoa(j.page+1) + ": " + err.Error()
		v.ds.post("rendering", func() { v.ds.p.console("warning", msg) })
	}
	v.finish(j, img)
}

// finish installs a rendered bitmap (posted to the event loop).
func (v *pdfViewer) finish(j *pdfJob, img *image.RGBA) {
	v.ds.post("rendering", func() {
		v.jobsMu.Lock()
		if v.pending[j.page] == j {
			delete(v.pending, j.page)
		}
		v.jobsMu.Unlock()
		if j.page == v.firstPage {
			defer v.unblock() // after the bitmap is installed
		}
		if img == nil || v.closed.Load() || j.rotate != v.rotate {
			return
		}
		if old := v.bitmaps[j.page]; old != nil {
			v.cacheUse -= len(old.img.Pix)
		}
		v.useClock++
		v.bitmaps[j.page] = &pdfBitmap{img: img, scale: j.scale, rotate: j.rotate, used: v.useClock}
		v.cacheUse += len(img.Pix)
		v.evict()
		v.ds.loadGen++ // canvases are not damage-tracked: repaint the frame
		v.ds.p.dirty = true
	})
}

// evict drops the least recently painted bitmaps over the budget.
func (v *pdfViewer) evict() {
	for v.cacheUse > pdfCacheBytes && len(v.bitmaps) > 1 {
		oldest, ou := -1, uint64(math.MaxUint64)
		for i, bm := range v.bitmaps {
			if bm.used < ou {
				oldest, ou = i, bm.used
			}
		}
		if oldest < 0 {
			return
		}
		v.cacheUse -= len(v.bitmaps[oldest].img.Pix)
		delete(v.bitmaps, oldest)
	}
}

// ---- text and link layers ----

// afterPaint runs after frames that painted page canvases: it keeps the
// page number box current, refits on viewport changes and queues the
// text layers.
func (v *pdfViewer) afterPaint() {
	if v.closed.Load() || !v.bind() {
		return
	}
	vp := v.ds.viewport()
	if v.fit != "" && (vp.W != v.lastVP[0] || vp.H != v.lastVP[1]) {
		v.lastVP = [2]float64{vp.W, vp.H}
		if z := v.fitZoom(v.fit); math.Abs(z-v.zoom) > 1e-3 {
			v.setZoom(z, v.fit, true)
		}
	}
	v.lastVP = [2]float64{vp.W, vp.H}
	cur := v.currentPage()
	if cur != v.curPage && v.pageBox != nil && v.ds.doc.Focused() != v.pageBox {
		v.curPage = cur
		v.pageBox.SetValue(strconv.Itoa(cur + 1))
	}
	v.queueText(cur)
}

// queueText schedules text extraction for every page, nearest first
// (once).
func (v *pdfViewer) queueText(cur int) {
	if v.textQ == nil || v.textQueued {
		return
	}
	v.textQueued = true
	q := v.textQ
	order := make([]int, len(v.geom))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return iabs(order[a]-cur) < iabs(order[b]-cur) })
	go func() {
		for _, i := range order {
			if v.closed.Load() {
				return
			}
			select {
			case q <- i:
			default:
				return
			}
		}
		close(q)
	}()
}

func iabs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

type pdfPageText struct {
	runs  []pdfrender.TextRun
	links []pdfLink
}

type pdfLink struct {
	x, y, w, h float64 // display points
	href       string
}

func (v *pdfViewer) textWorker(q chan int, rot int, gen int64) {
	defer func() { recover() }()
	total := 0
	stale := func() bool { return v.closed.Load() || v.textGen.Load() != gen }
	for i := range q {
		if stale() || total >= pdfMaxRunsTotal {
			return
		}
		b := &pdfread.Budget{MaxDecoded: pdfMaxDecoded / 2, MaxPixels: pdfMaxImagePixels, Interrupt: stale, Deadline: time.Now().Add(20 * time.Second)}
		runs, _ := v.r.PageText(i, rot, b)
		if len(runs) > pdfMaxRunsPerPage {
			runs = runs[:pdfMaxRunsPerPage]
		}
		if total+len(runs) > pdfMaxRunsTotal {
			runs = runs[:pdfMaxRunsTotal-total]
		}
		total += len(runs)
		ptx := &pdfPageText{runs: runs, links: v.pageLinks(i, rot)}
		page := i
		v.ds.post("rendering", func() { v.buildTextLayer(page, rot, ptx) })
	}
}

// pageLinks returns the link annotations of page i in display points.
func (v *pdfViewer) pageLinks(i, rot int) []pdfLink {
	p, err := v.doc.Page(i)
	if err != nil {
		return nil
	}
	g, err := v.r.Geometry(i, rot)
	if err != nil {
		return nil
	}
	var out []pdfLink
	for _, a := range v.doc.Annotations(p) {
		if a.Subtype != "Link" || a.Action == nil || len(out) >= pdfMaxLinksPerPage {
			continue
		}
		href := ""
		switch a.Action.Kind {
		case "URI":
			href = safeLinkURI(a.Action.URI)
		case "GoTo":
			if a.Action.Dest.Page >= 0 {
				href = destFragment(a.Action.Dest)
			}
		case "Named":
			switch a.Action.Named {
			case "NextPage":
				href = "#page=" + strconv.Itoa(min(i+2, len(v.geom)))
			case "PrevPage":
				href = "#page=" + strconv.Itoa(max(i, 1))
			case "FirstPage":
				href = "#page=1"
			case "LastPage":
				href = "#page=" + strconv.Itoa(len(v.geom))
			}
		}
		if href == "" {
			continue
		}
		r := a.Rect
		p0 := g.Matrix.Apply(geom.Pt(r.X0, r.Y0))
		p1 := g.Matrix.Apply(geom.Pt(r.X1, r.Y1))
		x0, x1 := math.Min(p0.X, p1.X), math.Max(p0.X, p1.X)
		y0, y1 := math.Min(p0.Y, p1.Y), math.Max(p0.Y, p1.Y)
		if x1-x0 < 0.5 || y1-y0 < 0.5 {
			continue
		}
		out = append(out, pdfLink{x: x0, y: y0, w: x1 - x0, h: y1 - y0, href: href})
	}
	return out
}

// buildTextLayer fills the text and link layers of a page (zoom-1
// coordinates; the layers are scaled by CSS).
func (v *pdfViewer) buildTextLayer(i, rot int, ptx *pdfPageText) {
	if v.closed.Load() || rot != v.rotate || !v.bind() || i >= len(v.textDivs) || v.textBuilt[i] {
		return
	}
	v.textBuilt[i] = true
	d := v.ds.doc
	tl := v.textDivs[i]
	face := v.ds.fontDB().Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	m := face.Metrics()
	asc, desc := m.Ascent, m.Descent
	if desc < 0 {
		desc = -desc
	}
	if asc <= 0 || asc > 2 {
		asc = 0.9
	}
	if desc > 1 {
		desc = 0.25
	}
	baseline := (1-asc-desc)/2 + asc // baseline offset in em for line-height 1
	if tl != nil {
		for _, r := range ptx.runs {
			size := r.Size * pdfPt
			if size < 1 || size > 2000 || r.Text == "" {
				continue
			}
			cos, sin := math.Cos(r.Angle), math.Sin(r.Angle)
			for _, sg := range splitRun(r) {
				w := text.Measure(face, size, sg.measure, text.ShapeOptions{})
				sx := 1.0
				if w > 0 && sg.width > 0 {
					sx = sg.width * pdfPt / w
				}
				if sx < 0.05 || sx > 20 || math.IsNaN(sx) {
					sx = 1
				}
				left := (r.X + sg.offset*cos) * pdfPt
				top := (r.Y+sg.offset*sin)*pdfPt - baseline*size
				style := fmt.Sprintf("left:%.2fpx;top:%.2fpx;font-size:%.2fpx;transform-origin:0 %.2fpx;", left, top, size, baseline*size)
				tr := ""
				if math.Abs(r.Angle) > 1e-3 {
					tr += fmt.Sprintf("rotate(%.4frad) ", r.Angle)
				}
				if math.Abs(sx-1) > 1e-3 {
					tr += fmt.Sprintf("scaleX(%.4f)", sx)
				}
				if tr != "" {
					style += "transform:" + strings.TrimSpace(tr)
				}
				sp := d.CreateElement("span")
				sp.SetAttribute("style", style)
				sp.AppendChild(d.CreateTextNode(sg.text))
				tl.AppendChild(sp)
			}
			// a line break between runs for copied text and find (the
			// <br> lines are 1px high at the layer's top left)
			tl.AppendChild(d.CreateElement("br"))
		}
	}
	if al := v.linkDivs[i]; al != nil {
		for _, l := range ptx.links {
			a := d.CreateElement("a")
			a.SetAttribute("href", l.href)
			a.SetAttribute("style", fmt.Sprintf("left:%.2fpx;top:%.2fpx;width:%.2fpx;height:%.2fpx", l.x*pdfPt, l.y*pdfPt, l.w*pdfPt, l.h*pdfPt))
			if strings.HasPrefix(l.href, "#") {
				a.SetAttribute("aria-label", "Go to page")
			} else {
				a.SetAttribute("title", l.href)
				a.SetAttribute("rel", "noopener noreferrer")
			}
			al.AppendChild(a)
		}
	}
}

// runSegment is a piece of a text run placed on its own: runs are split
// at spaces wider than half an em (tab stops, justified gaps, table
// columns), where a substitute font's widths would misplace the rest of
// the run.
type runSegment struct {
	text    string  // shown text (with the separating space, for copying)
	measure string  // text whose width is fitted (without that space)
	offset  float64 // start along the baseline (points)
	width   float64 // fitted width (points)
}

const maxSegmentsPerRun = 64

func splitRun(r pdfrender.TextRun) []runSegment {
	runes := []rune(r.Text)
	if len(r.Offsets) != len(runes)+1 {
		return []runSegment{{text: r.Text, measure: r.Text, width: r.Width}}
	}
	var out []runSegment
	start := 0
	for i := 0; i <= len(runes); i++ {
		split := i == len(runes)
		if !split && runes[i] == ' ' && i > start && len(out) < maxSegmentsPerRun-1 {
			split = r.Offsets[i+1]-r.Offsets[i] > 0.5*r.Size
		}
		if !split {
			continue
		}
		seg := runSegment{measure: string(runes[start:i]), offset: r.Offsets[start], width: r.Offsets[i] - r.Offsets[start]}
		seg.text = seg.measure
		if i < len(runes) {
			seg.text += " "
		}
		if seg.measure != "" {
			out = append(out, seg)
		}
		start = i + 1
	}
	return out
}

// ---- view state ----

// fitZoom computes the zoom for a fit mode.
func (v *pdfViewer) fitZoom(mode string) float64 {
	vp := v.ds.viewport()
	availW := vp.W - 2*pdfPageGap - 16
	if v.ds.doc != nil && v.ds.doc.Body() != nil && v.ds.doc.Body().HasClass("side") {
		availW -= pdfSidebarW
	}
	availH := vp.H - pdfToolbarH - 2*pdfPageGap
	if vp.W <= 0 {
		availW, availH = 800, 600
	}
	maxW, maxH := 1.0, 1.0
	for i, g := range v.geom {
		if i > 50 {
			break
		}
		maxW = math.Max(maxW, g.W)
		maxH = math.Max(maxH, g.H)
	}
	g0 := pdfrender.PageGeometry{W: 612, H: 792}
	if len(v.geom) > 0 {
		g0 = v.geom[0]
	}
	zw := availW / (maxW * pdfPt)
	zp := math.Min(availW/(g0.W*pdfPt), availH/(g0.H*pdfPt))
	var z float64
	switch mode {
	case "width":
		z = zw
	case "page":
		z = zp
	default: // auto: fit width, at most 125%; landscape pages fit the page
		z = math.Min(zw, 1.25)
		if g0.W > g0.H {
			z = math.Min(z, zp)
		}
	}
	return pdfClamp(z, 0.25, 5)
}

func pdfClamp(v, lo, hi float64) float64 {
	if v < lo || v != v {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// setZoom applies a zoom, keeping the current scroll position's page
// point in place.
func (v *pdfViewer) setZoom(z float64, fit string, keepAnchor bool) {
	z = pdfClamp(z, 0.25, 5)
	if !v.bind() {
		v.zoom, v.fit = z, fit
		return
	}
	ds := v.ds
	anchorPage, anchorFrac := v.currentPage(), 0.0
	if t := ds.layoutTree(); t != nil && keepAnchor && anchorPage < len(v.pageDivs) {
		if bb, ok := t.BorderBox(v.pageDivs[anchorPage]); ok && bb.H() > 0 {
			anchorFrac = (ds.scrollY + pdfToolbarH - bb.Min.Y) / bb.H()
		}
	}
	v.zoom, v.fit = z, fit
	for i, div := range v.pageDivs {
		g := v.geom[i]
		div.SetAttribute("style", pageStyle(g, g.W*pdfPt*z, g.H*pdfPt*z))
		layer := fmt.Sprintf("width:%.2fpx;height:%.2fpx;transform:scale(%.4f)", g.W*pdfPt, g.H*pdfPt, z)
		if t := v.textDivs[i]; t != nil {
			t.SetAttribute("style", layer)
		}
		if a := v.linkDivs[i]; a != nil {
			a.SetAttribute("style", layer)
		}
	}
	if v.zoomBox != nil {
		v.zoomBox.SetValue(zoomLabel(z))
	}
	if keepAnchor {
		if t := ds.layoutTree(); t != nil && anchorPage < len(v.pageDivs) {
			if bb, ok := t.BorderBox(v.pageDivs[anchorPage]); ok {
				ds.scrollTo(ds.scrollX, bb.Min.Y+anchorFrac*bb.H()-pdfToolbarH)
			}
		}
	}
	ds.p.dirty = true
}

func (v *pdfViewer) zoomStep(dir int) {
	z := v.zoom
	next := z
	if dir > 0 {
		next = pdfZoomSteps[len(pdfZoomSteps)-1]
		for _, s := range pdfZoomSteps {
			if s > z+1e-3 {
				next = s
				break
			}
		}
	} else {
		next = pdfZoomSteps[0]
		for k := len(pdfZoomSteps) - 1; k >= 0; k-- {
			if pdfZoomSteps[k] < z-1e-3 {
				next = pdfZoomSteps[k]
				break
			}
		}
	}
	v.setZoom(next, "", true)
}

// currentPage returns the page at the top of the viewport.
func (v *pdfViewer) currentPage() int {
	ds := v.ds
	t := ds.layoutTree()
	if t == nil || len(v.pageDivs) == 0 {
		return 0
	}
	y := ds.scrollY + pdfToolbarH + ds.viewport().H*0.25
	lo, hi := 0, len(v.pageDivs)-1
	for lo < hi {
		mid := (lo + hi + 1) / 2
		bb, ok := t.BorderBox(v.pageDivs[mid])
		if !ok {
			return lo
		}
		if bb.Min.Y <= y {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	return lo
}

// goToPage scrolls page i (0-based) to the top, optionally at a point
// (x, y in PDF user space; NaN when unspecified).
func (v *pdfViewer) goToPage(i int, x, y float64) {
	if !v.bind() || len(v.pageDivs) == 0 {
		return
	}
	i = max(0, min(i, len(v.pageDivs)-1))
	ds := v.ds
	t := ds.layoutTree()
	if t == nil {
		return
	}
	bb, ok := t.BorderBox(v.pageDivs[i])
	if !ok {
		return
	}
	top := bb.Min.Y - pdfToolbarH - pdfPageGap/2
	if !math.IsNaN(y) || !math.IsNaN(x) {
		g := v.geom[i]
		px, py := x, y
		if math.IsNaN(px) {
			px = 0
		}
		if math.IsNaN(py) {
			py = 1e9 // top of the page
		}
		d := g.Matrix.Apply(geom.Pt(px, py))
		if !math.IsNaN(y) {
			top = bb.Min.Y + pdfClamp(d.Y, 0, g.H)*pdfPt*v.zoom - pdfToolbarH - 4
		}
	}
	ds.scrollTo(ds.scrollX, top)
	v.curPage = i
	if v.pageBox != nil {
		v.pageBox.SetValue(strconv.Itoa(i + 1))
	}
}

// applyViewParams interprets #page=N&zoom=Z&view=Fit... parameters
// (Adobe's open parameters, as Chrome and Firefox support them).
// Returns whether the fragment was a viewer fragment.
func (v *pdfViewer) applyViewParams(frag string, scroll bool) bool {
	vals, err := url.ParseQuery(strings.ReplaceAll(frag, "#", "&"))
	if err != nil || len(vals) == 0 {
		return false
	}
	handled := false
	if z := vals.Get("zoom"); z != "" {
		zs := strings.SplitN(z, ",", 2)[0]
		if f, err := strconv.ParseFloat(zs, 64); err == nil && f > 0 {
			if scroll {
				v.setZoom(f/100, "", false)
			} else {
				v.zoom, v.fit = pdfClamp(f/100, 0.25, 5), ""
			}
			handled = true
		}
	}
	if view := strings.ToLower(vals.Get("view")); view != "" {
		mode := ""
		switch {
		case strings.HasPrefix(view, "fith") || strings.HasPrefix(view, "fitbh"):
			mode = "width"
		case strings.HasPrefix(view, "fit"):
			mode = "page"
		}
		if mode != "" {
			if scroll {
				v.setZoom(v.fitZoom(mode), mode, false)
			} else {
				v.zoom, v.fit = v.fitZoom(mode), mode
			}
			handled = true
		}
	}
	if !scroll {
		return handled
	}
	if p := vals.Get("page"); p != "" {
		n, err := strconv.Atoi(p)
		if err == nil {
			x, y := math.NaN(), math.NaN()
			if xs := vals.Get("x"); xs != "" {
				if f, err := strconv.ParseFloat(xs, 64); err == nil {
					x = f
				}
			}
			if ys := vals.Get("y"); ys != "" {
				if f, err := strconv.ParseFloat(ys, 64); err == nil {
					y = f
				}
			}
			v.goToPage(n-1, x, y)
			handled = true
		}
	}
	if nd := vals.Get("nameddest"); nd != "" && v.doc != nil {
		if len(nd) <= 1024 {
			if dest, ok := v.doc.ResolveDest(pdfread.String(nd)); ok && dest.Page >= 0 {
				v.goToPage(dest.Page, dest.X, dest.Y)
				handled = true
			}
		}
	}
	return handled
}

// fragmentPage returns the 0-based page a #page= or #nameddest= fragment
// opens at (0 without one).
func (v *pdfViewer) fragmentPage(frag string) int {
	if frag == "" || len(frag) > 4096 {
		return 0
	}
	vals, err := url.ParseQuery(strings.ReplaceAll(frag, "#", "&"))
	if err != nil {
		return 0
	}
	page := 0
	if n, err := strconv.Atoi(vals.Get("page")); err == nil {
		page = n - 1
	} else if nd := vals.Get("nameddest"); nd != "" && len(nd) <= 1024 {
		if dest, ok := v.doc.ResolveDest(pdfread.String(nd)); ok {
			page = dest.Page
		}
	}
	return max(0, min(page, len(v.geom)-1))
}

// scrollToFragment is the fragment-navigation hook; true when handled.
func (v *pdfViewer) scrollToFragment(frag string) bool {
	if v.doc == nil || frag == "" {
		return false
	}
	return v.applyViewParams(frag, true)
}

// ---- trusted input ----

// onClick handles a trusted click on the viewer chrome; true when it
// was a viewer control.
func (v *pdfViewer) onClick(target *dom.Node) bool {
	el := target
	for i := 0; el != nil && i < 8; i, el = i+1, el.Parent {
		if el.Type == dom.ElementNode && el.HasAttribute("data-pdfv") && (el.IsHTMLElement("button")) {
			break
		}
	}
	if el == nil || el.Type != dom.ElementNode {
		return false
	}
	switch el.GetAttr("data-pdfv") {
	case "sidebar":
		body := v.ds.doc.Body()
		if body == nil {
			return true
		}
		if body.HasClass("side") {
			body.SetAttribute("class", "")
		} else {
			body.SetAttribute("class", "side")
		}
		if v.fit != "" {
			v.setZoom(v.fitZoom(v.fit), v.fit, true)
		}
	case "zoom-in":
		v.zoomStep(1)
	case "zoom-out":
		v.zoomStep(-1)
	case "fit":
		if v.fit == "page" {
			v.setZoom(v.fitZoom("width"), "width", false)
		} else {
			v.setZoom(v.fitZoom("page"), "page", true)
			v.goToPage(v.currentPage(), math.NaN(), math.NaN())
		}
	case "rotate":
		v.setRotation((v.rotate + 270) % 360)
	case "download":
		v.download()
	case "print":
		if v.ds.p.cfg.OnPrint != nil {
			v.ds.p.cfg.OnPrint()
		}
	case "submit-password":
		if pw := v.ds.doc.GetElementByID("pdfv-password"); pw != nil {
			v.submitPassword(pw.Value())
		}
	default:
		return false
	}
	return true
}

// onEnter handles Enter in a viewer text field (implicit submission).
func (v *pdfViewer) onEnter(field *dom.Node) bool {
	form := field.FormOwner()
	if form == nil || !form.HasAttribute("data-pdfv") {
		return false
	}
	val := strings.TrimSpace(field.Value())
	switch form.GetAttr("data-pdfv") {
	case "page":
		if n, err := strconv.Atoi(val); err == nil {
			v.goToPage(n-1, math.NaN(), math.NaN())
		} else if v.bind() {
			v.pageBox.SetValue(strconv.Itoa(v.currentPage() + 1))
		}
	case "zoom":
		val = strings.TrimSuffix(val, "%")
		if f, err := strconv.ParseFloat(strings.TrimSpace(val), 64); err == nil && f > 0 {
			v.setZoom(f/100, "", true)
		} else if v.zoomBox != nil {
			v.zoomBox.SetValue(zoomLabel(v.zoom))
		}
	case "password":
		v.submitPassword(field.Value())
	default:
		return false
	}
	return true
}

func (v *pdfViewer) submitPassword(pw string) {
	if !v.needPW || v.closed.Load() {
		return
	}
	src, ok := v.open(pw)
	if !ok {
		if el := v.ds.doc.GetElementByID("pdfv-password"); el != nil {
			el.SetValue("")
		}
		if msg := v.ds.doc.GetElementByID("pdfv-msg"); msg != nil {
			msg.SetTextContent("Incorrect password. Try again.")
		}
		return
	}
	// the viewer replaces the prompt in the same document (no history
	// entry, no new request)
	tmp := htmlp.ParseString(src, htmlp.ParseOptions{URL: v.ds.url.String()})
	d := v.ds.doc
	root := tmp.DocumentElement()
	if root == nil {
		return
	}
	adopted, err := d.AdoptNode(root)
	if err != nil {
		return
	}
	if old := d.DocumentElement(); old != nil {
		d.RemoveChild(old)
	}
	d.AppendChild(adopted)
	v.pageDivs = nil
	v.ds.p.dirty = true
}

// setRotation re-lays the pages out for a new rotation and drops the
// bitmaps and text layers.
func (v *pdfViewer) setRotation(rot int) {
	if !v.bind() {
		return
	}
	cur := v.currentPage()
	v.rotate = rot
	for i := range v.geom {
		if g, err := v.r.Geometry(i, rot); err == nil {
			v.geom[i] = g
		}
	}
	v.bitmaps = map[int]*pdfBitmap{}
	v.cacheUse = 0
	for i := range v.textBuilt {
		v.textBuilt[i] = false
		for _, layer := range []*dom.Node{v.textDivs[i], v.linkDivs[i]} {
			if layer == nil {
				continue
			}
			for c := layer.FirstChild; c != nil; {
				next := c.NextSibling
				layer.RemoveChild(c)
				c = next
			}
		}
	}
	z := v.zoom
	if v.fit != "" {
		z = v.fitZoom(v.fit)
	}
	v.setZoom(z, v.fit, false)
	v.goToPage(cur, math.NaN(), math.NaN())
	// text layers again, for the new rotation
	v.textQueued = false
	v.textGen.Add(1)
	v.textQ = make(chan int, len(v.geom))
	go v.textWorker(v.textQ, v.rotate, v.textGen.Load())
	v.queueText(cur)
}

// download saves the PDF through the download manager (the bytes
// already received: no second request).
func (v *pdfViewer) download() {
	p := v.ds.p
	dm := p.cfg.Downloads
	if dm == nil {
		p.console("warning", "PDF viewer: downloads are not available")
		return
	}
	name := lastPathSegment(v.url)
	if name == v.url.String() || !strings.HasSuffix(strings.ToLower(name), ".pdf") {
		base := strings.TrimSpace(v.title)
		if base == "" || len(base) > 120 {
			base = "document"
		}
		name = base + ".pdf"
	}
	resp := &netload.Response{URL: v.url, Status: 200, ContentType: "application/pdf", Body: v.data,
		Header: http.Header{"Content-Type": {"application/pdf"}}}
	req := download.Request{URL: v.url, Suggested: name, UserInitiated: true, Tab: p}
	if err := dm.StartResponse(req, resp, nil, nil); err != nil {
		p.console("error", "PDF download refused: "+err.Error())
	}
}

// printBitmap renders page i for print (synchronously: the document is
// being laid out for print on the event loop), at 2 device pixels per
// CSS px, keeping a few pages.
func (v *pdfViewer) printBitmap(i int) *image.RGBA {
	if img, ok := v.printBM[i]; ok {
		return img
	}
	if v.printBM == nil || v.printUse > pdfCacheBytes/2 {
		v.printBM = map[int]*image.RGBA{}
		v.printUse = 0
	}
	g := v.geom[i]
	scale := 2 * pdfPt
	if px := g.W * g.H * scale * scale; px > 24<<20 {
		scale *= math.Sqrt(float64(24<<20) / px)
	}
	b := &pdfread.Budget{MaxDecoded: pdfMaxDecoded, MaxPixels: pdfMaxImagePixels, Interrupt: v.closed.Load, Deadline: time.Now().Add(20 * time.Second)}
	var img *image.RGBA
	v.ds.p.safely("pdf print", func() {
		img, _ = v.r.RenderPage(i, pdfrender.RenderOptions{Scale: scale, Rotate: v.rotate, Budget: b, Print: true})
	})
	v.printBM[i] = img
	if img != nil {
		v.printUse += len(img.Pix)
	}
	return img
}

// isPDFEmbed reports an <embed> or <object> showing a PDF: the element
// gets a nested browsing context (frames.go) whose document is the
// viewer. Only PDFs: other plugin content is never loaded. The element
// is recognized by its type attribute or, without one, by a .pdf path.
func isPDFEmbed(n *dom.Node) bool {
	if n == nil || !(n.IsHTMLElement("embed") || n.IsHTMLElement("object")) {
		return false
	}
	src := n.GetAttr(frameSrcAttr(n))
	if strings.TrimSpace(src) == "" {
		return false
	}
	if t, ok := n.GetAttribute("type"); ok && strings.TrimSpace(t) != "" {
		mt := strings.ToLower(strings.TrimSpace(t))
		if i := strings.IndexByte(mt, ';'); i >= 0 {
			mt = strings.TrimSpace(mt[:i])
		}
		return isPDFMIME(mt)
	}
	u, err := url.Parse(strings.TrimSpace(src))
	return err == nil && strings.HasSuffix(strings.ToLower(u.Path), ".pdf")
}

// frameSrcAttr is the attribute holding a frame element's URL.
func frameSrcAttr(n *dom.Node) string {
	if n.IsHTMLElement("object") {
		return "data"
	}
	return "src"
}
