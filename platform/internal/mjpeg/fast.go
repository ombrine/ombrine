package mjpeg

// Fast path of DecodeI420 for the frames webcams actually send: one
// interleaved baseline (or 8-bit extended sequential) Huffman scan,
// grey or YCbCr with luma sampled 1x1, 2x1 or 2x2 and chroma 1x1. It
// decodes straight into the I420 planes (no intermediate image, no
// allocation per frame), with 9-bit Huffman lookahead tables, a combined
// table for short AC codes, a DC-only IDCT shortcut, and restart
// intervals decoded in parallel (UVC cameras use DRI). The output matches
// the standard-library path (the fallback for everything else) up to the
// rounding of the two IDCTs (at most a level or two).
//
// Untrusted input: tables and sizes are checked before use, every loop
// is bounded by the frame's MCU count (64 coefficients per block), the
// bit reader feeds zeros past the data, and workers recover from panics.

import (
	"bytes"
	"encoding/binary"
	"runtime"
	"sync"
)

const lookBits = 9

// fhuff is a Huffman table with a lookahead of lookBits bits.
type fhuff struct {
	look    [1 << lookBits]uint16 // len<<8 | symbol; len 0: longer code
	fastAC  [1 << lookBits]int16  // AC only: value<<8 | run<<4 | total length; 0: none
	maxcode [18]int32             // largest code of each length, -1 none
	valptr  [17]int32             // vals index of the first code of each length minus that code
	vals    [256]byte
	ok      bool
}

// build fills the table from a DHT definition; false if it is invalid.
func (t *fhuff) build(counts *[16]byte, vals []byte, ac bool) bool {
	*t = fhuff{}
	n := 0
	for _, c := range counts {
		n += int(c)
	}
	if n == 0 || n > 256 || len(vals) < n {
		return false
	}
	copy(t.vals[:], vals[:n])
	code, k := int32(0), 0
	for l := 1; l <= 16; l++ {
		c := int(counts[l-1])
		t.valptr[l] = int32(k) - code
		if c == 0 {
			t.maxcode[l] = -1
		} else {
			for i := 0; i < c; i++ {
				if code >= 1<<uint(l) { // over-subscribed code space
					return false
				}
				if l <= lookBits {
					shift := uint(lookBits - l)
					base := int(code) << shift
					for j := 0; j < 1<<shift; j++ {
						t.look[base+j] = uint16(l)<<8 | uint16(t.vals[k])
					}
				}
				code++
				k++
			}
			t.maxcode[l] = code - 1
		}
		code <<= 1
	}
	t.maxcode[17] = 1 << 30
	if ac {
		for i := range t.look {
			e := t.look[i]
			l := int(e >> 8)
			if l == 0 {
				continue
			}
			rs := int(e & 0xFF)
			run, s := rs>>4, rs&15
			if s == 0 || l+s > lookBits {
				continue
			}
			v := int32(i>>(lookBits-l-s)) & (1<<uint(s) - 1)
			if v < 1<<uint(s-1) {
				v -= 1<<uint(s) - 1
			}
			if v >= -128 && v <= 127 {
				t.fastAC[i] = int16(v)<<8 | int16(run<<4) | int16(l+s)
			}
		}
	}
	t.ok = true
	return true
}

// bitReader reads entropy-coded data: 0xFF00 is a stuffed 0xFF, any
// other marker (or the end) makes it feed zeros.
type bitReader struct {
	data []byte
	pos  int
	acc  uint64 // left-aligned
	n    uint
	end  bool
}

func (b *bitReader) fill() {
	if !b.end && b.pos+8 <= len(b.data) {
		v := binary.BigEndian.Uint64(b.data[b.pos:])
		if x := ^v; (x-0x0101010101010101)&^x&0x8080808080808080 == 0 { // no 0xFF byte
			k := (64 - b.n) >> 3 // whole bytes that fit (n <= 56: k >= 1)
			b.acc |= v >> (64 - 8*k) << (64 - 8*k - b.n)
			b.n += 8 * k
			b.pos += int(k)
			return
		}
	}
	for b.n <= 56 {
		var c byte
		if !b.end {
			if b.pos < len(b.data) {
				c = b.data[b.pos]
				if c != 0xFF {
					b.pos++
				} else if b.pos+1 < len(b.data) && b.data[b.pos+1] == 0 {
					b.pos += 2
				} else {
					b.end, c = true, 0
				}
			} else {
				b.end = true
			}
		}
		b.acc |= uint64(c) << (56 - b.n)
		b.n += 8
	}
}

