package anim

import (
	"math"
	"testing"
	"time"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/style"
)

func scriptSetup(t *testing.T, src string) (*dom.Document, *style.Resolver, *Timeline) {
	t.Helper()
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	tl := New()
	r.Override = tl.Apply
	tl.SetResolver(r)
	return doc, r, tl
}

func mustKeyframe(t *testing.T, decls ...Decl) *css.Keyframe {
	t.Helper()
	k := CompileKeyframe(decls)
	if k == nil {
		t.Fatalf("CompileKeyframe(%v) = nil", decls)
	}
	return k
}

func TestScriptDecls(t *testing.T) {
	for _, c := range []struct {
		name, value, want string
		ok                bool
	}{
		{"opacity", "0.5", "0.5", true},
		{"margin-left", "10px", "10px", true},
		{"color", "red", "red", true},
		{"opacity", "foo", "", false},
		{"opacity", "1 !important", "", false},
		{"opacity", "1; color: red", "", false},
		{"animation-name", "x", "", false},
		{"transition", "1s", "", false},
		{"direction", "rtl", "", false},
		{"bogus", "1", "", false},
		{"--x", "anything {}", "anything {}", true},
	} {
		got, ok := ParseDecl(c.name, c.value)
		if ok != c.ok || ok && got != c.want {
			t.Errorf("ParseDecl(%q, %q) = %q, %v; want %q, %v", c.name, c.value, got, ok, c.want, c.ok)
		}
	}
	if k := CompileKeyframe([]Decl{{"opacity", "1} 0% { color: red"}}); k != nil {
		t.Errorf("injected keyframe compiled: %v", k.Decls)
	}
	k := CompileKeyframe([]Decl{{"opacity", "0.5"}, {"bogus", "1"}, {"margin", "1px 2px"}})
	if k == nil || len(k.Decls) != 2 {
		t.Fatalf("CompileKeyframe dropped valid declarations: %v", k)
	}
	props := KeyframeProperties([]ScriptKeyframe{{Props: k}})
	if len(props) != 5 || props[0] != "opacity" {
		t.Errorf("KeyframeProperties = %v", props)
	}
}

func TestScriptEffects(t *testing.T) {
	doc, r, tl := scriptSetup(t, `<div id=d style="width:100px; opacity:1"><span id=s></span></div><p id=p style="font-size:10px"></p>`)
	d := doc.GetElementByID("d")
	p := doc.GetElementByID("p")
	fx := &ScriptEffect{Target: d, Keyframes: []ScriptKeyframe{
		{Offset: 0, Props: mustKeyframe(t, Decl{"width", "0px"}, Decl{"color", "rgb(0, 0, 0)"})},
		{Offset: 1, Props: mustKeyframe(t, Decl{"width", "200px"}, Decl{"color", "rgb(200, 0, 0)"})},
	}, Progress: 0.25}
	// only a final keyframe: the implicit 0% keyframe is the underlying value
	fy := &ScriptEffect{Target: p, Keyframes: []ScriptKeyframe{
		{Offset: 1, Props: mustKeyframe(t, Decl{"margin-left", "10em"})},
	}, Progress: 0.5}
	list := []*ScriptEffect{fx, fy}
	calls := 0
	tl.SetScriptSource(r, func() []*ScriptEffect { calls++; return list })
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "50px" {
		t.Errorf("width at 0.25 = %s, want 50px", w)
	}
	if c := r.Style(doc.GetElementByID("s")).GetPropertyValue("color"); c != "rgb(50, 0, 0)" {
		t.Errorf("inherited animated color = %s", c)
	}
	if m := r.Style(p).GetPropertyValue("margin-left"); m != "50px" {
		t.Errorf("margin-left = %s, want 50px (10em at 50%%)", m)
	}
	if calls != 1 {
		t.Errorf("source called %d times, want 1", calls)
	}
	// the same style is returned until invalidation
	if r.Style(d) != r.Style(d) {
		t.Errorf("style not cached")
	}
	fx.Progress = 1
	tl.InvalidateScript()
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "200px" {
		t.Errorf("width at 1 = %s", w)
	}
	// keyframe easing and extrapolation
	fx.Keyframes[0].Easing = css.TimingFunction{Kind: css.TimingSteps, Steps: 2}
	fx.Progress = 0.7
	tl.InvalidateScript()
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "100px" {
		t.Errorf("stepped width = %s, want 100px", w)
	}
	// not in effect: the base value
	fx.Progress = math.NaN()
	tl.InvalidateScript()
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "100px" {
		t.Errorf("width without effect = %s", w)
	}
	if tl.HasScriptEffects(d) || !tl.HasScriptEffects(p) {
		t.Errorf("HasScriptEffects wrong")
	}
	// later effects win
	fx.Progress = 0.5
	fz := &ScriptEffect{Target: d, Keyframes: []ScriptKeyframe{{Offset: 0, Props: mustKeyframe(t, Decl{"width", "7px"})}, {Offset: 1, Props: mustKeyframe(t, Decl{"width", "7px"})}}, Progress: 0}
	list = append(list, fz)
	tl.InvalidateScript()
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "7px" {
		t.Errorf("composite order: width = %s, want 7px", w)
	}
	// EffectStyle (commitStyles)
	out := tl.EffectStyle(r, d, r.Style(d), fx)
	if w := out.GetPropertyValue("width"); w != "100px" {
		t.Errorf("EffectStyle width = %s", w)
	}
	// running flag
	if tl.Running() {
		t.Errorf("Running without script running")
	}
	tl.SetScriptRunning(true)
	if !tl.Running() {
		t.Errorf("Running ignores script animations")
	}
	tl.SetScriptSource(r, nil)
	r.InvalidateStyles()
	if w := r.Style(d).GetPropertyValue("width"); w != "100px" {
		t.Errorf("width after removing the source = %s", w)
	}
}

