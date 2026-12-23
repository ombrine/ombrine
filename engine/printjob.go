package engine

import (
	"errors"
	"fmt"
	"image"
	"math"
	"strconv"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout"
	"browser/netload"
)

// print session (print.go: BeginPrint / EndPrint)

func (p *Page) beginPrintSession() {
	ds := p.cur
	if ds == nil || ds.unloaded {
		return
	}
	ds.printSession++
	if ds.printSession == 1 {
		ds.firePrintEvent("beforeprint")
		ds.startAllLazyImages()
	}
}

func (p *Page) endPrintSession() {
	ds := p.cur
	if ds == nil || ds.printSession == 0 {
		return
	}
	ds.printSession--
	if ds.printSession == 0 && !ds.unloaded {
		ds.firePrintEvent("afterprint")
	}
}

func (ds *docState) firePrintEvent(name string) {
	if ds.win == nil {
		return
	}
	ev := dom.NewEvent(name, false, false)
	ev.IsTrusted = true
	ds.p.safely(name, func() {
		ds.win.DispatchEvent(nil, ev)
		ds.win.PerformMicrotaskCheckpoint()
	})
}

// lazyPrintWait bounds the wait for lazy images before printing.
const lazyPrintWait = 5 * time.Second

// startAllLazyImages starts every deferred lazy image of the top-level
// document (bounded), returning how many started.
func (ds *docState) startAllLazyImages() int {
	if ds == nil || ds.unloaded || len(ds.lazy.pending) == 0 {
		return 0
	}
	var ns []*dom.Node
	for n := range ds.lazy.pending {
		if n.IsConnected() {
			ns = append(ns, n)
		}
		if len(ns) >= 5000 {
			break
		}
	}
	for _, n := range ns {
		ds.startLazy(n)
	}
	return len(ns)
}

// windowPrint is window.print(): ask the UI to open its print dialog
// (non-blocking). Ignored while unloading, in sandboxed documents
// without allow-modals, while a print dialog is open, and when called
// again within a second (print() loops).
func (ds *docState) windowPrint() {
	if ds.unloaded {
		return
	}
	for d, i := ds, 0; d != nil && i < 64; d, i = d.parent, i+1 {
		if d.unloading {
			ds.p.console("warn", "Blocked print() during beforeunload, pagehide or unload.")
			return
		}
	}
	if ds.sandbox.on && !ds.sandbox.modals {
		ds.p.console("warn", "Ignored call to 'print()'. The document is sandboxed, and the 'allow-modals' keyword is not set.")
		return
	}
	top := ds.top()
	if top == nil || top.printSession > 0 {
		return
	}
	now := time.Now()
	if !top.lastPrintReq.IsZero() && now.Sub(top.lastPrintReq) < time.Second {
		ds.p.console("warn", "Ignoring too frequent calls to print().")
		return
	}
	top.lastPrintReq = now
	if f := ds.p.cfg.OnPrint; f != nil {
		f()
	}
}

// Print implements window.print() for webapi (webapi.PrintHost).
func (h *host) Print() { h.ds.windowPrint() }

// ---------------------------------------------------------------------------
// Page geometry

const (
	defaultMargin = 96 / 2.54 // 1cm, Chromium's default margins
	minimumMargin = 0.25 * 96
	minPrintScale = 0.1
	maxPrintScale = 2
	// as in Chromium, content wider than the page is laid out wider and
	// shrunk, up to this factor
	maxShrink = 1.5
	// header and footer (Chromium's template: 8pt text, 24pt from the
	// sides, about 15pt from the edges)
	hfFontSize = 8 * 96 / 72.0
	hfSide     = 24 * 96 / 72.0
	hfEdge     = 15 * 96 / 72.0
	hfMinRoom  = 20 // margin needed to draw a header or footer
)

// edges are page margins: top, right, bottom, left.
type edges [4]float64

// pageRules is what the @page rules say.
type pageRules struct {
	sizeW, sizeH float64 // CSS page size (0: auto)
	orient       string  // "portrait", "landscape" or ""
	// margins per page kind: 0 all pages, 1 :first, 2 :left, 3 :right
	margin [4][4]*float64
}

