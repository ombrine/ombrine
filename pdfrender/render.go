// Package pdfrender draws PDF pages (parsed by browser/pdfread) onto a
// gfx canvas and extracts their text with positions.
//
// Coverage: all content-stream operators (paths, painting with both fill
// rules, clipping, text with Type 1, CFF, TrueType, OpenType, Type 3 and
// CID-keyed fonts, inline and XObject images, form XObjects, shadings
// 1-7, tiling and shading patterns, transparency groups, soft masks,
// blend modes and constant alpha), annotation appearance streams, and
// text extraction for selection and search.
//
// Hostile input: every task runs against a pdfread.Budget that charges
// content operators (including those of forms, patterns, Type 3 glyphs
// and soft masks), decoded bytes, image pixels and font loads, and that
// can be interrupted. Recursion through forms, patterns, Type 3 glyphs
// and soft masks is bounded by maxDepth. Every exported entry point
// recovers panics.
package pdfrender

import (
	"container/list"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"sync"
	"weak"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/pdfread"
)

// maxDepth bounds nesting of forms, patterns, Type 3 glyphs, soft masks
// and annotation appearances.
const maxDepth = 12

// MaxRenderPixels bounds the size of one rendered page bitmap.
const MaxRenderPixels = 64 << 20

// Options configures a Renderer.
type Options struct {
	// Fonts provides substitutes for fonts that are not embedded. nil
	// uses text.NewFontDB() lazily.
	Fonts *text.FontDB
	// Memory, when set, is charged for the parsed fonts and decoded
	// images the renderer caches (both caches also have their own caps).
	Memory Memory
}

// Renderer renders the pages of one document. Its methods are safe for
// concurrent use (several pages may render at once); parsed fonts are
// shared between renders.
type Renderer struct {
	doc  *pdfread.Document
	opts Options

	mu        sync.Mutex
	fonts     map[pdfread.Object]*pdfFont // keyed by Ref (or the dict pointer for direct fonts)
	fontLRU   *list.List                  // cached fonts, most recently used first (fontcache.go)
	fontBytes int64
	progs     map[progKey]weak.Pointer[fontProgram]

	ocOnce sync.Once
	ocOff  map[pdfread.Ref]bool // optional content groups off by default (optcontent.go)
	fdb    *text.FontDB
	imgs   *imageCache

	formFonts     map[string]*formFont // fonts prepared for form appearances (formfont.go)
	formFontBytes int64
}

// New returns a renderer for doc.
func New(doc *pdfread.Document, opts Options) *Renderer {
	ic := newImageCache(96 << 20)
	ic.mem = opts.Memory
	return &Renderer{doc: doc, opts: opts, fonts: map[pdfread.Object]*pdfFont{}, fontLRU: list.New(),
		progs: map[progKey]weak.Pointer[fontProgram]{}, imgs: ic}
}

// Document returns the renderer's document.
func (r *Renderer) Document() *pdfread.Document { return r.doc }

func (r *Renderer) fontDB() *text.FontDB {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fdb == nil {
		if r.opts.Fonts != nil {
			r.fdb = r.opts.Fonts
		} else {
			r.fdb = text.NewFontDB()
		}
	}
	return r.fdb
}

// RenderOptions configures one page render.
type RenderOptions struct {
	// Scale is device pixels per PDF point (1/72 inch), default 1.
	Scale float64
	// Rotate is an extra clockwise rotation in degrees (multiple of 90)
	// added to the page's /Rotate.
	Rotate int
	// Budget bounds the work; nil uses a fresh default budget.
	Budget *pdfread.Budget
	// NoAnnotations skips annotation appearance streams.
	NoAnnotations bool
	// Print renders annotations as for printing (Print flag) rather
	// than for viewing.
	Print bool
	// Background is painted first (zero value: opaque white).
	Background color.Color
	// Transparent leaves the background transparent.
	Transparent bool
	// Appearance, when set, may replace the normal appearance of a
	// widget annotation (by its reference): filled-in form fields
	// (pdfform). nil keeps the document's appearance.
	Appearance func(annot pdfread.Ref) *pdfread.Stream
}

// PageGeometry describes a page as displayed: its size in points after
// cropping and rotation, and the matrix from default user space to that
// rotated, top-left-origin point space.
type PageGeometry struct {
	W, H   float64
	Rotate int
	Matrix geom.Matrix // user space -> display points (y down)
}

