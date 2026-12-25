// Package avif decodes AVIF images (AV1 Image File Format v1.1): the
// HEIF/ISOBMFF container (ISO/IEC 23008-12), its item graph (grids,
// alpha auxiliary images, premultiplication), transformative properties
// (clap, irot, imir) and the YUV to RGB conversion. The AV1 bitstream of
// each image item is decoded by package av1.
//
// Animated AVIF files are decoded as stills. The source is chosen as
// libavif (and so Chromium) chooses it: the image sequence track when the
// major brand is 'avis', the primary item when it is 'avif', otherwise the
// track if there is one. The first frame of the color track is decoded,
// with the first frame of its alpha auxiliary track if any. When the
// preferred source is missing the other one is used.
//
// The container parser works on untrusted input: boxes are bounded by
// their parents and nesting depth, counts by the bytes present, image and
// grid sizes are checked against the limits before any pixel buffer is
// allocated, and the total pixels decoded over all tiles and the alpha
// plane are charged against a budget derived from Limits.MaxPixels.
package avif

import (
	"errors"
	"image"
	"image/color"

	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// decodeAV1 decodes one AV1 image item payload; tests substitute it.
var decodeAV1 = av1.Decode

// applyClap selects whether the clean aperture ('clap') crops the image.
// HEIF/MIAF say it should, but Chromium ignores clap (its libavif-based
// decoder shows the uncropped image, checked against Chromium 156 with the
// mk_clap_* vectors), so for compatibility it is off. The crop code is
// kept and tested for when browsers start honouring it.
var applyClap = false

// gridInfo describes an ImageGrid derived image item ('grid').
type gridInfo struct {
	rows, cols   int
	outW, outH   int
	tileW, tileH int
	tiles        []*item
}

// imageDesc describes the image to decode, as far as the container tells
// without decoding pixels.
type imageDesc struct {
	color *item // primary item (nil for the track fallback)
	w, h  int   // reconstructed size before transforms
	grid  *gridInfo
	track *trackInfo
	// alphaTrack is the alpha auxiliary track of track, or nil.
	alphaTrack *trackInfo

	alpha *item // alpha auxiliary image item, or nil
	// alphaItemGrid is the grid of alpha when that item is a grid.
	alphaItemGrid *gridInfo
	// alphaGrid is set instead of alpha when a color grid has no alpha
	// item of its own but every tile has one: the alpha tiles then form
	// a grid with the color grid's layout (as libavif does).
	alphaGrid   *gridInfo
	alphaPremul bool // color is premultiplied by alpha ('prem')
	colr        colorInfo
	av1         av1Config // of the color item (first tile for grids)

	clap       bool
	cx, cy     int // clean aperture rectangle
	cw, ch     int
	angle      int // irot quarter turns anticlockwise
	mirror     bool
	mirrorAxis int
}

// finalSize returns the displayed size after clap and irot.
func (d *imageDesc) finalSize() (int, int) {
	w, h := d.w, d.h
	if d.clap {
		w, h = d.cw, d.ch
	}
	if d.angle&1 == 1 {
		w, h = h, w
	}
	return w, h
}

type decoder struct {
	f *file
	o common.Options
	l common.Limits
	// pixBudget is the number of pixels the AV1 decodes (all tiles, alpha
	// included) may still produce.
	pixBudget int64
	// copyBudget bounds bytes copied to concatenate multi-extent items.
	copyBudget int64
}

func newDecoder(data []byte, o common.Options) (*decoder, error) {
	o = o.Norm()
	f, err := parseFile(data)
	if err != nil {
		return nil, err
	}
	d := &decoder{f: f, o: o, l: o.Limits}
	// Color and alpha grids may each overhang the output by almost a
	// tile per row and column (up to ~4x the output for 2x2 grids of
	// 64x64 tiles), hence the factor.
	d.pixBudget = 8 * o.Limits.MaxPixels
	d.copyBudget = 4*int64(len(data)) + 1<<20
	return d, nil
}

// checkItem rejects items the decoder cannot represent faithfully.
func (d *decoder) checkItem(itm *item) error {
	if itm.protected {
		return common.Errorf(common.ErrUnsupported, "avif: item %d is protected", itm.id)
	}
	m := d.f.meta
	for _, a := range itm.props {
		p := &m.props[a.idx]
		if a.essential && !knownProperty(p.typ) {
			return common.Errorf(common.ErrUnsupported, "avif: item %d has unsupported essential property %q", itm.id, p.typ)
		}
		if p.bad {
			return common.Errorf(common.ErrFormat, "avif: item %d has a malformed %q property", itm.id, p.typ)
		}
		// Essential flags the specifications mandate (AVIF 2.3.2.1.1 and
		// 2.3.2.3.2, HEIF 6.5.11.1, MIAF 7.3.9), enforced as libavif (and
		// so Chromium) does.
		switch p.typ {
		case "clap", "irot", "imir", "lsel", "a1op":
			if !a.essential {
				return common.Errorf(common.ErrFormat, "avif: item %d has a non-essential %q property", itm.id, p.typ)
			}
		case "a1lx":
			if a.essential {
				return common.Errorf(common.ErrFormat, "avif: item %d has an essential a1lx property", itm.id)
			}
		}
	}
	if p := m.prop(itm, "lsel"); p != nil && p.layerID != 0xffff && p.layerID != 0 {
		// Only the first layer of a layered image can be decoded.
		return common.Errorf(common.ErrUnsupported, "avif: item %d selects layer %d", itm.id, p.layerID)
	}
	return nil
}

func (d *decoder) ispe(itm *item) (int, int, bool) {
	p := d.f.meta.prop(itm, "ispe")
	if p == nil || p.width == 0 || p.height == 0 || p.width > 1<<30 || p.height > 1<<30 {
		return 0, 0, false
	}
	return int(p.width), int(p.height), true
}

// describe resolves the primary image (or the first track frame) and its
// properties.
func (d *decoder) describe() (*imageDesc, error) {
	f := d.f
	m := f.meta
	hasPrimary := m != nil && m.hasPrimary
	if f.major == "avis" && f.moov == nil && f.truncated {
		// The track that would be decoded may be in the missing data
		// (Chromium waits for it too).
		return nil, common.Errorf(common.ErrTruncated, "avif: no moov box before end of data")
	}
	if f.moov != nil && (f.major != "avif" || !hasPrimary) {
		desc, err := d.describeTrack()
		// Without a usable track, fall back to the primary item.
		if err == nil || !hasPrimary {
			return desc, err
		}
	}
	if !hasPrimary {
		if f.truncated {
			return nil, common.Errorf(common.ErrTruncated, "avif: no meta box before end of data")
		}
		if m == nil {
			return nil, common.Errorf(common.ErrFormat, "avif: no meta box")
		}
		return nil, common.Errorf(common.ErrFormat, "avif: no primary item")
	}
	itm := m.byID[m.primary]
	if itm == nil {
		return nil, common.Errorf(common.ErrFormat, "avif: primary item %d not found", m.primary)
	}
	if err := d.checkItem(itm); err != nil {
		return nil, err
	}
	desc := &imageDesc{color: itm}
	switch itm.typ {
	case "av01":
		w, h, ok := d.ispe(itm)
		if !ok {
			return nil, common.Errorf(common.ErrFormat, "avif: primary item has no valid ispe")
		}
		desc.w, desc.h = w, h
		c := m.prop(itm, "av1C")
		if c == nil {
			return nil, common.Errorf(common.ErrFormat, "avif: primary item has no av1C")
		}
		desc.av1 = c.av1
	case "grid":
		g, err := d.parseGrid(itm)
		if err != nil {
			return nil, err
		}
		desc.grid = g
		desc.w, desc.h = g.outW, g.outH
		desc.av1 = m.prop(g.tiles[0], "av1C").av1
	default:
		return nil, common.Errorf(common.ErrUnsupported, "avif: primary item type %q", itm.typ)
	}
	if err := common.CheckDims(desc.w, desc.h, d.l); err != nil {
		return nil, err
	}

	// Color information: the item's own nclx colr; for grids the first
	// tile's as a fallback.
	if c := d.nclx(itm); c != nil {
		desc.colr = *c
	} else if desc.grid != nil {
		if c := d.nclx(desc.grid.tiles[0]); c != nil {
			desc.colr = *c
		}
	}

	// Transformative properties.
	if p := m.prop(itm, "clap"); p != nil && applyClap {
		if x, y, w, h, ok := cropRect(p.clap, desc.w, desc.h); ok {
			desc.clap = true
			desc.cx, desc.cy, desc.cw, desc.ch = x, y, w, h
		}
	}
	if p := m.prop(itm, "irot"); p != nil {
		desc.angle = int(p.angle)
	}
	if p := m.prop(itm, "imir"); p != nil {
		desc.mirror, desc.mirrorAxis = true, int(p.axis)
	}

	// Alpha: an auxiliary image ('auxl' reference to the primary item) with
	// an alpha auxC type.
	for _, a := range m.itemsReferring("auxl", itm.id) {
		if a == itm || (a.typ != "av01" && a.typ != "grid") {
			continue
		}
		p := m.prop(a, "auxC")
		if p == nil || !isAlphaURN(p.auxType) || len(m.refsFrom("thmb", a.id)) > 0 {
			continue
		}
		if d.checkItem(a) != nil {
			// Like libavif, an alpha item that cannot be decoded
			// faithfully is ignored rather than failing the image.
			continue
		}
		// An alpha plane whose declared size differs from the color image
		// is ignored (the image is shown opaque) rather than failing the
		// whole image.
		if w, h, ok := d.ispe(a); ok && (w != desc.w || h != desc.h) {
			break
		}
		if a.typ == "grid" {
			g, err := d.parseGrid(a)
			if err != nil {
				return nil, err
			}
			desc.alphaItemGrid = g
		}
		desc.alpha = a
		desc.alphaPremul = m.hasRef("prem", itm.id, a.id)
		break
	}
	if desc.alpha == nil && desc.grid != nil {
		desc.alphaGrid = d.tileAlphaGrid(desc.grid)
		if desc.alphaGrid != nil {
			desc.alphaPremul = m.hasRef("prem", itm.id, desc.alphaGrid.tiles[0].id)
		}
	}
	fw, fh := desc.finalSize()
	if err := common.CheckDims(fw, fh, d.l); err != nil {
		return nil, err
	}
	return desc, nil
}

// alphaFor returns the alpha auxiliary items of item id.
func (d *decoder) alphaFor(id uint32) []*item {
	m := d.f.meta
	var out []*item
	for _, a := range m.itemsReferring("auxl", id) {
		if a.id == id {
			continue
		}
		if p := m.prop(a, "auxC"); p != nil && isAlphaURN(p.auxType) {
			out = append(out, a)
		}
	}
	return out
}

// tileAlphaGrid builds the implicit alpha grid of a color grid whose tiles
// each have exactly one alpha auxiliary image. It returns nil (no alpha)
// when any tile lacks one, has several, or has one that cannot be used.
func (d *decoder) tileAlphaGrid(g *gridInfo) *gridInfo {
	m := d.f.meta
	ag := *g
	ag.tiles = make([]*item, len(g.tiles))
	seen := make(map[uint32]bool, len(g.tiles))
	var c0 *av1Config
	for i, t := range g.tiles {
		as := d.alphaFor(t.id)
		if len(as) != 1 {
			return nil
		}
		a := as[0]
		if seen[a.id] {
			return nil
		}
		seen[a.id] = true
		if a.typ != "av01" || d.checkItem(a) != nil {
			return nil
		}
		if w, h, ok := d.ispe(a); ok && (w != g.tileW || h != g.tileH) {
			return nil
		}
		c := m.prop(a, "av1C")
		if c == nil {
			return nil
		}
		if c0 == nil {
			c0 = &c.av1
		} else if c.av1.bitDepth() != c0.bitDepth() {
			return nil
		}
		ag.tiles[i] = a
	}
	return &ag
}

func (d *decoder) nclx(itm *item) *colorInfo {
	for _, a := range itm.props {
		if p := &d.f.meta.props[a.idx]; p.typ == "colr" && p.colr.nclx {
			return &p.colr
		}
	}
	return nil
}

func (d *decoder) describeTrack() (*imageDesc, error) {
	ti, at, err := d.f.imageTracks()
	if err != nil {
		return nil, err
	}
	if !ti.hasAV1C {
		return nil, common.Errorf(common.ErrFormat, "avif: track sample entry has no av1C")
	}
	desc := &imageDesc{track: ti, w: ti.width, h: ti.height, av1: ti.av1, colr: ti.colr}
	if err := common.CheckDims(desc.w, desc.h, d.l); err != nil {
		return nil, err
	}
	// An alpha track of another size, or without av1C, is ignored (the
	// image is shown opaque), as for alpha items.
	if at != nil && at.hasAV1C && at.width == ti.width && at.height == ti.height {
		desc.alphaTrack = at
		desc.alphaPremul = refers(ti.prem, at.id)
	}
	return desc, nil
}

// parseGrid reads and validates an ImageGrid item and its tiles.
func (d *decoder) parseGrid(itm *item) (*gridInfo, error) {
	m := d.f.meta
	data, err := d.f.itemData(itm, &d.copyBudget)
	if err != nil {
		return nil, err
	}
	r := reader{b: data}
	version := r.u8()
	flags := r.u8()
	rows := int(r.u8()) + 1
	cols := int(r.u8()) + 1
	var ow, oh uint64
	if flags&1 != 0 {
		ow, oh = uint64(r.u32()), uint64(r.u32())
	} else {
		ow, oh = uint64(r.u16()), uint64(r.u16())
	}
	if !r.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short grid item")
	}
	if version != 0 {
		return nil, common.Errorf(common.ErrUnsupported, "avif: grid version %d", version)
	}
	if rows > maxGridDim || cols > maxGridDim {
		return nil, common.Errorf(common.ErrLimit, "avif: grid of %dx%d tiles", cols, rows)
	}
	if ow == 0 || oh == 0 || ow > 1<<30 || oh > 1<<30 {
		return nil, common.Errorf(common.ErrFormat, "avif: grid output size %dx%d", ow, oh)
	}
	g := &gridInfo{rows: rows, cols: cols, outW: int(ow), outH: int(oh)}
	if err := common.CheckDims(g.outW, g.outH, d.l); err != nil {
		return nil, err
	}
	if w, h, ok := d.ispe(itm); ok && (w != g.outW || h != g.outH) {
		return nil, common.Errorf(common.ErrFormat, "avif: grid ispe %dx%d differs from its output size %dx%d", w, h, g.outW, g.outH)
	}
	ids := m.refsFrom("dimg", itm.id)
	if len(ids) != rows*cols {
		return nil, common.Errorf(common.ErrFormat, "avif: grid has %d tiles, wants %d", len(ids), rows*cols)
	}
	g.tiles = make([]*item, len(ids))
	seen := make(map[uint32]bool, len(ids))
	for i, id := range ids {
		if seen[id] {
			// A tile listed twice: libavif (and so Chromium) refuses it.
			return nil, common.Errorf(common.ErrFormat, "avif: grid lists tile item %d twice", id)
		}
		seen[id] = true
		t := m.byID[id]
		if t == nil {
			return nil, common.Errorf(common.ErrFormat, "avif: grid tile item %d not found", id)
		}
		if t.typ != "av01" {
			// This also rejects grids of grids.
			return nil, common.Errorf(common.ErrUnsupported, "avif: grid tile of type %q", t.typ)
		}
		if err := d.checkItem(t); err != nil {
			return nil, err
		}
		w, h, ok := d.ispe(t)
		if !ok {
			return nil, common.Errorf(common.ErrFormat, "avif: grid tile %d has no valid ispe", id)
		}
		c := m.prop(t, "av1C")
		if c == nil {
			return nil, common.Errorf(common.ErrFormat, "avif: grid tile %d has no av1C", id)
		}
		if i == 0 {
			g.tileW, g.tileH = w, h
		} else {
			c0 := m.prop(g.tiles[0], "av1C").av1
			if w != g.tileW || h != g.tileH {
				return nil, common.Errorf(common.ErrFormat, "avif: grid tiles of different sizes")
			}
			if c.av1.bitDepth() != c0.bitDepth() || c.av1.mono != c0.mono || c.av1.subX != c0.subX || c.av1.subY != c0.subY {
				return nil, common.Errorf(common.ErrFormat, "avif: grid tiles of different formats")
			}
		}
		g.tiles[i] = t
	}
	// HEIF 6.6.2.3: the tiles exactly cover the output, the last column and
	// row possibly overhanging.
	if int64(cols-1)*int64(g.tileW) >= int64(g.outW) || int64(cols)*int64(g.tileW) < int64(g.outW) ||
		int64(rows-1)*int64(g.tileH) >= int64(g.outH) || int64(rows)*int64(g.tileH) < int64(g.outH) {
		return nil, common.Errorf(common.ErrFormat, "avif: %dx%d tiles of %dx%d do not cover %dx%d",
			cols, rows, g.tileW, g.tileH, g.outW, g.outH)
	}
	// MIAF (ISO/IEC 23000-22) 7.3.11.4.2, enforced like libavif (and so
	// Chromium): tiles are at least 64x64, and with subsampled chroma the
	// tile and output sizes are even in the subsampled directions.
	if g.tileW < 64 || g.tileH < 64 {
		return nil, common.Errorf(common.ErrFormat, "avif: grid tiles of %dx%d are smaller than 64x64", g.tileW, g.tileH)
	}
	c0 := m.prop(g.tiles[0], "av1C").av1
	if !c0.mono && ((c0.subX == 1 && (g.tileW|g.outW)&1 != 0) || (c0.subY == 1 && (g.tileH|g.outH)&1 != 0)) {
		return nil, common.Errorf(common.ErrFormat, "avif: odd grid tile or output size with subsampled chroma")
	}
	return g, nil
}

