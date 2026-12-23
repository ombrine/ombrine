package webapi

import (
	"math"
	"sort"
	"strings"

	"browser/anim"
	"browser/css"
	"browser/js"
)

// Keyframe processing for KeyframeEffect (Web Animations §6.6 "processing
// a keyframes argument"): the array and property-indexed forms, offsets,
// easings and composite modes, computed offsets, and getKeyframes.

// Limits on script keyframes.
const (
	waMaxKeyframes  = 1000 // keyframes per effect (also values per property list)
	waMaxProperties = 512  // animation properties per keyframe object
)

// waProp is one property of a keyframe: its IDL attribute name, CSS name
// and serialized value.
type waProp struct{ idl, css, value string }

// waKeyframe is a processed keyframe.
type waKeyframe struct {
	offset     nullable // specified offset (null if none)
	computed   float64  // computed offset
	easing     css.TimingFunction
	easingText string
	composite  string // auto, replace, add, accumulate
	props      []waProp
	compiled   *css.Keyframe
}

// idlToCSS converts a keyframe member name (IDL attribute name) to the CSS
// property it animates.
func idlToCSS(k string) (string, bool) {
	if strings.HasPrefix(k, "--") {
		return k, anim.ScriptAnimatable(k)
	}
	switch k {
	case "cssFloat":
		return "float", true
	case "cssOffset":
		return "offset", anim.ScriptAnimatable("offset")
	case "float", "offset", "easing", "composite", "computedOffset":
		return "", false
	}
	if k == "" || len(k) > 64 {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(k); i++ {
		c := k[i]
		switch {
		case c >= 'A' && c <= 'Z':
			if i == 0 {
				return "", false
			}
			b.WriteByte('-')
			b.WriteByte(c + 'a' - 'A')
		case c >= 'a' && c <= 'z':
			b.WriteByte(c)
		default:
			return "", false
		}
	}
	name := b.String()
	if !anim.ScriptAnimatable(name) {
		return "", false
	}
	return name, true
}

// cssToIDL converts a CSS property name to its keyframe member name.
func cssToIDL(name string) string {
	if strings.HasPrefix(name, "--") {
		return name
	}
	switch name {
	case "float":
		return "cssFloat"
	case "offset":
		return "cssOffset"
	}
	var b strings.Builder
	up := false
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c == '-' {
			up = i > 0
			continue
		}
		if up && c >= 'a' && c <= 'z' {
			c -= 'a' - 'A'
		}
		up = false
		b.WriteByte(c)
	}
	return b.String()
}

// rawKeyframe is a keyframe-like object after WebIDL conversion.
type rawKeyframe struct {
	offsets    []nullable
	easings    []string
	composites []string
	props      []rawProp
}

type rawProp struct {
	idl, css string
	values   []string
}

var compositeModes = map[string]bool{"replace": true, "add": true, "accumulate": true, "auto": true}

// iterMethod returns v[Symbol.iterator] when v is an object with one
// (TypeError if it is not callable); nil otherwise.
func (c *Call) iterMethod(v js.Value) *js.Object {
	if !v.IsObject() {
		return nil
	}
	m := c.Call(c.W.waHelper("iterMethod"), js.Undefined, v)
	if m.IsNullish() {
		return nil
	}
	if !m.IsCallable() {
		c.TypeError("The object's @@iterator is not callable.")
	}
	return m.Object()
}

// collect returns at most max values of the iterable v (using method m).
func (c *Call) collect(v js.Value, m *js.Object, max int) []js.Value {
	arr := c.Call(c.W.waHelper("collect"), js.Undefined, v, m.Value(), Num(float64(max)))
	o := arr.Object()
	if o == nil {
		return nil
	}
	n := o.Len()
	out := make([]js.Value, 0, n)
	for i := 0; i < n; i++ {
		x, err := o.Index(c.RT, i)
		c.Check(err)
		out = append(out, x)
	}
	return out
}

// convertOffset converts a double? keyframe offset.
func (c *Call) convertOffset(v js.Value) nullable {
	if v.IsNullish() {
		return unresolved
	}
	f := c.W.toNum(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		c.TypeError("Failed to read the 'offset' property: The provided double value is non-finite.")
	}
	return some(f)
}

func (c *Call) convertComposite(v js.Value) string {
	s := c.W.toStr(v)
	if !compositeModes[s] {
		c.TypeError("Failed to read the 'composite' property: The provided value '%s' is not a valid enum value of type CompositeOperationOrAuto.", s)
	}
	return s
}