// decode reads one symbol (-1: invalid code). Needs n >= 16.
func (b *bitReader) decode(t *fhuff) int {
	if e := t.look[b.acc>>(64-lookBits)]; e>>8 != 0 {
		l := uint(e >> 8)
		b.acc <<= l
		b.n -= l
		return int(e & 0xFF)
	}
	for l := uint(lookBits + 1); l <= 16; l++ {
		c := int32(b.acc >> (64 - l))
		if c <= t.maxcode[l] {
			i := t.valptr[l] + c
			if i < 0 || i > 255 {
				return -1
			}
			b.acc <<= l
			b.n -= l
			return int(t.vals[i])
		}
	}
	return -1
}

// extend reads s (1..16) magnitude bits and sign-extends them. Needs n >= s.
func (b *bitReader) extend(s uint) int32 {
	v := int32(b.acc >> (64 - s))
	b.acc <<= s
	b.n -= s
	if v < 1<<(s-1) {
		v -= 1<<s - 1
	}
	return v
}

// unzig maps zigzag order to natural order.
var unzig = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

type fcomp struct {
	id     byte
	h, v   int
	tq     int
	q      *[64]int32 // zigzag order
	dc, ac *fhuff
}

// fastDec is a parsed frame ready for decoding.
type fastDec struct {
	w, h       int
	ncomp      int
	comps      [3]fcomp
	mode       int // 0 grey, 1: 4:4:4, 2: 4:2:2, 3: 4:2:0 (luma h x v = 1x1, 2x1, 2x2)
	mcux, mcuy int
	ri         int // restart interval in MCUs, 0 none
	ecs        []byte
	dst        *Frame
	quant      [4][64]int32
	qok        [4]bool
	dc, ac     [4]fhuff
	starts     []int // restart intervals: start and end offsets in ecs
	ends       []int
	errs       [maxWorkers]error
}

// errFallback means the frame is valid for Scan but not a fast-path
// variant: the standard-library decoder handles it.
type fallbackError struct{}

func (fallbackError) Error() string { return "mjpeg: not a fast-path frame" }

var errFallback error = fallbackError{}

// parseFast reads the headers of a Scan-validated frame (data ends at
// EOI). It returns errFallback for variants the fast path skips.
func (d *fastDec) parse(data []byte) error {
	pos := 2
	sof := false
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return ErrFormat
		}
		m := data[pos+1]
		if m == 0xFF {
			pos++
			continue
		}
		if m == 0x01 || m >= 0xD0 && m <= 0xD7 {
			pos += 2
			continue
		}
		l := int(data[pos+2])<<8 | int(data[pos+3])
		if l < 2 || pos+2+l > len(data) {
			return ErrFormat
		}
		seg := data[pos+4 : pos+2+l]
		switch {
		case m == 0xC0 || m == 0xC1:
			if len(seg) < 6 || seg[0] != 8 {
				return errFallback
			}
			d.h = int(seg[1])<<8 | int(seg[2])
			d.w = int(seg[3])<<8 | int(seg[4])
			d.ncomp = int(seg[5])
			if d.ncomp != 1 && d.ncomp != 3 || len(seg) < 6+3*d.ncomp {
				return errFallback
			}
			for i := 0; i < d.ncomp; i++ {
				c := &d.comps[i]
				c.id = seg[6+3*i]
				c.h, c.v = int(seg[7+3*i]>>4), int(seg[7+3*i]&15)
				tq := int(seg[8+3*i])
				if tq > 3 {
					return errFallback
				}
				c.tq, c.q = tq, &d.quant[tq]
			}
			sof = true
		case m == 0xC4:
			for len(seg) > 0 {
				if len(seg) < 17 {
					return ErrFormat
				}
				tc, th := seg[0]>>4, seg[0]&15
				var counts [16]byte
				copy(counts[:], seg[1:17])
				n := 0
				for _, c := range counts {
					n += int(c)
				}
				if tc > 1 || th > 3 || len(seg) < 17+n {
					return errFallback
				}
				t := &d.dc[th]
				if tc == 1 {
					t = &d.ac[th]
				}
				if !t.build(&counts, seg[17:17+n], tc == 1) {
					return errFallback
				}
				seg = seg[17+n:]
			}
		case m == 0xDB:
			for len(seg) > 0 {
				pq, tq := seg[0]>>4, seg[0]&15
				if pq > 1 || tq > 3 {
					return errFallback
				}
				n := 64 << pq
				if len(seg) < 1+n {
					return ErrFormat
				}
				for k := 0; k < 64; k++ {
					if pq == 0 {
						d.quant[tq][k] = int32(seg[1+k])
					} else {
						d.quant[tq][k] = int32(seg[1+2*k])<<8 | int32(seg[2+2*k])
					}
				}
				d.qok[tq] = true
				seg = seg[1+n:]
			}
		case m == 0xDD:
			if len(seg) < 2 {
				return ErrFormat
			}
			d.ri = int(seg[0])<<8 | int(seg[1])
		case m == 0xEE: // Adobe: possible RGB/CMYK transform
			return errFallback
		case m == 0xDA:
			if !sof {
				return ErrFormat
			}
			return d.parseSOS(seg, data[pos+2+l:])
		}
		pos += 2 + l
	}
	return ErrFormat
}

