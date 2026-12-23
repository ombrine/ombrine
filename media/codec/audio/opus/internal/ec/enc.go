// Range encoder: a port of libopus celt/entenc.c and the encoder half of
// celt/laplace.c.
//
// Copyright (c) 2001-2011 Timothy B. Terriberry
// Copyright (c) 2008-2009 Xiph.Org Foundation
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package ec

const (
	codeShift = codeBits - symBits - 1
	uintBitsE = 8
)

// Encoder is a range encoder writing into a fixed buffer. Writing past the
// buffer sets an error flag (Err) instead of panicking, as libopus does.
type Encoder struct {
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

// Init starts encoding into buf (ec_enc_init); the packet may use all of
// len(buf) bytes.
func (e *Encoder) Init(buf []byte) {
	*e = Encoder{
		buf:        buf,
		storage:    uint32(len(buf)),
		nbitsTotal: codeBits + 1,
		rng:        codeTop,
		rem:        -1,
	}
}

// Err reports whether the buffer overflowed (ec_get_error).
func (e *Encoder) Err() bool { return e.err }

// Rng returns the current range (the final range after Done).
func (e *Encoder) Rng() uint32 { return e.rng }

// Storage returns the buffer size in bytes.
func (e *Encoder) Storage() uint32 { return e.storage }

// Offs returns the number of range-coder bytes written from the front.
func (e *Encoder) Offs() uint32 { return e.offs }

// Buffer returns the whole output buffer.
func (e *Encoder) Buffer() []byte { return e.buf }

// RangeBytes returns ec_range_bytes (bytes written from the front).
func (e *Encoder) RangeBytes() int { return int(e.offs) }

func (e *Encoder) writeByte(v uint32) {
	if e.offs+e.endOffs >= e.storage {
		e.err = true
		return
	}
	e.buf[e.offs] = byte(v)
	e.offs++
}

func (e *Encoder) writeByteAtEnd(v uint32) {
	if e.offs+e.endOffs >= e.storage {
		e.err = true
		return
	}
	e.endOffs++
	e.buf[e.storage-e.endOffs] = byte(v)
}

func (e *Encoder) carryOut(c int) {
	if c != symMax {
		carry := c >> symBits
		if e.rem >= 0 {
			e.writeByte(uint32(e.rem + carry))
		}
		if e.ext > 0 {
			sym := uint32(symMax+carry) & symMax
			for ; e.ext > 0; e.ext-- {
				e.writeByte(sym)
			}
		}
		e.rem = c & symMax
	} else {
		e.ext++
	}
}

func (e *Encoder) normalize() {
	for e.rng <= codeBot {
		e.carryOut(int(e.val >> codeShift))
		e.val = (e.val << symBits) & (codeTop - 1)
		e.rng <<= symBits
		e.nbitsTotal += symBits
	}
}

// Encode codes the symbol with cumulative frequencies [fl, fh) of ft.
func (e *Encoder) Encode(fl, fh, ft uint32) {
	r := e.rng / ft
	if fl > 0 {
		e.val += e.rng - r*(ft-fl)
		e.rng = r * (fh - fl)
	} else {
		e.rng -= r * (ft - fh)
	}
	e.normalize()
}

// EncodeBin is Encode with ft = 1<<bits.
func (e *Encoder) EncodeBin(fl, fh uint32, nbits uint) {
	r := e.rng >> nbits
	if fl > 0 {
		e.val += e.rng - r*((1<<nbits)-fl)
		e.rng = r * (fh - fl)
	} else {
		e.rng -= r * ((1 << nbits) - fh)
	}
	e.normalize()
}

// BitLogp codes a bit whose probability of being 1 is 1/(1<<logp).
func (e *Encoder) BitLogp(val bool, logp uint) {
	r := e.rng
	l := e.val
	s := r >> logp
	r -= s
	if val {
		e.val = l + r
		e.rng = s
	} else {
		e.rng = r
	}
	e.normalize()
}

// ICDF codes symbol s with an inverse CDF table of total 1<<ftb.
func (e *Encoder) ICDF(s int, icdf []uint8, ftb uint) {
	r := e.rng >> ftb
	if s > 0 {
		e.val += e.rng - r*uint32(icdf[s-1])
		e.rng = r * uint32(icdf[s-1]-icdf[s])
	} else {
		e.rng -= r * uint32(icdf[s])
	}
	e.normalize()
}

// ICDF16 is ICDF with 16-bit table entries.
func (e *Encoder) ICDF16(s int, icdf []uint16, ftb uint) {
	r := e.rng >> ftb
	if s > 0 {
		e.val += e.rng - r*uint32(icdf[s-1])
		e.rng = r * uint32(icdf[s-1]-icdf[s])
	} else {
		e.rng -= r * uint32(icdf[s])
	}
	e.normalize()
}

// Uint codes fl uniformly in [0, ft) (ft > 1).
func (e *Encoder) Uint(fl, ft uint32) {
	if ft <= 1 {
		return
	}
	ft--
	ftb := ilog(ft)
	if ftb > uintBitsE {
		ftb -= uintBitsE
		f := (ft >> uint(ftb)) + 1
		s := fl >> uint(ftb)
		e.Encode(s, s+1, f)
		e.Bits(fl&(1<<uint(ftb)-1), uint(ftb))
	} else {
		e.Encode(fl, fl+1, ft+1)
	}
}

// Bits writes nbits raw bits (nbits <= 25) to the end of the buffer.
func (e *Encoder) Bits(fl uint32, nbits uint) {
	window := e.endWindow
	used := e.nendBits
	if used+int(nbits) > windowSz {
		for {
			e.writeByteAtEnd(window & symMax)
			window >>= symBits
			used -= symBits
			if used < symBits {
				break
			}
		}
	}
	window |= fl << uint(used)
	used += int(nbits)
	e.endWindow = window
	e.nendBits = used
	e.nbitsTotal += int(nbits)
}

// PatchInitialBits overwrites the first nbits (<= 8) bits of the stream.
func (e *Encoder) PatchInitialBits(val uint32, nbits uint) {
	shift := symBits - nbits
	mask := uint32((1<<nbits)-1) << shift
	switch {
	case e.offs > 0:
		e.buf[0] = byte((uint32(e.buf[0]) &^ mask) | val<<shift)
	case e.rem >= 0:
		e.rem = int((uint32(e.rem) &^ mask) | val<<shift)
	case e.rng <= codeTop>>nbits:
		e.val = (e.val &^ (mask << codeShift)) | val<<(codeShift+shift)
	default:
		e.err = true
	}
}

// Shrink reduces the buffer to size bytes, moving the raw bits written at
// the end (ec_enc_shrink).
func (e *Encoder) Shrink(size uint32) {
	if e.offs+e.endOffs > size || size > e.storage {
		e.err = true
		return
	}
	copy(e.buf[size-e.endOffs:size], e.buf[e.storage-e.endOffs:e.storage])
	e.storage = size
}

// Tell returns the number of bits used so far (rounded up).
func (e *Encoder) Tell() int { return e.nbitsTotal - ilog(e.rng) }

// TellFrac returns the bits used so far in 1/8 bit units.
func (e *Encoder) TellFrac() uint32 {
	nbits := uint32(e.nbitsTotal) << BitRes
	l := ilog(e.rng)
	r := e.rng >> uint(l-16)
	b := (r >> 12) - 8
	if r > tellCorrection[b&7] {
		b++
	}
	return nbits - (uint32(l)<<3 + b)
}

// Done flushes the encoder (ec_enc_done). The packet is the first
// Storage() bytes of the buffer.
func (e *Encoder) Done() {
	l := codeBits - ilog(e.rng)
	msk := (codeTop - 1) >> uint(l)
	end := (e.val + msk) &^ msk
	if (end | msk) >= e.val+e.rng {
		l++
		msk >>= 1
		end = (e.val + msk) &^ msk
	}
	for l > 0 {
		e.carryOut(int(end >> codeShift))
		end = (end << symBits) & (codeTop - 1)
		l -= symBits
	}
	if e.rem >= 0 || e.ext > 0 {
		e.carryOut(0)
	}
	window := e.endWindow
	used := e.nendBits
	for used >= symBits {
		e.writeByteAtEnd(window & symMax)
		window >>= symBits
		used -= symBits
	}
	if !e.err {
		clear(e.buf[e.offs : e.storage-e.endOffs])
		if used > 0 {
			if e.endOffs >= e.storage {
				e.err = true
			} else {
				l = -l
				if e.offs+e.endOffs >= e.storage && l < used {
					window &= (1 << uint(l)) - 1
					e.err = true
				}
				e.buf[e.storage-e.endOffs-1] |= byte(window)
			}
		}
	}
}

// Laplace codes a Laplace-distributed value (ec_laplace_encode); the value
// may be clamped to what the distribution can represent, and the coded
// value is returned.
func (e *Encoder) Laplace(value int, fs uint32, decay int) int {
	fl := uint32(0)
	val := value
	if val != 0 {
		s := 0
		if val < 0 {
			s = -1
		}
		val = (val + s) ^ s
		fl = fs
		fs = laplaceGetFreq1(fs, decay)
		i := 1
		for ; fs > 0 && i < val; i++ {
			fs *= 2
			fl += fs + 2*laplaceMinP
			fs = (fs * uint32(decay)) >> 15
		}
		if fs == 0 {
			ndiMax := int((32768 - fl + laplaceMinP - 1) >> laplaceLogMinP)
			ndiMax = (ndiMax - s) >> 1
			di := min(val-i, ndiMax-1)
			fl += uint32((2*di + 1 + s) * laplaceMinP)
			fs = min(uint32(laplaceMinP), 32768-fl)
			value = (i + di + s) ^ s
		} else {
			fs += laplaceMinP
			if s == 0 {
				fl += fs
			}
		}
	}
	e.EncodeBin(fl, fl+fs, 15)
	return value
}

// AddBits adjusts the bit count by n (celt_encode_with_ec's silence path
// adds enc->nbits_total directly).
func (e *Encoder) AddBits(n int) { e.nbitsTotal += n }