// frameSlack is how much larger than an item's declared size its AV1
// frame may be (it is cropped).
const frameSlack = 64

// decodeFrame decodes one AV1 payload whose reconstruction must be at
// least w x h (it is cropped to that size).
func (d *decoder) decodeFrame(data []byte, cfg *av1Config, w, h int) (*planar, error) {
	if d.o.Stopped() {
		return nil, common.ErrStopped
	}
	charge := max(int64(w)*int64(h), minTileCharged)
	if charge > d.pixBudget {
		return nil, common.Errorf(common.ErrLimit, "avif: decoded pixels exceed budget")
	}
	d.pixBudget -= charge
	if !hasSequenceHeader(data) && len(cfg.configOBUs) > 0 {
		if int64(len(data)+len(cfg.configOBUs)) > d.copyBudget {
			return nil, common.Errorf(common.ErrLimit, "avif: item data copies exceed budget")
		}
		d.copyBudget -= int64(len(data) + len(cfg.configOBUs))
		buf := make([]byte, 0, len(cfg.configOBUs)+len(data))
		buf = append(buf, cfg.configOBUs...)
		data = append(buf, data...)
	}
	// AV1 ISOBMFF binding 2.3.4: av1C must match the sequence header.
	// Checked again on the decoded frame below; checking the header first
	// spares a whole decode of a frame that would be refused.
	if si, err := av1.ParseSequenceHeader(data); err == nil {
		if si.BitDepth != cfg.bitDepth() || si.Mono != cfg.mono || (!si.Mono && (si.SubX != cfg.subX || si.SubY != cfg.subY)) {
			return nil, common.Errorf(common.ErrFormat, "avif: av1C does not match the AV1 sequence header")
		}
	}
	// The frame may be somewhat larger than the item's declared size
	// (it is cropped), but not arbitrarily so, and never past the remaining
	// pixel budget.
	l := d.l
	l.MaxWidth = min(l.MaxWidth, w+frameSlack)
	l.MaxHeight = min(l.MaxHeight, h+frameSlack)
	l.MaxPixels = min(l.MaxPixels, int64(w+frameSlack)*int64(h+frameSlack), d.pixBudget+charge)
	fr, err := decodeAV1(data, av1.Options{Limits: l, Stop: d.o.Stop})
	if err != nil {
		return nil, err
	}
	if fr == nil {
		return nil, common.Errorf(common.ErrFormat, "avif: AV1 decoder returned no frame")
	}
	if actual := int64(fr.Width) * int64(fr.Height); actual > charge {
		extra := actual - charge
		if extra > d.pixBudget {
			fr.Release()
			return nil, common.Errorf(common.ErrLimit, "avif: decoded pixels exceed budget")
		}
		d.pixBudget -= extra
	}
	p := &planar{
		w: fr.Width, h: fr.Height, depth: fr.BitDepth, mono: fr.Mono, subX: fr.SubX, subY: fr.SubY,
		planes: fr.Planes, stride: fr.Stride, matrix: fr.MatrixCoefficients, fullRange: fr.FullRange,
		release: fr.Release,
	}
	if err := p.check(cfg, w, h); err != nil {
		p.done()
		return nil, err
	}
	p.w, p.h = w, h
	return p, nil
}

