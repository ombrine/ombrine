package css

// ComputedStyle holds the computed value of every supported property.
//
// Conventions for consumers (layout, painting, SVG):
//   - Lengths are css.Length in computed form: px, %, calc (px/% leaves only),
//     fr, or keyword units (auto, none, normal, min-content, ...). Resolve
//     percentages with l.ResolvePx(base) or l.Resolve(...).
//   - Border/outline/column-rule widths are absolute px. Border widths are 0
//     when the style is none/hidden; outline and column-rule widths are
//     not zeroed (check OutlineStyle/ColumnRuleStyle before drawing).
//   - Colors are resolved sRGB. A Color with Current set came from
//     currentcolor; its RGBA fields already hold the element's color.
//   - List-valued properties (backgrounds, transitions, animations) keep one
//     entry per specified item; use BackgroundLayers() for repeated layers.
//   - Font size is absolute px; font-relative units elsewhere are already
//     resolved against it.
//
// The embedded groups' fields are promoted. The inherited group is held
// by pointer and shared copy-on-write (as Blink's inherited style data):
// a style whose inherited values all equal its parent's points at the
// parent's group (most elements set no inherited property), the cascade
// builds into a scratch group and keeps a copy only when it differs
// (inhshare.go). Never assign inherited fields of a style you did not
// Clone; code in this package calls ownInherited first.
type ComputedStyle struct {
	*InheritedStyle
	ResetStyle

	// Custom holds custom properties (--x) after var() substitution. It is
	// immutable and shared between parent and child styles (see
	// CustomProps); never mutate it, build a new one instead.
	Custom *CustomProps

	// inheritsReset: a non-inherited property was taken from the parent
	// (InheritsReset; style invalidation must then restyle this element
	// whenever its parent's style changes).
	inheritsReset bool
	// attrDep: a declaration using attr() / if() was applied (UsesAttr)
	attrDep bool
	// fontDep: a value depended on font metrics (ex, ch, cap, ic;
	// UsesFontUnits)
	fontDep bool
	// rareShared: RareResetStyle belongs to the style this one was
	// cloned from (CloneSharedRare); ownRare copies it before a write
	rareShared bool
	// inhShared: InheritedStyle belongs to another style (the parent's,
	// or the one this style was cloned from); ownInherited copies it
	// before a write
	inhShared bool
	// resShared: the reset sub-groups (resBox, ...) that belong to
	// another style (the initial style's, or the one this style was
	// cloned from); ownReset copies them before a write
	resShared uint8
	// varRefs: the custom properties the matched declarations read
	// (customdep.go)
	varRefs NameBloom
	// customDecl: the custom properties the matched declarations set
	// (customdep.go), nil: none
	customDecl *customDecls
	// mpc: the cascade inputs this style was computed from, for the
	// matched-properties cache (matchcache.go); nil when the style
	// depends on more than those
	mpc *matchKey
}

