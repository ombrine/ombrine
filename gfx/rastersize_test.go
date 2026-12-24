package gfx

import (
	"math"
	"testing"
)

func TestFitRaster(t *testing.T) {
	const side, area = MaxRasterSide, MaxRasterPixels
	for _, tc := range []struct {
		w, h   float64
		ww, wh int // want; 0,0 for not ok
	}{
		{100, 50, 100, 50},
		{0.3, 0.3, 1, 1},
		{99.2, 10.01, 100, 11},
		{4096, 4096, 4096, 4096},
		{4097, 4097, 4096, 4096},
		{20000, 10, 16384, 8},
		{10, 1e9, 1, 16384},
		{3.6e9, 3.6e9, 4096, 4096},
		{1e300, 1e300, 4096, 4096},
		{1e300, 1, 16384, 1},
		{math.MaxFloat64, math.MaxFloat64, 4096, 4096},
		{0, 10, 0, 0},
		{-5, 10, 0, 0},
		{math.NaN(), 10, 0, 0},
		{math.Inf(1), 10, 0, 0},
		{10, math.Inf(1), 0, 0},
	} {
		w, h, ok := FitRaster(tc.w, tc.h, side, area)
		if !ok {
			w, h = 0, 0
		}
		if w != tc.ww || h != tc.wh {
			t.Errorf("FitRaster(%g, %g) = %d×%d (ok %v), want %d×%d", tc.w, tc.h, w, h, ok, tc.ww, tc.wh)
		}
		if ok && !RasterFits(w, h, side, area) {
			t.Errorf("FitRaster(%g, %g) = %d×%d: beyond the limits", tc.w, tc.h, w, h)
		}
	}
	// any aspect ratio stays within the limits, rounding included
	for e := -12.0; e <= 12; e += 0.37 {
		w, h, ok := FitRaster(3e7*math.Pow(2, e), 3e7*math.Pow(2, -e), side, area)
		if !ok || !RasterFits(w, h, side, area) {
			t.Errorf("ratio 2^%g: %d×%d ok=%v", 2*e, w, h, ok)
		}
	}
	if _, _, ok := FitRaster(10, 10, 0, area); ok {
		t.Error("zero side limit accepted")
	}
}

func TestRasterFitsNoWrap(t *testing.T) {
	big := int(math.MaxInt64/2 + 1) // w*h wraps in int64
	if RasterFits(big, 4, math.MaxInt, MaxRasterPixels) || RasterFits(3600000000, 3600000000, math.MaxInt, MaxRasterPixels) {
		t.Error("wrapping product accepted")
	}
	if !RasterFits(4096, 4096, MaxRasterSide, MaxRasterPixels) || RasterFits(4097, 4096, MaxRasterSide, MaxRasterPixels) {
		t.Error("area limit")
	}
	if RasterFits(0, 5, MaxRasterSide, MaxRasterPixels) || RasterFits(-1, -1, MaxRasterSide, MaxRasterPixels) {
		t.Error("empty or negative size accepted")
	}
}

func TestRasterBytes(t *testing.T) {
	if n, ok := RasterBytes(16384, 16384); !ok || n != 1<<30 {
		t.Errorf("16384² = %d %v", n, ok)
	}
	if n, ok := RasterBytes(0, 7); !ok || n != 0 {
		t.Errorf("empty = %d %v", n, ok)
	}
	if _, ok := RasterBytes(math.MaxInt64/8, 3); ok {
		t.Error("overflow accepted")
	}
	if _, ok := RasterBytes(-1, 3); ok {
		t.Error("negative accepted")
	}
}
