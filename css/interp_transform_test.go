package css

import (
	"math"
	"testing"
)

func TestInterpolateAndCloneTransformList(t *testing.T) {
	a := TransformList{{Kind: TfRotate, N: []float64{0}}}
	b := TransformList{{Kind: TfRotate, N: []float64{360}}}

	mid, ok := InterpolateTransformList(a, b, 0.25)
	if !ok {
		t.Fatal("InterpolateTransformList(rotate 0..360, 0.25) returned !ok")
	}
	if len(mid) != 1 || mid[0].Kind != TfRotate || math.Abs(mid[0].N[0]-90) > 1e-6 {
		t.Fatalf("got %+v, want rotate(90deg)", mid)
	}

	// Implicit empty base list ("none") to rotate(360deg) should interpolate smoothly.
	fromNone, ok := InterpolateTransformList(nil, b, 0.5)
	if !ok {
		t.Fatal("InterpolateTransformList(nil, rotate 360, 0.5) returned !ok")
	}
	m := fromNone.Matrix(30, 30)
	// 180deg rotation: A=-1, D=-1, B=0, C=0
	if math.Abs(m.A+1) > 1e-5 || math.Abs(m.D+1) > 1e-5 || math.Abs(m.B) > 1e-5 || math.Abs(m.C) > 1e-5 {
		t.Fatalf("matrix at 0.5 = %+v, want 180deg rotation", m)
	}

	// CloneTransformList isolates slices and nested TfInterp pointers.
	nested := TransformList{{
		Kind: TfInterp,
		Interp: &TransformInterp{
			From: a,
			To:   b,
			T:    0.5,
		},
	}}
	cloned := CloneTransformList(nested)
	if len(cloned) != 1 || cloned[0].Interp == nil || cloned[0].Interp == nested[0].Interp {
		t.Fatalf("CloneTransformList did not deep-copy TfInterp: %+v", cloned)
	}
	nested[0].Interp.From[0].N[0] = 999
	if cloned[0].Interp.From[0].N[0] != 0 {
		t.Fatalf("mutating source affected clone: %v", cloned[0].Interp.From[0].N[0])
	}
}
