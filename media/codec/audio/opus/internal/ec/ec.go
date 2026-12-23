// Package ec is the Opus range decoder (RFC 6716 section 4.1), a port of
// libopus celt/entdec.c, entcode.c and laplace.c.
//
// Copyright (c) 2001-2011 Timothy B. Terriberry
// Copyright (c) 2008-2009 Xiph.Org Foundation
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).
//
// The decoder never reads outside its buffer: past the end it reads zero
// bytes, as libopus does, so every method terminates on any input.
package ec

import "math/bits"

const (
	symBits   = 8
	codeBits  = 32
	symMax    = 1<<symBits - 1
	codeTop   = uint32(1) << (codeBits - 1)
	codeBot   = codeTop >> symBits
	codeExtra = (codeBits-2)%symBits + 1
	windowSz  = 32
	uintBits  = 8
	// BitRes is the fractional resolution of TellFrac (1/8 bit).
	BitRes = 3
)

// Decoder is a range decoder over one buffer.
type Decoder struct {
	buf        []byte
	storage    uint32
	endOffs    uint32
	endWindow  uint32
	nendBits   int
	nbitsTotal int
	offs       uint32
	rng        uint32
	val        uint32
	ext        uint32
	rem        int
	err        bool
}

// Init starts decoding buf.
func (d *Decoder) Init(buf []byte) {
	*d = Decoder{buf: buf, storage: uint32(len(buf))}
	d.nbitsTotal = codeBits + 1 - ((codeBits-codeExtra)/symBits)*symBits
	d.rng = 1 << codeExtra
	d.rem = d.readByte()
	d.val = d.rng - 1 - uint32(d.rem>>(symBits-codeExtra))
	d.normalize()
}

// Storage returns the buffer size in bytes.
func (d *Decoder) Storage() uint32 { return d.storage }

// SetStorage shrinks the buffer (used when CELT ignores trailing bytes, as
// celt_decode_with_ec's dec->storage adjustments do).
func (d *Decoder) SetStorage(n uint32) {
	if n <= uint32(len(d.buf)) {
		d.storage = n
	}
}

// Buffer returns the underlying buffer.
func (d *Decoder) Buffer() []byte { return d.buf }

// Err reports whether a decoding error was flagged (ec_get_error).
func (d *Decoder) Err() bool { return d.err }

// SetErr flags an error.
func (d *Decoder) SetErr() { d.err = true }

// Rng returns the current range (the final range after decoding a frame).
func (d *Decoder) Rng() uint32 { return d.rng }

// Offs returns the number of range-coder bytes consumed.
func (d *Decoder) Offs() uint32 { return d.offs }

func (d *Decoder) readByte() int {
	if d.offs < d.storage {
		b := d.buf[d.offs]
		d.offs++
		return int(b)
	}
	return 0
}

func (d *Decoder) readByteFromEnd() int {
	if d.endOffs < d.storage {
		d.endOffs++
		return int(d.buf[d.storage-d.endOffs])
	}
	return 0
}

func (d *Decoder) normalize() {
	for d.rng <= codeBot {
		d.nbitsTotal += symBits
		d.rng <<= symBits
		sym := d.rem
		d.rem = d.readByte()
		sym = (sym<<symBits | d.rem) >> (symBits - codeExtra)
		d.val = ((d.val << symBits) + (symMax &^ uint32(sym))) & (codeTop - 1)
	}
}

// Decode returns the cumulative frequency of the next symbol for a total
// frequency ft (ec_decode); Update must follow.
func (d *Decoder) Decode(ft uint32) uint32 {
	if ft == 0 {
		ft = 1
	}
	d.ext = d.rng / ft
	if d.ext == 0 {
		d.ext = 1
		d.err = true
	}
	s := d.val / d.ext
	return ft - min(s+1, ft)
}

// DecodeBin is Decode with ft = 1<<bits.
func (d *Decoder) DecodeBin(nbits uint) uint32 {
	d.ext = d.rng >> nbits
	if d.ext == 0 {
		d.ext = 1
		d.err = true
	}
	s := d.val / d.ext
	return (1 << nbits) - min(s+1, 1<<nbits)
}

// Update advances past the symbol with cumulative frequencies [fl, fh) of ft.
func (d *Decoder) Update(fl, fh, ft uint32) {
	s := d.ext * (ft - fh)
	d.val -= s
	if fl > 0 {
		d.rng = d.ext * (fh - fl)
	} else {
		d.rng -= s
	}
	d.normalize()
}

// BitLogp decodes a bit whose probability of being 1 is 1/(1<<logp).
func (d *Decoder) BitLogp(logp uint) bool {
	r := d.rng
	v := d.val
	s := r >> logp
	ret := v < s
	if !ret {
		d.val = v - s
		d.rng = r - s
	} else {
		d.rng = s
	}
	d.normalize()
	return ret
}