func TestScriptOverCSSAnimation(t *testing.T) {
	doc, r, tl := scriptSetup(t, `<style>@keyframes k { from { width: 0px; opacity: 0 } to { width: 100px; opacity: 1 } }
		#d { animation: k 1s linear }</style><div id=d></div>`)
	d := doc.GetElementByID("d")
	tl.SetScriptSource(r, func() []*ScriptEffect {
		return []*ScriptEffect{{Target: d, Keyframes: []ScriptKeyframe{{Offset: 0, Props: mustKeyframe(t, Decl{"width", "500px"})}, {Offset: 1, Props: mustKeyframe(t, Decl{"width", "500px"})}}, Progress: 0.5}}
	})
	r.Style(d)
	tl.Update(doc, r, 0)
	tl.Update(doc, r, 500*time.Millisecond)
	tl.InvalidateScript()
	r.InvalidateStyles()
	cs := r.Style(d)
	if w, o := cs.GetPropertyValue("width"), cs.GetPropertyValue("opacity"); w != "500px" || o != "0.5" {
		t.Errorf("width, opacity = %s, %s; want 500px (script over CSS), 0.5 (CSS)", w, o)
	}
	infos := tl.CSSAnimations(d, 500*time.Millisecond)
	if len(infos) != 1 || infos[0].Name != "k" || infos[0].Elapsed != 0.5 || infos[0].Duration != 1 || infos[0].Pending {
		t.Fatalf("CSSAnimations = %+v", infos)
	}
	if again := tl.CSSAnimations(d, time.Second); again[0].Key != infos[0].Key {
		t.Errorf("unstable key")
	}
	if els := tl.CSSAnimatedElements(); len(els) != 1 || els[0] != d {
		t.Errorf("CSSAnimatedElements = %v", els)
	}
}

func TestScriptBounds(t *testing.T) {
	doc, r, tl := scriptSetup(t, `<div id=d></div>`)
	d := doc.GetElementByID("d")
	k := mustKeyframe(t, Decl{"opacity", "0.5"})
	var list []*ScriptEffect
	for i := 0; i < 2000; i++ {
		list = append(list, &ScriptEffect{Target: d, Keyframes: []ScriptKeyframe{{Offset: 1, Props: k}}, Progress: float64(i) / 2000})
	}
	list = append(list, nil, &ScriptEffect{Target: d, Progress: math.Inf(1), Keyframes: []ScriptKeyframe{{Offset: 1, Props: k}}},
		&ScriptEffect{Target: d, Progress: 0.5}, &ScriptEffect{Progress: 0.5, Keyframes: []ScriptKeyframe{{Offset: 1, Props: k}}})
	tl.SetScriptSource(r, func() []*ScriptEffect { return list })
	start := time.Now()
	r.Style(d)
	if time.Since(start) > 5*time.Second {
		t.Errorf("too slow")
	}
	// overshooting progress and odd offsets do not panic
	list = []*ScriptEffect{{Target: d, Keyframes: []ScriptKeyframe{{Offset: 0.5, Props: k}, {Offset: 0.5, Props: k}}, Progress: -3}}
	tl.InvalidateScript()
	r.InvalidateStyles()
	r.Style(d)
	list[0].Progress = 7
	tl.InvalidateScript()
	r.InvalidateStyles()
	r.Style(d)
	var nilTL *Timeline
	nilTL.SetScriptSource(r, nil)
	nilTL.InvalidateScript()
	nilTL.SetScriptRunning(true)
	if nilTL.HasScriptEffects(d) || nilTL.CSSAnimations(d, 0) != nil || nilTL.CSSAnimatedElements() != nil {
		t.Errorf("nil timeline")
	}
}
