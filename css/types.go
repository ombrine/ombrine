package css

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// ---------------------------------------------------------------------------
// Display

// DisplayOuter is the outer display type.
type DisplayOuter uint8

const (
	DisplayOuterBlock DisplayOuter = iota
	DisplayOuterInline
	DisplayOuterRunIn
	DisplayOuterNone     // display: none
	DisplayOuterContents // display: contents
	DisplayOuterInternal // table-row, table-cell, ruby-base, ... (see Inner)
)

// DisplayInner is the inner display type (or the internal box type when
// Outer == DisplayOuterInternal).
type DisplayInner uint8

const (
	DisplayInnerFlow DisplayInner = iota
	DisplayInnerFlowRoot
	DisplayInnerTable
	DisplayInnerFlex
	DisplayInnerGrid
	DisplayInnerRuby
	DisplayInnerMath
	DisplayInnerWebkitBox // legacy -webkit-box / -webkit-inline-box
	// internal types
	DisplayTableRowGroup
	DisplayTableHeaderGroup
	DisplayTableFooterGroup
	DisplayTableRow
	DisplayTableCell
	DisplayTableColumnGroup
	DisplayTableColumn
	DisplayTableCaption
	DisplayRubyBase
	DisplayRubyText
	DisplayRubyBaseContainer
	DisplayRubyTextContainer
)

// Display is a computed display value.
type Display struct {
	Outer    DisplayOuter
	Inner    DisplayInner
	ListItem bool
}

// Common display values.
var (
	DisplayBlock       = Display{Outer: DisplayOuterBlock}
	DisplayInline      = Display{Outer: DisplayOuterInline}
	DisplayInlineBlock = Display{Outer: DisplayOuterInline, Inner: DisplayInnerFlowRoot}
	DisplayNone        = Display{Outer: DisplayOuterNone}
	DisplayContents    = Display{Outer: DisplayOuterContents}
	DisplayFlex        = Display{Outer: DisplayOuterBlock, Inner: DisplayInnerFlex}
	DisplayGrid        = Display{Outer: DisplayOuterBlock, Inner: DisplayInnerGrid}
	DisplayTable       = Display{Outer: DisplayOuterBlock, Inner: DisplayInnerTable}
	DisplayListItem    = Display{Outer: DisplayOuterBlock, ListItem: true}
)

func (d Display) IsNone() bool        { return d.Outer == DisplayOuterNone }
func (d Display) IsContents() bool    { return d.Outer == DisplayOuterContents }
func (d Display) IsBlockLevel() bool  { return d.Outer == DisplayOuterBlock }
func (d Display) IsInlineLevel() bool { return d.Outer == DisplayOuterInline }
func (d Display) IsInternal() bool    { return d.Outer == DisplayOuterInternal }

// IsInlineFlow reports display: inline (an inline box, not atomic).
func (d Display) IsInlineFlow() bool {
	return d.Outer == DisplayOuterInline && d.Inner == DisplayInnerFlow
}

// IsAtomicInline reports inline-level boxes that form a single atomic box
// (inline-block, inline-flex, inline-grid, inline-table).
func (d Display) IsAtomicInline() bool {
	return d.Outer == DisplayOuterInline && d.Inner != DisplayInnerFlow && d.Inner != DisplayInnerRuby
}

// IsFlexContainer / IsGridContainer / IsTable test the inner type.
func (d Display) IsFlexContainer() bool { return d.Inner == DisplayInnerFlex && !d.IsInternal() }
func (d Display) IsGridContainer() bool { return d.Inner == DisplayInnerGrid && !d.IsInternal() }
func (d Display) IsTable() bool         { return d.Inner == DisplayInnerTable && !d.IsInternal() }

// Blockify returns the blockified display (CSS Display 3 §2.7).
func (d Display) Blockify() Display {
	switch d.Outer {
	case DisplayOuterInline, DisplayOuterRunIn:
		d.Outer = DisplayOuterBlock
		if d.Inner == DisplayInnerFlowRoot && !d.ListItem {
			d.Inner = DisplayInnerFlow // inline-block -> block
		}
		return d
	case DisplayOuterInternal:
		return DisplayBlock
	}
	return d
}

// Inlinify returns the inlinified display.
func (d Display) Inlinify() Display {
	if d.Outer == DisplayOuterBlock {
		d.Outer = DisplayOuterInline
		if d.Inner == DisplayInnerFlow {
			d.Inner = DisplayInnerFlowRoot
		}
	}
	return d
}

