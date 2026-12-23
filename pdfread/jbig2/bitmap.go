package jbig2

// bitmap is a bilevel image packed MSB-first, one bit per pixel, rows padded
// to whole bytes; bit value 1 is black (foreground), as in T.88.
type bitmap struct {
	w, h   int
	stride int
	data   []byte
}

// Combination operators (T.88 7.4.1.5, 7.4.3.1.1 and 7.4.5.1.1).
const (
	opOR = iota
	opAND
	opXOR
	opXNOR
	opREPLACE
)

func (b *bitmap) get(x, y int) int {
	if x < 0 || y < 0 || x >= b.w || y >= b.h {
		return 0
	}
	return int(b.data[y*b.stride+x>>3]>>(7-uint(x&7))) & 1
}

func (b *bitmap) set(x, y int) {
	b.data[y*b.stride+x>>3] |= 0x80 >> uint(x&7)
}

func (b *bitmap) row(y int) []byte {
	return b.data[y*b.stride : (y+1)*b.stride]
}

// fill sets every pixel to v (0 or 1).
func (b *bitmap) fill(v int) {
	c := byte(0)
	if v != 0 {
		c = 0xff
	}
	for i := range b.data {
		b.data[i] = c
	}
}

// clearPadding zeroes the unused bits at the end of every row.
func (b *bitmap) clearPadding() {
	if b.w&7 == 0 || b.stride == 0 {
		return
	}
	m := byte(0xff) << uint(8-b.w&7)
	for y := 0; y < b.h; y++ {
		b.data[y*b.stride+b.stride-1] &= m
	}
}

// srcByte returns the 8 source bits starting at bit offset off of row
// (off may be negative; bits outside the row read as 0).
func srcByte(row []byte, off int) byte {
	if off >= 0 {
		i := off >> 3
		sh := uint(off & 7)
		var v byte
		if i < len(row) {
			v = row[i] << sh
		}
		if sh != 0 && i+1 < len(row) {
			v |= row[i+1] >> (8 - sh)
		}
		return v
	}
	if off <= -8 || len(row) == 0 {
		return 0
	}
	return row[0] >> uint(-off)
}

func combineByte(d, s byte, op int) byte {
	switch op {
	case opOR:
		return d | s
	case opAND:
		return d & s
	case opXOR:
		return d ^ s
	case opXNOR:
		return ^(d ^ s)
	default:
		return s
	}
}

// compose combines src into dst with its top-left corner at (x, y), using
// combination operator op; pixels falling outside dst are clipped. It
// returns the number of byte operations performed (for work accounting).
func compose(dst, src *bitmap, x, y, op int) int64 {
	if src.w <= 0 || src.h <= 0 || dst.w <= 0 || dst.h <= 0 {
		return 1
	}
	// Clip in 64-bit to avoid overflow with hostile offsets.
	x0, x1 := int64(x), int64(x)+int64(src.w)
	if x0 < 0 {
		x0 = 0
	}
	if x1 > int64(dst.w) {
		x1 = int64(dst.w)
	}
	y0, y1 := int64(y), int64(y)+int64(src.h)
	if y0 < 0 {
		y0 = 0
	}
	if y1 > int64(dst.h) {
		y1 = int64(dst.h)
	}
	if x0 >= x1 || y0 >= y1 {
		return 1
	}
	dx0, dx1 := int(x0), int(x1) // destination pixel range [dx0, dx1)
	b0, b1 := dx0>>3, (dx1-1)>>3
	var ops int64
	for dy := int(y0); dy < int(y1); dy++ {
		srow := src.row(dy - y)
		drow := dst.data[dy*dst.stride : (dy+1)*dst.stride]
		for db := b0; db <= b1; db++ {
			lo, hi := db*8, db*8+8
			if lo < dx0 {
				lo = dx0
			}
			if hi > dx1 {
				hi = dx1
			}
			mask := byte(0xff>>uint(lo-db*8)) & byte(0xff<<uint(db*8+8-hi))
			s := srcByte(srow, db*8-x)
			d := drow[db]
			drow[db] = d&^mask | combineByte(d, s, op)&mask
		}
		ops += int64(b1 - b0 + 2)
	}
	return ops
}

// sub returns a copy of the w x h area of b at (x, y); pixels outside b are 0.
func (b *bitmap) subInto(dst *bitmap, x, y int) {
	dst.fill(0)
	tmp := *b
	// Compose b into dst shifted by (-x, -y) with REPLACE.
	compose(dst, &tmp, -x, -y, opREPLACE)
}