// check validates a decoded frame against the item's av1C and size.
func (p *planar) check(cfg *av1Config, w, h int) error {
	if p.depth != 8 && p.depth != 10 && p.depth != 12 || !p.valid() {
		return common.Errorf(common.ErrFormat, "avif: AV1 decoder returned an inconsistent frame")
	}
	if p.w < w || p.h < h {
		return common.Errorf(common.ErrFormat, "avif: decoded frame %dx%d smaller than the declared %dx%d", p.w, p.h, w, h)
	}
	if p.w > w+frameSlack || p.h > h+frameSlack {
		return common.Errorf(common.ErrFormat, "avif: decoded frame %dx%d much larger than the declared %dx%d", p.w, p.h, w, h)
	}
	// AV1 ISOBMFF binding 2.3.4: av1C must match the sequence header.
	if p.depth != cfg.bitDepth() || p.mono != cfg.mono || (!p.mono && (p.subX != cfg.subX || p.subY != cfg.subY)) {
		return common.Errorf(common.ErrFormat, "avif: av1C does not match the AV1 sequence header")
	}
	return nil
}

// decodeItem decodes an av01 or grid image item to a w x h picture. With
// lumaOnly (alpha planes) only the first plane of grid tiles is kept.
func (d *decoder) decodeItem(itm *item, w, h int, lumaOnly bool) (*planar, error) {
	m := d.f.meta
	if itm.typ == "av01" {
		data, err := d.f.itemData(itm, &d.copyBudget)
		if err != nil {
			return nil, err
		}
		cfg := m.prop(itm, "av1C")
		if cfg == nil {
			return nil, common.Errorf(common.ErrFormat, "avif: item %d has no av1C", itm.id)
		}
		return d.decodeFrame(data, &cfg.av1, w, h)
	}
	g, err := d.parseGrid(itm)
	if err != nil {
		return nil, err
	}
	return d.decodeGrid(g, w, h, lumaOnly)
}