// processKeyframeLike converts one keyframe-like object (o may be nil for
// null/undefined); allowLists selects the property-indexed form.
func (c *Call) processKeyframeLike(o *js.Object, allowLists bool) rawKeyframe {
	var k rawKeyframe
	if o == nil {
		if !allowLists {
			k.offsets = []nullable{unresolved}
			k.easings = []string{"linear"}
			k.composites = []string{"auto"}
		}
		return k
	}
	// dictionary members, in lexicographic order
	cv := c.Get(o, "composite")
	if allowLists {
		if cv.IsUndefined() {
			// default: empty list
		} else if m := c.iterMethod(cv); m != nil {
			for _, x := range c.collect(cv, m, waMaxKeyframes) {
				k.composites = append(k.composites, c.convertComposite(x))
			}
		} else {
			k.composites = []string{c.convertComposite(cv)}
		}
	} else if cv.IsUndefined() {
		k.composites = []string{"auto"}
	} else {
		k.composites = []string{c.convertComposite(cv)}
	}
	ev := c.Get(o, "easing")
	if allowLists {
		if ev.IsUndefined() {
		} else if m := c.iterMethod(ev); m != nil {
			for _, x := range c.collect(ev, m, waMaxKeyframes) {
				k.easings = append(k.easings, c.W.toStr(x))
			}
		} else {
			k.easings = []string{c.W.toStr(ev)}
		}
	} else if ev.IsUndefined() {
		k.easings = []string{"linear"}
	} else {
		k.easings = []string{c.W.toStr(ev)}
	}
	ov := c.Get(o, "offset")
	if allowLists {
		if ov.IsUndefined() {
		} else if m := c.iterMethod(ov); m != nil {
			for _, x := range c.collect(ov, m, waMaxKeyframes) {
				k.offsets = append(k.offsets, c.convertOffset(x))
			}
		} else {
			k.offsets = []nullable{c.convertOffset(ov)}
		}
	} else {
		k.offsets = []nullable{c.convertOffset(ov)}
	}
	// animation properties, sorted by code point
	keysV := c.Call(c.W.waHelper("keys"), js.Undefined, o.Value())
	var props []rawProp
	if ko := keysV.Object(); ko != nil {
		n := ko.Len()
		for i := 0; i < n && len(props) < waMaxProperties; i++ {
			kv, err := ko.Index(c.RT, i)
			c.Check(err)
			key := c.W.toStr(kv)
			if name, ok := idlToCSS(key); ok {
				props = append(props, rawProp{idl: key, css: name})
			}
		}
	}
	sort.SliceStable(props, func(i, j int) bool { return props[i].idl < props[j].idl })
	for i := range props {
		v := c.Get(o, props[i].idl)
		if allowLists {
			if m := c.iterMethod(v); m != nil {
				for _, x := range c.collect(v, m, waMaxKeyframes) {
					props[i].values = append(props[i].values, c.W.toStr(x))
				}
				continue
			}
		}
		props[i].values = []string{c.W.toStr(v)}
	}
	k.props = props
	return k
}

// processKeyframes implements "process a keyframes argument". It throws
// TypeError for invalid input.
func (c *Call) processKeyframes(v js.Value) []waKeyframe {
	if v.IsNullish() {
		return nil
	}
	o := v.Object()
	if o == nil {
		c.TypeError("The provided value is not of type '(sequence<object> or object)'.")
	}
	type pending struct {
		offset    nullable
		computed  float64
		easing    string
		composite string
		props     []waProp
	}
	var frames []pending
	var unusedEasings []string
	if m := c.iterMethod(v); m != nil {
		for _, item := range c.collect(v, m, waMaxKeyframes) {
			if !item.IsNullish() && !item.IsObject() {
				c.TypeError("Keyframes must be objects, or null or undefined.")
			}
			rk := c.processKeyframeLike(item.Object(), false)
			f := pending{offset: rk.offsets[0], easing: rk.easings[0], composite: rk.composites[0]}
			for _, p := range rk.props {
				f.props = append(f.props, waProp{idl: p.idl, css: p.css, value: p.values[0]})
			}
			frames = append(frames, f)
		}
	} else {
		rk := c.processKeyframeLike(o, true)
		type pk struct {
			off  float64
			prop waProp
		}
		var pks []pk
		for _, p := range rk.props {
			n := len(p.values)
			for i, val := range p.values {
				off := 1.0
				if n > 1 {
					off = float64(i) / float64(n-1)
				}
				pks = append(pks, pk{off, waProp{idl: p.idl, css: p.css, value: val}})
				if len(pks) > waMaxKeyframes*4 {
					break
				}
			}
		}
		sort.SliceStable(pks, func(i, j int) bool { return pks[i].off < pks[j].off })
		for _, x := range pks {
			if len(frames) > 0 && frames[len(frames)-1].computed == x.off {
				f := &frames[len(frames)-1]
				replaced := false
				for i := range f.props {
					if f.props[i].idl == x.prop.idl {
						f.props[i] = x.prop
						replaced = true
					}
				}
				if !replaced {
					f.props = append(f.props, x.prop)
				}
				continue
			}
			if len(frames) >= waMaxKeyframes {
				break
			}
			frames = append(frames, pending{offset: unresolved, computed: x.off, easing: "linear", composite: "auto", props: []waProp{x.prop}})
		}
		for i := range frames {
			if i < len(rk.offsets) {
				frames[i].offset = rk.offsets[i]
			}
		}
		easings := rk.easings
		if len(easings) == 0 {
			easings = []string{"linear"}
		}
		if len(easings) > len(frames) {
			unusedEasings = easings[len(frames):]
		}
		for i := range frames {
			frames[i].easing = easings[i%len(easings)]
		}
		if len(rk.composites) > 0 {
			for i := range frames {
				frames[i].composite = rk.composites[i%len(rk.composites)]
			}
		}
		for i := range frames {
			sort.SliceStable(frames[i].props, func(a, b int) bool { return frames[i].props[a].idl < frames[i].props[b].idl })
		}
	}
	// offsets: in [0, 1] and loosely sorted
	prev := math.Inf(-1)
	for _, f := range frames {
		if !f.offset.ok {
			continue
		}
		if f.offset.v < 0 || f.offset.v > 1 {
			c.TypeError("Offsets must be null or in the range [0,1].")
		}
		if f.offset.v < prev {
			c.TypeError("Offsets must be monotonically non-decreasing.")
		}
		prev = f.offset.v
	}
	out := make([]waKeyframe, len(frames))
	for i, f := range frames {
		k := waKeyframe{offset: f.offset, composite: f.composite}
		for _, p := range f.props {
			if val, ok := anim.ParseDecl(p.css, p.value); ok {
				k.props = append(k.props, waProp{idl: p.idl, css: p.css, value: val})
			}
		}
		tf, text, ok := parseEasing(f.easing)
		if !ok {
			c.TypeError("'%s' is not a valid value for easing", f.easing)
		}
		k.easing, k.easingText = tf, text
		out[i] = k
	}
	for _, e := range unusedEasings {
		if _, _, ok := parseEasing(e); !ok {
			c.TypeError("'%s' is not a valid value for easing", e)
		}
	}
	computeOffsets(out)
	for i := range out {
		out[i].compile()
	}
	return out
}