func (d Display) String() string {
	switch d.Outer {
	case DisplayOuterNone:
		return "none"
	case DisplayOuterContents:
		return "contents"
	case DisplayOuterInternal:
		return [...]string{"table-row-group", "table-header-group", "table-footer-group", "table-row",
			"table-cell", "table-column-group", "table-column", "table-caption", "ruby-base", "ruby-text",
			"ruby-base-container", "ruby-text-container"}[d.Inner-DisplayTableRowGroup]
	}
	inl := d.Outer == DisplayOuterInline
	if d.ListItem {
		// canonical order: outside, inside, list-item (CSS Display 3 §2.8)
		s := "list-item"
		if d.Inner == DisplayInnerFlowRoot {
			s = "flow-root list-item"
		}
		if inl {
			s = "inline " + s
		} else if d.Outer == DisplayOuterRunIn {
			s = "run-in " + s
		}
		return s
	}
	if d.Outer == DisplayOuterRunIn {
		switch d.Inner {
		case DisplayInnerFlow:
			return "run-in"
		case DisplayInnerFlowRoot:
			return "run-in flow-root"
		case DisplayInnerTable:
			return "run-in table"
		case DisplayInnerFlex:
			return "run-in flex"
		case DisplayInnerGrid:
			return "run-in grid"
		case DisplayInnerRuby:
			return "run-in ruby"
		case DisplayInnerMath:
			return "run-in math"
		}
	}
	switch d.Inner {
	case DisplayInnerFlow:
		if inl {
			return "inline"
		}
		return "block"
	case DisplayInnerFlowRoot:
		if inl {
			return "inline-block"
		}
		return "flow-root"
	case DisplayInnerTable:
		if inl {
			return "inline-table"
		}
		return "table"
	case DisplayInnerFlex:
		if inl {
			return "inline-flex"
		}
		return "flex"
	case DisplayInnerGrid:
		if inl {
			return "inline-grid"
		}
		return "grid"
	case DisplayInnerRuby:
		if inl {
			return "ruby"
		}
		return "block ruby"
	case DisplayInnerMath:
		if inl {
			return "math"
		}
		return "block math"
	case DisplayInnerWebkitBox:
		if inl {
			return "-webkit-inline-box"
		}
		return "-webkit-box"
	}
	return "block"
}

// ---------------------------------------------------------------------------
// misc value types

// LineHeightKind distinguishes line-height forms.
type LineHeightKind uint8

const (
	LineHeightNormal LineHeightKind = iota
	LineHeightNumber                // Value is a multiplier of font-size (inherited as number)
	LineHeightLength                // Value is px
)

// LineHeight is a computed line-height.
type LineHeight struct {
	Kind  LineHeightKind
	Value float64
}

// Px returns the used line height for the given font size (normal ≈ 1.2).
func (l LineHeight) Px(fontSize float64) float64 {
	switch l.Kind {
	case LineHeightNumber:
		return l.Value * fontSize
	case LineHeightLength:
		return l.Value
	}
	return fontSize * 1.2
}

func (l LineHeight) String() string {
	switch l.Kind {
	case LineHeightNumber:
		return FormatNumber(l.Value)
	case LineHeightLength:
		return FormatNumber(l.Value) + "px"
	}
	return "normal"
}

// ZIndex is auto or an integer.
type ZIndex struct {
	Auto  bool
	Value int
}

func (z ZIndex) String() string {
	if z.Auto {
		return "auto"
	}
	return strconv.Itoa(z.Value)
}

// IntOrAuto is used for column-count, -webkit-line-clamp (Auto = none).
type IntOrAuto struct {
	Auto  bool
	Value int
}

func (v IntOrAuto) String() string {
	if v.Auto {
		return "auto"
	}
	return strconv.Itoa(v.Value)
}

// FontStyle is the computed font-style.
type FontStyle struct {
	Kind  FontStyleKind
	Angle float64 // oblique angle in degrees (default 14)
}

func (f FontStyle) String() string {
	if f.Kind == FontStyleKindOblique && f.Angle != 14 {
		return "oblique " + FormatNumber(f.Angle) + "deg"
	}
	return f.Kind.String()
}

// VerticalAlign is a keyword or a length (Keyword == VerticalAlignKeywordLength).
type VerticalAlign struct {
	Keyword VerticalAlignKeyword
	Length  Length
	// Specified is the computed value before percentages were resolved
	// against the line height (Length holds the resolved px); it is what
	// getComputedStyle reports. Zero when there was no percentage.
	Specified Length
}

func (v VerticalAlign) String() string {
	if v.Keyword == VerticalAlignKeywordLength {
		if v.Specified.Unit == UnitPercent || v.Specified.Unit == UnitCalc {
			return v.Specified.String()
		}
		return v.Length.String()
	}
	return v.Keyword.String()
}

// Alignment is a box alignment value (align-*/justify-*).
type Alignment struct {
	Keyword AlignKeyword
	Safe    bool
	Unsafe  bool
	Legacy  bool // justify-items: legacy [left|right|center]
}

func (a Alignment) String() string {
	s := a.Keyword.String()
	if a.Keyword == AlignKeywordLastBaseline {
		s = "last baseline"
	}
	if a.Legacy && a.Keyword != AlignKeywordLegacy {
		s = "legacy " + s
	}
	if a.Safe {
		return "safe " + s
	}
	if a.Unsafe {
		return "unsafe " + s
	}
	return s
}

// Shadow is one box-shadow / text-shadow / drop-shadow entry (px).
type Shadow struct {
	OffsetX, OffsetY, Blur, Spread float64
	Color                          Color
	Inset                          bool
}

func (s Shadow) String() string {
	parts := []string{s.Color.String(), FormatNumber(s.OffsetX) + "px", FormatNumber(s.OffsetY) + "px", FormatNumber(s.Blur) + "px"}
	if s.Spread != 0 || s.Inset {
		parts = append(parts, FormatNumber(s.Spread)+"px")
	}
	if s.Inset {
		parts = append(parts, "inset")
	}
	return strings.Join(parts, " ")
}

// BorderSide is one computed border side. Width is 0 when Style is none or
// hidden.
type BorderSide struct {
	Width float64
	Style BorderStyle
	Color Color
}

