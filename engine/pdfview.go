package engine

import (
	"encoding/json"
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
	"unicode"

	"browser/css"
	"browser/dom"
	"browser/download"
	"browser/gfx/text"
	htmlp "browser/html"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/layout"
	"browser/netload"
	"browser/pdfread"
	"browser/pdfrender"
	"browser/platform"
	"browser/profile"
	"browser/webapi"
)

// Built-in PDF viewer.
//
// A navigation response of type application/pdf (or a body sniffed as
// one) becomes a viewer document built by the engine: a toolbar (page
// number box, zoom, fit, rotate, download, print), a sidebar (page
// thumbnails, and the outline when the document has one) and one box per
// page holding a <canvas> (the rendered page), a text layer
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
//   - Find in page and select all see the page text only: the toolbar
//     title, the outline titles and the thumbnail page numbers are
//     generated content (content: attr(data-t)), named for assistive
//     technologies by aria-label.
//   - Thumbnails render lazily like pages (when painted, at a small
//     scale, after the page jobs; downscaled from the page bitmap when
//     one is cached) and share the page bitmaps' LRU budget.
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
	pdfSidebarW        = 260.0   // default sidebar width
	pdfMaxThumbs       = 5000    // pages with a sidebar thumbnail
	pdfThumbW          = 108.0   // CSS px, portrait pages (Chromium's size, at pdfSidebarW)
	pdfThumbWLand      = 140.0   // landscape pages
	pdfSidebarMinVP    = 720.0   // narrower viewports open with the sidebar closed
	pdfPt              = 4.0 / 3 // CSS px per point at 100%
	pdfRenderDeadline  = 60 * time.Second
	pdfMaxBitmapPixels = 16 << 20 // one page bitmap (64 MiB)
	// a page bitmap is also limited to pdfViewportBitmapFactor times the
	// viewer's viewport in device pixels, but never below
	// pdfMinBitmapPixels: a 1x1 or tiny frame does not get 16 M pixel
	// bitmaps whatever the zoom its embedder asks for with #zoom=
	pdfViewportBitmapFactor = 8
	pdfMinBitmapPixels      = 1 << 20
	pdfFirstPageWait        = 5 * time.Second
	// per-render budgets, below pdfread's defaults: up to three renders
	// (two workers and the text worker) run at once per viewer
	pdfMaxDecoded     = 256 << 20 // decoded stream bytes
	pdfMaxImagePixels = 64 << 20  // decoded image pixels
)

// resizable sidebar (CSS px unless noted)
const (
	pdfSidebarMinW          = 160.0 // minimum sidebar width
	pdfSidebarMaxFrac       = 0.5   // maximum fraction of the viewer width
	pdfSidebarMinPageW      = 300.0 // minimum width kept for the pages
	pdfSidebarMaxPrefW      = 2000.0
	pdfSidebarKeyStep       = 20.0 // arrow key resize step
	pdfSidebarBigStep       = 60.0 // Shift+arrow resize step
	pdfSidebarThumbThrottle = 50 * time.Millisecond
	pdfViewerPrefsKey       = "pdfViewer" // profile prefs section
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
	side   bool   // the sidebar is open (body.side)
	// user's preferred sidebar width (CSS px), clamped to the viewport
	// whenever applied; lastSideW is the effective width currently in DOM
	sideW     float64
	lastSideW float64
	sbResize  *dom.Node
	sbDrag    *pdfSidebarDrag
	sbThumbAt time.Time

	pageDivs []*dom.Node
	canvases map[*dom.Node]int
	textDivs []*dom.Node
	linkDivs []*dom.Node
	pageBox  *dom.Node // page number input
	zoomBox  *dom.Node // zoom percentage input

	thumbCanvases map[*dom.Node]int
	thumbLinks    []*dom.Node // per page (fewer when over pdfMaxThumbs)
	thumbBoxes    []*dom.Node // the sized box around each thumbnail canvas
	curThumb      int         // thumbnail marked current (-1: none)

	textBuilt   []bool
	textQueued  bool
	paintQueued bool
	lastVP      [2]float64
	curPage     int
	wheelAcc    float64 // Ctrl+wheel delta accumulator (pdfzoom.go)

	// print: bitmaps rendered synchronously at print resolution while
	// the document is laid out for print (ds.printMedia)
	printBM  map[int]*image.RGBA
	printUse int

	// rendering (bitmaps are only touched on the event loop; workers
	// receive immutable job descriptions)
	bitmaps   map[int]*pdfBitmap
	thumbs    map[int]*pdfBitmap // sidebar thumbnails (same cacheUse budget)
	cacheUse  int
	useClock  uint64
	pending   map[int]*pdfJob
	thumbPend map[int]*pdfJob
	jobsMu    sync.Mutex
	jobs      []*pdfJob  // stack: the most recent request last (jobsMu)
	thumbJobs []*pdfJob  // the same for thumbnails, served after jobs (jobsMu)
	jobsCond  *sync.Cond // signalled on new jobs and on close (jobsMu)
	workers   int
	closed    atomic.Bool
	done      chan struct{}
	textQ     chan int
	textStop  chan struct{}
	textGen   atomic.Int64 // bumped when text layers are rebuilt (rotation): older workers stop
	needPW    bool
	// page image budget (imagebudget.go): bitmaps are charged to the
	// document's image account; when a bitmap did not fit, no page
	// without one is requested again until image bytes are released in
	// the page (deniedRel != relGen)
	denied    bool
	deniedRel uint64
	blocking  bool // holds a load blocker until the first page is rendered
	firstPage int  // the page shown first (#page=, #nameddest=)

	fm *pdfForm // the document's form, nil without one (pdfform.go)
}

type pdfBitmap struct {
	img    *image.RGBA
	scale  float64
	rotate int
	used   uint64
	fgen   uint64 // form generation of the page when rendered (pdfform.go)
}

type pdfJob struct {
	page   int
	scale  float64
	rotate int
	thumb  bool        // a sidebar thumbnail
	src    *image.RGBA // thumbnail: downscale this page bitmap (immutable) instead of rendering
	srcSc  float64     // src's pixels per point
	fgen   uint64      // form generation of the page at request time
	cancel atomic.Bool
}

type pdfSidebarDrag struct {
	pid     int     // 0 for mouse, pointerId for touch
	startX  float64 // pointer client X at start (CSS px)
	startW  float64 // effective sidebar width at start (CSS px)
	rtl     bool    // right-docked sidebar (RTL) at drag start
	slop    float64 // movement threshold before resizing (double-click tolerance)
	moved   bool
	changed bool
}

type pdfViewerPrefs struct {
	SidebarWidth float64 `json:"sidebarWidth,omitempty"`
}

// pdfRenderSem bounds concurrent page renders in the process (each viewer
// has its own workers; a page may hold many viewers in frames).
var pdfRenderSem = make(chan struct{}, max(2, min(runtime.NumCPU()/2, 4)))