// decodeGrid decodes the tiles of a grid and assembles them.
func (d *decoder) decodeGrid(g *gridInfo, w, h int, lumaOnly bool) (*planar, error) {
	m := d.f.meta
	if g.outW != w || g.outH != h {
		return nil, common.Errorf(common.ErrFormat, "avif: grid output %dx%d, want %dx%d", g.outW, g.outH, w, h)
	}
	// Charge the whole grid up front so that a hostile grid fails before
	// any tile is decoded.
	if need := int64(len(g.tiles)) * max(int64(g.tileW)*int64(g.tileH), minTileCharged); need > d.pixBudget {
		return nil, common.Errorf(common.ErrLimit, "avif: grid tiles exceed the decoded pixel budget")
	}
	var canvas *planar
	for i, t := range g.tiles {
		data, err := d.f.itemData(t, &d.copyBudget)
		if err != nil {
			return nil, err
		}
		cfg := m.prop(t, "av1C")
		tp, err := d.decodeFrame(data, &cfg.av1, g.tileW, g.tileH)
		if err != nil {
			return nil, err
		}
		if lumaOnly {
			tp.mono = true
		}
		if canvas == nil {
			canvas, err = newPlanar(w, h, tp)
			if err != nil {
				tp.done()
				return nil, err
			}
		} else if tp.depth != canvas.depth || tp.mono != canvas.mono || tp.subX != canvas.subX || tp.subY != canvas.subY {
			tp.done()
			return nil, common.Errorf(common.ErrFormat, "avif: grid tiles of different formats")
		}
		copyTile(canvas, tp, (i%g.cols)*g.tileW, (i/g.cols)*g.tileH)
		tp.done()
	}
	return canvas, nil
}