// Radius is a border corner radius (horizontal, vertical).
type Radius struct{ H, V Length }

func (r Radius) String() string {
	if r.H == r.V {
		return r.H.String()
	}
	return r.H.String() + " " + r.V.String()
}

// Position2D is a background/object/transform position. Edge offsets such
// as "right 10px" are converted to calc(100% - 10px).
type Position2D struct{ X, Y Length }

func (p Position2D) String() string { return p.X.String() + " " + p.Y.String() }

// TransformOrigin is the computed transform-origin.
type TransformOrigin struct {
	X, Y Length
	Z    float64
}

func (t TransformOrigin) String() string {
	s := t.X.String() + " " + t.Y.String()
	if t.Z != 0 {
		s += " " + FormatNumber(t.Z) + "px"
	}
	return s
}

// BgSizeKind distinguishes background-size forms.
type BgSizeKind uint8

const (
	BgSizeExplicit BgSizeKind = iota // W/H (may be auto)
	BgSizeCover
	BgSizeContain
)

// BgSize is one background-size layer value.
type BgSize struct {
	Kind BgSizeKind
	W, H Length
}

func (b BgSize) String() string {
	switch b.Kind {
	case BgSizeCover:
		return "cover"
	case BgSizeContain:
		return "contain"
	}
	if b.H.IsAuto() {
		return b.W.String()
	}
	return b.W.String() + " " + b.H.String()
}

// BgRepeat is one background-repeat layer value.
type BgRepeat struct{ X, Y RepeatStyle }

func (b BgRepeat) String() string {
	switch {
	case b.X == RepeatStyleRepeat && b.Y == RepeatStyleNoRepeat:
		return "repeat-x"
	case b.X == RepeatStyleNoRepeat && b.Y == RepeatStyleRepeat:
		return "repeat-y"
	case b.X == b.Y:
		return b.X.String()
	}
	return b.X.String() + " " + b.Y.String()
}

// BackgroundLayer is a fully-expanded background layer.
type BackgroundLayer struct {
	Image      Image
	Position   Position2D
	Size       BgSize
	Repeat     BgRepeat
	Attachment BackgroundAttachment
	Origin     BoxArea
	Clip       BoxArea
	BlendMode  BlendMode
}

// AspectRatio is the computed aspect-ratio.
type AspectRatio struct {
	Auto  bool    // "auto" present
	Ratio float64 // width/height; 0 = no ratio
	W, H  float64
}

func (a AspectRatio) String() string {
	var parts []string
	if a.Auto {
		parts = append(parts, "auto")
	}
	if a.Ratio > 0 {
		parts = append(parts, FormatNumber(a.W)+" / "+FormatNumber(a.H))
	}
	if len(parts) == 0 {
		return "auto"
	}
	return strings.Join(parts, " ")
}

// AutoColor is a color that may be "auto" (caret-color, accent-color,
// scrollbar colors).
type AutoColor struct {
	Auto  bool
	Color Color
}

func (a AutoColor) String() string {
	if a.Auto {
		return "auto"
	}
	return a.Color.String()
}

// PaintKind distinguishes SVG paint forms.
type PaintKind uint8

const (
	PaintNone PaintKind = iota
	PaintColor
	PaintURL
	PaintContextFill
	PaintContextStroke
)

// Paint is an SVG <paint> (fill / stroke).
type Paint struct {
	Kind        PaintKind
	Color       Color // PaintColor, or fallback for PaintURL when HasFallback
	URL         string
	HasFallback bool
}

func (p Paint) String() string {
	switch p.Kind {
	case PaintNone:
		return "none"
	case PaintColor:
		return p.Color.String()
	case PaintURL:
		s := "url(" + SerializeString(p.URL) + ")"
		if p.HasFallback {
			s += " " + p.Color.String()
		}
		return s
	case PaintContextFill:
		return "context-fill"
	}
	return "context-stroke"
}

// Cursor is a computed cursor value.
type Cursor struct {
	Images []CursorImage
	Kind   CursorKind
}

// CursorImage is a url() cursor with optional hotspot.
type CursorImage struct {
	URL        string
	X, Y       float64
	HasHotspot bool
}

func (c Cursor) String() string {
	var parts []string
	for _, im := range c.Images {
		s := "url(" + SerializeString(im.URL) + ")"
		if im.HasHotspot {
			s += " " + FormatNumber(im.X) + " " + FormatNumber(im.Y)
		}
		parts = append(parts, s)
	}
	parts = append(parts, c.Kind.String())
	return strings.Join(parts, ", ")
}

// CounterStyleRef is a list-style-type / counter() style.
type CounterStyleRef struct {
	None     bool
	Name     string // counter style name (lowercased for predefined styles)
	Str      string // <string> marker
	IsString bool
}

func (c CounterStyleRef) String() string {
	switch {
	case c.None:
		return "none"
	case c.IsString:
		return SerializeString(c.Str)
	}
	return c.Name
}

// Quotes is the computed quotes value.
type Quotes struct {
	Auto  bool
	Pairs [][2]string // empty and !Auto = none
}

func (q Quotes) String() string {
	if q.Auto {
		return "auto"
	}
	if len(q.Pairs) == 0 {
		return "none"
	}
	var parts []string
	for _, p := range q.Pairs {
		parts = append(parts, SerializeString(p[0]), SerializeString(p[1]))
	}
	return strings.Join(parts, " ")
}

