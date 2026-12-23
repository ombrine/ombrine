package av1

import (
	"testing"

	. "browser/imagecodec/internal/avif/av1/spec"
)

func TestMvpredProjection(t *testing.T) {
	cases := []struct {
		mv       [2]int
		num, den int
		want     [2]int
	}{
		{[2]int{64, -64}, 1, 1, [2]int{64, -64}},
		{[2]int{64, -64}, 1, 2, [2]int{32, -32}},
		{[2]int{64, -64}, -2, 1, [2]int{-128, 128}},
		{[2]int{3, -3}, 1, 3, [2]int{1, -1}}, // 3*5461 = 16383 -> Round2Signed(.,14) = 1
		{[2]int{16000, -16000}, 31, 1, [2]int{(1 << 14) - 1, -(1 << 14) + 1}},
		{[2]int{100, 100}, 40, 1, [2]int{3100, 3100}}, // numerator clipped to 31
		{[2]int{100, 100}, 1, 40, [2]int{3, 3}},       // denominator clipped to 31: 100*528 = 52800 -> 3
	}
	for _, c := range cases {
		if got := getMvProjection(c.mv, c.num, c.den); got != c.want {
			t.Errorf("getMvProjection(%v,%d,%d) = %v, want %v", c.mv, c.num, c.den, got, c.want)
		}
	}
}

func TestMvpredProjectPos(t *testing.T) {
	// delta in 1/8 pel; one 8x8 unit is 64.
	if v, ok := mfProjectPos(10, 64, 1, 100, MAX_OFFSET_WIDTH); v != 11 || !ok {
		t.Errorf("got %d %v", v, ok)
	}
	if v, ok := mfProjectPos(10, -64, 1, 100, MAX_OFFSET_WIDTH); v != 9 || !ok {
		t.Errorf("got %d %v", v, ok)
	}
	if v, ok := mfProjectPos(10, -63, 1, 100, MAX_OFFSET_WIDTH); v != 10 || !ok {
		t.Errorf("rounding toward zero: got %d %v", v, ok)
	}
	if _, ok := mfProjectPos(0, -64, 1, 100, MAX_OFFSET_WIDTH); ok {
		t.Error("negative position must be invalid")
	}
	// Vertical: MAX_OFFSET_HEIGHT == 0 keeps the row inside its 8-row band.
	if _, ok := mfProjectPos(7, 64, 1, 100, MAX_OFFSET_HEIGHT); ok {
		t.Error("crossing the band must be invalid")
	}
	if v, ok := mfProjectPos(7, 64, -1, 100, MAX_OFFSET_HEIGHT); v != 6 || !ok {
		t.Errorf("dstSign -1: got %d %v", v, ok)
	}
	if _, ok := mfProjectPos(99, 64, 1, 100, MAX_OFFSET_WIDTH); ok {
		t.Error("past max8 must be invalid")
	}
}

func TestMvpredLowerPrecision(t *testing.T) {
	mv := [2]int{5, -5}
	lowerMvPrecFlags(&mv, true, false)
	if mv != [2]int{5, -5} {
		t.Errorf("hp: %v", mv)
	}
	mv = [2]int{5, -5}
	lowerMvPrecFlags(&mv, false, false)
	if mv != [2]int{4, -4} {
		t.Errorf("no hp: %v", mv)
	}
	mv = [2]int{5, -13}
	lowerMvPrecFlags(&mv, false, true)
	if mv != [2]int{8, -16} {
		t.Errorf("integer: %v", mv)
	}
	mv = [2]int{4, -4}
	lowerMvPrecFlags(&mv, false, true)
	if mv != [2]int{0, 0} {
		t.Errorf("integer small: %v", mv)
	}
}

func TestMvpredSortStable(t *testing.T) {
	var p mvPred
	w := []int{4, 8, 8, 2, 8}
	for i, v := range w {
		p.WeightStack[i] = v
		p.RefStackMv[i][0] = [2]int{i, 0}
	}
	p.sortStack(0, len(w))
	wantIdx := []int{1, 2, 4, 0, 3}
	for i, idx := range wantIdx {
		if p.RefStackMv[i][0][0] != idx || p.WeightStack[i] != w[idx] {
			t.Fatalf("position %d: got mv %v weight %d, want index %d", i, p.RefStackMv[i][0], p.WeightStack[i], idx)
		}
	}
}

func TestMvpredSetupGlobalMv(t *testing.T) {
	d := &decoder{seq: &sequenceHeader{}}
	d.tile.MiSize = BLOCK_16X16
	d.tile.MiRow, d.tile.MiCol = 4, 8
	d.tile.RefFrame = [2]int{LAST_FRAME, NONE}
	f := &d.fh
	for ref := LAST_FRAME; ref <= ALTREF_FRAME; ref++ {
		f.gm_params[ref] = [6]int{0, 0, 1 << WARPEDMODEL_PREC_BITS, 0, 0, 1 << WARPEDMODEL_PREC_BITS}
	}
	// TRANSLATION: gm >> 13.
	f.GmType[LAST_FRAME] = TRANSLATION
	f.gm_params[LAST_FRAME][0] = 3 << 13
	f.gm_params[LAST_FRAME][1] = -5 << 13
	f.allow_high_precision_mv = true
	if mv := d.setupGlobalMv(0); mv != [2]int{3, -5} {
		t.Errorf("translation hp: %v", mv)
	}
	f.allow_high_precision_mv = false
	if mv := d.setupGlobalMv(0); mv != [2]int{2, -4} {
		t.Errorf("translation lowp: %v", mv)
	}
	// ROTZOOM with pure scale: centre x = 8*4+8-1 = 39, y = 4*4+8-1 = 23.
	f.GmType[LAST_FRAME] = ROTZOOM
	f.gm_params[LAST_FRAME] = [6]int{0, 0, (1 << WARPEDMODEL_PREC_BITS) + (1 << 12), 0, 0, (1 << WARPEDMODEL_PREC_BITS) + (1 << 12)}
	f.allow_high_precision_mv = true
	// xc = 2^12*39, mv[1] = Round2Signed(xc, 13) = Round2(39*2^12, 13) = 20 (19.5 rounds up); yc -> 23/2 = 11.5 -> 12.
	if mv := d.setupGlobalMv(0); mv != [2]int{12, 20} {
		t.Errorf("rotzoom: %v", mv)
	}
	// Intra / identity references give zero.
	d.tile.RefFrame[0] = INTRA_FRAME
	if mv := d.setupGlobalMv(0); mv != [2]int{} {
		t.Errorf("intra: %v", mv)
	}
}