// printJob is a document laid out for print.
type printJob struct {
	t              *layout.Tree
	pg             *layout.Pagination
	paperW, paperH float64 // CSS px
	scale          float64 // layout px → paper px
	layoutW        float64
	margins        []edges // per page
	hf             bool
	title, url     string
	date           string
	selected       []int
	fonts          *text.FontDB
	links          []printLink
}

type printLink struct {
	rects []geom.Rect // tree coordinates
	href  string
}

func (s *PrintSettings) normalized() PrintSettings {
	o := *s
	if !(o.PaperWidth > 0) || !(o.PaperHeight > 0) || o.PaperWidth > 100*96 || o.PaperHeight > 100*96 {
		o.PaperWidth, o.PaperHeight = PaperLetterW, PaperLetterH
	}
	if !(o.Scale > 0) {
		o.Scale = 1
	}
	o.Scale = math.Max(minPrintScale, math.Min(maxPrintScale, o.Scale))
	for _, m := range []*float64{&o.MarginTop, &o.MarginRight, &o.MarginBottom, &o.MarginLeft} {
		if !(*m >= 0) {
			*m = 0
		}
	}
	return o
}

// collectPageRules reads the @page rules that apply (print media).
func collectPageRules(rules []*css.PageRule, paperW, paperH float64) pageRules {
	var pr pageRules
	for _, r := range rules {
		if r == nil {
			continue
		}
		kind := 0
		sel := strings.ToLower(strings.TrimSpace(r.Selector))
		switch {
		case sel == "":
		case sel == ":first":
			kind = 1
		case sel == ":left":
			kind = 2
		case sel == ":right":
			kind = 3
		default:
			continue // named pages, :blank: not supported
		}
		for _, d := range r.Decls {
			switch d.Name {
			case "size":
				if kind == 0 {
					pr.parseSize(d.Value)
				}
			case "margin":
				vs := splitValues(d.Value)
				if len(vs) == 0 || len(vs) > 4 {
					continue
				}
				var four [4][]css.ComponentValue
				switch len(vs) {
				case 1:
					four = [4][]css.ComponentValue{vs[0], vs[0], vs[0], vs[0]}
				case 2:
					four = [4][]css.ComponentValue{vs[0], vs[1], vs[0], vs[1]}
				case 3:
					four = [4][]css.ComponentValue{vs[0], vs[1], vs[2], vs[1]}
				case 4:
					four = [4][]css.ComponentValue{vs[0], vs[1], vs[2], vs[3]}
				}
				for i := range four {
					pr.margin[kind][i] = pageLength(four[i], marginBase(i, paperW, paperH))
				}
			case "margin-top", "margin-right", "margin-bottom", "margin-left":
				i := map[string]int{"margin-top": 0, "margin-right": 1, "margin-bottom": 2, "margin-left": 3}[d.Name]
				pr.margin[kind][i] = pageLength(d.Value, marginBase(i, paperW, paperH))
			}
		}
	}
	return pr
}

func marginBase(i int, w, h float64) float64 {
	if i == 0 || i == 2 {
		return h
	}
	return w
}

