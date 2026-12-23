package css

import (
	"math"
	"reflect"
)

// Interpolation of shadows, filters, grid track lists and basic shapes,
// and composition (addition and accumulation) of computed values.

// maxAnimListLen bounds list values an interpolation builds.
const maxAnimListLen = 1024

// InterpolateShadows interpolates shadow lists (padding the shorter list
// with transparent zero shadows). Mismatched inset flags interpolate
// discretely.
func InterpolateShadows(a, b []Shadow, t float64) []Shadow {
	if v, ok := interpShadows(a, b, t, nil); ok {
		return v.([]Shadow)
	}
	if t < 0.5 {
		return a
	}
	return b
}

func interpShadows(a, b []Shadow, t float64, cx *interpCtx) (any, bool) {
	n := max(len(a), len(b))
	if n > maxAnimListLen {
		return nil, false
	}
	if n == 0 {
		return []Shadow(nil), true
	}
	out := make([]Shadow, n)
	for i := 0; i < n; i++ {
		var x, y Shadow
		switch {
		case i < len(a) && i < len(b):
			x, y = a[i], b[i]
		case i < len(a):
			x = a[i]
			y = Shadow{Inset: x.Inset, Color: Transparent}
		default:
			y = b[i]
			x = Shadow{Inset: y.Inset, Color: Transparent}
		}
		if x.Inset != y.Inset {
			return nil, false
		}
		ca, cb := resolveCurrent(x.Color, y.Color, cx)
		out[i] = Shadow{
			OffsetX: lerp(x.OffsetX, y.OffsetX, t),
			OffsetY: lerp(x.OffsetY, y.OffsetY, t),
			Blur:    math.Max(0, lerp(x.Blur, y.Blur, t)),
			Spread:  lerp(x.Spread, y.Spread, t),
			Color:   interpColor(ca, cb, t),
			Inset:   x.Inset,
		}
	}
	return out, true
}

// filterInitial returns the lacuna (identity) value of a filter function.
func filterInitial(k FilterKind) FilterFunc {
	f := FilterFunc{Kind: k}
	switch k {
	case FilterBrightness, FilterContrast, FilterOpacity, FilterSaturate:
		f.Amount = 1
	case FilterDropShadow:
		f.Shadow = Shadow{Color: Transparent}
	}
	return f
}

// interpFilters follows Filter Effects 1 §9: lists whose functions match
// pairwise (the shorter one extended with initial values, none as an
// empty list) interpolate per function; others are discrete.
func interpFilters(a, b []FilterFunc, t float64, cx *interpCtx) (any, bool) {
	n := max(len(a), len(b))
	if n > maxAnimListLen {
		return nil, false
	}
	if n == 0 {
		return []FilterFunc(nil), true
	}
	out := make([]FilterFunc, n)
	for i := 0; i < n; i++ {
		var x, y FilterFunc
		switch {
		case i < len(a) && i < len(b):
			x, y = a[i], b[i]
		case i < len(a):
			x = a[i]
			y = filterInitial(x.Kind)
		default:
			y = b[i]
			x = filterInitial(y.Kind)
		}
		if x.Kind != y.Kind || x.Kind == FilterURL {
			return nil, false
		}
		f := FilterFunc{Kind: x.Kind}
		if x.Kind == FilterDropShadow {
			v, ok := interpShadows([]Shadow{x.Shadow}, []Shadow{y.Shadow}, t, cx)
			if !ok {
				return nil, false
			}
			f.Shadow = v.([]Shadow)[0]
		} else {
			f.Amount = lerp(x.Amount, y.Amount, t)
		}
		out[i] = f
	}
	return clampFilters(out), true
}

// clampFilters clamps filter amounts to their ranges.
func clampFilters(l []FilterFunc) []FilterFunc {
	for i := range l {
		f := &l[i]
		switch f.Kind {
		case FilterBlur, FilterBrightness, FilterContrast, FilterSaturate:
			f.Amount = math.Max(0, f.Amount)
		case FilterGrayscale, FilterInvert, FilterOpacity, FilterSepia:
			f.Amount = math.Max(0, math.Min(1, f.Amount))
		case FilterDropShadow:
			f.Shadow.Blur = math.Max(0, f.Shadow.Blur)
		}
	}
	return l
}

