package avif

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/imagecodec/internal/common"
	"browser/internal/fuzzcheck"
)

// tTrack describes one av01 track for seqFile: sample 0 is fr.
type tTrack struct {
	id           int
	fr           fakeFrame
	tkhdW, tkhdH int
	auxl, prem   []int  // tref targets
	auxi         string // auxi aux_track_type, if not empty
	handler      string // default "pict"
}

// seqFile builds an image sequence ('avis') with the given tracks (after
// a non-image track, to be skipped), and optionally a primary still item.
func seqFile(tracks []tTrack, still *fakeFrame) []byte {
	trak := func(tr tTrack, off int) []byte {
		sample := tr.fr.payload()
		children := [][]byte{pAv1C(tr.fr.depth, tr.fr.mono, tr.fr.subX, tr.fr.subY, nil), pNclx(1, 13, 1, true)}
		if tr.auxi != "" {
			children = append(children, mkfull("auxi", 0, 0, []byte(tr.auxi), []byte{0}))
		}
		entry := mkbox("av01", make([]byte, 6), be16(1), make([]byte, 16), be16(tr.fr.w), be16(tr.fr.h),
			make([]byte, 4+4+4+2+32+2+2), cat(children...))
		stbl := mkbox("stbl",
			mkfull("stsd", 0, 0, be32(1), entry),
			mkfull("stts", 0, 0, be32(0)),
			mkfull("stsc", 0, 0, be32(1), be32(1), be32(1), be32(1)),
			mkfull("stsz", 0, 0, be32(0), be32(2), be32(len(sample)), be32(len(sample))),
			mkfull("stco", 0, 0, be32(1), be32(off)))
		// tkhd v0: times, track_ID, reserved, duration.
		tkhd := mkfull("tkhd", 0, 0, be32(0), be32(0), be32(tr.id), be32(0), be32(0), make([]byte, 8+8+36), be32(tr.tkhdW<<16), be32(tr.tkhdH<<16))
		h := tr.handler
		if h == "" {
			h = "pict"
		}
		hdlr := mkfull("hdlr", 0, 0, be32(0), []byte(h), make([]byte, 12), []byte{0})
		var tref []byte
		ids := func(v []int) []byte {
			var b []byte
			for _, id := range v {
				b = append(b, be32(id)...)
			}
			return b
		}
		if len(tr.auxl) > 0 {
			tref = append(tref, mkbox("auxl", ids(tr.auxl))...)
		}
		if len(tr.prem) > 0 {
			tref = append(tref, mkbox("prem", ids(tr.prem))...)
		}
		if tref != nil {
			tref = mkbox("tref", tref)
		}
		return mkbox("trak", tkhd, tref, mkbox("mdia", mkfull("mdhd", 0, 0, make([]byte, 20)), hdlr, mkbox("minf", stbl)))
	}
	var samples []byte
	build := func(off int) []byte {
		samples = nil
		meta := mkbox("trak", mkbox("mdia", mkfull("hdlr", 0, 0, be32(0), []byte("meta"), make([]byte, 13))))
		moov := cat(mkfull("mvhd", 0, 0, make([]byte, 96)), meta)
		for _, tr := range tracks {
			moov = cat(moov, trak(tr, off+len(samples)))
			samples = append(samples, tr.fr.payload()...)
		}
		return mkbox("moov", moov)
	}
	var base []byte
	if still != nil {
		props := []tProp{opt(pIspe(still.w, still.h)), ess(pAv1C(still.depth, still.mono, still.subX, still.subY, nil))}
		base = tFile{major: "avis", compat: []string{"avis", "avif", "msf1", "mif1"}, primary: 1,
			items: []tItem{{id: 1, typ: "av01", data: still.payload(), idat: true, props: props}}, noMdat: true}.build()
	} else {
		base = mkbox("ftyp", []byte("avis"), be32(0), []byte("avismsf1miaf"))
	}
	moov := build(0)
	off := len(base) + len(moov) + 8
	return cat(base, build(off), mkbox("mdat", samples))
}

// trackFile builds an image sequence with one av01 track whose first
// sample is fr, and optionally a primary still item too.
func trackFile(fr fakeFrame, still *fakeFrame, tkhdW, tkhdH int) []byte {
	return seqFile([]tTrack{{id: 1, fr: fr, tkhdW: tkhdW, tkhdH: tkhdH}}, still)
}

