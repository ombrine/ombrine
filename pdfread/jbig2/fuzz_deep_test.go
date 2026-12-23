package jbig2

import (
	"bytes"
	"encoding/binary"
	"runtime/metrics"
	"testing"
	"time"
)

func jbig2HeapAllocs() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/heap/allocs:bytes"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

type jbCursor struct{ b []byte }

func (c *jbCursor) u8() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v
}

func (c *jbCursor) u16() uint16 { return uint16(c.u8())<<8 | uint16(c.u8()) }
func (c *jbCursor) u32() uint32 { return uint32(c.u16())<<16 | uint32(c.u16()) }

func (c *jbCursor) take(maxLen int) []byte {
	n := int(c.u8())
	if n > maxLen {
		n = maxLen
	}
	if n > len(c.b) {
		n = len(c.b)
	}
	out := c.b[:n]
	c.b = c.b[n:]
	return out
}

// buildRandomAccess wraps segments with the JBIG2 standalone random-access
// file header (fileMagic + flags with sequential bit 0 cleared + page count).
func buildRandomAccess(segs []segW) []byte {
	var hdrs, bodies bytes.Buffer
	hdrs.Write(fileMagic)
	hdrs.WriteByte(0x00) // random-access, known page count
	hdrs.Write([]byte{0, 0, 0, 1})
	for _, s := range segs {
		h := buildSegments([]segW{{
			num: s.num, typ: s.typ, page: s.page, refs: s.refs,
			data: nil,
		}})
		// Patch data length (last 4 bytes of header) to actual len(s.data)
		binary.BigEndian.PutUint32(h[len(h)-4:], uint32(len(s.data)))
		hdrs.Write(h)
		bodies.Write(s.data)
	}
	eofHdr := buildSegments([]segW{{num: uint32(len(segs) + 100), typ: segEndOfFile}})
	hdrs.Write(eofHdr)
	return append(hdrs.Bytes(), bodies.Bytes()...)
}

// buildUserTable builds a valid-looking user Huffman code table segment payload.
func buildUserTable(c *jbCursor) []byte {
	flags := c.u8()
	// Keep htps/htrs in 1..4 so bit reads stay compact and valid
	oob := flags & 1
	htps := (flags >> 1) & 3 // +1 => 1..4 bits
	htrs := (flags >> 4) & 3 // +1 => 1..4 bits
	hdrFlags := oob | (htps << 1) | (htrs << 4)
	low := int32(int16(c.u16()))
	span := int32(c.u8()%16) + 1
	high := low + span
	var out []byte
	out = append(out, hdrFlags)
	out = put32(out, uint32(low))
	out = put32(out, uint32(high))
	out = append(out, c.take(64)...)
	return out
}