// newPlanar allocates a w x h picture with the format of like.
func newPlanar(w, h int, like *planar) (*planar, error) {
	p := &planar{w: w, h: h, depth: like.depth, mono: like.mono, subX: like.subX, subY: like.subY,
		matrix: like.matrix, fullRange: like.fullRange}
	for i := 0; i < p.numPlanes(); i++ {
		pw, ph := w, h
		if i > 0 {
			pw, ph = p.chromaW(), p.chromaH()
		}
		n, ok := common.MulSize(pw, ph)
		if !ok {
			return nil, common.Errorf(common.ErrLimit, "avif: picture too large")
		}
		p.planes[i] = make([]uint16, n)
		p.stride[i] = pw
	}
	return p, nil
}

// copyTile copies tile t into dst at (x0, y0), clipped to dst. x0 and y0
// are multiples of the chroma subsampling.
func copyTile(dst, t *planar, x0, y0 int) {
	for i := 0; i < dst.numPlanes(); i++ {
		dw, dh, tw, th, px, py := dst.w, dst.h, t.w, t.h, x0, y0
		if i > 0 {
			dw, dh = dst.chromaW(), dst.chromaH()
			tw, th = t.chromaW(), t.chromaH()
			px, py = x0>>dst.subX, y0>>dst.subY
		}
		n := min(tw, dw-px)
		rows := min(th, dh-py)
		if n <= 0 || rows <= 0 {
			continue
		}
		for y := 0; y < rows; y++ {
			s := t.planes[i][y*t.stride[i] : y*t.stride[i]+n]
			o := (py+y)*dst.stride[i] + px
			copy(dst.planes[i][o:o+n], s)
		}
	}
}

