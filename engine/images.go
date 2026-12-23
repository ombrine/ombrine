package engine

import (
	"bytes"
	"image"
	"math"
	"strconv"
	"strings"
	"sync/atomic"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/gfx/text"
	"browser/imagecodec"
	"browser/internal/geom"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/resource"
	"browser/svg"
	"browser/webapi"
	"browser/xml"
)

// Web content image limits.
const (
	maxImagePixels = 24_000_000
	maxImageDim    = 32768
)

type imgState int

const (
	imgLoading imgState = iota
	imgOK
	imgBroken
)

type imgEntry struct {
	url   string // cache key (imageKey: the URL, prefixed for CORS loads)
	state imgState
	// provenance, recorded when the response arrives: clean reports
	// that the decoded bytes are CORS-same-origin with the document
	// (same-origin redirect chain, or a passed CORS check of the CORS
	// request selected by crossorigin at load start)
	cors   webapi.CORSSetting
	clean  bool
	img    image.Image
	svg    *dom.Document
	raster image.Image // rasterized SVG for ImageFor
	nodes  []*dom.Node // <img> elements waiting for load/error
	anim   *animState  // animated GIF/APNG/WebP (img is its display buffer)
	bgUse  bool        // also used by CSS/SVG (not only <img> elements)

	// rasterGen is ds.resGen when raster was made: a data: subresource of
	// the SVG that finished loading since then re-renders it
	rasterGen  uint64
	rasterCost int64 // decoded bytes charged for raster

	// decoded-memory budget (imagebudget.go). Still raster images keep
	// enc and a stable rgba (== img) whose pixels can be discarded and
	// decoded again; cost is what is charged now (0 while evicted), full
	// the size of the decoded bitmap.
	enc      []byte
	rgba     *image.RGBA
	cost     int64
	full     int64
	evicted  bool
	lastUse  uint64 // pageMem.tick of the last paint that used it
	failed   bool   // the last re-decode failed (at failRel, failTick)
	failRel  uint64
	failTick uint64
}

// decoded is the result of decoding an image on a worker goroutine.
type decoded struct {
	img  image.Image
	svg  *dom.Document
	anim *animState
	ok   bool

	// decoded-memory budget (decodeBudgeted)
	rgba     *image.RGBA // still raster bitmap (evictable)
	cost     int64       // bytes charged
	full     int64       // size of the decoded bitmap
	enc      []byte      // encoded bytes (re-decode)
	deferred bool        // did not fit: size only (w, h), decode at paint
	w, h     int
}

// decodeImage decodes image bytes on a worker goroutine. Animated images
// (GIF, APNG, animated WebP) keep all frames within the animation budget
// of the document (budget may be nil); otherwise only the first frame is
// decoded.
func decodeImage(resp *netload.Response, budget *atomic.Int64) decoded {
	if resp == nil || !resp.OK() || len(resp.Body) == 0 {
		return decoded{}
	}
	if a := decodeAnimated(resp.Body, budget); a != nil {
		return decoded{img: a.buf, anim: a, ok: true}
	}
	img, doc, ok := decodeStill(resp)
	return decoded{img: img, svg: doc, ok: ok}
}

// decodeStill decodes the first frame (or an SVG document).
func decodeStill(resp *netload.Response) (image.Image, *dom.Document, bool) {
	b := resp.Body
	head := b
	if len(head) > 1024 {
		head = head[:1024]
	}
	isSVG := resp.ContentType == "image/svg+xml" || bytes.Contains(head, []byte("<svg")) && imagecodec.Sniff(head) == ""
	if isSVG {
		doc, err := xml.ParseBytes(b, xml.Options{URL: resp.URL.String(), ContentType: "image/svg+xml"})
		if err != nil || doc == nil || doc.DocumentElement() == nil {
			return nil, nil, false
		}
		return nil, doc, true
	}
	img, _, err := imagecodec.DecodeBytes(b, imagecodec.Options{Limits: imagecodec.Limits{
		MaxPixels: maxImagePixels, MaxWidth: maxImageDim, MaxHeight: maxImageDim, MaxInputBytes: 64 << 20,
		MaxFrames: 1, MaxTotalFramePixels: maxImagePixels,
	}})
	if err != nil || img == nil {
		return nil, nil, false
	}
	return img, nil, true
}