// Geometry returns page i's display geometry for an extra rotation.
func (r *Renderer) Geometry(i int, extraRotate int) (PageGeometry, error) {
	p, err := r.doc.Page(i)
	if err != nil {
		return PageGeometry{}, err
	}
	return pageGeometry(p, extraRotate), nil
}

func pageGeometry(p *pdfread.Page, extra int) PageGeometry {
	cb := p.CropBox
	u := p.UserUnit
	rot := ((p.Rotate+extra)%360 + 360) % 360 / 90 * 90
	w, h := cb.W()*u, cb.H()*u
	flip := geom.Matrix{A: u, D: -u, E: -cb.X0 * u, F: cb.Y1 * u}
	var rm geom.Matrix
	g := PageGeometry{Rotate: rot}
	switch rot {
	case 90:
		rm = geom.Matrix{A: 0, B: 1, C: -1, D: 0, E: h, F: 0}
		g.W, g.H = h, w
	case 180:
		rm = geom.Matrix{A: -1, D: -1, E: w, F: h}
		g.W, g.H = w, h
	case 270:
		rm = geom.Matrix{A: 0, B: -1, C: 1, D: 0, E: 0, F: w}
		g.W, g.H = h, w
	default:
		rm = geom.Identity
		g.W, g.H = w, h
	}
	g.Matrix = rm.Mul(flip)
	return g
}

// RenderPage renders page i into a new bitmap. On a budget error or an
// interruption the partial bitmap is returned with the error.
func (r *Renderer) RenderPage(i int, o RenderOptions) (img *image.RGBA, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("pdf: render panic: %v", rec)
		}
	}()
	p, err := r.doc.Page(i)
	if err != nil {
		return nil, err
	}
	if !(o.Scale > 0) || o.Scale > 64 {
		o.Scale = 1
	}
	g := pageGeometry(p, o.Rotate)
	w := int(math.Ceil(g.W*o.Scale - 0.01))
	h := int(math.Ceil(g.H*o.Scale - 0.01))
	if w < 1 || h < 1 || int64(w)*int64(h) > MaxRenderPixels || w > 1<<15 || h > 1<<15 {
		return nil, errors.New("pdf: page bitmap too large")
	}
	img = image.NewRGBA(image.Rect(0, 0, w, h))
	c := gfx.NewCanvas(img)
	if !o.Transparent {
		bg := o.Background
		if bg == nil {
			bg = color.White
		}
		c.FillRect(geom.RectXYWH(0, 0, float64(w), float64(h)), gfx.Solid(color.NRGBAModel.Convert(bg).(color.NRGBA)))
	}
	m := geom.Scale(o.Scale, o.Scale).Mul(g.Matrix)
	err = r.renderPage(c, p, m, o, nil)
	return img, err
}

// RenderPageTo renders page i onto c with m mapping default user space
// to c's device space (see Geometry). The background is not painted.
func (r *Renderer) RenderPageTo(c *gfx.Canvas, i int, m geom.Matrix, o RenderOptions) (err error) {
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("pdf: render panic: %v", rec)
		}
	}()
	p, err := r.doc.Page(i)
	if err != nil {
		return err
	}
	return r.renderPage(c, p, m, o, nil)
}

func (r *Renderer) renderPage(c *gfx.Canvas, p *pdfread.Page, m geom.Matrix, o RenderOptions, tc *textCollector) error {
	b := o.Budget
	if b == nil {
		b = &pdfread.Budget{}
	}
	content, cerr := r.doc.Contents(p, b)
	if cerr != nil && (errors.Is(cerr, pdfread.ErrBudget) || errors.Is(cerr, pdfread.ErrInterrupted)) {
		return cerr
	}
	in := newInterp(r, c, b, m, tc)
	if c != nil {
		c.SetInterrupt(func() bool { return b.Err() != nil })
		defer c.SetInterrupt(nil)
		c.Save()
		// clip to the crop box
		cb := p.CropBox
		c.SetTransform(m)
		clip := gfx.NewPath()
		clip.Rect(cb.X0, cb.Y0, cb.W(), cb.H())
		c.ClipPath(clip, gfx.NonZero)
		defer c.Restore()
	}
	err := in.run(content, p.Resources)
	if c != nil {
		for in.gs.layers > 0 { // soft masks set outside any q/Q
			c.PopLayer()
			in.gs.layers--
		}
	}
	if err == nil && !o.NoAnnotations && tc == nil {
		err = r.drawAnnotations(in, p, o.Print, o.Appearance)
	}
	if err == nil && cerr != nil {
		// damaged content: the render is still useful
		err = nil
	}
	return err
}
