package css

import (
	"math"
	"reflect"
	"sort"
	"strings"
	"sync"
)

// Animation of computed values (CSS Values 4 §3 "Combining values",
// Web Animations §5.3, CSS Transitions 2): interpolation, addition and
// accumulation of the computed value of every longhand, per its animation
// type. Values the property cannot interpolate (keywords, mismatched
// lists, ...) animate discretely: the result flips from the first to the
// second value at progress 0.5. Interpolated values are clamped to the
// property's range (non-negative lengths, opacities in [0, 1], positive
// integers, ...), as the spec requires for out-of-range progress.

// CompositeOperation is a Web Animations composite operation.
type CompositeOperation uint8

const (
	CompositeReplace CompositeOperation = iota
	CompositeAdd
	CompositeAccumulate
)

var compositeOperationNames = []string{"replace", "add", "accumulate"}

func (v CompositeOperation) String() string {
	if int(v) < len(compositeOperationNames) {
		return compositeOperationNames[v]
	}
	return ""
}

// animation kinds of a longhand
const (
	animDiscrete uint8 = iota // animatable, discretely
	animInterp                // interpolable by computed value
	animNone                  // not animatable
)

// animRange is a property's value range (applied to interpolated and
// composited results).
type animRange struct {
	min, max       float64
	hasMin, hasMax bool
}

type animProp struct {
	kind uint8
	rng  animRange
	// plainEq: the field's type compares with reflect.Value.Equal (it is
	// comparable and holds no interfaces); others use reflect.DeepEqual
	plainEq bool
}

var (
	animOnce sync.Once
	animTab  []animProp // by PropID
)

var (
	rangeNonNeg = animRange{hasMin: true}
	rangeUnit   = animRange{hasMin: true, hasMax: true, max: 1}
	rangeOne    = animRange{min: 1, hasMin: true}
)

// interpolable longhands beyond those the property table marks
var extraInterp = []string{
	"widows", "orphans", "column-count", "column-width", "column-rule-width", "-webkit-text-stroke-width",
	"font-size-adjust", "tab-size", "text-decoration-thickness", "text-underline-offset", "baseline-shift",
	"x", "y", "cx", "cy", "r", "rx", "ry", "shape-margin", "perspective-origin", "object-position",
	"aspect-ratio", "clip-path", "shape-outside", "grid-template-columns", "grid-template-rows",
	"border-image-slice", "border-image-width", "border-image-outset", "stroke-dasharray",
	"font-variation-settings", "font-style", "clip", "shape-image-threshold", "-webkit-line-clamp",
	"mask-position-x", "mask-position-y", "mask-size", "row-rule-width", "row-rule-color",
	"column-rule-inset-cap-start", "column-rule-inset-cap-end", "column-rule-inset-junction-start",
	"column-rule-inset-junction-end", "row-rule-inset-cap-start", "row-rule-inset-cap-end",
	"row-rule-inset-junction-start", "row-rule-inset-junction-end", "dynamic-range-limit",
}

// line widths snap like their computed values (CSS Values 4 §6.1.1)
var snappedWidths = map[string]bool{
	"border-top-width": true, "border-right-width": true, "border-bottom-width": true,
	"border-left-width": true, "outline-width": true, "column-rule-width": true,
}

// longhands that are not animatable (Web Animations; CSS Animations 1 §2;
// CSS Transitions 1 §2.1 and the "Animation type: not animatable" lines)
var notAnimatable = []string{
	"direction", "unicode-bidi", "will-change", "writing-mode", "text-orientation", "interpolate-size",
	"container-name", "container-type", "text-combine-upright",
}

var propRanges = map[string]animRange{
	"opacity": rangeUnit, "fill-opacity": rangeUnit, "stroke-opacity": rangeUnit, "stop-opacity": rangeUnit,
	"flood-opacity": rangeUnit, "shape-image-threshold": rangeUnit,
	"widows": rangeOne, "orphans": rangeOne, "column-count": rangeOne, "stroke-miterlimit": rangeOne,
	"-webkit-line-clamp": rangeOne,
	"font-weight":        {min: 1, max: 1000, hasMin: true, hasMax: true},
}

var nonNegProps = []string{
	"width", "height", "min-width", "min-height", "max-width", "max-height", "block-size", "inline-size",
	"padding-top", "padding-right", "padding-bottom", "padding-left", "flex-basis", "flex-grow", "flex-shrink",
	"row-gap", "column-gap", "perspective", "border-top-left-radius", "border-top-right-radius",
	"border-bottom-right-radius", "border-bottom-left-radius", "shape-margin", "column-width",
	"column-rule-width", "border-top-width", "border-right-width", "border-bottom-width", "border-left-width",
	"outline-width", "font-size", "line-height", "stroke-width", "r", "rx", "ry", "tab-size",
	"scroll-padding-top", "scroll-padding-right", "scroll-padding-bottom", "scroll-padding-left",
	"-webkit-text-stroke-width", "background-size", "mask-size", "stroke-dasharray", "font-size-adjust",
	"font-stretch", "zoom", "border-image-width", "border-image-outset", "border-image-slice", "border-spacing",
	"text-shadow", "box-shadow", "filter", "backdrop-filter", "aspect-ratio",
}