// ContentKind distinguishes content forms.
type ContentKind uint8

const (
	ContentNormal ContentKind = iota
	ContentNone
	ContentList
)

// ContentItemKind is the kind of a content list item.
type ContentItemKind uint8

const (
	ContentString ContentItemKind = iota
	ContentImage
	ContentCounter
	ContentCounters
	ContentOpenQuote
	ContentCloseQuote
	ContentNoOpenQuote
	ContentNoCloseQuote
	ContentAttr
)

// ContentItem is one item of the content property.
type ContentItem struct {
	Kind  ContentItemKind
	Text  string          // string, attr name, counters separator
	Name  string          // counter name
	Style CounterStyleRef // counter style (default decimal)
	Image Image
	// AttrValue is the attribute's value when the style was computed
	// (attr() items with AttrResolved set). It is used for serialization
	// only; renderers should read the live attribute.
	AttrValue    string
	AttrResolved bool
}

// Content is the computed content value.
type Content struct {
	Kind  ContentKind
	Items []ContentItem
	Alt   []ContentItem
}

func (c Content) String() string {
	switch c.Kind {
	case ContentNormal:
		return "normal"
	case ContentNone:
		return "none"
	}
	s := contentItemsString(c.Items)
	if len(c.Alt) > 0 {
		s += " / " + contentItemsString(c.Alt)
	}
	return s
}

// contentItemsString serializes content items; adjacent strings (and
// resolved attr() values) merge into one string, as in Chromium.
func contentItemsString(items []ContentItem) string {
	var parts []string
	var str strings.Builder
	inStr := false
	flush := func() {
		if inStr {
			parts = append(parts, SerializeString(str.String()))
			str.Reset()
			inStr = false
		}
	}
	for _, it := range items {
		switch {
		case it.Kind == ContentString:
			str.WriteString(it.Text)
			inStr = true
		case it.Kind == ContentAttr && it.AttrResolved:
			str.WriteString(it.AttrValue)
			inStr = true
		default:
			flush()
			parts = append(parts, it.String())
		}
	}
	flush()
	return strings.Join(parts, " ")
}

func (it ContentItem) String() string {
	switch it.Kind {
	case ContentString:
		return SerializeString(it.Text)
	case ContentImage:
		if it.Image != nil {
			return it.Image.String()
		}
		return "none"
	case ContentCounter:
		if it.Style.Name == "decimal" || it.Style.Name == "" {
			return "counter(" + it.Name + ")"
		}
		return "counter(" + it.Name + ", " + it.Style.String() + ")"
	case ContentCounters:
		s := "counters(" + it.Name + ", " + SerializeString(it.Text)
		if it.Style.Name != "decimal" && it.Style.Name != "" {
			s += ", " + it.Style.String()
		}
		return s + ")"
	case ContentOpenQuote:
		return "open-quote"
	case ContentCloseQuote:
		return "close-quote"
	case ContentNoOpenQuote:
		return "no-open-quote"
	case ContentNoCloseQuote:
		return "no-close-quote"
	case ContentAttr:
		return "attr(" + it.Text + ")"
	}
	return ""
}

// CounterOp is one counter-reset / counter-increment / counter-set entry.
type CounterOp struct {
	Name     string
	Value    int
	Reversed bool // counter-reset: reversed(name)
	HasValue bool
}

func formatCounterOps(ops []CounterOp, def int) string {
	if len(ops) == 0 {
		return "none"
	}
	var parts []string
	for _, o := range ops {
		n := o.Name
		if o.Reversed {
			n = "reversed(" + n + ")"
		}
		parts = append(parts, n+" "+strconv.Itoa(o.Value))
	}
	return strings.Join(parts, " ")
}

// TimingKind distinguishes easing functions.
type TimingKind uint8

const (
	TimingLinear TimingKind = iota // linear or linear(<points>)
	TimingCubicBezier
	TimingSteps
)

// Step positions for steps().
const (
	StepJumpEnd = iota
	StepJumpStart
	StepJumpNone
	StepJumpBoth
)

// LinearStop is one point of a linear() easing.
type LinearStop struct{ Output, Input float64 }

// TimingFunction is an easing function.
type TimingFunction struct {
	Kind           TimingKind
	X1, Y1, X2, Y2 float64
	Steps          int
	StepPos        int
	Points         []LinearStop
	// Spelled records the author's spelling for serialization: a
	// cubic-bezier() function (not a keyword), or the legacy "start"
	// step position (step-start, steps(n, start)).
	Spelled bool
}

// Standard easing functions.
var (
	EaseLinear = TimingFunction{Kind: TimingLinear}
	Ease       = TimingFunction{Kind: TimingCubicBezier, X1: 0.25, Y1: 0.1, X2: 0.25, Y2: 1}
	EaseIn     = TimingFunction{Kind: TimingCubicBezier, X1: 0.42, Y1: 0, X2: 1, Y2: 1}
	EaseOut    = TimingFunction{Kind: TimingCubicBezier, X1: 0, Y1: 0, X2: 0.58, Y2: 1}
	EaseInOut  = TimingFunction{Kind: TimingCubicBezier, X1: 0.42, Y1: 0, X2: 0.58, Y2: 1}
)