// InheritedStyle groups inherited properties.
type InheritedStyle struct {
	Color Color

	FontFamily            []string
	FontSize              float64 // px
	FontWeight            float64 // 1..1000
	FontStyle             FontStyle
	FontStretch           float64 // percent (100 = normal)
	FontVariantCaps       FontVariantCaps
	FontVariantNumeric    string // "normal" or keywords
	FontVariantLigatures  string
	FontVariantEastAsian  string
	FontVariantPosition   FontVariantPosition
	FontFeatureSettings   []FontFeature
	FontVariationSettings []FontFeature
	FontKerning           FontKerning
	FontOpticalSizing     FontOpticalSizing
	FontSizeAdjust        float64 // 0 = none
	FontSynthesis         string
	LineHeight            LineHeight

	TextAlign             TextAlign
	TextAlignLast         TextAlignLast
	TextJustify           TextJustify
	TextIndent            TextIndent
	TextTransform         TextTransform
	WhiteSpaceCollapse    WhiteSpaceCollapse
	TextWrapMode          TextWrapMode
	TextWrapStyle         TextWrapStyle
	WordBreak             WordBreak
	OverflowWrap          OverflowWrap
	LineBreak             LineBreak
	Hyphens               Hyphens
	LetterSpacing         Length // normal or px/%
	WordSpacing           Length
	TabSize               Length // UnitNumber = number of spaces
	Direction             Direction
	WritingMode           WritingMode
	TextOrientation       TextOrientation
	TextRendering         TextRendering
	TextShadow            []Shadow
	TextUnderlinePosition TextUnderlinePosition
	TextUnderlineOffset   Length
	TextDecorationSkipInk TextDecorationSkipInk
	TextEmphasisStyle     TextEmphasisStyle
	TextEmphasisColor     Color
	TextEmphasisPosition  TextEmphasisPosition

	ListStyleType     CounterStyleRef
	ListStylePosition ListStylePosition
	ListStyleImage    Image

	Visibility        Visibility
	Cursor            Cursor
	Quotes            Quotes
	BorderCollapse    BorderCollapse
	BorderSpacing     Spacing
	CaptionSide       CaptionSide
	EmptyCells        EmptyCells
	PointerEvents     PointerEvents
	CaretColor        AutoColor
	AccentColor       AutoColor
	ScrollbarColor    ScrollbarColor // webkitscrollbar.go
	ColorScheme       ColorScheme
	Orphans           int
	Widows            int
	ImageRendering    ImageRendering
	ImageOrientation  ImageOrientation
	ForcedColorAdjust ForcedColorAdjust
	PrintColorAdjust  PrintColorAdjust
	InterpolateSize   InterpolateSize
	DynamicRangeLimit DynamicRangeLimit

	// SVG inherited properties
	Fill                      Paint
	FillOpacity               float64
	FillRule                  FillRule
	Stroke                    Paint
	StrokeWidth               Length
	StrokeOpacity             float64
	StrokeLinecap             StrokeLinecap
	StrokeLinejoin            StrokeLinejoin
	StrokeMiterlimit          float64
	StrokeDasharray           []Length // nil = none
	StrokeDashoffset          Length
	MarkerStart               string // url or "" (none)
	MarkerMid                 string
	MarkerEnd                 string
	PaintOrder                string // "normal" or e.g. "stroke fill markers"
	ClipRule                  FillRule
	ShapeRendering            ShapeRendering
	TextAnchor                TextAnchor
	DominantBaseline          DominantBaseline
	ColorInterpolation        ColorInterpolation
	ColorInterpolationFilters ColorInterpolation

	WebkitTextFillColor   Color
	WebkitTextStrokeWidth float64
	WebkitTextStrokeColor Color

	rootFontSize   float64
	rootLineHeight float64
	fontSizeKW     int8    // >0: font-size derives from keyword (index+1)
	fontSizeFactor float64 // multiplier applied to the keyword size
	// contentsParent is set on display:contents elements: the display of
	// the nearest ancestor that generates a box, so that its children can
	// be blockified as flex/grid items (CSS Display 3 §2.5, §2.7).
	contentsParent Display
}

// OriginalDisplayInline reports whether the element's display was
// inline-level before blockification (floats, abspos, flex/grid items).
// The static position of an absolutely positioned box depends on it.
func (cs *ComputedStyle) OriginalDisplayInline() bool { return cs.origInline }

// ResetStyle groups non-inherited properties.
//
// Most of them live in sub-groups held by pointer and shared copy on
// write with the initial style (resetshare.go): a style whose box sizes,
// margins, backgrounds, ... are all initial points at the initial
// style's group (most styles set only a few groups). Fields are promoted
// (cs.Width reads cs.ResetStyle.BoxResetStyle.Width). The fields that
// almost every style sets (display, the currentcolor-derived colors,
// overflow, ...) stay inline. Never assign grouped fields of a style you
// did not Clone; code in this package calls ownReset first.
type ResetStyle struct {
	Display Display
	// origInline records an inline-level display before blockification
	// (see OriginalDisplayInline).
	origInline bool
	Position   Position
	Float      Float
	Clear      Clear
	BoxSizing  BoxSizing

	// sizes and insets
	*BoxResetStyle
	// margins and paddings
	*SpacingResetStyle
	// border widths, styles and radii
	*BorderResetStyle

	BorderTopColor, BorderRightColor, BorderBottomColor, BorderLeftColor Color

	OverflowX Overflow
	OverflowY Overflow
	Opacity   float64

	*BackgroundResetStyle

	TextDecorationColor Color

	// flex, box alignment, gaps, table-layout
	*FlexResetStyle
	// generated content, counters, transitions, decoration, outline,
	// breaks, ...
	*MiscResetStyle

	OutlineColor    Color
	ColumnRuleColor Color

	UnicodeBidi UnicodeBidi
	Zoom        float64

	// RareResetStyle holds the non-inherited properties that few
	// elements set (grid, transforms, masks, animations, SVG geometry, ...).
	// It is shared with the initial style until the cascade writes one of
	// its properties (copy on write, ownRare); Clone copies it. Code
	// outside the cascade must only write rare fields of a style it got
	// from Clone or InitialStyle.
	*RareResetStyle

	// Extra holds computed values of non-inherited properties that have
	// no field of their own (storedProp), as their serialization, and the
	// list forms of column-rule-width/style/color (see ExtraProps).
	Extra ExtraProps
}