// interpGridTracks interpolates track lists of the same structure (same
// entries, repeat() counts and number of tracks; CSS Grid 2 §7.2.5). Each
// track interpolates on its own: sizes of the same kind interpolate as
// lengths (or flex), others flip at 0.5, as do the line names.
func interpGridTracks(a, b GridTrackList, t float64) (any, bool) {
	if a.None || b.None || a.Subgrid || b.Subgrid || a.Masonry || b.Masonry {
		if a.None && b.None {
			return a, true
		}
		return nil, false
	}
	if len(a.Entries) != len(b.Entries) {
		return nil, false
	}
	flip := func(x, y TrackSize) TrackSize {
		if t < 0.5 {
			return x
		}
		return y
	}
	out := GridTrackList{Entries: make([]GridTrackEntry, len(a.Entries))}
	for i := range a.Entries {
		x, y := a.Entries[i], b.Entries[i]
		if x.Repeat != y.Repeat || x.Count != y.Count || len(x.Tracks) != len(y.Tracks) {
			return nil, false
		}
		e := GridTrackEntry{Repeat: x.Repeat, Count: x.Count, LineNames: x.LineNames, Tracks: make([]TrackSize, len(x.Tracks))}
		if t >= 0.5 {
			e.LineNames = y.LineNames
		}
		for k := range x.Tracks {
			p, q := x.Tracks[k], y.Tracks[k]
			// auto repeaters interpolate only when every track does
			autoRep := x.Repeat != RepeatNone && x.Repeat != RepeatCount
			if p.Kind != q.Kind {
				if autoRep {
					return nil, false
				}
				e.Tracks[k] = flip(p, q)
				continue
			}
			mn, ok1 := interpTrackBreadth(p.Min, q.Min, t)
			mx, ok2 := interpTrackBreadth(p.Max, q.Max, t)
			if autoRep && (!ok1 || !ok2) {
				return nil, false
			}
			if !ok1 {
				mn = flip(p, q).Min
			}
			if !ok2 {
				mx = flip(p, q).Max
			}
			e.Tracks[k] = TrackSize{Kind: p.Kind, Min: mn, Max: mx}
		}
		out.Entries[i] = e
	}
	out.TrailingNames = a.TrailingNames
	if t >= 0.5 {
		out.TrailingNames = b.TrailingNames
	}
	return out, true
}

// interpTrackBreadth interpolates track breadths: lengths with lengths,
// flex with flex; keywords only match themselves.
func interpTrackBreadth(a, b Length, t float64) (Length, bool) {
	if a.Unit == UnitFr || b.Unit == UnitFr {
		if a.Unit != b.Unit {
			return Length{}, false
		}
		return Length{Value: math.Max(0, lerp(a.Value, b.Value, t)), Unit: UnitFr}, true
	}
	if a.IsKeyword() || b.IsKeyword() {
		if a == b {
			return a, true
		}
		return Length{}, false
	}
	l, ok := interpLength(a, b, t)
	if ok && l.Unit != UnitCalc && l.Value < 0 {
		l.Value = 0
	}
	return l, ok
}

// interpBasicShape interpolates shapes of the same kind and reference box
// (CSS Shapes 1 §basic-shape interpolation).
func interpBasicShape(a, b BasicShape, t float64) (any, bool) {
	if a.Kind != b.Kind || a.HasBox != b.HasBox || a.Box != b.Box || a.FillRule != b.FillRule {
		return nil, false
	}
	out := a
	switch a.Kind {
	case ShapeNone, ShapeBox:
		return a, true
	case ShapeURL, ShapePath:
		if a.URL == b.URL && a.Path == b.Path {
			return a, true
		}
		return nil, false
	case ShapeCircle, ShapeEllipse, ShapeInset:
		if len(a.Args) != len(b.Args) {
			return nil, false
		}
		out.Args = make([]Length, len(a.Args))
		for i := range a.Args {
			l, ok := interpLengthAuto(a.Args[i], b.Args[i], t)
			if !ok {
				// closest-side / farthest-side only match themselves
				if a.Args[i] != b.Args[i] {
					return nil, false
				}
				l = a.Args[i]
			}
			if l.Unit != UnitCalc && !l.IsKeyword() && l.Value < 0 && a.Kind != ShapeInset {
				l.Value = 0
			}
			out.Args[i] = l
		}
		if a.Kind == ShapeInset {
			for i := range a.Radii {
				v, ok := interpReflect(reflect.ValueOf(a.Radii[i]), reflect.ValueOf(b.Radii[i]), t, nil, 0)
				if !ok {
					return nil, false
				}
				out.Radii[i] = clampAny(v, rangeNonNeg, 0).(Radius)
			}
		} else {
			x, ok1 := interpLength(a.Center.X, b.Center.X, t)
			y, ok2 := interpLength(a.Center.Y, b.Center.Y, t)
			if !ok1 || !ok2 {
				return nil, false
			}
			out.Center = Position2D{X: x, Y: y}
		}
		return out, true
	case ShapePolygon:
		if len(a.Points) != len(b.Points) {
			return nil, false
		}
		out.Points = make([]Length, len(a.Points))
		for i := range a.Points {
			l, ok := interpLength(a.Points[i], b.Points[i], t)
			if !ok {
				return nil, false
			}
			out.Points[i] = l
		}
		return out, true
	}
	return nil, false
}

