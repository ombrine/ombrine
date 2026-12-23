package ipred

import (
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

// newPlane returns a stride x rows plane filled with v.
func newPlane(stride, rows int, v uint16) []uint16 {
	p := make([]uint16, stride*rows)
	for i := range p {
		p[i] = v
	}
	return p
}

// block returns the h x w block at (x,y).
func block(buf []uint16, stride, x, y, w, h int) [][]int {
	out := make([][]int, h)
	for i := range out {
		out[i] = make([]int, w)
		for j := range out[i] {
			out[i][j] = int(buf[(y+i)*stride+x+j])
		}
	}
	return out
}

func checkBlock(t *testing.T, name string, got [][]int, want [][]int) {
	t.Helper()
	for i := range want {
		for j := range want[i] {
			if got[i][j] != want[i][j] {
				t.Fatalf("%s: got\n%v\nwant\n%v", name, got, want)
			}
		}
	}
}

// setup4x4 builds a 16x16 plane with a 4x4 block at (4,4) whose above row
// (y=3, x=3..11) and left column (x=3, y=4..11) are given; above[0] is the
// top-left corner sample.
func setup4x4(above []uint16, left []uint16) []uint16 {
	const stride = 16
	buf := newPlane(stride, 16, 0)
	for i, v := range above {
		buf[3*stride+3+i] = v
	}
	for i, v := range left {
		buf[(4+i)*stride+3] = v
	}
	return buf
}

func TestDCHandComputed(t *testing.T) {
	const stride = 16
	var p Predictor
	// 4 wide, 8 high: above = 10s, left = 40s.
	buf := newPlane(stride, 16, 0)
	for i := 0; i < 9; i++ {
		buf[3*stride+3+i] = 10
	}
	for i := 0; i < 8; i++ {
		buf[(4+i)*stride+3] = 40
	}
	prm := Params{X: 4, Y: 4, HaveLeft: true, HaveAbove: true, Mode: DC_PRED, Log2W: 2, Log2H: 3,
		MaxX: 15, MaxY: 15, BitDepth: 8}
	p.Predict(buf, stride, &prm)
	// (4*10 + 8*40 + 6) / 12 = 366 / 12 = 30.
	if got := buf[5*stride+5]; got != 30 {
		t.Errorf("DC both: got %d want 30", got)
	}
	prm.HaveAbove = false // left only: (8*40 + 4) >> 3 = 40
	p.Predict(buf, stride, &prm)
	if got := buf[11*stride+7]; got != 40 {
		t.Errorf("DC left: got %d want 40", got)
	}
	prm.HaveAbove, prm.HaveLeft = true, false // above only: 10
	p.Predict(buf, stride, &prm)
	if got := buf[4*stride+4]; got != 10 {
		t.Errorf("DC above: got %d want 10", got)
	}
	prm.HaveAbove = false // neither: 1 << (BitDepth-1)
	prm.BitDepth = 10
	p.Predict(buf, stride, &prm)
	if got := buf[4*stride+4]; got != 512 {
		t.Errorf("DC none: got %d want 512", got)
	}
}

func TestVHPaethHandComputed(t *testing.T) {
	const stride = 16
	var p Predictor
	above := []uint16{50, 1, 2, 3, 4, 5, 6, 7, 8}
	left := []uint16{100, 101, 102, 103}
	prm := Params{X: 4, Y: 4, HaveLeft: true, HaveAbove: true, Log2W: 2, Log2H: 2,
		MaxX: 15, MaxY: 15, BitDepth: 8}

	buf := setup4x4(above, left)
	prm.Mode = V_PRED
	p.Predict(buf, stride, &prm)
	checkBlock(t, "V", block(buf, stride, 4, 4, 4, 4), [][]int{{1, 2, 3, 4}, {1, 2, 3, 4}, {1, 2, 3, 4}, {1, 2, 3, 4}})

	buf = setup4x4(above, left)
	prm.Mode = H_PRED
	p.Predict(buf, stride, &prm)
	checkBlock(t, "H", block(buf, stride, 4, 4, 4, 4),
		[][]int{{100, 100, 100, 100}, {101, 101, 101, 101}, {102, 102, 102, 102}, {103, 103, 103, 103}})

	// Paeth: base = A + L - 50; with A small and L large, base is about
	// L - 49, closest to the corner (50) or left depending on the row.
	buf = setup4x4(above, left)
	prm.Mode = PAETH_PRED
	p.Predict(buf, stride, &prm)
	// Row 0, col 0: A=1, L=100, TL=50: base=51, pLeft=49, pTop=50, pTL=1 -> TL.
	checkBlock(t, "Paeth", block(buf, stride, 4, 4, 4, 4), [][]int{{50, 50, 50, 50}, {50, 50, 50, 50}, {50, 50, 50, 50}, {50, 50, 50, 50}})
	// Left above edge: above = 100s, left = 10s, TL = 10 -> base = 100: top.
	buf = setup4x4([]uint16{10, 100, 100, 100, 100}, []uint16{10, 10, 10, 10})
	p.Predict(buf, stride, &prm)
	checkBlock(t, "Paeth top", block(buf, stride, 4, 4, 4, 4),
		[][]int{{100, 100, 100, 100}, {100, 100, 100, 100}, {100, 100, 100, 100}, {100, 100, 100, 100}})
}

func TestSmoothHandComputed(t *testing.T) {
	const stride = 16
	var p Predictor
	prm := Params{X: 4, Y: 4, HaveLeft: true, HaveAbove: true, Log2W: 2, Log2H: 2,
		MaxX: 15, MaxY: 15, BitDepth: 8}
	// SMOOTH_V with above = 100, bottom-left = 0: Round2(w[i]*100, 8) for
	// weights 255, 149, 85, 64 -> 100, 58, 33, 25.
	buf := setup4x4([]uint16{0, 100, 100, 100, 100}, []uint16{0, 0, 0, 0})
	prm.Mode = SMOOTH_V_PRED
	p.Predict(buf, stride, &prm)
	checkBlock(t, "SmoothV", block(buf, stride, 4, 4, 4, 4),
		[][]int{{100, 100, 100, 100}, {58, 58, 58, 58}, {33, 33, 33, 33}, {25, 25, 25, 25}})
	// SMOOTH_H with left = 100, top-right (AboveRow[w-1]) = 0: columns.
	buf = setup4x4([]uint16{0, 0, 0, 0, 0}, []uint16{100, 100, 100, 100})
	prm.Mode = SMOOTH_H_PRED
	p.Predict(buf, stride, &prm)
	checkBlock(t, "SmoothH", block(buf, stride, 4, 4, 4, 4),
		[][]int{{100, 58, 33, 25}, {100, 58, 33, 25}, {100, 58, 33, 25}, {100, 58, 33, 25}})
	// SMOOTH with above = 100 (so AboveRow[w-1] = 100), left = 0: row i
	// col j = Round2(w[i]*100 + (256-w[j])*100, 9).
	buf = setup4x4([]uint16{0, 100, 100, 100, 100}, []uint16{0, 0, 0, 0})
	prm.Mode = SMOOTH_PRED
	p.Predict(buf, stride, &prm)
	ws := []int{255, 149, 85, 64}
	want := make([][]int, 4)
	for i := range want {
		want[i] = make([]int, 4)
		for j := range want[i] {
			want[i][j] = (ws[i]*100 + (256-ws[j])*100 + 256) >> 9
		}
	}
	checkBlock(t, "Smooth", block(buf, stride, 4, 4, 4, 4), want)
	if want[0][0] != 50 || want[0][3] != 87 || want[3][3] != 50 {
		t.Fatalf("hand values changed: %v", want)
	}
}

func TestDirectionalHandComputed(t *testing.T) {
	const stride = 16
	var p Predictor
	// D45 (pAngle 45, dx = 64): pred[i][j] = AboveRow[min(i+j+1, 7)].
	above := []uint16{0, 10, 20, 30, 40, 50, 60, 70, 80}
	buf := setup4x4(above, []uint16{0, 0, 0, 0})
	prm := Params{X: 4, Y: 4, HaveLeft: true, HaveAbove: true, HaveAboveRight: true, Mode: D45_PRED,
		Log2W: 2, Log2H: 2, MaxX: 15, MaxY: 15, BitDepth: 8}
	p.Predict(buf, stride, &prm)
	checkBlock(t, "D45", block(buf, stride, 4, 4, 4, 4),
		[][]int{{20, 30, 40, 50}, {30, 40, 50, 60}, {40, 50, 60, 70}, {50, 60, 70, 80}})
	// Without the above-right neighbours the row is clamped at x+w-1.
	buf = setup4x4(above, []uint16{0, 0, 0, 0})
	prm.HaveAboveRight = false
	p.Predict(buf, stride, &prm)
	checkBlock(t, "D45 no above-right", block(buf, stride, 4, 4, 4, 4),
		[][]int{{20, 30, 40, 40}, {30, 40, 40, 40}, {40, 40, 40, 40}, {40, 40, 40, 40}})
	// maxX clamps the same way: the frame ends at x = 5.
	buf = setup4x4(above, []uint16{0, 0, 0, 0})
	prm.HaveAboveRight = true
	prm.MaxX = 5
	p.Predict(buf, stride, &prm)
	checkBlock(t, "D45 maxX", block(buf, stride, 4, 4, 4, 4),
		[][]int{{20, 20, 20, 20}, {20, 20, 20, 20}, {20, 20, 20, 20}, {20, 20, 20, 20}})
}

func TestFilterIntraConstant(t *testing.T) {
	// Each row of Intra_Filter_Taps sums to 16, so constant neighbours give
	// a constant prediction for every mode and size.
	const stride = 80
	var p Predictor
	for mode := 0; mode < INTRA_FILTER_MODES; mode++ {
		for l2w := 2; l2w <= 5; l2w++ {
			for l2h := 2; l2h <= 5; l2h++ {
				buf := newPlane(stride, 80, 77)
				prm := Params{X: 8, Y: 8, HaveLeft: true, HaveAbove: true, Mode: DC_PRED, Log2W: l2w, Log2H: l2h,
					MaxX: 79, MaxY: 79, BitDepth: 8, UseFilterIntra: true, FilterIntraMode: mode}
				// Clear the block so stale values cannot hide a miss.
				for i := 0; i < 1<<l2h; i++ {
					for j := 0; j < 1<<l2w; j++ {
						buf[(8+i)*stride+8+j] = 0
					}
				}
				p.Predict(buf, stride, &prm)
				for i := 0; i < 1<<l2h; i++ {
					for j := 0; j < 1<<l2w; j++ {
						if v := buf[(8+i)*stride+8+j]; v != 77 {
							t.Fatalf("mode %d %dx%d at %d,%d: %d", mode, 1<<l2w, 1<<l2h, j, i, v)
						}
					}
				}
			}
		}
	}
}

func TestCfLHandComputed(t *testing.T) {
	// 4:4:4, 4x4: luma columns 0-1 are 0 and columns 2-3 are 8, so L is 0
	// or 64 and lumaAvg is 32; alpha 4 gives Round2Signed(4*(-+32), 6) = -+2.
	const stride = 8
	luma := newPlane(stride, 8, 0)
	chroma := newPlane(stride, 8, 100)
	for i := 0; i < 4; i++ {
		luma[i*stride+2], luma[i*stride+3] = 8, 8
	}
	PredictCfL(chroma, stride, luma, stride, 0, 0, TX_4X4, 0, 0, 8, 8, 4, 8)
	checkBlock(t, "CfL", block(chroma, stride, 0, 0, 4, 4),
		[][]int{{98, 98, 102, 102}, {98, 98, 102, 102}, {98, 98, 102, 102}, {98, 98, 102, 102}})
	// MaxLumaW = 2 replicates luma column 1 (value 0) to the right: flat.
	chroma = newPlane(stride, 8, 100)
	PredictCfL(chroma, stride, luma, stride, 0, 0, TX_4X4, 0, 0, 2, 8, 4, 8)
	checkBlock(t, "CfL padded", block(chroma, stride, 0, 0, 4, 4),
		[][]int{{100, 100, 100, 100}, {100, 100, 100, 100}, {100, 100, 100, 100}, {100, 100, 100, 100}})
	// Clipping at the bit depth range.
	chroma = newPlane(stride, 8, 254)
	PredictCfL(chroma, stride, luma, stride, 0, 0, TX_4X4, 0, 0, 8, 8, 16, 8)
	if v := chroma[3]; v != 255 {
		t.Fatalf("CfL clip: got %d want 255", v)
	}
}

// TestAgainstReference compares Predict with the literal spec transcription
// on random inputs, including every log2W/log2H combination (also those that
// are not transform sizes), every bit depth and random frame clamping, and
// checks that nothing outside the predicted block is written.
func TestAgainstReference(t *testing.T) {
	const stride, rows = 176, 176
	r := splitmix{12345}
	var p Predictor
	got := make([]uint16, stride*rows)
	want := make([]uint16, stride*rows)
	n := 10000
	if testing.Short() {
		n = 1000
	}
	for it := 0; it < n; it++ {
		bd := []int{8, 10, 12}[r.n(3)]
		maxV := 1<<bd - 1
		l2w, l2h := 2+r.n(5), 2+r.n(5)
		w, h := 1<<l2w, 1<<l2h
		x, y := 1+r.n(40), 1+r.n(40)
		prm := Params{
			Plane: r.n(3), X: x, Y: y,
			HaveLeft: r.n(2) == 1, HaveAbove: r.n(2) == 1, HaveAboveRight: r.n(2) == 1, HaveBelowLeft: r.n(2) == 1,
			Mode: r.n(13), Log2W: l2w, Log2H: l2h,
			MaxX: x + r.n(2*w+4), MaxY: y + r.n(2*h+4), BitDepth: bd,
			UseFilterIntra: r.n(4) == 0, FilterIntraMode: r.n(5), AngleDelta: r.n(7) - 3,
			EnableIntraEdgeFilter: r.n(3) != 0, FilterType: r.n(2),
		}
		// Fill the neighbourhood the prediction may read (and the block).
		dist, base := r.n(3), r.n(maxV+1)
		for yy := y - 1; yy < y+2*h; yy++ {
			for xx := x - 1; xx < x+2*w; xx++ {
				got[yy*stride+xx] = r.sample(dist, base, maxV)
			}
		}
		copy(want, got)
		p.Predict(got, stride, &prm)
		refPredict(want, stride, &prm)
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("case %d %+v: sample (%d,%d) got %d want %d", it, prm, i%stride, i/stride, got[i], want[i])
			}
		}
	}
}