func TestTrackFallback(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 6, h: 4, depth: 8, subX: 1, subY: 1, y: 70, u: 128, v: 128, fullRange: true, matrix: 1}
	m := mustDecode(t, trackFile(fr, nil, 6, 4))
	if p := rgbaAt(m, 5, 3); p[0] != 70 {
		t.Fatalf("track frame pixel %v", p)
	}
	// tkhd smaller than the frame: cropped.
	if b := mustDecode(t, trackFile(fr, nil, 5, 3)).Bounds(); b.Dx() != 5 || b.Dy() != 3 {
		t.Fatalf("tkhd crop: %v", b)
	}
	// With both a primary item and a track, the major brand decides (as
	// in libavif): 'avis' selects the track, 'avif' the item.
	still := fakeFrame{w: 2, h: 2, depth: 8, subX: 1, subY: 1, y: 200, u: 128, v: 128, fullRange: true, matrix: 1}
	data := trackFile(fr, &still, 6, 4)
	m = mustDecode(t, data)
	if p := rgbaAt(m, 0, 0); m.Bounds().Dx() != 6 || p[0] != 70 {
		t.Fatalf("track not preferred with major brand avis: %v %v", m.Bounds(), p)
	}
	copy(data[8:12], "avif")
	m = mustDecode(t, data)
	if p := rgbaAt(m, 0, 0); m.Bounds().Dx() != 2 || p[0] != 200 {
		t.Fatalf("still item not preferred with major brand avif: %v %v", m.Bounds(), p)
	}
	// Truncated sample data.
	data = trackFile(fr, nil, 6, 4)
	if _, err := Decode(data[:len(data)-3], common.Options{}); !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("truncated sample: %v", err)
	}
}

// seedFiles returns hand-built files covering the main container paths.
func seedFiles() [][]byte {
	fr := fakeFrame{w: 6, h: 4, depth: 8, subX: 1, subY: 1, pattern: 1, y: 70, u: 128, v: 128, fullRange: true, matrix: 1}
	alpha := fakeFrame{w: 6, h: 4, depth: 8, mono: true, subX: 1, subY: 1, y: 128, fullRange: true}
	var items []tItem
	items = append(items, tItem{id: 1, typ: "grid", data: gridData(1, 2, 126, 64), idat: true, props: []tProp{opt(pIspe(126, 64)), ess(pIrot(1))}})
	tile := fakeFrame{w: 64, h: 64, depth: 10, subX: 1, subY: 1, y: 300, u: 512, v: 512}
	for i := 0; i < 2; i++ {
		items = append(items, tItem{id: 2 + i, typ: "av01", data: tile.payload(), split: 2,
			props: []tProp{opt(pIspe(64, 64)), ess(pAv1C(10, false, 1, 1, []byte{0x0a, 0x01, 0x00}))}})
	}
	grid := tFile{primary: 1, items: items, refs: []tRef{{"dimg", 1, []int{2, 3}}}}.build()
	return [][]byte{
		simpleFile(fr),
		simpleFile(fr, ess(pClap(4, 1, 2, 1, 0, 1, 0, 1)), ess(pIrot(3)), ess(pImir(1))),
		alphaFile(fr, alpha, true, opt(pIspe(6, 4))),
		grid,
		trackFile(fr, nil, 6, 4),
		seqFile([]tTrack{{id: 1, fr: fr, tkhdW: 6, tkhdH: 4, prem: []int{2}},
			{id: 2, fr: fakeFrame{w: 6, h: 4, depth: 8, mono: true, subX: 1, subY: 1, y: 128, fullRange: true}, tkhdW: 6, tkhdH: 4, auxl: []int{1},
				auxi: "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha", handler: "auxv"}}, nil),
	}
}