// ---------------------------------------------------------------------------
// composition

// compositeValue returns under (op) val for the computed values of d.
func compositeValue(d *propDef, p *animProp, under, val any, op CompositeOperation, cx *interpCtx) (any, bool) {
	switch d.name {
	case "vertical-align":
		a, b := under.(VerticalAlign), val.(VerticalAlign)
		if a.Keyword != VerticalAlignKeywordLength || b.Keyword != VerticalAlignKeywordLength {
			return nil, false
		}
		return makeVerticalAlign(addLengths(a.lengthPct(), b.lengthPct()), cx), true
	case "stroke-dasharray":
		return nil, false // neither additive nor cumulative (SVG 2 §13.5.6)
	case "line-height":
		a, b := under.(LineHeight), val.(LineHeight)
		if a.Kind != b.Kind || a.Kind == LineHeightNormal {
			return nil, false
		}
		return LineHeight{Kind: a.Kind, Value: math.Max(0, a.Value+b.Value)}, true
	}
	v, ok := addAny(under, val, op, cx, 0)
	if !ok {
		return nil, false
	}
	if p.rng.hasMin || p.rng.hasMax {
		v = clampAny(v, p.rng, 0)
	}
	return v, true
}

func addLengths(a, b Length) Length {
	if a.Unit == b.Unit && a.Unit != UnitCalc {
		return Length{Value: a.Value + b.Value, Unit: a.Unit}
	}
	if a.IsZero() && a.Unit != UnitCalc {
		return b
	}
	if b.IsZero() && b.Unit != UnitCalc {
		return a
	}
	return mixLengths(a, 1, b, 1)
}

