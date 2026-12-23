package css

import (
	"reflect"
	"sync"
)

// StyleChange classifies the difference between two computed styles of
// the same element (DiffStyles).
type StyleChange uint8

const (
	// StylePaint: properties that do not affect box geometry differ
	// (colors, backgrounds, borders' colors, outlines, shadows, opacity,
	// transforms, filters, visibility, ...). Stacking and paint order
	// can still change (opacity, transform, filter create stacking
	// contexts).
	StylePaint StyleChange = 1 << iota
	// StyleLayout: some other property differs.
	StyleLayout
	// StyleInherited: a child computed from the new style can differ
	// from one computed from the old (inherited or custom properties,
	// display, container type/name, ...). Children that use the
	// 'inherit' keyword on non-inherited properties (InheritsReset) can
	// differ whenever anything does.
	StyleInherited
)

// paintOnly lists the properties (Go field names of InheritedStyle and
// ResetStyle) whose changes do not affect layout.
var paintOnly = map[string]bool{
	// inherited
	"Color": true, "Visibility": true, "Cursor": true, "PointerEvents": true,
	"CaretColor": true, "AccentColor": true, "TextShadow": true,
	"TextDecorationSkipInk": true, "TextUnderlinePosition": true, "TextUnderlineOffset": true,
	"ImageRendering": true, "ForcedColorAdjust": true, "PrintColorAdjust": true,
	"Fill": true, "FillOpacity": true, "FillRule": true, "Stroke": true, "StrokeOpacity": true,
	"StrokeLinecap": true, "StrokeLinejoin": true, "StrokeMiterlimit": true,
	"StrokeDasharray": true, "StrokeDashoffset": true, "PaintOrder": true, "ClipRule": true,
	"ShapeRendering": true, "ColorInterpolation": true, "ColorInterpolationFilters": true,
	"WebkitTextFillColor": true, "WebkitTextStrokeColor": true,
	// reset
	"BorderTopColor": true, "BorderRightColor": true, "BorderBottomColor": true, "BorderLeftColor": true,
	"BorderImageSource": true, "BorderImageSlice": true, "BorderImageFill": true,
	"BorderImageWidth": true, "BorderImageOutset": true, "BorderImageRepeat": true,
	"Opacity": true, "BackgroundColor": true, "BackgroundImage": true,
	"BackgroundPositionX": true, "BackgroundPositionY": true, "BackgroundSize": true,
	"BackgroundRepeat": true, "BackgroundAttachment": true, "BackgroundOrigin": true,
	"BackgroundClip": true, "BackgroundBlendMode": true,
	"TextDecorationLine": true, "TextDecorationStyle": true, "TextDecorationColor": true,
	"TextDecorationThickness": true,
	"Transform":               true, "TransformOrigin": true, "TransformBox": true, "TransformStyle": true,
	"Translate": true, "Rotate": true, "Scale": true, "Perspective": true,
	"PerspectiveOrigin": true, "BackfaceVisibility": true,
	"BoxShadow": true, "OutlineWidth": true, "OutlineStyle": true, "OutlineColor": true,
	"OutlineOffset": true, "Filter": true, "BackdropFilter": true, "Clip": true, "ClipPath": true,
	"MaskImage": true, "MaskMode": true, "MaskRepeat": true, "MaskPositionX": true,
	"MaskPositionY": true, "MaskSize": true, "MaskClip": true, "MaskOrigin": true,
	"MaskComposite": true, "MixBlendMode": true, "Isolation": true,
	"ColumnRuleColor": true, "ColumnRuleStyle": true, "ColumnRuleWidth": true,
	"TransitionProperty": true, "TransitionDuration": true, "TransitionTimingFunction": true,
	"TransitionDelay": true, "TransitionBehavior": true,
	"AnimationName": true, "AnimationDuration": true, "AnimationTimingFunction": true,
	"AnimationDelay": true, "AnimationIterationCount": true, "AnimationDirection": true,
	"AnimationFillMode": true, "AnimationPlayState": true,
}

// childVisible lists reset fields that children read from their parent's
// style (fixup's blockification, justify-items: legacy, container
// queries).
var childVisible = map[string]bool{
	"Display": true, "JustifyItems": true, "ContainerType": true, "ContainerName": true,
}

type diffField struct {
	idx        int
	paint      bool
	child      bool
	comparable bool
}