func animInit() {
	ensureInit()
	tab := make([]animProp, len(propTable))
	for _, d := range propTable[1:] {
		p := &tab[d.id]
		if d.animatable {
			p.kind = animInterp
		}
		if d.field != nil && d.fieldType != nil {
			p.plainEq = plainComparable(d.fieldType, 0)
		}
		n := d.name
		if strings.HasPrefix(n, "animation") || strings.HasPrefix(n, "transition") {
			p.kind = animNone
		}
	}
	set := func(names []string, f func(*animProp)) {
		for _, n := range names {
			if d := propByName[n]; d != nil {
				f(&tab[d.id])
			}
		}
	}
	set(extraInterp, func(p *animProp) { p.kind = animInterp })
	set(notAnimatable, func(p *animProp) { p.kind = animNone })
	set(nonNegProps, func(p *animProp) { p.rng = rangeNonNeg })
	for n, r := range propRanges {
		set([]string{n}, func(p *animProp) { p.rng = r })
	}
	animTab = tab
}

func animOf(d *propDef) *animProp {
	animOnce.Do(animInit)
	if d == nil || int(d.id) >= len(animTab) {
		return &animProp{kind: animNone}
	}
	return &animTab[d.id]
}

// IsAnimatable reports whether the property interpolates smoothly (others
// animate discretely). For a shorthand, whether any longhand does.
func IsAnimatable(name string) bool {
	d := lookupProp(name)
	if d == nil {
		return false
	}
	if d.isShorthand() {
		for _, id := range d.longhands {
			if animOf(propTable[id]).kind == animInterp {
				return true
			}
		}
		return false
	}
	return animOf(d).kind == animInterp
}

// IsNotAnimatable reports whether the longhand is "not animatable"
// (animations and transitions ignore it entirely).
func IsNotAnimatable(name string) bool {
	d := lookupProp(name)
	if d == nil || d.isShorthand() {
		return d == nil
	}
	return !animStorable(d) || animOf(d).kind == animNone
}

// AnimatableProperties lists every longhand that "transition-property:
// all" transitions without transition-behavior: allow-discrete
// (interpolable longhands).
func AnimatableProperties() []string {
	animOnce.Do(animInit)
	var out []string
	for _, d := range propTable[1:] {
		if !d.isShorthand() && animStorable(d) && animTab[d.id].kind == animInterp {
			out = append(out, d.name)
		}
	}
	return out
}

// TransitionableProperties lists every longhand that "transition-property:
// all" covers with transition-behavior: allow-discrete (every animatable
// longhand, discrete ones included).
func TransitionableProperties() []string {
	animOnce.Do(animInit)
	var out []string
	for _, d := range propTable[1:] {
		if !d.isShorthand() && animStorable(d) && animTab[d.id].kind != animNone &&
			!internalProps[d.name] {
			out = append(out, d.name)
		}
	}
	return out
}

// interpCtx carries the styles of an interpolation (for currentcolor and
// percentages that resolve against other properties).
type interpCtx struct {
	from, to, out *ComputedStyle
}

// InterpolateProperty writes into out the value of the named longhand (or
// every longhand of a shorthand) interpolated between from and to at
// progress t. Non-interpolable values flip at t = 0.5. It returns false for
// unknown properties.
func InterpolateProperty(name string, from, to, out *ComputedStyle, t float64) bool {
	ensureInit()
	d := lookupProp(name)
	if d == nil || from == nil || to == nil || out == nil {
		return false
	}
	if d.isShorthand() {
		for _, id := range d.longhands {
			interpolateLonghand(propTable[id], from, to, out, t)
		}
		return true
	}
	interpolateLonghand(d, from, to, out, t)
	return true
}

// CopyProperty copies the computed value of the named longhand (or every
// longhand of a shorthand) from src into out.
func CopyProperty(name string, src, out *ComputedStyle) bool {
	ensureInit()
	d := lookupProp(name)
	if d == nil || src == nil || out == nil {
		return false
	}
	ids := d.longhands
	if !d.isShorthand() {
		ids = []PropID{d.id}
	}
	for _, id := range ids {
		if ld := propTable[id]; !ld.ignored {
			ld.copyFrom(out, src)
		}
	}
	return true
}

// animStorable reports whether the longhand holds a computed value that
// animations can read and write (a field, or a stored string).
func animStorable(d *propDef) bool {
	return !d.ignored && (d.field != nil || d.stored)
}

