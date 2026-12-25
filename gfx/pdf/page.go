package pdf

import (
	"fmt"
	"image"
	"image/color"
	"math"
	"strings"

	"browser/gfx"
	"browser/internal/geom"
)

// Page is a page being drawn. Its canvas (Canvas) forwards drawing to it;
// End writes it.
type Page struct {
	d        *Document
	ref      ref
	index    int
	wPt, hPt float64
	wPx, hPx float64
	dead     bool // over MaxPages or after Close: drawing is dropped
	ended    bool

	canvas *gfx.Canvas
	root   *stream
	cur    *stream
	depth  int // open layers

	links []link
}

type link struct {
	r    geom.Rect // CSS px
	uri  string
	dest string
}

// stream is a content stream: the page's, or a layer's form XObject.
type stream struct {
	buf    []byte
	res    resources
	parent *stream
	isPage bool
	full   bool // over maxPageContent: further operations are dropped

	// clips
	base   *gfx.VectorClip // clip in force where the stream is painted
	groups []clipGroup     // emitted q levels with their clips

	// layer
	opts    gfx.LayerOptions
	pushSt  gfx.VectorState
	dropped bool // nested too deep or failed: content discarded
}

type clipGroup struct {
	clips []*gfx.VectorClip
}

// resources of a content stream, by resource name.
type resources struct {
	font, xobj, gs, sh map[string]ref
}

func (r *resources) add(kind byte, name string, rf ref) {
	var m *map[string]ref
	switch kind {
	case 'F':
		m = &r.font
	case 'X':
		m = &r.xobj
	case 'G':
		m = &r.gs
	case 'S':
		m = &r.sh
	}
	if *m == nil {
		*m = map[string]ref{}
	}
	(*m)[name] = rf
}

func (r *resources) dict() string {
	var b strings.Builder
	b.WriteString("<<")
	for _, kv := range []struct {
		k string
		m map[string]ref
	}{{"Font", r.font}, {"XObject", r.xobj}, {"ExtGState", r.gs}, {"Shading", r.sh}} {
		if len(kv.m) == 0 {
			continue
		}
		b.WriteString("/" + kv.k + "<<")
		for _, n := range sortedKeys(kv.m) {
			fmt.Fprintf(&b, "/%s %s", n, kv.m[n])
		}
		b.WriteString(">>")
	}
	b.WriteString(">>")
	return b.String()
}

const maxLayerNesting = 24

// maxTargetPixels bounds the canvas target of a page (see Canvas).
const maxTargetPixels = 4096 * 4096

func (p *Page) init() {
	p.wPx, p.hPx = p.wPt/pxToPt, p.hPt/pxToPt
	p.root = &stream{isPage: true}
	p.cur = p.root
	// device space: CSS px, origin at the top left
	p.root.buf = fmt.Appendf(p.root.buf, "%s 0 0 %s 0 %s cm\n", fnum(pxToPt), fnum(-pxToPt), fnum(p.hPt))
}

// Size returns the page size in CSS px.
func (p *Page) Size() (w, h float64) { return p.wPx, p.hPx }

// Canvas returns the page's vector-mode canvas: device space is CSS px
// (1 px = 0.75 pt) with the origin at the top left of the page. The same
// canvas is returned on every call.
func (p *Page) Canvas() *gfx.Canvas {
	if p.canvas == nil {
		w := int(math.Ceil(p.wPx))
		h := int(math.Ceil(p.hPx))
		// The canvas needs a target for its bounds (clip, culling); in
		// vector mode nothing is drawn into it, so always use a 1-row
		// stride-0 buffer rather than allocating a full page RGBA bitmap.
		img := &image.RGBA{Pix: make([]uint8, 4*max(w, 1)), Stride: 0, Rect: image.Rect(0, 0, w, h)}
		c := gfx.NewCanvas(img)
		c.SetVectorSink(p)
		p.canvas = c
	}
	return p.canvas
}

// AddLink makes r (CSS px of the page) a link to uri. Only http, https,
// mailto, ftp, tel and file URIs are kept (never javascript: or data:).
func (p *Page) AddLink(r geom.Rect, uri string) {
	if p.dead || p.ended || len(p.links) >= maxLinks || len(uri) > 8192 || !finiteRect(r) || r.Empty() {
		return
	}
	scheme := ""
	if i := strings.IndexByte(uri, ':'); i > 0 {
		scheme = strings.ToLower(uri[:i])
	}
	switch scheme {
	case "http", "https", "mailto", "ftp", "tel", "file":
	default:
		return
	}
	p.links = append(p.links, link{r: r, uri: uri})
}