// BoxResetStyle groups the sizes and insets (ResetStyle.BoxResetStyle).
type BoxResetStyle struct {
	Width, Height       Length
	MinWidth, MinHeight Length
	MaxWidth, MaxHeight Length

	Top, Right, Bottom, Left Length
}

// SpacingResetStyle groups margins and paddings.
type SpacingResetStyle struct {
	MarginTop, MarginRight, MarginBottom, MarginLeft     Length
	PaddingTop, PaddingRight, PaddingBottom, PaddingLeft Length
}

// BorderResetStyle groups the border widths, styles and radii (the
// colors, derived from currentcolor in almost every style, are inline in
// ResetStyle).
type BorderResetStyle struct {
	BorderTopWidth, BorderRightWidth, BorderBottomWidth, BorderLeftWidth float64
	BorderTopStyle, BorderRightStyle, BorderBottomStyle, BorderLeftStyle BorderStyle

	BorderTopLeftRadius, BorderTopRightRadius, BorderBottomRightRadius, BorderBottomLeftRadius Radius
}

// BackgroundResetStyle groups the background properties.
type BackgroundResetStyle struct {
	BackgroundColor      Color
	BackgroundImage      []Image // nil entries = none
	BackgroundPositionX  []Length
	BackgroundPositionY  []Length
	BackgroundSize       []BgSize
	BackgroundRepeat     []BgRepeat
	BackgroundAttachment []BackgroundAttachment
	BackgroundOrigin     []BoxArea
	BackgroundClip       []BoxArea
	BackgroundBlendMode  []BlendMode
}

// FlexResetStyle groups flexbox, box alignment, gaps and table-layout.
type FlexResetStyle struct {
	FlexDirection FlexDirection
	FlexWrap      FlexWrap
	FlexGrow      float64
	FlexShrink    float64
	FlexBasis     Length // auto, content, or length
	Order         int

	AlignContent   Alignment
	AlignItems     Alignment
	AlignSelf      Alignment
	JustifyContent Alignment
	JustifyItems   Alignment
	JustifySelf    Alignment
	RowGap         Length // normal or length
	ColumnGap      Length

	TableLayout TableLayout
}

// MiscResetStyle groups the other commonly set reset properties.
type MiscResetStyle struct {
	ZIndex       ZIndex
	TextOverflow TextOverflow

	TextDecorationLine      TextDecorationLine
	TextDecorationStyle     TextDecorationStyle
	TextDecorationThickness Length // auto or length

	VerticalAlign VerticalAlign

	Content          Content
	CounterReset     []CounterOp
	CounterIncrement []CounterOp

	OutlineWidth  float64
	OutlineStyle  BorderStyle // includes auto
	OutlineOffset float64

	TransitionProperty       []string  // "all", "none" or property names
	TransitionDuration       []float64 // seconds
	TransitionTimingFunction []TimingFunction
	TransitionDelay          []float64
	TransitionBehavior       []TransitionBehavior

	Appearance Appearance
	UserSelect UserSelect

	BreakBefore BreakValue
	BreakAfter  BreakValue
	BreakInside BreakValue

	BoxDecorationBreak BoxDecorationBreak

	// legacy -webkit-box
	BoxOrient BoxOrient
	BoxAlign  BoxAlign
	BoxPack   BoxPack
}