// ICDF decodes a symbol with an "inverse" CDF table (8-bit entries,
// decreasing, last entry 0) of total 1<<ftb.
func (d *Decoder) ICDF(icdf []uint8, ftb uint) int {
	s := d.rng
	v := d.val
	r := s >> ftb
	ret := -1
	var t uint32
	for {
		t = s
		ret++
		if ret >= len(icdf) {
			// Malformed table: tables always end with 0, so this is
			// unreachable for the built-in ones.
			s = 0
			ret = len(icdf) - 1
			break
		}
		s = r * uint32(icdf[ret])
		if v >= s {
			break
		}
	}
	d.val = v - s
	d.rng = t - s
	d.normalize()
	return ret
}

// ICDF16 is ICDF with 16-bit table entries.
func (d *Decoder) ICDF16(icdf []uint16, ftb uint) int {
	s := d.rng
	v := d.val
	r := s >> ftb
	ret := -1
	var t uint32
	for {
		t = s
		ret++
		if ret >= len(icdf) {
			s = 0
			ret = len(icdf) - 1
			break
		}
		s = r * uint32(icdf[ret])
		if v >= s {
			break
		}
	}
	d.val = v - s
	d.rng = t - s
	d.normalize()
	return ret
}

func ilog(x uint32) int { return bits.Len32(x) }

// Uint decodes a uniform integer in [0, ft) (ft > 1).
func (d *Decoder) Uint(ft uint32) uint32 {
	if ft <= 1 {
		return 0
	}
	ft--
	ftb := ilog(ft)
	if ftb > uintBits {
		ftb -= uintBits
		f := (ft >> uint(ftb)) + 1
		s := d.Decode(f)
		d.Update(s, s+1, f)
		t := s<<uint(ftb) | d.Bits(uint(ftb))
		if t <= ft {
			return t
		}
		d.err = true
		return ft
	}
	ft++
	s := d.Decode(ft)
	d.Update(s, s+1, ft)
	return s
}

// Bits reads raw bits from the end of the buffer (nbits <= 25).
func (d *Decoder) Bits(nbits uint) uint32 {
	window := d.endWindow
	available := d.nendBits
	if uint(available) < nbits {
		for {
			window |= uint32(d.readByteFromEnd()) << uint(available)
			available += symBits
			if available > windowSz-symBits {
				break
			}
		}
	}
	ret := window & (1<<nbits - 1)
	window >>= nbits
	available -= int(nbits)
	d.endWindow = window
	d.nendBits = available
	d.nbitsTotal += int(nbits)
	return ret
}

// AddBits adjusts the consumed-bit count by n (may be negative), as
// celt_decode_with_ec's silence path does with dec->nbits_total.
func (d *Decoder) AddBits(n int) { d.nbitsTotal += n }

// Tell returns the number of bits used so far (rounded up).
func (d *Decoder) Tell() int { return d.nbitsTotal - ilog(d.rng) }

var tellCorrection = [8]uint32{35733, 38967, 42495, 46340, 50535, 55109, 60097, 65535}

// TellFrac returns the bits used so far in 1/8 bit units.
func (d *Decoder) TellFrac() uint32 {
	nbits := uint32(d.nbitsTotal) << BitRes
	l := ilog(d.rng)
	r := d.rng >> uint(l-16)
	b := (r >> 12) - 8
	if r > tellCorrection[b&7] {
		b++
	}
	return nbits - (uint32(l)<<3 + b)
}

const (
	laplaceLogMinP = 0
	laplaceMinP    = 1 << laplaceLogMinP
	laplaceNMin    = 16
)

func laplaceGetFreq1(fs0 uint32, decay int) uint32 {
	ft := 32768 - laplaceMinP*(2*laplaceNMin) - fs0
	return ft * uint32(16384-decay) >> 15
}

// Laplace decodes a Laplace-distributed value (ec_laplace_decode).
func (d *Decoder) Laplace(fs uint32, decay int) int {
	val := 0
	fm := d.DecodeBin(15)
	fl := uint32(0)
	if fm >= fs {
		val++
		fl = fs
		fs = laplaceGetFreq1(fs, decay) + laplaceMinP
		for fs > laplaceMinP && fm >= fl+2*fs {
			fs *= 2
			fl += fs
			fs = uint32((int64(fs-2*laplaceMinP) * int64(decay)) >> 15)
			fs += laplaceMinP
			val++
		}
		if fs <= laplaceMinP {
			di := (fm - fl) >> (laplaceLogMinP + 1)
			val += int(di)
			fl += 2 * di * laplaceMinP
		}
		if fm < fl+fs {
			val = -val
		} else {
			fl += fs
		}
	}
	// Hostile streams cannot break these (fm < 32768 always), but keep the
	// update well formed.
	if fl >= 32768 {
		fl = 32767
	}
	fh := min(fl+fs, 32768)
	if fh <= fl {
		fh = fl + 1
	}
	d.Update(fl, fh, 32768)
	return val
}
