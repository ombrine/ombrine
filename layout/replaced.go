package layout

import (
	"image"
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/internal/geom"
	"browser/layout/fc"
	"browser/resource"
	"browser/style"
)

// Hooks for inline SVG rendering, wired by the engine (or cmd/render) to
// package svg. When nil, inline <svg> renders as an empty box.
var (
	// RenderSVG renders an inline <svg> root into viewport (CSS px, user
	// space of the canvas' current transform).
	RenderSVG func(c *gfx.Canvas, root *dom.Node, r *style.Resolver, res resource.Provider, viewport geom.Rect)
	// SVGIntrinsicSize returns the natural size / ratio of an <svg> root.
	SVGIntrinsicSize func(root *dom.Node, r *style.Resolver) (w, h, ratio float64, ok bool)
	// SVGHitTest returns the SVG element hit at p (viewport coordinates).
	SVGHitTest func(root *dom.Node, r *style.Resolver, viewport geom.Rect, p geom.Point) *dom.Node
	// RenderSVGDocument rasterizes a standalone SVG document (<img src=x.svg>).
	RenderSVGDocument func(doc *dom.Document, w, h int, res resource.Provider) *image.RGBA
)

type replKind uint8

const (
	replImage replKind = iota
	replCanvas
	replSVG
	replVideo
	replIframe
	replEmbed
	replAudio
	replTextInput
	replCheckbox
	replRadio
	replButton // input type=submit/button/reset
	replRange
	replColor
	replFile
	replSelect
	replTextarea
	replMeter
	replProgress
)

type replaced struct {
	kind   replKind
	url    string
	img    image.Image
	svgDoc *dom.Document
	broken bool
	// pending: an <img> whose image is still loading (or a deferred lazy
	// image): like Chromium it takes no room and paints nothing, neither
	// its alt text nor the broken-image frame (ElementImageLoading)
	pending bool
	alt     string
	// natural size (content box); ratio = w/h (0 none)
	natW, natH float64
	hasW, hasH bool
	ratio      float64
	sized      bool
	label      string     // text shown by buttons/inputs/selects
	isPlace    bool       // label is a placeholder
	text       *fieldText // a textarea's wrapped label (fieldtext.go)
	dom        string     // DOM content the natural size depends on (incremental.go replDOM)
	// vidW, vidH: intrinsic size of a <video>'s media (MediaProvider)
	vidW, vidH float64
}

// replacedKind classifies replaced elements.
func (bd *builder) replacedKind(n *dom.Node, cs *css.ComputedStyle) (replKind, bool) {
	if n.Namespace == dom.NamespaceSVG {
		if n.LocalName == "svg" {
			return replSVG, true
		}
		return 0, false
	}
	if !n.IsHTML() {
		return 0, false
	}
	switch n.LocalName {
	case "img":
		return replImage, true
	case "canvas":
		return replCanvas, true
	case "video":
		return replVideo, true
	case "iframe", "frame":
		return replIframe, true
	case "embed":
		return replEmbed, true
	case "audio":
		return replAudio, true
	case "textarea":
		return replTextarea, true
	case "select":
		return replSelect, true
	case "meter":
		return replMeter, true
	case "progress":
		return replProgress, true
	case "input":
		if cs.Appearance == css.AppearanceNone {
			switch n.InputType() {
			case "checkbox", "radio":
				// appearance:none checkboxes and radios are plain
				// (empty, inline-block) boxes with ::before/::after, as in
				// Blink: the toggle-switch idiom draws its knob there
				return 0, false
			case "color":
				// a plain box (a range keeps its thumb: paintRange)
				return replButton, true
			}
		}
		switch n.InputType() {
		case "hidden":
			return 0, false
		case "checkbox":
			return replCheckbox, true
		case "radio":
			return replRadio, true
		case "submit", "button", "reset":
			return replButton, true
		case "range":
			return replRange, true
		case "color":
			return replColor, true
		case "file":
			return replFile, true
		case "image":
			return replImage, true
		}
		return replTextInput, true
	}
	return 0, false
}