// addAny adds (or accumulates) two values of the same type. Lists add by
// concatenation and accumulate item by item.
func addAny(a, b any, op CompositeOperation, cx *interpCtx, depth int) (any, bool) {
	if depth > 8 {
		return nil, false
	}
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return x + y, ok
	case int:
		y, ok := b.(int)
		return x + y, ok
	case Length:
		y, ok := b.(Length)
		if !ok || x.IsKeyword() || y.IsKeyword() {
			return nil, false
		}
		return addLengths(x, y), true
	case Color:
		y, ok := b.(Color)
		if !ok {
			return nil, false
		}
		x, y = resolveCurrent(x, y, cx)
		return addColors(x, y), true
	case AutoColor:
		y, ok := b.(AutoColor)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		ca, cb := resolveCurrent(x.Color, y.Color, cx)
		return AutoColor{Color: addColors(ca, cb)}, true
	case Paint:
		y, ok := b.(Paint)
		if !ok || x.Kind != PaintColor || y.Kind != PaintColor {
			return nil, false
		}
		ca, cb := resolveCurrent(x.Color, y.Color, cx)
		return Paint{Kind: PaintColor, Color: addColors(ca, cb)}, true
	case []Shadow:
		y, ok := b.([]Shadow)
		if !ok {
			return nil, false
		}
		if op == CompositeAdd {
			if len(x)+len(y) > maxAnimListLen {
				return nil, false
			}
			return append(append([]Shadow(nil), x...), y...), true
		}
		return accumulateShadows(x, y, cx)
	case []FilterFunc:
		y, ok := b.([]FilterFunc)
		if !ok {
			return nil, false
		}
		if op == CompositeAdd {
			if len(x)+len(y) > maxAnimListLen {
				return nil, false
			}
			return append(append([]FilterFunc(nil), x...), y...), true
		}
		return accumulateFilters(x, y, cx)
	case TransformList:
		y, ok := b.(TransformList)
		if !ok {
			return nil, false
		}
		if op == CompositeAdd {
			return addTransforms(x, y), true
		}
		return accumulateTransforms(x, y)
	case Rotate:
		y, ok := b.(Rotate)
		if !ok {
			return nil, false
		}
		if x.None {
			return y, true
		}
		if y.None {
			return x, true
		}
		ax, ay, az := rotateAxis(x)
		bx, by, bz := rotateAxis(y)
		if sameAxis(ax, ay, az, bx, by, bz) {
			nx, ny, nz, _ := normAxis(ax, ay, az)
			return Rotate{X: nx, Y: ny, Z: nz, Angle: x.Angle + y.Angle}, true
		}
		q := quatMul(quatOf(bx, by, bz, y.Angle), quatOf(ax, ay, az, x.Angle))
		w := math.Max(-1, math.Min(1, q[3]))
		s := math.Sqrt(1 - w*w)
		if s < 1e-12 {
			return Rotate{Z: 1}, true
		}
		return Rotate{X: q[0] / s, Y: q[1] / s, Z: q[2] / s, Angle: 2 * math.Acos(w) * 180 / math.Pi}, true
	case Scale:
		y, ok := b.(Scale)
		if !ok {
			return nil, false
		}
		if x.None {
			return y, true
		}
		if y.None {
			return x, true
		}
		if op == CompositeAccumulate {
			return Scale{X: x.X + y.X - 1, Y: x.Y + y.Y - 1, Z: x.Z + y.Z - 1}, true
		}
		return Scale{X: x.X * y.X, Y: x.Y * y.Y, Z: x.Z * y.Z}, true
	case Translate:
		y, ok := b.(Translate)
		if !ok {
			return nil, false
		}
		if x.None {
			return y, true
		}
		if y.None {
			return x, true
		}
		return Translate{X: addLengths(x.X, y.X), Y: addLengths(x.Y, y.Y), Z: x.Z + y.Z}, true
	case AspectRatio:
		return nil, false // not additive (CSS Values 4 §3.1.1)
	case ZIndex:
		y, ok := b.(ZIndex)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		return ZIndex{Value: x.Value + y.Value}, true
	case IntOrAuto:
		y, ok := b.(IntOrAuto)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		return IntOrAuto{Value: x.Value + y.Value}, true
	case FontStyle:
		y, ok := b.(FontStyle)
		if !ok || x.Kind != FontStyleKindOblique || y.Kind != FontStyleKindOblique {
			return nil, false
		}
		return FontStyle{Kind: FontStyleKindOblique, Angle: math.Max(-90, math.Min(90, x.Angle+y.Angle))}, true
	case TextIndent:
		y, ok := b.(TextIndent)
		if !ok || x.Hanging != y.Hanging || x.EachLine != y.EachLine {
			return nil, false
		}
		return TextIndent{Length: addLengths(x.Length, y.Length), Hanging: x.Hanging, EachLine: x.EachLine}, true
	case []Length:
		y, ok := b.([]Length)
		if !ok {
			return nil, false
		}
		return interpRepeatable(x, y, func(p, q Length) (Length, bool) {
			if p.IsKeyword() || q.IsKeyword() {
				return Length{}, false
			}
			return addLengths(p, q), true
		})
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
			out[i] = FontFeature{Tag: x[i].Tag, Value: x[i].Value + y[i].Value}
		}
		return out, true
	case ClipRect:
		// edges add pairwise; an auto edge only matches an auto edge
		y, ok := b.(ClipRect)
		if !ok || x.Auto || y.Auto {
			return nil, false
		}
		edge := func(p, q Length) (Length, bool) {
			if p.Unit == UnitAuto || q.Unit == UnitAuto {
				return p, p.Unit == q.Unit
			}
			return addLengths(p, q), true
		}
		var out ClipRect
		var ok1, ok2, ok3, ok4 bool
		out.Top, ok1 = edge(x.Top, y.Top)
		out.Right, ok2 = edge(x.Right, y.Right)
		out.Bottom, ok3 = edge(x.Bottom, y.Bottom)
		out.Left, ok4 = edge(x.Left, y.Left)
		return out, ok1 && ok2 && ok3 && ok4
	case GridTrackList, BasicShape, Image, VerticalAlign, LineHeight, BgSize, []BgSize:
		return nil, false
	}
	// structs of additive values (Radius, Position2D, Spacing, ...)
	ra, rb := reflect.ValueOf(a), reflect.ValueOf(b)
	if !ra.IsValid() || !rb.IsValid() || ra.Type() != rb.Type() {
		return nil, false
	}
	switch ra.Kind() {
	case reflect.Struct:
		v := reflect.New(ra.Type()).Elem()
		v.Set(ra)
		for i := 0; i < ra.NumField(); i++ {
			f := v.Field(i)
			if !f.CanSet() {
				continue
			}
			x, ok := addAny(ra.Field(i).Interface(), rb.Field(i).Interface(), op, cx, depth+1)
			if !ok {
				if ra.Field(i).Interface() == rb.Field(i).Interface() {
					continue // equal flags and keywords
				}
				return nil, false
			}
			setField(f, x)
		}
		return v.Interface(), true
	case reflect.Array:
		v := reflect.New(ra.Type()).Elem()
		for i := 0; i < ra.Len(); i++ {
			x, ok := addAny(ra.Index(i).Interface(), rb.Index(i).Interface(), op, cx, depth+1)
			if !ok {
				return nil, false
			}
			setField(v.Index(i), x)
		}
		return v.Interface(), true
	}
	return nil, false
}