func (d *fastDec) parseSOS(seg, rest []byte) error {
	if len(seg) < 1 || int(seg[0]) != d.ncomp || len(seg) < 1+2*d.ncomp+3 {
		return errFallback
	}
	for i := 0; i < d.ncomp; i++ {
		c := &d.comps[i]
		if seg[1+2*i] != c.id {
			return errFallback
		}
		td, ta := seg[2+2*i]>>4, seg[2+2*i]&15
		if td > 3 || ta > 3 || !d.dc[td].ok || !d.ac[ta].ok {
			return errFallback
		}
		c.dc, c.ac = &d.dc[td], &d.ac[ta]
		if !d.qok[c.tq] {
			return errFallback
		}
	}
	p := seg[1+2*d.ncomp:]
	if p[0] != 0 || p[1] != 63 || p[2] != 0 {
		return errFallback
	}
	if d.ncomp == 1 {
		d.mode = 0
		d.mcux, d.mcuy = (d.w+7)/8, (d.h+7)/8
	} else {
		if d.comps[1].h != 1 || d.comps[1].v != 1 || d.comps[2].h != 1 || d.comps[2].v != 1 {
			return errFallback
		}
		c := d.comps[0]
		switch {
		case c.h == 1 && c.v == 1:
			d.mode = 1
		case c.h == 2 && c.v == 1:
			d.mode = 2
		case c.h == 2 && c.v == 2:
			d.mode = 3
		default:
			return errFallback
		}
		if c.id == 'R' && d.comps[1].id == 'G' && d.comps[2].id == 'B' {
			return errFallback // image/jpeg treats this as RGB
		}
		d.mcux, d.mcuy = (d.w+8*c.h-1)/(8*c.h), (d.h+8*c.v-1)/(8*c.v)
	}
	d.ecs = rest
	return nil
}

// maxWorkers bounds the goroutines decoding restart intervals of one frame.
const maxWorkers = 4