func (bd *builder) initReplaced(b *Box, k replKind) {
	n := b.Node
	r := &replaced{kind: k}
	b.repl = r
	switch k {
	case replImage:
		src, _ := n.GetAttribute("src")
		if n.IsHTMLElement("img") {
			if ss, ok := n.GetAttribute("srcset"); ok && strings.TrimSpace(src) == "" {
				src = firstSrcset(ss)
			}
		}
		r.alt, _ = n.GetAttribute("alt")
		if _, hasAlt := n.GetAttribute("alt"); !hasAlt {
			r.alt = "\x00" // marker: no alt attribute
		}
		r.url = n.ResolveURLAttr("src")
		if r.url == "" {
			r.url = strings.TrimSpace(src)
		}
		bd.loadImage(b, n, r.url)
	case replVideo:
		// the media's size (once its metadata is known) wins over the
		// poster's; frames are read at paint time (MediaProvider)
		if mp, ok := bd.t.res.(MediaProvider); ok {
			if w, h := mp.MediaSize(n); w > 0 && h > 0 {
				r.vidW, r.vidH = float64(w), float64(h)
			}
		}
		if p, ok := n.GetAttribute("poster"); ok && strings.TrimSpace(p) != "" {
			u := n.ResolveURLAttr("poster")
			if u == "" {
				u = strings.TrimSpace(p)
			}
			bd.loadImage(b, n, u)
		}
	default:
		r.label, r.isPlace = controlLabel(n, k)
	}
	r.dom = replDOM(n, k) // incremental.go
}

// isControl reports the replaced kinds of form controls: what the builder
// reads of them is their attributes and controlLabel (their value,
// checkedness and selectedness are read again when painting).
func isControl(k replKind) bool {
	switch k {
	case replTextInput, replCheckbox, replRadio, replButton, replRange, replColor, replFile, replSelect,
		replTextarea, replMeter, replProgress:
		return true
	}
	return false
}

// controlLabel returns the text a form control of kind k shows (its
// label) and whether it is the placeholder.
func controlLabel(n *dom.Node, k replKind) (string, bool) {
	switch k {
	case replButton:
		v, ok := n.GetAttribute("value")
		if !ok {
			switch n.InputType() {
			case "submit":
				v = "Submit"
			case "reset":
				v = "Reset"
			}
		}
		return v, false
	case replTextInput:
		v := n.EditText()
		if v == "" {
			if p, ok := n.GetAttribute("placeholder"); ok {
				return strings.ReplaceAll(p, "\n", ""), true
			}
		} else if n.InputType() == "password" {
			v = strings.Repeat("\u25cf", len([]rune(v)))
		}
		return v, false
	case replTextarea:
		v := n.Value()
		if v == "" {
			if p, ok := n.GetAttribute("placeholder"); ok {
				return p, true
			}
		}
		return v, false
	case replSelect:
		if opt := n.SelectedOption(); opt != nil {
			return opt.OptionText(), false
		}
	case replFile:
		if s, ok := n.UserData(FileLabelKey).(string); ok && s != "" {
			return s, false
		}
		return noFileLabel, false
	}
	return "", false
}

// FileLabelKey is the dom user-data key of the label a file input shows
// after a selection (a string such as "notes.txt" or "3 files", set by
// whoever keeps the selection: webapi.SetInputFiles). Absent or "" means
// nothing is selected. Change it with a Document.BumpVersion so the box
// is rebuilt.
const FileLabelKey = "layout.filelabel"

// noFileLabel is a file input's label with nothing selected. The control
// is sized for it whatever the selection, as in Blink, so choosing a file
// does not move the page; longer labels are clipped.
const noFileLabel = "No file chosen"

// controlMatches reports whether the replaced box b of form control n
// is what initReplaced would build now (the builder's subtree reuse,
// prebuild.go).
func controlMatches(n *dom.Node, b *Box) bool {
	r := b.repl
	if r == nil || !isControl(r.kind) {
		return false
	}
	l, p := controlLabel(n, r.kind)
	return l == r.label && p == r.isPlace && replDOM(n, r.kind) == r.dom
}

func firstSrcset(s string) string {
	for _, part := range strings.Split(s, ",") {
		f := strings.Fields(part)
		if len(f) > 0 {
			return f[0]
		}
	}
	return ""
}

// ElementImageProvider is optionally implemented by a resource.Provider
// that loads <img> elements itself (the engine: srcset/<picture>
// selection, crossorigin request modes, the HTML current/pending request
// pair). Layout then shows the element's current image instead of
// guessing a URL from its attributes, and never asks for that guess (which
// could start a fetch of the wrong srcset candidate or a duplicate no-cors
// request).
type ElementImageProvider interface {
	// ElementImage returns the image of n's current request: a raster
	// image or an SVG document, or neither while it is loading or broken.
	// handled is false if the provider does not manage n (layout then
	// asks Image/SVGImage for the element's URL).
	ElementImage(n *dom.Node) (img image.Image, svgDoc *dom.Document, handled bool)
}

// elementImage asks res for the current image of an <img> element.
func elementImage(res resource.Provider, n *dom.Node) (image.Image, *dom.Document, bool) {
	if n == nil || !n.IsHTMLElement("img") {
		return nil, nil, false
	}
	ep, ok := res.(ElementImageProvider)
	if !ok {
		return nil, nil, false
	}
	return ep.ElementImage(n)
}

