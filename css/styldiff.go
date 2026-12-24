package css

import (
	"fmt"
	"hash/fnv"
	"io"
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
	"WebkitTextFillColor": true, "WebkitTextStrokeColor": true, "TextEmphasisColor": true,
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
	"AnimationFillMode": true, "AnimationPlayState": true, "AnimationComposition": true,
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
	diffGroups           []diffGroup
	inheritedType, reset = reflect.TypeOf(InheritedStyle{}), reflect.TypeOf(ResetStyle{})
	rareType             = reflect.TypeOf(RareResetStyle{})
)

// diffGroup is a group of ResetStyle held by pointer (the reset
// sub-groups and the rare group): idx is its field index in ResetStyle.
type diffGroup struct {
	idx    int
	fields []diffField
}

// resetGroupFields returns the indices of the ResetStyle fields holding a
// group by pointer (embedded), in field order.
func resetGroupFields() []int {
	var out []int
	for i := 0; i < reset.NumField(); i++ {
		if f := reset.Field(i); f.Anonymous && f.Type.Kind() == reflect.Pointer {
			out = append(out, i)
		}
	}
	return out
}

func diffFields(t reflect.Type, child bool) []diffField {
	out := make([]diffField, 0, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.Anonymous && f.Type.Kind() == reflect.Pointer {
			continue // a group held by pointer: compared field by field (diffGroups)
		}
		out = append(out, diffField{idx: i, paint: paintOnly[f.Name], child: child || childVisible[f.Name], comparable: plainComparable(f.Type, 0)})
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
		for _, i := range resetGroupFields() {
			diffGroups = append(diffGroups, diffGroup{idx: i, fields: diffFields(reset.Field(i).Type.Elem(), false)})
		}
	})
	if styleDiffUseGen() {
		if groupNilMismatch(a, b) {
			return StyleLayout | StyleInherited
		}
		ch := diffStylesGen(a, b)
		if a.Custom != b.Custom && !customEqual(a.Custom, b.Custom) {
			ch |= StyleInherited | StylePaint
		}
		if a.inheritsReset != b.inheritsReset {
			ch |= StyleLayout
		}
		return ch
	}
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
	va, vb := reflect.ValueOf(a.InheritedStyle).Elem(), reflect.ValueOf(b.InheritedStyle).Elem()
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
	for _, g := range diffGroups {
		pa, pb := va.Field(g.idx), vb.Field(g.idx)
		if pa.Pointer() == pb.Pointer() {
			continue
		}
		if pa.IsNil() || pb.IsNil() {
			return StyleLayout | StyleInherited
		}
		ga, gb := pa.Elem(), pb.Elem()
		for i := range g.fields {
			if !fieldsEqual(ga, gb, &g.fields[i]) {
				note(&g.fields[i])
			}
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

// Generated comparison (styldiff_gen.go, written by
// TestStyleDiffGenerated): the fields of the style groups compared with
// plain Go code. It is used only while its signature matches the types;
// a stale file falls back to the reflection loops above.

const (
	cmpPlain     = iota // ==
	cmpSlice            // slice of ==-comparable elements
	cmpSliceDeep        // other slices
	cmpDeep             // reflect.DeepEqual
)

type styleDiffFieldInfo struct {
	name  string
	typ   string // typeShape
	t     reflect.Type
	paint bool
	child bool
	cmp   int
}

// styleDiffFieldInfos describes the compared fields of a style group the
// way the reflection loops compare them.
func styleDiffFieldInfos(t reflect.Type, child bool) []styleDiffFieldInfo {
	var out []styleDiffFieldInfo
	for _, f := range diffFields(t, child) {
		sf := t.Field(f.idx)
		cmp := cmpDeep
		switch {
		case f.comparable:
			cmp = cmpPlain
		case sf.Type.Kind() == reflect.Slice && plainComparable(sf.Type.Elem(), 0):
			cmp = cmpSlice
		case sf.Type.Kind() == reflect.Slice:
			cmp = cmpSliceDeep
		}
		out = append(out, styleDiffFieldInfo{name: sf.Name, typ: typeShape(sf.Type, 0), t: sf.Type, paint: f.paint, child: f.child, cmp: cmp})
	}
	return out
}

// typeShape describes t with the fields of the struct types it holds
// (the generated code compares nested fields one by one).
func typeShape(t reflect.Type, depth int) string {
	if depth > 6 {
		return t.String()
	}
	switch t.Kind() {
	case reflect.Struct:
		s := t.String() + "{"
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			s += f.Name + " " + typeShape(f.Type, depth+1) + ";"
		}
		return s + "}"
	case reflect.Slice, reflect.Array, reflect.Pointer:
		return t.Kind().String() + "(" + typeShape(t.Elem(), depth+1) + ")"
	}
	return t.String()
}

// styleDiffSignature hashes the compared fields of the style groups.
func styleDiffSignature() uint64 {
	h := fnv.New64a()
	groups := []struct {
		t     reflect.Type
		child bool
	}{{inheritedType, true}, {reset, false}}
	for _, i := range resetGroupFields() {
		fmt.Fprintf(h, "%s@%d;", reset.Field(i).Name, i)
		groups = append(groups, struct {
			t     reflect.Type
			child bool
		}{reset.Field(i).Type.Elem(), false})
	}
	for _, g := range groups {
		fmt.Fprintf(h, "%s{", g.t.Name())
		for _, f := range styleDiffFieldInfos(g.t, g.child) {
			fmt.Fprintf(h, "%s %s %v %v %d;", f.name, f.typ, f.paint, f.child, f.cmp)
		}
		h.Write([]byte("}"))
	}
	// inheritedEqualGen compares every field of the inherited group
	io.WriteString(h, typeShape(inheritedType, 0))
	return h.Sum64()
}

var (
	styleDiffGenOnce sync.Once
	styleDiffGenUse  bool
)

// styleDiffGenOK reports whether styldiff_gen.go matches the types.
func styleDiffGenOK() bool {
	styleDiffGenOnce.Do(func() { styleDiffGenUse = styleDiffSignature() == styleDiffGenSig })
	return styleDiffGenUse
}

// styleDiffUseGen selects the generated comparison (a variable for tests).
var styleDiffUseGen = styleDiffGenOK

// StyleSharingActive reports whether styldiff_gen.go matches the style
// types. When it does not (a field was added to ComputedStyle or to one
// of its groups and the file was not regenerated), styles are still
// correct, but they are compared by reflection and no longer share
// their inherited, reset and rare groups: about 1.5 KB more per element.
// Tests of the packages that use styles check it, so that a stale file
// fails their runs too (go test ./css -run TestStyleDiffGenerated
// -gen-styldiff regenerates it).
func StyleSharingActive() bool { return styleDiffGenOK() }

// diffSliceEq compares slices of comparable elements as deepEqualValue.
func diffSliceEq[T comparable](a, b []T) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// diffSliceDeepEq compares other slices as deepEqualValue.
func diffSliceDeepEq[T any](a, b []T) bool {
	if len(a) != len(b) || (a == nil) != (b == nil) {
		return false
	}
	if len(a) == 0 || &a[0] == &b[0] {
		return true
	}
	return reflect.DeepEqual(a, b)
}

// diffIfaceEq compares interface values as reflect.DeepEqual.
func diffIfaceEq[T any](a, b T) bool {
	if any(a) == nil || any(b) == nil {
		return any(a) == nil && any(b) == nil
	}
	return reflect.DeepEqual(a, b)
}

// diffDeepEq compares other values as deepEqualValue.
func diffDeepEq[T any](a, b T) bool { return reflect.DeepEqual(a, b) }