// buildStructuredJBIG2 generates a multi-segment JBIG2 stream + globals stream
// from fuzz bytes, covering sequential & random-access headers, striped pages,
// user Huffman tables referenced by symbol dicts & text regions, halftone
// regions (MMR & MQ, skip), refinement regions, and unknown-length generic segments.
func buildStructuredJBIG2(raw []byte) (data, globals []byte) {
	c := &jbCursor{b: raw}
	mode := c.u8()
	pw := uint32(c.u16()%512) + 1
	ph := uint32(c.u16()%512) + 1
	striping := 0
	if mode&1 != 0 {
		ph = 0xffffffff // unknown-height growable page
		striping = 0x8000 | int(c.u8()%32+1)
	}
	pageFlags := c.u8()

	var gSegs, pSegs []segW
	var tableNums, symDictNums, patDictNums, interRegNums []uint32

	// Optional global user table & global symbol dictionary
	if mode&2 != 0 {
		gSegs = append(gSegs, segW{num: 1, typ: segTables, data: buildUserTable(c)})
		tableNums = append(tableNums, 1)
	}
	if mode&4 != 0 {
		sdFlags := c.u16()
		var sd []byte
		sd = put16(sd, int(sdFlags))
		huff := sdFlags&1 != 0
		refagg := sdFlags&2 != 0
		tmpl := int(sdFlags>>10) & 3
		rtmpl := int(sdFlags>>12) & 1
		if !huff {
			nAT := 1
			if tmpl == 0 {
				nAT = 4
			}
			for i := 0; i < nAT*2; i++ {
				sd = append(sd, c.u8())
			}
		}
		if refagg && rtmpl == 0 {
			for i := 0; i < 4; i++ {
				sd = append(sd, c.u8())
			}
		}
		numNew := uint32(c.u8()%16) + 1
		numEx := uint32(c.u8()%16) % (numNew + 1)
		sd = put32(sd, numEx)
		sd = put32(sd, numNew)
		sd = append(sd, c.take(64)...)
		var refs []uint32
		if huff && len(tableNums) > 0 {
			refs = append(refs, tableNums...)
		}
		gSegs = append(gSegs, segW{num: 2, typ: segSymbolDict, refs: refs, data: sd})
		symDictNums = append(symDictNums, 2)
	}

	// Page info segment
	pSegs = append(pSegs, segW{num: 10, typ: segPageInfo, page: 1, data: pageInfo(pw, ph, pageFlags, striping)})

	nSegs := int(c.u8()%8) + 1
	for i := 0; i < nSegs && len(c.b) > 0; i++ {
		segNum := uint32(11 + i)
		kind := c.u8() % 8
		rw := int(c.u16()%256) + 1
		rh := int(c.u16()%256) + 1
		rx := int(c.u8())
		ry := int(c.u8())
		op := c.u8() % 5
		ri := regionInfoBytes(rw, rh, rx, ry, op)

		switch kind {
		case 0: // User Huffman table
			pSegs = append(pSegs, segW{num: segNum, typ: segTables, page: 1, data: buildUserTable(c)})
			tableNums = append(tableNums, segNum)
		case 1: // Generic region (immediate or intermediate, MQ or MMR, optional unknownLen)
			typ := segImmediateGeneric
			unk := false
			if c.u8()&1 != 0 {
				typ = segIntermediateGeneric
				interRegNums = append(interRegNums, segNum)
			} else if c.u8()&2 != 0 {
				unk = true
			}
			gflags := c.u8() & 0x0f // avoid unsupported 12 AT pixels bit 4
			body := append([]byte(nil), ri...)
			body = append(body, gflags)
			if gflags&1 == 0 {
				nAT := 1
				if (gflags>>1)&3 == 0 {
					nAT = 4
				}
				for j := 0; j < nAT*2; j++ {
					body = append(body, c.u8())
				}
			}
			body = append(body, c.take(64)...)
			if unk {
				if gflags&1 != 0 {
					body = append(body, 0, 0)
				} else {
					body = append(body, 0xff, 0xac)
				}
				body = put32(body, uint32(c.u8()%64))
			}
			pSegs = append(pSegs, segW{num: segNum, typ: typ, page: 1, unknownLen: unk, data: body})
		case 2: // Symbol dict (referencing previous symbol dicts & user tables)
			sdFlags := c.u16()
			var sd []byte
			sd = put16(sd, int(sdFlags))
			huff := sdFlags&1 != 0
			refagg := sdFlags&2 != 0
			tmpl := int(sdFlags>>10) & 3
			rtmpl := int(sdFlags>>12) & 1
			if !huff {
				nAT := 1
				if tmpl == 0 {
					nAT = 4
				}
				for j := 0; j < nAT*2; j++ {
					sd = append(sd, c.u8())
				}
			}
			if refagg && rtmpl == 0 {
				for j := 0; j < 4; j++ {
					sd = append(sd, c.u8())
				}
			}
			numNew := uint32(c.u8()%12) + 1
			numEx := uint32(c.u8()%12) % (numNew + 1)
			sd = put32(sd, numEx)
			sd = put32(sd, numNew)
			sd = append(sd, c.take(64)...)
			var refs []uint32
			refs = append(refs, symDictNums...)
			refs = append(refs, tableNums...)
			pSegs = append(pSegs, segW{num: segNum, typ: segSymbolDict, page: 1, refs: refs, data: sd})
			symDictNums = append(symDictNums, segNum)
		case 3: // Text region (Huffman with user tables or arithmetic, with/without refine)
			tflags := c.u16()
			body := append([]byte(nil), ri...)
			body = put16(body, int(tflags))
			huff := tflags&1 != 0
			refine := tflags&2 != 0
			rtmpl := (tflags >> 15) & 1
			if huff {
				body = put16(body, int(c.u16()))
			}
			if refine && rtmpl == 0 {
				for j := 0; j < 4; j++ {
					body = append(body, c.u8())
				}
			}
			ninst := uint32(c.u8()%32) + 1
			body = put32(body, ninst)
			body = append(body, c.take(64)...)
			var refs []uint32
			refs = append(refs, symDictNums...)
			refs = append(refs, tableNums...)
			typ := segImmediateText
			if c.u8()&1 != 0 {
				typ = segIntermediateText
				interRegNums = append(interRegNums, segNum)
			}
			pSegs = append(pSegs, segW{num: segNum, typ: typ, page: 1, refs: refs, data: body})
		case 4: // Pattern dict
			pflags := c.u8()
			patW := max(1, int(c.u8()%16))
			patH := max(1, int(c.u8()%16))
			grayMax := uint32(c.u8() % 16)
			var pd []byte
			pd = append(pd, pflags, byte(patW), byte(patH))
			pd = put32(pd, grayMax)
			pd = append(pd, c.take(64)...)
			pSegs = append(pSegs, segW{num: segNum, typ: segPatternDict, page: 1, data: pd})
			patDictNums = append(patDictNums, segNum)
		case 5: // Halftone region
			hflags := c.u8()
			gw := uint32(c.u8()%32) + 1
			gh := uint32(c.u8()%32) + 1
			gx := int32(int16(c.u16()))
			gy := int32(int16(c.u16()))
			rxv := int(c.u16() % 1024)
			ryv := int(c.u16() % 1024)
			body := append([]byte(nil), ri...)
			body = append(body, hflags)
			body = put32(body, gw)
			body = put32(body, gh)
			body = put32(body, uint32(gx))
			body = put32(body, uint32(gy))
			body = put16(body, rxv)
			body = put16(body, ryv)
			body = append(body, c.take(64)...)
			typ := segImmediateHalf
			if c.u8()&1 != 0 {
				typ = segIntermediateHalf
				interRegNums = append(interRegNums, segNum)
			}
			pSegs = append(pSegs, segW{num: segNum, typ: typ, page: 1, refs: append([]uint32(nil), patDictNums...), data: body})
		case 6: // Refinement region
			rflags := c.u8() & 3
			body := append([]byte(nil), ri...)
			body = append(body, rflags)
			if rflags&1 == 0 {
				for j := 0; j < 4; j++ {
					body = append(body, c.u8())
				}
			}
			body = append(body, c.take(64)...)
			var refs []uint32
			if len(interRegNums) > 0 && c.u8()&1 != 0 {
				refs = []uint32{interRegNums[int(c.u8())%len(interRegNums)]}
			}
			typ := segImmediateRefine
			if c.u8()&2 != 0 {
				typ = segIntermediateRefine
				interRegNums = append(interRegNums, segNum)
			}
			pSegs = append(pSegs, segW{num: segNum, typ: typ, page: 1, refs: refs, data: body})
		case 7: // End of stripe
			pSegs = append(pSegs, segW{num: segNum, typ: segEndOfStripe, page: 1, data: put32(nil, uint32(c.u16()%512))})
		}
	}
	pSegs = append(pSegs, segW{num: 99, typ: segEndOfPage, page: 1})

	if len(gSegs) > 0 {
		globals = buildSegments(gSegs)
	}
	if mode&8 != 0 {
		data = buildRandomAccess(pSegs)
	} else {
		data = buildSegments(pSegs)
	}
	return data, globals
}

