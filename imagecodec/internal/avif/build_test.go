package avif

import (
	"bytes"
	"encoding/binary"
	"fmt"

	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// Test helpers: an AVIF file builder and a fake AV1 decoder whose
// "bitstream" describes the frame to produce, so container, grid, alpha
// and transform logic can be tested without the real AV1 decoder.

func be16(v int) []byte { return binary.BigEndian.AppendUint16(nil, uint16(v)) }
func be32(v int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(v)) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func mkbox(typ string, parts ...[]byte) []byte {
	body := cat(parts...)
	return cat(be32(8+len(body)), []byte(typ), body)
}

func mkfull(typ string, version int, flags int, parts ...[]byte) []byte {
	return mkbox(typ, append([][]byte{be32(version<<24 | flags)}, parts...)...)
}

// Property boxes.
func pIspe(w, h int) []byte { return mkfull("ispe", 0, 0, be32(w), be32(h)) }
func pIrot(a int) []byte    { return mkbox("irot", []byte{byte(a)}) }
func pImir(a int) []byte    { return mkbox("imir", []byte{byte(a)}) }
func pPixi(bits ...byte) []byte {
	return mkfull("pixi", 0, 0, []byte{byte(len(bits))}, bits)
}
func pAuxC(urn string) []byte { return mkfull("auxC", 0, 0, []byte(urn), []byte{0}) }
func pNclx(prim, tc, mc int, full bool) []byte {
	f := byte(0)
	if full {
		f = 0x80
	}
	return mkbox("colr", []byte("nclx"), be16(prim), be16(tc), be16(mc), []byte{f})
}
func pClap(wN, wD, hN, hD, hoN, hoD, voN, voD int) []byte {
	return mkbox("clap", be32(wN), be32(wD), be32(hN), be32(hD), be32(hoN), be32(hoD), be32(voN), be32(voD))
}

// pAv1C builds an av1C box for the given format.
func pAv1C(depth int, mono bool, subX, subY int, obus []byte) []byte {
	profile := 0
	if !mono && subX == 0 && subY == 0 {
		profile = 1
	}
	if depth == 12 || (subX == 1 && subY == 0) {
		profile = 2
	}
	b2 := byte(0)
	if depth > 8 {
		b2 |= 0x40
	}
	if depth == 12 {
		b2 |= 0x20
	}
	if mono {
		b2 |= 0x10
	}
	b2 |= byte(subX<<3 | subY<<2)
	return mkbox("av1C", []byte{0x81, byte(profile << 5), b2, 0}, obus)
}

// fakeFrame describes the frame the fake decoder returns.
type fakeFrame struct {
	w, h       int
	depth      int
	mono       bool
	subX, subY int
	y, u, v    int // sample values (pattern 0) or seeds
	pattern    int // 0 constant, 1 gradient
	fullRange  bool
	matrix     int
}

const fakeMagic = "FAKEAV1!"

// payload encodes f as a fake AV1 payload. It starts with a temporal
// delimiter OBU (so it carries no sequence header).
func (f fakeFrame) payload() []byte {
	b := []byte{0x12, 0x00} // temporal delimiter OBU with size 0
	b = append(b, fakeMagic...)
	b = append(b, be16(f.w)...)
	b = append(b, be16(f.h)...)
	mono := 0
	if f.mono {
		mono = 1
	}
	full := 0
	if f.fullRange {
		full = 1
	}
	b = append(b, byte(f.depth), byte(mono), byte(f.subX), byte(f.subY), byte(f.pattern), byte(full), byte(f.matrix))
	b = append(b, be16(f.y)...)
	b = append(b, be16(f.u)...)
	b = append(b, be16(f.v)...)
	return b
}

// fakeCalls records the payloads the fake decoder saw.
var fakeCalls [][]byte

func fakeDecode(data []byte, o av1.Options) (*av1.Frame, error) {
	fakeCalls = append(fakeCalls, data)
	i := bytes.Index(data, []byte(fakeMagic))
	if i < 0 {
		return nil, common.Errorf(common.ErrFormat, "fake: no frame description")
	}
	b := data[i+len(fakeMagic):]
	if len(b) < 17 {
		return nil, common.Errorf(common.ErrFormat, "fake: short description")
	}
	f := fakeFrame{
		w: int(binary.BigEndian.Uint16(b)), h: int(binary.BigEndian.Uint16(b[2:])),
		depth: int(b[4]), mono: b[5] != 0, subX: int(b[6]), subY: int(b[7]), pattern: int(b[8]),
		fullRange: b[9] != 0, matrix: int(b[10]),
		y: int(binary.BigEndian.Uint16(b[11:])), u: int(binary.BigEndian.Uint16(b[13:])), v: int(binary.BigEndian.Uint16(b[15:])),
	}
	l := o.Limits.Normalize()
	if err := common.CheckDims(f.w, f.h, l); err != nil {
		return nil, err
	}
	fr := &av1.Frame{Width: f.w, Height: f.h, BitDepth: f.depth, Mono: f.mono, SubX: f.subX, SubY: f.subY,
		FullRange: f.fullRange, MatrixCoefficients: f.matrix}
	np := 3
	if f.mono {
		np = 1
	}
	for p := 0; p < np; p++ {
		pw, ph := fr.PlaneWidth(p), fr.PlaneHeight(p)
		pl := make([]uint16, pw*ph)
		base := [3]int{f.y, f.u, f.v}[p]
		for y := 0; y < ph; y++ {
			for x := 0; x < pw; x++ {
				v := base
				if f.pattern == 1 {
					v = (base + x + 3*y) & (1<<f.depth - 1)
				}
				pl[y*pw+x] = uint16(v)
			}
		}
		fr.Planes[p], fr.Stride[p] = pl, pw
	}
	return fr, nil
}

// Test file description.
type tProp struct {
	box       []byte
	essential bool
}

type tItem struct {
	id     int
	typ    string
	data   []byte
	idat   bool
	split  int // split data into this many extents (0/1: one)
	props  []tProp
	hidden bool
}

type tRef struct {
	typ  string
	from int
	to   []int
}

type tFile struct {
	major   string
	compat  []string
	items   []tItem
	primary int // 0: no pitm
	refs    []tRef
	extra   [][]byte // extra top-level boxes after meta
	noMdat  bool
	// shareProps stores identical property boxes once in ipco, with
	// 16-bit indexes in ipma (files with thousands of items)
	shareProps bool
}

func ess(b []byte) tProp { return tProp{b, true} }
func opt(b []byte) tProp { return tProp{b, false} }

func (f tFile) build() []byte {
	major := f.major
	if major == "" {
		major = "avif"
	}
	compat := f.compat
	if compat == nil {
		compat = []string{"avif", "mif1", "miaf"}
	}
	ftyp := mkbox("ftyp", []byte(major), be32(0), []byte(joinStr(compat)))
	meta := f.buildMeta(0)
	off := len(ftyp) + len(meta) + 8 // mdat payload start
	meta = f.buildMeta(off)
	var mdat []byte
	for _, it := range f.items {
		if !it.idat {
			mdat = append(mdat, it.data...)
		}
	}
	out := cat(ftyp, meta)
	if !f.noMdat {
		out = append(out, mkbox("mdat", mdat)...)
	}
	for _, e := range f.extra {
		out = append(out, e...)
	}
	return out
}

func joinStr(s []string) string {
	var b bytes.Buffer
	for _, x := range s {
		b.WriteString(x)
	}
	return b.String()
}

func (f tFile) buildMeta(mdatOff int) []byte {
	hdlr := mkfull("hdlr", 0, 0, be32(0), []byte("pict"), make([]byte, 12), []byte{0})
	var parts [][]byte
	parts = append(parts, hdlr)
	if f.primary != 0 {
		parts = append(parts, mkfull("pitm", 0, 0, be16(f.primary)))
	}
	// iloc version 1: offset_size 4, length_size 4, base_offset_size 0,
	// index_size 0.
	var iloc [][]byte
	iloc = append(iloc, []byte{0x44, 0x00}, be16(len(f.items)))
	var idat []byte
	off := mdatOff
	for _, it := range f.items {
		n := it.split
		if n < 1 {
			n = 1
		}
		method := 0
		if it.idat {
			method = 1
		}
		iloc = append(iloc, be16(it.id), be16(method), be16(0), be16(n))
		start := off
		if it.idat {
			start = len(idat)
		}
		for e := 0; e < n; e++ {
			a := len(it.data) * e / n
			b := len(it.data) * (e + 1) / n
			iloc = append(iloc, be32(start+a), be32(b-a))
		}
		if it.idat {
			idat = append(idat, it.data...)
		} else {
			off += len(it.data)
		}
	}
	parts = append(parts, mkfull("iloc", 1, 0, iloc...))
	var infes [][]byte
	infes = append(infes, be16(len(f.items)))
	for _, it := range f.items {
		flags := 0
		if it.hidden {
			flags = 1
		}
		infes = append(infes, mkfull("infe", 2, flags, be16(it.id), be16(0), []byte(it.typ), []byte{0}))
	}
	parts = append(parts, mkfull("iinf", 0, 0, infes...))
	if len(f.refs) > 0 {
		var refs [][]byte
		for _, r := range f.refs {
			var to [][]byte
			for _, t := range r.to {
				to = append(to, be16(t))
			}
			refs = append(refs, mkbox(r.typ, append([][]byte{be16(r.from), be16(len(r.to))}, to...)...))
		}
		parts = append(parts, mkfull("iref", 0, 0, refs...))
	}
	var ipco [][]byte
	var ipma [][]byte
	ipma = append(ipma, be32(len(f.items)))
	idx := 0
	shared := map[string]int{}
	for _, it := range f.items {
		ipma = append(ipma, be16(it.id), []byte{byte(len(it.props))})
		for _, p := range it.props {
			i, ok := shared[string(p.box)]
			if !ok || !f.shareProps {
				ipco = append(ipco, p.box)
				idx++
				i = idx
				shared[string(p.box)] = i
			}
			if f.shareProps {
				v := i
				if p.essential {
					v |= 0x8000
				}
				ipma = append(ipma, be16(v))
				continue
			}
			v := byte(i)
			if p.essential {
				v |= 0x80
			}
			ipma = append(ipma, []byte{v})
		}
	}
	ipmaFlags := 0
	if f.shareProps {
		ipmaFlags = 1
	}
	parts = append(parts, mkbox("iprp", mkbox("ipco", ipco...), mkfull("ipma", 0, ipmaFlags, ipma...)))
	if len(idat) > 0 {
		parts = append(parts, mkbox("idat", idat))
	}
	return mkfull("meta", 0, 0, parts...)
}

// simpleFile returns a single-item AVIF with the given frame and extra
// properties.
func simpleFile(fr fakeFrame, extra ...tProp) []byte {
	props := []tProp{opt(pIspe(fr.w, fr.h)), ess(pAv1C(fr.depth, fr.mono, fr.subX, fr.subY, nil))}
	props = append(props, extra...)
	return tFile{primary: 1, items: []tItem{{id: 1, typ: "av01", data: fr.payload(), props: props}}}.build()
}

func gridData(rows, cols, w, h int) []byte {
	if w > 0xffff || h > 0xffff {
		return cat([]byte{0, 1, byte(rows - 1), byte(cols - 1)}, be32(w), be32(h))
	}
	return cat([]byte{0, 0, byte(rows - 1), byte(cols - 1)}, be16(w), be16(h))
}

func (f fakeFrame) String() string { return fmt.Sprintf("%dx%d/%d", f.w, f.h, f.depth) }