var (
	diffOnce             sync.Once
	diffInh, diffReset   []diffField
	inheritedType, reset = reflect.TypeOf(InheritedStyle{}), reflect.TypeOf(ResetStyle{})
)

func diffFields(t reflect.Type, child bool) []diffField {
	out := make([]diffField, t.NumField())
	for i := range out {
		f := t.Field(i)
		out[i] = diffField{idx: i, paint: paintOnly[f.Name], child: child || childVisible[f.Name], comparable: plainComparable(f.Type, 0)}
	}
	return out
}

// plainComparable reports whether == on values of t cannot panic: t is
// comparable and holds no interface (an interface holding a slice-based
// value, such as a gradient Image, panics when compared).
func plainComparable(t reflect.Type, depth int) bool {
	if !t.Comparable() || depth > 8 {
		return false
	}
	switch t.Kind() {
	case reflect.Interface:
		return false
	case reflect.Array:
		return plainComparable(t.Elem(), depth+1)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if !plainComparable(t.Field(i).Type, depth+1) {
				return false
			}
		}
	}
	return true
}

func fieldsEqual(va, vb reflect.Value, f *diffField) bool {
	a, b := va.Field(f.idx), vb.Field(f.idx)
	if f.comparable {
		return a.Equal(b)
	}
	return deepEqualValue(a, b)
}

// deepEqualValue compares two values of the same type without boxing
// for the common slice-of-comparable case.
func deepEqualValue(a, b reflect.Value) bool {
	if a.Kind() == reflect.Slice {
		if a.Len() != b.Len() || a.IsNil() != b.IsNil() {
			return false
		}
		if a.Len() == 0 || a.Pointer() == b.Pointer() {
			return true
		}
		if plainComparable(a.Type().Elem(), 0) {
			for i := 0; i < a.Len(); i++ {
				if !a.Index(i).Equal(b.Index(i)) {
					return false
				}
			}
			return true
		}
	}
	if !a.CanInterface() {
		// unexported non-comparable field: compare through an
		// addressable copy is not possible; be conservative
		return false
	}
	return reflect.DeepEqual(a.Interface(), b.Interface())
}

// DiffStyles compares two computed styles of one element. It returns 0
// when they are equal (a child computed from either is the same).
func DiffStyles(a, b *ComputedStyle) StyleChange {
	if a == b {
		return 0
	}
	if a == nil || b == nil {
		return StyleLayout | StyleInherited
	}
	diffOnce.Do(func() {
		diffInh = diffFields(inheritedType, true)
		diffReset = diffFields(reset, false)
	})
	var ch StyleChange
	note := func(f *diffField) {
		if f.paint {
			ch |= StylePaint
		} else {
			ch |= StyleLayout
		}
		if f.child {
			ch |= StyleInherited
		}
	}
	va, vb := reflect.ValueOf(&a.InheritedStyle).Elem(), reflect.ValueOf(&b.InheritedStyle).Elem()
	for i := range diffInh {
		if !fieldsEqual(va, vb, &diffInh[i]) {
			note(&diffInh[i])
		}
	}
	va, vb = reflect.ValueOf(&a.ResetStyle).Elem(), reflect.ValueOf(&b.ResetStyle).Elem()
	for i := range diffReset {
		if !fieldsEqual(va, vb, &diffReset[i]) {
			note(&diffReset[i])
		}
	}
	if a.Custom != b.Custom && !customEqual(a.Custom, b.Custom) {
		// custom properties are inherited; they also feed var() in
		// this element's own properties, compared above
		ch |= StyleInherited | StylePaint
	}
	if a.inheritsReset != b.inheritsReset {
		ch |= StyleLayout
	}
	return ch
}

// InheritsReset reports whether the style took a non-inherited property
// from its parent ('inherit', or a value equivalent to it): it can then
// change with any change of the parent's style.
func (cs *ComputedStyle) InheritsReset() bool { return cs != nil && cs.inheritsReset }

func customEqual(a, b *CustomProps) bool {
	if a.Len() != b.Len() {
		return false
	}
	eq := true
	a.Range(func(k string, v []ComponentValue) bool {
		w, ok := b.Get(k)
		if !ok || !sameCV(v, w) && !tokensEqual(v, w, 0) {
			eq = false
		}
		return eq
	})
	return eq
}