// FuzzJBIG2Structured drives a structure-aware JBIG2 generator covering
// sequential & random-access formats, globals reuse, user Huffman tables,
// striped pages, halftone/text/generic/refinement regions, and checks output
// invariants, Globals immutability, memory bounds, and wall-clock time.
func FuzzJBIG2Structured(f *testing.F) {
	f.Add([]byte{0x07, 0, 32, 0, 24, 0, 0x05, 0, 0, 0x00, 1, 2, 3, 4, 5, 6, 7, 8, 3, 2, 0, 16, 0, 16, 0, 0, 0, 3, 0, 16, 0, 16, 0, 0, 0})
	f.Add([]byte{0x09, 0, 40, 0, 20, 4, 4, 4, 0, 20, 0, 20, 0, 0, 0, 1, 8, 0xff, 0x55, 5, 0, 20, 0, 20, 0, 0, 0, 0x09})
	f.Add([]byte{0x0e, 0, 30, 0, 30, 0, 0x01, 0, 0, 0x03, 0, 1, 2, 3, 4, 5, 3, 1, 0, 30, 0, 30, 0, 0, 0, 1, 6, 0, 30, 0, 30, 0, 0, 0, 2})

	recoverPanics = false
	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 2048 {
			return
		}
		data, globals := buildStructuredJBIG2(raw)
		const maxPix = 1 << 16 // 65536 pixels
		opts := Options{MaxPixels: maxPix}

		start := time.Now()
		before := jbig2HeapAllocs()

		var g *Globals
		if len(globals) > 0 {
			g, _ = DecodeGlobals(globals, opts)
		}
		w1, h1, bits1, _ := DecodeWithGlobals(data, g, opts)
		if bits1 != nil {
			if w1 < 0 || h1 < 0 {
				t.Fatalf("negative dimensions %dx%d", w1, h1)
			}
			if int64(w1)*int64(h1) > maxPix {
				t.Fatalf("output %dx%d exceeds MaxPixels %d", w1, h1, maxPix)
			}
			if len(bits1) != (w1+7)/8*h1 {
				t.Fatalf("bad output size %d for %dx%d", len(bits1), w1, h1)
			}
		}

		// Verify Globals immutability: second decode with same Globals must agree
		if g != nil {
			w2, h2, bits2, _ := DecodeWithGlobals(data, g, opts)
			if w1 != w2 || h1 != h2 || !bytes.Equal(bits1, bits2) {
				t.Fatalf("DecodeWithGlobals not deterministic with reused Globals: %dx%d vs %dx%d", w1, h1, w2, h2)
			}
		}

		allocDelta := jbig2HeapAllocs() - before
		if allocDelta > 32<<20 {
			t.Fatalf("excessive allocation %d bytes under MaxPixels=%d", allocDelta, maxPix)
		}
		if el := time.Since(start); el > time.Second {
			t.Fatalf("slow JBIG2 input: %v", el)
		}
	})
}
