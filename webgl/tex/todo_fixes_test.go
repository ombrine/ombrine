package tex

import (
	"math"
	"testing"

	"browser/webgl/sir"
)

// TestSeamlessCubeCorner checks ES 3.0 3.8.9.1 seamless cube map corner
// filtering: the missing corner texel is the average of the 3 adjacent
// texels meeting at that corner, not a clamped duplicate of one of them.
func TestSeamlessCubeCorner(t *testing.T) {
	tx := NewTexture(TargetCube)
	// Assign a unique color to each of the 6 faces (size 2x2).
	faceColor := [6][4]float32{
		{1, 0, 0, 1}, // 0: +X red
		{0, 1, 0, 1}, // 1: -X green
		{0, 0, 1, 1}, // 2: +Y blue
		{1, 1, 0, 1}, // 3: -Y yellow
		{1, 0, 1, 1}, // 4: +Z magenta
		{0, 1, 1, 1}, // 5: -Z cyan
	}
	for fc := 0; fc < 6; fc++ {
		img, err := tx.Allocate(fc, 0, Lookup(RGBA8), RGBA8, 2, 2, 1)
		if err != nil {
			t.Fatal(err)
		}
		c := faceColor[fc]
		fill(img, func(x, y, z int) [4]float32 { return c })
	}
	s := Sampler{MinFilter: LINEAR, MagFilter: LINEAR, WrapS: CLAMP_TO_EDGE, WrapT: CLAMP_TO_EDGE, WrapR: CLAMP_TO_EDGE, CompareMode: NONE}
	b := Bind(tx, &s, Caps{WebGL2: true})
	if !b.Complete() {
		t.Fatal("cube map incomplete")
	}

	// Test all 8 cube corners (±1, ±1, ±1). At each exact corner (s=0 or 1,
	// t=0 or 1, so a=0.5, b=0.5), the 4 bilinear taps are the 3 meeting
	// face texels (weight 1/4 each) plus the corner tap = average of the 3
	// (weight 1/4), so the exact result is the unweighted average of the 3
	// meeting face colors!
	corners := []struct {
		dir   [3]float32
		faces [3]int
	}{
		{[3]float32{1, 1, 1}, [3]int{0, 2, 4}},
		{[3]float32{1, 1, -1}, [3]int{0, 2, 5}},
		{[3]float32{1, -1, 1}, [3]int{0, 3, 4}},
		{[3]float32{1, -1, -1}, [3]int{0, 3, 5}},
		{[3]float32{-1, 1, 1}, [3]int{1, 2, 4}},
		{[3]float32{-1, 1, -1}, [3]int{1, 2, 5}},
		{[3]float32{-1, -1, 1}, [3]int{1, 3, 4}},
		{[3]float32{-1, -1, -1}, [3]int{1, 3, 5}},
	}
	q := query(sir.TexSample, sir.TSamplerCube, len(corners))
	for i, c := range corners {
		q.Coord[0][i], q.Coord[1][i], q.Coord[2][i] = c.dir[0], c.dir[1], c.dir[2]
	}
	b.Sample(q)
	for i, c := range corners {
		var want [4]float32
		for _, fc := range c.faces {
			for k := 0; k < 4; k++ {
				want[k] += faceColor[fc][k] / 3
			}
		}
		for k := 0; k < 4; k++ {
			got := q.Out[k][i]
			if math.Abs(float64(got-want[k])) > 1e-4 {
				t.Errorf("corner %v chan %d: got %v want %v (3-texel average)", c.dir, k, got, want[k])
			}
		}
	}

	// Also check 1x1 cube map corners (every corner of a 1x1 face).
	tx1 := NewTexture(TargetCube)
	for fc := 0; fc < 6; fc++ {
		img, _ := tx1.Allocate(fc, 0, Lookup(RGBA8), RGBA8, 1, 1, 1)
		c := faceColor[fc]
		fill(img, func(x, y, z int) [4]float32 { return c })
	}
	b1 := Bind(tx1, &s, Caps{WebGL2: true})
	q1 := query(sir.TexSample, sir.TSamplerCube, len(corners))
	for i, c := range corners {
		q1.Coord[0][i], q1.Coord[1][i], q1.Coord[2][i] = c.dir[0], c.dir[1], c.dir[2]
	}
	b1.Sample(q1)
	for i, c := range corners {
		var want [4]float32
		for _, fc := range c.faces {
			for k := 0; k < 4; k++ {
				want[k] += faceColor[fc][k] / 3
			}
		}
		for k := 0; k < 4; k++ {
			got := q1.Out[k][i]
			if math.Abs(float64(got-want[k])) > 1e-4 {
				t.Errorf("1x1 corner %v chan %d: got %v want %v", c.dir, k, got, want[k])
			}
		}
	}
}

// TestTexelFetchIncompleteZero checks that texelFetch on an incomplete
// texture (or mismatched sampler kind) returns (0,0,0,0), matching ANGLE
// and GPU mode (glslgen).
func TestTexelFetchIncompleteZero(t *testing.T) {
	// Empty (incomplete) texture.
	tx := NewTexture(Target2D)
	s := DefaultSampler()
	b := Bind(tx, &s, Caps{WebGL2: true})
	qf := query(sir.TexFetch, sir.TSampler2D, 1)
	b.Sample(qf)
	for k := 0; k < 4; k++ {
		if qf.Out[k][0] != 0 {
			t.Errorf("incomplete float texelFetch chan %d = %v want 0", k, qf.Out[k][0])
		}
	}
	qi := query(sir.TexFetch, sir.TISampler2D, 1)
	b.Sample(qi)
	for k := 0; k < 4; k++ {
		if qi.OutI[k][0] != 0 {
			t.Errorf("incomplete int texelFetch chan %d = %v want 0", k, qi.OutI[k][0])
		}
	}

	// Texture present, but sampler/format integer mismatch.
	img, _ := tx.Allocate(0, 0, Lookup(RGBA8), RGBA8, 2, 2, 1)
	img.Data[0], img.Data[3] = 255, 255
	s.MinFilter = NEAREST
	b = Bind(tx, &s, Caps{WebGL2: true})
	qi2 := query(sir.TexFetch, sir.TISampler2D, 1)
	b.Sample(qi2)
	for k := 0; k < 4; k++ {
		if qi2.OutI[k][0] != 0 {
			t.Errorf("mismatched int texelFetch chan %d = %v want 0", k, qi2.OutI[k][0])
		}
	}
}