func (t TimingFunction) String() string {
	switch t.Kind {
	case TimingCubicBezier:
		b := [4]float64{t.X1, t.Y1, t.X2, t.Y2}
		if t.Spelled {
			b = [4]float64{-1, -1, -1, -1} // keep the function form
		}
		switch b {
		case [4]float64{Ease.X1, Ease.Y1, Ease.X2, Ease.Y2}:
			return "ease"
		case [4]float64{EaseIn.X1, EaseIn.Y1, EaseIn.X2, EaseIn.Y2}:
			return "ease-in"
		case [4]float64{EaseOut.X1, EaseOut.Y1, EaseOut.X2, EaseOut.Y2}:
			return "ease-out"
		case [4]float64{EaseInOut.X1, EaseInOut.Y1, EaseInOut.X2, EaseInOut.Y2}:
			return "ease-in-out"
		}
		return "cubic-bezier(" + FormatNumber(t.X1) + ", " + FormatNumber(t.Y1) + ", " + FormatNumber(t.X2) + ", " + FormatNumber(t.Y2) + ")"
	case TimingSteps:
		pos := [...]string{"", ", jump-start", ", jump-none", ", jump-both"}[t.StepPos]
		if t.StepPos == StepJumpStart && t.Spelled {
			pos = ", start"
		}
		return "steps(" + strconv.Itoa(t.Steps) + pos + ")"
	}
	if len(t.Points) > 0 {
		var parts []string
		for _, p := range t.Points {
			parts = append(parts, FormatNumber(p.Output)+" "+FormatNumber(p.Input*100)+"%")
		}
		return "linear(" + strings.Join(parts, ", ") + ")"
	}
	return "linear"
}

// Eval maps input progress t (0..1) to output progress.
func (t TimingFunction) Eval(x float64) float64 {
	switch t.Kind {
	case TimingCubicBezier:
		return cubicBezier(t.X1, t.Y1, t.X2, t.Y2, x)
	case TimingSteps:
		n := t.Steps
		if n < 1 {
			n = 1
		}
		jumps := n
		step := math.Floor(x * float64(n))
		switch t.StepPos {
		case StepJumpStart:
			step++
		case StepJumpBoth:
			step++
			jumps = n + 1
		case StepJumpNone:
			jumps = n - 1
			if jumps < 1 {
				jumps = 1
			}
		}
		if x >= 0 && step < 0 {
			step = 0
		}
		if x <= 1 && step > float64(jumps) {
			step = float64(jumps)
		}
		return step / float64(jumps)
	}
	if len(t.Points) == 0 {
		return x
	}
	pts := t.Points
	if x <= pts[0].Input {
		if len(pts) > 1 && pts[1].Input != pts[0].Input {
			return pts[0].Output + (x-pts[0].Input)*(pts[1].Output-pts[0].Output)/(pts[1].Input-pts[0].Input)
		}
		return pts[0].Output
	}
	for i := 1; i < len(pts); i++ {
		if x <= pts[i].Input {
			a, b := pts[i-1], pts[i]
			if b.Input == a.Input {
				return b.Output
			}
			return a.Output + (x-a.Input)*(b.Output-a.Output)/(b.Input-a.Input)
		}
	}
	n := len(pts)
	if n > 1 && pts[n-1].Input != pts[n-2].Input {
		a, b := pts[n-2], pts[n-1]
		return b.Output + (x-b.Input)*(b.Output-a.Output)/(b.Input-a.Input)
	}
	return pts[n-1].Output
}

func cubicBezier(x1, y1, x2, y2, x float64) float64 {
	if x <= 0 {
		if x1 > 0 {
			return y1 / x1 * x
		}
		return 0
	}
	if x >= 1 {
		if x2 < 1 {
			return 1 + (y2-1)/(x2-1)*(x-1)
		}
		return 1
	}
	bx := func(t float64) float64 { return 3*x1*t*(1-t)*(1-t) + 3*x2*t*t*(1-t) + t*t*t }
	by := func(t float64) float64 { return 3*y1*t*(1-t)*(1-t) + 3*y2*t*t*(1-t) + t*t*t }
	// Newton's method, then bisection where it does not converge; to
	// near machine precision, as eased progress feeds rounded results
	// (integers, snapped widths)
	t := x
	for i := 0; i < 8; i++ {
		e := bx(t) - x
		if math.Abs(e) < 1e-14 {
			return by(t)
		}
		d := 3*x1*(1-t)*(1-3*t) + 3*x2*t*(2-3*t) + 3*t*t
		if math.Abs(d) < 1e-9 {
			break
		}
		t -= e / d
	}
	lo, hi := 0.0, 1.0
	t = x
	for i := 0; i < 64; i++ {
		v := bx(t)
		if math.Abs(v-x) < 1e-14 {
			break
		}
		if v < x {
			lo = t
		} else {
			hi = t
		}
		t = (lo + hi) / 2
	}
	return by(t)
}

// FilterKind identifies a filter function.
type FilterKind uint8

const (
	FilterBlur FilterKind = iota
	FilterBrightness
	FilterContrast
	FilterDropShadow
	FilterGrayscale
	FilterHueRotate
	FilterInvert
	FilterOpacity
	FilterSaturate
	FilterSepia
	FilterURL
)

var filterNames = []string{"blur", "brightness", "contrast", "drop-shadow", "grayscale", "hue-rotate", "invert", "opacity", "saturate", "sepia", "url"}

