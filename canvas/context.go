// Package canvas implements the Go side of the HTML Canvas 2D API
// (CanvasRenderingContext2D, Path2D, CanvasGradient, CanvasPattern,
// ImageData, TextMetrics) on top of gfx, gfx/text, gfx/filter and css.
//
// Method names follow the WHATWG IDL in Go case. Attribute getters return
// the canonical serialization the spec requires; setters taking strings
// silently ignore invalid values exactly as the IDL attribute setters do.
// Methods that throw in JS return an *Error whose Name is the exception to
// raise. Non-finite numeric arguments are ignored wherever the spec says so.
//
// Coordinates follow the spec: the current default path is built in device
// space (each point is transformed by the current transformation matrix when
// it is added), while Path2D objects are kept in their own coordinate space
// and transformed by the CTM when used.
package canvas

import (
	"image"
	"math"
	"sync"

	"browser/css"
	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Resource limits. A canvas whose requested size exceeds them gets a 0×0
// bitmap (it behaves as an empty canvas: drawing is a no-op, readbacks are
// transparent black and DataURL returns "data:,").
var (
	MaxDimension       = 16384
	MaxPixels    int64 = 268435456
)

const (
	maxSaveDepth  = 4096    // nested save() calls beyond this are counted but not stored
	maxPathPoints = 1 << 20 // points per path; further segments are dropped
	maxDashCount  = 1 << 16 // setLineDash with more entries is ignored
	maxTextLength = 1 << 16 // longer strings are truncated before shaping
)

// Options are the canvas context creation attributes. Note that Alpha must
// be set to true for an ordinary transparent canvas (see DefaultOptions);
// Alpha=false gives an opaque canvas initialized to opaque black.
type Options struct {
	Alpha              bool
	ColorSpace         string // "srgb" (default) or "display-p3"; stored only
	Desynchronized     bool   // stored only
	WillReadFrequently bool   // stored only
}

// DefaultOptions returns the WebIDL defaults ({alpha: true, colorSpace: "srgb"}).
func DefaultOptions() Options { return Options{Alpha: true, ColorSpace: "srgb"} }

// ElementStyle carries the properties of the canvas element the 2D context
// depends on: currentcolor (Color, used verbatim), the font relative units
// resolve against (FontSize ≤ 0 / empty FontFamily mean 10px sans-serif)
// and the inherited direction. Without a call to SetElementStyle the context
// behaves as having no element (black, 10px sans-serif, ltr).
type ElementStyle struct {
	Color      css.Color
	FontSize   float64
	FontFamily []string
	FontWeight int
	RTL        bool
}

// Text and line enums (stored as indexes; serialized by the getters).
var (
	lineCapNames      = []string{"butt", "round", "square"}
	lineJoinNames     = []string{"miter", "round", "bevel"}
	textAlignNames    = []string{"start", "end", "left", "right", "center"}
	textBaselineNames = []string{"alphabetic", "top", "hanging", "middle", "ideographic", "bottom"}
	directionNames    = []string{"inherit", "ltr", "rtl"}
	fontKerningNames  = []string{"auto", "normal", "none"}
	fontStretchNames  = []string{"normal", "ultra-condensed", "extra-condensed", "condensed", "semi-condensed", "semi-expanded", "expanded", "extra-expanded", "ultra-expanded"}
	fontStretchPct    = []float64{100, 50, 62.5, 75, 87.5, 112.5, 125, 150, 200}
	fontVariantNames  = []string{"normal", "small-caps", "all-small-caps", "petite-caps", "all-petite-caps", "unicase", "titling-caps"}
	textRenderNames   = []string{"auto", "optimizeSpeed", "optimizeLegibility", "geometricPrecision"}
	smoothingQNames   = []string{"low", "medium", "high"}
)

const (
	alignStart = iota
	alignEnd
	alignLeft
	alignRight
	alignCenter
)

const (
	baselineAlphabetic = iota
	baselineTop
	baselineHanging
	baselineMiddle
	baselineIdeographic
	baselineBottom
)

const (
	dirInherit = iota
	dirLTR
	dirRTL
)

func indexOf(list []string, s string) int {
	for i, v := range list {
		if v == s {
			return i
		}
	}
	return -1
}

// state is one entry of the drawing state stack.
type state struct {
	ctm            geom.Matrix
	fill, stroke   paintStyle
	globalAlpha    float64
	op             gfx.CompositeOp
	opName         string
	lineWidth      float64
	lineCap        int
	lineJoin       int
	miterLimit     float64
	lineDash       []float64 // never mutated in place (shared between states)
	lineDashOffset float64
	shadowX        float64
	shadowY        float64
	shadowBlur     float64
	shadowColor    css.Color
	font           fontSpec
	textAlign      int
	textBaseline   int
	direction      int
	letterSpacing  cssLength
	wordSpacing    cssLength
	fontKerning    int
	fontStretch    int
	fontVariant    int
	textRendering  int
	lang           string
	smoothing      bool
	smoothingQ     int
	filterStr      string
	filters        []css.FilterFunc
}

func defaultState() state {
	black := paintStyle{color: css.Black}
	return state{
		ctm: geom.Identity, fill: black, stroke: black, globalAlpha: 1, op: gfx.SourceOver, opName: "source-over",
		lineWidth: 1, miterLimit: 10, font: defaultFont(), smoothing: true, filterStr: "none",
		letterSpacing: cssLength{text: "0px"}, wordSpacing: cssLength{text: "0px"}, lang: "inherit",
	}
}

// Context2D is a CanvasRenderingContext2D with its backing bitmap. It is not
// safe for concurrent use.
type Context2D struct {
	w, h       int // logical size (may differ from the bitmap when over limits)
	img        *image.RGBA
	gc         *gfx.Canvas
	fonts      *text.FontDB
	opts       Options
	st         state
	stack      []state
	extraSaves int
	path       gfx.Path // current default path, device space
	elem       ElementStyle
	curColor   css.Color // currentcolor
	elemFont   fontSpec
	tainted    bool
	faceCache  map[faceKey]text.Face
	faceGen    uint64
	intr       func() bool                                  // SetInterrupt
	tempBudget func(pixels int64) (release func(), ok bool) // SetTempBudget
}

// SetTempBudget installs a hook that admits temporary pixel buffers
// (filter layers, shadow layers, self-draw snapshots). reserve is called
// with the peak temporary pixel count (RGBA equivalents, 4 bytes each)
// before allocation; when it reports ok=false the drawing operation is
// abandoned without allocating. The returned release function (if non-nil)
// is called when the temporary buffers are no longer needed. nil removes
// the hook.
func (c *Context2D) SetTempBudget(reserve func(pixels int64) (release func(), ok bool)) {
	c.tempBudget = reserve
}

func (c *Context2D) reserveTemp(pixels int64) (func(), bool) {
	if pixels <= 0 || c.tempBudget == nil {
		return nil, true
	}
	return c.tempBudget(pixels)
}

// SetInterrupt installs a hook that long operations poll (rasterizing,
// compositing, shadows, filters, image drawing and readback): when it
// reports true the operation is abandoned, leaving a possibly partially
// painted bitmap but a consistent state. Bindings pass the document's
// interrupt poll so that Stop, the script time limit and closing the page
// take effect inside one huge drawing call. nil removes it.
func (c *Context2D) SetInterrupt(f func() bool) {
	c.intr = f
	c.gc.SetInterrupt(f)
}

// interrupted polls the interrupt hook now.
func (c *Context2D) interrupted() bool { return c.gc.Interrupted() }

var (
	defaultFontsOnce sync.Once
	defaultFonts     *text.FontDB
)

// DefaultFontDB returns a shared font database (embedded Go fonts plus
// system fonts) used when NewContext2D is given nil.
func DefaultFontDB() *text.FontDB {
	defaultFontsOnce.Do(func() { defaultFonts = text.NewFontDB() })
	return defaultFonts
}

// NewContext2D creates a context with a w×h bitmap. Negative sizes are
// treated as 0; sizes above MaxDimension/MaxPixels produce a 0×0 bitmap.
func NewContext2D(w, h int, fonts *text.FontDB, opts Options) *Context2D {
	if fonts == nil {
		fonts = DefaultFontDB()
	}
	if opts.ColorSpace != "display-p3" {
		opts.ColorSpace = "srgb"
	}
	c := &Context2D{fonts: fonts, opts: opts}
	c.elemFont = defaultFont()
	c.curColor = css.Black
	c.Resize(w, h)
	return c
}

// Resize sets the bitmap size (setting canvas.width/height): the bitmap is
// cleared, and all context state (path, transform, styles, stack) reset.
func (c *Context2D) Resize(w, h int) {
	if w < 0 {
		w = 0
	}
	if h < 0 {
		h = 0
	}
	c.w, c.h = w, h
	bw, bh := w, h
	if w > MaxDimension || h > MaxDimension || int64(w)*int64(h) > MaxPixels {
		bw, bh = 0, 0
	}
	if c.img != nil && c.img.Rect.Dx() == bw && c.img.Rect.Dy() == bh {
		clear(c.img.Pix)
	} else {
		c.img = image.NewRGBA(image.Rect(0, 0, bw, bh))
	}
	c.gc = gfx.NewCanvas(c.img)
	c.gc.SetInterrupt(c.intr)
	c.resetState()
}

// Reset implements reset(): clears the bitmap and resets all state.
func (c *Context2D) Reset() {
	clear(c.img.Pix)
	c.gc = gfx.NewCanvas(c.img)
	c.gc.SetInterrupt(c.intr)
	c.resetState()
}

func (c *Context2D) resetState() {
	c.st = defaultState()
	c.stack = nil
	c.extraSaves = 0
	c.path.Reset()
	if !c.opts.Alpha {
		for i := 3; i < len(c.img.Pix); i += 4 {
			c.img.Pix[i] = 255
		}
	}
}

// SetElementStyle updates the element-dependent inputs (currentcolor,
// relative font units, inherited direction). It does not re-resolve values
// already set.
func (c *Context2D) SetElementStyle(e ElementStyle) {
	c.elem = e
	c.curColor = e.Color
	f := defaultFont()
	if e.FontSize > 0 && allFinite(e.FontSize) {
		f.Size = e.FontSize
	}
	if len(e.FontFamily) > 0 {
		f.Families = append([]string(nil), e.FontFamily...)
	}
	if e.FontWeight > 0 {
		f.Weight = e.FontWeight
	}
	c.elemFont = f
}

// Width and Height return the canvas size (as set, even when the bitmap
// could not be allocated).
func (c *Context2D) Width() int  { return c.w }
func (c *Context2D) Height() int { return c.h }

// Bitmap returns the backing store (premultiplied RGBA). Callers must not
// retain it across Resize.
func (c *Context2D) Bitmap() *image.RGBA { return c.img }

// ContextAttributes returns getContextAttributes().
func (c *Context2D) ContextAttributes() Options { return c.opts }

// IsContextLost always reports false.
func (c *Context2D) IsContextLost() bool { return false }

// Taint marks the bitmap as not origin-clean (a cross-origin image was
// drawn); GetImageData and the encoders then fail with SecurityError.
func (c *Context2D) Taint() { c.tainted = true }

// OriginClean reports whether the bitmap is origin-clean.
func (c *Context2D) OriginClean() bool { return !c.tainted }

// ---- state stack ----

// Save pushes the drawing state.
func (c *Context2D) Save() {
	if len(c.stack) >= maxSaveDepth {
		c.extraSaves++
		return
	}
	c.stack = append(c.stack, c.st)
	c.gc.Save()
}

// Restore pops the drawing state (no-op on an empty stack).
func (c *Context2D) Restore() {
	if c.extraSaves > 0 {
		c.extraSaves--
		return
	}
	if len(c.stack) == 0 {
		return
	}
	c.st = c.stack[len(c.stack)-1]
	c.stack = c.stack[:len(c.stack)-1]
	c.gc.Restore()
}

// ---- transforms ----

// GetTransform returns the current transformation matrix
// (a=m11 b=m12 c=m21 d=m22 e=m41 f=m42).
func (c *Context2D) GetTransform() geom.Matrix { return c.st.ctm }

// SetTransform replaces the CTM; non-finite arguments are ignored.
func (c *Context2D) SetTransform(a, b, cc, d, e, f float64) {
	if !allFinite(a, b, cc, d, e, f) {
		return
	}
	c.st.ctm = geom.Matrix{A: a, B: b, C: cc, D: d, E: e, F: f}
}

// SetTransformMatrix is setTransform(DOMMatrix2DInit) after the bindings
// validated the dictionary; non-finite components are ignored.
func (c *Context2D) SetTransformMatrix(m geom.Matrix) { c.SetTransform(m.A, m.B, m.C, m.D, m.E, m.F) }

// ResetTransform sets the CTM to identity.
func (c *Context2D) ResetTransform() { c.st.ctm = geom.Identity }

// Transform multiplies the CTM by the given matrix.
func (c *Context2D) Transform(a, b, cc, d, e, f float64) {
	if !allFinite(a, b, cc, d, e, f) {
		return
	}
	c.st.ctm = c.st.ctm.Mul(geom.Matrix{A: a, B: b, C: cc, D: d, E: e, F: f})
}

// Translate, Scale and Rotate (radians, clockwise) modify the CTM.
func (c *Context2D) Translate(x, y float64) {
	if allFinite(x, y) {
		c.st.ctm = c.st.ctm.Mul(geom.Translate(x, y))
	}
}

func (c *Context2D) Scale(x, y float64) {
	if allFinite(x, y) {
		c.st.ctm = c.st.ctm.Mul(geom.Scale(x, y))
	}
}

func (c *Context2D) Rotate(angle float64) {
	if allFinite(angle) {
		c.st.ctm = c.st.ctm.Mul(geom.Rotate(angle))
	}
}

func invertible(m geom.Matrix) bool {
	d := m.Det()
	return d != 0 && allFinite(d, m.A, m.B, m.C, m.D, m.E, m.F)
}

// ---- compositing ----

// GlobalAlpha returns globalAlpha.
func (c *Context2D) GlobalAlpha() float64 { return c.st.globalAlpha }

// SetGlobalAlpha ignores values outside [0, 1] and NaN.
func (c *Context2D) SetGlobalAlpha(a float64) {
	if a >= 0 && a <= 1 {
		c.st.globalAlpha = a
	}
}

var compositeOps = map[string]gfx.CompositeOp{
	"source-over": gfx.SourceOver, "source-in": gfx.SourceIn, "source-out": gfx.SourceOut, "source-atop": gfx.SourceAtop,
	"destination-over": gfx.DestinationOver, "destination-in": gfx.DestinationIn, "destination-out": gfx.DestinationOut,
	"destination-atop": gfx.DestinationAtop, "lighter": gfx.Lighter, "copy": gfx.Copy, "xor": gfx.Xor, "clear": gfx.Clear,
	"multiply": gfx.Multiply, "screen": gfx.Screen, "overlay": gfx.Overlay, "darken": gfx.Darken, "lighten": gfx.Lighten,
	"color-dodge": gfx.ColorDodge, "color-burn": gfx.ColorBurn, "hard-light": gfx.HardLight, "soft-light": gfx.SoftLight,
	"difference": gfx.Difference, "exclusion": gfx.Exclusion, "hue": gfx.Hue, "saturation": gfx.Saturation,
	"color": gfx.Color, "luminosity": gfx.Luminosity,
}

// GlobalCompositeOperation returns the operator name.
func (c *Context2D) GlobalCompositeOperation() string { return c.st.opName }

// SetGlobalCompositeOperation accepts the canvas composite and blend mode
// names (case-sensitive); anything else is ignored. "normal" is an alias of
// "source-over".
func (c *Context2D) SetGlobalCompositeOperation(s string) {
	if s == "normal" {
		s = "source-over"
	}
	op, ok := compositeOps[s]
	if !ok {
		return
	}
	c.st.op, c.st.opName = op, s
}

// ---- image smoothing ----

func (c *Context2D) ImageSmoothingEnabled() bool     { return c.st.smoothing }
func (c *Context2D) SetImageSmoothingEnabled(v bool) { c.st.smoothing = v }
func (c *Context2D) ImageSmoothingQuality() string   { return smoothingQNames[c.st.smoothingQ] }
func (c *Context2D) SetImageSmoothingQuality(s string) {
	if i := indexOf(smoothingQNames, s); i >= 0 {
		c.st.smoothingQ = i
	}
}

func (c *Context2D) sampleFilter() gfx.Filter {
	if !c.st.smoothing {
		return gfx.FilterNearest
	}
	if c.st.smoothingQ == 2 {
		return gfx.FilterBicubic
	}
	return gfx.FilterBilinear
}

// ---- fill and stroke styles ----

// FillStyle returns a serialized color string, *CanvasGradient or *CanvasPattern.
func (c *Context2D) FillStyle() any { return c.st.fill.value() }

// StrokeStyle returns a serialized color string, *CanvasGradient or *CanvasPattern.
func (c *Context2D) StrokeStyle() any { return c.st.stroke.value() }

// SetFillStyleString parses a CSS color; invalid strings are ignored.
func (c *Context2D) SetFillStyleString(s string) {
	if col, ok := parseColor(s, c.curColor); ok {
		c.st.fill = paintStyle{color: col}
	}
}

// SetStrokeStyleString parses a CSS color; invalid strings are ignored.
func (c *Context2D) SetStrokeStyleString(s string) {
	if col, ok := parseColor(s, c.curColor); ok {
		c.st.stroke = paintStyle{color: col}
	}
}

// SetFillStyleGradient / SetStrokeStyleGradient set a gradient (nil ignored).
func (c *Context2D) SetFillStyleGradient(g *CanvasGradient) {
	if g != nil {
		c.st.fill = paintStyle{grad: g}
	}
}

func (c *Context2D) SetStrokeStyleGradient(g *CanvasGradient) {
	if g != nil {
		c.st.stroke = paintStyle{grad: g}
	}
}

// SetFillStylePattern / SetStrokeStylePattern set a pattern (nil ignored).
func (c *Context2D) SetFillStylePattern(p *CanvasPattern) {
	if p != nil {
		c.st.fill = paintStyle{pat: p}
	}
}

func (c *Context2D) SetStrokeStylePattern(p *CanvasPattern) {
	if p != nil {
		c.st.stroke = paintStyle{pat: p}
	}
}

// SetFillStyle accepts a string, *CanvasGradient or *CanvasPattern; other
// values are ignored.
func (c *Context2D) SetFillStyle(v any) {
	switch x := v.(type) {
	case string:
		c.SetFillStyleString(x)
	case *CanvasGradient:
		c.SetFillStyleGradient(x)
	case *CanvasPattern:
		c.SetFillStylePattern(x)
	}
}

// SetStrokeStyle accepts a string, *CanvasGradient or *CanvasPattern.
func (c *Context2D) SetStrokeStyle(v any) {
	switch x := v.(type) {
	case string:
		c.SetStrokeStyleString(x)
	case *CanvasGradient:
		c.SetStrokeStyleGradient(x)
	case *CanvasPattern:
		c.SetStrokeStylePattern(x)
	}
}

// ---- line styles ----

func (c *Context2D) LineWidth() float64 { return c.st.lineWidth }

// SetLineWidth ignores zero, negative and non-finite values.
func (c *Context2D) SetLineWidth(w float64) {
	if w > 0 && !math.IsInf(w, 0) {
		c.st.lineWidth = w
	}
}

func (c *Context2D) LineCap() string { return lineCapNames[c.st.lineCap] }

// SetLineCap accepts "butt", "round", "square".
func (c *Context2D) SetLineCap(s string) {
	if i := indexOf(lineCapNames, s); i >= 0 {
		c.st.lineCap = i
	}
}

func (c *Context2D) LineJoin() string { return lineJoinNames[c.st.lineJoin] }

// SetLineJoin accepts "round", "bevel", "miter".
func (c *Context2D) SetLineJoin(s string) {
	if i := indexOf(lineJoinNames, s); i >= 0 {
		c.st.lineJoin = i
	}
}

func (c *Context2D) MiterLimit() float64 { return c.st.miterLimit }

// SetMiterLimit ignores zero, negative and non-finite values.
func (c *Context2D) SetMiterLimit(v float64) {
	if v > 0 && !math.IsInf(v, 0) {
		c.st.miterLimit = v
	}
}

// SetLineDash sets the dash list. Lists containing negative or non-finite
// values are ignored; odd-length lists are duplicated.
func (c *Context2D) SetLineDash(segments []float64) {
	if len(segments) > maxDashCount {
		return
	}
	for _, v := range segments {
		if !(v >= 0) || math.IsInf(v, 0) {
			return
		}
	}
	d := make([]float64, 0, 2*len(segments))
	d = append(d, segments...)
	if len(segments)%2 == 1 {
		d = append(d, segments...)
	}
	c.st.lineDash = d
}

// GetLineDash returns a copy of the dash list.
func (c *Context2D) GetLineDash() []float64 { return append([]float64{}, c.st.lineDash...) }

func (c *Context2D) LineDashOffset() float64 { return c.st.lineDashOffset }

// SetLineDashOffset ignores non-finite values.
func (c *Context2D) SetLineDashOffset(v float64) {
	if allFinite(v) {
		c.st.lineDashOffset = v
	}
}

func (c *Context2D) strokeStyle() gfx.StrokeStyle {
	s := gfx.StrokeStyle{
		Width: c.st.lineWidth, Cap: [...]gfx.LineCap{gfx.ButtCap, gfx.RoundCap, gfx.SquareCap}[c.st.lineCap],
		Join:       [...]gfx.LineJoin{gfx.MiterJoin, gfx.RoundJoin, gfx.BevelJoin}[c.st.lineJoin],
		MiterLimit: c.st.miterLimit, DashOffset: c.st.lineDashOffset,
	}
	if len(c.st.lineDash) > 0 {
		s.Dash = c.st.lineDash
	}
	return s
}

// ---- shadows ----

func (c *Context2D) ShadowOffsetX() float64 { return c.st.shadowX }
func (c *Context2D) ShadowOffsetY() float64 { return c.st.shadowY }
func (c *Context2D) ShadowBlur() float64    { return c.st.shadowBlur }

// ShadowColor returns the serialized shadow color.
func (c *Context2D) ShadowColor() string { return SerializeColor(c.st.shadowColor) }

func (c *Context2D) SetShadowOffsetX(v float64) {
	if allFinite(v) {
		c.st.shadowX = v
	}
}

func (c *Context2D) SetShadowOffsetY(v float64) {
	if allFinite(v) {
		c.st.shadowY = v
	}
}

// SetShadowBlur ignores negative and non-finite values.
func (c *Context2D) SetShadowBlur(v float64) {
	if v >= 0 && !math.IsInf(v, 0) {
		c.st.shadowBlur = v
	}
}

// SetShadowColor parses a CSS color; invalid strings are ignored.
func (c *Context2D) SetShadowColor(s string) {
	if col, ok := parseColor(s, c.curColor); ok {
		c.st.shadowColor = col
	}
}

func (c *Context2D) shadowActive() bool {
	return c.st.shadowColor.A != 0 && (c.st.shadowBlur > 0 || c.st.shadowX != 0 || c.st.shadowY != 0)
}