// Interpolable reports whether the computed values of the longhand in a
// and b interpolate (rather than animate discretely). CSS transitions only
// start between interpolable values unless transition-behavior is
// allow-discrete.
func Interpolable(name string, a, b *ComputedStyle) bool {
	ensureInit()
	d := lookupProp(name)
	if d == nil || a == nil || b == nil {
		return false
	}
	if d.isShorthand() {
		for _, id := range d.longhands {
			ld := propTable[id]
			if animStorable(ld) && !interpolableLonghand(ld, a, b) {
				return false
			}
		}
		return true
	}
	return interpolableLonghand(d, a, b)
}

func interpolableLonghand(d *propDef, a, b *ComputedStyle) bool {
	p := animOf(d)
	if p.kind != animInterp || !animStorable(d) {
		return false
	}
	if usesExtra(d, a, b) {
		_, _, ok := interpStored(d, a, b, a, 0.5)
		return ok
	}
	if d.name == "visibility" {
		va, vb := a.Visibility, b.Visibility
		return va == VisibilityVisible || vb == VisibilityVisible
	}
	cx := &interpCtx{from: a, to: b, out: a}
	_, ok := interpLonghandValue(d, p, d.fieldOf(a).Interface(), d.fieldOf(b).Interface(), 0.5, cx)
	return ok
}

func interpolateLonghand(d *propDef, from, to, out *ComputedStyle, t float64) {
	if !animStorable(d) {
		return
	}
	if usesExtra(d, from, to) {
		if animOf(d).kind == animInterp {
			if s, v, ok := interpStored(d, from, to, out, t); ok {
				setStored(d, out, s, v)
				return
			}
		}
		if t < 0.5 {
			d.copyFrom(out, from)
		} else {
			d.copyFrom(out, to)
		}
		return
	}
	fa, fb := d.fieldOf(from), d.fieldOf(to)
	dst := outField(d, out)
	if d.name == "visibility" {
		// visible wins while either endpoint is visible (0 < t < 1)
		va, vb := fa.Interface().(Visibility), fb.Interface().(Visibility)
		v := va
		switch {
		case t <= 0:
			v = va
		case t >= 1:
			v = vb
		case va == VisibilityVisible || vb == VisibilityVisible:
			v = VisibilityVisible
		default:
			if t >= 0.5 {
				v = vb
			}
		}
		dst.Set(reflect.ValueOf(v))
		return
	}
	p := animOf(d)
	if p.kind == animInterp {
		cx := &interpCtx{from: from, to: to, out: out}
		if v, ok := interpLonghandValue(d, p, fa.Interface(), fb.Interface(), t, cx); ok {
			setField(dst, v)
			return
		}
	}
	if t < 0.5 {
		d.copyFrom(out, from)
	} else {
		d.copyFrom(out, to)
	}
}

// outField returns the addressable field of out for d, to be written. A
// rare, grouped reset or inherited property first gets out its own copy
// of the group: out may still share the initial style's (any style the
// cascade returned that sets no property of the group), and writing
// through it would change every such style.
func outField(d *propDef, out *ComputedStyle) reflect.Value {
	if d.rare {
		out.ownRare()
	}
	if d.inh {
		out.ownInherited()
	}
	if d.resBit != 0 {
		out.ownReset(d.resBit)
	}
	return d.fieldOf(out)
}

func setField(dst reflect.Value, v any) {
	if v == nil {
		dst.Set(reflect.Zero(dst.Type()))
		return
	}
	rv := reflect.ValueOf(v)
	if rv.Type() != dst.Type() {
		if !rv.Type().ConvertibleTo(dst.Type()) {
			return
		}
		rv = rv.Convert(dst.Type())
	}
	dst.Set(rv)
}

// CompositeProperty writes into out the value of the named longhand (or
// every longhand of a shorthand) of value composited onto underlying with
// op (Web Animations §5.4.4: add or accumulate). Discrete values replace.
func CompositeProperty(name string, underlying, value, out *ComputedStyle, op CompositeOperation) bool {
	ensureInit()
	d := lookupProp(name)
	if d == nil || underlying == nil || value == nil || out == nil {
		return false
	}
	ids := d.longhands
	if !d.isShorthand() {
		ids = []PropID{d.id}
	}
	for _, id := range ids {
		compositeLonghand(propTable[id], underlying, value, out, op)
	}
	return true
}

func compositeLonghand(d *propDef, under, val, out *ComputedStyle, op CompositeOperation) {
	if !animStorable(d) {
		return
	}
	if usesExtra(d, under, val) {
		d.copyFrom(out, val)
		return
	}
	fu, fv := d.fieldOf(under), d.fieldOf(val)
	dst := outField(d, out)
	p := animOf(d)
	if op != CompositeReplace && p.kind == animInterp {
		cx := &interpCtx{from: under, to: val, out: out}
		if v, ok := compositeValue(d, p, fu.Interface(), fv.Interface(), op, cx); ok {
			setField(dst, v)
			return
		}
	}
	dst.Set(fv)
}

