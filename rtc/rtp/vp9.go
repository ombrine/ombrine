package rtp

import "encoding/binary"

// VP9 limits of the payload descriptor (RFC 9628).
const (
	vp9MaxSpatial = 8
	vp9MaxRefs    = 3
)

// VP9Payloader implements RFC 9628 in non-flexible mode with a 15-bit
// PictureID, layer indices when layered, and the scalability structure on
// key pictures.
type VP9Payloader struct {
	pictureID uint16
	tl0       uint8
	started   bool
	layered   bool
	buf       []byte
}

// Payload implements Payloader. For SVC, call once per spatial layer frame
// with SpatialID/SpatialLayers set; the marker goes on the last packet of
// the top spatial layer.
func (p *VP9Payloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	if len(f.Data) == 0 {
		return
	}
	layers := f.SpatialLayers
	if layers < 1 {
		layers = 1
	}
	if layers > vp9MaxSpatial {
		layers = vp9MaxSpatial
	}
	sid := f.SpatialID
	if sid < 0 || sid >= layers {
		sid = 0
	}
	if f.TemporalID > 0 || layers > 1 {
		p.layered = true
	}
	if sid == 0 {
		if !p.started {
			p.started = true
		} else {
			p.pictureID = (p.pictureID + 1) & 0x7FFF
			if f.TemporalID == 0 {
				p.tl0++
			}
		}
	}
	var desc [3 + 2 + 1 + 4*vp9MaxSpatial]byte
	desc[0] = 0x80 // I
	interPic := !f.Key
	if interPic {
		desc[0] |= 0x40 // P
	}
	n := 1
	desc[n] = 0x80 | byte(p.pictureID>>8)
	desc[n+1] = byte(p.pictureID)
	n += 2
	if p.layered {
		desc[0] |= 0x20 // L
		l := byte(f.TemporalID&7)<<5 | byte(sid&7)<<1
		if f.LayerSync {
			l |= 0x10
		}
		if sid > 0 && f.Key {
			l |= 0x01 // D: upper layers of a key picture use inter-layer prediction
		}
		desc[n] = l
		desc[n+1] = p.tl0
		n += 2
	}
	if f.Key && sid == 0 {
		desc[0] |= 0x02 // V
		ss := byte(layers-1) << 5
		if f.Width > 0 && f.Height > 0 {
			ss |= 0x10 // Y
		}
		desc[n] = ss
		n++
		if ss&0x10 != 0 {
			for i := 0; i < layers; i++ {
				shift := uint(layers - 1 - i)
				binary.BigEndian.PutUint16(desc[n:], uint16(f.Width>>shift))
				binary.BigEndian.PutUint16(desc[n+2:], uint16(f.Height>>shift))
				n += 4
			}
		}
	}
	nRest := n - ssLen(desc[:n])
	max := mtu - n
	if max < 1 {
		max = 1
	}
	off := 0
	first := true
	lastLayer := sid == layers-1
	splitSizes(len(f.Data), max, func(size int) {
		if first {
			p.buf = append(p.buf[:0], desc[:n]...)
			p.buf[0] |= 0x08 // B
		} else {
			// The scalability structure goes on the first packet only.
			p.buf = append(p.buf[:0], desc[:nRest]...)
			p.buf[0] &^= 0x02
		}
		first = false
		last := off+size == len(f.Data)
		if last {
			p.buf[0] |= 0x04 // E
		}
		p.buf = append(p.buf, f.Data[off:off+size]...)
		off += size
		emit(p.buf, last && lastLayer)
	})
}

// ssLen returns the length of the trailing scalability structure in a
// descriptor written by VP9Payloader (0 when V is clear).
func ssLen(desc []byte) int {
	if desc[0]&0x02 == 0 {
		return 0
	}
	// The structure starts after I (2 bytes) and L (2 bytes when set).
	i := 3
	if desc[0]&0x20 != 0 {
		i += 2
	}
	return len(desc) - i
}

// VP9Depacketizer parses the RFC 9628 payload descriptor.
type VP9Depacketizer struct{}

// ParseVP9Descriptor parses the descriptor; Payload is the VP9 data.
func ParseVP9Descriptor(payload []byte) (PacketInfo, error) {
	info := emptyInfo()
	if len(payload) < 1 {
		return info, errPayload
	}
	b := payload[0]
	iBit, pBit, lBit, fBit := b&0x80 != 0, b&0x40 != 0, b&0x20 != 0, b&0x10 != 0
	bBit, eBit, vBit := b&0x08 != 0, b&0x04 != 0, b&0x02 != 0
	off := 1
	need := func(n int) bool { return len(payload) >= off+n }
	if iBit {
		if !need(1) {
			return info, errPayload
		}
		if payload[off]&0x80 != 0 {
			if !need(2) {
				return info, errPayload
			}
			info.PictureID = int(binary.BigEndian.Uint16(payload[off:]) & 0x7FFF)
			info.PictureIDBits = 15
			off += 2
		} else {
			info.PictureID = int(payload[off] & 0x7F)
			info.PictureIDBits = 7
			off++
		}
	}
	if lBit {
		if !need(1) {
			return info, errPayload
		}
		l := payload[off]
		info.TemporalID = int(l >> 5)
		info.LayerSync = l&0x10 != 0
		info.SpatialID = int(l>>1) & 7
		info.InterLayerPredicted = l&0x01 != 0
		off++
		if !fBit {
			if !need(1) {
				return info, errPayload
			}
			info.TL0PicIdx = int(payload[off])
			off++
		}
	}
	info.Flexible = fBit
	if fBit && pBit {
		for {
			if !need(1) {
				return info, errPayload
			}
			if info.NumRefDiffs == vp9MaxRefs {
				return info, errPayload
			}
			d := payload[off]
			off++
			info.RefDiffs[info.NumRefDiffs] = d >> 1
			info.NumRefDiffs++
			if d&1 == 0 {
				break
			}
		}
	}
	if vBit {
		if !need(1) {
			return info, errPayload
		}
		ss := payload[off]
		off++
		ns := int(ss>>5) + 1
		y, g := ss&0x10 != 0, ss&0x08 != 0
		if y {
			if !need(4 * ns) {
				return info, errPayload
			}
			for i := 0; i < ns; i++ {
				if i == info.SpatialID {
					info.Width = int(binary.BigEndian.Uint16(payload[off:]))
					info.Height = int(binary.BigEndian.Uint16(payload[off+2:]))
				}
				off += 4
			}
		}
		if g {
			if !need(1) {
				return info, errPayload
			}
			ng := int(payload[off])
			off++
			for i := 0; i < ng; i++ {
				if !need(1) {
					return info, errPayload
				}
				r := int(payload[off]>>2) & 3
				off++
				if !need(r) {
					return info, errPayload
				}
				off += r
			}
		}
	}
	if off >= len(payload) {
		return info, errPayload
	}
	info.StartOfFrame = bBit
	info.EndOfFrame = eBit
	info.Key = !pBit
	info.Payload = payload[off:]
	return info, nil
}

// Push implements Depacketizer.
func (d *VP9Depacketizer) Push(h *Header, payload []byte) (PacketInfo, error) {
	info, err := ParseVP9Descriptor(payload)
	if err != nil {
		return info, err
	}
	info.EndOfPicture = h.Marker
	return info, nil
}