// checkResult verifies the invariants every decode result must satisfy.
func checkResult(t *testing.T, data []byte, o common.Options) {
	t.Helper()
	l := o.Limits.Normalize()
	cfg, cerr := DecodeConfig(data, o)
	if cerr == nil && (cfg.Width <= 0 || cfg.Height <= 0 || cfg.Width > l.MaxWidth || cfg.Height > l.MaxHeight ||
		int64(cfg.Width)*int64(cfg.Height) > l.MaxPixels || cfg.ColorModel == nil) {
		t.Fatalf("config %dx%d violates limits", cfg.Width, cfg.Height)
	}
	m, err := Decode(data, o)
	if (m == nil) == (err == nil) {
		t.Fatalf("Decode returned image %v with error %v", m != nil, err)
	}
	if m != nil {
		if cerr != nil {
			t.Fatalf("Decode succeeded, DecodeConfig failed: %v", cerr)
		}
		b := m.Bounds()
		if b.Dx() != cfg.Width || b.Dy() != cfg.Height || b.Min.X != 0 || b.Min.Y != 0 {
			t.Fatalf("image %v, config %dx%d", b, cfg.Width, cfg.Height)
		}
		if m.ColorModel() != cfg.ColorModel {
			t.Fatalf("image color model differs from config")
		}
	}
	if err != nil && !errors.Is(err, common.ErrFormat) && !errors.Is(err, common.ErrUnsupported) &&
		!errors.Is(err, common.ErrLimit) && !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("error without a sentinel: %v", err)
	}
}

// TestTruncations decodes every prefix of the seed files: no panics, and
// results consistent with DecodeConfig.
// TestSampleTables: samples of later frames that run past the end of the
// file make Decode fail (as libavif with a known file size), and hostile
// sample counts are bounded by the table bytes present.
func TestSampleTables(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 6, h: 4, depth: 8, subX: 1, subY: 1, y: 70, u: 128, v: 128, fullRange: true, matrix: 1}
	patch := func(box string, off int, v uint32) []byte {
		data := trackFile(fr, nil, 6, 4)
		i := bytes.Index(data, []byte(box))
		if i < 0 {
			t.Fatalf("no %s box", box)
		}
		copy(data[i+off:], be32(int(int32(v))))
		return data
	}
	// stsc: entry 1 = (first_chunk, samples_per_chunk, desc) at +12.
	// Two samples in chunk 1: the second runs past the end of the file.
	data := patch("stsc", 16, 2)
	if _, err := DecodeConfig(data, common.Options{}); err != nil {
		t.Fatalf("DecodeConfig: %v", err)
	}
	if _, err := Decode(data, common.Options{}); !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("second sample past EOF: %v", err)
	}
	// Huge sample count and samples per chunk with a two-entry table.
	data = patch("stsc", 16, 0xffffffff)
	i := bytes.Index(data, []byte("stsz"))
	copy(data[i+12:], be32(-1))
	start := time.Now()
	if _, err := Decode(data, common.Options{}); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("huge stsz count: %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("huge stsz count took %v", d)
	}
	// stsc not starting at chunk 1.
	if _, err := Decode(patch("stsc", 12, 2), common.Options{}); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("bad stsc: %v", err)
	}
}

func TestAlphaTrack(t *testing.T) {
	withFake(t)
	fr := fakeFrame{w: 6, h: 4, depth: 8, subX: 1, subY: 1, y: 100, u: 128, v: 128, fullRange: true, matrix: 1}
	af := fakeFrame{w: 6, h: 4, depth: 8, mono: true, subX: 1, subY: 1, y: 64, fullRange: true}
	alphaURN := "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"
	color := tTrack{id: 1, fr: fr, tkhdW: 6, tkhdH: 4}
	alpha := tTrack{id: 2, fr: af, tkhdW: 6, tkhdH: 4, auxl: []int{1}, auxi: alphaURN, handler: "auxv"}
	alphaOf := func(data []byte) uint8 {
		t.Helper()
		m := mustDecode(t, data)
		return rgbaAt(m, 3, 2)[3]
	}
	if a := alphaOf(seqFile([]tTrack{color, alpha}, nil)); a != 64 {
		t.Fatalf("alpha track: alpha %d", a)
	}
	// The alpha track may come first; without auxi it is still alpha.
	noAuxi := alpha
	noAuxi.auxi = ""
	if a := alphaOf(seqFile([]tTrack{noAuxi, color}, nil)); a != 64 {
		t.Fatalf("alpha track first, no auxi: alpha %d", a)
	}
	// auxi naming another auxiliary type: not alpha.
	depth := alpha
	depth.auxi = "urn:mpeg:mpegB:cicp:systems:auxiliary:depth"
	if a := alphaOf(seqFile([]tTrack{color, depth}, nil)); a != 255 {
		t.Fatalf("depth track used as alpha: %d", a)
	}
	// auxl of another track: not alpha.
	other := alpha
	other.auxl = []int{7}
	if a := alphaOf(seqFile([]tTrack{color, other}, nil)); a != 255 {
		t.Fatalf("unrelated auxiliary track used as alpha: %d", a)
	}
	// Alpha track of another size: ignored.
	small := alpha
	small.tkhdW = 4
	if a := alphaOf(seqFile([]tTrack{color, small}, nil)); a != 255 {
		t.Fatalf("mismatched alpha track used: %d", a)
	}
	// A color track without track_ID is skipped.
	noID := color
	noID.id = 0
	if _, err := Decode(seqFile([]tTrack{noID}, nil), common.Options{}); !errors.Is(err, common.ErrFormat) {
		t.Fatalf("track without ID: %v", err)
	}
	// prem: color premultiplied by the alpha track.
	pc := color
	pc.prem = []int{2}
	pc.fr.y = 50
	m := mustDecode(t, seqFile([]tTrack{pc, {id: 2, fr: fakeFrame{w: 6, h: 4, depth: 8, mono: true, subX: 1, subY: 1, y: 128, fullRange: true},
		tkhdW: 6, tkhdH: 4, auxl: []int{1}}}, nil))
	if p := rgbaAt(m, 0, 0); p[3] != 128 || p[0] < 98 || p[0] > 102 {
		t.Fatalf("premultiplied alpha track: %v", p)
	}
	// Truncated alpha sample.
	data := seqFile([]tTrack{color, alpha}, nil)
	if _, err := Decode(data[:len(data)-2], common.Options{}); !errors.Is(err, common.ErrTruncated) {
		t.Fatalf("truncated alpha sample: %v", err)
	}
}

