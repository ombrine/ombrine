package engine

import (
	"bytes"
	"image"
	"image/color"
	"math"
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	"browser/imagecodec"
	"browser/internal/brand"
	"browser/netload"
	"browser/resource"
	"browser/svg"
	"browser/xml"
)

// Favicons of the top-level document (Config.OnFavicon).
//
// After the load event (and whenever the DOM changes later, e.g. a script
// inserts <link rel=icon>), the engine picks the best icon link from the
// head (rel "icon"/"shortcut icon", sizes closest to 32px, supported
// type; apple-touch-icon as a fallback) or /favicon.ico for http(s)
// documents, fetches it as an image subresource (scheme policy, mixed
// content, resource limits), decodes it off the loop (raster formats incl.
// ICO through imagecodec with small limits, SVG rendered at 32px) and
// delivers it downscaled to at most 64px. A new top-level document
// resets the icon (OnFavicon(nil)).

const (
	maxFaviconBytes  = 1 << 20
	maxFaviconPixels = 4_000_000
	maxFaviconSide   = 64
	maxFaviconLinks  = 256
)

// checkFavicon runs after each rendering step.
func (p *Page) checkFavicon() {
	if p.cfg.OnFavicon == nil {
		return
	}
	ds := p.cur
	if ds == nil {
		return
	}
	st := &p.plat
	if st.favDoc != ds {
		st.favDoc, st.favURL, st.favVer = ds, "", 0
		st.favSeq++
		if st.favSent {
			st.favSent = false
			p.cfg.OnFavicon(nil)
		}
	}
	if ds.unloaded || !ds.loadFired || ds.doc.Version == st.favVer {
		return
	}
	st.favVer = ds.doc.Version
	if isInternalPage(ds.url) { // about: pages show the product logo, fetched from nowhere
		if st.favURL != internalFaviconKey {
			st.favURL = internalFaviconKey
			if icon := internalFavicon(p.dpr); icon != nil {
				st.favSent = true
				p.cfg.OnFavicon(icon)
			}
		}
		return
	}
	if ds.bf.errorPage {
		// the browser's error or interstitial page (neterror.go
		// historyTitled): no icon fetched from the site that failed, was
		// blocked or is not trusted (an HTTPS-Only or dangerous-site
		// interstitial must not contact it), and none stored for it
		return
	}
	u := ds.faviconURL()
	if u == nil || u.String() == st.favURL {
		return
	}
	st.favURL = u.String()
	st.favSeq++
	seq := st.favSeq
	fonts := p.fonts
	var icon image.Image
	var sub *future
	// browser-initiated: page CSP (img-src) does not apply, as in Chromium (csp.go)
	ds.withFetchCSP(cspReq{skip: true}, func() { sub = ds.fetchSub(u, netload.DestImage) })
	fut := ds.decodeAfter(sub, func(f *future) {
		defer func() {
			if r := recover(); r != nil {
				icon = nil
			}
		}()
		icon = decodeFavicon(f.resp, resource.Null{DB: fonts})
	})
	ds.onDone(fut, "networking", func() {
		ds.accountBytes(fut.resp)
		if st.favSeq != seq || p.cur != ds || icon == nil {
			return
		}
		st.favSent = true
		p.cfg.OnFavicon(icon)
	})
}

// internalFaviconKey marks in favURL that the logo was sent.
const internalFaviconKey = "internal:logo"

// internalFavicon is the favicon of internal pages: the logo's dedicated
// 16 px drawing for tabs drawn at about 1x, else the 32 px icon.
func internalFavicon(dpr float64) image.Image {
	if dpr > 1.25 {
		return brand.Icon(32)
	}
	return brand.Icon(16)
}

// faviconURL picks the icon of the document (nil: none).
func (ds *docState) faviconURL() *url.URL {
	root := ds.doc.Head()
	if root == nil {
		if de := ds.doc.DocumentElement(); de != nil {
			root = de
		}
	}
	best, bestScore := "", math.Inf(1)
	if root != nil {
		count := 0
		for n := root.FirstChild; n != nil && count < maxFaviconLinks; n = n.NextSibling {
			if !n.IsHTMLElement("link") {
				continue
			}
			count++
			score, ok := faviconScore(n)
			if !ok || score >= bestScore {
				continue
			}
			if href := n.ResolveURLAttr("href"); href != "" {
				best, bestScore = href, score
			}
		}
	}
	if best != "" {
		if u, err := netload.ParseURL(best); err == nil {
			return u
		}
	}
	if s := strings.ToLower(ds.url.Scheme); (s == "http" || s == "https") && ds.url.Host != "" {
		return &url.URL{Scheme: ds.url.Scheme, Host: ds.url.Host, Path: "/favicon.ico"}
	}
	return nil
}