// splitValues splits a declaration value at whitespace.
func splitValues(v []css.ComponentValue) [][]css.ComponentValue {
	var out [][]css.ComponentValue
	var cur []css.ComponentValue
	for _, c := range v {
		if c.Type == css.WhitespaceToken {
			if len(cur) > 0 {
				out = append(out, cur)
				cur = nil
			}
			continue
		}
		cur = append(cur, c)
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	if len(out) > 8 {
		out = out[:8]
	}
	return out
}

// pageLength resolves a page margin or size length (nil: auto/invalid).
func pageLength(v []css.ComponentValue, base float64) *float64 {
	s := strings.TrimSpace(css.SerializeValue(v))
	if len(s) > 200 || strings.EqualFold(s, "auto") {
		return nil
	}
	l, ok := css.ParseLength(s)
	if !ok {
		return nil
	}
	px := l.Resolve(base, 16, 16, css.Viewport{Width: base, Height: base})
	if math.IsNaN(px) || math.IsInf(px, 0) || px < 0 {
		return nil
	}
	px = math.Min(px, 50*96)
	return &px
}

var pageSizes = map[string][2]float64{
	"a5": {PaperA5W, PaperA5H}, "a4": {PaperA4W, PaperA4H}, "a3": {PaperA3W, PaperA3H},
	"b5": {176 / 25.4 * 96, 250 / 25.4 * 96}, "b4": {250 / 25.4 * 96, 353 / 25.4 * 96},
	"jis-b5": {182 / 25.4 * 96, 257 / 25.4 * 96}, "jis-b4": {257 / 25.4 * 96, 364 / 25.4 * 96},
	"letter": {PaperLetterW, PaperLetterH}, "legal": {PaperLegalW, PaperLegalH}, "ledger": {11 * 96, 17 * 96},
}

func (pr *pageRules) parseSize(v []css.ComponentValue) {
	vs := splitValues(v)
	var lens []float64
	for _, x := range vs {
		if len(x) == 1 && x[0].Type == css.IdentToken {
			k := strings.ToLower(x[0].Value)
			switch k {
			case "portrait", "landscape":
				pr.orient = k
			case "auto":
			default:
				if sz, ok := pageSizes[k]; ok {
					pr.sizeW, pr.sizeH = sz[0], sz[1]
				}
			}
			continue
		}
		if l := pageLength(x, 0); l != nil && *l > 0 {
			lens = append(lens, *l)
		}
	}
	switch len(lens) {
	case 1:
		pr.sizeW, pr.sizeH = lens[0], lens[0]
	case 2:
		pr.sizeW, pr.sizeH = lens[0], lens[1]
	}
}

// pageKindMargin returns the margins of page i.
func (pr *pageRules) marginsFor(i int, def edges, useCSS bool) edges {
	m := def
	if !useCSS {
		return m
	}
	apply := func(k int) {
		for j := 0; j < 4; j++ {
			if v := pr.margin[k][j]; v != nil {
				m[j] = *v
			}
		}
	}
	apply(0)
	if i%2 == 1 {
		apply(2) // left pages (the first page is a right page)
	} else {
		apply(3)
	}
	if i == 0 {
		apply(1)
	}
	return m
}

// ---------------------------------------------------------------------------
// Layout for print

var errPageRange = errors.New("engine: page range exceeds page count")

// layoutForPrint lays out the top-level document of ds for print.
func (p *Page) layoutForPrint(ds *docState, s PrintSettings) (*printJob, error) {
	if ds == nil || ds.doc == nil || ds.unloaded || ds.res == nil {
		return nil, ErrNoDocument
	}
	s = s.normalized()
	if ds.printSession == 0 {
		// a print without a dialog (printToPDF): its own session
		ds.firePrintEvent("beforeprint")
		defer ds.firePrintEvent("afterprint")
	}
	paperW, paperH := s.PaperWidth, s.PaperHeight
	if s.Landscape {
		paperW, paperH = paperH, paperW
	}
	// the print media environment first: @media print @page rules
	env := css.MediaEnv{Width: paperW, Height: paperH, DPR: 1, Print: true, NoScripting: !ds.scripting}
	ds.printMedia = &env
	ds.res.SetMedia(env)
	evalMediaQueries(ds)
	defer func() {
		ds.printMedia = nil
		ds.res.SetMedia(ds.mediaEnv())
		evalMediaQueries(ds)
		// the screen tree is laid out afresh (its styles were dropped)
		ds.tree = nil
		ds.p.invalidate()
	}()
	var rules []*css.PageRule
	if ds.res.Engine != nil {
		ds.p.safely("style", func() { ds.res.Settle() })
		rules = ds.res.Engine.PageRules()
	}
	pr := collectPageRules(rules, paperW, paperH)
	if s.PreferCSSPageSize && pr.sizeW > 0 && pr.sizeH > 0 {
		paperW, paperH = pr.sizeW, pr.sizeH
		if pr.orient == "landscape" && paperH > paperW || pr.orient == "portrait" && paperW > paperH {
			paperW, paperH = paperH, paperW
		}
	} else if s.PreferCSSPageSize && pr.orient != "" {
		if (pr.orient == "landscape") != (paperW > paperH) {
			paperW, paperH = paperH, paperW
		}
	}
	var def edges
	useCSS := false
	switch s.Margins {
	case MarginsDefault:
		def = edges{defaultMargin, defaultMargin, defaultMargin, defaultMargin}
		useCSS = true
	case MarginsNone:
	case MarginsMinimum:
		def = edges{minimumMargin, minimumMargin, minimumMargin, minimumMargin}
	case MarginsCustom:
		def = edges{s.MarginTop, s.MarginRight, s.MarginBottom, s.MarginLeft}
	}
	job := &printJob{paperW: paperW, paperH: paperH, fonts: ds.fontDB(), title: ds.doc.Title(), url: ds.urlString(),
		date: time.Now().Format("1/2/06, 3:04 PM")}
	job.hf = s.HeaderFooter && s.Margins != MarginsNone
	marginsOf := func(i int) edges {
		m := pr.marginsFor(i, def, useCSS)
		// keep at least a 1px page area
		if m[1]+m[3] > paperW-1 {
			m[1], m[3] = 0, 0
		}
		if m[0]+m[2] > paperH-1 {
			m[0], m[2] = 0, 0
		}
		return m
	}
	m0 := marginsOf(0)
	areaW := paperW - m0[1] - m0[3]
	scale := s.Scale
	var t *layout.Tree
	var pg *layout.Pagination
	for pass := 0; pass < 2; pass++ {
		lw := areaW / scale
		lh := (paperH - m0[0] - m0[2]) / scale
		env.Width, env.Height = lw, lh
		ds.res.SetMedia(env)
		vp := layout.Viewport{W: lw, H: lh, DPR: 1, NoScrollbars: true}
		ds.p.safely("style", func() { ds.res.Settle() })
		t = nil
		ds.p.safely("layout", func() { t = layout.Layout(ds.doc, ds.res, provider{ds}, vp) })
		if t == nil {
			return nil, errors.New("engine: print layout failed")
		}
		job.layoutW = lw
		if pass == 0 {
			// shrink to fit content wider than the page (Chromium)
			if w, _ := t.DocumentSize(); w > lw+1 {
				nw := math.Min(w, lw*maxShrink)
				scale = scale * lw / nw
				continue
			}
		}
		break
	}
	job.scale = scale
	pageH := func(i int) float64 {
		m := marginsOf(i)
		return math.Max(1, (paperH-m[0]-m[2])/scale)
	}
	ds.p.safely("layout", func() {
		pg = t.Paginate(layout.PageOptions{PageHeight: pageH, Backgrounds: s.Background})
	})
	if pg == nil || len(pg.Pages) == 0 {
		return nil, errors.New("engine: pagination failed")
	}
	job.t, job.pg = t, pg
	for i := range pg.Pages {
		job.margins = append(job.margins, marginsOf(i))
	}
	sel, err := parsePageRanges(s.PageRanges, len(pg.Pages))
	if err != nil {
		return nil, err
	}
	job.selected = sel
	job.links = collectLinks(ds, t)
	return job, nil
}

// evalMediaQueries fires matchMedia change events (print media on/off).
func evalMediaQueries(ds *docState) {
	if w, ok := ds.win.(interface{ EvaluateMediaQueries() }); ok {
		ds.p.safely("media", func() {
			w.EvaluateMediaQueries()
			ds.win.PerformMicrotaskCheckpoint()
		})
	}
}

// parsePageRanges parses "1-3, 5, 8-" into 0-based page indices (all
// pages when s is empty).
func parsePageRanges(s string, n int) ([]int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		out := make([]int, n)
		for i := range out {
			out[i] = i
		}
		return out, nil
	}
	if len(s) > 1000 {
		return nil, fmt.Errorf("engine: invalid page range")
	}
	seen := make([]bool, n)
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		lo, hi := 0, 0
		var err error
		if i := strings.IndexByte(part, '-'); i >= 0 {
			a, b := strings.TrimSpace(part[:i]), strings.TrimSpace(part[i+1:])
			lo, hi = 1, n
			if a != "" {
				if lo, err = strconv.Atoi(a); err != nil {
					return nil, fmt.Errorf("engine: invalid page range %q", part)
				}
			}
			if b != "" {
				if hi, err = strconv.Atoi(b); err != nil {
					return nil, fmt.Errorf("engine: invalid page range %q", part)
				}
			}
		} else {
			if lo, err = strconv.Atoi(part); err != nil {
				return nil, fmt.Errorf("engine: invalid page range %q", part)
			}
			hi = lo
		}
		if lo < 1 || hi < lo {
			return nil, fmt.Errorf("engine: invalid page range %q", part)
		}
		for k := lo; k <= hi && k <= n; k++ {
			seen[k-1] = true
		}
	}
	var out []int
	for i, ok := range seen {
		if ok {
			out = append(out, i)
		}
	}
	if len(out) == 0 {
		return nil, errPageRange
	}
	return out, nil
}

