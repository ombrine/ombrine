package avif

import (
	"errors"
	"testing"

	"browser/imagecodec/internal/common"
)

// TestSecAVIFTileAlphaGridRejectsDuplicateAlpha verifies that an implicit
// per-tile alpha grid rejects reuse of the same alpha item across tiles.
func TestSecAVIFTileAlphaGridRejectsDuplicateAlpha(t *testing.T) {
	tile := fakeFrame{w: 64, h: 64, depth: 8, subX: 1, subY: 1, y: 128, u: 128, v: 128}.payload()
	alpha := fakeFrame{w: 64, h: 64, depth: 8, mono: true, subX: 1, subY: 1, y: 200}.payload()

	// Build an AVIF with a 2x1 color grid (items 2, 3) where BOTH tiles refer to
	// the same single alpha item (item 4) via auxl.
	gridPayload := []byte{0, 0, 0, 1, 0, 128, 0, 64} // v0, 8-bit dims: rows-1=0, cols-1=1, outW=128, outH=64
	ipco := mkbox("ipco",
		pIspe(128, 64),             // prop 1: grid size
		pIspe(64, 64),              // prop 2: tile size
		pAv1C(8, false, 1, 1, nil), // prop 3: color av1C
		pAv1C(8, true, 1, 1, nil),  // prop 4: alpha av1C
		pAuxC("urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"), // prop 5: alpha auxC
	)
	ipma := mkfull("ipma", 0, 0,
		be32(4), // 4 items
		be16(1), []byte{1, 1},
		be16(2), []byte{2, 2, 3},
		be16(3), []byte{2, 2, 3},
		be16(4), []byte{3, 2, 4, 5},
	)
	iinf := mkfull("iinf", 0, 0,
		be16(4),
		mkfull("infe", 2, 0, be16(1), be16(0), []byte("grid"), []byte{0}),
		mkfull("infe", 2, 0, be16(2), be16(0), []byte("av01"), []byte{0}),
		mkfull("infe", 2, 0, be16(3), be16(0), []byte("av01"), []byte{0}),
		mkfull("infe", 2, 0, be16(4), be16(0), []byte("av01"), []byte{0}),
	)
	iref := mkfull("iref", 0, 0,
		mkbox("dimg", be16(1), be16(2), be16(2), be16(3)),
		mkbox("auxl", be16(4), be16(2), be16(2), be16(3)),
	)
	mdatBody := cat(gridPayload, tile, tile, alpha)
	ftyp := mkbox("ftyp", []byte("avif"), be32(0), []byte("avif"), []byte("mif1"))
	// Build meta with iloc construction_method=1 (idat) for simplicity.
	off1 := 0
	off2 := len(gridPayload)
	off3 := off2 + len(tile)
	off4 := off3 + len(tile)
	iloc := mkfull("iloc", 1, 0,
		[]byte{0x44, 0x00}, // offset_size=4, length_size=4
		be16(4),
		be16(1), []byte{0, 1}, be16(0), be16(1), be32(off1), be32(len(gridPayload)),
		be16(2), []byte{0, 1}, be16(0), be16(1), be32(off2), be32(len(tile)),
		be16(3), []byte{0, 1}, be16(0), be16(1), be32(off3), be32(len(tile)),
		be16(4), []byte{0, 1}, be16(0), be16(1), be32(off4), be32(len(alpha)),
	)
	meta := mkfull("meta", 0, 0,
		mkfull("hdlr", 0, 0, be32(0), []byte("pict"), make([]byte, 12), []byte{0}),
		mkfull("pitm", 0, 0, be16(1)),
		iinf, iref, mkbox("iprp", ipco, ipma), iloc, mkbox("idat", mdatBody),
	)
	data := cat(ftyp, meta)

	f, err := parseFile(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	o := common.Options{}.Norm()
	d := &decoder{f: f, o: o, l: o.Limits}
	g, err := d.parseGrid(f.meta.byID[1])
	if err != nil {
		t.Fatalf("parseGrid: %v", err)
	}
	if ag := d.tileAlphaGrid(g); ag != nil {
		t.Fatalf("tileAlphaGrid accepted duplicate alpha item across %d tiles", len(ag.tiles))
	}
}

// TestSecAVIFPixBudgetChargesSlackSize verifies that decodeFrame charges the
// frameSlack-expanded (or actual decoded) frame pixels against pixBudget so
// 64x64 tiles carrying 128x128 AV1 frames cannot exceed the budget by 4x.
func TestSecAVIFPixBudgetChargesSlackSize(t *testing.T) {
	// 128x128 frame inside a tile whose declared ispe is 64x64 (within frameSlack=64).
	bigTile := fakeFrame{w: 128, h: 128, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128}.payload()
	withFake(t)
	o := common.Options{Limits: common.Limits{MaxPixels: 64 * 64 * 4}}.Norm()
	d := &decoder{
		o:          o,
		l:          o.Limits,
		pixBudget:  8192, // enough for 64x64 (4096), NOT enough for 128x128 (16384)
		copyBudget: 1 << 20,
	}
	cfg := &av1Config{profile: 0, subX: 1, subY: 1}
	_, err := d.decodeFrame(bigTile, cfg, 64, 64)
	if !errors.Is(err, common.ErrLimit) {
		t.Fatalf("decodeFrame decoded 128x128 (16384 px) under pixBudget=8192: got err=%v, want ErrLimit", err)
	}
}