// RareResetStyle groups rarely set non-inherited properties (see
// ResetStyle.RareResetStyle). Fields are promoted: cs.Transform reads
// cs.ResetStyle.RareResetStyle.Transform.
type RareResetStyle struct {
	// border-image-* (stored, not rendered yet)
	BorderImageSource Image
	BorderImageSlice  [4]Length // numbers (UnitNumber) or percentages
	BorderImageFill   bool
	BorderImageWidth  [4]Length // auto, number (UnitNumber) or length
	BorderImageOutset [4]Length // number (UnitNumber) or length
	BorderImageRepeat [2]BorderImageRepeat

	ScrollMarginTop, ScrollMarginRight, ScrollMarginBottom, ScrollMarginLeft     Length
	ScrollPaddingTop, ScrollPaddingRight, ScrollPaddingBottom, ScrollPaddingLeft Length

	Transform          TransformList
	TransformOrigin    TransformOrigin
	TransformBox       TransformBox
	TransformStyle     TransformStyle
	Translate          Translate
	Rotate             Rotate
	Scale              Scale
	Perspective        Length // none or px
	PerspectiveOrigin  Position2D
	BackfaceVisibility BackfaceVisibility

	BoxShadow []Shadow

	GridTemplateColumns GridTrackList
	GridTemplateRows    GridTrackList
	GridTemplateAreas   GridTemplateAreas
	GridAutoColumns     []TrackSize
	GridAutoRows        []TrackSize
	GridAutoFlow        GridAutoFlow
	GridRowStart        GridLine
	GridRowEnd          GridLine
	GridColumnStart     GridLine
	GridColumnEnd       GridLine

	CounterSet []CounterOp

	Filter         []FilterFunc
	BackdropFilter []FilterFunc
	Clip           ClipRect
	ClipPath       BasicShape
	ShapeOutside   BasicShape
	ShapeMargin    Length
	MaskImage      []Image // nil entries = none; use MaskLayers()
	MaskMode       []MaskMode
	MaskRepeat     []BgRepeat
	MaskPositionX  []Length
	MaskPositionY  []Length
	MaskSize       []BgSize
	MaskClip       []BoxArea
	MaskOrigin     []BoxArea
	MaskComposite  []CompositeOp
	MixBlendMode   BlendMode
	Isolation      Isolation

	AnimationName           []string // "none" entries allowed
	AnimationDuration       []float64
	AnimationTimingFunction []TimingFunction
	AnimationDelay          []float64
	AnimationIterationCount []float64 // +Inf = infinite
	AnimationDirection      []AnimationDirection
	AnimationFillMode       []AnimationFillMode
	AnimationPlayState      []AnimationPlayState
	AnimationComposition    []CompositeOperation

	WillChange        WillChange
	Contain           Containment
	ContentVisibility ContentVisibility
	ContainerType     ContainerType
	ContainerName     []string

	ColumnCount     IntOrAuto
	ColumnWidth     Length
	ColumnRuleWidth float64
	ColumnRuleStyle BorderStyle
	ColumnFill      ColumnFill
	ColumnSpan      ColumnSpan

	ObjectFit      ObjectFit
	ObjectPosition Position2D

	Resize              Resize
	TouchAction         TouchActions
	ScrollBehavior      ScrollBehavior
	OverscrollBehaviorX OverscrollBehavior
	OverscrollBehaviorY OverscrollBehavior
	ScrollbarWidth      ScrollbarWidth
	AspectRatio         AspectRatio
	LineClamp           IntOrAuto // Auto = none

	StopColor         Color
	StopOpacity       float64
	FloodColor        Color
	FloodOpacity      float64
	LightingColor     Color
	VectorEffect      VectorEffect
	AlignmentBaseline AlignmentBaseline
	BaselineShift     Length
	MaskType          MaskType
	X, Y, Cx, Cy, R   Length
	Rx, Ry            Length // auto allowed
	D                 string // path data, "" = none

	// anchor positioning (anchor_props.go)
	AnchorName           []string // nil = none
	AnchorScope          []string // nil = none, ["all"] = all
	PositionAnchor       PositionAnchor
	PositionArea         PositionArea
	PositionTryFallbacks []PositionTryOption // nil = none
	PositionTryOrder     PositionTryOrder
	PositionVisibility   PositionVisibility
}

// BorderTop etc. return a border side.
func (cs *ComputedStyle) BorderTop() BorderSide {
	return BorderSide{cs.BorderTopWidth, cs.BorderTopStyle, cs.BorderTopColor}
}
func (cs *ComputedStyle) BorderRight() BorderSide {
	return BorderSide{cs.BorderRightWidth, cs.BorderRightStyle, cs.BorderRightColor}
}
func (cs *ComputedStyle) BorderBottom() BorderSide {
	return BorderSide{cs.BorderBottomWidth, cs.BorderBottomStyle, cs.BorderBottomColor}
}
func (cs *ComputedStyle) BorderLeft() BorderSide {
	return BorderSide{cs.BorderLeftWidth, cs.BorderLeftStyle, cs.BorderLeftColor}
}