func TestTruncations(t *testing.T) {
	withFake(t)
	for si, d := range seedFiles() {
		checkResult(t, d, common.Options{})
		if _, err := Decode(d, common.Options{}); err != nil {
			t.Fatalf("seed %d does not decode: %v", si, err)
		}
		for n := 0; n < len(d); n++ {
			checkResult(t, d[:n], common.Options{})
		}
	}
}

// TestCorruptions flips bytes of the seed files at every offset.
func TestCorruptions(t *testing.T) {
	withFake(t)
	for _, d := range seedFiles() {
		for i := range d {
			for _, v := range []byte{0x00, 0xff, 0x80, d[i] + 1} {
				c := bytes.Clone(d)
				c[i] = v
				checkResult(t, c, common.Options{})
			}
		}
	}
}

func TestBogusBoxes(t *testing.T) {
	withFake(t)
	ftyp := mkbox("ftyp", []byte("avif"), be32(0), []byte("avifmif1"))
	hdlr := mkfull("hdlr", 0, 0, be32(0), []byte("pict"), make([]byte, 13))
	meta := func(parts ...[]byte) []byte {
		return cat(ftyp, mkfull("meta", 0, 0, append([][]byte{hdlr}, parts...)...))
	}
	cases := map[string][]byte{
		"box size below header":  cat(ftyp, be32(3), []byte("meta")),
		"largesize beyond end":   cat(ftyp, be32(1), []byte("meta"), []byte{0x7f, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff}),
		"largesize below header": cat(ftyp, be32(1), []byte("meta"), make([]byte, 7), []byte{8}),
		"iloc huge item count":   meta(mkfull("iloc", 2, 0, []byte{0x44, 0x00}, be32(-1))),
		"iloc huge extent count": meta(mkfull("iinf", 0, 0, be16(1), mkfull("infe", 2, 0, be16(1), be16(0), []byte("av01"), []byte{0})),
			mkfull("iloc", 1, 0, []byte{0x00, 0x00}, be16(1), be16(1), be16(0), be16(0), be16(0xffff))),
		"iloc zero-size fields": meta(mkfull("iloc", 1, 0, []byte{0x00, 0x00}, be16(2), be16(1), be16(0), be16(0), be16(0x3fff),
			be16(2), be16(0), be16(0), be16(0x3fff))),
		"iloc bad field size":     meta(mkfull("iloc", 1, 0, []byte{0x33, 0x00}, be16(0))),
		"ipma huge count":         meta(mkbox("iprp", mkbox("ipco"), mkfull("ipma", 0, 0, be32(0x7fffffff)))),
		"ipma index out of range": meta(mkbox("iprp", mkbox("ipco", pIspe(1, 1)), mkfull("ipma", 0, 0, be32(1), be16(1), []byte{1, 0x82}))),
		"iref huge count":         meta(mkfull("iref", 0, 0, mkbox("dimg", be16(1), be16(0xffff)))),
		"iinf infe overrun":       meta(mkfull("iinf", 0, 0, be16(1), be32(1000), []byte("infe"))),
		"pitm short":              meta(mkfull("pitm", 0, 0, []byte{1})),
		"no hdlr":                 cat(ftyp, mkfull("meta", 0, 0)),
		"wrong handler":           cat(ftyp, mkfull("meta", 0, 0, mkfull("hdlr", 0, 0, be32(0), []byte("vide"), make([]byte, 13)))),
		"meta version 1":          cat(ftyp, mkfull("meta", 1, 0, hdlr)),
		"duplicate meta":          cat(meta(), mkfull("meta", 0, 0, hdlr)),
		"ftyp not first":          cat(mkbox("free"), ftyp),
		"moov garbage":            cat(ftyp, mkbox("moov", mkbox("trak", be32(1000)))),
		"moov no track":           cat(ftyp, mkbox("moov", mkfull("mvhd", 0, 0))),
		"deep nesting": cat(ftyp, mkbox("moov", func() []byte {
			b := []byte{}
			for i := 0; i < 10000; i++ {
				b = mkbox("trak", b)
			}
			return b
		}())),
	}
	for name, d := range cases {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			checkResult(t, d, common.Options{})
			if _, err := Decode(d, common.Options{}); err == nil {
				t.Fatal("decoded garbage")
			}
			if time.Since(start) > time.Second {
				t.Fatal("too slow")
			}
		})
	}
}