// faviconScore rates an icon link (lower is better); ok is false for
// links that are not usable icons.
func faviconScore(n *dom.Node) (float64, bool) {
	rel, _ := n.GetAttribute("rel")
	icon, touch := false, false
	for _, t := range strings.Fields(strings.ToLower(rel)) {
		switch t {
		case "icon":
			icon = true
		case "apple-touch-icon", "apple-touch-icon-precomposed":
			touch = true
		}
	}
	if !icon && !touch {
		return 0, false
	}
	if typ, ok := n.GetAttribute("type"); ok && strings.TrimSpace(typ) != "" {
		switch strings.ToLower(strings.TrimSpace(strings.Split(typ, ";")[0])) {
		case "image/x-icon", "image/vnd.microsoft.icon", "image/png", "image/gif", "image/jpeg",
			"image/webp", "image/avif", "image/bmp", "image/svg+xml", "image/ico", "image/icon":
		default:
			return 0, false
		}
	}
	score := 100.0 // unknown size
	if sizes, ok := n.GetAttribute("sizes"); ok {
		for _, s := range strings.Fields(strings.ToLower(sizes)) {
			if s == "any" {
				score = math.Min(score, 1)
				continue
			}
			w, _, found := strings.Cut(s, "x")
			if !found {
				continue
			}
			if v, err := strconv.Atoi(w); err == nil && v > 0 {
				d := math.Abs(float64(v) - 32)
				if v < 32 {
					d *= 2 // upscaling looks worse than downscaling
				}
				score = math.Min(score, d)
			}
		}
	}
	if touch && !icon {
		score += 1000
	}
	return score, true
}

// decodeFavicon decodes an icon response (worker goroutine).
func decodeFavicon(resp *netload.Response, res resource.Provider) image.Image {
	if resp == nil || !resp.OK() || len(resp.Body) == 0 || len(resp.Body) > maxFaviconBytes {
		return nil
	}
	b := resp.Body
	head := b
	if len(head) > 1024 {
		head = head[:1024]
	}
	if resp.ContentType == "image/svg+xml" || bytes.Contains(head, []byte("<svg")) && imagecodec.Sniff(head) == "" {
		doc, err := xml.ParseBytes(b, xml.Options{URL: resp.URL.String(), ContentType: "image/svg+xml"})
		if err != nil || doc == nil || doc.DocumentElement() == nil {
			return nil
		}
		return svg.RenderDocument(doc, 32, 32, res)
	}
	img, _, err := imagecodec.DecodeBytes(b, imagecodec.Options{Limits: imagecodec.Limits{
		MaxPixels: maxFaviconPixels, MaxWidth: 4096, MaxHeight: 4096, MaxInputBytes: maxFaviconBytes,
		MaxFrames: 1, MaxTotalFramePixels: maxFaviconPixels,
	}})
	if err != nil || img == nil {
		return nil
	}
	return downscaleIcon(img, maxFaviconSide)
}

// downscaleIcon box-filters img so that neither side exceeds side.
func downscaleIcon(img image.Image, side int) image.Image {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w <= 0 || h <= 0 {
		return nil
	}
	if w <= side && h <= side {
		out := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				out.Set(x, y, img.At(b.Min.X+x, b.Min.Y+y))
			}
		}
		return out
	}
	scale := float64(side) / float64(max(w, h))
	dw, dh := max(1, int(math.Round(float64(w)*scale))), max(1, int(math.Round(float64(h)*scale)))
	out := image.NewRGBA(image.Rect(0, 0, dw, dh))
	for dy := 0; dy < dh; dy++ {
		y0, y1 := dy*h/dh, max((dy+1)*h/dh, dy*h/dh+1)
		for dx := 0; dx < dw; dx++ {
			x0, x1 := dx*w/dw, max((dx+1)*w/dw, dx*w/dw+1)
			var r, g, bl, a, n uint32
			for y := y0; y < y1; y++ {
				for x := x0; x < x1; x++ {
					cr, cg, cb, ca := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
					r, g, bl, a, n = r+cr, g+cg, bl+cb, a+ca, n+1
				}
			}
			out.SetRGBA(dx, dy, color.RGBA{uint8(r / n >> 8), uint8(g / n >> 8), uint8(bl / n >> 8), uint8(a / n >> 8)})
		}
	}
	return out
}