// startImage starts loading url (absolute, no-cors) if it is not known
// yet.
func (ds *docState) startImage(u string) *imgEntry { return ds.startImageMode(u, webapi.CORSNone) }

// startImageMode starts loading url with the CORS mode of a crossorigin
// attribute (CORSNone: no-cors) if it is not known yet.
func (ds *docState) startImageMode(rawURL string, mode webapi.CORSSetting) *imgEntry {
	u := imageKey(rawURL, mode)
	if e := ds.images[u]; e != nil {
		return e
	}
	e := &imgEntry{url: u, cors: mode}
	ds.images[u] = e
	pu, err := netload.ParseURL(rawURL)
	if err != nil {
		e.state = imgBroken
		return e
	}
	if len(ds.images) > maxResourcesPerDoc {
		e.state = imgBroken
		return e
	}
	ds.addBlocker()
	var res decoded
	hook := func(f *future) {
		// worker goroutine: decode off the loop
		defer func() {
			if r := recover(); r != nil {
				res = decoded{}
			}
		}()
		res = ds.decodeBudgeted(f.resp)
	}
	var fut *future
	var prov *fetchProv
	if mode != webapi.CORSNone {
		// crossorigin: a CORS request; an image that fails the CORS
		// check does not load at all
		prov = &fetchProv{}
		fut = ds.decodeAfter(ds.fetchCORS(pu, netload.DestImage, mode, prov), hook)
	} else {
		fut = ds.fetchSubWith(pu, netload.DestImage, hook)
	}
	// a decoded bitmap that is never installed (the page stopped loading
	// meanwhile) returns its bytes: makeImageRoom cannot evict it
	dropped := func() {
		if res.cost > 0 {
			ds.releaseImageBytes(res.cost)
		}
	}
	ds.onDoneOr(fut, "networking", func() {
		ds.accountBytes(fut.resp)
		ok := res.ok
		if ok {
			if prov != nil {
				e.clean = prov.tainting != secfetch.Opaque
			} else {
				e.clean = ds.noCORSClean(fut.resp)
			}
			e.state = imgOK
			e.img, e.svg = res.img, res.svg
			e.cost = res.cost
			if e.svg != nil {
				ds.markSVGImageDoc(e.svg)
			}
			if res.anim != nil {
				e.anim = res.anim
				ds.startAnimation(e)
			} else if (res.rgba != nil || res.deferred) && !ds.unloaded {
				ds.installDecoded(e, res)
			}
		} else {
			e.state = imgBroken
		}
		ds.resGen++
		ds.loadGen++
		ds.p.dirty = true
		nodes := e.nodes
		e.nodes = nil
		for _, n := range nodes {
			if ds.imgPending[n] == u {
				// the pending request completed: it becomes current
				ds.imgNodes[n] = u
				delete(ds.imgPending, n)
			}
			if ds.imgNodes[n] == u {
				if ok {
					ds.fireSimple(n, "load")
				} else {
					ds.fireSimple(n, "error")
				}
			}
		}
		ds.removeBlocker()
	}, dropped)
	return e
}

// fetchSubWith is fetchSub with a completion hook that runs on the worker
// goroutine before the future is observed by onDone.
func (ds *docState) fetchSubWith(u interface{ String() string }, dest netload.Destination, hook func(*future)) *future {
	pu, _ := netload.ParseURL(u.String())
	return ds.decodeAfter(ds.fetchSub(pu, dest), hook)
}