// collectLinks finds the hyperlinks of the document (for PDF link
// annotations).
func collectLinks(ds *docState, t *layout.Tree) []printLink {
	var out []printLink
	count := 0
	ds.doc.Root().Walk(func(n *dom.Node) bool {
		count++
		if count > 200000 || len(out) >= 20000 {
			return false
		}
		if n.Type != dom.ElementNode {
			return true
		}
		if (n.LocalName == "a" || n.LocalName == "area") && n.Namespace == dom.NamespaceHTML {
			href, ok := n.GetAttribute("href")
			if !ok {
				return true
			}
			ru, err := netload.Resolve(ds.baseURL(), strings.TrimSpace(href))
			if err != nil || ru == nil {
				return true
			}
			u := ru.String()
			if rs := t.ClientRects(n); len(rs) > 0 {
				out = append(out, printLink{rects: rs, href: u})
			}
		}
		return true
	})
	return out
}

// ---------------------------------------------------------------------------
// Rendering pages

// drawPage paints page i of the job onto c, whose user space is the
// paper in CSS px.
func (job *printJob) drawPage(c *gfx.Canvas, i int, pageNo, pageCount int) {
	m := job.margins[i]
	c.Save()
	c.Translate(m[3], m[0])
	c.Scale(job.scale, job.scale)
	job.t.PaintPage(c, job.pg, i, job.layoutW)
	c.Restore()
	if job.hf {
		job.drawHeaderFooter(c, m, pageNo, pageCount)
	}
}