// FilterFunc is one filter function. Amount is a number (percentages
// converted), degrees for hue-rotate, px for blur.
type FilterFunc struct {
	Kind   FilterKind
	Amount float64
	Shadow Shadow
	URL    string
}

func (f FilterFunc) String() string {
	switch f.Kind {
	case FilterURL:
		return "url(" + SerializeString(f.URL) + ")"
	case FilterBlur:
		return "blur(" + FormatNumber(f.Amount) + "px)"
	case FilterHueRotate:
		return "hue-rotate(" + FormatNumber(f.Amount) + "deg)"
	case FilterDropShadow:
		return "drop-shadow(" + f.Shadow.String() + ")"
	}
	return filterNames[f.Kind] + "(" + FormatNumber(f.Amount) + ")"
}

// GridLine is a grid-row-start / grid-column-end ... value.
type GridLine struct {
	Auto bool
	Span bool
	Line int    // 0 = none given
	Name string // custom-ident
}

func (g GridLine) String() string {
	if g.Auto {
		return "auto"
	}
	// canonical order: span, integer, name; "span 1 <name>" is "span <name>"
	var parts []string
	if g.Span {
		parts = append(parts, "span")
	}
	if g.Line != 0 && !(g.Span && g.Line == 1 && g.Name != "") {
		parts = append(parts, strconv.Itoa(g.Line))
	}
	if g.Name != "" {
		parts = append(parts, SerializeIdent(g.Name))
	}
	return strings.Join(parts, " ")
}

// TrackSizeKind distinguishes track sizing functions.
type TrackSizeKind uint8

const (
	TrackBreadth    TrackSizeKind = iota // Min == Max
	TrackMinMax                          // minmax(Min, Max)
	TrackFitContent                      // fit-content(Max)
)

// TrackSize is a grid track size. Breadths are Lengths that may use UnitFr,
// UnitAuto, UnitMinContent, UnitMaxContent.
type TrackSize struct {
	Kind     TrackSizeKind
	Min, Max Length
}

func (t TrackSize) String() string {
	switch t.Kind {
	case TrackMinMax:
		return "minmax(" + t.Min.String() + ", " + t.Max.String() + ")"
	case TrackFitContent:
		return "fit-content(" + t.Max.String() + ")"
	}
	return t.Max.String()
}

// RepeatKind distinguishes repeat() forms.
type RepeatKind uint8

const (
	RepeatNone RepeatKind = iota // a plain track
	RepeatCount
	RepeatAutoFill
	RepeatAutoFit
)

// GridTrackEntry is a single track or a repeat() group. LineNames[i] are the
// names before track i; LineNames[len(Tracks)] the trailing names.
type GridTrackEntry struct {
	Repeat    RepeatKind
	Count     int
	Tracks    []TrackSize
	LineNames [][]string
}

// GridTrackList is grid-template-rows/columns.
type GridTrackList struct {
	None    bool
	Subgrid bool
	Masonry bool
	Entries []GridTrackEntry
	// TrailingNames are line names after the last entry.
	TrailingNames []string
}

func (g GridTrackList) String() string {
	if g.None {
		return "none"
	}
	var parts []string
	if g.Subgrid {
		parts = append(parts, "subgrid")
	}
	if g.Masonry {
		return "masonry"
	}
	names := func(n []string) string { return "[" + strings.Join(n, " ") + "]" }
	for _, e := range g.Entries {
		if g.Subgrid {
			// a <line-name-list>: every [] is kept (one per line)
			var in []string
			for _, n := range e.LineNames {
				in = append(in, names(n))
			}
			switch e.Repeat {
			case RepeatCount:
				parts = append(parts, "repeat("+strconv.Itoa(e.Count)+", "+strings.Join(in, " ")+")")
			case RepeatAutoFill:
				parts = append(parts, "repeat(auto-fill, "+strings.Join(in, " ")+")")
			default:
				parts = append(parts, in...)
			}
			continue
		}
		if e.Repeat == RepeatNone {
			if len(e.LineNames) > 0 && len(e.LineNames[0]) > 0 {
				parts = append(parts, names(e.LineNames[0]))
			}
			if len(e.Tracks) > 0 {
				parts = append(parts, e.Tracks[0].String())
			}
			continue
		}
		var in []string
		for i, t := range e.Tracks {
			if i < len(e.LineNames) && len(e.LineNames[i]) > 0 {
				in = append(in, names(e.LineNames[i]))
			}
			in = append(in, t.String())
		}
		if len(e.LineNames) > len(e.Tracks) && len(e.LineNames[len(e.Tracks)]) > 0 {
			in = append(in, names(e.LineNames[len(e.Tracks)]))
		}
		cnt := strconv.Itoa(e.Count)
		if e.Repeat == RepeatAutoFill {
			cnt = "auto-fill"
		} else if e.Repeat == RepeatAutoFit {
			cnt = "auto-fit"
		}
		parts = append(parts, "repeat("+cnt+", "+strings.Join(in, " ")+")")
	}
	if len(g.TrailingNames) > 0 {
		parts = append(parts, names(g.TrailingNames))
	}
	return strings.Join(parts, " ")
}

// GridArea is a named area (1-based lines, end exclusive).
type GridArea struct{ RowStart, RowEnd, ColStart, ColEnd int }