// decodeAfter returns a future that resolves like inner after hook ran on
// a worker goroutine.
func (ds *docState) decodeAfter(inner *future, hook func(*future)) *future {
	out := newFuture(inner.url)
	go func() {
		select {
		case <-inner.done:
		case <-ds.ctx.Done():
			out.resolve(nil, ds.ctx.Err())
			return
		}
		f := &future{resp: inner.resp, err: inner.err}
		if hook != nil {
			hook(f)
		}
		out.resolve(inner.resp, inner.err)
	}()
	return out
}

// updateImage (re)selects an <img> element's source and starts loading it.
// The crossorigin attribute's state at this point selects the request
// mode; changing it later calls updateImage again (a new load), it never
// changes the provenance of bytes already loaded.
func (ds *docState) updateImage(n *dom.Node) {
	raw := ds.selectImageSource(n)
	mode := webapi.CrossOriginSetting(n)
	u := ""
	if raw != "" {
		u = imageKey(raw, mode)
	}
	old, had := ds.imgNodes[n]
	delete(ds.imgPending, n)
	if had && old == u {
		return
	}
	if had && old != "" && u != "" {
		if oe := ds.images[old]; oe != nil && oe.state == imgOK && old == imageKey(raw, oe.cors) {
			// a relevant mutation (crossorigin changed) of an available
			// image: the current request (and its provenance) stays until
			// the new request completes (HTML "pending request")
			if e := ds.startImageMode(raw, mode); e.state == imgLoading {
				if ds.imgPending == nil {
					ds.imgPending = map[*dom.Node]string{}
				}
				ds.imgPending[n] = u
				e.nodes = append(e.nodes, n)
				return
			}
		}
	}
	ds.imgNodes[n] = u
	if u == "" {
		if n.HasAttribute("src") || n.HasAttribute("srcset") {
			ds.post("dom-manipulation", func() {
				if ds.imgNodes[n] == "" {
					ds.fireSimple(n, "error")
				}
			})
		}
		return
	}
	e := ds.startImageMode(raw, mode)
	switch e.state {
	case imgLoading:
		e.nodes = append(e.nodes, n)
	default:
		ok := e.state == imgOK
		ds.addBlocker()
		ds.post("dom-manipulation", func() {
			if ds.imgNodes[n] == u {
				if ok {
					ds.fireSimple(n, "load")
				} else {
					ds.fireSimple(n, "error")
				}
			}
			ds.removeBlocker()
		})
	}
	ds.resGen++
	ds.loadGen++
}

type srcCandidate struct {
	url     string
	density float64
	width   float64
}

func parseSrcset(s string) []srcCandidate {
	var out []srcCandidate
	for len(s) > 0 && len(out) < 64 {
		s = strings.TrimLeft(s, " \t\n\r\f,")
		if s == "" {
			break
		}
		end := strings.IndexAny(s, " \t\n\r\f")
		var u, desc string
		if end < 0 {
			u, s = s, ""
		} else {
			u, s = s[:end], s[end:]
		}
		trailingComma := strings.HasSuffix(u, ",")
		u = strings.TrimRight(u, ",")
		if !trailingComma {
			if c := strings.IndexByte(s, ','); c >= 0 {
				desc, s = s[:c], s[c+1:]
			} else {
				desc, s = s, ""
			}
		}
		c := srcCandidate{url: u, density: 1}
		for _, d := range strings.Fields(desc) {
			if len(d) < 2 {
				continue
			}
			v, err := strconv.ParseFloat(d[:len(d)-1], 64)
			if err != nil || v <= 0 || math.IsInf(v, 0) {
				continue
			}
			switch d[len(d)-1] {
			case 'x':
				c.density = v
			case 'w':
				c.width = v
			}
		}
		if u != "" {
			out = append(out, c)
		}
	}
	return out
}