// decodeFast decodes a Scan-validated frame of the negotiated size into
// dst (planes already sized). errFallback: use the standard library.
func decodeFast(data []byte, dst *Frame) error {
	if dst.fd == nil {
		dst.fd = new(fastDec)
	}
	d := dst.fd
	starts, ends := d.starts, d.ends
	*d = fastDec{starts: starts, ends: ends}
	if err := d.parse(data); err != nil {
		return err
	}
	if d.w != dst.Width || d.h != dst.Height {
		return ErrFormat
	}
	d.dst = dst
	total := d.mcux * d.mcuy
	ri := d.ri
	if ri <= 0 || ri > total {
		ri = total
	}
	n := (total + ri - 1) / ri
	starts, ends, err := intervals(d.ecs, n, d.starts[:0], d.ends[:0])
	if err != nil {
		return err
	}
	d.starts, d.ends = starts, ends
	k := min(runtime.GOMAXPROCS(0), maxWorkers, n/4)
	if k <= 1 {
		return d.run(starts, ends, 0, n, ri, total)
	}
	var wg sync.WaitGroup
	errs := d.errs[:k]
	for i := 0; i < k; i++ {
		a, b := n*i/k, n*(i+1)/k
		wg.Add(1)
		go func(i, a, b int) {
			defer wg.Done()
			defer func() {
				if r := recover(); r != nil {
					errs[i] = ErrFormat
				}
			}()
			errs[i] = d.run(starts, ends, a, b, ri, total)
		}(i, a, b)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// intervals splits the entropy-coded segment at its n-1 restart markers.
// starts and ends are reused (appended to).
func intervals(ecs []byte, n int, starts, ends []int) ([]int, []int, error) {
	starts = append(starts, 0)
	p := 0
	for {
		i := bytes.IndexByte(ecs[p:], 0xFF)
		if i < 0 || p+i+1 >= len(ecs) {
			return nil, nil, ErrFormat
		}
		p += i
		m := ecs[p+1]
		switch {
		case m == 0x00:
			p += 2
			continue
		case m == 0xFF:
			p++
			continue
		case m >= 0xD0 && m <= 0xD7:
			if len(starts) == n {
				return nil, nil, ErrFormat // more intervals than MCUs
			}
			ends = append(ends, p)
			starts = append(starts, p+2)
			p += 2
			continue
		}
		ends = append(ends, p)
		if len(starts) != n {
			return nil, nil, ErrFormat
		}
		return starts, ends, nil
	}
}

// run decodes restart intervals [a, b).
func (d *fastDec) run(starts, ends []int, a, b, ri, total int) error {
	var blk [64]int32
	var tmp [64]byte
	var br bitReader
	for iv := a; iv < b; iv++ {
		br = bitReader{data: d.ecs[starts[iv]:ends[iv]]}
		var pred [3]int32
		m1 := min((iv+1)*ri, total)
		for m := iv * ri; m < m1; m++ {
			mx, my := m%d.mcux, m/d.mcux
			for ci := 0; ci < d.ncomp; ci++ {
				c := &d.comps[ci]
				nh, nv := 1, 1
				if ci == 0 && d.ncomp == 3 {
					nh, nv = c.h, c.v
				}
				for by := 0; by < nv; by++ {
					for bx := 0; bx < nh; bx++ {
						last, ok := br.block(c, &pred[ci], &blk)
						if !ok {
							return ErrFormat
						}
						if ci == 0 {
							d.storeLuma(&blk, last, (mx*nh+bx)*8, (my*nv+by)*8, &tmp)
						} else {
							d.storeChroma(ci, &blk, last, mx, my, &tmp)
						}
					}
				}
			}
		}
	}
	return nil
}

// block decodes one block into blk (natural order, dequantized). last is
// the zigzag index of the last coefficient set (0: every AC is zero).
func (br *bitReader) block(c *fcomp, pred *int32, blk *[64]int32) (last int, ok bool) {
	*blk = [64]int32{}
	q := c.q
	if br.n < 32 {
		br.fill()
	}
	s := br.decode(c.dc)
	if s < 0 || s > 16 {
		return 0, false
	}
	if s > 0 {
		*pred += br.extend(uint(s))
	}
	blk[0] = *pred * q[0]
	ac := c.ac
	for k := 1; k < 64; {
		if br.n < 32 {
			br.fill()
		}
		if f := ac.fastAC[br.acc>>(64-lookBits)]; f != 0 {
			k += int(f>>4) & 15
			l := uint(f & 15)
			br.acc <<= l
			br.n -= l
			if k > 63 {
				return 0, false
			}
			blk[unzig[k]] = int32(f>>8) * q[k]
			last = k
			k++
			continue
		}
		rs := br.decode(ac)
		if rs < 0 {
			return 0, false
		}
		r, s := rs>>4, uint(rs&15)
		if s == 0 {
			if r != 15 {
				break // EOB
			}
			k += 16
			continue
		}
		k += r
		if k > 63 {
			return 0, false
		}
		blk[unzig[k]] = br.extend(s) * q[k]
		last = k
		k++
	}
	return last, true
}

// storeLuma writes a luma block at pixel (x, y), clipped to the frame.
func (d *fastDec) storeLuma(blk *[64]int32, last int, x, y int, tmp *[64]byte) {
	dcOnly := last == 0
	f := d.dst
	if x+8 <= d.w && y+8 <= d.h {
		if dcOnly {
			fillBlock(f.Y[y*f.YStride+x:], f.YStride, dcValue(blk[0]))
		} else {
			idct(blk, f.Y[y*f.YStride+x:], f.YStride, last)
		}
		return
	}
	if x >= d.w || y >= d.h {
		return
	}
	d.toTmp(blk, last, tmp)
	for r := 0; r < 8 && y+r < d.h; r++ {
		copy(f.Y[(y+r)*f.YStride+x:(y+r)*f.YStride+min(x+8, d.w)], tmp[r*8:])
	}
}

func (d *fastDec) toTmp(blk *[64]int32, last int, tmp *[64]byte) {
	dcOnly := last == 0
	if dcOnly {
		fillBlock(tmp[:], 8, dcValue(blk[0]))
	} else {
		idct(blk, tmp[:], 8, last)
	}
}

// storeChroma writes the chroma block of MCU (mx, my) into the 4:2:0
// plane of component ci, averaging as ycbcrToI420 does.
func (d *fastDec) storeChroma(ci int, blk *[64]int32, last int, mx, my int, tmp *[64]byte) {
	dcOnly := last == 0
	f := d.dst
	p := f.U
	if ci == 2 {
		p = f.V
	}
	cs := f.CStride
	cw, ch := cs, (d.h+1)/2
	switch d.mode {
	case 3: // 4:2:0: the block is the I420 chroma block
		x, y := mx*8, my*8
		if x+8 <= cw && y+8 <= ch {
			if dcOnly {
				fillBlock(p[y*cs+x:], cs, dcValue(blk[0]))
			} else {
				idct(blk, p[y*cs+x:], cs, last)
			}
			return
		}
		if x >= cw || y >= ch {
			return
		}
		d.toTmp(blk, last, tmp)
		for r := 0; r < 8 && y+r < ch; r++ {
			copy(p[(y+r)*cs+x:(y+r)*cs+min(x+8, cw)], tmp[r*8:])
		}
	case 2: // 4:2:2: average vertical pairs (8 x 8 -> 8 x 4)
		x, y := mx*8, my*4
		if x >= cw || y >= ch {
			return
		}
		if dcOnly {
			v := dcValue(blk[0])
			for r := 0; r < 4 && y+r < ch; r++ {
				row := p[(y+r)*cs+x : (y+r)*cs+min(x+8, cw)]
				for i := range row {
					row[i] = v
				}
			}
			return
		}
		idct(blk, tmp[:], 8, last)
		for r := 0; r < 4 && y+r < ch; r++ {
			r0, r1 := 2*r, 2*r+1
			if my*8+r1 >= d.h {
				r1 = r0
			}
			a, b := tmp[r0*8:r0*8+8], tmp[r1*8:r1*8+8]
			row := p[(y+r)*cs+x : (y+r)*cs+min(x+8, cw)]
			for i := range row {
				row[i] = byte((int(a[i]) + int(b[i]) + 1) >> 1)
			}
		}
	case 1: // 4:4:4: average 2 x 2 (8 x 8 -> 4 x 4)
		x, y := mx*4, my*4
		if x >= cw || y >= ch {
			return
		}
		d.toTmp(blk, last, tmp)
		for r := 0; r < 4 && y+r < ch; r++ {
			r0, r1 := 2*r, 2*r+1
			if my*8+r1 >= d.h {
				r1 = r0
			}
			row := p[(y+r)*cs+x : (y+r)*cs+min(x+4, cw)]
			for i := range row {
				x0, x1 := 2*i, 2*i+1
				if mx*8+x1 >= d.w {
					x1 = x0
				}
				row[i] = byte((int(tmp[r0*8+x0]) + int(tmp[r0*8+x1]) + int(tmp[r1*8+x0]) + int(tmp[r1*8+x1]) + 2) >> 2)
			}
		}
	}
}

// dcValue is the pixel value of a block whose AC coefficients are all
// zero (what idct computes for it).
func dcValue(dc int32) byte {
	return clampPix((dc + 4) >> 3)
}

func clampPix(v int32) byte {
	return byte(min(max(v+128, 0), 255))
}

func fillBlock(dst []byte, stride int, v byte) {
	for r := 0; r < 8; r++ {
		row := dst[r*stride : r*stride+8]
		for i := range row {
			row[i] = v
		}
	}
}

// IDCT constants: 2048*sqrt(2)*cos(k*pi/16) (Chen-Wang integer IDCT).
const (
	w1    = 2841
	w2    = 2676
	w3    = 2408
	w5    = 1609
	w6    = 1108
	w7    = 565
	w1pw7 = w1 + w7
	w1mw7 = w1 - w7
	w2pw6 = w2 + w6
	w2mw6 = w2 - w6
	w3pw5 = w3 + w5
	w3mw5 = w3 - w5
	r2    = 181 // 256/sqrt(2)
)

// idct inverts the dequantized coefficients in s (natural order, changed
// in place) and writes the clamped pixels to dst with the given stride:
// the integer Chen-Wang IDCT (accurate to IEEE 1180), columns first so
// that the second pass writes whole output rows. Coefficients of 8-bit
// frames cannot overflow it; anything else wraps without panicking.
// last is the zigzag index of the last nonzero coefficient: up to 9 only
// the top-left 4x4 coefficients are set and idctLow does the same
// arithmetic without the zero terms.
func idct(s *[64]int32, dst []byte, stride int, last int) {
	if last <= 9 {
		idctLow(s, dst, stride)
		return
	}
	for x := 0; x < 8; x++ {
		if s[8+x] == 0 && s[16+x] == 0 && s[24+x] == 0 && s[32+x] == 0 && s[40+x] == 0 && s[48+x] == 0 && s[56+x] == 0 {
			dc := s[x] << 3
			s[x], s[8+x], s[16+x], s[24+x], s[32+x], s[40+x], s[48+x], s[56+x] = dc, dc, dc, dc, dc, dc, dc, dc
			continue
		}
		x0 := (s[x] << 11) + 128
		x1 := s[32+x] << 11
		x2, x3, x4, x5, x6, x7 := s[48+x], s[16+x], s[8+x], s[56+x], s[40+x], s[24+x]
		x8 := w7 * (x4 + x5)
		x4 = x8 + w1mw7*x4
		x5 = x8 - w1pw7*x5
		x8 = w3 * (x6 + x7)
		x6 = x8 - w3mw5*x6
		x7 = x8 - w3pw5*x7
		x8 = x0 + x1
		x0 -= x1
		x1 = w6 * (x3 + x2)
		x2 = x1 - w2pw6*x2
		x3 = x1 + w2mw6*x3
		x1 = x4 + x6
		x4 -= x6
		x6 = x5 + x7
		x5 -= x7
		x7 = x8 + x3
		x8 -= x3
		x3 = x0 + x2
		x0 -= x2
		x2 = (r2*(x4+x5) + 128) >> 8
		x4 = (r2*(x4-x5) + 128) >> 8
		s[x] = (x7 + x1) >> 8
		s[8+x] = (x3 + x2) >> 8
		s[16+x] = (x0 + x4) >> 8
		s[24+x] = (x8 + x6) >> 8
		s[32+x] = (x8 - x6) >> 8
		s[40+x] = (x0 - x4) >> 8
		s[48+x] = (x3 - x2) >> 8
		s[56+x] = (x7 - x1) >> 8
	}
	for y := 0; y < 8; y++ {
		r := s[y*8 : y*8+8 : y*8+8]
		o := dst[y*stride : y*stride+8 : y*stride+8]
		if r[1] == 0 && r[2] == 0 && r[3] == 0 && r[4] == 0 && r[5] == 0 && r[6] == 0 && r[7] == 0 {
			v := clampPix(((r[0] << 8) + 8192) >> 14)
			o[0], o[1], o[2], o[3], o[4], o[5], o[6], o[7] = v, v, v, v, v, v, v, v
			continue
		}
		y0 := (r[0] << 8) + 8192
		y1 := r[4] << 8
		y2, y3, y4, y5, y6, y7 := r[6], r[2], r[1], r[7], r[5], r[3]
		y8 := w7*(y4+y5) + 4
		y4 = (y8 + w1mw7*y4) >> 3
		y5 = (y8 - w1pw7*y5) >> 3
		y8 = w3*(y6+y7) + 4
		y6 = (y8 - w3mw5*y6) >> 3
		y7 = (y8 - w3pw5*y7) >> 3
		y8 = y0 + y1
		y0 -= y1
		y1 = w6*(y3+y2) + 4
		y2 = (y1 - w2pw6*y2) >> 3
		y3 = (y1 + w2mw6*y3) >> 3
		y1 = y4 + y6
		y4 -= y6
		y6 = y5 + y7
		y5 -= y7
		y7 = y8 + y3
		y8 -= y3
		y3 = y0 + y2
		y0 -= y2
		y2 = (r2*(y4+y5) + 128) >> 8
		y4 = (r2*(y4-y5) + 128) >> 8
		o[0] = clampPix((y7 + y1) >> 14)
		o[1] = clampPix((y3 + y2) >> 14)
		o[2] = clampPix((y0 + y4) >> 14)
		o[3] = clampPix((y8 + y6) >> 14)
		o[4] = clampPix((y8 - y6) >> 14)
		o[5] = clampPix((y0 - y4) >> 14)
		o[6] = clampPix((y3 - y2) >> 14)
		o[7] = clampPix((y7 - y1) >> 14)
	}
}

// idctLow is idct for blocks whose coefficients outside the top-left 4x4
// are zero (zigzag indices 0-9): the terms of the zero inputs are dropped,
// the results are the same.
func idctLow(s *[64]int32, dst []byte, stride int) {
	for x := 0; x < 4; x++ { // columns 4-7 are zero and stay zero
		if s[8+x] == 0 && s[16+x] == 0 && s[24+x] == 0 {
			dc := s[x] << 3
			s[x], s[8+x], s[16+x], s[24+x], s[32+x], s[40+x], s[48+x], s[56+x] = dc, dc, dc, dc, dc, dc, dc, dc
			continue
		}
		x0 := (s[x] << 11) + 128
		x3, x4, x7 := s[16+x], s[8+x], s[24+x]
		x5 := w7 * x4
		x4 = w1 * x4
		x6 := w3 * x7
		x7 = -w5 * x7
		x8 := x0
		x2 := w6 * x3
		x3 = w2 * x3
		x1 := x4 + x6
		x4 -= x6
		x6 = x5 + x7
		x5 -= x7
		x7 = x8 + x3
		x8 -= x3
		x3 = x0 + x2
		x0 -= x2
		x2 = (r2*(x4+x5) + 128) >> 8
		x4 = (r2*(x4-x5) + 128) >> 8
		s[x] = (x7 + x1) >> 8
		s[8+x] = (x3 + x2) >> 8
		s[16+x] = (x0 + x4) >> 8
		s[24+x] = (x8 + x6) >> 8
		s[32+x] = (x8 - x6) >> 8
		s[40+x] = (x0 - x4) >> 8
		s[48+x] = (x3 - x2) >> 8
		s[56+x] = (x7 - x1) >> 8
	}
	for y := 0; y < 8; y++ {
		r := s[y*8 : y*8+4 : y*8+4]
		o := dst[y*stride : y*stride+8 : y*stride+8]
		if r[1] == 0 && r[2] == 0 && r[3] == 0 {
			v := clampPix(((r[0] << 8) + 8192) >> 14)
			o[0], o[1], o[2], o[3], o[4], o[5], o[6], o[7] = v, v, v, v, v, v, v, v
			continue
		}
		y0 := (r[0] << 8) + 8192
		y3, y4, y7 := r[2], r[1], r[3]
		y8 := w7*y4 + 4
		y5 := y8 >> 3
		y4 = (y8 + w1mw7*y4) >> 3
		y8 = w3*y7 + 4
		y6 := y8 >> 3
		y7 = (y8 - w3pw5*y7) >> 3
		y8 = y0
		y1 := w6*y3 + 4
		y2 := y1 >> 3
		y3 = (y1 + w2mw6*y3) >> 3
		y1 = y4 + y6
		y4 -= y6
		y6 = y5 + y7
		y5 -= y7
		y7 = y8 + y3
		y8 -= y3
		y3 = y0 + y2
		y0 -= y2
		y2 = (r2*(y4+y5) + 128) >> 8
		y4 = (r2*(y4-y5) + 128) >> 8
		o[0] = clampPix((y7 + y1) >> 14)
		o[1] = clampPix((y3 + y2) >> 14)
		o[2] = clampPix((y0 + y4) >> 14)
		o[3] = clampPix((y8 + y6) >> 14)
		o[4] = clampPix((y8 - y6) >> 14)
		o[5] = clampPix((y0 - y4) >> 14)
		o[6] = clampPix((y3 - y2) >> 14)
		o[7] = clampPix((y7 - y1) >> 14)
	}
}