// GridTemplateAreas is the computed grid-template-areas.
type GridTemplateAreas struct {
	None    bool
	Rows    []string // the strings as written
	NumRows int
	NumCols int
	Areas   map[string]GridArea
}

func (g GridTemplateAreas) String() string {
	if g.None || len(g.Rows) == 0 {
		return "none"
	}
	// each row normalized: cells separated by one space, a run of "."
	// written as one (CSS Grid §7.3)
	parts := make([]string, len(g.Rows))
	for i, r := range g.Rows {
		if cells := tokenizeAreaRow(r); len(cells) > 0 {
			r = strings.Join(cells, " ")
		}
		parts[i] = SerializeString(r)
	}
	return strings.Join(parts, " ")
}

// GridAutoFlow is the computed grid-auto-flow.
type GridAutoFlow struct {
	Column bool
	Dense  bool
}

func (g GridAutoFlow) String() string {
	// "row" is omitted next to dense (shortest serialization)
	if g.Column {
		if g.Dense {
			return "column dense"
		}
		return "column"
	}
	if g.Dense {
		return "dense"
	}
	return "row"
}

// TextDecorationLine is a bit set.
type TextDecorationLine uint8

const (
	TextDecorationUnderline TextDecorationLine = 1 << iota
	TextDecorationOverline
	TextDecorationLineThrough
	TextDecorationBlink
	TextDecorationSpellingError
	TextDecorationGrammarError
)