func accumulateShadows(a, b []Shadow, cx *interpCtx) (any, bool) {
	n := max(len(a), len(b))
	if n > maxAnimListLen {
		return nil, false
	}
	out := make([]Shadow, n)
	for i := 0; i < n; i++ {
		var x, y Shadow
		switch {
		case i < len(a) && i < len(b):
			x, y = a[i], b[i]
		case i < len(a):
			x = a[i]
			y = Shadow{Inset: x.Inset, Color: Transparent}
		default:
			y = b[i]
			x = Shadow{Inset: y.Inset, Color: Transparent}
		}
		if x.Inset != y.Inset {
			return nil, false
		}
		ca, cb := resolveCurrent(x.Color, y.Color, cx)
		out[i] = Shadow{OffsetX: x.OffsetX + y.OffsetX, OffsetY: x.OffsetY + y.OffsetY,
			Blur: math.Max(0, x.Blur+y.Blur), Spread: x.Spread + y.Spread, Color: addColors(ca, cb), Inset: x.Inset}
	}
	return out, true
}

func accumulateFilters(a, b []FilterFunc, cx *interpCtx) (any, bool) {
	n := max(len(a), len(b))
	if n > maxAnimListLen {
		return nil, false
	}
	out := make([]FilterFunc, n)
	for i := 0; i < n; i++ {
		var x, y FilterFunc
		switch {
		case i < len(a) && i < len(b):
			x, y = a[i], b[i]
		case i < len(a):
			x = a[i]
			y = filterInitial(x.Kind)
		default:
			y = b[i]
			x = filterInitial(y.Kind)
		}
		if x.Kind != y.Kind || x.Kind == FilterURL {
			return nil, false
		}
		f := FilterFunc{Kind: x.Kind}
		switch x.Kind {
		case FilterDropShadow:
			v, ok := accumulateShadows([]Shadow{x.Shadow}, []Shadow{y.Shadow}, cx)
			if !ok {
				return nil, false
			}
			f.Shadow = v.([]Shadow)[0]
		case FilterBrightness, FilterContrast, FilterOpacity, FilterSaturate:
			// identity 1: accumulate the offsets from it
			f.Amount = x.Amount + y.Amount - 1
		default:
			f.Amount = x.Amount + y.Amount
		}
		out[i] = f
	}
	return clampFilters(out), true
}

// addColors adds two colors component-wise (premultiplied sRGB, clamped).
func addColors(a, b Color) Color {
	if a.Current || b.Current {
		return b
	}
	fa, fb := a.toF(), b.toF()
	al := math.Min(1, fa.a+fb.a)
	if al <= 0 {
		return Transparent
	}
	c := func(x, xa, y, ya float64) float64 {
		return math.Max(0, math.Min(1, (x*xa+y*ya)/al))
	}
	return rgbaF{c(fa.r, fa.a, fb.r, fb.a), c(fa.g, fa.a, fb.g, fb.a), c(fa.b, fa.a, fb.b, fb.a), al}.toColor()
}

// interpColor interpolates two computed colors (CSS Color 4 §12.1): in
// premultiplied sRGB when both are legacy colors (the result stays an
// rgb() color), otherwise in Oklab (the result serializes as oklab()).
func interpColor(a, b Color, t float64) Color {
	if a.Current || b.Current {
		if t < 0.5 {
			return a
		}
		return b
	}
	if a.IsLegacy() && b.IsLegacy() {
		fa, fb := a.toF(), b.toF()
		al := math.Max(0, math.Min(1, lerp(fa.a, fb.a, t)))
		if al <= 0 {
			return Transparent
		}
		c := func(x, y float64) float64 { return lerp(x*fa.a, y*fb.a, t) / al }
		return rgbaF{c(fa.r, fb.r), c(fa.g, fb.g), c(fa.b, fb.b), al}.toColor()
	}
	va, vb := convertColor(colorV(a), csOklab), convertColor(colorV(b), csOklab)
	va.leg, vb.leg = false, false
	v := interpolateInSpace(csOklab, "", va, vb, t)
	v.leg = false
	if !math.IsNaN(v.a) {
		v.a = math.Max(0, math.Min(1, v.a))
	}
	if !math.IsNaN(v.c[0]) {
		v.c[0] = math.Max(0, math.Min(1, v.c[0]))
	}
	return v.toColor()
}