// WhiteSpace returns the legacy white-space keyword closest to the
// white-space-collapse / text-wrap-mode pair.
func (cs *ComputedStyle) WhiteSpace() WhiteSpace {
	wrap := cs.TextWrapMode == TextWrapModeWrap
	switch cs.WhiteSpaceCollapse {
	case WhiteSpaceCollapsePreserve:
		if wrap {
			return WhiteSpacePreWrap
		}
		return WhiteSpacePre
	case WhiteSpaceCollapsePreserveBreaks:
		return WhiteSpacePreLine
	case WhiteSpaceCollapseBreakSpaces:
		return WhiteSpaceBreakSpaces
	}
	if wrap {
		return WhiteSpaceNormal
	}
	return WhiteSpaceNowrap
}

// RootFontSize returns the root element's computed font size.
func (cs *ComputedStyle) RootFontSize() float64 {
	if cs.rootFontSize == 0 {
		return 16
	}
	return cs.rootFontSize
}

// LineHeightPx returns the used line height in px ("normal" ≈ 1.2em).
func (cs *ComputedStyle) LineHeightPx() float64 { return cs.LineHeight.Px(cs.FontSize) }

// IsFloating reports float != none.
func (cs *ComputedStyle) IsFloating() bool { return cs.Float != FloatNone }

// IsOutOfFlowPositioned reports absolute/fixed positioning.
func (cs *ComputedStyle) IsOutOfFlowPositioned() bool {
	return cs.Position == PositionAbsolute || cs.Position == PositionFixed
}

// IsPositioned reports position != static.
func (cs *ComputedStyle) IsPositioned() bool { return cs.Position != PositionStatic }

// IsVertical reports a vertical writing mode.
func (cs *ComputedStyle) IsVertical() bool {
	return cs.WritingMode != WritingModeHorizontalTb
}

// EffectiveTransform returns the transform combined with the individual
// translate/rotate/scale properties (translate, rotate, scale, transform
// order per CSS Transforms 2).
func (cs *ComputedStyle) EffectiveTransform() TransformList {
	var out TransformList
	if !cs.Translate.None {
		out = append(out, TransformFunc{Kind: TfTranslate3d, L: [3]Length{cs.Translate.X, cs.Translate.Y, Px(cs.Translate.Z)}})
	}
	if !cs.Rotate.None {
		if cs.Rotate.X == 0 && cs.Rotate.Y == 0 {
			out = append(out, TransformFunc{Kind: TfRotate, N: []float64{cs.Rotate.Angle * signf(cs.Rotate.Z)}})
		} else {
			out = append(out, TransformFunc{Kind: TfRotate3d, N: []float64{cs.Rotate.X, cs.Rotate.Y, cs.Rotate.Z, cs.Rotate.Angle}})
		}
	}
	if !cs.Scale.None {
		out = append(out, TransformFunc{Kind: TfScale3d, N: []float64{cs.Scale.X, cs.Scale.Y, cs.Scale.Z}})
	}
	return append(out, cs.Transform...)
}

func signf(v float64) float64 {
	if v < 0 {
		return -1
	}
	return 1
}

// BackgroundLayers expands the background longhand lists into layers; the
// number of layers is the number of background-image entries and other
// lists repeat as needed. Layers are ordered top-most first.
func (cs *ComputedStyle) BackgroundLayers() []BackgroundLayer {
	n := len(cs.BackgroundImage)
	if n == 0 {
		return nil
	}
	out := make([]BackgroundLayer, n)
	for i := range out {
		l := &out[i]
		l.Image = cs.BackgroundImage[i]
		l.Position = Position2D{X: cycle(cs.BackgroundPositionX, i, Pct(0)), Y: cycle(cs.BackgroundPositionY, i, Pct(0))}
		l.Size = cycle(cs.BackgroundSize, i, BgSize{W: LengthAuto, H: LengthAuto})
		l.Repeat = cycle(cs.BackgroundRepeat, i, BgRepeat{})
		l.Attachment = cycle(cs.BackgroundAttachment, i, BackgroundAttachmentScroll)
		l.Origin = cycle(cs.BackgroundOrigin, i, BoxAreaPaddingBox)
		l.Clip = cycle(cs.BackgroundClip, i, BoxAreaBorderBox)
		l.BlendMode = cycle(cs.BackgroundBlendMode, i, BlendModeNormal)
	}
	return out
}