// drawHeaderFooter draws Chromium's default header (date, title) and
// footer (URL, page number) in the margins.
func (job *printJob) drawHeaderFooter(c *gfx.Canvas, m edges, pageNo, pageCount int) {
	if job.fonts == nil {
		return
	}
	face := job.fonts.Match([]string{"sans-serif"}, 400, text.StyleNormal, 100)
	if face == nil {
		return
	}
	met := face.Metrics()
	asc := met.Ascent * hfFontSize
	desc := met.Descent * hfFontSize
	if asc <= 0 || asc > hfFontSize*2 {
		asc = hfFontSize * 0.93
	}
	if desc < 0 {
		desc = -desc
	}
	if desc > hfFontSize {
		desc = hfFontSize * 0.24
	}
	ink := gfx.Solid{A: 255}
	shape := func(s string, maxW float64) text.Glyphs {
		s = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return ' '
			}
			return r
		}, s)
		if len(s) > 2000 {
			s = s[:2000]
		}
		g := text.Shape(face, hfFontSize, s, text.ShapeOptions{})
		if maxW > 0 && g.Width() > maxW {
			// ellipsize
			ell := text.Shape(face, hfFontSize, "…", text.ShapeOptions{})
			w := ell.Width()
			cut := 0
			acc := 0.0
			for k, gl := range g {
				if acc+gl.Advance+w > maxW {
					break
				}
				acc += gl.Advance
				cut = k + 1
			}
			g = append(append(text.Glyphs{}, g[:cut]...), ell...)
			x := 0.0
			for k := range g {
				g[k].X = x
				x += g[k].Advance
			}
		}
		return g
	}
	right := job.paperW - hfSide
	if m[0] >= hfMinRoom {
		base := hfEdge + asc
		date := shape(job.date, 0)
		text.DrawTextSource(c, date, job.date, geom.Pt(hfSide, base), ink)
		if job.title != "" {
			l := hfSide + date.Width() + 30*96/72.0
			if l < right {
				tg := shape(job.title, right-l)
				x := l + (right-l-tg.Width())/2
				text.DrawTextSource(c, tg, job.title, geom.Pt(x, base), ink)
			}
		}
	}
	if m[2] >= hfMinRoom {
		base := job.paperH - hfEdge - desc
		num := fmt.Sprintf("%d/%d", pageNo, pageCount)
		ng := shape(num, 0)
		text.DrawTextSource(c, ng, num, geom.Pt(right-ng.Width(), base), ink)
		if job.url != "" && !strings.HasPrefix(job.url, "about:") && !strings.HasPrefix(job.url, "data:") {
			ug := shape(job.url, right-ng.Width()-hfSide-20)
			text.DrawTextSource(c, ug, job.url, geom.Pt(hfSide, base), ink)
		}
	}
}

