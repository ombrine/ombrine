package engine

import (
	"bytes"
	"image"
	"math"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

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
	// bgNodes are the elements whose painting asked for the image by URL
	// (CSS images, SVG <image>): an animation repaints their items
	// (anim.go); bgMany: too many to track
	bgNodes map[*dom.Node]bool
	bgMany  bool

	// rasterGen is ds.loadGen when raster was made: a data: subresource of
	// the SVG (or a font) that finished loading since then re-renders it
	// (not ds.resGen, which moves on every CSS animation frame)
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
	failed   bool   // the last re-decode found no room (at failRel, failTick, failPrev)
	failPrev bool
	failRel  uint64
	failTick uint64
	// decode cost (decodesched.go): working memory admitted per decode,
	// the format, and how long the last decode took (0: never decoded)
	work      int64
	format    string
	decodeDur time.Duration
	// broken: decoding enc failed (corrupt or hostile data, or over a
	// limit); it is never tried again (the result would be the same)
	decodeBroken bool
	decoding     bool // a re-decode runs on a worker goroutine

	// EXIF orientation (imgorient.go): orient is the orientation the
	// decode applied (0: not read yet); unorient the bitmap without it,
	// for image-orientation: none (nil: never asked for), made from the
	// pixels at unorientOf and charged unorientCost
	orient       int8
	unorient     *image.RGBA
	unorientOf   *byte
	unorientCost int64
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
	work     int64         // admitted decode working memory
	format   string        // imagecodec format name
	dur      time.Duration // decode time (0 when deferred)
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
	// upright (image-orientation: from-image, imgorient.go)
	img, _, _, err := imagecodec.DecodeOriented(b, imagecodec.Options{Limits: imagecodec.Limits{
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
	if len(ds.images) > maxResourcesPerDoc || ds.imagesBlocked() {
		// images off (sitesettings.go): never fetched, alt text shown
		e.state = imgBroken
		return e
	}
	// a lazy image's load does not delay the load event (lazyimg.go)
	block := !ds.lazy.starting
	if block {
		ds.addBlocker()
	}
	var res decoded
	hook := func(f *future) {
		// worker goroutine: decode off the loop
		defer func() {
			if r := recover(); r != nil {
				res = decoded{}
			}
		}()
		res = ds.decodeBudgeted(f.resp)
		if res.svg != nil && pu.Fragment != "" {
			// sprite.svg#icon: the entry is keyed by the whole URL, so
			// its document is its own (svg/fragment.go)
			svg.ApplyFragment(res.svg, pu.EscapedFragment())
		}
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
		ds.p.dirty = true
		nodes := e.nodes
		e.nodes = nil
		for _, n := range nodes {
			if ds.imgPending[n] == u {
				// the pending request completed: it becomes current
				ds.setImgCurrent(n, u)
				delete(ds.imgPending, n)
			}
		}
		for _, n := range nodes {
			if cur, had := ds.imgCurrent(n); had && cur == u {
				ds.setImgHeld(n, "") // the new image (or broken) shows now (imghold.go)
			}
		}
		ds.imageArrived(e)
		for _, n := range nodes {
			if cur, had := ds.imgCurrent(n); had && cur == u {
				if ok {
					ds.fireSimple(n, "load")
				} else {
					ds.fireSimple(n, "error")
				}
			}
		}
		if !ok {
			ds.cbImagesFailed(u, fut.err, nodes) // blocked: collapse (contentblock.go)
		}
		if block {
			ds.removeBlocker()
		}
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
	if ds.deferLazyImage(n) {
		return // lazyimg.go: loads once near the viewport
	}
	raw := ds.selectImageSource(n)
	mode := webapi.CrossOriginSetting(n)
	u := ""
	if raw != "" {
		u = imageKey(raw, mode)
	}
	old, had := ds.imgCurrent(n)
	shown := ds.displayedImage(n, old) // imghold.go: a held image counts
	delete(ds.imgPending, n)
	if had && old == u {
		ds.setImgCurrent(n, u) // inserted: back into the registry (imgnode.go)
		return
	}
	if had && old != "" && u != "" {
		if oe := ds.images[old]; oe != nil && oe.state == imgOK && old == imageKey(raw, oe.cors) {
			// a relevant mutation (crossorigin changed) of an available
			// image: the current request (and its provenance) stays until
			// the new request completes (HTML "pending request")
			if e := ds.startImageRef(n, raw, mode); e.state == imgLoading {
				if ds.imgPending == nil {
					ds.imgPending = map[*dom.Node]string{}
				}
				ds.imgPending[n] = u
				e.nodes = append(e.nodes, n)
				return
			}
		}
	}
	// what n keeps showing while the new request loads (imghold.go)
	hold := ""
	if had && old != u && u != "" {
		hold = ds.holdCandidate(n, old)
	}
	ds.setImgCurrent(n, u)
	if u == "" {
		ds.setImgHeld(n, "")
		if n.HasAttribute("src") || n.HasAttribute("srcset") {
			ds.post("dom-manipulation", func() {
				if cur, ok := ds.imgCurrent(n); ok && cur == "" {
					ds.fireSimple(n, "error")
				}
			})
		}
		return
	}
	e := ds.startImageRef(n, raw, mode)
	switch e.state {
	case imgLoading:
		e.nodes = append(e.nodes, n)
	default:
		ok := e.state == imgOK
		if !ok {
			ds.cbImageBroken(n, u) // contentblock.go
		}
		ds.addBlocker()
		ds.post("dom-manipulation", func() {
			if cur, had := ds.imgCurrent(n); had && cur == u {
				if ok {
					ds.fireSimple(n, "load")
				} else {
					ds.fireSimple(n, "error")
				}
			}
			ds.removeBlocker()
		})
	}
	if e.state == imgLoading && hold != "" {
		ds.setImgHeld(n, hold)
	} else {
		ds.setImgHeld(n, "")
	}
	if ds.displayedImage(n, u) != shown {
		// what the element displays changed (a cached image became
		// current, or a loaded one gave way to a request): its boxes are
		// built again (a request start alone changes nothing: loading
		// and broken images are laid out alike)
		ds.imgChanged(n)
	}
}

// shownImage returns what an <img> element whose current request is key
// displays (layout reads it through provider.ElementImage): the image or
// SVG document of a loaded entry, nothing otherwise.
func (ds *docState) shownImage(key string) shownImg {
	if e := ds.images[key]; key != "" && e != nil && e.state == imgOK {
		return shownImg{e.img, e.svg}
	}
	return shownImg{}
}

type shownImg struct {
	img image.Image
	svg *dom.Document
}

// imgChanged records that what <img> element n displays changed: the next
// layout builds its boxes again and reuses the rest of the tree
// (layout.Tree.NoteImagesChanged).
func (ds *docState) imgChanged(n *dom.Node) {
	if len(ds.imgDirty) >= 4096 {
		ds.imgDirtyAll = true
	} else {
		ds.imgDirty = append(ds.imgDirty, n)
	}
	ds.imgGen++
	ds.resGen++
	ds.p.dirty = true
}

// imageArrived updates layout and cached paint after entry e finished
// loading (or failed): the <img> elements showing it are laid out again,
// and the elements using it as a CSS image repainted (their items: the
// URL's users are known from provider.Image, as for animations). An SVG
// document's known users are built again and the cached paint dropped.
// Unknown users (an SVG image document's resources, too many elements)
// lay out from scratch and drop the cached paint (loadGen).
func (ds *docState) imageArrived(e *imgEntry) {
	for n := range ds.imgNodesOf(e.url) {
		if n.IsConnected() {
			ds.imgChanged(n)
		}
	}
	if !e.bgUse && e.svg == nil {
		return
	}
	if e.svg != nil && ds.svgUsersKnown(e) {
		// layout reads SVG images of replaced content, list markers
		// and generated content: the elements that asked for it while
		// it loaded (provider.Image) are built again (the others got
		// the document); its raster may be painted wherever they are
		for n := range e.bgNodes {
			ds.imgChanged(n)
		}
		ds.loadGen++
		ds.p.dirty = true
		return
	}
	if e.svg == nil && ds.tree != nil {
		if r, ok := ds.bgAnimRect(e); ok {
			ds.addAnimRect(r)
			// layout reads some of them too (list markers, generated
			// content): their elements' boxes are built again
			for n := range e.bgNodes {
				ds.imgChanged(n)
			}
			return
		}
	}
	ds.resGen++
	ds.loadGen++
}

// svgUsersKnown reports whether the elements that asked for SVG image e
// while it loaded are all known (e.bgNodes, besides the <img> elements)
// and outside inline SVG, whose rendering caches do not see arrivals.
// Disconnected ones are forgotten.
func (ds *docState) svgUsersKnown(e *imgEntry) bool {
	if !e.bgUse {
		return true // <img> elements only
	}
	if e.bgMany {
		return false
	}
	for n := range e.bgNodes {
		if !n.IsConnected() {
			delete(e.bgNodes, n)
			continue
		}
		for a, d := n, 0; a != nil; a, d = a.Parent, d+1 {
			if a.Namespace == dom.NamespaceSVG || d > 4096 {
				return false
			}
		}
	}
	// (none left: asked for by no element, as an SVG image document's
	// resource is)
	return len(e.bgNodes) > 0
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
		// descriptors (HTML "parse a srcset attribute"): one of w or x,
		// h only with w; anything else drops the candidate
		c := srcCandidate{url: u, density: 1}
		bad, seenW, seenX, seenH := false, false, false, false
		for _, d := range strings.Fields(desc) {
			if len(d) < 2 {
				bad = true
				break
			}
			v, err := strconv.ParseFloat(d[:len(d)-1], 64)
			if err != nil || v <= 0 || math.IsInf(v, 0) || math.IsNaN(v) {
				bad = true
				break
			}
			switch d[len(d)-1] {
			case 'x':
				bad = seenW || seenX || seenH
				seenX, c.density = true, v
			case 'w':
				bad = seenW || seenX || v != math.Trunc(v)
				seenW, c.width = true, v
			case 'h':
				bad = seenH || seenX || v != math.Trunc(v)
				seenH = true
			default:
				bad = true
			}
			if bad {
				break
			}
		}
		if seenH && !seenW {
			bad = true
		}
		if u != "" && !bad {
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
	img := imgSourceAttrsOf(n)
	var sources []imgSourceAttrs
	if par := n.Parent; par != nil && par.IsHTMLElement("picture") {
		// only the <source> siblings that precede the img are candidates
		// (bounded: siblings past maxPictureWalk are not looked at)
		i := 0
		for c := par.FirstChild; c != nil && c != n && i < maxPictureWalk; c = c.NextSibling {
			i++
			if c.IsHTMLElement("source") {
				sources = append(sources, imgSourceAttrsOf(c))
			}
		}
	}
	u, d := ds.chooseImageSource(sources, img, ds.baseURL())
	if d == 1 {
		if n.UserData(imgDensityKey) != nil {
			n.SetUserData(imgDensityKey, nil)
		}
	} else if u != "" {
		n.SetUserData(imgDensityKey, imgDensity{url: u, density: d})
	}
	return u
}

// imgDensityKey is the node user-data key of an <img>'s selected source
// density (imgDensity; absent: 1).
const imgDensityKey = "engine.imgDensity"

// imgDensity is the current pixel density of the source selected for an
// <img> (HTML "current pixel density"): its natural size is the image's
// pixel size divided by it.
type imgDensity struct {
	url     string
	density float64
}

// imageDensity returns the current pixel density of <img> n: the density
// of the selected srcset candidate while n's current request is that
// candidate's, else 1.
func (ds *docState) imageDensity(n *dom.Node) float64 {
	if n == nil {
		return 1
	}
	d, ok := n.UserData(imgDensityKey).(imgDensity)
	if !ok || d.density <= 0 {
		return 1
	}
	if cur, ok := ds.imgCurrentURL(n); !ok || cur != d.url {
		return 1
	}
	return d.density
}

// maxPictureWalk bounds the sibling walks over a <picture>'s children
// (source selection, relevant mutations): real pictures have a handful of
// <source> elements, script must not make every insertion quadratic.
const maxPictureWalk = 256

// sourceMedia returns the parsed media query list of a <source media>
// value, cached per document (bounded): relevant mutations select a
// picture's source again on every source insertion.
func (ds *docState) sourceMedia(m string) css.MediaQueryList {
	if q, ok := ds.srcMedia[m]; ok {
		return q
	}
	q := css.ParseMediaQueryList(m)
	if ds.srcMedia == nil || len(ds.srcMedia) >= 256 {
		ds.srcMedia = map[string]css.MediaQueryList{}
	}
	if len(m) <= 1024 {
		ds.srcMedia[m] = q
	}
	return q
}

// pictureSourcesChanged runs the HTML "relevant mutations" of the <img>
// elements of a <picture> after a <source> child at the position of from
// was inserted, removed or had a selection attribute changed: the img
// siblings from on (those that follow the source; earlier ones never see
// it as a candidate) select their source again ("update the image data").
// from is the source itself, or the sibling after a removed one.
func (ds *docState) pictureSourcesChanged(from *dom.Node) {
	i := 0
	for c := from; c != nil && i < maxPictureWalk; c = c.NextSibling {
		i++
		if c.IsHTMLElement("img") && c.IsConnected() {
			ds.updateImage(c)
		}
	}
}

// pictureChildrenChanged handles a childList record of a connected
// <picture>: a <source> inserted or removed changes the selection of the
// imgs after it (inserted imgs select theirs in nodeInserted).
func (ds *docState) pictureChildrenChanged(m dom.MutationRecord) {
	first := (*dom.Node)(nil)
	for _, n := range m.AddedNodes {
		if n.IsHTMLElement("source") && n.Parent == m.Target {
			first = n // the earliest inserted source: imgs after it
			break
		}
	}
	if first == nil {
		for _, n := range m.RemovedNodes {
			if n.IsHTMLElement("source") {
				first = m.NextSibling // the imgs that followed it
				break
			}
		}
		if first == nil || first.Parent != m.Target {
			return
		}
	}
	ds.pictureSourcesChanged(first)
}

// pictureSourceAttr reports whether a change of attribute name of a
// <source> element changes the source selection of its <picture>'s img.
func pictureSourceAttr(name string) bool {
	switch name {
	case "srcset", "sizes", "media", "type", "width", "height":
		return true
	}
	return false
}

// inPictureWithSource reports whether img n is in a <picture> with a
// preceding <source> (its selection may depend on media queries).
func inPictureWithSource(n *dom.Node) bool {
	par := n.Parent
	if par == nil || !par.IsHTMLElement("picture") {
		return false
	}
	i := 0
	for c := par.FirstChild; c != nil && c != n && i < maxPictureWalk; c = c.NextSibling {
		i++
		if c.IsHTMLElement("source") {
			return true
		}
	}
	return false
}

// imgCurrentURL returns the URL of the current request of <img> n (its
// currentSrc: the source updateImage selected, srcset candidate or
// <picture> source included); ok is false if the engine has no request
// record for n.
func (ds *docState) imgCurrentURL(n *dom.Node) (string, bool) {
	key, ok := ds.imgCurrent(n)
	if !ok {
		return "", false
	}
	for _, p := range [...]string{"cors-anonymous ", "cors-credentials "} {
		if strings.HasPrefix(key, p) {
			return key[len(p):], true
		}
	}
	return key, true
}

// imgSourceAttrs are the attributes of an <img> or <source> that select
// an image source (src only for <img>).
type imgSourceAttrs struct {
	srcset, sizes, media, typ, src       string
	hasSrcset, hasSizes, hasType, hasSrc bool
}

func imgSourceAttrsOf(n *dom.Node) imgSourceAttrs {
	var a imgSourceAttrs
	a.srcset, a.hasSrcset = n.GetAttribute("srcset")
	a.sizes, a.hasSizes = n.GetAttribute("sizes")
	a.media, _ = n.GetAttribute("media")
	a.typ, a.hasType = n.GetAttribute("type")
	a.src, a.hasSrc = n.GetAttribute("src")
	return a
}

// chooseImageSource is the source selection of selectImageSource from
// attribute values (the preload scanner calls it with scanned markup):
// the first matching <source> of a <picture>, else the <img>'s srcset
// and src, by density for the device pixel ratio (HTML "update the source
// set" and "select an image source"). It also returns the chosen
// candidate's density (width descriptors: width / sizes).
func (ds *docState) chooseImageSource(sources []imgSourceAttrs, img imgSourceAttrs, base *url.URL) (string, float64) {
	dpr := ds.p.dpr
	var cands []srcCandidate
	sizes := img.sizes
	if len(sources) > 0 {
		env := ds.mediaEnv()
		for _, c := range sources {
			if !c.hasSrcset || strings.TrimSpace(c.srcset) == "" {
				continue
			}
			if m := c.media; strings.TrimSpace(m) != "" && !ds.sourceMedia(m).Matches(&env) {
				continue
			}
			if c.hasType && !imageTypeSupported(c.typ) {
				continue
			}
			cands = parseSrcset(c.srcset)
			if c.hasSizes {
				sizes = c.sizes
			}
			break
		}
	}
	if len(cands) == 0 {
		if img.hasSrcset {
			cands = parseSrcset(img.srcset)
		}
		if src := img.src; img.hasSrc && strings.TrimSpace(src) != "" {
			// src is a density-1 candidate unless the source set has one
			// or uses width descriptors (then src never competes: a
			// framework's largest variant in src must not win at DPR 1)
			hasOne := false
			for _, c := range cands {
				if c.width > 0 || c.density == 1 {
					hasOne = true
				}
			}
			if !hasOne {
				cands = append(cands, srcCandidate{url: strings.TrimSpace(src), density: 1})
			}
		}
	}
	if len(cands) == 0 {
		return "", 1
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
			// float precision, as Chromium: naturalWidth of 320w at
			// sizes 300px is 299, not 300
			cands[i].density = float64(float32(cands[i].width / sw))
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
	u, err := netload.ResolveEncoding(base, cands[best].url, ds.doc.CharacterSet)
	if err != nil {
		return "", 1
	}
	return u.String(), cands[best].density
}

// ---------------------------------------------------------------------------
// resource.Provider (layout/svg call these on the loop goroutine)

type provider struct{ ds *docState }

// ImageDensity implements resource.ImageDensityProvider.
func (pr provider) ImageDensity(n *dom.Node) float64 { return pr.ds.imageDensity(n) }

func (pr provider) Image(n *dom.Node, u string) (image.Image, bool) {
	ds := pr.ds
	if n != nil && ds.isSVGImageDoc(n.OwnerDocument) {
		// an element of an SVG image document reached the page's provider
		// (e.g. an inline <svg> embedding an SVG image): same restricted
		// mode as svgImageProvider
		return svgImageProvider{inner: pr}.Image(n, u)
	}
	if n != nil && n.IsHTMLElement("img") {
		sel, ok := ds.imgCurrent(n)
		if !ok && !ds.lazyDeferred(n) {
			ds.updateImage(n)
			sel, _ = ds.imgCurrent(n)
		}
		if e := ds.images[sel]; e != nil && e.state == imgOK && e.img != nil {
			ds.useImage(e, false)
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
	if n != nil && !e.bgMany && !e.bgNodes[n] {
		if len(e.bgNodes) >= maxBgNodes {
			e.bgMany, e.bgNodes = true, nil
		} else {
			if e.bgNodes == nil {
				e.bgNodes = map[*dom.Node]bool{}
			}
			e.bgNodes[n] = true
		}
	}
	if e.state == imgOK && e.img != nil {
		ds.useImage(e, false) // a discarded bitmap is decoded again when painted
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
	if pr.ds.pdf != nil {
		if img, ok := pr.ds.pdf.canvas(n); ok { // PDF viewer pages (pdfview.go)
			return img
		}
	}
	return pr.ds.win.CanvasBitmap(n)
}

func (pr provider) CanvasOpaque(n *dom.Node) (bool, int, int) {
	if pr.ds.unloaded || pr.ds.pdf != nil {
		return false, 0, 0
	}
	if co, ok := pr.ds.win.(interface {
		CanvasOpaque(n *dom.Node) (bool, int, int)
	}); ok {
		return co.CanvasOpaque(n)
	}
	return false, 0, 0
}

func (pr provider) Fonts() *text.FontDB { return pr.ds.fontDB() }

// PaintFrame implements resource.FrameProvider: layout paints the
// document of a frame element into its content box.
func (pr provider) PaintFrame(c *gfx.Canvas, n *dom.Node, content geom.Rect) bool {
	ds := pr.ds
	if ds.textMode {
		return true // text mode: a frame is a link to its document (textgrid)
	}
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
	u, ok := ds.imgCurrent(n)
	if !ok || u == "" {
		if _, lazy := ds.lazy.pending[n]; lazy {
			return imgLoading // deferred (lazyimg.go): not complete
		}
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
	u, ok := ds.imgCurrent(n)
	if !ok {
		return nil
	}
	e := ds.images[u]
	if e == nil || e.state != imgOK {
		return nil
	}
	if e.rgba != nil {
		// decoded again if discarded; the caller keeps the pixels it got
		if !ds.useImage(e, true) {
			return nil
		}
		return rgbaSnapshot(e.rgba)
	}
	if e.img != nil {
		if e.anim != nil && e.anim.dec != nil {
			ds.animScriptUse(e) // animdec.go: read by script, so kept playing
		}
		return e.img
	}
	if e.svg != nil {
		if e.raster == nil || e.rasterGen != ds.loadGen || ds.svgImageClock(e.svg).animated {
			w, h := 300, 150
			if root := e.svg.DocumentElement(); root != nil {
				if iw, ih, _, ok := svg.IntrinsicSize(root, nil); ok && iw > 0 && ih > 0 {
					w, h = int(math.Min(iw, 4096)), int(math.Min(ih, 4096))
				}
			}
			if img := ds.animatedSVGRaster(e.svg, w, h); img != nil {
				return img // animated SVG: current frame (smil.go)
			}
			e.rasterGen = ds.loadGen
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