// ElementImageLoadingProvider is optionally implemented by an
// ElementImageProvider: ElementImageLoading reports that n has no image
// yet because its current request is still loading (or a lazy image's
// load is deferred), as opposed to broken (failed, blocked, no source).
// Chromium lays out and paints such an image as empty, without its alt
// text; only a broken image shows the alt text.
type ElementImageLoadingProvider interface {
	ElementImageLoading(n *dom.Node) bool
}

// elementImageLoading asks res whether the image of an <img> element is
// still loading.
func elementImageLoading(res resource.Provider, n *dom.Node) bool {
	lp, ok := res.(ElementImageLoadingProvider)
	return ok && n != nil && lp.ElementImageLoading(n)
}

func (bd *builder) loadImage(b *Box, n *dom.Node, url string) {
	r := b.repl
	none := b.Style != nil && b.Style.ImageOrientation == css.ImageOrientationNone
	if img, doc, ok := elementImage(bd.t.res, n); ok {
		switch {
		case img != nil:
			r.img = resource.ImageForOrientation(bd.t.res, n, url, img, none)
		case doc != nil:
			r.svgDoc = doc
		default:
			r.broken = true
			r.pending = elementImageLoading(bd.t.res, n)
		}
		return
	}
	if url == "" {
		r.broken = true
		return
	}
	if strings.HasSuffix(strings.ToLower(strings.SplitN(url, "?", 2)[0]), ".svg") || strings.HasPrefix(url, "data:image/svg") {
		if doc, ok := bd.t.res.SVGImage(url); ok && doc != nil {
			r.svgDoc = doc
			return
		}
	}
	img, ok := bd.t.res.Image(n, url)
	if !ok || img == nil {
		if doc, ok := bd.t.res.SVGImage(url); ok && doc != nil {
			r.svgDoc = doc
			return
		}
		r.broken = true
		return
	}
	r.img = resource.ImageForOrientation(bd.t.res, n, url, img, none)
}