func (t TextDecorationLine) String() string {
	if t == 0 {
		return "none"
	}
	var parts []string
	for i, n := range []string{"underline", "overline", "line-through", "blink", "spelling-error", "grammar-error"} {
		if t&(1<<i) != 0 {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " ")
}

// Containment is the contain property bit set.
type Containment uint8

const (
	ContainSize Containment = 1 << iota
	ContainInlineSize
	ContainLayout
	ContainStyle
	ContainPaint
)

func (c Containment) String() string {
	if c == 0 {
		return "none"
	}
	if c == ContainSize|ContainLayout|ContainStyle|ContainPaint {
		return "strict"
	}
	if c == ContainLayout|ContainStyle|ContainPaint {
		return "content"
	}
	var parts []string
	for i, n := range []string{"size", "inline-size", "layout", "style", "paint"} {
		if c&(1<<i) != 0 {
			parts = append(parts, n)
		}
	}
	return strings.Join(parts, " ")
}

// TextIndent is the computed text-indent.
type TextIndent struct {
	Length   Length
	Hanging  bool
	EachLine bool
}

func (t TextIndent) String() string {
	s := t.Length.String()
	if t.Hanging {
		s += " hanging"
	}
	if t.EachLine {
		s += " each-line"
	}
	return s
}

// ColorScheme is the computed color-scheme.
type ColorScheme struct {
	Schemes []string // empty = normal
	Only    bool
}

func (c ColorScheme) String() string {
	if len(c.Schemes) == 0 {
		return "normal"
	}
	s := strings.Join(c.Schemes, " ")
	if c.Only {
		s += " only"
	}
	return s
}

// UsedDark reports whether the used color scheme is dark (CSS Color
// Adjustment §2.1): the user's preferred scheme when the element supports
// it, else the first scheme of the list the UA supports (light or dark);
// normal means light.
func (c ColorScheme) UsedDark(prefersDark bool) bool {
	first := ""
	for _, s := range c.Schemes {
		if s != "light" && s != "dark" {
			continue
		}
		if (s == "dark") == prefersDark {
			return prefersDark
		}
		if first == "" {
			first = s
		}
	}
	return first == "dark"
}

// HasDark reports whether the scheme list includes dark.
func (c ColorScheme) HasDark() bool {
	for _, s := range c.Schemes {
		if s == "dark" {
			return true
		}
	}
	return false
}

// HasLight reports whether the scheme list includes light.
func (c ColorScheme) HasLight() bool {
	for _, s := range c.Schemes {
		if s == "light" {
			return true
		}
	}
	return false
}

// ClipRect is the legacy clip property (Auto, or rect with auto sides).
type ClipRect struct {
	Auto                     bool
	Top, Right, Bottom, Left Length
}

func (c ClipRect) String() string {
	if c.Auto {
		return "auto"
	}
	return "rect(" + c.Top.String() + ", " + c.Right.String() + ", " + c.Bottom.String() + ", " + c.Left.String() + ")"
}

// BasicShapeKind identifies basic shapes.
type BasicShapeKind uint8

const (
	ShapeNone BasicShapeKind = iota
	ShapeURL
	ShapeInset
	ShapeCircle
	ShapeEllipse
	ShapePolygon
	ShapePath
	ShapeBox // only a reference box
)

// BasicShape is a clip-path / shape-outside value.
//
// Inset: Args = top, right, bottom, left, Radii = corner radii.
// Circle: Args[0] = radius (Length; UnitAuto encodes closest-side,
// UnitNone encodes farthest-side), Center. Ellipse: Args[0], Args[1].
// Polygon: Points (x,y pairs). Path: Path string.
type BasicShape struct {
	Kind     BasicShapeKind
	URL      string
	Args     []Length
	Radii    [4]Radius
	Center   Position2D
	Points   []Length
	Path     string
	FillRule FillRule
	Box      BoxArea
	HasBox   bool
}

func (s BasicShape) String() string {
	switch s.Kind {
	case ShapeNone:
		return "none"
	case ShapeURL:
		return "url(" + SerializeString(s.URL) + ")"
	case ShapeBox:
		return s.Box.String()
	case ShapeInset:
		parts := make([]string, len(s.Args))
		for i, a := range s.Args {
			parts[i] = a.String()
		}
		return "inset(" + minimizeBox(parts) + shapeRound(s.Radii) + ")"
	case ShapeCircle:
		return "circle(" + shapeRadius(s.Args[0]) + " at " + s.Center.String() + ")"
	case ShapeEllipse:
		return "ellipse(" + shapeRadius(s.Args[0]) + " " + shapeRadius(s.Args[1]) + " at " + s.Center.String() + ")"
	case ShapePolygon:
		var parts []string
		for i := 0; i+1 < len(s.Points); i += 2 {
			parts = append(parts, s.Points[i].String()+" "+s.Points[i+1].String())
		}
		pre := ""
		if s.FillRule == FillRuleEvenodd {
			pre = "evenodd, "
		}
		return "polygon(" + pre + strings.Join(parts, ", ") + ")"
	case ShapePath:
		return "path(" + SerializeString(s.Path) + ")"
	}
	return "none"
}

// shapeRound serializes inset() corner radii as " round <border-radius>",
// or "" when every radius is zero.
func shapeRound(r [4]Radius) string {
	zero := true
	var h, v [4]string
	for i, c := range r {
		if c.H.Unit == UnitCalc || c.V.Unit == UnitCalc || c.H.Value != 0 || c.V.Value != 0 {
			zero = false
		}
		h[i], v[i] = c.H.String(), c.V.String()
	}
	if zero {
		return ""
	}
	hs, vs := minimizeBox(h[:]), minimizeBox(v[:])
	if hs == vs {
		return " round " + hs
	}
	return " round " + hs + " / " + vs
}

func shapeRadius(l Length) string {
	switch l.Unit {
	case UnitAuto:
		return "closest-side"
	case UnitNone:
		return "farthest-side"
	}
	return l.String()
}

// IndividualTransform holds the translate / rotate / scale properties.
type Translate struct {
	None bool
	X, Y Length
	Z    float64
}

func (t Translate) String() string {
	if t.None {
		return "none"
	}
	s := t.X.String()
	if !t.Y.IsZero() || t.Z != 0 {
		s += " " + t.Y.String()
	}
	if t.Z != 0 {
		s += " " + FormatNumber(t.Z) + "px"
	}
	return s
}

// Rotate is the rotate property (axis + angle in degrees).
type Rotate struct {
	None    bool
	X, Y, Z float64 // axis (0,0,1 for 2D)
	Angle   float64
}

func (r Rotate) String() string {
	if r.None {
		return "none"
	}
	if r.X == 0 && r.Y == 0 {
		return FormatNumber(r.Angle) + "deg"
	}
	switch {
	case r.X > 0 && r.Y == 0 && r.Z == 0:
		return "x " + FormatNumber(r.Angle) + "deg"
	case r.X == 0 && r.Y > 0 && r.Z == 0:
		return "y " + FormatNumber(r.Angle) + "deg"
	}
	return FormatNumber(r.X) + " " + FormatNumber(r.Y) + " " + FormatNumber(r.Z) + " " + FormatNumber(r.Angle) + "deg"
}

// Scale is the scale property.
type Scale struct {
	None    bool
	X, Y, Z float64
}

func (s Scale) String() string {
	if s.None {
		return "none"
	}
	if s.Z != 1 {
		return FormatNumber(s.X) + " " + FormatNumber(s.Y) + " " + FormatNumber(s.Z)
	}
	if s.X == s.Y {
		return FormatNumber(s.X)
	}
	return FormatNumber(s.X) + " " + FormatNumber(s.Y)
}

// FontFeature is one font-feature-settings / font-variation-settings entry.
type FontFeature struct {
	Tag   string
	Value float64
}

func formatFeatures(f []FontFeature, variation bool) string {
	if len(f) == 0 {
		return "normal"
	}
	if !variation {
		// font-feature-settings: sorted by tag, duplicates resolved to the
		// last value, value 1 omitted (as Chromium serializes it)
		last := map[string]float64{}
		for _, x := range f {
			last[x.Tag] = x.Value
		}
		tags := make([]string, 0, len(last))
		for t := range last {
			tags = append(tags, t)
		}
		sort.Strings(tags)
		parts := make([]string, len(tags))
		for i, t := range tags {
			parts[i] = SerializeString(t)
			if v := last[t]; v != 1 {
				parts[i] += " " + FormatNumber(v)
			}
		}
		return strings.Join(parts, ", ")
	}
	var parts []string
	for _, x := range f {
		parts = append(parts, SerializeString(x.Tag)+" "+FormatNumber(x.Value))
	}
	return strings.Join(parts, ", ")
}

// WillChange lists properties (nil = auto).
type WillChange []string

// TouchActions is the computed touch-action (space-separated keywords).
type TouchActions string

// Spacing is a horizontal/vertical pair of px values (border-spacing).
type Spacing struct{ H, V float64 }

func (s Spacing) String() string {
	if s.H == s.V {
		return FormatNumber(s.H) + "px"
	}
	return FormatNumber(s.H) + "px " + FormatNumber(s.V) + "px"
}