func TestCfLAgainstReference(t *testing.T) {
	const stride, lstride = 200, 400
	r := splitmix{999}
	luma := make([]uint16, lstride*lstride)
	got := make([]uint16, stride*stride)
	want := make([]uint16, stride*stride)
	for it := 0; it < 5000; it++ {
		bd := []int{8, 10, 12}[r.n(3)]
		maxV := 1<<bd - 1
		tx := r.n(TX_SIZES_ALL)
		subX, subY := r.n(2), r.n(2)
		w, h := Tx_Width[tx], Tx_Height[tx]
		x, y := r.n(100), r.n(100)
		maxLumaW := (x << subX) + (1 << subX) + r.n((w<<subX)+8)
		maxLumaH := (y << subY) + (1 << subY) + r.n((h<<subY)+8)
		alpha := r.n(33) - 16
		for yy := y << subY; yy < maxLumaH; yy++ {
			for xx := x << subX; xx < maxLumaW; xx++ {
				luma[yy*lstride+xx] = uint16(r.n(maxV + 1))
			}
		}
		for yy := y; yy < y+h; yy++ {
			for xx := x; xx < x+w; xx++ {
				got[yy*stride+xx] = uint16(r.n(maxV + 1))
			}
		}
		copy(want, got)
		PredictCfL(got, stride, luma, lstride, x, y, tx, subX, subY, maxLumaW, maxLumaH, alpha, bd)
		refCfL(want, stride, luma, lstride, x, y, tx, subX, subY, maxLumaW, maxLumaH, alpha, bd)
		for i := range got {
			if got[i] != want[i] {
				t.Fatalf("case %d tx %d sub %d,%d: sample %d got %d want %d", it, tx, subX, subY, i, got[i], want[i])
			}
		}
	}
}