// decodePixels decodes the described image to its final form.
func (d *decoder) decodePixels(desc *imageDesc) (image.Image, error) {
	var c *planar
	var err error
	if desc.track != nil {
		// Like libavif given the file size, refuse a sequence whose
		// samples (of any frame) run past the end of the data.
		for _, t := range []*trackInfo{desc.track, desc.alphaTrack} {
			if t != nil && t.dataEnd > uint64(len(d.f.data)) {
				return nil, common.Errorf(common.ErrTruncated, "avif: track samples beyond end of file")
			}
		}
		var sample []byte
		sample, err = d.f.sample(desc.track)
		if err == nil {
			c, err = d.decodeFrame(sample, &desc.av1, desc.w, desc.h)
		}
	} else {
		c, err = d.decodeItem(desc.color, desc.w, desc.h, false)
	}
	if err != nil {
		return nil, err
	}
	var a *planar
	if desc.hasAlpha() {
		// describe made sure a declared alpha size equals the color size.
		if desc.alphaTrack != nil {
			var sample []byte
			sample, err = d.f.sample(desc.alphaTrack)
			if err == nil {
				a, err = d.decodeFrame(sample, &desc.alphaTrack.av1, desc.w, desc.h)
			}
		} else if desc.alpha != nil {
			a, err = d.decodeItem(desc.alpha, desc.w, desc.h, true)
		} else {
			a, err = d.decodeGrid(desc.alphaGrid, desc.w, desc.h, true)
		}
		if err != nil {
			c.done()
			return nil, err
		}
		// Only the first plane is used, as full range whatever the AV1
		// color_range flag says: Chromium shows limited-range alpha
		// samples unscaled (checked with Chromium 156 on
		// libavif/animated_alpha_sample_without_shown_frame.avif, whose
		// alpha track is limited range), although libavif itself expands
		// them.
		a.mono, a.fullRange = true, true
	}

	o := convOptions{matrix: c.matrix, fullRange: c.fullRange, premul: desc.alphaPremul, nearest: d.o.NoFancyUpsampling}
	if desc.colr.nclx {
		o.matrix, o.fullRange = int(desc.colr.matrix), desc.colr.fullRange
	}
	// The clean aperture is applied to the YUV planes when its origin lies
	// on chroma sample boundaries (libavif's view rectangle), otherwise to
	// the converted image.
	postCrop := false
	if desc.clap {
		if desc.cx&((1<<c.subX)-1) == 0 && desc.cy&((1<<c.subY)-1) == 0 || c.mono {
			c.cropView(desc.cx, desc.cy, desc.cw, desc.ch)
			if a != nil {
				a.cropView(desc.cx, desc.cy, desc.cw, desc.ch)
			}
		} else {
			postCrop = true
		}
	}
	img := toImage(c, a, o)
	c.done()
	a.done()
	if postCrop {
		img = cropImage(img, desc.cx, desc.cy, desc.cw, desc.ch)
	}
	img = rotateImage(img, desc.angle)
	if desc.mirror {
		img = mirrorImage(img, desc.mirrorAxis)
	}
	return img, nil
}