// sizesWidth evaluates a (basic) sizes attribute in CSS px.
func (ds *docState) sizesWidth(sizes string) float64 {
	vp := ds.viewport()
	env := ds.mediaEnv()
	for _, part := range strings.Split(sizes, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		cond, length := "", part
		if i := strings.LastIndexAny(part, " )"); i >= 0 && strings.HasPrefix(part, "(") {
			cond, length = strings.TrimSpace(part[:i+1]), strings.TrimSpace(part[i+1:])
		}
		if cond != "" && !css.ParseMediaQueryList(cond).Matches(&env) {
			continue
		}
		if w, ok := parseLengthPx(length, vp.W); ok {
			return w
		}
	}
	return vp.W
}

func parseLengthPx(s string, vw float64) (float64, bool) {
	s = strings.TrimSpace(strings.ToLower(s))
	units := []struct {
		u string
		f float64
	}{{"px", 1}, {"vw", vw / 100}, {"em", 16}, {"rem", 16}}
	for _, un := range units {
		if strings.HasSuffix(s, un.u) {
			v, err := strconv.ParseFloat(strings.TrimSpace(s[:len(s)-len(un.u)]), 64)
			if err == nil && v >= 0 {
				return v * un.f, true
			}
		}
	}
	if strings.HasPrefix(s, "calc(") || strings.HasPrefix(s, "min(") || strings.HasPrefix(s, "max(") {
		return vw, true
	}
	return 0, false
}

func imageTypeSupported(t string) bool {
	t = strings.ToLower(strings.TrimSpace(t))
	switch t {
	case "", "image/png", "image/jpeg", "image/jpg", "image/gif", "image/webp", "image/avif", "image/bmp", "image/x-icon",
		"image/vnd.microsoft.icon", "image/svg+xml", "image/apng":
		return true
	}
	return false
}

// selectImageSource picks the URL for an <img> (srcset/sizes by DPR,
// <picture><source>), resolved to an absolute URL.
func (ds *docState) selectImageSource(n *dom.Node) string {
	dpr := ds.p.dpr
	var cands []srcCandidate
	sizes, _ := n.GetAttribute("sizes")
	if par := n.Parent; par != nil && par.IsHTMLElement("picture") {
		env := ds.mediaEnv()
		for c := par.FirstChild; c != nil && c != n; c = c.NextSibling {
			if !c.IsHTMLElement("source") {
				continue
			}
			ss, ok := c.GetAttribute("srcset")
			if !ok || strings.TrimSpace(ss) == "" {
				continue
			}
			if m, ok := c.GetAttribute("media"); ok && strings.TrimSpace(m) != "" && !css.ParseMediaQueryList(m).Matches(&env) {
				continue
			}
			if t, ok := c.GetAttribute("type"); ok && !imageTypeSupported(t) {
				continue
			}
			cands = parseSrcset(ss)
			if s, ok := c.GetAttribute("sizes"); ok {
				sizes = s
			}
			break
		}
	}
	if len(cands) == 0 {
		if ss, ok := n.GetAttribute("srcset"); ok {
			cands = parseSrcset(ss)
		}
		if src, ok := n.GetAttribute("src"); ok && strings.TrimSpace(src) != "" {
			hasOne := false
			for _, c := range cands {
				if c.width == 0 && c.density == 1 {
					hasOne = true
				}
			}
			if !hasOne {
				cands = append(cands, srcCandidate{url: strings.TrimSpace(src), density: 1})
			}
		}
	}
	if len(cands) == 0 {
		return ""
	}
	// width descriptors -> densities
	sw := 0.0
	for i := range cands {
		if cands[i].width > 0 {
			if sw == 0 {
				sw = ds.sizesWidth(sizes)
				if sw <= 0 {
					sw = 1
				}
			}
			cands[i].density = cands[i].width / sw
		}
	}
	best := -1
	for i, c := range cands {
		if c.density >= dpr && (best < 0 || c.density < cands[best].density || cands[best].density < dpr) {
			best = i
		}
	}
	if best < 0 {
		for i, c := range cands {
			if best < 0 || c.density > cands[best].density {
				best = i
			}
		}
	}
	u, err := netload.ResolveEncoding(ds.baseURL(), cands[best].url, ds.doc.CharacterSet)
	if err != nil {
		return ""
	}
	return u.String()
}