// AccumulateIteration writes into out value + count × last for the named
// longhand (Web Animations iteration composite "accumulate": the effect
// value plus the final keyframe value per completed iteration).
func AccumulateIteration(name string, value, last, out *ComputedStyle, count float64) bool {
	ensureInit()
	d := lookupProp(name)
	if d == nil || value == nil || last == nil || out == nil || count <= 0 || math.IsInf(count, 0) {
		return false
	}
	ids := d.longhands
	if !d.isShorthand() {
		ids = []PropID{d.id}
	}
	for _, id := range ids {
		ld := propTable[id]
		if ld.ignored || ld.field == nil {
			continue
		}
		p := animOf(ld)
		if p.kind != animInterp {
			continue
		}
		cx := &interpCtx{from: last, to: value, out: out}
		lv := ld.fieldOf(last).Interface()
		if lt, ok := lv.(TransformList); ok {
			if r, ok := accumulateTransformsN(lt, ld.fieldOf(value).Interface().(TransformList), count); ok {
				setField(outField(ld, out), r)
			}
			continue
		}
		// count × last, then + value
		scaled, ok := scaleValue(ld, lv, count, cx)
		if !ok {
			continue
		}
		if v, ok := compositeValue(ld, p, scaled, ld.fieldOf(value).Interface(), CompositeAccumulate, cx); ok {
			setField(outField(ld, out), v)
		}
	}
	return true
}

// scaleValue returns n × v for accumulation (v accumulated with itself
// n times), via interpolation from the neutral value: lerp(0, v, n).
func scaleValue(d *propDef, v any, n float64, cx *interpCtx) (any, bool) {
	p := &animProp{kind: animInterp}
	switch v.(type) {
	case float64, int, Length:
	default:
		// other types (transforms per function, colors, lists) scale by
		// repeated accumulation (bounded)
		out := v
		k := int(math.Min(math.Max(n, 0), 256))
		for i := 1; i < k; i++ {
			r, ok := compositeValue(d, p, out, v, CompositeAccumulate, cx)
			if !ok {
				return nil, false
			}
			out = r
		}
		return out, true
	}
	zero, ok := neutralValue(v)
	if !ok {
		return nil, false
	}
	return interpLonghandValue(d, p, zero, v, n, cx)
}