// compile prepares the keyframe's declarations for the anim package.
func (k *waKeyframe) compile() {
	if len(k.props) == 0 {
		k.compiled = nil
		return
	}
	decls := make([]anim.Decl, len(k.props))
	for i, p := range k.props {
		decls[i] = anim.Decl{Name: p.css, Value: p.value}
	}
	k.compiled = anim.CompileKeyframe(decls)
}

// computeOffsets fills in the computed keyframe offsets (§6.6.3 "compute
// missing keyframe offsets").
func computeOffsets(kfs []waKeyframe) {
	n := len(kfs)
	if n == 0 {
		return
	}
	known := make([]bool, n)
	for i := range kfs {
		if kfs[i].offset.ok {
			kfs[i].computed, known[i] = kfs[i].offset.v, true
		}
	}
	if n > 1 && !known[0] {
		kfs[0].computed, known[0] = 0, true
	}
	if !known[n-1] {
		kfs[n-1].computed, known[n-1] = 1, true
	}
	prev := 0
	for i := 1; i < n; i++ {
		if !known[i] {
			continue
		}
		if i-prev > 1 {
			a, b := kfs[prev].computed, kfs[i].computed
			for j := prev + 1; j < i; j++ {
				kfs[j].computed = a + (b-a)*float64(j-prev)/float64(i-prev)
			}
		}
		prev = i
	}
}

// keyframesValue builds the getKeyframes() result.
func (w *Window) keyframesValue(kfs []waKeyframe) js.Value {
	vals := make([]js.Value, len(kfs))
	for i, k := range kfs {
		o := w.rt.NewObject()
		if k.offset.ok {
			o.DefineDataProperty("offset", Num(k.offset.v), true, true, true)
		} else {
			o.DefineDataProperty("offset", js.Null, true, true, true)
		}
		o.DefineDataProperty("easing", Str(k.easingText), true, true, true)
		o.DefineDataProperty("composite", Str(k.composite), true, true, true)
		for _, p := range k.props {
			o.DefineDataProperty(p.idl, Str(p.value), true, true, true)
		}
		o.DefineDataProperty("computedOffset", Num(k.computed), true, true, true)
		vals[i] = o.Value()
	}
	return w.NewArray(vals...)
}

// scriptKeyframes converts processed keyframes for anim.ScriptEffect.
func scriptKeyframes(kfs []waKeyframe) []anim.ScriptKeyframe {
	out := make([]anim.ScriptKeyframe, 0, len(kfs))
	for _, k := range kfs {
		sk := anim.ScriptKeyframe{Offset: k.computed, Easing: k.easing, Props: k.compiled}
		if k.composite != "" && k.composite != "auto" {
			sk.Composite, sk.HasComposite = compositeOp(k.composite), true
		}
		out = append(out, sk)
	}
	return out
}