// TestDirectionalAllCombinations runs every directional mode, angle delta,
// size (including non-transform sizes), edge filter setting and availability
// once. The edge array indices depend only on these parameters, so this
// proves that no valid parameter combination can index out of range.
func TestDirectionalAllCombinations(t *testing.T) {
	const stride = 200
	buf := newPlane(stride, 200, 4095)
	var p Predictor
	for mode := V_PRED; mode <= D67_PRED; mode++ {
		for d := -3; d <= 3; d++ {
			for l2w := 2; l2w <= 6; l2w++ {
				for l2h := 2; l2h <= 6; l2h++ {
					for flags := 0; flags < 64; flags++ {
						prm := Params{X: 64, Y: 64, Mode: mode, AngleDelta: d, Log2W: l2w, Log2H: l2h,
							HaveLeft: flags&1 != 0, HaveAbove: flags&2 != 0, HaveAboveRight: flags&4 != 0,
							HaveBelowLeft: flags&8 != 0, EnableIntraEdgeFilter: flags&16 != 0,
							FilterType: flags >> 5, MaxX: 199, MaxY: 199, BitDepth: 12}
						p.Predict(buf, stride, &prm)
					}
				}
			}
		}
	}
}

// TestDirectionalIndexRanges checks arithmetically that, for every valid
// angle, size and upsampling choice, zones 2 and 3 only read edge elements
// the spec defines: -(1 << upsample) .. numPx-1 (2*numPx-2 when upsampled).
func TestDirectionalIndexRanges(t *testing.T) {
	for mode := V_PRED; mode <= D67_PRED; mode++ {
		for d := -3; d <= 3; d++ {
			pAngle := Mode_To_Angle[mode] + d*ANGLE_STEP
			for l2w := 2; l2w <= 6; l2w++ {
				for l2h := 2; l2h <= 6; l2h++ {
					w, h := 1<<l2w, 1<<l2h
					for up := 0; up < 2; up++ {
						if pAngle > 90 && pAngle < 180 {
							dx, dy := Dr_Intra_Derivative[180-pAngle], Dr_Intra_Derivative[pAngle-90]
							lastL := h - 1 // valid LeftCol elements: -1..h-1, or -2..2h-2
							lastA := w - 1
							if up == 1 {
								lastL, lastA = 2*h-2, 2*w-2
							}
							for i := 0; i < h; i++ {
								for j := 0; j < w; j++ {
									idx := (j << 6) - (i+1)*dx
									base := idx >> (6 - up)
									if base >= -(1 << up) {
										if base+1 > lastA {
											t.Fatalf("zone2 above %d %dx%d up %d: base %d", pAngle, w, h, up, base)
										}
										continue
									}
									idx = (i << 6) - (j+1)*dy
									base = idx >> (6 - up)
									if base < -(1<<up) || base+1 > lastL {
										t.Fatalf("zone2 left %d %dx%d up %d: base %d", pAngle, w, h, up, base)
									}
								}
							}
						}
						if pAngle > 180 {
							dy := Dr_Intra_Derivative[270-pAngle]
							last := w + h - 1
							if up == 1 {
								last = 2*(w+h) - 2
							}
							idx := w * dy
							if base := (idx >> (6 - up)) + ((h - 1) << up); base+1 > last {
								t.Fatalf("zone3 %d %dx%d up %d: base %d", pAngle, w, h, up, base)
							}
						}
					}
				}
			}
		}
	}
}

