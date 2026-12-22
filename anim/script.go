package anim

import (
	"math"
	"strings"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Script-driven keyframe effects (Web Animations API: element.animate,
// new KeyframeEffect). The timing model lives with the script bindings
// (webapi); they hand the timeline a list of effects, each with its
// target, keyframes and current iteration progress, through a source
// function installed with SetScriptSource. Apply composes them on top of
// the CSS animations and transitions of the element, in list order (the
// animation composite order), so layout, paint and getComputedStyle see
// them. See README.md.

// Limits for script effects.
const (
	maxScriptEffects        = 100000 // effects taken from the source
	maxScriptEffectsPerElem = 256    // the last ones in composite order win
	maxScriptKeyframes      = 1000
	maxScriptDecls          = 512 // declarations per keyframe
	maxDeclValueLen         = 1 << 16
)

// Decl is one property-value pair of a script keyframe: a CSS property
// name (custom properties included) and its value text.
type Decl struct{ Name, Value string }

// ScriptKeyframe is one keyframe of a script effect.
type ScriptKeyframe struct {
	Offset float64            // computed keyframe offset
	Easing css.TimingFunction // keyframe easing (zero value: linear)
	Props  *css.Keyframe      // compiled declarations (CompileKeyframe); may be nil
}

// ScriptEffect is a keyframe effect whose timing is computed elsewhere.
type ScriptEffect struct {
	Target    *dom.Node
	Keyframes []ScriptKeyframe // sorted by Offset
	// Progress is the effect's iteration progress (the transformed
	// progress, possibly outside [0, 1] with overshooting easings); NaN
	// means the effect is not in effect and contributes nothing.
	Progress float64
}

// ScriptAnimatable reports whether a CSS property may appear in script
// keyframes (Web Animations: animation-*, transition-*, direction,
// unicode-bidi and will-change are not animatable). Custom properties are
// accepted.
func ScriptAnimatable(name string) bool {
	if strings.HasPrefix(name, "--") {
		return len(name) > 2
	}
	if strings.HasPrefix(name, "animation") || strings.HasPrefix(name, "transition") {
		return false
	}
	switch name {
	case "direction", "unicode-bidi", "will-change", "all":
		return false
	}
	return css.IsKnownProperty(name)
}

// ParseDecl validates value for property name (as a keyframe value) and
// returns its serialization; ok is false for invalid values, !important
// and unknown or non-animatable properties.
func ParseDecl(name, value string) (string, bool) {
	if len(value) > maxDeclValueLen || !ScriptAnimatable(name) || !wholeValue(value) {
		return "", false
	}
	ds := css.ParseDeclarations(name + ":" + value)
	if len(ds) != 1 || ds[0].Name != name || ds[0].Important {
		return "", false
	}
	return ds[0].ValueText(), true
}

// wholeValue reports whether s cannot end the declaration early: no ';'
// or unbalanced closing bracket outside strings and blocks.
func wholeValue(s string) bool {
	depth := 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '\\':
			i++
		case c == '(' || c == '[' || c == '{':
			depth++
		case c == ')' || c == ']' || c == '}':
			depth--
			if depth < 0 {
				return false
			}
		case c == ';' && depth == 0:
			return false
		}
	}
	return true
}

// CompileKeyframe compiles declarations (validated with ParseDecl) into a
// css.Keyframe for Engine.ApplyKeyframe. Invalid declarations are
// dropped; nil when none is left.
func CompileKeyframe(decls []Decl) *css.Keyframe {
	var b strings.Builder
	b.WriteString("@keyframes x{0%{")
	var names []string
	for i, d := range decls {
		if i >= maxScriptDecls {
			break
		}
		if len(d.Value) > maxDeclValueLen || !wholeValue(d.Value) {
			continue
		}
		ds := css.ParseDeclarations(d.Name + ":" + d.Value)
		if len(ds) != 1 || ds[0].Name != d.Name || ds[0].Important || !ScriptAnimatable(d.Name) {
			continue
		}
		b.WriteString(ds[0].String())
		b.WriteString(";")
		names = append(names, d.Name)
	}
	if len(names) == 0 {
		return nil
	}
	b.WriteString("}}")
	r, ok := css.ParseRule(b.String(), nil)
	if !ok {
		return nil
	}
	kr, ok := r.(*css.KeyframesRule)
	if !ok || len(kr.Keyframes) != 1 {
		return nil
	}
	k := kr.Keyframes[0]
	// the serialized declarations must come back unchanged (no value can
	// close the block and inject others)
	if len(k.Decls) != len(names) {
		return nil
	}
	for i, d := range k.Decls {
		if d.Name != names[i] {
			return nil
		}
	}
	return k
}

