package css

import (
	"math"
	"strconv"
	"strings"
)

// defineProperties registers every longhand property.
func defineProperties() {
	const (
		inh   = true
		reset = false
	)
	lp := func(name string, inherited bool, initial, field string, parse parseFn) *propDef {
		return longhand(name, inherited, initial, field, parse, computeLength)
	}
	en := func(name string, inherited bool, initial, field string, parse parseFn) *propDef {
		return longhand(name, inherited, initial, field, parse, nil)
	}
	col := func(name string, inherited bool, initial, field string) *propDef {
		d := longhand(name, inherited, initial, field, colorP, computeColor)
		d.animatable = true
		return d
	}
	num := func(name string, inherited bool, initial, field string, parse parseFn) *propDef {
		d := longhand(name, inherited, initial, field, parse, nil)
		d.animatable = true
		return d
	}

	// --- high priority: things other values depend on
	d := longhand("color", inh, "canvastext", "Color", colorP, func(cx *computeCtx, v any) any {
		sc := v.(*specColor)
		if sc.kind == scCurrent {
			c := cx.parent.Color
			c.Current = false
			return c
		}
		pc := cx.parent.Color
		pc.Current = false
		return sc.resolveCtx(pc, cx.dark, &cx.lc)
	})
	d.priority, d.animatable = 3, true
	longhand("font-family", inh, "serif", "FontFamily", fontFamilyP, nil).priority = 1
	d = longhand("font-size", inh, "medium", "FontSize", fontSizeP, computeFontSize)
	d.priority, d.animatable = 2, true
	d.format = func(v any) string { return FormatNumber(v.(float64)) + "px" }
	d = longhand("line-height", inh, "normal", "LineHeight", lineHeightP, computeLineHeight)
	d.priority, d.animatable = 3, true
	longhand("writing-mode", inh, "horizontal-tb", "WritingMode", enumP[WritingMode](writingModeNames, map[string]string{
		"lr": "horizontal-tb", "lr-tb": "horizontal-tb", "rl": "horizontal-tb", "rl-tb": "horizontal-tb",
		"tb": "vertical-lr", "tb-rl": "vertical-rl"}), nil).priority = 1
	longhand("direction", inh, "ltr", "Direction", enumP[Direction](directionNames, nil), nil).priority = 1
	longhand("color-scheme", inh, "normal", "ColorScheme", colorSchemeP, nil).priority = 1
	d = num("zoom", reset, "1", "Zoom", zoomP)
	d.priority = 1

	// --- fonts
	d = longhand("font-weight", inh, "normal", "FontWeight", fontWeightP, computeFontWeight)
	d.animatable = true
	en("font-style", inh, "normal", "FontStyle", fontStyleP)
	d = num("font-stretch", inh, "normal", "FontStretch", fontStretchP)
	d.format = func(v any) string { return FormatNumber(v.(float64)) + "%" }
	en("font-variant-caps", inh, "normal", "FontVariantCaps", enumP[FontVariantCaps](fontVariantCapsNames, nil))
	en("font-variant-numeric", inh, "normal", "FontVariantNumeric", keywordSetP(false, numericGroups...))
	en("font-variant-ligatures", inh, "normal", "FontVariantLigatures", keywordSetP(true, ligatureGroups...))
	en("font-variant-east-asian", inh, "normal", "FontVariantEastAsian", keywordSetP(false, eastAsianGroups...))
	en("font-variant-position", inh, "normal", "FontVariantPosition", enumP[FontVariantPosition](fontVariantPositionNames, nil))
	en("font-feature-settings", inh, "normal", "FontFeatureSettings", fontFeatureP(false))
	en("font-variation-settings", inh, "normal", "FontVariationSettings", fontFeatureP(true))
	en("font-kerning", inh, "auto", "FontKerning", enumP[FontKerning](fontKerningNames, nil))
	en("font-optical-sizing", inh, "auto", "FontOpticalSizing", enumP[FontOpticalSizing](fontOpticalSizingNames, nil))
	d = en("font-size-adjust", inh, "none", "FontSizeAdjust", func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return 0.0, true
		}
		if _, ok := p.keyword("from-font"); ok {
			return 0.5, true
		}
		p.keyword("ex-height", "cap-height", "ch-width", "ic-width", "ic-height")
		return numberItemAny(p, 0)
	})
	d.format = func(v any) string {
		if v.(float64) == 0 {
			return "none"
		}
		return FormatNumber(v.(float64))
	}
	en("font-synthesis", inh, "weight style small-caps", "FontSynthesis", func(p *vcur) (any, bool) {
		if _, ok := p.keyword("none"); ok {
			return "none", true
		}
		return keywordSetP(false, []string{"weight"}, []string{"style"}, []string{"small-caps"}, []string{"position"})(p)
	})
	ignoredProp("font-synthesis-weight", inh, "auto", enumP[Isolation]([]string{"auto", "none"}, nil))
	ignoredProp("font-synthesis-style", inh, "auto", enumP[Isolation]([]string{"auto", "none"}, nil))
	ignoredProp("font-synthesis-small-caps", inh, "auto", enumP[Isolation]([]string{"auto", "none"}, nil))
	ignoredProp("font-variant-alternates", inh, "normal", nil)
	ignoredProp("font-variant-emoji", inh, "normal", enumP[Isolation]([]string{"normal", "text", "emoji", "unicode"}, nil))
	ignoredProp("font-palette", inh, "normal", nil)
	ignoredProp("font-language-override", inh, "normal", nil)

	// --- text
	en("text-align", inh, "start", "TextAlign", enumP[TextAlign](textAlignNames, map[string]string{
		"-webkit-match-parent": "match-parent", "-webkit-auto": "start"}))
	en("text-align-last", inh, "auto", "TextAlignLast", enumP[TextAlignLast](textAlignLastNames, nil))
	en("text-justify", inh, "auto", "TextJustify", enumP[TextJustify](textJustifyNames, map[string]string{"distribute": "inter-character"}))
	d = longhand("text-indent", inh, "0", "TextIndent", textIndentP, computeTextIndent)
	d.animatable = true
	en("text-transform", inh, "none", "TextTransform", enumP[TextTransform](textTransformNames, nil))
	en("white-space-collapse", inh, "collapse", "WhiteSpaceCollapse", enumP[WhiteSpaceCollapse](whiteSpaceCollapseNames, nil))
	en("text-wrap-mode", inh, "wrap", "TextWrapMode", enumP[TextWrapMode](textWrapModeNames, nil))
	en("text-wrap-style", inh, "auto", "TextWrapStyle", enumP[TextWrapStyle](textWrapStyleNames, nil))
	en("word-break", inh, "normal", "WordBreak", enumP[WordBreak](wordBreakNames, nil))
	en("overflow-wrap", inh, "normal", "OverflowWrap", enumP[OverflowWrap](overflowWrapNames, nil))
	alias("word-wrap", "overflow-wrap")
	en("line-break", inh, "auto", "LineBreak", enumP[LineBreak](lineBreakNames, nil))
	alias("-webkit-line-break", "line-break")
	en("hyphens", inh, "manual", "Hyphens", enumP[Hyphens](hyphensNames, nil))
	d = lp("letter-spacing", inh, "normal", "LetterSpacing", lengthP(fNeg|fPct, "normal"))
	d.animatable = true
	d = lp("word-spacing", inh, "normal", "WordSpacing", lengthP(fNeg|fPct, "normal"))
	d.animatable = true
	d = longhand("tab-size", inh, "8", "TabSize", func(p *vcur) (any, bool) {
		c := p.peek()
		if c != nil && c.Type == NumberToken {
			if c.Num < 0 {
				return nil, false
			}
			p.i++
			return Length{Value: c.Num, Unit: UnitNumber}, true
		}
		if c != nil && c.Type == FunctionToken {
			if n, ok := parseNumberCV(c); ok {
				p.i++
				return Length{Value: math.Max(0, n), Unit: UnitNumber}, true
			}
		}
		l, ok := parseLengthCV(c, fNoZeroNum)
		if !ok {
			return nil, false
		}
		p.i++
		return l, true
	}, func(cx *computeCtx, v any) any {
		l := v.(Length)
		if l.Unit == UnitNumber {
			return l
		}
		return cx.length(l)
	})
	en("unicode-bidi", reset, "normal", "UnicodeBidi", enumP[UnicodeBidi](unicodeBidiNames, map[string]string{
		"-webkit-isolate": "isolate", "-webkit-isolate-override": "isolate-override", "-webkit-plaintext": "plaintext"}))
	en("text-orientation", inh, "mixed", "TextOrientation", enumP[TextOrientation](textOrientationNames, map[string]string{
		"sideways-right": "sideways", "vertical-right": "mixed"}))
	alias("-webkit-text-orientation", "text-orientation")
	en("text-rendering", inh, "auto", "TextRendering", enumP[TextRendering](textRenderingNames, nil))
	d = longhand("text-shadow", inh, "none", "TextShadow", shadowListP(false, false), computeShadows)
	d.animatable = true
	d = longhand("text-decoration-line", reset, "none", "TextDecorationLine", textDecorationLineP, nil)
	en("text-decoration-style", reset, "solid", "TextDecorationStyle", enumP[TextDecorationStyle](textDecorationStyleNames, nil))
	col("text-decoration-color", reset, "currentcolor", "TextDecorationColor")
	lp("text-decoration-thickness", reset, "auto", "TextDecorationThickness", func(p *vcur) (any, bool) {
		if _, ok := p.keyword("from-font"); ok {
			return LengthAuto, true
		}
		return lengthP(fPct, "auto")(p)
	})
	en("text-underline-position", inh, "auto", "TextUnderlinePosition", func(p *vcur) (any, bool) {
		// auto | [ from-font | under ] || [ left | right ]
		if _, ok := p.keyword("auto"); ok {
			return enumIndex[TextUnderlinePosition](textUnderlinePositionNames, "auto"), true
		}
		vert, side := "", ""
		for !p.done() {
			k, ok := p.keyword("under", "from-font", "left", "right")
			if !ok {
				return nil, false
			}
			if k == "left" || k == "right" {
				if side != "" {
					return nil, false
				}
				side = k
			} else {
				if vert != "" {
					return nil, false
				}
				vert = k
			}
		}
		if vert == "" {
			vert = side
		}
		if vert == "" {
			return nil, false
		}
		return enumIndex[TextUnderlinePosition](textUnderlinePositionNames, vert), true
	})
	lp("text-underline-offset", inh, "auto", "TextUnderlineOffset", lengthP(fNeg|fPct, "auto"))
	en("text-decoration-skip-ink", inh, "auto", "TextDecorationSkipInk", enumP[TextDecorationSkipInk](textDecorationSkipInkNames, nil))
	en("text-overflow", reset, "clip", "TextOverflow", func(p *vcur) (any, bool) {
		var first TextOverflow
		for n := 0; n < 2 && !p.done(); n++ {
			c := p.peek()
			var v TextOverflow
			switch {
			case c.Type == StringToken:
				v = TextOverflowEllipsis
				p.i++
			case c.Type == FunctionToken && c.IsFunction("fade"):
				p.i++
			default:
				x, ok := enumItem[TextOverflow](textOverflowNames, map[string]string{"fade": "clip"})(p)
				if !ok {
					return nil, false
				}
				v = x
			}
			if n == 0 {
				first = v
			}
		}
		return first, true
	})
	d = longhand("vertical-align", reset, "baseline", "VerticalAlign", verticalAlignP, computeVerticalAlign)
	d.animatable = true
	ignoredProp("text-size-adjust", inh, "auto", nil)
	alias("-webkit-text-size-adjust", "text-size-adjust")
	longhand("text-emphasis-style", inh, "none", "TextEmphasisStyle", textEmphasisStyleP, computeTextEmphasisStyle) // textemphasis.go
	col("text-emphasis-color", inh, "currentcolor", "TextEmphasisColor")
	longhand("text-emphasis-position", inh, "over", "TextEmphasisPosition", textEmphasisPositionP, computeTextEmphasisPosition)
	ignoredProp("hyphenate-character", inh, "auto", nil)
	alias("-webkit-hyphenate-character", "hyphenate-character")
	ignoredProp("text-spacing-trim", inh, "normal", nil)
	ignoredProp("text-autospace", inh, "normal", nil)
	ignoredProp("ruby-position", inh, "alternate", nil)
	ignoredProp("ruby-align", inh, "space-around", nil)

	// --- lists, generated content
	en("list-style-type", inh, "disc", "ListStyleType", listStyleTypeP)
	en("list-style-position", inh, "outside", "ListStylePosition", enumP[ListStylePosition](listStylePositionNames, nil))
	longhand("list-style-image", inh, "none", "ListStyleImage", imageOrNoneP, computeImage)
	longhand("content", reset, "normal", "Content", contentP, computeContent)
	en("quotes", inh, "auto", "Quotes", quotesP)
	en("counter-reset", reset, "none", "CounterReset", counterOpsP(0, true))
	en("counter-increment", reset, "none", "CounterIncrement", counterOpsP(1, false))
	en("counter-set", reset, "none", "CounterSet", counterOpsP(0, false))

	// --- visibility, interaction
	en("visibility", inh, "visible", "Visibility", enumP[Visibility](visibilityNames, nil))
	longhand("cursor", inh, "auto", "Cursor", cursorP, computeCursor)
	en("pointer-events", inh, "auto", "PointerEvents", enumP[PointerEvents](pointerEventsNames, nil))
	en("user-select", reset, "auto", "UserSelect", enumP[UserSelect](userSelectNames, nil))
	alias("-webkit-user-select", "user-select")
	longhand("caret-color", inh, "auto", "CaretColor", autoColorP, computeAutoColor).animatable = true
	longhand("accent-color", inh, "auto", "AccentColor", autoColorP, computeAutoColor).animatable = true
	en("orphans", inh, "2", "Orphans", intP(1))
	en("widows", inh, "2", "Widows", intP(1))
	en("image-rendering", inh, "auto", "ImageRendering", enumP[ImageRendering](imageRenderingNames, map[string]string{
		"optimizespeed": "pixelated", "optimizequality": "smooth", "-webkit-optimize-contrast": "crisp-edges"}))
	en("image-orientation", inh, "from-image", "ImageOrientation", enumP[ImageOrientation](imageOrientationNames, nil))
	en("forced-color-adjust", inh, "auto", "ForcedColorAdjust", enumP[ForcedColorAdjust](forcedColorAdjustNames, nil))
	en("print-color-adjust", inh, "economy", "PrintColorAdjust", enumP[PrintColorAdjust](printColorAdjustNames, nil))
	alias("-webkit-print-color-adjust", "print-color-adjust")
	d = longhand("dynamic-range-limit", inh, "no-limit", "DynamicRangeLimit", dynamicRangeLimitP, computeDynamicRangeLimit)
	d.format = func(v any) string { return v.(DynamicRangeLimit).String() }
	en("resize", reset, "none", "Resize", enumP[Resize](resizeNames, nil))
	en("appearance", reset, "none", "Appearance", func(p *vcur) (any, bool) {
		id, ok := p.ident()
		if !ok || isWideKeyword(id) {
			return nil, false
		}
		for i, n := range appearanceNames {
			if n == id {
				switch a := Appearance(i); a {
				case AppearancePushButton, AppearanceSquareButton, AppearanceSliderHorizontal:
					return nil, false // dropped from Chromium (156 rejects them)
				default:
					return a, true
				}
			}
		}
		if id == "slider-vertical" {
			return AppearanceAuto, true // deprecated, still accepted by Chromium
		}
		return nil, false // Safari-only values (-apple-pay-button) are invalid in Chromium
	})
	alias("-webkit-appearance", "appearance")
	en("touch-action", reset, "auto", "TouchAction", touchActionP)
	en("scroll-behavior", reset, "auto", "ScrollBehavior", enumP[ScrollBehavior](scrollBehaviorNames, nil))
	en("overscroll-behavior-x", reset, "auto", "OverscrollBehaviorX", enumP[OverscrollBehavior](overscrollBehaviorNames, nil))
	en("overscroll-behavior-y", reset, "auto", "OverscrollBehaviorY", enumP[OverscrollBehavior](overscrollBehaviorNames, nil))
	alias("overscroll-behavior-inline", "overscroll-behavior-x")
	alias("overscroll-behavior-block", "overscroll-behavior-y")
	en("scrollbar-width", reset, "auto", "ScrollbarWidth", enumP[ScrollbarWidth](scrollbarWidthNames, nil))
	longhand("scrollbar-color", inh, "auto", "ScrollbarColor", scrollbarColorP, computeScrollbarColor) // webkitscrollbar.go
	ignoredProp("scrollbar-gutter", reset, "auto", nil)
	ignoredProp("-webkit-tap-highlight-color", inh, "black", nil)
	ignoredProp("-webkit-font-smoothing", inh, "auto", nil)
	ignoredProp("-webkit-user-drag", reset, "auto", nil)
	ignoredProp("-webkit-user-modify", inh, "read-only", nil)
	ignoredProp("-webkit-rtl-ordering", inh, "logical", nil)
	ignoredProp("overflow-anchor", reset, "auto", nil)
	ignoredProp("overflow-clip-margin", reset, "0px", nil)
	ignoredProp("speak", inh, "auto", nil)
	en("interpolate-size", inh, "numeric-only", "InterpolateSize", enumP[InterpolateSize](interpolateSizeNames, nil))
	ignoredProp("field-sizing", reset, "fixed", nil)
	ignoredProp("view-transition-name", reset, "none", nil)
	ignoredProp("view-transition-class", reset, "none", nil)
	// anchor positioning (anchor_props.go)
	en("anchor-name", reset, "none", "AnchorName", dashedListP(false))
	en("anchor-scope", reset, "none", "AnchorScope", dashedListP(true))
	en("position-anchor", reset, "normal", "PositionAnchor", positionAnchorP)
	en("position-area", reset, "none", "PositionArea", positionAreaP)
	en("position-try-fallbacks", reset, "none", "PositionTryFallbacks", positionTryFallbacksP)
	en("position-try-order", reset, "normal", "PositionTryOrder", enumP[PositionTryOrder](positionTryOrderNames, nil))
	en("position-visibility", reset, "anchors-visible", "PositionVisibility", positionVisibilityTypedP)
	ignoredProp("timeline-scope", reset, "none", nil)
	ignoredProp("animation-timeline", reset, "auto", nil)
	ignoredProp("animation-range-start", reset, "normal", nil)
	ignoredProp("animation-range-end", reset, "normal", nil)
	ignoredProp("scroll-timeline-name", reset, "none", nil)
	ignoredProp("scroll-timeline-axis", reset, "block", nil)
	ignoredProp("view-timeline-name", reset, "none", nil)
	ignoredProp("view-timeline-axis", reset, "block", nil)
	ignoredProp("view-timeline-inset", reset, "auto", nil)
	ignoredProp("contain-intrinsic-width", reset, "none", nil)
	ignoredProp("contain-intrinsic-height", reset, "none", nil)
	ignoredProp("scroll-snap-type", reset, "none", nil)
	ignoredProp("scroll-snap-align", reset, "none", nil)
	ignoredProp("scroll-snap-stop", reset, "normal", nil)
	for _, side := range []string{"Top", "Right", "Bottom", "Left"} {
		ls := lower(side)
		lp("scroll-margin-"+ls, reset, "0px", "ScrollMargin"+side, lengthP(fNeg)).animatable = true
		lp("scroll-padding-"+ls, reset, "auto", "ScrollPadding"+side, lengthP(fPct, "auto")).animatable = true
	}
	ignoredProp("offset-path", reset, "none", nil)
	ignoredProp("offset-distance", reset, "0px", nil)
	ignoredProp("offset-rotate", reset, "auto", nil)
	ignoredProp("offset-anchor", reset, "auto", nil)
	ignoredProp("offset-position", reset, "normal", nil)
	ignoredProp("math-style", inh, "normal", nil)
	ignoredProp("math-depth", inh, "0", nil)
	ignoredProp("math-shift", inh, "normal", nil)
	ignoredProp("initial-letter", reset, "normal", nil)
	ignoredProp("reading-flow", reset, "normal", nil)
	ignoredProp("-webkit-box-flex", reset, "0", nil)
	ignoredProp("-webkit-box-ordinal-group", reset, "1", nil)
	ignoredProp("-webkit-box-direction", reset, "normal", nil)
	ignoredProp("-webkit-box-reflect", reset, "none", nil)
	ignoredProp("-webkit-mask-box-image", reset, "none", nil)
	// other legacy -webkit- longhands Chromium still exposes (no effect here)
	for _, n := range []string{"-webkit-mask-box-image-source", "-webkit-mask-box-image-slice", "-webkit-mask-box-image-width",
		"-webkit-mask-box-image-outset", "-webkit-mask-box-image-repeat", "-webkit-transform-origin-x", "-webkit-transform-origin-y",
		"-webkit-transform-origin-z", "-webkit-perspective-origin-x", "-webkit-perspective-origin-y", "-webkit-app-region"} {
		ignoredProp(n, reset, "", nil)
	}
	for _, n := range []string{"-webkit-border-vertical-spacing", "-webkit-text-combine",
		"-webkit-text-decorations-in-effect"} {
		ignoredProp(n, inh, "", nil)
	}
	alias("-epub-text-combine", "-webkit-text-combine")
	ignoredProp("-webkit-locale", inh, "auto", nil)
	ignoredProp("-webkit-text-security", inh, "none", nil)

	// --- tables
	en("border-collapse", inh, "separate", "BorderCollapse", enumP[BorderCollapse](borderCollapseNames, nil))
	longhand("border-spacing", inh, "0", "BorderSpacing", borderSpacingP, computeBorderSpacing).animatable = true
	alias("-webkit-border-horizontal-spacing", "border-spacing")
	en("caption-side", inh, "top", "CaptionSide", enumP[CaptionSide](captionSideNames, map[string]string{"block-start": "top", "block-end": "bottom"}))
	en("empty-cells", inh, "show", "EmptyCells", enumP[EmptyCells](emptyCellsNames, nil))
	en("table-layout", reset, "auto", "TableLayout", enumP[TableLayout](tableLayoutNames, nil))

	// --- SVG inherited
	longhand("fill", inh, "black", "Fill", paintP, computePaint).animatable = true
	num("fill-opacity", inh, "1", "FillOpacity", alphaP)
	en("fill-rule", inh, "nonzero", "FillRule", enumP[FillRule](fillRuleNames, nil))
	longhand("stroke", inh, "none", "Stroke", paintP, computePaint).animatable = true
	lp("stroke-width", inh, "1px", "StrokeWidth", lengthP(fPct|fNum)).animatable = true
	num("stroke-opacity", inh, "1", "StrokeOpacity", alphaP)
	en("stroke-linecap", inh, "butt", "StrokeLinecap", enumP[StrokeLinecap](strokeLinecapNames, nil))
	en("stroke-linejoin", inh, "miter", "StrokeLinejoin", enumP[StrokeLinejoin](strokeLinejoinNames, nil))
	num("stroke-miterlimit", inh, "4", "StrokeMiterlimit", numberP(1))
	longhand("stroke-dasharray", inh, "none", "StrokeDasharray", dashArrayP, computeLengthList)
	lp("stroke-dashoffset", inh, "0", "StrokeDashoffset", lengthP(fNeg|fPct|fNum)).animatable = true
	en("marker-start", inh, "none", "MarkerStart", urlOrNoneP)
	en("marker-mid", inh, "none", "MarkerMid", urlOrNoneP)
	en("marker-end", inh, "none", "MarkerEnd", urlOrNoneP)
	en("paint-order", inh, "normal", "PaintOrder", paintOrderP)
	en("clip-rule", inh, "nonzero", "ClipRule", enumP[FillRule](fillRuleNames, nil))
	en("shape-rendering", inh, "auto", "ShapeRendering", enumP[ShapeRendering](shapeRenderingNames, nil))
	en("text-anchor", inh, "start", "TextAnchor", enumP[TextAnchor](textAnchorNames, nil))
	en("dominant-baseline", inh, "auto", "DominantBaseline", enumP[DominantBaseline](dominantBaselineNames, map[string]string{
		"use-script": "auto", "no-change": "auto", "reset-size": "auto", "text-after-edge": "text-bottom",
		"text-before-edge": "text-top"}))
	en("color-interpolation", inh, "srgb", "ColorInterpolation", enumP[ColorInterpolation](colorInterpolationNames, nil))
	en("color-interpolation-filters", inh, "linearrgb", "ColorInterpolationFilters", enumP[ColorInterpolation](colorInterpolationNames, nil))
	col("-webkit-text-fill-color", inh, "currentcolor", "WebkitTextFillColor")
	longhand("-webkit-text-stroke-width", inh, "0", "WebkitTextStrokeWidth", borderWidthP, computePx)
	col("-webkit-text-stroke-color", inh, "currentcolor", "WebkitTextStrokeColor")

	// --- SVG non-inherited
	col("stop-color", reset, "black", "StopColor")
	num("stop-opacity", reset, "1", "StopOpacity", alphaP)
	col("flood-color", reset, "black", "FloodColor")
	num("flood-opacity", reset, "1", "FloodOpacity", alphaP)
	col("lighting-color", reset, "white", "LightingColor")
	en("vector-effect", reset, "none", "VectorEffect", enumP[VectorEffect](vectorEffectNames, nil))
	en("alignment-baseline", reset, "baseline", "AlignmentBaseline", enumP[AlignmentBaseline](alignmentBaselineNames, map[string]string{
		"before-edge": "text-top", "after-edge": "text-bottom", "text-before-edge": "text-top", "text-after-edge": "text-bottom"}))
	lp("baseline-shift", reset, "0", "BaselineShift", func(p *vcur) (any, bool) {
		if k, ok := p.keyword("baseline", "sub", "super"); ok {
			switch k {
			case "sub":
				return Pct(-30), true
			case "super":
				return Pct(40), true
			}
			return Px(0), true
		}
		return lengthP(fNeg | fPct)(p)
	})
	en("mask-type", reset, "luminance", "MaskType", enumP[MaskType](maskTypeNames, nil))
	for _, n := range []struct{ name, field string }{{"x", "X"}, {"y", "Y"}, {"cx", "Cx"}, {"cy", "Cy"}} {
		lp(n.name, reset, "0", n.field, lengthP(fNeg|fPct|fNum))
	}
	lp("r", reset, "0", "R", lengthP(fPct|fNum))
	lp("rx", reset, "auto", "Rx", lengthP(fPct|fNum, "auto"))
	lp("ry", reset, "auto", "Ry", lengthP(fPct|fNum, "auto"))
	en("d", reset, "none", "D", pathP)

	// --- box model
	longhand("display", reset, "inline", "Display", displayP, nil)
	en("position", reset, "static", "Position", enumP[Position](positionNames, nil))
	en("float", reset, "none", "Float", enumP[Float](floatNames, map[string]string{"start": "inline-start", "end": "inline-end"}))
	en("clear", reset, "none", "Clear", enumP[Clear](clearNames, map[string]string{"start": "inline-start", "end": "inline-end"}))
	en("box-sizing", reset, "content-box", "BoxSizing", enumP[BoxSizing](boxSizingNames, nil))
	alias("-webkit-box-sizing", "box-sizing")
	for _, n := range []struct{ name, field string }{{"width", "Width"}, {"height", "Height"}, {"min-width", "MinWidth"}, {"min-height", "MinHeight"}} {
		lp(n.name, reset, "auto", n.field, sizePF(false, fAnchorSize)).animatable = true
	}
	lp("max-width", reset, "none", "MaxWidth", sizePF(true, fAnchorSize)).animatable = true
	lp("max-height", reset, "none", "MaxHeight", sizePF(true, fAnchorSize)).animatable = true
	for _, side := range []string{"Top", "Right", "Bottom", "Left"} {
		ls := lower(side)
		lp("margin-"+ls, reset, "0", "Margin"+side, lengthP(fNeg|fPct|fAnchorSize, "auto")).animatable = true
		lp("padding-"+ls, reset, "0", "Padding"+side, lengthP(fPct)).animatable = true
		d := longhand("border-"+ls+"-width", reset, "medium", "Border"+side+"Width", borderWidthP, computeBorderWidth)
		d.animatable = true
		d.format = func(v any) string { return FormatNumber(v.(float64)) + "px" }
		en("border-"+ls+"-style", reset, "none", "Border"+side+"Style", enumP[BorderStyle](borderStyleNames, nil, "auto"))
		col("border-"+ls+"-color", reset, "currentcolor", "Border"+side+"Color")
		lp(ls, reset, "auto", side, lengthP(fNeg|fPct|fAnchor|fAnchorSize, "auto")).animatable = true
	}
	for _, c := range []struct{ name, field string }{{"top-left", "TopLeft"}, {"top-right", "TopRight"}, {"bottom-right", "BottomRight"}, {"bottom-left", "BottomLeft"}} {
		longhand("border-"+c.name+"-radius", reset, "0", "Border"+c.field+"Radius", radiusP, computeRadius).animatable = true
		alias("-webkit-border-"+c.name+"-radius", "border-"+c.name+"-radius")
	}
	// Logical properties are longhands of their own (registered at the end
	// of defineProperties); the cascade maps their winners onto the
	// physical property chosen by the element's direction and
	// writing-mode (see logical.go).
	for a, logical := range map[string]string{
		"-webkit-margin-start": "margin-inline-start", "-webkit-margin-end": "margin-inline-end",
		"-webkit-margin-before": "margin-block-start", "-webkit-margin-after": "margin-block-end",
		"-webkit-padding-start": "padding-inline-start", "-webkit-padding-end": "padding-inline-end",
		"-webkit-padding-before": "padding-block-start", "-webkit-padding-after": "padding-block-end",
	} {
		alias(a, logical)
	}
	// the other legacy aliases Chromium keeps (it has no -moz-, -o- or
	// -ms- ones: pages sniff those, e.g. Leaflet's "'OTransition' in
	// style" Opera test)
	for a, to := range map[string]string{
		"-webkit-logical-width": "inline-size", "-webkit-logical-height": "block-size",
		"-webkit-min-logical-width": "min-inline-size", "-webkit-min-logical-height": "min-block-size",
		"-webkit-max-logical-width": "max-inline-size", "-webkit-max-logical-height": "max-block-size",
		"-webkit-opacity": "opacity", "-webkit-writing-mode": "writing-mode",
		"-webkit-font-feature-settings": "font-feature-settings",
		"-webkit-shape-outside":         "shape-outside", "-webkit-shape-margin": "shape-margin",
		"-webkit-shape-image-threshold": "shape-image-threshold", "-webkit-ruby-position": "ruby-position",
		"-webkit-text-emphasis-color": "text-emphasis-color", "-webkit-text-emphasis-position": "text-emphasis-position",
		"-webkit-text-emphasis-style": "text-emphasis-style",
		"-epub-caption-side":          "caption-side", "-epub-text-orientation": "text-orientation",
		"-epub-text-transform": "text-transform", "-epub-word-break": "word-break", "-epub-writing-mode": "writing-mode",
	} {
		alias(a, to)
	}
	for _, side := range []struct{ old, logical string }{{"before", "block-start"}, {"after", "block-end"}, {"start", "inline-start"}, {"end", "inline-end"}} {
		for _, part := range []string{"", "-color", "-style", "-width"} {
			alias("-webkit-border-"+side.old+part, "border-"+side.logical+part)
		}
	}
	longhand("border-image-source", reset, "none", "BorderImageSource", imageOrNoneP, computeImage)
	longhand("border-image-slice", reset, "100%", "BorderImageSlice", func(p *vcur) (any, bool) {
		s, ok := borderImageSliceItem(p)
		if !ok {
			return nil, false
		}
		return s, true
	}, func(cx *computeCtx, v any) any {
		s := v.(specBorderImageSlice)
		if cx.cs.BorderImageFill != s.fill {
			cx.cs.ownRare() // (rare group: never write the shared initial one)
			cx.cs.BorderImageFill = s.fill
		}
		return s.v
	})
	longhand("border-image-width", reset, "1", "BorderImageWidth", func(p *vcur) (any, bool) {
		b, ok := boxFourP(numOrLengthItem(true, true))(p)
		if !ok {
			return nil, false
		}
		return b, true
	}, computeBox4)
	longhand("border-image-outset", reset, "0", "BorderImageOutset", func(p *vcur) (any, bool) {
		b, ok := boxFourP(numOrLengthItem(false, false))(p)
		if !ok {
			return nil, false
		}
		return b, true
	}, computeBox4)
	en("border-image-repeat", reset, "stretch", "BorderImageRepeat", func(p *vcur) (any, bool) {
		r, ok := borderImageRepeatItem(p)
		if !ok {
			return nil, false
		}
		return r, true
	})
	en("z-index", reset, "auto", "ZIndex", zIndexP).animatable = true
	ovAliases := map[string]string{"overlay": "auto"}
	en("overflow-x", reset, "visible", "OverflowX", enumP[Overflow](overflowNames, ovAliases))
	en("overflow-y", reset, "visible", "OverflowY", enumP[Overflow](overflowNames, ovAliases))
	num("opacity", reset, "1", "Opacity", alphaP)
	en("box-decoration-break", reset, "slice", "BoxDecorationBreak", enumP[BoxDecorationBreak](boxDecorationBreakNames, nil))
	alias("-webkit-box-decoration-break", "box-decoration-break")
	longhand("aspect-ratio", reset, "auto", "AspectRatio", aspectRatioP, nil)

	// --- backgrounds
	col("background-color", reset, "transparent", "BackgroundColor")
	longhand("background-image", reset, "none", "BackgroundImage", listP(imageOrNoneItem), computeImageList)
	longhand("background-position-x", reset, "0%", "BackgroundPositionX", listP(bgPositionAxisItem(true)), computeLengthsList).animatable = true
	longhand("background-position-y", reset, "0%", "BackgroundPositionY", listP(bgPositionAxisItem(false)), computeLengthsList).animatable = true
	longhand("background-size", reset, "auto", "BackgroundSize", listP(bgSizeItem), computeBgSizes).animatable = true
	alias("-webkit-background-size", "background-size")
	en("background-repeat", reset, "repeat", "BackgroundRepeat", listP(bgRepeatItem))
	en("background-attachment", reset, "scroll", "BackgroundAttachment", listP(enumItem[BackgroundAttachment](backgroundAttachmentNames, nil)))
	boxAliases := map[string]string{"border": "border-box", "padding": "padding-box", "content": "content-box"}
	en("background-origin", reset, "padding-box", "BackgroundOrigin", listP(enumItem[BoxArea](boxAreaNames, boxAliases, "fill-box", "stroke-box", "view-box", "no-clip", "margin-box", "text")))
	alias("-webkit-background-origin", "background-origin")
	en("background-clip", reset, "border-box", "BackgroundClip", listP(enumItem[BoxArea](boxAreaNames, boxAliases, "fill-box", "stroke-box", "view-box", "no-clip", "margin-box")))
	alias("-webkit-background-clip", "background-clip")
	en("background-blend-mode", reset, "normal", "BackgroundBlendMode", listP(enumItem[BlendMode](blendModeNames, nil)))

	// --- transforms
	longhand("transform", reset, "none", "Transform", transformP, computeTransform).animatable = true
	alias("-webkit-transform", "transform")
	longhand("transform-origin", reset, "50% 50% 0", "TransformOrigin", transformOriginP, computeTransformOrigin).animatable = true
	alias("-webkit-transform-origin", "transform-origin")
	en("transform-box", reset, "view-box", "TransformBox", enumP[TransformBox](transformBoxNames, nil))
	en("transform-style", reset, "flat", "TransformStyle", enumP[TransformStyle](transformStyleNames, nil))
	alias("-webkit-transform-style", "transform-style")
	longhand("translate", reset, "none", "Translate", translateP, computeTranslate).animatable = true
	en("rotate", reset, "none", "Rotate", rotateP).animatable = true
	en("scale", reset, "none", "Scale", scaleP).animatable = true
	lp("perspective", reset, "none", "Perspective", lengthP(0, "none")).animatable = true
	alias("-webkit-perspective", "perspective")
	longhand("perspective-origin", reset, "50% 50%", "PerspectiveOrigin", positionP, computePosition)
	alias("-webkit-perspective-origin", "perspective-origin")
	en("backface-visibility", reset, "visible", "BackfaceVisibility", enumP[BackfaceVisibility](backfaceVisibilityNames, nil))
	alias("-webkit-backface-visibility", "backface-visibility")
	longhand("box-shadow", reset, "none", "BoxShadow", shadowListP(true, true), computeShadows).animatable = true
	alias("-webkit-box-shadow", "box-shadow")

	// --- flexbox
	en("flex-direction", reset, "row", "FlexDirection", enumP[FlexDirection](flexDirectionNames, nil))
	en("flex-wrap", reset, "nowrap", "FlexWrap", enumP[FlexWrap](flexWrapNames, nil))
	num("flex-grow", reset, "0", "FlexGrow", numberP(0))
	num("flex-shrink", reset, "1", "FlexShrink", numberP(0))
	lp("flex-basis", reset, "auto", "FlexBasis", func(p *vcur) (any, bool) {
		if _, ok := p.keyword("content"); ok {
			return Length{Unit: UnitContent}, true
		}
		if c := p.peek(); c != nil && c.IsFunction("calc-size") {
			l, ok := parseCalcSizeLength(c, calcSizeBasisKeywords) // calc_size.go
			if ok {
				p.i++
			}
			return l, ok
		}
		return sizeP(false)(p)
	}).animatable = true
	en("order", reset, "0", "Order", intP(math.MinInt32)).animatable = true
	for _, n := range []string{"flex-direction", "flex-wrap", "flex-grow", "flex-shrink", "flex-basis", "order"} {
		alias("-webkit-"+n, n)
	}
	alias("-webkit-box-ordinal-group", "order")
	for _, n := range []string{"align-content", "align-items", "align-self", "justify-content", "justify-items", "justify-self"} {
		init := "normal"
		if n == "align-self" || n == "justify-self" {
			init = "auto"
		}
		field := map[string]string{"align-content": "AlignContent", "align-items": "AlignItems", "align-self": "AlignSelf",
			"justify-content": "JustifyContent", "justify-items": "JustifyItems", "justify-self": "JustifySelf"}[n]
		if n == "justify-items" {
			init = "legacy"
		}
		en(n, reset, init, field, alignP(n))
		if !strings.HasPrefix(n, "justify-") || n == "justify-content" {
			alias("-webkit-"+n, n) // Chromium has no -webkit-justify-items/self
		}
	}
	lp("row-gap", reset, "normal", "RowGap", lengthP(fPct, "normal")).animatable = true
	lp("column-gap", reset, "normal", "ColumnGap", lengthP(fPct, "normal")).animatable = true
	alias("grid-row-gap", "row-gap")
	alias("grid-column-gap", "column-gap")
	alias("-webkit-column-gap", "column-gap")

	// --- legacy -webkit-box
	en("-webkit-line-clamp", reset, "none", "LineClamp", intOrAutoP("none", 1))
	en("-webkit-box-orient", reset, "horizontal", "BoxOrient", enumP[BoxOrient](boxOrientNames, nil))
	en("-webkit-box-align", reset, "stretch", "BoxAlign", enumP[BoxAlign](boxAlignNames, nil))
	en("-webkit-box-pack", reset, "start", "BoxPack", enumP[BoxPack](boxPackNames, nil))

	// --- grid
	longhand("grid-template-columns", reset, "none", "GridTemplateColumns", trackListP, computeTrackList)
	longhand("grid-template-rows", reset, "none", "GridTemplateRows", trackListP, computeTrackList)
	en("grid-template-areas", reset, "none", "GridTemplateAreas", areasP)
	longhand("grid-auto-columns", reset, "auto", "GridAutoColumns", trackSizeListP, computeTrackSizes)
	longhand("grid-auto-rows", reset, "auto", "GridAutoRows", trackSizeListP, computeTrackSizes)
	en("grid-auto-flow", reset, "row", "GridAutoFlow", gridAutoFlowP)
	en("grid-row-start", reset, "auto", "GridRowStart", gridLineP)
	en("grid-row-end", reset, "auto", "GridRowEnd", gridLineP)
	en("grid-column-start", reset, "auto", "GridColumnStart", gridLineP)
	en("grid-column-end", reset, "auto", "GridColumnEnd", gridLineP)

	// --- outline
	d = longhand("outline-width", reset, "medium", "OutlineWidth", borderWidthP, computeBorderWidth)
	d.animatable = true
	d.format = func(v any) string { return FormatNumber(v.(float64)) + "px" }
	en("outline-style", reset, "none", "OutlineStyle", enumP[BorderStyle](borderStyleNames, nil, "hidden"))
	longhand("outline-color", reset, "currentcolor", "OutlineColor", func(p *vcur) (any, bool) {
		if _, ok := p.keyword("auto", "invert", "-webkit-focus-ring-color"); ok {
			return &specColor{kind: scCurrent}, true
		}
		return colorP(p)
	}, computeColor).animatable = true
	d = longhand("outline-offset", reset, "0", "OutlineOffset", lengthP(fNeg), computePx)
	d.animatable = true
	d.format = func(v any) string { return FormatNumber(v.(float64)) + "px" }

	// --- effects
	longhand("filter", reset, "none", "Filter", filterListP, computeFilters).animatable = true
	alias("-webkit-filter", "filter")
	longhand("backdrop-filter", reset, "none", "BackdropFilter", filterListP, computeFilters).animatable = true
	longhand("clip", reset, "auto", "Clip", clipP, computeClip)
	longhand("clip-path", reset, "none", "ClipPath", shapeP(false), computeShape)
	alias("-webkit-clip-path", "clip-path")
	longhand("shape-outside", reset, "none", "ShapeOutside", shapeP(true), computeShape)
	lp("shape-margin", reset, "0", "ShapeMargin", lengthP(fPct))
	ignoredProp("shape-image-threshold", reset, "0", nil)
	longhand("mask-image", reset, "none", "MaskImage", listP(imageOrNoneItem), computeImageList)
	alias("-webkit-mask-image", "mask-image")
	maskBoxAliases := map[string]string{"border": "border-box", "padding": "padding-box", "content": "content-box"}
	en("mask-mode", reset, "match-source", "MaskMode", listP(enumItem[MaskMode](maskModeNames, nil)))
	en("mask-repeat", reset, "repeat", "MaskRepeat", listP(bgRepeatItem))
	alias("-webkit-mask-repeat", "mask-repeat")
	longhand("mask-position-x", reset, "0%", "MaskPositionX", listP(bgPositionAxisItem(true)), computeLengthsList).animatable = true
	longhand("mask-position-y", reset, "0%", "MaskPositionY", listP(bgPositionAxisItem(false)), computeLengthsList).animatable = true
	alias("-webkit-mask-position-x", "mask-position-x")
	alias("-webkit-mask-position-y", "mask-position-y")
	longhand("mask-size", reset, "auto", "MaskSize", listP(bgSizeItem), computeBgSizes).animatable = true
	alias("-webkit-mask-size", "mask-size")
	en("mask-clip", reset, "border-box", "MaskClip", listP(enumItem[BoxArea](boxAreaNames, maskBoxAliases, "text", "margin-box")))
	alias("-webkit-mask-clip", "mask-clip")
	en("mask-origin", reset, "border-box", "MaskOrigin", listP(enumItem[BoxArea](boxAreaNames, maskBoxAliases, "text", "no-clip", "margin-box")))
	alias("-webkit-mask-origin", "mask-origin")
	// -webkit-mask-composite takes the legacy compositing keywords.
	en("mask-composite", reset, "add", "MaskComposite", listP(enumItem[CompositeOp](compositeOpNames, map[string]string{
		"source-over": "add", "source-in": "intersect", "source-out": "subtract", "xor": "exclude", "destination-in": "intersect"})))
	alias("-webkit-mask-composite", "mask-composite")
	en("mix-blend-mode", reset, "normal", "MixBlendMode", enumP[BlendMode](blendModeNames, nil))
	en("isolation", reset, "auto", "Isolation", enumP[Isolation](isolationNames, nil))

	// --- transitions & animations
	en("transition-property", reset, "all", "TransitionProperty", transitionPropertyP)
	en("transition-duration", reset, "0s", "TransitionDuration", listP(timeItem(0)))
	en("transition-timing-function", reset, "ease", "TransitionTimingFunction", listP(timingItem))
	en("transition-delay", reset, "0s", "TransitionDelay", listP(timeItem(math.Inf(-1))))
	en("transition-behavior", reset, "normal", "TransitionBehavior", listP(enumItem[TransitionBehavior](transitionBehaviorNames, nil)))
	en("animation-name", reset, "none", "AnimationName", listP(animationNameItem))
	en("animation-duration", reset, "0s", "AnimationDuration", listP(durationItem))
	en("animation-timing-function", reset, "ease", "AnimationTimingFunction", listP(timingItem))
	en("animation-delay", reset, "0s", "AnimationDelay", listP(timeItem(math.Inf(-1))))
	en("animation-iteration-count", reset, "1", "AnimationIterationCount", listP(iterationItem))
	en("animation-direction", reset, "normal", "AnimationDirection", listP(enumItem[AnimationDirection](animationDirectionNames, nil)))
	en("animation-fill-mode", reset, "none", "AnimationFillMode", listP(enumItem[AnimationFillMode](animationFillModeNames, nil)))
	en("animation-play-state", reset, "running", "AnimationPlayState", listP(enumItem[AnimationPlayState](animationPlayStateNames, nil)))
	en("animation-composition", reset, "replace", "AnimationComposition", listP(enumItem[CompositeOperation](compositeOperationNames, nil)))
	for _, n := range []string{"transition-property", "transition-duration", "transition-timing-function", "transition-delay",
		"animation-name", "animation-duration", "animation-timing-function", "animation-delay", "animation-iteration-count",
		"animation-direction", "animation-fill-mode", "animation-play-state"} {
		alias("-webkit-"+n, n)
	}

	// --- containment, columns, misc
	en("will-change", reset, "auto", "WillChange", willChangeP)
	en("contain", reset, "none", "Contain", containP)
	en("content-visibility", reset, "visible", "ContentVisibility", enumP[ContentVisibility](contentVisibilityNames, nil))
	en("container-type", reset, "normal", "ContainerType", enumP[ContainerType](containerTypeNames, nil))
	en("container-name", reset, "none", "ContainerName", containerNameP)
	en("column-count", reset, "auto", "ColumnCount", intOrAutoP("auto", 1))
	lp("column-width", reset, "auto", "ColumnWidth", lengthP(0, "auto"))
	d = longhand("column-rule-width", reset, "medium", "ColumnRuleWidth", borderWidthP, computeBorderWidth)
	d.format = func(v any) string { return FormatNumber(v.(float64)) + "px" }
	en("column-rule-style", reset, "none", "ColumnRuleStyle", enumP[BorderStyle](borderStyleNames, nil, "auto"))
	col("column-rule-color", reset, "currentcolor", "ColumnRuleColor")
	en("column-fill", reset, "balance", "ColumnFill", enumP[ColumnFill](columnFillNames, nil))
	en("column-span", reset, "none", "ColumnSpan", enumP[ColumnSpan](columnSpanNames, nil))
	for _, n := range []string{"column-count", "column-width", "column-rule-width", "column-rule-style", "column-rule-color", "column-span"} {
		alias("-webkit-"+n, n)
	}
	en("object-fit", reset, "fill", "ObjectFit", enumP[ObjectFit](objectFitNames, nil))
	longhand("object-position", reset, "50% 50%", "ObjectPosition", positionP, computePosition)
	breakAliases := map[string]string{}
	en("break-before", reset, "auto", "BreakBefore", enumP[BreakValue](breakValueNames, breakAliases))
	en("break-after", reset, "auto", "BreakAfter", enumP[BreakValue](breakValueNames, breakAliases))
	en("break-inside", reset, "auto", "BreakInside", enumP[BreakValue](breakValueNames, nil, "always", "all", "page", "left", "right", "recto", "verso", "column", "region"))
	ignoredProp("page", reset, "auto", nil)

	// serialization overrides
	secs := func(v any) string {
		l := v.([]float64)
		parts := make([]string, len(l))
		for i, f := range l {
			parts[i] = FormatNumber(f) + "s"
		}
		return joinList(parts, "0s")
	}
	for _, n := range []string{"transition-duration", "transition-delay", "animation-duration", "animation-delay"} {
		propByName[n].format = secs
	}
	pxf := func(v any) string { return FormatNumber(v.(float64)) + "px" }
	propByName["-webkit-text-stroke-width"].format = pxf
	propByName["-webkit-line-clamp"].format = func(v any) string {
		if x := v.(IntOrAuto); !x.Auto {
			return strconv.Itoa(x.Value)
		}
		return "none"
	}
	propByName["container-name"].format = func(v any) string {
		if l, _ := v.([]string); len(l) > 0 {
			return strings.Join(l, " ") // space-separated, like Chromium
		}
		return "none"
	}
	propByName["will-change"].format = func(v any) string {
		if l := v.(WillChange); len(l) > 0 {
			return strings.Join(l, ", ")
		}
		return "auto"
	}
	propByName["box-shadow"].format = func(v any) string {
		l := v.([]Shadow)
		if len(l) == 0 {
			return "none"
		}
		parts := make([]string, len(l))
		for i, sh := range l {
			parts[i] = sh.Color.String() + " " + FormatNumber(sh.OffsetX) + "px " + FormatNumber(sh.OffsetY) + "px " +
				FormatNumber(sh.Blur) + "px " + FormatNumber(sh.Spread) + "px"
			if sh.Inset {
				parts[i] += " inset"
			}
		}
		return strings.Join(parts, ", ")
	}
	propByName["animation-iteration-count"].format = func(v any) string {
		l := v.([]float64)
		parts := make([]string, len(l))
		for i, f := range l {
			if math.IsInf(f, 1) {
				parts[i] = "infinite"
			} else {
				parts[i] = FormatNumber(f)
			}
		}
		return joinList(parts, "1")
	}
	propByName["transform"].format = func(v any) string {
		l := v.(TransformList)
		if len(l) == 0 {
			return "none"
		}
		for _, f := range l {
			for _, x := range f.L {
				if x.HasPercent() {
					return l.String()
				}
			}
		}
		return l.Matrix4(0, 0).cssString()
	}
	counterFmt := func(v any) string {
		l := v.([]CounterOp)
		if len(l) == 0 {
			return "none"
		}
		parts := make([]string, 0, 2*len(l))
		for _, op := range l {
			if op.Reversed {
				parts = append(parts, "reversed("+SerializeIdent(op.Name)+")")
				if op.HasValue {
					parts = append(parts, strconv.Itoa(op.Value))
				}
				continue
			}
			parts = append(parts, SerializeIdent(op.Name), strconv.Itoa(op.Value))
		}
		return strings.Join(parts, " ")
	}
	for _, n := range []string{"counter-reset", "counter-increment", "counter-set"} {
		propByName[n].format = counterFmt
	}
	propByName["font-variation-settings"].format = func(v any) string { return formatFeatures(v.([]FontFeature), true) }
	propByName["font-family"].format = func(v any) string { return formatFontFamilies(v.([]string)) }
	// Chromium: letter-spacing 0 serializes as "normal", word-spacing
	// normal as "0px".
	propByName["letter-spacing"].format = func(v any) string {
		if l := v.(Length); l.Unit == UnitPx && l.Value == 0 {
			return "normal"
		}
		return formatComputed(v)
	}
	propByName["word-spacing"].format = func(v any) string {
		if l := v.(Length); l.Unit == UnitNormal {
			return "0px"
		}
		return formatComputed(v)
	}
	propByName["justify-items"].format = func(v any) string {
		if a := v.(Alignment); a.Keyword == AlignKeywordLegacy {
			return "normal"
		}
		return formatComputed(v)
	}
	lowerFmt := func(v any) string { return asciiLower(formatComputed(v)) }
	propByName["color-interpolation"].format = lowerFmt
	propByName["color-interpolation-filters"].format = lowerFmt
}

