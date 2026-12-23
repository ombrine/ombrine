package avif

import (
	"errors"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// TestImplicitAlphaGridLinear: a grid whose every tile has its own alpha
// item (libavif's implicit alpha grid) used to cost tiles x items x
// references in describe (2.7 s for 1024 tiles in DecodeConfig).
func TestImplicitAlphaGridLinear(t *testing.T) {
	withFake(t)
	const cols, rows = 32, 32
	tile := fakeFrame{w: 64, h: 64, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128}.payload()
	alphaURN := "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"
	items := []tItem{{id: 1, typ: "grid", data: gridData(rows, cols, cols*64, rows*64), idat: true,
		props: []tProp{opt(pIspe(cols*64, rows*64))}}}
	var tiles []int
	refs := []tRef{}
	for i := 0; i < cols*rows; i++ {
		items = append(items, tItem{id: 10 + i, typ: "av01", data: tile, hidden: true,
			props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, false, 1, 1, nil))}})
		tiles = append(tiles, 10+i)
	}
	refs = append(refs, tRef{"dimg", 1, tiles})
	for i := 0; i < cols*rows; i++ {
		items = append(items, tItem{id: 5000 + i, typ: "av01", data: tile, hidden: true,
			props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, false, 1, 1, nil)), opt(pAuxC(alphaURN))}})
		refs = append(refs, tRef{"auxl", 5000 + i, []int{10 + i}})
	}
	data := tFile{primary: 1, items: items, refs: refs, shareProps: true}.build()
	start := time.Now()
	cfg, err := DecodeConfig(data, common.Options{})
	d := time.Since(start)
	if err != nil || cfg.Width != cols*64 {
		t.Fatalf("DecodeConfig: %+v %v", cfg, err)
	}
	if cfg.ColorModel != color.NRGBAModel {
		t.Errorf("color model %v: the tiles' alpha items were not found", cfg.ColorModel)
	}
	if d > time.Second {
		t.Errorf("DecodeConfig of %d tiles with alpha items took %v", cols*rows, d)
	}
}

// TestEmptyReferenceBoxes: empty reference boxes count against the
// structural limits (they used to be free, and every alpha lookup scanned
// all of them: 16000 items x 1.28 M boxes took minutes).
func TestEmptyReferenceBoxes(t *testing.T) {
	withFake(t)
	pay := fakeFrame{w: 8, h: 8, depth: 8, subX: 1, subY: 1}.payload()
	var items []tItem
	for i := 1; i <= 16000; i++ {
		items = append(items, tItem{id: i, typ: "av01", data: pay,
			props: []tProp{opt(pIspe(8, 8)), ess(pAv1C(8, false, 1, 1, nil))}})
	}
	for _, c := range []struct {
		boxes int
		want  error
	}{{30000, nil}, {40000, common.ErrLimit}} {
		refs := make([]tRef, c.boxes)
		for i := range refs {
			refs[i] = tRef{"auxl", 65535, nil}
		}
		data := tFile{primary: 1, items: items, refs: refs, shareProps: true}.build()
		start := time.Now()
		_, err := DecodeConfig(data, common.Options{})
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%d empty reference boxes: DecodeConfig took %v", c.boxes, d)
		}
		if c.want == nil && err != nil || c.want != nil && !errors.Is(err, c.want) {
			t.Errorf("%d empty reference boxes: err %v, want %v", c.boxes, err, c.want)
		}
	}
}

// TestWorkingSetCountsPadding: the estimate covers what the AV1 decoder
// really allocates: 16-bit planes padded to whole superblocks plus a
// margin in both directions (a 1x32768 4:4:4 image holds ~56 MiB while it
// decodes, for 128 KiB of pixels), and the grid and alpha canvases.
func TestWorkingSetCountsPadding(t *testing.T) {
	lim := common.Options{Limits: common.Limits{MaxPixels: 24_000_000, MaxWidth: 32768, MaxHeight: 32768}}
	thin := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: make([]byte, 16),
		props: []tProp{opt(pIspe(1, 32768)), ess(pAv1C(12, false, 0, 0, nil))}}}}.build()
	ws, err := WorkingSet(thin, lim)
	if err != nil {
		t.Fatal(err)
	}
	if min := int64(3 * 2 * 288 * 32928); ws < min {
		t.Errorf("1x32768 4:4:4: working set %d, below the padded planes (%d)", ws, min)
	}
	small := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: make([]byte, 16),
		props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(8, false, 1, 1, nil))}}}}.build()
	if ws2, _ := WorkingSet(small, lim); ws2 >= ws || ws2 <= 0 {
		t.Errorf("64x64 working set %d (1x32768: %d)", ws2, ws)
	}
}

// TestAV1CCheckedBeforeDecoding: an av1C that contradicts the sequence
// header is refused before the frame is decoded (it used to cost the
// whole decode first).
func TestAV1CCheckedBeforeDecoding(t *testing.T) {
	obu, err := os.ReadFile(filepath.Join("..", "..", "testdata", "avif", "obu", "cosmos_160x96_444_10b.obu"))
	if err != nil {
		t.Skip(err)
	}
	si, err := av1.ParseSequenceHeader(obu)
	if err != nil || si.BitDepth != 10 {
		t.Fatalf("vector: %+v %v", si, err)
	}
	calls := 0
	old := decodeAV1
	decodeAV1 = func(data []byte, o av1.Options) (*av1.Frame, error) { calls++; return old(data, o) }
	t.Cleanup(func() { decodeAV1 = old })
	f := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: obu,
		props: []tProp{opt(pIspe(160, 96)), ess(pAv1C(8, false, 1, 1, nil))}}}}
	if _, err := Decode(f.build(), common.Options{}); !errors.Is(err, common.ErrFormat) || calls != 0 {
		t.Errorf("mismatching av1C: err %v after %d AV1 decodes, want a format error and none", err, calls)
	}
	f.items[0].props[1] = ess(pAv1C(10, false, 0, 0, nil))
	if _, err := Decode(f.build(), common.Options{}); err != nil || calls != 1 {
		t.Errorf("matching av1C: err %v after %d decodes", err, calls)
	}
}

// TestDecodeStops: Options.Stop ends a decode.
func TestDecodeStops(t *testing.T) {
	obu, err := os.ReadFile(filepath.Join("..", "..", "testdata", "avif", "obu", "cosmos_160x96_444_10b.obu"))
	if err != nil {
		t.Skip(err)
	}
	data := tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: obu,
		props: []tProp{opt(pIspe(160, 96)), ess(pAv1C(10, false, 0, 0, nil))}}}}.build()
	for _, after := range []int{0, 1, 2, 3} {
		n := 0
		stop := func() bool { n++; return n > after }
		if m, err := Decode(data, common.Options{Stop: stop}); m != nil || !errors.Is(err, common.ErrLimit) {
			t.Errorf("stop after %d polls: image %v, err %v", after, m != nil, err)
		}
	}
	if _, err := Decode(data, common.Options{Stop: func() bool { return false }}); err != nil {
		t.Errorf("never stopped: %v", err)
	}
}