// neutralValue returns the additive identity of v's type.
func neutralValue(v any) (any, bool) {
	switch x := v.(type) {
	case float64:
		return 0.0, true
	case int:
		return 0, true
	case Length:
		return Length{Unit: UnitPx}, true
	case Color:
		return Transparent, true
	case []Shadow:
		return []Shadow(nil), true
	case TransformList:
		return identityLike(x), true
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// value interpolation

// interpLonghandValue interpolates the computed values a and b of d.
func interpLonghandValue(d *propDef, p *animProp, a, b any, t float64, cx *interpCtx) (any, bool) {
	if math.IsNaN(t) || math.IsInf(t, 0) {
		return nil, false
	}
	switch d.name {
	case "vertical-align":
		return interpVerticalAlign(a.(VerticalAlign), b.(VerticalAlign), t, cx)
	case "line-height":
		return interpLineHeight(a.(LineHeight), b.(LineHeight), t, p.rng)
	case "transform":
		v, ok := interpTransformList(a.(TransformList), b.(TransformList), t)
		return v, ok
	}
	v, ok := interpAny(a, b, t, cx, 0)
	if !ok {
		return nil, false
	}
	if p.rng.hasMin || p.rng.hasMax {
		v = clampAny(v, p.rng, 0)
	}
	if w, isF := v.(float64); isF && snappedWidths[d.name] {
		// endpoints snapped at a device pixel ratio of 1 are whole pixels;
		// other ratios keep the unsnapped value (no device ratio here)
		fa, _ := a.(float64)
		fb, _ := b.(float64)
		if fa == math.Trunc(fa) && fb == math.Trunc(fb) {
			v = snapBorderWidth(roundTiny(w), nil)
		}
	}
	return v, true
}

func lerp(a, b, t float64) float64 { return a + (b-a)*t }

// interpAny interpolates two values of the same type.
func interpAny(a, b any, t float64, cx *interpCtx, depth int) (any, bool) {
	if depth > 8 {
		return nil, false
	}
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return lerp(x, y, t), ok
	case int:
		y, ok := b.(int)
		return roundInt(lerp(float64(x), float64(y), t)), ok
	case Length:
		y, ok := b.(Length)
		if !ok {
			return nil, false
		}
		return interpLength(x, y, t)
	case Color:
		y, ok := b.(Color)
		if !ok {
			return nil, false
		}
		x, y = resolveCurrent(x, y, cx)
		return interpColor(x, y, t), true
	case AutoColor:
		y, ok := b.(AutoColor)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		cx2, cy2 := resolveCurrent(x.Color, y.Color, cx)
		return AutoColor{Color: interpColor(cx2, cy2, t)}, true
	case Paint:
		y, ok := b.(Paint)
		if !ok || x.Kind != PaintColor || y.Kind != PaintColor {
			return nil, false
		}
		ca, cb := resolveCurrent(x.Color, y.Color, cx)
		return Paint{Kind: PaintColor, Color: interpColor(ca, cb, t)}, true
	case []Shadow:
		y, ok := b.([]Shadow)
		if !ok {
			return nil, false
		}
		return interpShadows(x, y, t, cx)
	case []FilterFunc:
		y, ok := b.([]FilterFunc)
		if !ok {
			return nil, false
		}
		return interpFilters(x, y, t, cx)
	case TransformList:
		y, ok := b.(TransformList)
		if !ok {
			return nil, false
		}
		return interpTransformList(x, y, t)
	case Rotate:
		y, ok := b.(Rotate)
		if !ok {
			return nil, false
		}
		return interpRotate(x, y, t)
	case Scale:
		y, ok := b.(Scale)
		if !ok {
			return nil, false
		}
		return interpScale(x, y, t)
	case Translate:
		y, ok := b.(Translate)
		if !ok {
			return nil, false
		}
		return interpTranslate(x, y, t)
	case AspectRatio:
		y, ok := b.(AspectRatio)
		if !ok {
			return nil, false
		}
		return interpAspectRatio(x, y, t)
	case ZIndex:
		y, ok := b.(ZIndex)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		return ZIndex{Value: roundInt(lerp(float64(x.Value), float64(y.Value), t))}, true
	case IntOrAuto:
		y, ok := b.(IntOrAuto)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		return IntOrAuto{Value: roundInt(lerp(float64(x.Value), float64(y.Value), t))}, true
	case FontStyle:
		y, ok := b.(FontStyle)
		if !ok {
			return nil, false
		}
		return interpFontStyle(x, y, t)
	case TextIndent:
		y, ok := b.(TextIndent)
		if !ok || x.Hanging != y.Hanging || x.EachLine != y.EachLine {
			return nil, false
		}
		l, ok := interpLength(x.Length, y.Length, t)
		if !ok {
			return nil, false
		}
		return TextIndent{Length: l, Hanging: x.Hanging, EachLine: x.EachLine}, true
	case ClipRect:
		y, ok := b.(ClipRect)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		var out ClipRect
		var ok1, ok2, ok3, ok4 bool
		out.Top, ok1 = interpLengthAuto(x.Top, y.Top, t)
		out.Right, ok2 = interpLengthAuto(x.Right, y.Right, t)
		out.Bottom, ok3 = interpLengthAuto(x.Bottom, y.Bottom, t)
		out.Left, ok4 = interpLengthAuto(x.Left, y.Left, t)
		return out, ok1 && ok2 && ok3 && ok4
	case BgSize:
		y, ok := b.(BgSize)
		if !ok || x.Kind != y.Kind {
			return nil, false
		}
		if x.Kind != BgSizeExplicit {
			return x, true
		}
		w, ok1 := interpLengthAuto(x.W, y.W, t)
		h, ok2 := interpLengthAuto(x.H, y.H, t)
		return BgSize{Kind: x.Kind, W: w, H: h}, ok1 && ok2
	case []Length:
		y, ok := b.([]Length)
		if !ok {
			return nil, false
		}
		return interpRepeatable(x, y, func(p, q Length) (Length, bool) { return interpLength(p, q, t) })
	case []BgSize:
		y, ok := b.([]BgSize)
		if !ok {
			return nil, false
		}
		return interpRepeatable(x, y, func(p, q BgSize) (BgSize, bool) {
			v, ok := interpAny(p, q, t, cx, depth+1)
			if !ok {
				return BgSize{}, false
			}
			return v.(BgSize), true
		})
	case DynamicRangeLimit:
		// by dynamic-range-limit-mix(): the shares interpolate linearly
		y, ok := b.(DynamicRangeLimit)
		if !ok {
			return nil, false
		}
		mix := func(p, q float32) float32 {
			return float32(math.Max(0, math.Min(100, lerp(float64(p), float64(q), t))))
		}
		return DynamicRangeLimit{Standard: mix(x.Standard, y.Standard), Constrained: mix(x.Constrained, y.Constrained)}, true
	case []FontFeature:
		y, ok := b.([]FontFeature)
		if !ok {
			return nil, false
		}
		x, y = uniqueFeatures(x), uniqueFeatures(y)
		if len(x) != len(y) {
			return nil, false
		}
		out := make([]FontFeature, len(x))
		for i := range x {
			if x[i].Tag != y[i].Tag {
				return nil, false
			}
			out[i] = FontFeature{Tag: x[i].Tag, Value: lerp(x[i].Value, y[i].Value, t)}
		}
		return out, true
	case GridTrackList:
		y, ok := b.(GridTrackList)
		if !ok {
			return nil, false
		}
		return interpGridTracks(x, y, t)
	case BasicShape:
		y, ok := b.(BasicShape)
		if !ok {
			return nil, false
		}
		return interpBasicShape(x, y, t)
	case Image, VerticalAlign, LineHeight:
		return nil, false
	}
	return interpReflect(reflect.ValueOf(a), reflect.ValueOf(b), t, cx, depth)
}

// interpReflect interpolates structs and arrays field by field (types
// made of the value types above: Radius, Position2D, Spacing, ...).
func interpReflect(a, b reflect.Value, t float64, cx *interpCtx, depth int) (any, bool) {
	if !a.IsValid() || !b.IsValid() || a.Type() != b.Type() || depth > 8 {
		return nil, false
	}
	switch a.Kind() {
	case reflect.Struct:
		v := reflect.New(a.Type()).Elem()
		v.Set(a)
		for i := 0; i < a.NumField(); i++ {
			f := v.Field(i)
			if !f.CanSet() {
				continue
			}
			x, ok := interpAny(a.Field(i).Interface(), b.Field(i).Interface(), t, cx, depth+1)
			if !ok {
				return nil, false
			}
			setField(f, x)
		}
		return v.Interface(), true
	case reflect.Array:
		v := reflect.New(a.Type()).Elem()
		for i := 0; i < a.Len(); i++ {
			x, ok := interpAny(a.Index(i).Interface(), b.Index(i).Interface(), t, cx, depth+1)
			if !ok {
				return nil, false
			}
			setField(v.Index(i), x)
		}
		return v.Interface(), true
	case reflect.Bool, reflect.Uint8, reflect.String, reflect.Int8, reflect.Uint16:
		if a.Interface() == b.Interface() {
			return a.Interface(), true
		}
		return nil, false
	}
	return nil, false
}

func roundInt(v float64) int {
	if v > 1e9 {
		return 1e9
	}
	if v < -1e9 {
		return -1e9
	}
	// halves round up; values within 1e-4 of a half count as one (eased
	// progress carries the rounding of serialized timing functions)
	return int(math.Floor(math.Round(v*1e4)/1e4 + 0.5))
}

// resolveCurrent resolves currentcolor against the styles being
// interpolated when only one side is currentcolor.
func resolveCurrent(a, b Color, cx *interpCtx) (Color, Color) {
	if a.Current == b.Current || cx == nil {
		return a, b
	}
	if a.Current && cx.from != nil {
		a = cx.from.Color
	}
	if b.Current && cx.to != nil {
		b = cx.to.Color
	}
	return a, b
}

// interpLength interpolates two computed lengths; keywords (auto, none,
// min-content, ...) do not interpolate. Mixed units produce calc().
func interpLength(a, b Length, t float64) (Length, bool) {
	if a.IsKeyword() || b.IsKeyword() {
		if a.Unit == b.Unit && a.Calc == nil && b.Calc == nil && a.Value == b.Value {
			return a, true
		}
		return Length{}, false
	}
	if a.Unit == UnitNumber && b.Unit != UnitNumber && b.Unit != UnitPercent && b.Unit != UnitCalc {
		a.Unit = UnitPx
	}
	if b.Unit == UnitNumber && a.Unit != UnitNumber && a.Unit != UnitPercent && a.Unit != UnitCalc {
		b.Unit = UnitPx
	}
	if a.Unit == b.Unit && a.Unit != UnitCalc {
		return Length{Value: lerp(a.Value, b.Value, t), Unit: a.Unit}, true
	}
	return mixLengths(a, 1-t, b, t), true
}

// interpLengthAuto is interpLength where auto matches only auto.
func interpLengthAuto(a, b Length, t float64) (Length, bool) {
	if a.IsAuto() && b.IsAuto() {
		return a, true
	}
	return interpLength(a, b, t)
}

// mixLengths returns wa·a + wb·b, simplified (a calc() when the units
// differ).
func mixLengths(a Length, wa float64, b Length, wb float64) Length {
	var terms []*CalcNode
	terms = scaledCalcTerms(terms, lengthToCalc(a), wa, 0)
	terms = scaledCalcTerms(terms, lengthToCalc(b), wb, 0)
	n := &CalcNode{Op: CalcSum, Args: terms}
	lc := lengthCtx{fontSize: 16, rootFontSize: 16}
	s := n.simplify(&lc)
	if s == nil {
		return Length{Unit: UnitPx}
	}
	if s.Op == CalcSum {
		// zero terms vanish, except percentages (which keep the value a
		// <length-percentage>), as browsers serialize interpolated lengths
		args := make([]*CalcNode, 0, len(s.Args))
		for _, a := range s.Args {
			if a.Op == CalcValue && a.Value == 0 && a.Unit != UnitPercent {
				continue
			}
			args = append(args, a)
		}
		switch {
		case len(args) == 1:
			s = args[0]
		case len(args) > 1 && len(args) < len(s.Args):
			s = &CalcNode{Op: CalcSum, Args: args}
		}
	}
	if s.Op == CalcValue {
		return Length{Value: s.Value, Unit: s.Unit}
	}
	return Length{Unit: UnitCalc, Calc: s}
}

// uniqueFeatures returns the font-variation-settings axes of l with
// duplicates removed (the last one wins) in tag order: axis lists
// interpolate tag by tag when they name the same axes (CSS Fonts 4 §8.2).
func uniqueFeatures(l []FontFeature) []FontFeature {
	if len(l) < 2 {
		return l
	}
	out := make([]FontFeature, 0, len(l))
	seen := make(map[string]bool, len(l))
	for i := len(l) - 1; i >= 0; i-- {
		if !seen[l[i].Tag] {
			seen[l[i].Tag] = true
			out = append(out, l[i])
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Tag < out[j].Tag })
	return out
}

// scaledCalcTerms appends to terms the summands of w·n, distributing the
// factor over sums (and folding numeric factors of products) so that the
// mix simplifies to one term per unit (CSS Values 4 §10.12).
func scaledCalcTerms(terms []*CalcNode, n *CalcNode, w float64, depth int) []*CalcNode {
	if n == nil {
		return terms
	}
	if depth < 8 && len(terms) < 64 {
		switch n.Op {
		case CalcValue:
			return append(terms, &CalcNode{Op: CalcValue, Value: n.Value * w, Unit: n.Unit})
		case CalcSum:
			for _, a := range n.Args {
				terms = scaledCalcTerms(terms, a, w, depth+1)
			}
			return terms
		case CalcProduct:
			if len(n.Args) == 2 {
				for i, a := range n.Args {
					if a.Op == CalcValue && a.Unit == UnitNumber {
						return scaledCalcTerms(terms, n.Args[1-i], w*a.Value, depth+1)
					}
				}
			}
		}
	}
	return append(terms, &CalcNode{Op: CalcProduct, Args: []*CalcNode{n, {Op: CalcValue, Value: w, Unit: UnitNumber}}})
}

// InterpolateLength interpolates two computed lengths. Keyword lengths
// (auto, none, ...) interpolate discretely; mixed units produce calc().
func InterpolateLength(a, b Length, t float64) Length {
	if l, ok := interpLength(a, b, t); ok {
		return l
	}
	if t < 0.5 {
		return a
	}
	return b
}

// clampAny clamps v (recursively for lists and structs of numbers and
// lengths) to r.
func clampAny(v any, r animRange, depth int) any {
	if depth > 6 {
		return v
	}
	cl := func(x float64) float64 {
		if r.hasMin && x < r.min {
			x = r.min
		}
		if r.hasMax && x > r.max {
			x = r.max
		}
		return x
	}
	switch x := v.(type) {
	case float64:
		return cl(x)
	case int:
		return int(cl(float64(x)))
	case IntOrAuto:
		if !x.Auto {
			x.Value = int(cl(float64(x.Value)))
		}
		return x
	case Length:
		if x.Unit != UnitCalc && !x.IsKeyword() {
			x.Value = cl(x.Value)
		}
		return x
	case []Length:
		out := make([]Length, len(x))
		for i := range x {
			out[i] = clampAny(x[i], r, depth+1).(Length)
		}
		return out
	case []Shadow:
		for i := range x {
			x[i].Blur = math.Max(0, x[i].Blur)
		}
		return x
	case []FilterFunc:
		return clampFilters(x)
	case AspectRatio, TransformList, Color:
		return v
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Struct, reflect.Array:
		out := reflect.New(rv.Type()).Elem()
		out.Set(rv)
		n := rv.Len
		if rv.Kind() == reflect.Struct {
			n = rv.NumField
		}
		for i := 0; i < n(); i++ {
			var f reflect.Value
			if rv.Kind() == reflect.Struct {
				f = out.Field(i)
			} else {
				f = out.Index(i)
			}
			if !f.CanSet() {
				continue
			}
			setField(f, clampAny(f.Interface(), r, depth+1))
		}
		return out.Interface()
	case reflect.Slice:
		out := reflect.MakeSlice(rv.Type(), rv.Len(), rv.Len())
		for i := 0; i < rv.Len(); i++ {
			setField(out.Index(i), clampAny(rv.Index(i).Interface(), r, depth+1))
		}
		return out.Interface()
	}
	return v
}

// interpRepeatable interpolates two repeatable lists (CSS Values 4 §3.2:
// both are repeated to their least common multiple length).
func interpRepeatable[T any](a, b []T, f func(x, y T) (T, bool)) ([]T, bool) {
	if len(a) == 0 || len(b) == 0 {
		if len(a) == 0 && len(b) == 0 {
			return a, true
		}
		return nil, false
	}
	n := lcm(len(a), len(b))
	if n > 1024 {
		return nil, false
	}
	out := make([]T, n)
	for i := 0; i < n; i++ {
		v, ok := f(a[i%len(a)], b[i%len(b)])
		if !ok {
			return nil, false
		}
		out[i] = v
	}
	return out, true
}

func lcm(a, b int) int {
	x, y := a, b
	for y != 0 {
		x, y = y, x%y
	}
	if x == 0 {
		return 0
	}
	return a / x * b
}

// interpVerticalAlign interpolates <length-percentage> values (keywords
// are discrete). Percentages refer to the element's line height.
func interpVerticalAlign(a, b VerticalAlign, t float64, cx *interpCtx) (any, bool) {
	// baseline is the zero shift (as browsers interpolate it)
	if a.Keyword == VerticalAlignKeywordBaseline {
		a = VerticalAlign{Keyword: VerticalAlignKeywordLength, Length: Px(0)}
	}
	if b.Keyword == VerticalAlignKeywordBaseline {
		b = VerticalAlign{Keyword: VerticalAlignKeywordLength, Length: Px(0)}
	}
	if a.Keyword != VerticalAlignKeywordLength || b.Keyword != VerticalAlignKeywordLength {
		return nil, false
	}
	l, ok := interpLength(a.lengthPct(), b.lengthPct(), t)
	if !ok {
		return nil, false
	}
	return makeVerticalAlign(l, cx), true
}

func (v VerticalAlign) lengthPct() Length {
	if v.Specified.Unit == UnitPercent || v.Specified.Unit == UnitCalc {
		return v.Specified
	}
	return v.Length
}

func makeVerticalAlign(l Length, cx *interpCtx) VerticalAlign {
	out := VerticalAlign{Keyword: VerticalAlignKeywordLength, Length: l}
	if l.Unit == UnitPercent || l.Unit == UnitCalc {
		lh := 0.0
		if cx != nil && cx.out != nil {
			lh = cx.out.LineHeightPx()
		}
		out.Specified = l
		out.Length = Px(l.ResolvePx(lh))
	}
	return out
}

// interpLineHeight interpolates numbers with numbers and lengths with
// lengths (normal and mixed kinds are discrete).
func interpLineHeight(a, b LineHeight, t float64, r animRange) (any, bool) {
	if a.Kind != b.Kind || a.Kind == LineHeightNormal {
		return nil, false
	}
	return LineHeight{Kind: a.Kind, Value: math.Max(0, lerp(a.Value, b.Value, t))}, true
}

// interpFontStyle interpolates oblique angles (normal is oblique 0deg;
// italic is discrete).
func interpFontStyle(a, b FontStyle, t float64) (any, bool) {
	ang := func(f FontStyle) (float64, bool) {
		switch f.Kind {
		case FontStyleKindNormal:
			return 0, true
		case FontStyleKindOblique:
			return f.Angle, true
		}
		return 0, false
	}
	x, ok1 := ang(a)
	y, ok2 := ang(b)
	if !ok1 || !ok2 {
		if a == b {
			return a, true
		}
		return nil, false
	}
	v := math.Max(-90, math.Min(90, lerp(x, y, t)))
	if a.Kind == FontStyleKindNormal && b.Kind == FontStyleKindNormal {
		return a, true
	}
	return FontStyle{Kind: FontStyleKindOblique, Angle: v}, true
}

// interpAspectRatio interpolates ratios by their logarithm (CSS Values 4
// §3.1.1 <ratio>); auto and degenerate ratios are discrete.
func interpAspectRatio(a, b AspectRatio, t float64) (any, bool) {
	if a.Auto != b.Auto || a.Ratio <= 0 || b.Ratio <= 0 || math.IsInf(a.Ratio, 0) || math.IsInf(b.Ratio, 0) {
		return nil, false
	}
	r := math.Exp(lerp(math.Log(a.Ratio), math.Log(b.Ratio), t))
	if !(r > 0) || math.IsInf(r, 0) {
		return nil, false
	}
	return AspectRatio{Auto: a.Auto, Ratio: r, W: r, H: 1}, true
}

// EqualComputedValue reports whether the longhand's computed values in a
// and b are identical by a typed comparison. A false result may be a
// false negative (calc() lengths compare by pointer): confirm by
// serialization when it matters.
func EqualComputedValue(name string, a, b *ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	d := lookupProp(name)
	if d == nil || d.isShorthand() || !animStorable(d) {
		return false
	}
	if d.stored || d.extraOverride {
		sa, oka := a.Extra.get(d.id)
		sb, okb := b.Extra.get(d.id)
		if sa != sb || oka != okb {
			return false
		}
		if d.stored {
			return true
		}
	}
	fa, fb := d.fieldOf(a), d.fieldOf(b)
	if animOf(d).plainEq {
		return fa.Equal(fb)
	}
	return reflect.DeepEqual(fa.Interface(), fb.Interface())
}