// AddInternalLink makes r (CSS px) a link to the named destination name
// (Document.AddDestination).
func (p *Page) AddInternalLink(r geom.Rect, name string) {
	if p.dead || p.ended || len(p.links) >= maxLinks || name == "" || len(name) > 1024 || !finiteRect(r) || r.Empty() {
		return
	}
	p.links = append(p.links, link{r: r, dest: name})
}

func finiteRect(r geom.Rect) bool {
	return finite(r.Min.X) && finite(r.Min.Y) && finite(r.Max.X) && finite(r.Max.Y)
}

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// End finishes the page and writes it. Drawing after End is ignored.
func (p *Page) End() error {
	if p.ended {
		return p.d.err
	}
	for p.cur != p.root {
		p.PopLayer()
	}
	p.ended = true
	if p.d.cur == p {
		p.d.cur = nil
	}
	if p.dead {
		return p.d.err
	}
	d := p.d
	s := p.root
	s.closeClips()
	contents := d.newStream("", s.buf, "")
	var annots []ref
	for _, l := range p.links {
		r := l.r.Intersect(geom.Rect{Max: geom.Pt(p.wPx, p.hPx)})
		if r.Empty() {
			continue
		}
		rect := fmt.Sprintf("[%s %s %s %s]", fnum(r.Min.X*pxToPt), fnum(p.hPt-r.Max.Y*pxToPt), fnum(r.Max.X*pxToPt), fnum(p.hPt-r.Min.Y*pxToPt))
		var a string
		if l.dest != "" {
			a = fmt.Sprintf("<</Type/Annot/Subtype/Link/Rect%s/Border[0 0 0]/Dest%s>>", rect, pdfName(l.dest))
		} else {
			a = fmt.Sprintf("<</Type/Annot/Subtype/Link/Rect%s/Border[0 0 0]/A<</Type/Action/S/URI/URI%s>>>>", rect, pdfLiteral(l.uri))
		}
		annots = append(annots, d.newObj(a))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<</Type/Page/Parent %s/MediaBox[0 0 %s %s]/Contents %s/Resources%s", d.pagesRef, fnum(p.wPt), fnum(p.hPt), contents, s.res.dict())
	b.WriteString("/Group<</S/Transparency/CS/DeviceRGB>>")
	if len(annots) > 0 {
		b.WriteString("/Annots[")
		for _, a := range annots {
			b.WriteString(a.String() + " ")
		}
		b.WriteString("]")
	}
	b.WriteString(">>")
	d.writeObj(p.ref, b.String())
	p.root = nil
	p.cur = nil
	return d.err
}

// ---- content emission ----

func (s *stream) printf(format string, args ...any) {
	if s.full {
		return
	}
	s.buf = fmt.Appendf(s.buf, format, args...)
	s.checkSize()
}

func (s *stream) checkSize() {
	if len(s.buf) > maxPageContent {
		s.full = true
	}
}

func (s *stream) nums(vs ...float64) {
	for _, v := range vs {
		s.buf = appendNum(s.buf, v)
	}
}

// closeClips pops every emitted clip level.
func (s *stream) closeClips() {
	for range s.groups {
		s.buf = append(s.buf, "Q\n"...)
	}
	s.groups = nil
}

// setClip makes the emitted clip state of s match chain c.
func (s *stream) setClip(c *gfx.VectorClip, page *Page) {
	// nodes above the stream's base, outermost first
	var want []*gfx.VectorClip
	found := s.base == nil
	for n := c; n != nil; n = n.Parent {
		if n == s.base {
			found = true
			break
		}
		want = append(want, n)
	}
	if !found {
		// the base is not in the chain (unbalanced state): apply all
		want = want[:0]
		for n := c; n != nil; n = n.Parent {
			want = append(want, n)
		}
	}
	for i, j := 0, len(want)-1; i < j; i, j = i+1, j-1 {
		want[i], want[j] = want[j], want[i]
	}
	// common prefix with the emitted clips
	k := 0
	emitted := 0
	ok := true
	for _, g := range s.groups {
		for _, n := range g.clips {
			if ok && k < len(want) && want[k] == n {
				k++
			} else {
				ok = false
			}
			emitted++
		}
	}
	if emitted == k && k == len(want) {
		return
	}
	for emitted > k && len(s.groups) > 0 {
		g := s.groups[len(s.groups)-1]
		s.groups = s.groups[:len(s.groups)-1]
		emitted -= len(g.clips)
		s.buf = append(s.buf, "Q\n"...)
	}
	if emitted < len(want) {
		g := clipGroup{clips: append([]*gfx.VectorClip(nil), want[emitted:]...)}
		s.buf = append(s.buf, "q\n"...)
		for _, n := range g.clips {
			if n.Rect && page != nil && coversPage(n, page) {
				continue
			}
			s.path(n.Path, n.CTM)
			if n.Rule == gfx.EvenOdd {
				s.buf = append(s.buf, "W* n\n"...)
			} else {
				s.buf = append(s.buf, "W n\n"...)
			}
		}
		s.groups = append(s.groups, g)
	}
	s.checkSize()
}

// coversPage reports whether rectangle clip n contains the whole page.
func coversPage(n *gfx.VectorClip, p *Page) bool {
	m := n.CTM
	if m.B != 0 || m.C != 0 {
		return false
	}
	r := m.TransformRect(n.Path.Bounds())
	return r.Min.X <= 0 && r.Min.Y <= 0 && r.Max.X >= p.wPx && r.Max.Y >= p.hPx
}

// path emits p transformed by m (into device space).
func (s *stream) path(p *gfx.Path, m geom.Matrix) {
	if p == nil || s.full {
		return
	}
	var cur, start geom.Point
	open := false
	p.Iterate(func(v gfx.Verb, pts []geom.Point) {
		switch v {
		case gfx.VerbMoveTo:
			q := m.Apply(pts[0])
			s.nums(q.X, q.Y)
			s.buf = append(s.buf, "m\n"...)
			cur, start, open = pts[0], pts[0], true
		case gfx.VerbLineTo:
			q := m.Apply(pts[0])
			s.nums(q.X, q.Y)
			s.buf = append(s.buf, "l\n"...)
			cur = pts[0]
		case gfx.VerbQuadTo:
			c1 := cur.Add(pts[0].Sub(cur).Mul(2.0 / 3))
			c2 := pts[1].Add(pts[0].Sub(pts[1]).Mul(2.0 / 3))
			a, b, e := m.Apply(c1), m.Apply(c2), m.Apply(pts[1])
			s.nums(a.X, a.Y, b.X, b.Y, e.X, e.Y)
			s.buf = append(s.buf, "c\n"...)
			cur = pts[1]
		case gfx.VerbCubicTo:
			a, b, e := m.Apply(pts[0]), m.Apply(pts[1]), m.Apply(pts[2])
			s.nums(a.X, a.Y, b.X, b.Y, e.X, e.Y)
			s.buf = append(s.buf, "c\n"...)
			cur = pts[2]
		case gfx.VerbClose:
			if open {
				s.buf = append(s.buf, "h\n"...)
			}
			cur = start
		}
	})
	s.checkSize()
}

// ---- colors and graphics states ----

// solidColor returns the straight-alpha color of a solid paint.
func solidColor(p gfx.Paint) (color.NRGBA, bool) {
	switch v := p.(type) {
	case nil:
		return color.NRGBA{0, 0, 0, 255}, true
	case gfx.Solid:
		return color.NRGBA(v), true
	case color.NRGBA:
		return v, true
	case color.RGBA:
		if v.A == 0 {
			return color.NRGBA{}, true
		}
		un := func(c uint8) uint8 {
			x := (uint32(c)*255 + uint32(v.A)/2) / uint32(v.A)
			if x > 255 {
				x = 255
			}
			return uint8(x)
		}
		return color.NRGBA{un(v.R), un(v.G), un(v.B), v.A}, true
	case color.Color:
		return color.NRGBAModel.Convert(v).(color.NRGBA), true
	}
	return color.NRGBA{}, false
}

func (s *stream) fillColor(c color.NRGBA) {
	s.buf = appendNum(s.buf, float64(c.R)/255)
	s.buf = appendNum(s.buf, float64(c.G)/255)
	s.buf = appendNum(s.buf, float64(c.B)/255)
	s.buf = append(s.buf, "rg\n"...)
}

func (s *stream) strokeColor(c color.NRGBA) {
	s.buf = appendNum(s.buf, float64(c.R)/255)
	s.buf = appendNum(s.buf, float64(c.G)/255)
	s.buf = appendNum(s.buf, float64(c.B)/255)
	s.buf = append(s.buf, "RG\n"...)
}

// blendMode maps a canvas operator to a PDF blend mode ("" for
// source-over and operators PDF cannot express).
func blendMode(op gfx.CompositeOp) string {
	switch op {
	case gfx.Multiply:
		return "Multiply"
	case gfx.Screen:
		return "Screen"
	case gfx.Overlay:
		return "Overlay"
	case gfx.Darken:
		return "Darken"
	case gfx.Lighten:
		return "Lighten"
	case gfx.ColorDodge:
		return "ColorDodge"
	case gfx.ColorBurn:
		return "ColorBurn"
	case gfx.HardLight:
		return "HardLight"
	case gfx.SoftLight:
		return "SoftLight"
	case gfx.Difference:
		return "Difference"
	case gfx.Exclusion:
		return "Exclusion"
	case gfx.Hue:
		return "Hue"
	case gfx.Saturation:
		return "Saturation"
	case gfx.Color:
		return "Color"
	case gfx.Luminosity:
		return "Luminosity"
	}
	return ""
}

// skipOp reports operators whose result cannot be approximated by
// painting over the page (they need the backdrop): the operation is
// dropped.
func skipOp(op gfx.CompositeOp) bool {
	switch op {
	case gfx.DestinationOver, gfx.DestinationIn, gfx.DestinationOut, gfx.DestinationAtop, gfx.Clear:
		return true
	}
	return false
}

// gstate selects an ExtGState with fill alpha ca, stroke alpha CA, blend
// mode bm and soft mask smask (a ref, 0 = none) in s.
func (s *stream) gstate(d *Document, ca, CA float64, bm string, smask ref) {
	ca, CA = clamp01(ca), clamp01(CA)
	if ca >= 1 && CA >= 1 && bm == "" && smask == 0 {
		return
	}
	key := fmt.Sprintf("<</Type/ExtGState/ca %s/CA %s", fnum(ca), fnum(CA))
	if bm != "" {
		key += "/BM/" + bm
	}
	if smask != 0 {
		key += "/SMask " + smask.String()
	}
	key += ">>"
	r, ok := d.gstates[key]
	if !ok {
		if len(d.gstates) > 100000 {
			return
		}
		r = d.newObj(key)
		d.gstates[key] = r
	}
	name := fmt.Sprintf("G%d", r)
	s.res.add('G', name, r)
	s.printf("/%s gs\n", name)
}

func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ---- VectorSink ----

// op runs one drawing operation on the current stream under recover.
func (p *Page) op(st *gfx.VectorState, fn func(s *stream)) {
	if p.dead || p.ended || p.cur == nil || p.cur.full || p.cur.dropped || st == nil {
		return
	}
	if skipOp(st.Op) || !(st.Alpha > 0) {
		return
	}
	s := p.cur
	n := len(s.buf)
	ng := len(s.groups)
	func() {
		defer func() {
			if r := recover(); r != nil {
				// drop the operation: restore the stream as it was before
				// fn, keeping setClip's q/Q (its pops cannot be undone in
				// s.groups, so its output must stay to match them)
				s.buf = s.buf[:n]
				if len(s.groups) > ng {
					s.groups = s.groups[:ng]
				}
			}
		}()
		s.setClip(st.Clip, p)
		n, ng = len(s.buf), len(s.groups)
		fn(s)
	}()
	s.checkSize()
}

// Fill implements gfx.VectorSink.
func (p *Page) Fill(path *gfx.Path, rule gfx.FillRule, paint gfx.Paint, st *gfx.VectorState) {
	if path.Empty() {
		return
	}
	p.op(st, func(s *stream) {
		if st.Shadow.Color != nil && shadowActive(st.Shadow) {
			p.shadow(s, st, st.CTM.TransformRect(path.Bounds()), func(c *gfx.Canvas) { c.Fill(path, rule, paint) })
		}
		p.fillPath(s, path, st.CTM, rule, paint, st)
	})
}

// fillPath fills path (user space, ctm) with paint.
func (p *Page) fillPath(s *stream, path *gfx.Path, ctm geom.Matrix, rule gfx.FillRule, paint gfx.Paint, st *gfx.VectorState) {
	op := "f\n"
	clip := "W n\n"
	if rule == gfx.EvenOdd {
		op, clip = "f*\n", "W* n\n"
	}
	if c, ok := solidColor(paint); ok {
		if c.A == 0 {
			return
		}
		s.buf = append(s.buf, "q\n"...)
		s.gstate(p.d, st.Alpha*float64(c.A)/255, 1, blendMode(st.Op), 0)
		s.fillColor(c)
		s.path(path, ctm)
		s.buf = append(s.buf, op...)
		s.buf = append(s.buf, "Q\n"...)
		return
	}
	// other paints: clip to the shape, then paint the area
	s.buf = append(s.buf, "q\n"...)
	s.path(path, ctm)
	s.buf = append(s.buf, clip...)
	bounds := ctm.TransformRect(path.Bounds())
	p.paintArea(s, paint, bounds, st)
	s.buf = append(s.buf, "Q\n"...)
}

// paintArea paints a non-solid paint over device rectangle bounds (the
// clip is already set).
func (p *Page) paintArea(s *stream, paint gfx.Paint, bounds geom.Rect, st *gfx.VectorState) {
	bounds = bounds.Intersect(geom.Rect{Max: geom.Pt(p.wPx, p.hPx)}).Intersect(clipBounds(st.Clip, p))
	if bounds.Empty() {
		return
	}
	switch v := paint.(type) {
	case *gfx.LinearGradient:
		if p.linearShading(s, v, st, bounds) {
			return
		}
	case *gfx.RadialGradient:
		if p.radialShading(s, v, st, bounds) {
			return
		}
	case *gfx.Pattern:
		if p.patternTiles(s, v, st, bounds) {
			return
		}
	}
	// raster fallback: the paint over the area
	p.raster(s, bounds, st, func(c *gfx.Canvas) {
		c.SetTransform(c.Transform().Mul(st.CTM))
		inv, ok := st.CTM.Invert()
		if !ok {
			return
		}
		r := inv.TransformRect(bounds)
		c.FillRect(r, paint)
	})
}

// clipBounds returns the device bounds of a clip chain (a cheap
// over-approximation: the intersection of the clip paths' bounds).
func clipBounds(c *gfx.VectorClip, p *Page) geom.Rect {
	r := geom.Rect{Min: geom.Pt(-1e7, -1e7), Max: geom.Pt(1e7, 1e7)}
	for n := c; n != nil; n = n.Parent {
		r = r.Intersect(n.CTM.TransformRect(n.Path.Bounds()))
	}
	return r
}

func shadowActive(s gfx.Shadow) bool {
	if s.Color == nil {
		return false
	}
	_, _, _, a := s.Color.RGBA()
	return a > 0 && (s.Blur > 0 || s.OffsetX != 0 || s.OffsetY != 0)
}

// Stroke implements gfx.VectorSink.
func (p *Page) Stroke(path *gfx.Path, ss gfx.StrokeStyle, paint gfx.Paint, st *gfx.VectorState) {
	if path.Empty() || !(ss.Width > 0) || !finite(ss.Width) {
		return
	}
	p.op(st, func(s *stream) {
		if shadowActive(st.Shadow) {
			pad := ss.Width * math.Max(1, ss.MiterLimit)
			if !ss.NonScaling {
				pad *= math.Max(math.Hypot(st.CTM.A, st.CTM.B), math.Hypot(st.CTM.C, st.CTM.D))
			}
			sb := st.CTM.TransformRect(path.Bounds()).Inset(-pad, -pad, -pad, -pad)
			p.shadow(s, st, sb, func(c *gfx.Canvas) { c.Stroke(path, ss, paint) })
		}
		c, solid := solidColor(paint)
		if !solid {
			// stroke outline, filled with the paint
			var out *gfx.Path
			ctm := st.CTM
			if ss.NonScaling {
				out = gfx.StrokeToPath(path.Transformed(st.CTM), ss, gfx.DefaultTolerance)
				ctm = geom.Identity
			} else {
				sc := st.CTM.ScaleFactor()
				tol := gfx.DefaultTolerance
				if sc > 0 {
					tol /= sc
				}
				out = gfx.StrokeToPath(path, ss, tol)
			}
			p.fillPath(s, out, ctm, gfx.NonZero, paint, st)
			return
		}
		if c.A == 0 {
			return
		}
		s.buf = append(s.buf, "q\n"...)
		s.gstate(p.d, 1, st.Alpha*float64(c.A)/255, blendMode(st.Op), 0)
		s.strokeColor(c)
		m := st.CTM
		if ss.NonScaling {
			s.strokeStyle(ss)
			s.path(path, m)
		} else {
			if !finite(m.Det()) || m.Det() == 0 {
				s.buf = append(s.buf, "Q\n"...)
				return
			}
			s.printf("%s cm\n", fmatrix(m))
			s.strokeStyle(ss)
			s.path(path, geom.Identity)
		}
		s.buf = append(s.buf, "S\nQ\n"...)
	})
}

func (s *stream) strokeStyle(ss gfx.StrokeStyle) {
	s.buf = appendNum(s.buf, ss.Width)
	s.buf = append(s.buf, "w\n"...)
	switch ss.Cap {
	case gfx.RoundCap:
		s.buf = append(s.buf, "1 J\n"...)
	case gfx.SquareCap:
		s.buf = append(s.buf, "2 J\n"...)
	}
	switch ss.Join {
	case gfx.RoundJoin:
		s.buf = append(s.buf, "1 j\n"...)
	case gfx.BevelJoin:
		s.buf = append(s.buf, "2 j\n"...)
	}
	ml := ss.MiterLimit
	if !(ml > 0) {
		ml = 10
	}
	if ml < 1 {
		ml = 1
	}
	if ml != 10 {
		s.buf = appendNum(s.buf, math.Min(ml, 1e4))
		s.buf = append(s.buf, "M\n"...)
	}
	if dash := normDash(ss.Dash); dash != nil {
		s.buf = append(s.buf, '[')
		for _, v := range dash {
			s.buf = appendNum(s.buf, v)
		}
		s.buf = append(s.buf, "] "...)
		s.buf = appendNum(s.buf, ss.DashOffset)
		s.buf = append(s.buf, "d\n"...)
	}
}

// normDash validates a dash array as gfx does (odd lists repeated).
func normDash(d []float64) []float64 {
	if len(d) == 0 || len(d) > 256 {
		return nil
	}
	sum := 0.0
	for _, v := range d {
		if v < 0 || !finite(v) {
			return nil
		}
		sum += v
	}
	if !(sum > 1e-6) || !finite(sum) {
		return nil
	}
	if len(d)%2 == 1 {
		return append(append([]float64(nil), d...), d...)
	}
	return d
}

// Mask implements gfx.VectorSink: paint through a device-space alpha
// mask, emitted as an image with a soft mask (or a stencil).
func (p *Page) Mask(mask *image.Alpha, dx, dy int, paint gfx.Paint, st *gfx.VectorState) {
	if mask == nil || mask.Rect.Empty() {
		return
	}
	p.op(st, func(s *stream) {
		r := mask.Rect.Add(image.Pt(dx, dy))
		dr := geom.Rect{Min: geom.Pt(float64(r.Min.X), float64(r.Min.Y)), Max: geom.Pt(float64(r.Max.X), float64(r.Max.Y))}
		if dr.Intersect(geom.Rect{Max: geom.Pt(p.wPx, p.hPx)}).Empty() {
			return
		}
		c, solid := solidColor(paint)
		if !solid {
			// the paint rasterized through the mask, at the mask's
			// resolution
			p.rasterK(s, dr, st, 1, func(cv *gfx.Canvas) {
				b := cv.Transform() // translation by -dr.Min
				cv.SetTransform(b.Mul(st.CTM))
				cv.FillMask(mask, dx+int(b.E), dy+int(b.F), paint)
			})
			return
		}
		if c.A == 0 {
			return // a transparent paint draws nothing
		}
		im := p.d.maskImage(mask, c)
		if im == 0 {
			return
		}
		s.buf = append(s.buf, "q\n"...)
		s.gstate(p.d, st.Alpha*float64(c.A)/255, 1, blendMode(st.Op), 0) // (the image holds c's RGB only)
		s.drawXObject(im, geom.Matrix{A: dr.W(), D: -dr.H(), E: dr.Min.X, F: dr.Max.Y})
		s.buf = append(s.buf, "Q\n"...)
	})
}

// drawXObject paints XObject r with the unit square mapped by m.
func (s *stream) drawXObject(r ref, m geom.Matrix) {
	name := fmt.Sprintf("X%d", r)
	s.res.add('X', name, r)
	s.printf("q %s cm /%s Do Q\n", fmatrix(m), name)
}

// Image implements gfx.VectorSink.
func (p *Page) Image(src image.Image, srcRect, dstRect geom.Rect, f gfx.Filter, st *gfx.VectorState) {
	if src == nil || !finiteRect(srcRect) || !finiteRect(dstRect) || srcRect.Empty() {
		return
	}
	p.op(st, func(s *stream) {
		if shadowActive(st.Shadow) {
			p.shadow(s, st, st.CTM.TransformRect(dstRect), func(c *gfx.Canvas) { c.DrawImageFilter(src, srcRect, dstRect, f) })
		}
		b := src.Bounds()
		if b.Empty() {
			return
		}
		smooth := f != gfx.FilterNearest
		im := p.d.imageXObject(src, image.Rectangle{}, smooth)
		if im == 0 {
			return
		}
		// map the whole image so that srcRect lands on dstRect, clipped
		// to dstRect (the XObject stays shared)
		sx := dstRect.W() / srcRect.W()
		sy := dstRect.H() / srcRect.H()
		x0 := dstRect.Min.X + (float64(b.Min.X)-srcRect.Min.X)*sx
		y0 := dstRect.Min.Y + (float64(b.Min.Y)-srcRect.Min.Y)*sy
		w := float64(b.Dx()) * sx
		h := float64(b.Dy()) * sy
		full := srcRect.Min.X <= float64(b.Min.X) && srcRect.Min.Y <= float64(b.Min.Y) &&
			srcRect.Max.X >= float64(b.Max.X) && srcRect.Max.Y >= float64(b.Max.Y)
		s.buf = append(s.buf, "q\n"...)
		s.gstate(p.d, st.Alpha, 1, blendMode(st.Op), 0)
		if !full {
			cr := &gfx.Path{}
			cr.Rect(dstRect.Min.X, dstRect.Min.Y, dstRect.W(), dstRect.H())
			s.path(cr, st.CTM)
			s.buf = append(s.buf, "W n\n"...)
		}
		s.printf("%s cm\n", fmatrix(st.CTM))
		s.drawXObject(im, geom.Matrix{A: w, D: -h, E: x0, F: y0 + h})
		s.buf = append(s.buf, "Q\n"...)
	})
}

// PushLayer implements gfx.VectorSink.
func (p *Page) PushLayer(o gfx.LayerOptions, st *gfx.VectorState) {
	if p.dead || p.ended || p.cur == nil {
		return
	}
	p.depth++
	parent := p.cur
	s := &stream{parent: parent, opts: o, base: st.Clip}
	s.pushSt = *st
	if parent.dropped || p.depth > maxLayerNesting || parent.full {
		s.dropped = true
	}
	if !(o.Opacity > 0) && o.Mask == nil {
		s.dropped = true // invisible
	}
	p.cur = s
}

// PopLayer implements gfx.VectorSink.
func (p *Page) PopLayer() {
	if p.dead || p.cur == nil || p.cur == p.root {
		return
	}
	p.depth--
	s := p.cur
	parent := s.parent
	p.cur = parent
	if s.dropped || len(s.buf) == 0 {
		return
	}
	d := p.d
	if parent.full || parent.dropped {
		return
	}
	defer func() { recover() }()
	s.closeClips()
	// a transparency group in device space
	dict := fmt.Sprintf("/Type/XObject/Subtype/Form/BBox[0 0 %s %s]/Group<</S/Transparency/I true/CS/DeviceRGB>>/Resources%s",
		fnum(p.wPx), fnum(p.hPx), s.res.dict())
	form := d.newStream(dict, s.buf, "")
	var smask ref
	if s.opts.Mask != nil && !s.opts.Mask.Rect.Empty() {
		smask = d.softMask(s.opts.Mask, p)
	}
	st := s.pushSt
	op := s.opts.Op
	if skipOp(op) {
		op = gfx.SourceOver
	}
	parent.setClip(st.Clip, p)
	parent.buf = append(parent.buf, "q\n"...)
	parent.gstate(d, s.opts.Opacity, s.opts.Opacity, blendMode(op), smask)
	name := fmt.Sprintf("X%d", form)
	parent.res.add('X', name, form)
	parent.printf("/%s Do\nQ\n", name)
}
