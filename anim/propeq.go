package anim

import (
	"reflect"

	"browser/css"
)

// Typed equality of the computed values of the interpolable longhands
// (the properties "transition-property: all" expands to), used to detect
// transition triggers and effect changes without reflection or
// serialization. eq reports true only when both values are identical; a
// false result is confirmed by comparing the serialized values (calc()
// lengths compare by pointer here, NaN never equals itself).

type eqFunc func(a, b *css.ComputedStyle) bool

func eqLengths(a, b []css.Length) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func eqShadows(a, b []css.Shadow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func eqBgSizes(a, b []css.BgSize) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func eqFilters(a, b []css.FilterFunc) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func eqTransforms(a, b css.TransformList) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := &a[i], &b[i]
		if x.Kind != y.Kind || x.L != y.L || len(x.N) != len(y.N) || x.Interp != y.Interp {
			return false
		}
		for j := range x.N {
			if x.N[j] != y.N[j] {
				return false
			}
		}
	}
	return true
}

var propEq = map[string]eqFunc{
	"color":                      func(a, b *css.ComputedStyle) bool { return a.Color == b.Color },
	"font-size":                  func(a, b *css.ComputedStyle) bool { return a.FontSize == b.FontSize },
	"line-height":                func(a, b *css.ComputedStyle) bool { return a.LineHeight == b.LineHeight },
	"zoom":                       func(a, b *css.ComputedStyle) bool { return a.Zoom == b.Zoom },
	"font-weight":                func(a, b *css.ComputedStyle) bool { return a.FontWeight == b.FontWeight },
	"font-stretch":               func(a, b *css.ComputedStyle) bool { return a.FontStretch == b.FontStretch },
	"text-indent":                func(a, b *css.ComputedStyle) bool { return a.TextIndent == b.TextIndent },
	"letter-spacing":             func(a, b *css.ComputedStyle) bool { return a.LetterSpacing == b.LetterSpacing },
	"word-spacing":               func(a, b *css.ComputedStyle) bool { return a.WordSpacing == b.WordSpacing },
	"text-shadow":                func(a, b *css.ComputedStyle) bool { return eqShadows(a.TextShadow, b.TextShadow) },
	"text-decoration-color":      func(a, b *css.ComputedStyle) bool { return a.TextDecorationColor == b.TextDecorationColor },
	"vertical-align":             func(a, b *css.ComputedStyle) bool { return a.VerticalAlign == b.VerticalAlign },
	"caret-color":                func(a, b *css.ComputedStyle) bool { return a.CaretColor == b.CaretColor },
	"accent-color":               func(a, b *css.ComputedStyle) bool { return a.AccentColor == b.AccentColor },
	"border-spacing":             func(a, b *css.ComputedStyle) bool { return a.BorderSpacing == b.BorderSpacing },
	"fill":                       func(a, b *css.ComputedStyle) bool { return a.Fill == b.Fill },
	"fill-opacity":               func(a, b *css.ComputedStyle) bool { return a.FillOpacity == b.FillOpacity },
	"stroke":                     func(a, b *css.ComputedStyle) bool { return a.Stroke == b.Stroke },
	"stroke-width":               func(a, b *css.ComputedStyle) bool { return a.StrokeWidth == b.StrokeWidth },
	"stroke-opacity":             func(a, b *css.ComputedStyle) bool { return a.StrokeOpacity == b.StrokeOpacity },
	"stroke-miterlimit":          func(a, b *css.ComputedStyle) bool { return a.StrokeMiterlimit == b.StrokeMiterlimit },
	"stroke-dashoffset":          func(a, b *css.ComputedStyle) bool { return a.StrokeDashoffset == b.StrokeDashoffset },
	"-webkit-text-fill-color":    func(a, b *css.ComputedStyle) bool { return a.WebkitTextFillColor == b.WebkitTextFillColor },
	"-webkit-text-stroke-color":  func(a, b *css.ComputedStyle) bool { return a.WebkitTextStrokeColor == b.WebkitTextStrokeColor },
	"stop-color":                 func(a, b *css.ComputedStyle) bool { return a.StopColor == b.StopColor },
	"stop-opacity":               func(a, b *css.ComputedStyle) bool { return a.StopOpacity == b.StopOpacity },
	"flood-color":                func(a, b *css.ComputedStyle) bool { return a.FloodColor == b.FloodColor },
	"flood-opacity":              func(a, b *css.ComputedStyle) bool { return a.FloodOpacity == b.FloodOpacity },
	"lighting-color":             func(a, b *css.ComputedStyle) bool { return a.LightingColor == b.LightingColor },
	"width":                      func(a, b *css.ComputedStyle) bool { return a.Width == b.Width },
	"height":                     func(a, b *css.ComputedStyle) bool { return a.Height == b.Height },
	"min-width":                  func(a, b *css.ComputedStyle) bool { return a.MinWidth == b.MinWidth },
	"min-height":                 func(a, b *css.ComputedStyle) bool { return a.MinHeight == b.MinHeight },
	"max-width":                  func(a, b *css.ComputedStyle) bool { return a.MaxWidth == b.MaxWidth },
	"max-height":                 func(a, b *css.ComputedStyle) bool { return a.MaxHeight == b.MaxHeight },
	"margin-top":                 func(a, b *css.ComputedStyle) bool { return a.MarginTop == b.MarginTop },
	"padding-top":                func(a, b *css.ComputedStyle) bool { return a.PaddingTop == b.PaddingTop },
	"border-top-width":           func(a, b *css.ComputedStyle) bool { return a.BorderTopWidth == b.BorderTopWidth },
	"border-top-color":           func(a, b *css.ComputedStyle) bool { return a.BorderTopColor == b.BorderTopColor },
	"top":                        func(a, b *css.ComputedStyle) bool { return a.Top == b.Top },
	"margin-right":               func(a, b *css.ComputedStyle) bool { return a.MarginRight == b.MarginRight },
	"padding-right":              func(a, b *css.ComputedStyle) bool { return a.PaddingRight == b.PaddingRight },
	"border-right-width":         func(a, b *css.ComputedStyle) bool { return a.BorderRightWidth == b.BorderRightWidth },
	"border-right-color":         func(a, b *css.ComputedStyle) bool { return a.BorderRightColor == b.BorderRightColor },
	"right":                      func(a, b *css.ComputedStyle) bool { return a.Right == b.Right },
	"margin-bottom":              func(a, b *css.ComputedStyle) bool { return a.MarginBottom == b.MarginBottom },
	"padding-bottom":             func(a, b *css.ComputedStyle) bool { return a.PaddingBottom == b.PaddingBottom },
	"border-bottom-width":        func(a, b *css.ComputedStyle) bool { return a.BorderBottomWidth == b.BorderBottomWidth },
	"border-bottom-color":        func(a, b *css.ComputedStyle) bool { return a.BorderBottomColor == b.BorderBottomColor },
	"bottom":                     func(a, b *css.ComputedStyle) bool { return a.Bottom == b.Bottom },
	"margin-left":                func(a, b *css.ComputedStyle) bool { return a.MarginLeft == b.MarginLeft },
	"padding-left":               func(a, b *css.ComputedStyle) bool { return a.PaddingLeft == b.PaddingLeft },
	"border-left-width":          func(a, b *css.ComputedStyle) bool { return a.BorderLeftWidth == b.BorderLeftWidth },
	"border-left-color":          func(a, b *css.ComputedStyle) bool { return a.BorderLeftColor == b.BorderLeftColor },
	"left":                       func(a, b *css.ComputedStyle) bool { return a.Left == b.Left },
	"border-top-left-radius":     func(a, b *css.ComputedStyle) bool { return a.BorderTopLeftRadius == b.BorderTopLeftRadius },
	"border-top-right-radius":    func(a, b *css.ComputedStyle) bool { return a.BorderTopRightRadius == b.BorderTopRightRadius },
	"border-bottom-right-radius": func(a, b *css.ComputedStyle) bool { return a.BorderBottomRightRadius == b.BorderBottomRightRadius },
	"border-bottom-left-radius":  func(a, b *css.ComputedStyle) bool { return a.BorderBottomLeftRadius == b.BorderBottomLeftRadius },
	"z-index":                    func(a, b *css.ComputedStyle) bool { return a.ZIndex == b.ZIndex },
	"opacity":                    func(a, b *css.ComputedStyle) bool { return a.Opacity == b.Opacity },
	"background-color":           func(a, b *css.ComputedStyle) bool { return a.BackgroundColor == b.BackgroundColor },
	"background-position-x":      func(a, b *css.ComputedStyle) bool { return eqLengths(a.BackgroundPositionX, b.BackgroundPositionX) },
	"background-position-y":      func(a, b *css.ComputedStyle) bool { return eqLengths(a.BackgroundPositionY, b.BackgroundPositionY) },
	"background-size":            func(a, b *css.ComputedStyle) bool { return eqBgSizes(a.BackgroundSize, b.BackgroundSize) },
	"transform":                  func(a, b *css.ComputedStyle) bool { return eqTransforms(a.Transform, b.Transform) },
	"transform-origin":           func(a, b *css.ComputedStyle) bool { return a.TransformOrigin == b.TransformOrigin },
	"translate":                  func(a, b *css.ComputedStyle) bool { return a.Translate == b.Translate },
	"rotate":                     func(a, b *css.ComputedStyle) bool { return a.Rotate == b.Rotate },
	"scale":                      func(a, b *css.ComputedStyle) bool { return a.Scale == b.Scale },
	"perspective":                func(a, b *css.ComputedStyle) bool { return a.Perspective == b.Perspective },
	"box-shadow":                 func(a, b *css.ComputedStyle) bool { return eqShadows(a.BoxShadow, b.BoxShadow) },
	"flex-grow":                  func(a, b *css.ComputedStyle) bool { return a.FlexGrow == b.FlexGrow },
	"flex-shrink":                func(a, b *css.ComputedStyle) bool { return a.FlexShrink == b.FlexShrink },
	"flex-basis":                 func(a, b *css.ComputedStyle) bool { return a.FlexBasis == b.FlexBasis },
	"order":                      func(a, b *css.ComputedStyle) bool { return a.Order == b.Order },
	"row-gap":                    func(a, b *css.ComputedStyle) bool { return a.RowGap == b.RowGap },
	"column-gap":                 func(a, b *css.ComputedStyle) bool { return a.ColumnGap == b.ColumnGap },
	"outline-width":              func(a, b *css.ComputedStyle) bool { return a.OutlineWidth == b.OutlineWidth },
	"outline-color":              func(a, b *css.ComputedStyle) bool { return a.OutlineColor == b.OutlineColor },
	"outline-offset":             func(a, b *css.ComputedStyle) bool { return a.OutlineOffset == b.OutlineOffset },
	"filter":                     func(a, b *css.ComputedStyle) bool { return eqFilters(a.Filter, b.Filter) },
	"backdrop-filter":            func(a, b *css.ComputedStyle) bool { return eqFilters(a.BackdropFilter, b.BackdropFilter) },
	"mask-position-x":            func(a, b *css.ComputedStyle) bool { return eqLengths(a.MaskPositionX, b.MaskPositionX) },
	"mask-position-y":            func(a, b *css.ComputedStyle) bool { return eqLengths(a.MaskPositionY, b.MaskPositionY) },
	"mask-size":                  func(a, b *css.ComputedStyle) bool { return eqBgSizes(a.MaskSize, b.MaskSize) },
	"column-rule-color":          func(a, b *css.ComputedStyle) bool { return a.ColumnRuleColor == b.ColumnRuleColor },
}

// sameValue reports whether the computed values of longhand p are equal
// in a and b.
func sameValue(p string, a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if f := propEq[p]; f != nil {
		if f(a, b) {
			return true
		}
	} else if css.EqualComputedValue(p, a, b) {
		return true
	}
	if p == "transform" {
		// computed transform lists compare function by function (rotate(0deg)
		// and rotate(360deg) differ although they serialize alike)
		return reflect.DeepEqual(a.Transform, b.Transform)
	}
	return a.GetPropertyValue(p) == b.GetPropertyValue(p)
}

// quickSame is sameValue without the serialized confirmation for the
// typed properties: a false result may be a false negative (calc()
// lengths, NaN), which callers must tolerate (an extra restyle).
func quickSame(p string, a, b *css.ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if f := propEq[p]; f != nil {
		return f(a, b)
	}
	return css.EqualComputedValue(p, a, b)
}