// MaskLayer is one expanded layer of the mask-* properties.
type MaskLayer struct {
	Image     Image // nil = none
	Position  Position2D
	Size      BgSize
	Repeat    BgRepeat
	Origin    BoxArea
	Clip      BoxArea // BoxAreaNoClip allowed
	Mode      MaskMode
	Composite CompositeOp
}

// MaskLayers expands the mask longhand lists into layers (top-most first),
// like BackgroundLayers. It returns nil when every mask-image is none.
func (cs *ComputedStyle) MaskLayers() []MaskLayer {
	n := len(cs.MaskImage)
	any := false
	for _, im := range cs.MaskImage {
		if im != nil {
			any = true
		}
	}
	if n == 0 || !any {
		return nil
	}
	out := make([]MaskLayer, n)
	for i := range out {
		l := &out[i]
		l.Image = cs.MaskImage[i]
		l.Position = Position2D{X: cycle(cs.MaskPositionX, i, Pct(0)), Y: cycle(cs.MaskPositionY, i, Pct(0))}
		l.Size = cycle(cs.MaskSize, i, BgSize{W: LengthAuto, H: LengthAuto})
		l.Repeat = cycle(cs.MaskRepeat, i, BgRepeat{})
		l.Origin = cycle(cs.MaskOrigin, i, BoxAreaBorderBox)
		l.Clip = cycle(cs.MaskClip, i, BoxAreaBorderBox)
		l.Mode = cycle(cs.MaskMode, i, MaskModeMatchSource)
		l.Composite = cycle(cs.MaskComposite, i, CompositeOpAdd)
	}
	return out
}

func cycle[T any](s []T, i int, def T) T {
	if len(s) == 0 {
		return def
	}
	return s[i%len(s)]
}

// Clone returns a shallow copy (slices and maps are shared and must be
// treated as immutable).
func (cs *ComputedStyle) Clone() *ComputedStyle {
	c := *cs
	if cs.RareResetStyle != nil {
		r := *cs.RareResetStyle
		c.RareResetStyle = &r
	}
	c.rareShared = false
	if cs.InheritedStyle != nil {
		i := *cs.InheritedStyle
		c.InheritedStyle = &i
	}
	c.inhShared = false
	c.ResetStyle.ownGroups()
	c.resShared = 0
	return &c
}

// CloneSharedRare is Clone for a copy that is only written through the
// property setters of this package (InterpolateProperty, CopyProperty,
// CompositeProperty, AccumulateIteration): the
// copy shares cs's rare reset group (about 3 KB), its reset sub-groups
// and its inherited group until a setter writes a property of a group,
// which copies it first.
// Animations compose a clone of the base style per animated element and
// frame, and most animate no rare property. Never assign rare, grouped
// reset or inherited fields of the copy directly.
func (cs *ComputedStyle) CloneSharedRare() *ComputedStyle {
	// both sides share the groups: a write through cs copies too
	if !cs.rareShared && cs.RareResetStyle != nil && cs.RareResetStyle != initialRare {
		cs.rareShared = true
	}
	if !cs.inhShared && cs.InheritedStyle != nil {
		cs.inhShared = true
	}
	if cs.resShared != resAll {
		cs.resShared = resAll
	}
	c := *cs
	return &c
}

// ownRare gives cs its own copy of the rare reset group if it still
// shares the initial style's (copy on write in the cascade) or the one
// of the style it was cloned from (CloneSharedRare).
func (cs *ComputedStyle) ownRare() {
	if cs.RareResetStyle != nil && (cs.RareResetStyle == initialRare || cs.rareShared) {
		r := *cs.RareResetStyle
		cs.RareResetStyle = &r
	}
	cs.rareShared = false
}

// initialRare is the initial style's rare reset group, shared (read-only)
// by every style that sets none of its properties.
var initialRare *RareResetStyle

// InitialStyle returns a fresh copy of the initial computed style.
func InitialStyle() *ComputedStyle {
	ensureInit()
	return initialStyle.Clone()
}