// ---------------------------------------------------------------------------
// resource.Provider (layout/svg call these on the loop goroutine)

type provider struct{ ds *docState }

func (pr provider) Image(n *dom.Node, u string) (image.Image, bool) {
	ds := pr.ds
	if n != nil && ds.isSVGImageDoc(n.OwnerDocument) {
		// an element of an SVG image document reached the page's provider
		// (e.g. an inline <svg> embedding an SVG image): same restricted
		// mode as svgImageProvider
		return svgImageProvider{inner: pr}.Image(n, u)
	}
	if n != nil && n.IsHTMLElement("img") {
		sel, ok := ds.imgNodes[n]
		if !ok {
			ds.updateImage(n)
			sel = ds.imgNodes[n]
		}
		if e := ds.images[sel]; e != nil && e.state == imgOK && e.img != nil {
			ds.useImage(e)
			return e.img, true
		}
		return nil, false
	}
	if u == "" {
		return nil, false
	}
	abs := u
	if !strings.Contains(u, ":") {
		if r, err := netload.Resolve(ds.baseURL(), u); err == nil {
			abs = r.String()
		}
	}
	e := ds.startImage(abs)
	e.bgUse = true
	if e.state == imgOK && e.img != nil {
		ds.useImage(e) // a discarded bitmap is decoded again when painted
		return e.img, true
	}
	return nil, false
}

func (pr provider) SVGImage(u string) (*dom.Document, bool) {
	ds := pr.ds
	if u == "" {
		return nil, false
	}
	if e := ds.images[u]; e != nil {
		return e.svg, e.state == imgOK && e.svg != nil
	}
	if r, err := netload.Resolve(ds.baseURL(), u); err == nil {
		if e := ds.images[r.String()]; e != nil {
			return e.svg, e.state == imgOK && e.svg != nil
		}
		e := ds.startImage(r.String())
		return e.svg, e.state == imgOK && e.svg != nil
	}
	return nil, false
}

// svgImageProvider is the resource provider of an SVG document rendered
// as an image (<img src=x.svg>, CSS background/mask/list-style images,
// canvas drawImage of an SVG image, nested SVG images). Per HTML/SVG
// ("SVG as an image", secure animated mode) such a document loads no
// external resources: only data: URLs are served; <image>, feImage,
// patterns, nested SVG and foreignObject backgrounds referencing any other
// URL render nothing. This keeps cross-origin pixels out of the image
// (canvas cleanliness is recorded only for the SVG resource itself) and
// stops the image from making requests. It has no canvases and no frames.
type svgImageProvider struct{ inner resource.Provider }

func svgImageURLAllowed(u string) bool {
	return len(u) >= 5 && strings.EqualFold(u[:5], "data:")
}

func (p svgImageProvider) Image(_ *dom.Node, u string) (image.Image, bool) {
	if p.inner == nil || !svgImageURLAllowed(u) {
		return nil, false
	}
	// never pass the node: elements of the image document are not the
	// embedding document's <img> elements
	return p.inner.Image(nil, u)
}

func (p svgImageProvider) SVGImage(u string) (*dom.Document, bool) {
	if p.inner == nil || !svgImageURLAllowed(u) {
		return nil, false
	}
	return p.inner.SVGImage(u)
}

func (svgImageProvider) Canvas(*dom.Node) *image.RGBA { return nil }

func (p svgImageProvider) Fonts() *text.FontDB {
	if p.inner == nil {
		return resource.Null{}.Fonts()
	}
	return p.inner.Fonts()
}

// SVGDocumentTime forwards svg.DocumentClock (animated SVG images).
func (p svgImageProvider) SVGDocumentTime(doc *dom.Document) (float64, bool) {
	if dc, ok := p.inner.(svg.DocumentClock); ok {
		return dc.SVGDocumentTime(doc)
	}
	return 0, false
}

