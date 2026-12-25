package rtp

// AV1 RTP payload format (AOM "RTP Payload Format For AV1", v1.0).

// AV1 OBU types the payload format treats specially.
const (
	av1OBUSequenceHeader    = 1
	av1OBUTemporalDelimiter = 2
	av1OBUTileList          = 8
	av1OBUPadding           = 15
	av1MaxOBUsPerPacket     = 256
	av1MaxLEB128Bytes       = 8
)

// readLEB128 decodes an unsigned LEB128 value of at most 8 bytes whose
// value fits in 32 bits (the AV1 limit).
func readLEB128(b []byte) (v uint64, n int, ok bool) {
	for i := 0; i < len(b) && i < av1MaxLEB128Bytes; i++ {
		v |= uint64(b[i]&0x7F) << (7 * uint(i))
		if b[i]&0x80 == 0 {
			if v > 0xFFFFFFFF {
				return 0, 0, false
			}
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

func appendLEB128(dst []byte, v uint64) []byte {
	for {
		c := byte(v & 0x7F)
		v >>= 7
		if v != 0 {
			dst = append(dst, c|0x80)
			continue
		}
		return append(dst, c)
	}
}

func leb128Len(v uint64) int {
	n := 1
	for v >= 0x80 {
		v >>= 7
		n++
	}
	return n
}

// av1OBU is one OBU of a low-overhead bitstream: header bytes (1 or 2,
// has_size_field cleared) and payload.
type av1OBU struct {
	hdr  [2]byte
	hlen int
	data []byte
}

// splitAV1 parses a low-overhead bitstream (OBUs with or without size
// fields; an OBU without one extends to the end). It calls fn per OBU.
func splitAV1(b []byte, fn func(o av1OBU) bool) bool {
	for len(b) > 0 {
		var o av1OBU
		h := b[0]
		if h&0x80 != 0 {
			return false
		}
		o.hdr[0] = h &^ 0x02
		o.hlen = 1
		if h&0x04 != 0 {
			if len(b) < 2 {
				return false
			}
			o.hdr[1] = b[1]
			o.hlen = 2
		}
		b = b[o.hlen:]
		if h&0x02 != 0 {
			sz, n, ok := readLEB128(b)
			if !ok || uint64(len(b)-n) < sz {
				return false
			}
			o.data = b[n : n+int(sz)]
			b = b[n+int(sz):]
		} else {
			o.data = b
			b = nil
		}
		if !fn(o) {
			return true
		}
	}
	return true
}

// AV1Payloader packetizes a temporal unit given as a low-overhead
// bitstream. Temporal delimiters, tile lists and padding are dropped; every
// OBU element carries a length field (W = 0).
type AV1Payloader struct {
	buf  []byte
	elem []byte
	obus []av1OBU
}

// Payload implements Payloader.
func (p *AV1Payloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	p.obus = p.obus[:0]
	hasSeq := false
	splitAV1(f.Data, func(o av1OBU) bool {
		switch (o.hdr[0] >> 3) & 0x0F {
		case av1OBUTemporalDelimiter, av1OBUTileList, av1OBUPadding:
			return true
		case av1OBUSequenceHeader:
			hasSeq = true
		}
		p.obus = append(p.obus, o)
		return true
	})
	if len(p.obus) == 0 {
		return
	}
	if mtu < 4 {
		mtu = 4
	}
	newPacket := func(z bool) {
		var agg byte
		if z {
			agg |= 0x80
		}
		if f.Key && hasSeq && !z {
			agg |= 0x08
			hasSeq = false // N only on the first packet
		}
		p.buf = append(p.buf[:0], agg)
	}
	newPacket(false)
	for i, o := range p.obus {
		p.elem = append(p.elem[:0], o.hdr[:o.hlen]...)
		p.elem = append(p.elem, o.data...)
		rest := p.elem
		lastOBU := i == len(p.obus)-1
		for len(rest) > 0 {
			room := mtu - len(p.buf)
			// Element of length l needs leb128Len(l) + l bytes.
			l := len(rest)
			if leb128Len(uint64(l))+l > room {
				l = room - leb128Len(uint64(room))
				if l <= 0 {
					if len(p.buf) > 1 {
						emit(p.buf, false)
						newPacket(len(rest) < len(p.elem))
						continue
					}
					l = 1
				}
			}
			p.buf = appendLEB128(p.buf, uint64(l))
			p.buf = append(p.buf, rest[:l]...)
			rest = rest[l:]
			if len(rest) > 0 { // fragment continues in the next packet
				p.buf[0] |= 0x40 // Y
				emit(p.buf, false)
				newPacket(true)
			}
		}
		if lastOBU {
			emit(p.buf, true)
		}
	}
}

// AV1Depacketizer reassembles OBU elements (including fragments across
// packets) into a low-overhead bitstream with size fields. A fragment whose
// start was lost is discarded.
type AV1Depacketizer struct {
	limits  Limits
	buf     []byte
	frag    []byte
	inFrag  bool
	lastSeq uint16
	seen    bool
	lastTS  uint32
}

// Push implements Depacketizer.
func (d *AV1Depacketizer) Push(h *Header, payload []byte) (PacketInfo, error) {
	info := emptyInfo()
	if len(payload) < 2 {
		return info, errPayload
	}
	agg := payload[0]
	z, y := agg&0x80 != 0, agg&0x40 != 0
	w := int(agg>>4) & 3
	// Pre-validate all OBU element boundaries before mutating sequence/frag
	// state so an unrelated malformed packet cannot abort an in-flight OBU.
	{
		scan := payload[1:]
		for idx := 0; len(scan) > 0; idx++ {
			if idx >= av1MaxOBUsPerPacket {
				return emptyInfo(), errPayload
			}
			if w != 0 && idx == w-1 {
				scan = nil
			} else {
				sz, n, ok := readLEB128(scan)
				if !ok || uint64(len(scan)-n) < sz {
					return emptyInfo(), errPayload
				}
				scan = scan[n+int(sz):]
			}
		}
	}
	if d.seen && h.SequenceNumber != d.lastSeq+1 {
		d.inFrag = false
		d.frag = d.frag[:0]
	}
	info.StartOfFrame = !d.seen || h.Timestamp != d.lastTS
	d.seen, d.lastSeq, d.lastTS = true, h.SequenceNumber, h.Timestamp
	info.NewSequence = agg&0x08 != 0
	info.Key = info.NewSequence
	d.buf = d.buf[:0]
	rest := payload[1:]
	for idx := 0; len(rest) > 0; idx++ {
		if idx >= av1MaxOBUsPerPacket {
			return emptyInfo(), errPayload
		}
		var elem []byte
		if w != 0 && idx == w-1 {
			elem, rest = rest, nil
		} else {
			sz, n, ok := readLEB128(rest)
			if !ok || uint64(len(rest)-n) < sz {
				return emptyInfo(), errPayload
			}
			elem = rest[n : n+int(sz)]
			rest = rest[n+int(sz):]
		}
		first := idx == 0
		last := len(rest) == 0
		if first && z {
			if !d.inFrag {
				continue // continuation of a fragment we do not have
			}
			if len(d.frag)+len(elem) > d.limits.MaxFrameBytes {
				d.inFrag, d.frag = false, d.frag[:0]
				return emptyInfo(), errFrameTooBig
			}
			d.frag = append(d.frag, elem...)
			if last && y {
				continue // still continuing
			}
			if err := d.emitOBU(d.frag); err != nil {
				d.inFrag, d.frag = false, d.frag[:0]
				return emptyInfo(), err
			}
			d.inFrag, d.frag = false, d.frag[:0]
			continue
		}
		if first && !z && d.inFrag {
			d.inFrag, d.frag = false, d.frag[:0] // the end of the previous fragment was lost
		}
		if last && y {
			if len(elem) > d.limits.MaxFrameBytes {
				return emptyInfo(), errFrameTooBig
			}
			d.frag = append(d.frag[:0], elem...)
			d.inFrag = true
			continue
		}
		if len(elem) == 0 {
			continue
		}
		if err := d.emitOBU(elem); err != nil {
			return emptyInfo(), err
		}
	}
	if len(d.buf) > d.limits.MaxFrameBytes {
		return emptyInfo(), errFrameTooBig
	}
	info.EndOfFrame = h.Marker
	info.EndOfPicture = h.Marker
	info.Payload = d.buf
	return info, nil
}

// emitOBU appends one complete OBU (as carried in RTP: header, optional
// extension, payload, size field optional) with its size field set.
func (d *AV1Depacketizer) emitOBU(o []byte) error {
	if len(o) < 1 || o[0]&0x80 != 0 {
		return errPayload
	}
	h := o[0]
	hl := 1
	if h&0x04 != 0 {
		hl = 2
	}
	if len(o) < hl {
		return errPayload
	}
	data := o[hl:]
	if h&0x02 != 0 {
		sz, n, ok := readLEB128(data)
		if !ok || uint64(len(data)-n) < sz {
			return errPayload
		}
		data = data[n : n+int(sz)]
	}
	switch (h >> 3) & 0x0F {
	case av1OBUTemporalDelimiter, av1OBUTileList, av1OBUPadding:
		return nil
	}
	d.buf = append(d.buf, h|0x02)
	if hl == 2 {
		d.buf = append(d.buf, o[1])
	}
	d.buf = appendLEB128(d.buf, uint64(len(data)))
	d.buf = append(d.buf, data...)
	return nil
}
