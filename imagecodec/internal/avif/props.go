package avif

// Item properties (HEIF ItemPropertyContainerBox children) understood by
// the decoder.

// property is one ipco child. Known types are parsed when the container is
// read; bad is set if a known type was malformed (an error only when an
// item that is decoded uses it).
type property struct {
	typ string
	bad bool

	// ispe
	width, height uint32
	// pixi
	channelBits []uint8
	// av1C
	av1 av1Config
	// colr
	colr colorInfo
	// irot (0..3, anticlockwise quarter turns) and imir (axis)
	angle, axis uint8
	// clap
	clap [8]int64 // widthN, widthD, heightN, heightD, horizOffN, horizOffD, vertOffN, vertOffD
	// auxC
	auxType string
	// lsel
	layerID uint16
	// a1op
	opIndex uint8
}

// av1Config is the AV1CodecConfigurationRecord (AV1 ISOBMFF binding 2.3).
type av1Config struct {
	profile              uint8
	highBitdepth         bool
	twelveBit            bool
	mono                 bool
	subX, subY           int
	chromaSamplePosition uint8
	configOBUs           []byte
}

func (c *av1Config) bitDepth() int {
	switch {
	case c.profile == 2 && c.highBitdepth && c.twelveBit:
		return 12
	case c.highBitdepth:
		return 10
	}
	return 8
}

// colorInfo holds the CICP values of an nclx colr box.
type colorInfo struct {
	nclx                bool
	icc                 bool
	primaries, transfer uint16
	matrix              uint16
	fullRange           bool
}

// knownProperty reports whether a property type is understood well enough
// that an item marking it essential can still be decoded correctly.
func knownProperty(t string) bool {
	switch t {
	case "ispe", "pixi", "av1C", "colr", "irot", "imir", "clap", "auxC", "lsel", "a1op", "a1lx",
		"pasp", "clli", "mdcv", "cclv", "amve":
		return true
	}
	return false
}

func parseProperty(bx box) property {
	p := property{typ: string(bx.typ[:])}
	r := reader{b: bx.payload}
	switch p.typ {
	case "ispe":
		r.fullBox()
		p.width, p.height = r.u32(), r.u32()
	case "pixi":
		r.fullBox()
		n := int(r.u8())
		p.channelBits = r.bytes(n)
	case "av1C":
		b := r.bytes(4)
		if r.ok() {
			if b[0] != 0x81 { // marker 1, version 1
				p.bad = true
				break
			}
			c := &p.av1
			c.profile = b[1] >> 5
			c.highBitdepth = b[2]&0x40 != 0
			c.twelveBit = b[2]&0x20 != 0
			c.mono = b[2]&0x10 != 0
			c.subX = int(b[2] >> 3 & 1)
			c.subY = int(b[2] >> 2 & 1)
			c.chromaSamplePosition = b[2] & 3
			c.configOBUs = r.b
		}
	case "colr":
		switch fourCC(r.bytes(4)) {
		case "nclx":
			p.colr.nclx = true
			p.colr.primaries = r.u16()
			p.colr.transfer = r.u16()
			p.colr.matrix = r.u16()
			p.colr.fullRange = r.u8()&0x80 != 0
		case "rICC", "prof":
			p.colr.icc = true
		}
	case "irot":
		p.angle = r.u8() & 3
	case "imir":
		p.axis = r.u8() & 1
	case "clap":
		for i := range p.clap {
			v := r.u32()
			if i == 4 || i == 6 { // horizOffN, vertOffN are signed
				p.clap[i] = int64(int32(v))
			} else {
				p.clap[i] = int64(v)
			}
		}
	case "auxC":
		r.fullBox()
		p.auxType = r.cstring()
	case "lsel":
		p.layerID = r.u16()
	case "a1op":
		p.opIndex = r.u8()
	}
	if !r.ok() {
		p.bad = true
	}
	return p
}

// isAlphaURN reports whether an auxC aux_type denotes an alpha plane.
func isAlphaURN(s string) bool {
	return s == "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha" || s == "urn:mpeg:hevc:2015:auxid:1"
}

// cropRect computes the clean aperture rectangle of an imgW x imgH image
// (ISO/IEC 14496-12 12.1.4 with the MIAF 7.3.6.7 integer constraints), as
// libavif's avifCropRectFromCleanApertureBox does. ok is false for an
// invalid or non-integer aperture, which is then ignored.
func cropRect(c [8]int64, imgW, imgH int) (x, y, w, h int, ok bool) {
	wN, wD, hN, hD := c[0], c[1], c[2], c[3]
	hoN, hoD, voN, voD := c[4], c[5], c[6], c[7]
	// The unsigned fields are read as uint32; libavif interprets them as
	// int32, so values >= 2^31 are negative there and rejected.
	if wN > 1<<31-1 || wD > 1<<31-1 || hN > 1<<31-1 || hD > 1<<31-1 || hoD > 1<<31-1 || voD > 1<<31-1 {
		return 0, 0, 0, 0, false
	}
	if wD <= 0 || hD <= 0 || hoD <= 0 || voD <= 0 || wN < 0 || hN < 0 {
		return 0, 0, 0, 0, false
	}
	if wN%wD != 0 || hN%hD != 0 {
		return 0, 0, 0, 0, false
	}
	cw, ch := wN/wD, hN/hD
	// left = imgW/2 + horizOff - cw/2, as an exact fraction; all terms
	// fit easily in int64 (numerators < 2^32, denominators < 2^31).
	left, lok := fracInt(int64(imgW)*hoD+2*hoN-cw*hoD, 2*hoD)
	top, tok := fracInt(int64(imgH)*voD+2*voN-ch*voD, 2*voD)
	if !lok || !tok || left < 0 || top < 0 || cw == 0 || ch == 0 {
		return 0, 0, 0, 0, false
	}
	if left+cw > int64(imgW) || top+ch > int64(imgH) {
		return 0, 0, 0, 0, false
	}
	return int(left), int(top), int(cw), int(ch), true
}

// fracInt returns n/d if it is an integer.
func fracInt(n, d int64) (int64, bool) {
	if d == 0 || n%d != 0 {
		return 0, false
	}
	return n / d, true
}
