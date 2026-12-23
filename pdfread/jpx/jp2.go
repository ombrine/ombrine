package jpx

import (
	"bytes"
	"fmt"
)

// JP2 box types.
const (
	boxJP2H = 0x6a703268 // 'jp2h'
	boxIHDR = 0x69686472 // 'ihdr'
	boxCOLR = 0x636f6c72 // 'colr'
	boxPCLR = 0x70636c72 // 'pclr'
	boxCMAP = 0x636d6170 // 'cmap'
	boxCDEF = 0x63646566 // 'cdef'
	boxJP2C = 0x6a703263 // 'jp2c'
	boxJPCH = 0x6a706368 // 'jpch' (JPX codestream header)
	boxJPLH = 0x6a706c68 // 'jplh' (JPX compositing layer header)
	boxRES  = 0x72657320 // 'res '
)

const (
	maxPaletteEntries = 1024
	maxBoxDepth       = 4
)

// palette is a decoded 'pclr' box with entries already scaled to 8 bits.
type palette struct {
	n      int     // number of entries
	cols   int     // number of columns (generated components)
	signed []bool  // per column
	vals   []uint8 // n*cols, row-major
}

type cmapEntry struct {
	comp int // codestream component
	mtyp int // 0 direct, 1 palette
	pcol int // palette column
}

type cdefEntry struct {
	cn, typ, asoc int
}

// container is what Decode needs from the JP2 wrapper (or a raw
// codestream, for which only codestream is set).
type container struct {
	codestream []byte
	isJP2      bool
	haveColr   bool
	meth       int // 1 enumerated, 2/3 ICC
	enumCS     int
	icc        []byte
	pal        *palette
	cmap       []cmapEntry
	cdef       []cdefEntry
}

func be16(b []byte) int { return int(b[0])<<8 | int(b[1]) }
func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

var socSiz = []byte{0xff, 0x4f, 0xff, 0x51}

// parseContainer recognises a raw codestream or a JP2/JPX file and
// extracts the codestream and the colour-related header boxes.
func parseContainer(data []byte) (*container, error) {
	c := &container{}
	if len(data) >= 4 && bytes.Equal(data[:4], socSiz) {
		c.codestream = data
		return c, nil
	}
	if len(data) >= 12 && data[4] == 'j' && data[5] == 'P' {
		c.isJP2 = true
		c.walk(data, 0)
		if c.codestream != nil {
			return c, nil
		}
	}
	// Tolerate junk before the codestream or a damaged box structure:
	// look for SOC+SIZ anywhere.
	if i := bytes.Index(data, socSiz); i >= 0 {
		c.codestream = data[i:]
		return c, nil
	}
	return nil, fmt.Errorf("%w: no JP2 signature or codestream", ErrFormat)
}

// walk iterates over the boxes in b, descending into the header
// superboxes. Damaged lengths end the walk (keeping what was found).
func (c *container) walk(b []byte, depth int) {
	if depth > maxBoxDepth {
		return
	}
	for len(b) >= 8 {
		lbox := uint64(be32(b))
		typ := be32(b[4:])
		hdr := uint64(8)
		switch lbox {
		case 0:
			lbox = uint64(len(b))
		case 1:
			if len(b) < 16 {
				return
			}
			lbox = uint64(be32(b[8:]))<<32 | uint64(be32(b[12:]))
			hdr = 16
		}
		if lbox < hdr {
			if typ == boxJP2C && c.codestream == nil {
				c.codestream = b[hdr:]
			}
			return
		}
		if lbox > uint64(len(b)) {
			lbox = uint64(len(b)) // truncated file: keep what is there
		}
		content := b[hdr:lbox]
		switch typ {
		case boxJP2H, boxJPCH, boxJPLH, boxRES:
			if typ != boxRES {
				c.walk(content, depth+1)
			}
		case boxCOLR:
			c.parseColr(content)
		case boxPCLR:
			if c.pal == nil {
				c.pal = parsePclr(content)
			}
		case boxCMAP:
			if c.cmap == nil {
				for i := 0; i+4 <= len(content) && i < 4*maxCmapChannels; i += 4 {
					c.cmap = append(c.cmap, cmapEntry{be16(content[i:]), int(content[i+2]), int(content[i+3])})
				}
			}
		case boxCDEF:
			if c.cdef == nil && len(content) >= 2 {
				n := be16(content)
				for i := 0; i < n && i < maxCmapChannels && 2+6*i+6 <= len(content); i++ {
					e := content[2+6*i:]
					c.cdef = append(c.cdef, cdefEntry{be16(e), be16(e[2:]), be16(e[4:])})
				}
			}
		case boxJP2C:
			if c.codestream == nil {
				c.codestream = content
			}
		}
		b = b[lbox:]
	}
}

func (c *container) parseColr(b []byte) {
	if c.haveColr || len(b) < 3 {
		return
	}
	switch meth := int(b[0]); meth {
	case 1:
		if len(b) < 7 {
			return
		}
		c.haveColr, c.meth, c.enumCS = true, 1, int(be32(b[3:]))
	case 2, 3:
		if len(b) <= 3 {
			return
		}
		c.haveColr, c.meth = true, meth
		c.icc = append([]byte(nil), b[3:]...)
	}
	// Other (vendor) methods are skipped; a later colr box may apply.
}

func parsePclr(b []byte) *palette {
	if len(b) < 3 {
		return nil
	}
	ne, npc := be16(b), int(b[2])
	if ne < 1 || ne > maxPaletteEntries || npc < 1 || len(b) < 3+npc {
		return nil
	}
	p := &palette{n: ne, cols: npc, signed: make([]bool, npc), vals: make([]uint8, ne*npc)}
	depth := make([]int, npc)
	size := 0
	for i := 0; i < npc; i++ {
		v := b[3+i]
		p.signed[i] = v&0x80 != 0
		depth[i] = int(v&0x7f) + 1
		if depth[i] > 38 {
			return nil
		}
		size += (depth[i] + 7) / 8
	}
	b = b[3+npc:]
	if len(b) < ne*size {
		return nil
	}
	for e := 0; e < ne; e++ {
		for i := 0; i < npc; i++ {
			nb := (depth[i] + 7) / 8
			var v uint64
			for k := 0; k < nb; k++ {
				v = v<<8 | uint64(b[k])
			}
			b = b[nb:]
			d := uint(depth[i])
			v &= 1<<d - 1
			if p.signed[i] {
				v ^= 1 << (d - 1) // two's complement to offset binary
			}
			var o uint64
			if d >= 8 {
				o = v >> (d - 8)
			} else {
				o = (v*255 + (1<<d-1)/2) / (1<<d - 1)
			}
			p.vals[e*npc+i] = uint8(o)
		}
	}
	return p
}