func (desc *imageDesc) hasAlpha() bool {
	return desc.alpha != nil || desc.alphaGrid != nil || desc.alphaTrack != nil
}

func (desc *imageDesc) colorModel() color.Model {
	switch {
	case desc.hasAlpha():
		return color.NRGBAModel
	case desc.av1.mono:
		return color.GrayModel
	}
	return color.RGBAModel
}

// DecodeConfig returns the displayed size (after clap and irot) and color
// model without decoding pixels: color.NRGBAModel when there is an alpha
// plane, color.GrayModel for opaque monochrome images, color.RGBAModel
// otherwise.
func DecodeConfig(data []byte, o common.Options) (image.Config, error) {
	d, err := newDecoder(data, o)
	if err != nil {
		return image.Config{}, err
	}
	desc, err := d.describe()
	if err != nil {
		return image.Config{}, err
	}
	w, h := desc.finalSize()
	return image.Config{ColorModel: desc.colorModel(), Width: w, Height: h}, nil
}

// WorkingSet estimates the peak memory, in bytes, that Decode needs for
// data (the returned image included, the input excluded), from the
// container alone. Callers use it to admit a decode before it allocates.
func WorkingSet(data []byte, o common.Options) (int64, error) {
	d, err := newDecoder(data, o)
	if err != nil {
		return 0, err
	}
	desc, err := d.describe()
	if err != nil {
		return 0, err
	}
	return desc.workingSet(d.f.meta), nil
}

