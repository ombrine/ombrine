package anim

import (
	"math"
	"testing"

	"browser/css"
)

func TestTransformAnimsEligibilityAndEval(t *testing.T) {
	f := setup(t, `<style>
@keyframes spin { 100% { transform: rotate(360deg); } }
@keyframes multi { 100% { transform: rotate(360deg); opacity: 0.2; } }
@keyframes spin3d { 100% { transform: rotateX(180deg); } }
#ok { animation: spin 4s linear infinite; }
#multi { animation: multi 4s linear infinite; }
#d3 { animation: spin3d 4s linear infinite; }
#paused { animation: spin 4s linear infinite paused; }
#indiv { rotate: 45deg; animation: spin 4s linear infinite; }
#none { display: none; animation: spin 4s linear infinite; }
</style>
<div id=ok></div>
<div id=multi></div>
<div id=d3></div>
<div id=paused></div>
<div id=indiv></div>
<div id=none></div>`)

	// Even before the first Update (pending state), #ok should be eligible.
	f.flush()
	tas := f.tl.TransformAnims()
	if len(tas) != 1 || tas[0].Node != f.doc.GetElementByID("ok") || !tas[0].Pending {
		t.Fatalf("pending TransformAnims = %d items (node/pending mismatch)", len(tas))
	}

	// After Update, Start is resolved and Pending becomes false.
	f.at(100)
	tas = f.tl.TransformAnims()
	if len(tas) != 1 {
		t.Fatalf("TransformAnims = %d, want 1", len(tas))
	}
	ta := tas[0]
	if ta.Pending {
		t.Errorf("expected Pending=false after Update")
	}
	if len(ta.Stops) != 2 || ta.Stops[0].Offset != 0 || ta.Stops[1].Offset != 1 {
		t.Fatalf("stops = %+v, want implicit 0 and explicit 1", ta.Stops)
	}

	// Evaluate at 1s of a 4s linear spin -> 90deg.
	list, running, ok := ta.EvalTransform(1.0)
	if !ok || !running {
		t.Fatalf("EvalTransform(1.0) = running:%v ok:%v", running, ok)
	}
	m := list.Matrix(30, 30)
	if math.Abs(m.A) > 1e-4 || math.Abs(m.B-1) > 1e-4 || math.Abs(m.C+1) > 1e-4 || math.Abs(m.D) > 1e-4 {
		t.Fatalf("matrix at 1s = %+v, want 90deg rotation", m)
	}
}

func TestTransformAnimFiniteAndDirection(t *testing.T) {
	f := setup(t, `<style>
@keyframes ring {
  0% { transform: rotate(0deg); }
  100% { transform: rotate(180deg); }
}
#a { animation: ring 1s linear -0.25s 2 alternate forwards; }
</style><div id=a></div>`)
	f.at(0)
	tas := f.tl.TransformAnims()
	if len(tas) != 1 {
		t.Fatalf("TransformAnims = %d, want 1", len(tas))
	}
	ta := tas[0]

	// At elapsed=0 with delay=-0.25s, local=0.25s -> 45deg.
	l0, run0, ok0 := ta.EvalTransform(0)
	if !ok0 || !run0 {
		t.Fatalf("EvalTransform(0) failed: running=%v ok=%v", run0, ok0)
	}
	m0 := l0.Matrix(20, 20)
	want := math.Sqrt2 / 2
	if math.Abs(m0.A-want) > 1e-4 || math.Abs(m0.B-want) > 1e-4 {
		t.Fatalf("matrix at 0s = %+v, want 45deg", m0)
	}

	// Second iteration alternates (reverse): at elapsed=1.25s, local=1.5s -> iter=1, p=0.5 -> 90deg.
	l1, run1, ok1 := ta.EvalTransform(1.25)
	if !ok1 || !run1 {
		t.Fatalf("EvalTransform(1.25) failed")
	}
	m1 := l1.Matrix(20, 20)
	if math.Abs(m1.A) > 1e-4 || math.Abs(m1.B-1) > 1e-4 {
		t.Fatalf("matrix at 1.25s = %+v, want 90deg", m1)
	}

	// Past end (local >= 2s): running=false, forwards fill holds 0deg (end of reverse iter 1).
	l2, run2, ok2 := ta.EvalTransform(3.0)
	if !ok2 || run2 {
		t.Fatalf("EvalTransform(3.0) = running:%v ok:%v, want running:false ok:true", run2, ok2)
	}
	m2 := l2.Matrix(20, 20)
	if math.Abs(m2.A-1) > 1e-4 || math.Abs(m2.B) > 1e-4 {
		t.Fatalf("matrix after end = %+v, want identity", m2)
	}
	_ = css.TransformList(l2)
}

func TestTransformAnimClonesLinearTimingPoints(t *testing.T) {
	f := setup(t, `<style>
@keyframes spin {
  0% { transform: rotate(0deg); animation-timing-function: linear(0, 0.25 50%, 1); }
  100% { transform: rotate(360deg); }
}
#a { animation: spin 2s linear(0, 0.5 25%, 1) infinite; }
</style><div id=a></div>`)
	f.at(0)
	tas := f.tl.TransformAnims()
	if len(tas) != 1 {
		t.Fatalf("TransformAnims = %d, want 1", len(tas))
	}
	ta := tas[0]
	if len(ta.Timing.Points) == 0 || len(ta.Stops[0].Timing.Points) == 0 {
		t.Fatalf("expected linear() timing points to be populated")
	}
	// Mutating the snapshot's Points must not alias the timeline's animation.
	ta.Timing.Points[0].Output = 42
	ta.Stops[0].Timing.Points[0].Output = 42
	tas2 := f.tl.TransformAnims()
	if tas2[0].Timing.Points[0].Output == 42 || tas2[0].Stops[0].Timing.Points[0].Output == 42 {
		t.Fatal("TransformAnims aliased TimingFunction.Points slice")
	}
}

func TestTransformAnimsRejectsStaleKeyframesOnRuleChange(t *testing.T) {
	f := setup(t, `<style id=s>
@keyframes spin { 100% { transform: rotate(90deg); } }
#a { animation: spin 2s linear 0s infinite; }
</style><div id=a></div>`)
	f.at(0)
	if tas := f.tl.TransformAnims(); len(tas) != 1 {
		t.Fatalf("initial TransformAnims = %d, want 1", len(tas))
	}

	// Replace @keyframes while putting #a into a positive delay with fill:none
	// so applyKeyframes does not immediately re-populate a.kfStyles (a.kfBase
	// is cleared to nil, leaving stale a.kfList/a.kfStyles from the old rule).
	styleEl := f.doc.GetElementByID("s")
	styleEl.SetTextContent(`
@keyframes spin { 100% { transform: rotate(270deg); } }
#a { animation: spin 2s linear 5s infinite; }
`)
	f.flush()

	if tas := f.tl.TransformAnims(); len(tas) != 0 {
		t.Fatalf("TransformAnims returned %d stale entries after @keyframes changed while kfBase==nil", len(tas))
	}
}