// TestGarbageParams feeds random, mostly invalid parameters and buffer sizes:
// nothing may panic.
func TestGarbageParams(t *testing.T) {
	r := splitmix{7}
	var p Predictor
	pick := func() int {
		switch r.n(4) {
		case 0:
			return r.n(10) - 3
		case 1:
			return r.n(300) - 20
		case 2:
			return int(int32(r.next()))
		default:
			return r.n(70)
		}
	}
	for it := 0; it < 200000; it++ {
		buf := make([]uint16, r.n(5000))
		stride := pick()
		prm := Params{
			Plane: pick(), X: pick(), Y: pick(),
			HaveLeft: r.n(2) == 1, HaveAbove: r.n(2) == 1, HaveAboveRight: r.n(2) == 1, HaveBelowLeft: r.n(2) == 1,
			Mode: pick(), Log2W: pick(), Log2H: pick(), MaxX: pick(), MaxY: pick(), BitDepth: pick(),
			UseFilterIntra: r.n(2) == 1, FilterIntraMode: pick(), AngleDelta: pick(),
			EnableIntraEdgeFilter: r.n(2) == 1, FilterType: pick(),
		}
		if r.n(2) == 0 {
			prm.BitDepth = 8
			prm.Log2W, prm.Log2H = 2+r.n(5), 2+r.n(5)
			prm.Mode = r.n(13)
			prm.AngleDelta = r.n(7) - 3
		}
		p.Predict(buf, stride, &prm)
		luma := make([]uint16, r.n(5000))
		PredictCfL(buf, pick(), luma, pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick(), pick())
		if r.n(2) == 0 {
			PredictCfL(buf, 64, luma, 64, r.n(10), r.n(10), r.n(TX_SIZES_ALL), r.n(2), r.n(2), pick(), pick(), pick(), 8)
		}
	}
	p.Predict(nil, 16, nil)
}