// loadPDF shows resp as a PDF viewer document.
func (ds *docState) loadPDF(resp *netload.Response) {
	ds.cbDrop() // no list rules in the viewer (contentblock.go)
	// no JavaScript: the viewer document has no script window at all
	// (as internal pages), so neither the PDF nor a same-origin opener
	// or parent can script it
	ds.scripting = false
	ds.doc.ScriptingEnabled = false
	if _, ok := ds.win.(nullWindow); !ok {
		ds.p.safely("window close", ds.win.Close) // i18n:ignore (task name)
		ds.win = nullWindow{doc: ds.doc}
	}
	v := &pdfViewer{ds: ds, data: resp.Body, url: ds.url, canvases: map[*dom.Node]int{}, bitmaps: map[int]*pdfBitmap{},
		thumbs: map[int]*pdfBitmap{}, pending: map[int]*pdfJob{}, thumbPend: map[int]*pdfJob{}, fit: "auto", zoom: 1, curThumb: -1}
	v.jobsCond = sync.NewCond(&v.jobsMu)
	ds.pdf = v
	if ds.parent == nil {
		ds.p.pdfEnterTop(ds) // pdfzoom.go: Ctrl+S (pdfform.go) and 100% viewer DPR
	}
	if html, ok := v.open(""); ok {
		ds.loadString(html, ds.url)
	}
	if ds.parent == nil {
		ds.p.pdfZoomNotify() // pdfzoom.go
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
		msg := i18n.T("pdfview.load_failed", "This PDF document could not be displayed.")
		if err != nil { // the parser's detail stays English
			msg += " (" + err.Error() + ")"
		}
		v.close()
		return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><title>` + html.EscapeString(lastPathSegment(ds.url)) + `</title><body style="font-family:sans-serif;padding:2em;background:#525659;color:#fff">` +
			html.EscapeString(msg) + `</body>`, true
	}
	v.needPW = false
	v.doc = doc
	v.r = pdfrender.New(doc, pdfrender.Options{Fonts: ds.fontDB(), Memory: pdfMemory{ds}})
	v.fm = newPDFForm(v) // fillable form fields (pdfform.go)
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
	// the sidebar (thumbnails, outline) opens with multi-page documents
	// and documents with an outline, unless the window is narrow
	v.sideW = readPDFSidebarWidth(v.prefStore())
	v.lastSideW = v.sidebarWidth()
	v.side = (n > 1 || len(doc.Outline()) > 0) && ds.viewport().W >= pdfSidebarMinVP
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
	if v.done != nil {
		close(v.done)
	}
	v.sbDrag = nil
	pdfTopViewers.CompareAndDelete(v.ds.p, v)
	if v.ds.parent == nil && v.ds.p.cur == v.ds {
		if !v.ds.unloaded {
			v.ds.p.pdfSyncTop() // failed open: restore normal page zoom
		} else {
			v.ds.p.pdfz.zoomBits.Store(0)
		}
	}
	v.jobsMu.Lock()
	for _, j := range v.jobs {
		j.cancel.Store(true)
	}
	for _, j := range v.pending {
		j.cancel.Store(true)
	}
	for _, j := range v.thumbJobs {
		j.cancel.Store(true)
	}
	v.jobs, v.thumbJobs = nil, nil
	v.jobsCond.Broadcast()
	v.jobsMu.Unlock()
	v.bitmaps = map[int]*pdfBitmap{}
	v.thumbs = map[int]*pdfBitmap{}
	v.releaseBitmapBytes(v.cacheUse)
	v.cacheUse = 0
	if v.r != nil {
		v.r.Flush()
	}
}

// pdfMemory charges a renderer's caches (decoded images, parsed fonts)
// to the document's image budget (goroutine-safe).
type pdfMemory struct{ ds *docState }

func (m pdfMemory) Reserve(n int64) bool { return m.ds.reserveImageBytes(n) }
func (m pdfMemory) Release(n int64)      { m.ds.releaseImageBytes(n) }

// releaseBitmapBytes returns n bytes of page bitmaps to the image budget
// (loop goroutine).
func (v *pdfViewer) releaseBitmapBytes(n int) {
	if n > 0 {
		v.ds.releaseImageBytes(int64(n))
		v.ds.p.mem.relGen++
	}
}

// ---- HTML ----

const pdfViewerCSS = `
html,body{margin:0;padding:0;background:#525659;color:#fff;font-family:sans-serif}
#tb{position:fixed;top:0;left:0;right:0;height:48px;background:#323639;color:#f1f1f1;display:flex;align-items:center;
 box-shadow:0 1px 4px rgba(0,0,0,.5);z-index:10;font-size:13px;white-space:nowrap;overflow:hidden;user-select:none}
#tb .grp{display:flex;align-items:center;margin:0 6px;flex:none}
#tb .lft{flex:1 1 0;min-width:48px;display:flex;align-items:center;overflow:hidden}
#tb .grp.end{flex:1 1 0;justify-content:flex-end}
#tb .ttl{flex:1 1 0;min-width:0;overflow:hidden;text-overflow:ellipsis;margin-inline-start:6px;font-size:14px}
#tb .ttl::before,#pdfv-count::before{content:attr(data-t)}
#tb .sep{width:1px;height:20px;background:#5f6368;margin:0 8px}
#tb .opt{display:flex;align-items:center}
#tb span.sep{display:block}
#tb button{background:transparent;border:0;color:#f1f1f1;width:34px;height:34px;border-radius:17px;padding:7px;margin:0 1px;cursor:pointer}
#tb button:hover{background:#4a4d51}
#tb button svg{width:20px;height:20px;fill:#f1f1f1;display:block}
#tb form{margin:0;display:flex;align-items:center}
#tb input{background:#191b1c;color:#f1f1f1;border:0;border-radius:2px;height:22px;text-align:center;font-size:13px;padding:0 2px;margin:0 4px}
#tb input.pg{width:36px}
#tb input.zm{width:48px}
#tb button:focus-visible,#tb input:focus-visible,#sbt button:focus-visible,#ol a:focus-visible,#th a:focus-visible{outline:2px solid #8ab4f8;outline-offset:-2px}
@media (max-width:560px){#tb .ttl,#tb .opt{display:none}}
@media (max-width:400px){#tb .zm,#pdfv-count,#tb .sep{display:none}}
#sb{position:fixed;top:48px;inset-inline-start:0;bottom:0;width:var(--sbw, 260px);background:#323639;color-scheme:dark;overflow:hidden;display:none;flex-direction:column;z-index:9;font-size:13px;user-select:none}
body.side #sb{display:flex}
#sbr{position:fixed;top:48px;bottom:0;inset-inline-start:var(--sbw, 260px);margin-inline-start:-4px;width:8px;cursor:col-resize;touch-action:none;z-index:10;display:none;user-select:none}
#sbr::after{content:"";position:absolute;top:0;bottom:0;left:3px;width:2px;background:rgba(255,255,255,.12)}
#sbr:hover::after,#sbr:focus-visible::after,body.sb-drag #sbr::after{background:#8ab4f8}
#sbr:focus-visible{outline:2px solid #8ab4f8;outline-offset:-2px}
body.side #sbr{display:block}
body.sb-drag,body.sb-drag *{cursor:col-resize!important;user-select:none!important}
@media (pointer:coarse){#sbr{width:20px;margin-inline-start:-10px}#sbr::after{left:9px}}
#th,#ol{flex:1 1 0;min-height:0;overflow:auto}
#sbt{display:none;flex:none;justify-content:center;padding:8px 0 0 0}
#sb.has-ol #sbt{display:flex}
#sbt button{background:transparent;border:0;width:34px;height:34px;border-radius:17px;padding:7px;margin:0 4px;cursor:pointer}
#sbt button:hover,#sbt button[aria-pressed=true]{background:#4a4d51}
#sbt button svg{width:20px;height:20px;fill:#e8eaed;display:block}
#ol{display:none}
#sb.ol #ol{display:block}
#sb.ol #th{display:none}
#ol ul{list-style:none;margin:0;padding:0;padding-inline-start:14px}
#ol>ul{padding:8px 4px;padding-inline-start:8px;padding-inline-end:4px}
#ol li{margin:0}
#ol a{display:block;color:#e8eaed;text-decoration:none;padding:5px 6px;border-radius:3px;overflow:hidden;text-overflow:ellipsis;white-space:nowrap}
#ol a::before,#th .tn::before{content:attr(data-t)}
#ol a:hover{background:#4a4d51}
#th{padding:16px 0 4px 0}
#th a{display:block;width:max-content;margin:0 auto 12px auto;color:#e8eaed;text-decoration:none;text-align:center;padding:4px;border-radius:4px}
#th a:hover{background:#4a4d51}
#th .tc{display:block;margin:0 auto;background:#fff;box-shadow:0 1px 3px rgba(0,0,0,.6)}
#th a.cur .tc{box-shadow:0 0 0 4px #8ab4f8}
#th .tc>canvas{display:block;width:100%;height:100%}
#th .tn{display:block;font-size:12px;line-height:16px;margin-top:6px}
#pages{padding:60px 0 12px 0;display:flex;flex-direction:column;align-items:center}
body.side #pages{margin-inline-start:var(--sbw, 260px)}
.page{position:relative;margin:0 auto 12px auto;background:#fff;box-shadow:0 2px 6px rgba(0,0,0,.45);overflow:hidden;flex:none}
.page>canvas{position:absolute;left:0;top:0;width:100%;height:100%}
.tl,.al{position:absolute;left:0;top:0;transform-origin:0 0}
.tl{mix-blend-mode:multiply;line-height:1;font-family:sans-serif;font-size:1px}
.tl span{position:absolute;white-space:pre;color:transparent;transform-origin:0 0;cursor:text}
.tl span::selection{background:#8ab4f8;color:transparent}
.al a{position:absolute;display:block}
@page{margin:0}
@media print{html,body{background:#fff}#tb,#sb,#sbr,.tl,.al{display:none!important}#pages{padding:0!important;margin:0!important;display:block}
 .page{box-shadow:none;margin:0 auto!important;width:var(--w)!important;height:var(--h)!important;break-after:page;break-inside:avoid}}
`

const (
	icoMenu    = `<svg viewBox="0 0 24 24"><path d="M3 6h18v2H3zm0 5h18v2H3zm0 5h18v2H3z"/></svg>`
	icoMinus   = `<svg viewBox="0 0 24 24"><path d="M5 11h14v2H5z"/></svg>`
	icoPlus    = `<svg viewBox="0 0 24 24"><path d="M11 5h2v6h6v2h-6v6h-2v-6H5v-2h6z"/></svg>`
	icoFit     = `<svg viewBox="0 0 24 24"><path d="M4 4h6v2H6v4H4zm10 0h6v6h-2V6h-4zM4 14h2v4h4v2H4zm14 0h2v6h-6v-2h4z"/></svg>`
	icoRotate  = `<svg viewBox="0 0 24 24"><path d="M7.1 8.5 5.7 7.1A8 8 0 0 0 4 11h2a6 6 0 0 1 1.1-2.5zM6 13H4a8 8 0 0 0 1.7 3.9l1.4-1.4A6 6 0 0 1 6 13zm1.1 5.3A8 8 0 0 0 11 20v-2a6 6 0 0 1-2.5-1.1zM13 4V1L8.5 5.5 13 10V6a6 6 0 0 1 0 12v2a8 8 0 0 0 0-16z"/></svg>`
	icoSave    = `<svg viewBox="0 0 24 24"><path d="M19 9h-4V3H9v6H5l7 7zM5 18v2h14v-2z"/></svg>`
	icoThumbs  = `<svg viewBox="0 0 24 24"><path d="M4 3h7v8H4zm9 0h7v8h-7zM4 13h7v8H4zm9 0h7v8h-7z"/></svg>`
	icoOutline = `<svg viewBox="0 0 24 24"><path d="M3 5h2v2H3zm4 0h14v2H7zm-4 6h2v2H3zm4 0h14v2H7zm-4 6h2v2H3zm4 0h14v2H7z"/></svg>`
	icoPrint   = `<svg viewBox="0 0 24 24"><path d="M19 8H5a3 3 0 0 0-3 3v6h4v4h12v-4h4v-6a3 3 0 0 0-3-3zm-3 11H8v-5h8zm3-7a1 1 0 1 1 0-2 1 1 0 0 1 0 2zM18 3H6v4h12z"/></svg>`
)

func pdfButton(act, title, icon string) string {
	title = html.EscapeString(title) // translated
	return `<button type="button" data-pdfv="` + act + `" title="` + title + `" aria-label="` + title + `">` + icon + `</button>`
}

func (v *pdfViewer) viewerHTML() string {
	var b strings.Builder
	b.Grow(4096 + 256*len(v.geom))
	lang := i18n.Current()
	b.WriteString(`<!DOCTYPE html><html lang="` + lang.Tag() + `"`)
	if isRTLLang(lang) {
		b.WriteString(` dir="rtl"`)
	}
	b.WriteString(`><head><meta charset="utf-8"><title>`)
	b.WriteString(html.EscapeString(v.title))
	b.WriteString(`</title><style>`)
	b.WriteString(pdfViewerCSS)
	if v.fm != nil {
		b.WriteString(pdfFormCSS)
	}
	b.WriteString(`</style></head><body`)
	outline := v.doc.Outline()
	if v.side {
		b.WriteString(` class="side"`)
	}
	fmt.Fprintf(&b, ` style="--sbw:%.0fpx"`, v.sidebarWidth())
	// toolbar: [sidebar, title] [page, zoom, fit, rotate] [download,
	// print]; the two sides share the free width so the middle group is
	// centered, and narrow windows drop the title, then fit/rotate, then
	// the zoom field and page count (pdfViewerCSS)
	b.WriteString(`><div id="tb" role="toolbar"><div class="lft"><div class="grp">`)
	b.WriteString(pdfButton("sidebar", i18n.T("pdfview.toggle_sidebar", "Toggle sidebar"), icoMenu))
	// the title and page count are generated content: not found by find
	// in page, not selected with the document text
	b.WriteString(`</div><div class="ttl" role="heading" aria-label="` + html.EscapeString(v.title) + `" data-t="` + html.EscapeString(v.title) + `"></div></div>`)
	// the page box holds plain digits (onEnter parses it); the count is
	// "/ N" in the UI language
	b.WriteString(`<div class="grp mid"><form data-pdfv="page"><input class="pg" id="pdfv-page" name="page" value="1" aria-label="` + html.EscapeString(i18n.T("pdfview.page_number", "Page number")) + `"></form><span id="pdfv-count" data-t="`)
	b.WriteString(html.EscapeString(i18n.T("pdfview.page_count", "/ {count}", "count", i18n.Raw(strconv.Itoa(len(v.geom))))))
	b.WriteString(`"></span><div class="sep"></div>`)
	b.WriteString(pdfButton("zoom-out", i18n.T("pdfview.zoom_out", "Zoom out"), icoMinus))
	b.WriteString(`<form data-pdfv="zoom"><input class="zm" id="pdfv-zoom" name="zoom" value="` + html.EscapeString(zoomLabel(v.zoom)) + `" aria-label="` + html.EscapeString(i18n.T("pdfview.zoom_level", "Zoom level")) + `"></form>`)
	b.WriteString(pdfButton("zoom-in", i18n.T("pdfview.zoom_in", "Zoom in"), icoPlus))
	b.WriteString(`<span class="opt"><span class="sep"></span>`)
	b.WriteString(pdfButton("fit", i18n.T("pdfview.fit", "Fit to page / width"), icoFit))
	b.WriteString(pdfButton("rotate", i18n.T("pdfview.rotate", "Rotate counterclockwise"), icoRotate))
	b.WriteString(`</span></div><div class="grp end">`)
	b.WriteString(pdfButton("download", i18n.T("pdfview.download", "Download"), icoSave))
	b.WriteString(pdfButton("print", i18n.T("pdfview.print", "Print"), icoPrint))
	b.WriteString(`</div></div>`)
	b.WriteString(v.fm.noticeHTML())
	v.writeSidebar(&b, outline)
	b.WriteString(`<div id="pages">`)
	for i, g := range v.geom {
		w, h := g.W*pdfPt*v.zoom, g.H*pdfPt*v.zoom
		fmt.Fprintf(&b, `<div class="page" id="page%d" data-page-number="%d" style="%s"><canvas aria-hidden="true"></canvas><div class="tl" style="width:%.2fpx;height:%.2fpx;transform:scale(%.4f)"></div><div class="al" style="width:%.2fpx;height:%.2fpx;transform:scale(%.4f)"></div>`,
			i+1, i+1, pageStyle(g, w, h), g.W*pdfPt, g.H*pdfPt, v.zoom, g.W*pdfPt, g.H*pdfPt, v.zoom)
		if v.fm != nil {
			v.fm.layerHTML(&b, i)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`</div></body></html>`)
	return b.String()
}

// pageStyle is the style attribute of a page box: its size at the zoom
// and, for print, its real size.
func pageStyle(g pdfrender.PageGeometry, w, h float64) string {
	return fmt.Sprintf("width:%.2fpx;height:%.2fpx;--w:%.2fpx;--h:%.2fpx", w, h, g.W*pdfPt, g.H*pdfPt)
}

// writeSidebar writes the sidebar: page thumbnails (canvases painted by
// canvas, lazily) and the outline, with a switch between the two when
// the document has an outline (as Chromium's viewer). Labels are
// generated content, so that find in page skips the sidebar.
func (v *pdfViewer) writeSidebar(b *strings.Builder, outline []*pdfread.OutlineItem) {
	thumbs := len(v.geom) <= pdfMaxThumbs
	cls := ""
	switch {
	case len(outline) > 0 && thumbs:
		cls = ` class="has-ol"`
	case len(outline) > 0:
		cls = ` class="ol"` // outline only
	}
	thumbsLabel := html.EscapeString(i18n.T("pdfview.thumbnails", "Thumbnails"))
	outlineLabel := html.EscapeString(i18n.T("pdfview.outline", "Document outline"))
	b.WriteString(`<nav id="sb" aria-label="` + html.EscapeString(i18n.T("pdfview.sidebar", "Sidebar")) + `"` + cls + `>`)
	if len(outline) > 0 && thumbs {
		b.WriteString(`<div id="sbt" role="toolbar">`)
		b.WriteString(`<button type="button" data-pdfv="sb-thumbs" title="` + thumbsLabel + `" aria-label="` + thumbsLabel + `" aria-pressed="true">` + icoThumbs + `</button>`)
		b.WriteString(`<button type="button" data-pdfv="sb-outline" title="` + outlineLabel + `" aria-label="` + outlineLabel + `" aria-pressed="false">` + icoOutline + `</button>`)
		b.WriteString(`</div>`)
	}
	if thumbs {
		sbW := v.sidebarWidth()
		b.WriteString(`<div id="th" aria-label="` + thumbsLabel + `">`)
		for i, g := range v.geom {
			w, h := thumbSizeFor(g, sbW)
			n := strconv.Itoa(i + 1)
			label := html.EscapeString(i18n.T("pdfview.page_n", "Page {n}", "n", i18n.Raw(n)))
			fmt.Fprintf(b, `<a class="th" href="#page=%s" aria-label="%s"><span class="tc" style="width:%.0fpx;height:%.0fpx"><canvas aria-hidden="true"></canvas></span><span class="tn" data-t="%s"></span></a>`, n, label, w, h, n)
		}
		b.WriteString(`</div>`)
	}
	if len(outline) > 0 {
		b.WriteString(`<div id="ol" aria-label="` + outlineLabel + `">`)
		writeOutline(b, outline, 0)
		b.WriteString(`</div>`)
	}
	b.WriteString(`</nav>`)
	lo, hi := v.sidebarBounds()
	cur := v.sidebarWidth()
	resizeLabel := html.EscapeString(i18n.T("pdfview.resize_sidebar", "Resize sidebar"))
	fmt.Fprintf(b, `<div id="sbr" role="separator" tabindex="0" aria-orientation="vertical" aria-controls="sb" aria-label="%s" title="%s" aria-valuemin="%.0f" aria-valuemax="%.0f" aria-valuenow="%.0f"></div>`,
		resizeLabel, resizeLabel, lo, hi, cur)
}

// thumbSizeFor is the CSS size of a page thumbnail for sidebar width sbW.
func thumbSizeFor(g pdfrender.PageGeometry, sbW float64) (w, h float64) {
	ratio := pdfClamp(sbW/pdfSidebarW, pdfSidebarMinW/pdfSidebarW, 3)
	base := pdfThumbW
	if g.W > g.H {
		base = pdfThumbWLand
	}
	w = math.Round(base * ratio)
	if maxW := math.Floor(math.Max(48, sbW-44)); w > maxW {
		w = maxW
	}
	h = 0
	if g.W > 0 {
		h = w * g.H / g.W
	}
	return w, math.Round(pdfClamp(h, 8, 3*w))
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
			title = i18n.T("pdfview.untitled", "(untitled)")
		}
		// the title is generated content (not found by find in page)
		t := html.EscapeString(title)
		if href != "" {
			rel := ""
			if !strings.HasPrefix(href, "#") {
				rel = ` rel="noopener noreferrer"` // as annotation links
			}
			b.WriteString(`<a href="` + html.EscapeString(href) + `"` + rel + ` title="` + t + `" aria-label="` + t + `" data-t="` + t + `">`)
		} else {
			b.WriteString(`<a aria-label="` + t + `" data-t="` + t + `">`)
		}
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
	www := strings.HasPrefix(strings.ToLower(uri), "www.")
	u, err := url.Parse(uri)
	if err != nil || u.Scheme == "" {
		// "www.example.com" style targets (checked as http URLs)
		if www {
			return safeLinkURI("http://" + uri)
		}
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
		// no credentials (as the engine's other scraped links), and a
		// real host ("http:javascript:..." and "https:/\\host" are opaque
		// or host-less)
		if u.User != nil || u.Host == "" || u.Opaque != "" {
			return ""
		}
		return u.String()
	case "mailto":
		return u.String()
	}
	return ""
}

// zoomLabel is the zoom box's text: a whole percentage in the UI
// language ("125%", French "125 %"), read back by parsePDFZoom.
func zoomLabel(z float64) string {
	return i18n.FormatPercent(i18n.Current(), math.Round(z*100))
}

// parsePDFZoom reads a zoom box percentage: digits with an optional
// decimal point or comma, a percent sign and spaces (no-break ones too),
// so that zoomLabel's text in any UI language parses.
func parsePDFZoom(s string) (float64, bool) {
	if len(s) > 64 {
		return 0, false
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		case r >= '０' && r <= '９': // full-width digits (CJK input)
			b.WriteRune('0' + r - '０')
		case r == '.' || r == ',':
			b.WriteByte('.')
		case r == '%' || r == '％' || unicode.IsSpace(r):
		default:
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(b.String(), 64)
	if err != nil || !(f > 0) || math.IsInf(f, 0) {
		return 0, false
	}
	return f, true
}

func (v *pdfViewer) passwordHTML() string {
	msg := i18n.T("pdfview.password_prompt", "This document is password protected. Please enter a password.")
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><meta charset="utf-8"><title>` + html.EscapeString(lastPathSegment(v.ds.url)) + `</title><style>
body{margin:0;background:#525659;font-family:sans-serif;color:#202124}
.box{width:360px;margin:20vh auto;background:#fff;border-radius:8px;padding:24px;box-shadow:0 2px 10px rgba(0,0,0,.4)}
h1{font-size:16px;margin:0 0 16px} p{font-size:13px;color:#5f6368;margin:0 0 12px}
input{width:100%;box-sizing:border-box;padding:6px 8px;font-size:14px;border:1px solid #dadce0;border-radius:4px}
button{margin-top:16px;background:#1a73e8;color:#fff;border:0;border-radius:4px;padding:8px 20px;font-size:14px;cursor:pointer;float:right}
</style></head><body><div class="box"><h1>` + html.EscapeString(i18n.T("pdfview.password_title", "Password required")) + `</h1><p id="pdfv-msg">` + html.EscapeString(msg) + `</p>
<form data-pdfv="password"><input type="password" name="password" id="pdfv-password" autofocus aria-label="` + html.EscapeString(i18n.T("pdfview.password_label", "Password")) + `"><button type="button" data-pdfv="submit-password">` + html.EscapeString(i18n.T("pdfview.submit", "Submit")) + `</button></form><div style="clear:both"></div></div></body></html>`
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
	v.fm.bind(pageDivs)
	v.pageBox = d.GetElementByID("pdfv-page")
	v.zoomBox = d.GetElementByID("pdfv-zoom")
	v.sbResize = d.GetElementByID("sbr")
	v.thumbCanvases = map[*dom.Node]int{}
	v.thumbLinks, v.thumbBoxes = nil, nil
	if th := d.GetElementByID("th"); th != nil {
		for a := th.FirstChild; a != nil && len(v.thumbLinks) < len(v.geom); a = a.NextSibling {
			if a.Type != dom.ElementNode || !a.HasClass("th") {
				continue
			}
			box := a.FirstChild
			var cv *dom.Node
			if box != nil {
				cv = box.FirstChild
			}
			if cv != nil && cv.IsHTMLElement("canvas") {
				v.thumbCanvases[cv] = len(v.thumbLinks)
			}
			v.thumbLinks = append(v.thumbLinks, a)
			v.thumbBoxes = append(v.thumbBoxes, box)
		}
	}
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
		if i, ok := v.thumbCanvases[n]; ok {
			if v.ds.printMedia != nil {
				return nil, true
			}
			return v.thumbBitmap(i), true
		}
		return nil, false
	}
	if v.ds.printMedia != nil {
		return v.printBitmap(i), true
	}
	v.printBM, v.printUse = nil, 0
	want := v.pageScale(i)
	bm := v.bitmaps[i]
	// while dragging the sidebar edge, keep scaling the cached page bitmap
	// rather than re-rendering on every drag step
	if v.sbDrag == nil && (bm == nil || math.Abs(bm.scale-want) > 1e-6 || bm.rotate != v.rotate || bm.fgen < v.fm.gen(i)) && (bm != nil || v.mayRequest()) {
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

// thumbBitmap returns the thumbnail of page i (nil while it renders)
// and schedules it when missing or stale: downscaled from a cached page
// bitmap, else rendered at the thumbnail scale after the page jobs.
func (v *pdfViewer) thumbBitmap(i int) *image.RGBA {
	if i >= len(v.geom) {
		return nil
	}
	want := v.thumbScale(i)
	bm := v.thumbs[i]
	// defer thumbnail re-rendering while the user drags the sidebar handle:
	// the canvas CSS scales the cached bitmap until release
	if v.sbDrag == nil && (bm == nil || math.Abs(bm.scale-want) > 1e-6 || bm.rotate != v.rotate || bm.fgen < v.fm.gen(i)) {
		var src *image.RGBA
		srcSc := 0.0
		if pb := v.bitmaps[i]; pb != nil && pb.rotate == v.rotate && pb.scale >= want && pb.fgen >= v.fm.gen(i) {
			src, srcSc = pb.img, pb.scale
		}
		if bm != nil || v.mayRequest() {
			v.requestJob(i, want, true, src, srcSc)
		}
	}
	if bm != nil && bm.rotate == v.rotate {
		v.useClock++
		bm.used = v.useClock
		return bm.img
	}
	return nil
}

// thumbScale is the bitmap pixels per point of page i's thumbnail.
func (v *pdfViewer) thumbScale(i int) float64 {
	w, _ := thumbSizeFor(v.geom[i], v.sidebarWidth())
	s := w * v.ds.p.dpr / math.Max(v.geom[i].W, 1)
	return math.Max(math.Round(s*64)/64, 1.0/64)
}

// renderScale returns bitmap pixels per point.
func (v *pdfViewer) renderScale() float64 {
	s := v.zoom * pdfPt * v.ds.p.dpr
	// quantize so that tiny dpr changes do not re-render everything
	return math.Round(s*64) / 64
}

// pageScale is renderScale limited so that a page bitmap stays under
// pdfMaxBitmapPixels and pdfViewportBitmapFactor viewports (deeper zooms
// are upscaled when painted).
func (v *pdfViewer) pageScale(i int) float64 {
	s := v.renderScale()
	if i < len(v.geom) {
		vp := v.ds.viewport()
		maxPx := math.Min(pdfMaxBitmapPixels, math.Max(pdfMinBitmapPixels, pdfViewportBitmapFactor*vp.W*vp.H*vp.DPR*vp.DPR))
		if px := v.geom[i].W * v.geom[i].H * s * s; px > maxPx {
			s *= math.Sqrt(maxPx / px)
			s = math.Floor(s*64) / 64
		}
	}
	return math.Max(s, 1.0/64)
}

// mayRequest reports whether pages without a bitmap may be rendered: not
// while the last bitmap did not fit the page image budget and nothing
// was released since.
func (v *pdfViewer) mayRequest() bool {
	return !v.denied || v.deniedRel != v.ds.p.mem.relGen
}

func (v *pdfViewer) request(i int, scale float64) { v.requestJob(i, scale, false, nil, 0) }

// requestJob queues a page (or thumbnail) render on top of its stack.
func (v *pdfViewer) requestJob(i int, scale float64, thumb bool, src *image.RGBA, srcSc float64) {
	if v.closed.Load() {
		return
	}
	v.jobsMu.Lock()
	defer v.jobsMu.Unlock()
	pending, jobs := v.pending, &v.jobs
	if thumb {
		pending, jobs = v.thumbPend, &v.thumbJobs
	}
	fgen := v.fm.gen(i)
	if j := pending[i]; j != nil {
		if j.scale == scale && j.rotate == v.rotate && j.fgen == fgen {
			// move to the front of the stack
			for k, q := range *jobs {
				if q == j {
					copy((*jobs)[k:], (*jobs)[k+1:])
					(*jobs)[len(*jobs)-1] = j
					break
				}
			}
			return
		}
		j.cancel.Store(true)
	}
	j := &pdfJob{page: i, scale: scale, rotate: v.rotate, thumb: thumb, src: src, srcSc: srcSc, fgen: fgen}
	pending[i] = j
	*jobs = append(*jobs, j)
	// drop requests far down the stack (pages scrolled past quickly)
	if len(*jobs) > 64 {
		old := (*jobs)[0]
		old.cancel.Store(true)
		if pending[old.page] == old {
			delete(pending, old.page)
		}
		*jobs = (*jobs)[1:]
	}
	v.jobsCond.Signal()
}

func (v *pdfViewer) startWorkers() {
	v.workers = max(1, min(runtime.NumCPU()/2, 2))
	v.done = make(chan struct{})
	v.textQ = make(chan int, len(v.geom))
	v.textStop = make(chan struct{})
	for i := 0; i < v.workers; i++ {
		go v.worker()
	}
	go v.textWorker(v.textQ, v.textStop, v.rotate, v.textGen.Load())
}

// nextJob waits for the most recent job; nil once the viewer is closed.
func (v *pdfViewer) nextJob() *pdfJob {
	v.jobsMu.Lock()
	defer v.jobsMu.Unlock()
	for !v.closed.Load() {
		for len(v.jobs) > 0 {
			j := v.jobs[len(v.jobs)-1]
			v.jobs[len(v.jobs)-1] = nil
			v.jobs = v.jobs[:len(v.jobs)-1]
			if !j.cancel.Load() {
				return j
			}
		}
		// thumbnails once no page waits
		for len(v.thumbJobs) > 0 {
			j := v.thumbJobs[len(v.thumbJobs)-1]
			v.thumbJobs[len(v.thumbJobs)-1] = nil
			v.thumbJobs = v.thumbJobs[:len(v.thumbJobs)-1]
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
	if j.src != nil {
		v.finish(j, downscaleRGBA(j.src, j.scale/j.srcSc))
		return
	}
	// at most pdfRenderSlots page renders in the process, whatever the
	// number of viewers (frames)
	pdfRenderSem <- struct{}{}
	defer func() { <-pdfRenderSem }()
	if j.cancel.Load() || v.closed.Load() {
		return
	}
	b := &pdfread.Budget{MaxDecoded: pdfMaxDecoded, MaxPixels: pdfMaxImagePixels,
		Interrupt: func() bool { return j.cancel.Load() || v.closed.Load() }, Deadline: time.Now().Add(pdfRenderDeadline)}
	img, err := v.r.RenderPage(j.page, pdfrender.RenderOptions{Scale: j.scale, Rotate: j.rotate, Budget: b, Appearance: v.fm.appearance()})
	if j.cancel.Load() || v.closed.Load() {
		return
	}
	if err != nil && img == nil {
		msg := "PDF page " + strconv.Itoa(j.page+1) + ": " + err.Error() // i18n:ignore (developer-facing)
		v.ds.post("rendering", func() { v.ds.p.console("warning", msg) })
	}
	v.finish(j, img)
}

// finish installs a rendered bitmap (posted to the event loop).
func (v *pdfViewer) finish(j *pdfJob, img *image.RGBA) {
	v.ds.post("rendering", func() {
		pending, bitmaps := v.pending, v.bitmaps
		if j.thumb {
			pending, bitmaps = v.thumbPend, v.thumbs
		}
		v.jobsMu.Lock()
		if pending[j.page] == j {
			delete(pending, j.page)
		}
		v.jobsMu.Unlock()
		if j.page == v.firstPage && !j.thumb {
			defer v.unblock() // after the bitmap is installed
		}
		if img == nil || v.closed.Load() || j.rotate != v.rotate {
			return
		}
		if old := bitmaps[j.page]; old != nil {
			v.cacheUse -= len(old.img.Pix)
			v.releaseBitmapBytes(len(old.img.Pix))
			delete(bitmaps, j.page)
		}
		// charge the page image budget, making room among this viewer's
		// own bitmaps first (PDF-4 of security review 3: viewer bitmaps
		// were budgeted per viewer only)
		for !v.ds.reserveImageBytes(int64(len(img.Pix))) {
			if !v.evictOldest() {
				v.denied, v.deniedRel = true, v.ds.p.mem.relGen
				return
			}
		}
		v.denied = false
		v.useClock++
		bitmaps[j.page] = &pdfBitmap{img: img, scale: j.scale, rotate: j.rotate, used: v.useClock, fgen: j.fgen}
		v.cacheUse += len(img.Pix)
		if !j.thumb {
			v.fm.installed(j.page, j.fgen)
		}
		v.evict()
		v.ds.loadGen++ // canvases are not damage-tracked: repaint the frame
		v.ds.p.dirty = true
	})
}

// evict drops the least recently painted bitmaps (pages and
// thumbnails) over the budget.
func (v *pdfViewer) evict() {
	for v.cacheUse > pdfCacheBytes && len(v.bitmaps)+len(v.thumbs) > 1 {
		if !v.evictOldest() {
			return
		}
	}
}

// evictOldest drops the least recently painted bitmap (page or
// thumbnail) and returns its bytes to the image budget; false when there
// is none.
func (v *pdfViewer) evictOldest() bool {
	var from map[int]*pdfBitmap
	oldest, ou := -1, uint64(math.MaxUint64)
	for _, m := range []map[int]*pdfBitmap{v.bitmaps, v.thumbs} {
		for i, bm := range m {
			if bm.used < ou {
				from, oldest, ou = m, i, bm.used
			}
		}
	}
	if from == nil {
		return false
	}
	n := len(from[oldest].img.Pix)
	v.cacheUse -= n
	delete(from, oldest)
	v.releaseBitmapBytes(n)
	return true
}

// downscaleRGBA shrinks src by f (0 < f <= 1) with an area-averaging
// box filter (thumbnails from page bitmaps).
func downscaleRGBA(src *image.RGBA, f float64) *image.RGBA {
	sw, sh := src.Rect.Dx(), src.Rect.Dy()
	if sw <= 0 || sh <= 0 || !(f > 0) {
		return nil
	}
	f = math.Min(f, 1)
	dw, dh := max(1, int(math.Round(float64(sw)*f))), max(1, int(math.Round(float64(sh)*f)))
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		y0, y1 := dy*sh/dh, max((dy+1)*sh/dh, dy*sh/dh+1)
		for dx := 0; dx < dw; dx++ {
			x0, x1 := dx*sw/dw, max((dx+1)*sw/dw, dx*sw/dw+1)
			var r, g, b, a, n uint32
			for y := y0; y < y1; y++ {
				row := src.Pix[src.PixOffset(src.Rect.Min.X, src.Rect.Min.Y+y):]
				for x := x0; x < x1; x++ {
					p := row[x*4 : x*4+4 : x*4+4]
					r += uint32(p[0])
					g += uint32(p[1])
					b += uint32(p[2])
					a += uint32(p[3])
					n++
				}
			}
			o := dy*dst.Stride + dx*4
			dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = uint8(r/n), uint8(g/n), uint8(b/n), uint8(a/n)
		}
	}
	return dst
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
	if vp.W != v.lastVP[0] || vp.H != v.lastVP[1] {
		v.lastVP = [2]float64{vp.W, vp.H}
		v.syncSidebarDOM(false)
		if v.fit != "" {
			if z := v.fitZoom(v.fit); math.Abs(z-v.zoom) > 1e-3 {
				v.setZoom(z, v.fit, true)
			}
		}
	}
	v.lastVP = [2]float64{vp.W, vp.H}
	cur := v.currentPage()
	if cur != v.curPage && v.pageBox != nil && v.ds.doc.Focused() != v.pageBox {
		v.curPage = cur
		v.pageBox.SetValue(strconv.Itoa(cur + 1))
	}
	v.markThumb(cur)
	v.queueText(cur)
}

// markThumb highlights the current page's thumbnail and scrolls the
// sidebar to it (as Chromium's viewer).
func (v *pdfViewer) markThumb(cur int) {
	if cur == v.curThumb || cur >= len(v.thumbLinks) {
		return
	}
	if v.curThumb >= 0 && v.curThumb < len(v.thumbLinks) {
		v.thumbLinks[v.curThumb].SetAttribute("class", "th")
		v.thumbLinks[v.curThumb].RemoveAttribute("aria-current")
	}
	v.curThumb = cur
	a := v.thumbLinks[cur]
	a.SetAttribute("class", "th cur")
	a.SetAttribute("aria-current", "page")
	if v.side {
		v.ds.scrollIntoViewOpts(a, webapi.ScrollIntoViewOptions{Block: webapi.ScrollAlignNearest, Inline: webapi.ScrollAlignNearest, NearestContainer: true})
	}
}

// queueText schedules text extraction for every page, nearest first
// (once).
func (v *pdfViewer) queueText(cur int) {
	if v.textQ == nil || v.textQueued {
		return
	}
	v.textQueued = true
	q := v.textQ
	stop := v.textStop
	order := make([]int, len(v.geom))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return iabs(order[a]-cur) < iabs(order[b]-cur) })
	go func() {
		defer close(q)
		for _, i := range order {
			if v.closed.Load() {
				return
			}
			select {
			case q <- i:
			case <-stop:
				return
			case <-v.done:
				return
			default:
				return
			}
		}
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

func (v *pdfViewer) textWorker(q chan int, stop <-chan struct{}, rot int, gen int64) {
	defer func() { recover() }()
	total := 0
	stale := func() bool { return v.closed.Load() || v.textGen.Load() != gen }
	for {
		var i int
		var ok bool
		select {
		case i, ok = <-q:
			if !ok {
				return
			}
		case <-stop:
			return
		case <-v.done:
			return
		}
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
				a.SetAttribute("aria-label", i18n.T("pdfview.go_to_page", "Go to page"))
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
	if v.side {
		availW -= v.sidebarWidth()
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
	default: // auto (the initial view): fit the widest page's width, at most 100% (Chromium)
		z = math.Min(zw, 1)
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
	v.setZoomAt(z, fit, keepAnchor, 0, 0, false)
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

// currentPage returns the most visible page (the page number box and the
// current thumbnail), as Chromium's viewer: the first page visible under
// the toolbar, or the next one when a larger fraction of it is visible.
func (v *pdfViewer) currentPage() int {
	ds := v.ds
	t := ds.layoutTree()
	if t == nil || len(v.pageDivs) == 0 {
		return 0
	}
	top, bot := ds.scrollY+pdfToolbarH, ds.scrollY+ds.viewport().H
	first := v.pageAtY(t, top)
	bb, ok := t.BorderBox(v.pageDivs[first])
	if !ok || first+1 >= len(v.pageDivs) {
		return first
	}
	nb, ok := t.BorderBox(v.pageDivs[first+1])
	if !ok {
		return first
	}
	visible := func(r geom.Rect) float64 {
		if r.H() <= 0 {
			return 0
		}
		return math.Max(0, math.Min(r.Max.Y, bot)-math.Max(r.Min.Y, top)) / r.H()
	}
	if visible(nb) > visible(bb) {
		return first + 1
	}
	return first
}

// pageAtY returns the last page whose top is at or above y.
func (v *pdfViewer) pageAtY(t *layout.Tree, y float64) int {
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
		v.sbDrag = nil
		v.side = !body.HasClass("side")
		v.syncBodyClass()
		if v.side {
			v.syncSidebarDOM(true)
			if v.curThumb >= 0 {
				cur := v.curThumb
				v.curThumb = -1
				defer v.markThumb(cur) // after the refit below
			}
		}
		if v.fit != "" {
			v.setZoom(v.fitZoom(v.fit), v.fit, true)
		}
	case "sb-thumbs", "sb-outline":
		ol := el.GetAttr("data-pdfv") == "sb-outline"
		if sb := v.ds.doc.GetElementByID("sb"); sb != nil {
			if ol {
				sb.SetAttribute("class", "has-ol ol")
			} else {
				sb.SetAttribute("class", "has-ol")
			}
		}
		for _, id := range []string{"sb-thumbs", "sb-outline"} {
			if b := pdfButtonByAct(v.ds.doc, id); b != nil {
				b.SetAttribute("aria-pressed", strconv.FormatBool((id == "sb-outline") == ol))
			}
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
		if v.ds.parent != nil {
			v.ds.windowPrint()
		} else if v.ds.p.cfg.OnPrint != nil {
			v.ds.p.cfg.OnPrint()
		}
	case "submit-password":
		if pw := v.ds.doc.GetElementByID("pdfv-password"); pw != nil {
			v.submitPassword(pw.Value())
		}
	case "field":
		v.fm.push(el) // a form push button (pdfform.go)
	default:
		return false
	}
	return true
}

// pdfButtonByAct returns the sidebar switch button with data-pdfv=act.
func pdfButtonByAct(d *dom.Document, act string) *dom.Node {
	sbt := d.GetElementByID("sbt")
	if sbt == nil {
		return nil
	}
	for c := sbt.FirstChild; c != nil; c = c.NextSibling {
		if c.Type == dom.ElementNode && c.GetAttr("data-pdfv") == act {
			return c
		}
	}
	return nil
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
		if f, ok := parsePDFZoom(val); ok {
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
			msg.SetTextContent(i18n.T("pdfview.password_wrong", "Incorrect password. Try again."))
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
	if v.ds.parent == nil {
		v.ds.p.pdfZoomNotify()
	}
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
	v.thumbs = map[int]*pdfBitmap{}
	v.releaseBitmapBytes(v.cacheUse)
	v.cacheUse = 0
	sbW := v.sidebarWidth()
	for i, box := range v.thumbBoxes {
		if box != nil && i < len(v.geom) {
			w, h := thumbSizeFor(v.geom[i], sbW)
			box.SetAttribute("style", fmt.Sprintf("width:%.0fpx;height:%.0fpx", w, h))
		}
	}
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
	if v.textStop != nil {
		close(v.textStop)
	}
	v.textQueued = false
	v.textGen.Add(1)
	v.textQ = make(chan int, len(v.geom))
	v.textStop = make(chan struct{})
	go v.textWorker(v.textQ, v.textStop, v.rotate, v.textGen.Load())
	v.queueText(cur)
}

// download saves the PDF through the download manager (the bytes
// already received: no second request).
func (v *pdfViewer) download() {
	p := v.ds.p
	dm := p.cfg.Downloads
	if dm == nil {
		p.console("warning", "PDF viewer: downloads are not available") // i18n:ignore (developer-facing)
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
	// a viewer in a frame downloads as its document would (Chromium's
	// viewer saves through the frame's download path): not from a frame
	// sandboxed without allow-downloads, and through the
	// automatic-downloads limiter; only a top-level viewer's button is a
	// browser-initiated download
	if v.ds.downloadsBlocked() {
		p.console("error", sandboxDownloadMsg)
		return
	}
	body := v.data
	if v.fm != nil {
		body = v.fm.saveBytes() // the filled form (an incremental update)
	}
	resp := &netload.Response{URL: v.url, Status: 200, ContentType: "application/pdf", Body: body,
		Header: http.Header{"Content-Type": {"application/pdf"}}}
	req := download.Request{URL: v.url, Suggested: name, UserInitiated: true, Tab: p, Permissions: p.prefStore()}
	if v.ds.parent != nil {
		top := v.ds.top()
		req.UserInitiated = false
		req.Frame = true
		req.Initiator, req.TopLevel = v.url, top.url
		req.Activation = top.lastActivation
	}
	if err := dm.StartResponse(req, resp, nil, nil); err != nil {
		p.console("error", "PDF download refused: "+err.Error()) // i18n:ignore (developer-facing)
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
	v.ds.p.safely("pdf print", func() { // i18n:ignore (task name)
		img, _ = v.r.RenderPage(i, pdfrender.RenderOptions{Scale: scale, Rotate: v.rotate, Budget: b, Print: true, Appearance: v.fm.appearance()})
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

// ---- sidebar resize ----

// pdfSidebarBounds returns the allowed sidebar width range [lo, hi] in
// CSS px for a viewer viewport width vpW: at least pdfSidebarMinW, at
// most 50% of vpW, and never leaving less than pdfSidebarMinPageW for
// the page area (when vpW is wide enough to satisfy both).
func pdfSidebarBounds(vpW float64) (lo, hi float64) {
	lo = pdfSidebarMinW
	if !(vpW > 0) || math.IsInf(vpW, 0) {
		return lo, pdfSidebarMaxPrefW
	}
	hi = math.Min(vpW*pdfSidebarMaxFrac, vpW-pdfSidebarMinPageW)
	hi = math.Floor(math.Min(hi, pdfSidebarMaxPrefW))
	if hi < lo {
		hi = lo
	}
	return lo, hi
}

// clampSidebarW clamps a sidebar width to the viewport's bounds.
func clampSidebarW(w, vpW float64) float64 {
	if math.IsNaN(w) || math.IsInf(w, 0) || w <= 0 {
		w = pdfSidebarW
	}
	lo, hi := pdfSidebarBounds(vpW)
	return math.Round(pdfClamp(w, lo, hi))
}

func (v *pdfViewer) prefStore() *profile.PrefStore {
	if v == nil || v.ds == nil || v.ds.p == nil || v.ds.p.cfg.Profile == nil {
		return nil
	}
	return v.ds.p.cfg.Profile.Prefs()
}

func readPDFSidebarWidth(ps *profile.PrefStore) float64 {
	if ps == nil {
		return pdfSidebarW
	}
	raw := ps.Extra(pdfViewerPrefsKey)
	if len(raw) == 0 || len(raw) > 4096 {
		return pdfSidebarW
	}
	var p pdfViewerPrefs
	if json.Unmarshal(raw, &p) != nil {
		return pdfSidebarW
	}
	if math.IsNaN(p.SidebarWidth) || math.IsInf(p.SidebarWidth, 0) ||
		p.SidebarWidth < pdfSidebarMinW || p.SidebarWidth > pdfSidebarMaxPrefW {
		return pdfSidebarW
	}
	return math.Round(p.SidebarWidth)
}

func writePDFSidebarWidth(ps *profile.PrefStore, w float64) {
	if ps == nil || math.IsNaN(w) || math.IsInf(w, 0) {
		return
	}
	w = math.Round(pdfClamp(w, pdfSidebarMinW, pdfSidebarMaxPrefW))
	if w == pdfSidebarW {
		_ = ps.SetExtra(pdfViewerPrefsKey, nil)
		return
	}
	if raw, err := json.Marshal(pdfViewerPrefs{SidebarWidth: w}); err == nil {
		_ = ps.SetExtra(pdfViewerPrefsKey, raw)
	}
}

// isRTLLang reports whether a BCP 47 UI language uses right-to-left layout.
func isRTLLang(l i18n.Lang) bool {
	tag := strings.ToLower(string(l))
	if i := strings.IndexAny(tag, "-_"); i >= 0 {
		tag = tag[:i]
	}
	switch tag {
	case "ar", "ckb", "dv", "fa", "he", "iw", "ps", "sd", "syr", "ug", "ur", "yi":
		return true
	}
	return false
}

// isRTL reports whether the viewer layout is right-to-left (sidebar on
// the right). It checks the document's computed CSS direction first so
// explicit dir="rtl" or RTL stylesheets mirror as well as RTL locales.
func (v *pdfViewer) isRTL() bool {
	if v == nil || v.ds == nil || v.ds.doc == nil {
		return isRTLLang(i18n.Current())
	}
	for _, n := range []*dom.Node{v.ds.doc.Body(), v.ds.doc.DocumentElement()} {
		if n != nil {
			if cs := v.ds.res.Style(n); cs != nil {
				return cs.Direction == css.DirectionRtl
			}
		}
	}
	return isRTLLang(i18n.Current())
}

func (v *pdfViewer) sidebarBounds() (lo, hi float64) {
	return pdfSidebarBounds(v.ds.viewport().W)
}

func (v *pdfViewer) sidebarWidth() float64 {
	w := v.sideW
	if w <= 0 {
		w = pdfSidebarW
	}
	return clampSidebarW(w, v.ds.viewport().W)
}

func (v *pdfViewer) isResizeHandle(n *dom.Node) bool {
	if v == nil || n == nil || !v.bind() || v.sbResize == nil {
		return false
	}
	return n == v.sbResize || v.sbResize.IsInclusiveAncestorOf(n)
}

func (v *pdfViewer) isMouseDragging() bool {
	return v != nil && v.sbDrag != nil && v.sbDrag.pid == 0
}

func (v *pdfViewer) syncBodyClass() {
	body := v.ds.doc.Body()
	if body == nil {
		return
	}
	switch {
	case v.side && v.sbDrag != nil:
		body.SetAttribute("class", "side sb-drag")
	case v.side:
		body.SetAttribute("class", "side")
	default:
		body.SetAttribute("class", "")
	}
}

func (v *pdfViewer) updateThumbBoxes(sbW float64) {
	for i, box := range v.thumbBoxes {
		if box != nil && i < len(v.geom) {
			w, h := thumbSizeFor(v.geom[i], sbW)
			box.SetAttribute("style", fmt.Sprintf("width:%.0fpx;height:%.0fpx", w, h))
		}
	}
	v.sbThumbAt = time.Now()
}

// syncSidebarDOM updates the CSS custom property, ARIA range attributes,
// thumbnail box sizes and fit-to-width zoom for the current effective
// sidebar width. forceThumbs updates every thumbnail box immediately
// (skipping the large-document drag throttle).
func (v *pdfViewer) syncSidebarDOM(forceThumbs bool) {
	if v == nil || v.closed.Load() || !v.bind() {
		return
	}
	eff := v.sidebarWidth()
	lo, hi := v.sidebarBounds()
	if body := v.ds.doc.Body(); body != nil {
		style := fmt.Sprintf("--sbw:%.0fpx", eff)
		if body.GetAttr("style") != style {
			body.SetAttribute("style", style)
		}
	}
	if h := v.sbResize; h != nil {
		setAttrIf := func(k, val string) {
			if h.GetAttr(k) != val {
				h.SetAttribute(k, val)
			}
		}
		setAttrIf("aria-valuemin", strconv.Itoa(int(math.Round(lo))))
		setAttrIf("aria-valuemax", strconv.Itoa(int(math.Round(hi))))
		setAttrIf("aria-valuenow", strconv.Itoa(int(math.Round(eff))))
	}
	changed := eff != v.lastSideW
	if changed {
		v.lastSideW = eff
		// (only a drag throttles the boxes of large documents: its end
		// updates them all)
		if forceThumbs || v.sbDrag == nil || len(v.thumbBoxes) <= 200 || time.Since(v.sbThumbAt) >= pdfSidebarThumbThrottle {
			v.updateThumbBoxes(eff)
		}
		if v.side && v.fit != "" {
			if z := v.fitZoom(v.fit); math.Abs(z-v.zoom) > 1e-3 {
				v.setZoom(z, v.fit, true)
			}
		}
		v.ds.p.dirty = true
	} else if forceThumbs && len(v.thumbBoxes) > 200 {
		v.updateThumbBoxes(eff)
	}
}

func (v *pdfViewer) setSidebarWidth(w float64, persist bool) {
	if v == nil || v.closed.Load() || !v.bind() {
		return
	}
	eff := clampSidebarW(w, v.ds.viewport().W)
	v.sideW = eff
	v.syncSidebarDOM(true)
	v.ds.loadGen++
	v.ds.p.dirty = true
	if persist {
		writePDFSidebarWidth(v.prefStore(), v.sideW)
	}
}

func (v *pdfViewer) resetSidebarWidth() {
	if v == nil || v.closed.Load() || !v.bind() {
		return
	}
	v.sideW = pdfSidebarW
	v.syncSidebarDOM(true)
	v.ds.loadGen++
	v.ds.p.dirty = true
	writePDFSidebarWidth(v.prefStore(), pdfSidebarW)
}

func (v *pdfViewer) startSidebarMouseDrag(target *dom.Node, mx float64, clickCount int) bool {
	if v == nil || !v.side || !v.isResizeHandle(target) {
		return false
	}
	v.ds.focus(v.sbResize, false)
	slop := 0.0
	if clickCount >= 2 {
		// small tolerance on a double-click so slight pointer tremor still resets
		slop = dragThreshold
	}
	v.sbDrag = &pdfSidebarDrag{
		pid:    0,
		startX: mx,
		startW: v.sidebarWidth(),
		rtl:    v.isRTL(),
		slop:   slop,
	}
	v.syncBodyClass()
	return true
}

func (v *pdfViewer) moveSidebarDrag(x float64) {
	d := v.sbDrag
	if d == nil {
		return
	}
	dx := x - d.startX
	if !d.moved {
		if math.Abs(dx) < d.slop || math.Abs(dx) < 0.5 {
			return
		}
		d.moved = true
	}
	if d.rtl {
		dx = -dx
	}
	eff := clampSidebarW(d.startW+dx, v.ds.viewport().W)
	if eff != v.lastSideW {
		d.changed = true
	}
	v.sideW = eff
	v.syncSidebarDOM(false)
}

func (v *pdfViewer) endSidebarDrag(persist bool) bool {
	d := v.sbDrag
	if d == nil {
		return false
	}
	v.sbDrag = nil
	v.syncBodyClass()
	if d.changed {
		v.updateThumbBoxes(v.sidebarWidth())
		if persist {
			writePDFSidebarWidth(v.prefStore(), v.sideW)
		}
		// repaint so visible pages and thumbnails lazily re-render at the new scale
		v.ds.loadGen++
		v.ds.p.dirty = true
	}
	return d.moved
}

func (v *pdfViewer) startSidebarTouchDrag(pt *touchPt) bool {
	if v == nil || pt == nil || !v.side || !v.isResizeHandle(pt.target) {
		return false
	}
	v.sbDrag = &pdfSidebarDrag{
		pid:    pt.pid,
		startX: pt.cx,
		startW: v.sidebarWidth(),
		rtl:    v.isRTL(),
	}
	v.syncBodyClass()
	return true
}

func (v *pdfViewer) moveSidebarTouchDrag(pt *touchPt) {
	if v == nil || pt == nil || v.sbDrag == nil || v.sbDrag.pid != pt.pid {
		return
	}
	v.moveSidebarDrag(pt.cx)
}

func (v *pdfViewer) endSidebarTouchDrag(pt *touchPt, persist bool) {
	if v == nil || v.sbDrag == nil || v.sbDrag.pid == 0 {
		return
	}
	if pt != nil && v.sbDrag.pid != pt.pid {
		return
	}
	v.endSidebarDrag(persist)
}

func (v *pdfViewer) onKey(f *dom.Node, k platform.KeyEvent) bool {
	if v == nil || !v.side || !v.isResizeHandle(f) {
		return false
	}
	if k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
		return false
	}
	step := pdfSidebarKeyStep
	if k.Mods.Shift() {
		step = pdfSidebarBigStep
	}
	rtl := v.isRTL()
	switch k.Key {
	case "ArrowRight":
		if rtl {
			step = -step
		}
		v.setSidebarWidth(v.sidebarWidth()+step, true)
		return true
	case "ArrowLeft":
		if !rtl {
			step = -step
		}
		v.setSidebarWidth(v.sidebarWidth()+step, true)
		return true
	case "Home":
		lo, _ := v.sidebarBounds()
		v.setSidebarWidth(lo, true)
		return true
	case "End":
		_, hi := v.sidebarBounds()
		v.setSidebarWidth(hi, true)
		return true
	case "Enter":
		v.resetSidebarWidth()
		return true
	}
	return false
}

func (v *pdfViewer) a11ySetValue(el *dom.Node, s string) bool {
	if v == nil || !v.side || !v.isResizeHandle(el) {
		return false
	}
	w, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || math.IsNaN(w) || math.IsInf(w, 0) {
		return true
	}
	v.setSidebarWidth(w, true)
	return true
}

func (v *pdfViewer) a11yStep(el *dom.Node, inc bool) bool {
	if v == nil || !v.side || !v.isResizeHandle(el) {
		return false
	}
	delta := pdfSidebarKeyStep
	if !inc {
		delta = -delta
	}
	v.setSidebarWidth(v.sidebarWidth()+delta, true)
	return true
}