// pageLinks returns the links on page i in paper coordinates.
func (job *printJob) pageLinks(i int) []printLink {
	pp := job.pg.Pages[i]
	m := job.margins[i]
	var out []printLink
	for _, l := range job.links {
		var rs []geom.Rect
		for _, r := range l.rects {
			if r.Max.Y <= pp.Top || r.Min.Y >= pp.Top+pp.H || r.Empty() {
				continue
			}
			y0 := math.Max(r.Min.Y, pp.Top) - pp.Top
			y1 := math.Min(r.Max.Y, pp.Top+pp.H) - pp.Top
			x0 := math.Max(0, r.Min.X)
			x1 := math.Min(job.layoutW, r.Max.X)
			if x1 <= x0 || y1 <= y0 {
				continue
			}
			rs = append(rs, geom.Rect{Min: geom.Pt(m[3]+x0*job.scale, m[0]+y0*job.scale), Max: geom.Pt(m[3]+x1*job.scale, m[0]+y1*job.scale)})
		}
		if len(rs) > 0 {
			out = append(out, printLink{rects: rs, href: l.href})
		}
	}
	return out
}

func (job *printJob) info() PrintInfo {
	return PrintInfo{Pages: len(job.pg.Pages), Selected: append([]int(nil), job.selected...), PageWidth: job.paperW,
		PageHeight: job.paperH, Title: job.title, URL: job.url}
}

func (p *Page) printImages(ds *docState, s PrintSettings, scale float64, maxPages int) ([]*image.RGBA, PrintInfo, error) {
	job, err := p.layoutForPrint(ds, s)
	if err != nil {
		return nil, PrintInfo{}, err
	}
	if !(scale > 0) || scale > 4 {
		scale = 1
	}
	w := int(math.Ceil(job.paperW * scale))
	h := int(math.Ceil(job.paperH * scale))
	if w < 1 || h < 1 || w*h > 40<<20 {
		return nil, job.info(), errors.New("engine: preview too large")
	}
	var out []*image.RGBA
	for k, i := range job.selected {
		if maxPages > 0 && k >= maxPages {
			break
		}
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		fillWhite(img)
		c := gfx.NewCanvas(img)
		c.SetMipCache(ds.mipCache())
		c.SetTransform(geom.Scale(scale, scale))
		ds.framesPainted = map[*dom.Node]bool{}
		p.safely("paint", func() { job.drawPage(c, i, k+1, len(job.selected)) })
		out = append(out, img)
	}
	return out, job.info(), nil
}