// TestRecursiveRefs: reference cycles and self references do not loop.
func TestRecursiveRefs(t *testing.T) {
	withFake(t)
	var items []tItem
	items = append(items, tItem{id: 1, typ: "grid", data: gridData(1, 1, 4, 4), idat: true})
	items = append(items, tItem{id: 2, typ: "grid", data: gridData(1, 1, 4, 4), idat: true})
	f := tFile{primary: 1, items: items, refs: []tRef{{"dimg", 1, []int{2}}, {"dimg", 2, []int{1}}, {"auxl", 1, []int{1}}}}
	if _, err := Decode(f.build(), common.Options{}); err == nil {
		t.Fatal("grid cycle decoded")
	}
	f.refs = []tRef{{"dimg", 1, []int{1}}}
	if _, err := Decode(f.build(), common.Options{}); err == nil {
		t.Fatal("self-referencing grid decoded")
	}
}

// TestMemoryBudget: hostile inputs stay within an allocation budget
// proportional to the limits.
func TestMemoryBudget(t *testing.T) {
	withFake(t)
	l := common.Limits{MaxPixels: 1 << 16, MaxWidth: 1024, MaxHeight: 1024}
	for _, d := range append(seedFiles(), simpleFile(fakeFrame{w: 1024, h: 64, depth: 12, subX: 0, subY: 0})) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Alloc: 16 << 20}, func() {
			checkResult(t, d, common.Options{Limits: l})
		}, d)
	}
}

// FuzzAVIF runs the container parser and decoder on arbitrary input. sel
// picks the limits and whether the real AV1 decoder or the fake one (which
// decodes the hand-built seeds) is used.
func FuzzAVIF(f *testing.F) {
	for _, d := range seedFiles() {
		f.Add(byte(1), d)
	}
	files, _ := filepath.Glob(filepath.Join("..", "..", "testdata", "avif", "*.avif"))
	for _, p := range files {
		if b, err := os.ReadFile(p); err == nil && len(b) <= 64<<10 {
			f.Add(byte(0), b)
		}
	}
	limits := []common.Limits{
		{},
		{MaxPixels: 1 << 16, MaxWidth: 1024, MaxHeight: 1024},
		{MaxPixels: 1 << 12, MaxWidth: 64, MaxHeight: 4096},
	}
	f.Fuzz(func(t *testing.T, sel byte, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		old := decodeAV1
		if sel&1 != 0 {
			decodeAV1 = fakeDecode
		}
		applyClap = sel&0x40 != 0
		defer func() { decodeAV1 = old; fakeCalls = nil; applyClap = false }()
		o := common.Options{Limits: limits[int(sel>>1)%len(limits)], NoFancyUpsampling: sel&0x80 != 0}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Alloc: 256 << 20}, func() {
			checkResult(t, data, o)
		}, sel, data)
	})
}