// KeyframeProperties lists the longhands (logical ones as written) that
// keyframes set, in first-appearance order.
func KeyframeProperties(kfs []ScriptKeyframe) []string {
	var out []string
	seen := map[string]bool{}
	for i, k := range kfs {
		if i >= maxScriptKeyframes {
			break
		}
		if k.Props == nil {
			continue
		}
		for _, p := range k.Props.Properties() {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// scriptLayer is the timeline's script effect state.
type scriptLayer struct {
	res     *style.Resolver
	src     func() []*ScriptEffect
	dirty   bool
	gen     uint64
	byNode  map[*dom.Node][]*ScriptEffect
	hooks   map[*dom.Node]scriptHook
	running bool
	busy    bool
}

type scriptHook struct {
	gen       uint64
	base, out *css.ComputedStyle
}

// SetScriptSource installs the provider of script effects. The timeline
// calls src lazily, at most once after each InvalidateScript, while it
// computes styles (src must not run script). r is the resolver whose
// Override is Apply (it computes keyframe values against the parent
// style). A nil src removes the layer.
func (tl *Timeline) SetScriptSource(r *style.Resolver, src func() []*ScriptEffect) {
	if tl == nil {
		return
	}
	if src == nil {
		tl.script = nil
		return
	}
	tl.script = &scriptLayer{res: r, src: src, dirty: true, byNode: map[*dom.Node][]*ScriptEffect{}, hooks: map[*dom.Node]scriptHook{}}
}

// InvalidateScript tells the timeline that the script effects or their
// progress changed. The caller must also drop the resolver's cached
// styles (style.Resolver.InvalidateStyles) and relayout.
func (tl *Timeline) InvalidateScript() {
	if tl == nil || tl.script == nil {
		return
	}
	tl.script.dirty = true
	tl.script.gen++
}

// SetScriptRunning records whether script animations need further frames;
// Running reports it too.
func (tl *Timeline) SetScriptRunning(b bool) {
	if tl == nil || tl.script == nil {
		return
	}
	tl.script.running = b
}

func (tl *Timeline) scriptRunning() bool {
	return tl != nil && tl.script != nil && tl.script.running
}

// HasScriptEffects reports whether n currently has script effects in
// effect.
func (tl *Timeline) HasScriptEffects(n *dom.Node) bool {
	if tl == nil || tl.script == nil {
		return false
	}
	tl.script.sync()
	return len(tl.script.byNode[n]) > 0
}

func (s *scriptLayer) sync() {
	if !s.dirty {
		return
	}
	s.dirty = false
	clear(s.byNode)
	clear(s.hooks)
	list := s.src()
	if len(list) > maxScriptEffects {
		list = list[:maxScriptEffects]
	}
	for _, e := range list {
		if e == nil || e.Target == nil || e.Target.Type != dom.ElementNode || math.IsNaN(e.Progress) || math.IsInf(e.Progress, 0) || len(e.Keyframes) == 0 {
			continue
		}
		l := append(s.byNode[e.Target], e)
		if len(l) > maxScriptEffectsPerElem {
			l = l[1:]
		}
		s.byNode[e.Target] = l
	}
}

// applyScript is Apply for elements with script effects: the CSS layer
// (Apply itself, re-entered with the layer disabled), then each effect.
func (tl *Timeline) applyScript(n *dom.Node, base *css.ComputedStyle) (*css.ComputedStyle, bool) {
	s := tl.script
	if s == nil || s.busy {
		return nil, false
	}
	s.sync()
	effs := s.byNode[n]
	if len(effs) == 0 {
		return nil, false
	}
	if h, ok := s.hooks[n]; ok && h.gen == s.gen && h.base == base {
		return h.out, true
	}
	s.busy = true
	under := tl.Apply(n, base)
	s.busy = false
	var parent *css.ComputedStyle
	if p := n.StyleParent(); p != nil && p.Type == dom.ElementNode && s.res != nil {
		parent = s.res.Style(p)
	}
	out := under
	for _, e := range effs {
		out = tl.applyEffect(s.res, e, out, parent)
	}
	s.hooks[n] = scriptHook{gen: s.gen, base: base, out: out}
	return out, true
}

// EffectStyle returns under with effect e applied at its current progress
// (for commitStyles); under itself when e is not in effect.
func (tl *Timeline) EffectStyle(r *style.Resolver, n *dom.Node, under *css.ComputedStyle, e *ScriptEffect) *css.ComputedStyle {
	if under == nil || e == nil || n == nil || math.IsNaN(e.Progress) || math.IsInf(e.Progress, 0) {
		return under
	}
	var parent *css.ComputedStyle
	if p := n.StyleParent(); p != nil && p.Type == dom.ElementNode && r != nil {
		parent = r.Style(p)
	}
	return tl.applyEffect(r, e, under, parent)
}

type scriptStop struct {
	off  float64
	cs   *css.ComputedStyle
	ease css.TimingFunction
}

// applyEffect returns under with e's animated values (Web Animations §5.3
// "the effect value of a keyframe effect", replace composite).
func (tl *Timeline) applyEffect(r *style.Resolver, e *ScriptEffect, under, parent *css.ComputedStyle) *css.ComputedStyle {
	if r == nil || r.Engine == nil {
		return under
	}
	kfs := e.Keyframes
	if len(kfs) > maxScriptKeyframes {
		kfs = kfs[:maxScriptKeyframes]
	}
	styles := make([]*css.ComputedStyle, len(kfs))
	props := map[string][]scriptStop{}
	var order []string
	for i, k := range kfs {
		if k.Props == nil {
			continue
		}
		styles[i] = r.Engine.ApplyKeyframe(under, parent, k.Props)
		for _, name := range k.Props.Properties() {
			if ph := css.LogicalToPhysical(name, under.WritingMode, under.Direction); ph != "" {
				name = ph
			}
			if _, ok := props[name]; !ok {
				order = append(order, name)
			}
			props[name] = append(props[name], scriptStop{k.Offset, styles[i], k.Easing})
		}
	}
	if len(order) == 0 {
		return under
	}
	p := e.Progress
	out := under.Clone()
	for _, name := range order {
		stops := props[name]
		if stops[0].off != 0 {
			stops = append([]scriptStop{{0, under, css.EaseLinear}}, stops...)
		}
		if stops[len(stops)-1].off != 1 {
			stops = append(stops, scriptStop{1, under, css.EaseLinear})
		}
		var s0, s1 *scriptStop
		single := false
		if p < 0 && countOffset(stops, 0) > 1 {
			s0, single = &stops[0], true
		} else if p >= 1 && countOffset(stops, 1) > 1 {
			s0, single = &stops[len(stops)-1], true
		} else {
			// the last stop with offset <= p and < 1; else the last one
			// with offset 0
			si := -1
			for i := range stops {
				if stops[i].off <= p && stops[i].off < 1 {
					si = i
				}
			}
			if si < 0 {
				for i := range stops {
					if stops[i].off == 0 {
						si = i
					}
				}
			}
			if si < 0 || si+1 >= len(stops) {
				si = 0
			}
			s0, s1 = &stops[si], &stops[si+1]
		}
		if single {
			css.InterpolateProperty(name, s0.cs, s0.cs, out, 0)
			continue
		}
		var t float64
		if d := s1.off - s0.off; d > 0 {
			t = (p - s0.off) / d
		}
		t = s0.ease.Eval(t)
		if math.IsNaN(t) {
			t = 0
		}
		css.InterpolateProperty(name, s0.cs, s1.cs, out, t)
	}
	return out
}

func countOffset(stops []scriptStop, off float64) int {
	n := 0
	for _, s := range stops {
		if s.off == off {
			n++
		}
	}
	return n
}