// natural computes the natural size of a replaced box (content box).
func (l *lctx) natural(b *Box) *replaced {
	r := b.repl
	if r.sized {
		return r
	}
	r.sized = true
	cs := b.Style
	f := l.font(cs)
	charW := f.zeroW
	if charW <= 0 {
		charW = f.size * 0.55
	}
	lineH := f.normalLineHeight()
	set := func(w, h float64) {
		r.natW, r.natH, r.hasW, r.hasH = w, h, true, true
		if h > 0 {
			r.ratio = w / h
		}
	}
	n := b.Node
	switch r.kind {
	case replImage:
		if r.img != nil {
			bb := r.img.Bounds()
			w, h := float64(bb.Dx()), float64(bb.Dy())
			// a srcset candidate's density (2x: half the pixel size)
			if dp, ok := l.res.(resource.ImageDensityProvider); ok && n != nil {
				if d := dp.ImageDensity(n); d > 0 && d != 1 && !math.IsInf(d, 0) {
					w, h = w/d, h/d
				}
			}
			set(w, h)
		} else if r.svgDoc != nil {
			w, h, ratio, ok := 0.0, 0.0, 0.0, false
			if SVGIntrinsicSize != nil {
				if root := r.svgDoc.DocumentElement(); root != nil {
					w, h, ratio, ok = SVGIntrinsicSize(root, nil)
				}
			}
			if ok && w > 0 && h > 0 {
				set(w, h)
			} else {
				r.ratio = ratio
				if w > 0 {
					r.natW, r.hasW = w, true
				}
				if h > 0 {
					r.natH, r.hasH = h, true
				}
				if !r.hasW && !r.hasH && r.ratio == 0 {
					set(300, 150)
				}
			}
		} else {
			// broken image: alt text box (or nothing); still loading:
			// nothing (Chromium: 0x0, alt text not shown)
			if r.pending {
				set(0, 0)
			} else if r.alt != "" && r.alt != "\x00" {
				w := l.measure(cs, r.alt)
				set(w+(16+4), math.Max(lineH, 16))
			} else if r.alt == "\x00" {
				set(16, 16)
			} else {
				set(0, 0)
			}
			r.ratio = 0
		}
	case replCanvas:
		w := float64(attrInt(n, "width", 300, 0, 1<<20))
		h := float64(attrInt(n, "height", 150, 0, 1<<20))
		set(w, h)
	case replSVG:
		w, h, ratio, ok := 0.0, 0.0, 0.0, false
		if SVGIntrinsicSize != nil {
			w, h, ratio, ok = SVGIntrinsicSize(n, l.r)
		} else {
			w, h, ratio, ok = svgAttrSize(n)
		}
		r.ratio = ratio
		if ok && w > 0 {
			r.natW, r.hasW = w, true
		}
		if ok && h > 0 {
			r.natH, r.hasH = h, true
		}
		if r.hasW && r.hasH && r.natH > 0 {
			r.ratio = r.natW / r.natH
		}
		if !r.hasW && !r.hasH && r.ratio == 0 {
			set(300, 150)
			r.ratio = 0
		}
	case replVideo:
		set(300, 150)
		if r.vidW > 0 && r.vidH > 0 {
			set(r.vidW, r.vidH)
		} else if r.img != nil {
			bb := r.img.Bounds()
			set(float64(bb.Dx()), float64(bb.Dy()))
		} else if r.svgDoc != nil && SVGIntrinsicSize != nil {
			if root := r.svgDoc.DocumentElement(); root != nil {
				if w, h, _, ok := SVGIntrinsicSize(root, nil); ok && w > 0 && h > 0 {
					set(w, h)
				}
			}
		}
	case replIframe:
		set(300, 150)
		r.ratio = 0 // iframes have a default size but no natural ratio
	case replEmbed:
		set(300, 150)
	case replAudio:
		set(300, 54)
		r.ratio = 0
	case replCheckbox, replRadio:
		set(13, 13)
	case replRange:
		set(129, 16)
		r.ratio = 0
	case replColor:
		set(44, 23)
		r.ratio = 0
	case replTextInput:
		// size applies to the text-like types only, and 0 is invalid
		// (both fall back to 20, as in Chromium)
		size := 20
		switch n.InputType() {
		case "text", "search", "url", "tel", "email", "password":
			if v := attrInt(n, "size", 20, 0, 1000); v > 0 {
				size = v
			}
		}
		set(math.Round(float64(size)*charW*0.98), lineH)
		r.ratio = 0
	case replButton:
		w := l.measure(cs, r.label)
		if v, ok := fc.Length(cs.TextIndent.Length, 0); ok && v == v && r.label != "" {
			// the label's text-indent counts (text-indent:-9999px
			// image replacement leaves only the padding, as in Blink)
			w = math.Max(0, w+math.Max(v, -1e6))
		}
		set(w, lineH)
		r.ratio = 0
	case replFile:
		w := l.measure(cs, "Choose File") + 16 + 6 + l.measure(cs, noFileLabel)
		set(w, lineH+4)
		r.ratio = 0
	case replSelect:
		w := 0.0
		for _, o := range n.Options() {
			w = math.Max(w, l.measure(cs, o.OptionText()))
		}
		rows := 1
		if n.HasAttribute("multiple") {
			rows = 4
		}
		if v := attrInt(n, "size", 0, 0, 1000); v > 1 {
			rows = v
		}
		if cs.Appearance == css.AppearanceNone {
			set(w, lineH*float64(rows)+2) // no room for the native arrow
		} else {
			set(w+20, lineH*float64(rows)+2)
		}
		r.ratio = 0
	case replTextarea:
		cols := attrInt(n, "cols", 20, 1, 10000)
		rows := attrInt(n, "rows", 2, 1, 10000)
		set(math.Round(float64(cols)*charW)+15, l.lineHeight(cs, f)*float64(rows))
		r.ratio = 0
	case replMeter:
		set(80, 16)
		r.ratio = 0
	case replProgress:
		set(160, 16)
		r.ratio = 0
	}
	return r
}

func svgAttrSize(n *dom.Node) (w, h, ratio float64, ok bool) {
	parse := func(name string) float64 {
		v, has := n.GetAttribute(name)
		if !has {
			return 0
		}
		l, ok := css.ParseLength(strings.TrimSpace(v))
		if !ok {
			if f, ok2 := css.ParseLength(strings.TrimSpace(v) + "px"); ok2 {
				l = f
			} else {
				return 0
			}
		}
		if l.Unit == css.UnitPercent {
			return 0
		}
		return l.ResolvePx(0)
	}
	w, h = parse("width"), parse("height")
	if vb, has := n.GetAttribute("viewBox"); has {
		f := strings.FieldsFunc(vb, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
		if len(f) == 4 {
			var v [4]float64
			good := true
			for i := range f {
				l, ok := css.ParseLength(f[i] + "px")
				if !ok {
					good = false
					break
				}
				v[i] = l.Value
			}
			if good && v[2] > 0 && v[3] > 0 {
				ratio = v[2] / v[3]
			}
		}
	}
	if w > 0 && h > 0 {
		ratio = w / h
	}
	return w, h, ratio, w > 0 || h > 0 || ratio > 0
}