// markSVGImageDoc records doc as an SVG document loaded as an image, so
// that its elements never get unrestricted resources from the page's
// provider. Bounded like the image cache (maxResourcesPerDoc entries).
func (ds *docState) markSVGImageDoc(doc *dom.Document) {
	if ds.svgImageDocs == nil {
		ds.svgImageDocs = map[*dom.Document]bool{}
	}
	if len(ds.svgImageDocs) <= maxResourcesPerDoc {
		ds.svgImageDocs[doc] = true
	}
}

func (ds *docState) isSVGImageDoc(doc *dom.Document) bool {
	return doc != nil && ds.svgImageDocs[doc]
}

// restrictSVGImage wraps res for rendering an SVG image document.
func restrictSVGImage(res resource.Provider) resource.Provider {
	if r, ok := res.(svgImageProvider); ok {
		return r
	}
	return svgImageProvider{inner: res}
}

func (pr provider) Canvas(n *dom.Node) *image.RGBA {
	if pr.ds.unloaded {
		return nil
	}
	return pr.ds.win.CanvasBitmap(n)
}

func (pr provider) Fonts() *text.FontDB { return pr.ds.fontDB() }

// PaintFrame implements resource.FrameProvider: layout paints the
// document of a frame element into its content box.
func (pr provider) PaintFrame(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool {
	ds := pr.ds
	child := ds.frames[n]
	if child == nil || child.unloaded {
		return false
	}
	if ds.framesPainted == nil {
		ds.framesPainted = map[*dom.Node]bool{}
	}
	ds.framesPainted[n] = true
	return child.paintInFrame(c, content)
}

// imageState returns the state of an <img>'s current request, or -1 if the
// engine has no request for it (no source).
func (ds *docState) imageState(n *dom.Node) imgState {
	u, ok := ds.imgNodes[n]
	if !ok || u == "" {
		return -1
	}
	if e := ds.images[u]; e != nil {
		return e.state
	}
	return -1
}

// imageFor returns the decoded image of an <img> (for canvas drawImage).
func (ds *docState) imageFor(n *dom.Node) image.Image {
	if n == nil {
		return nil
	}
	u, ok := ds.imgNodes[n]
	if !ok {
		return nil
	}
	e := ds.images[u]
	if e == nil || e.state != imgOK {
		return nil
	}
	if e.rgba != nil {
		// decoded again if discarded; the caller keeps the pixels it got
		if !ds.useImage(e) {
			return nil
		}
		return rgbaSnapshot(e.rgba)
	}
	if e.img != nil {
		return e.img
	}
	if e.svg != nil {
		if e.raster == nil || e.rasterGen != ds.resGen || ds.svgImageClock(e.svg).animated {
			w, h := 300, 150
			if root := e.svg.DocumentElement(); root != nil {
				if iw, ih, _, ok := svg.IntrinsicSize(root, nil); ok && iw > 0 && ih > 0 {
					w, h = int(math.Min(iw, 4096)), int(math.Min(ih, 4096))
				}
			}
			if img := ds.animatedSVGRaster(e.svg, w, h); img != nil {
				return img // animated SVG: current frame (smil.go)
			}
			e.rasterGen = ds.resGen
			// the cached raster is charged to the image budget
			ds.releaseImageBytes(e.rasterCost)
			e.raster, e.rasterCost = nil, 0
			need := int64(w) * int64(h) * 4
			if !ds.reserveImageBytes(need) && !(ds.p.makeImageRoom(need, e) && ds.reserveImageBytes(need)) {
				return nil
			}
			e.rasterCost = need
			ds.p.safely("svg raster", func() { e.raster = svg.RenderDocument(e.svg, w, h, restrictSVGImage(provider{ds})) })
			if e.raster == nil {
				// nothing cached (render failed): nothing charged
				ds.releaseImageBytes(need)
				e.rasterCost = 0
			}
		}
		if e.raster != nil {
			return e.raster
		}
	}
	return nil
}
