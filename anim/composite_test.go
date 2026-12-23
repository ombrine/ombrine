package anim

import (
	"strings"
	"testing"

	"browser/css"
)

func TestScriptComposite(t *testing.T) {
	doc, r, tl := scriptSetup(t, `<div id=d style="margin-left:10px; opacity:0.5; color: rgb(0, 0, 0)"></div>`)
	d := doc.GetElementByID("d")
	fx := &ScriptEffect{Target: d, Keyframes: []ScriptKeyframe{
		{Offset: 0, Props: mustKeyframe(t, Decl{"margin-left", "0px"})},
		{Offset: 1, Props: mustKeyframe(t, Decl{"margin-left", "100px"})},
	}, Progress: 0.5, Composite: css.CompositeAdd}
	tl.SetScriptSource(r, func() []*ScriptEffect { return []*ScriptEffect{fx} })
	r.InvalidateStyles()
	if m := r.Style(d).GetPropertyValue("margin-left"); m != "60px" {
		t.Errorf("add: margin-left = %s, want 60px (10px + 50px)", m)
	}
	// a keyframe's own composite overrides the effect's
	fx.Keyframes[1].Composite, fx.Keyframes[1].HasComposite = css.CompositeReplace, true
	tl.InvalidateScript()
	r.InvalidateStyles()
	if m := r.Style(d).GetPropertyValue("margin-left"); m != "55px" {
		t.Errorf("add/replace keyframes: margin-left = %s, want 55px", m)
	}
	// iteration composite accumulate: only the result is clamped
	fx.Keyframes = []ScriptKeyframe{
		{Offset: 0, Props: mustKeyframe(t, Decl{"opacity", "0"}, Decl{"color", "rgb(0, 0, 0)"})},
		{Offset: 1, Props: mustKeyframe(t, Decl{"opacity", "0.4"}, Decl{"color", "rgb(120, 120, 120)"})},
	}
	fx.Composite, fx.Accumulate, fx.Iteration = css.CompositeReplace, true, 2
	tl.InvalidateScript()
	r.InvalidateStyles()
	if o := r.Style(d).GetPropertyValue("opacity"); o != "1" {
		t.Errorf("accumulate: opacity = %s, want 1 ((0.8 + 1.2) / 2)", o)
	}
	if c := r.Style(d).GetPropertyValue("color"); c != "rgb(255, 255, 255)" {
		t.Errorf("accumulate: color = %s, want rgb(255, 255, 255)", c)
	}
	fx.Progress = 0
	tl.InvalidateScript()
	r.InvalidateStyles()
	if o := r.Style(d).GetPropertyValue("opacity"); o != "0.8" {
		t.Errorf("accumulate at 0: opacity = %s, want 0.8", o)
	}
}

func TestAnimationComposition(t *testing.T) {
	f := setup(t, `<style>
		@keyframes slide { to { margin-left: 100px } }
		@keyframes grow { from { margin-top: 10px; animation-composition: replace } to { margin-top: 20px } }
		#a { margin-left: 50px; animation: slide 1s linear; animation-composition: add }
		#b { margin-top: 5px; animation: grow 1s linear; animation-composition: add }
	</style><div id=a></div><div id=b></div>`)
	f.at(0)
	f.at(500)
	// implicit from = the underlying 50px; to = 50px + 100px
	if m := f.style("a").GetPropertyValue("margin-left"); m != "100px" {
		t.Errorf("animation-composition add: margin-left = %s, want 100px", m)
	}
	// from replaces (10px), to adds (5px + 20px)
	if m := f.style("b").GetPropertyValue("margin-top"); m != "17.5px" {
		t.Errorf("keyframe animation-composition: margin-top = %s, want 17.5px", m)
	}
}

func TestNoTransitionBetweenNonInterpolable(t *testing.T) {
	f := setup(t, `<div id=d style="transition: all 1s; left: 10px"></div>`)
	f.at(0)
	d := f.doc.GetElementByID("d")
	d.SetAttribute("style", "transition: all 1s; left: auto")
	f.r.InvalidateStyles()
	f.at(100)
	if len(f.events) != 0 || f.style("d").GetPropertyValue("left") != "auto" {
		t.Errorf("left 10px -> auto: events %q, left %s", f.eventTypes(), f.style("d").GetPropertyValue("left"))
	}
	// allow-discrete transitions them
	d.SetAttribute("style", "transition: all 1s allow-discrete; left: 10px")
	f.r.InvalidateStyles()
	f.at(200)
	if got := f.eventTypes(); !strings.HasPrefix(got, "transitionrun:left") {
		t.Errorf("allow-discrete: events %q", got)
	}
}

func TestTransitionRotateFullTurn(t *testing.T) {
	// rotate(0deg) and rotate(360deg) serialize alike but differ
	f := setup(t, `<div id=d style="transition: transform 1s linear; transform: rotate(0deg)"></div>`)
	f.at(0)
	f.doc.GetElementByID("d").SetAttribute("style", "transition: transform 1s linear; transform: rotate(360deg)")
	f.r.InvalidateStyles()
	f.at(10)
	if got := f.eventTypes(); !strings.HasPrefix(got, "transitionrun:transform") {
		t.Errorf("rotate(0deg) -> rotate(360deg): events %q", got)
	}
}

func TestNoTransitionUnderScriptAnimation(t *testing.T) {
	f := setup(t, `<div id=d style="transition: opacity 100s; opacity: 1"></div>`)
	d := f.doc.GetElementByID("d")
	f.at(0)
	fx := &ScriptEffect{Target: d, Keyframes: []ScriptKeyframe{
		{Offset: 0, Props: mustKeyframe(t, Decl{"opacity", "0"})},
		{Offset: 1, Props: mustKeyframe(t, Decl{"opacity", "1"})},
	}, Progress: 0}
	f.tl.SetScriptSource(f.r, func() []*ScriptEffect { return []*ScriptEffect{fx} })
	d.SetAttribute("style", "transition: opacity 100s; opacity: 0.5")
	f.r.InvalidateStyles()
	f.at(16)
	for _, e := range f.events {
		if e.Type == TransitionRun {
			t.Fatalf("a transition started under a script animation of the property: %q", f.eventTypes())
		}
	}
}