// frameWorkingSet estimates the memory av1.Decode holds for a w x h frame
// of format cfg, and how much of it the returned frame keeps: planes of
// 16-bit samples padded to whole 128x128 superblocks plus a 160-sample
// margin (frame.go), unpadded copies made by superres and film grain,
// and about 32 bytes of mode info per 4x4 block.
func frameWorkingSet(w, h int, cfg *av1Config) (peak, kept int64) {
	w, h = w+frameSlack, h+frameSlack // the frame may be that much larger
	pw := int64((w+127)&^127 + 160)
	ph := int64((h+127)&^127 + 160)
	chroma := func(n int64) int64 { // chroma samples per n luma samples
		if cfg.mono {
			return 0
		}
		return 2 * (n >> uint(cfg.subX+cfg.subY))
	}
	padded := 2 * (pw*ph + chroma(pw*ph))
	px := int64(w) * int64(h)
	plain := 2 * (px + chroma(px))
	return padded + 2*plain + 2*px + 1<<20, padded
}

// workingSet estimates the peak memory of decoding desc (see WorkingSet):
// the color decode, then the alpha decode while the color planes are
// kept, then the conversion to an image and the transforms.
func (desc *imageDesc) workingSet(m *meta) int64 {
	px := int64(desc.w) * int64(desc.h)
	// one picture's decode: a single frame, or a grid canvas plus one tile
	// decode at a time
	pic := func(g *gridInfo, cfg *av1Config, lumaOnly bool) (peak, kept int64) {
		if g == nil {
			return frameWorkingSet(desc.w, desc.h, cfg)
		}
		canvas := 2 * px
		if !cfg.mono && !lumaOnly {
			canvas += 4 * (px >> uint(cfg.subX+cfg.subY))
		}
		tp, _ := frameWorkingSet(g.tileW, g.tileH, cfg)
		return canvas + tp, canvas
	}
	cp, ck := pic(desc.grid, &desc.av1, false)
	var ap, ak int64
	switch {
	case desc.alphaTrack != nil:
		ap, ak = frameWorkingSet(desc.w, desc.h, &desc.alphaTrack.av1)
	case desc.alphaGrid != nil:
		if c := m.prop(desc.alphaGrid.tiles[0], "av1C"); c != nil {
			ap, ak = pic(desc.alphaGrid, &c.av1, true)
		}
	case desc.alphaItemGrid != nil:
		if c := m.prop(desc.alphaItemGrid.tiles[0], "av1C"); c != nil {
			ap, ak = pic(desc.alphaItemGrid, &c.av1, true)
		}
	case desc.alpha != nil:
		if c := m.prop(desc.alpha, "av1C"); c != nil {
			ap, ak = frameWorkingSet(desc.w, desc.h, &c.av1)
		}
	}
	out := 4 * px // the converted image (NRGBA or RGBA)
	conv := out
	if desc.angle != 0 || desc.mirror {
		conv += out // a transformed copy
	}
	if desc.clap {
		conv += out
	}
	// plus an eighth for the garbage of finished tile decodes and
	// allocator slack (measured peaks are within that)
	peak := max(cp, ck+ap, ck+ak+conv)
	return peak + peak/8
}

// Decode decodes the primary image (or, for image sequences without one,
// the first frame). It returns *image.NRGBA when the image has alpha,
// *image.Gray for opaque monochrome images and *image.RGBA otherwise.
// There is no partial decoding: any error yields a nil image.
func Decode(data []byte, o common.Options) (image.Image, error) {
	d, err := newDecoder(data, o)
	if err != nil {
		return nil, err
	}
	desc, err := d.describe()
	if err != nil {
		return nil, err
	}
	return d.decodePixels(desc)
}

// DecodeAll returns the image as a single frame. Animated AVIF files are
// not played: their first frame is returned (see package documentation).
func DecodeAll(data []byte, o common.Options) (*common.Animation, error) {
	m, err := Decode(data, o)
	if m == nil {
		if err == nil {
			err = errors.New("avif: no image")
		}
		return nil, err
	}
	return common.SingleFrame(m), err
}

// Orientation returns 1: AVIF orientation is expressed by the irot and
// imir properties, which Decode applies; browsers do not apply EXIF
// orientation to AVIF images on top of them.
func Orientation([]byte) int { return 1 }