func numberItemAny(p *vcur, min float64) (any, bool) {
	v, ok := numberItem(p, min)
	if !ok {
		return nil, false
	}
	return v, true
}

func enumIndex[T ~uint8](names []string, k string) T {
	for i, n := range names {
		if n == k {
			return T(i)
		}
	}
	return 0
}

func lower(s string) string { return asciiLower(s) }

func registerEnum(v any, names []string) {}

// formatFontFamilies serializes a computed font-family list: generic
// families and names that are a single identifier stay unquoted, other
// names are serialized as strings (as Chromium does).
func formatFontFamilies(l []string) string {
	if len(l) == 0 {
		return ""
	}
	parts := make([]string, len(l))
	for i, f := range l {
		if genericFamilies[f] || isPlainFamilyIdent(f) {
			parts[i] = f
		} else {
			var b strings.Builder
			writeString(&b, f)
			parts[i] = b.String()
		}
	}
	return strings.Join(parts, ", ")
}

// isPlainFamilyIdent reports whether s tokenizes as one identifier that is
// not a CSS-wide keyword.
func isPlainFamilyIdent(s string) bool {
	if s == "" || isWideKeyword(s) || strings.EqualFold(s, "default") {
		return false
	}
	t := NewTokenizer(s)
	tok := t.Next()
	return tok.Type == IdentToken && tok.Value == s && t.Next().Type == EOFToken
}
