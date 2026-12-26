package tex

import (
	"math"
	"math/rand"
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

// TestUploadFastPathParity checks that fast byte-level upload paths are
// bit-identical to the generic float codec path.
func TestUploadFastPathParity(t *testing.T) {
	// 1. Exhaustive 256x256 (c, a) premultiply parity for RGBA/UNSIGNED_BYTE -> RGBA8 & SRGB8_ALPHA8.
	sc, _ := codecFor(RGBA, UNSIGNED_BYTE)
	for _, internal := range []uint32{RGBA8, SRGB8_ALPHA8} {
		f := Lookup(internal)
		src := make([]byte, 256*256*4)
		for a := 0; a < 256; a++ {
			for c := 0; c < 256; c++ {
				i := (a*256 + c) * 4
				src[i], src[i+1], src[i+2], src[i+3] = byte(c), byte(255-c), byte(c^0x55), byte(a)
			}
		}
		img, err := NewImage(f, internal, 256, 256, 1)
		if err != nil {
			t.Fatal(err)
		}
		ps := &PixelStore{Alignment: 4, Premultiply: true}
		if err := img.Upload(0, 0, 0, 256, 256, 1, RGBA, UNSIGNED_BYTE, src, ps); err != nil {
			t.Fatal(err)
		}
		var want [4]byte
		for a := 0; a < 256; a++ {
			for c := 0; c < 256; c++ {
				i := (a*256 + c) * 4
				v := sc.loadF(src[i : i+4])
				v[0], v[1], v[2] = v[0]*v[3], v[1]*v[3], v[2]*v[3]
				f.c.storeF(want[:], v)
				got := img.Data[i : i+4]
				if got[0] != want[0] || got[1] != want[1] || got[2] != want[2] || got[3] != want[3] {
					t.Fatalf("internal %#x c=%d a=%d: got %v want %v", internal, c, a, got, want)
				}
			}
		}
	}

	// 2. RGB/UNSIGNED_BYTE -> RGBA8 & SRGB8_ALPHA8 with FlipY, SkipPixels, RowLength, Alignment.
	rng := rand.New(rand.NewSource(7))
	for _, internal := range []uint32{RGBA8, SRGB8_ALPHA8} {
		f := Lookup(internal)
		for _, flip := range []bool{false, true} {
			for _, premul := range []bool{false, true} {
				ps := &PixelStore{Alignment: 4, RowLength: 9, SkipPixels: 2, SkipRows: 1, FlipY: flip, Premultiply: premul}
				l, err := ClientLayout(ps, 5, 4, 1, RGB, UNSIGNED_BYTE)
				if err != nil {
					t.Fatal(err)
				}
				src := make([]byte, l.Size)
				for i := range src {
					src[i] = byte(rng.Intn(256))
				}
				img, _ := NewImage(f, internal, 7, 6, 1)
				if err := img.Upload(1, 1, 0, 5, 4, 1, RGB, UNSIGNED_BYTE, src, ps); err != nil {
					t.Fatal(err)
				}
				for yy := 0; yy < 4; yy++ {
					sr := yy
					if flip {
						sr = 3 - yy
					}
					so := l.Skip + int64(sr)*l.RowStride
					for xx := 0; xx < 5; xx++ {
						sp := src[so+int64(xx*3) : so+int64(xx*3)+3]
						o := img.Offset(1+xx, 1+yy, 0)
						dp := img.Data[o : o+4]
						if dp[0] != sp[0] || dp[1] != sp[1] || dp[2] != sp[2] || dp[3] != 255 {
							t.Fatalf("RGB->%#x flip=%v (%d,%d): got %v want [%d %d %d 255]", internal, flip, xx, yy, dp, sp[0], sp[1], sp[2])
						}
					}
				}
			}
		}
	}
}

func BenchmarkUploadPremulRGBA8(b *testing.B) {
	f := Lookup(RGBA8)
	img, _ := NewImage(f, RGBA8, 512, 512, 1)
	src := make([]byte, 512*512*4)
	for i := range src {
		src[i] = byte(i*37 + 13)
	}
	ps := &PixelStore{Alignment: 4, Premultiply: true}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = img.Upload(0, 0, 0, 512, 512, 1, RGBA, UNSIGNED_BYTE, src, ps)
	}
}

func BenchmarkUploadRGBToRGBA8(b *testing.B) {
	f := Lookup(RGBA8)
	img, _ := NewImage(f, RGBA8, 512, 512, 1)
	src := make([]byte, 512*512*3)
	for i := range src {
		src[i] = byte(i*29 + 7)
	}
	ps := &PixelStore{Alignment: 1}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = img.Upload(0, 0, 0, 512, 512, 1, RGB, UNSIGNED_BYTE, src, ps)
	}
}