func benchPredict(b *testing.B, mode, l2w, l2h int, filterIntra bool, delta int) {
	const stride = 256
	buf := make([]uint16, stride*256)
	r := splitmix{1}
	for i := range buf {
		buf[i] = uint16(r.n(256))
	}
	var p Predictor
	prm := Params{X: 64, Y: 64, HaveLeft: true, HaveAbove: true, HaveAboveRight: true, HaveBelowLeft: true,
		Mode: mode, Log2W: l2w, Log2H: l2h, MaxX: 255, MaxY: 255, BitDepth: 8,
		UseFilterIntra: filterIntra, AngleDelta: delta, EnableIntraEdgeFilter: true}
	b.SetBytes(int64(2 << (l2w + l2h)))
	for i := 0; i < b.N; i++ {
		p.Predict(buf, stride, &prm)
	}
}

func BenchmarkDC8x8(b *testing.B)       { benchPredict(b, DC_PRED, 3, 3, false, 0) }
func BenchmarkDC32x32(b *testing.B)     { benchPredict(b, DC_PRED, 5, 5, false, 0) }
func BenchmarkV16x16(b *testing.B)      { benchPredict(b, V_PRED, 4, 4, false, 0) }
func BenchmarkH16x16(b *testing.B)      { benchPredict(b, H_PRED, 4, 4, false, 0) }
func BenchmarkPaeth16x16(b *testing.B)  { benchPredict(b, PAETH_PRED, 4, 4, false, 0) }
func BenchmarkSmooth16x16(b *testing.B) { benchPredict(b, SMOOTH_PRED, 4, 4, false, 0) }
func BenchmarkSmoothV16(b *testing.B)   { benchPredict(b, SMOOTH_V_PRED, 4, 4, false, 0) }
func BenchmarkSmoothH16(b *testing.B)   { benchPredict(b, SMOOTH_H_PRED, 4, 4, false, 0) }
func BenchmarkZ1_16x16(b *testing.B)    { benchPredict(b, D67_PRED, 4, 4, false, 1) }
func BenchmarkZ2_16x16(b *testing.B)    { benchPredict(b, D135_PRED, 4, 4, false, 0) }
func BenchmarkZ3_16x16(b *testing.B)    { benchPredict(b, D203_PRED, 4, 4, false, 0) }
func BenchmarkZ2_4x4(b *testing.B)      { benchPredict(b, D113_PRED, 2, 2, false, 1) }
func BenchmarkFilter16x16(b *testing.B) { benchPredict(b, DC_PRED, 4, 4, true, 0) }
func BenchmarkDC4x4(b *testing.B)       { benchPredict(b, DC_PRED, 2, 2, false, 0) }

func BenchmarkCfL420_16x16(b *testing.B) {
	const stride = 256
	luma := make([]uint16, stride*256)
	chroma := make([]uint16, stride*256)
	r := splitmix{2}
	for i := range luma {
		luma[i] = uint16(r.n(256))
	}
	b.SetBytes(2 * 256)
	for i := 0; i < b.N; i++ {
		PredictCfL(chroma, stride, luma, stride, 32, 32, TX_16X16, 1, 1, 255, 255, 5, 8)
	}
}
