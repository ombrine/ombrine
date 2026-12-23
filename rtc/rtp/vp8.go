package rtp

import "encoding/binary"

// VP8Payloader implements RFC 7741 with a 15-bit PictureID on every frame
// and TL0PICIDX/TID once temporal layers appear (as libwebrtc does).
type VP8Payloader struct {
	pictureID uint16
	tl0       uint8
	temporal  bool
	started   bool
	buf       []byte
}

// Payload implements Payloader.
func (p *VP8Payloader) Payload(f *Unit, mtu int, emit func([]byte, bool)) {
	if len(f.Data) == 0 {
		return
	}
	if f.TemporalID > 0 {
		p.temporal = true
	}
	if !p.started {
		p.started = true
	} else {
		p.pictureID = (p.pictureID + 1) & 0x7FFF
		if f.TemporalID == 0 {
			p.tl0++
		}
	}
	var desc [6]byte
	n := 0
	desc[0] = 0x80 // X
	if f.Droppable {
		desc[0] |= 0x20 // N
	}
	desc[1] = 0x80 // I
	if p.temporal {
		desc[1] |= 0x40 | 0x20 // L, T
	}
	desc[2] = 0x80 | byte(p.pictureID>>8)
	desc[3] = byte(p.pictureID)
	n = 4
	if p.temporal {
		desc[4] = p.tl0
		tid := byte(f.TemporalID & 3)
		desc[5] = tid << 6
		if f.LayerSync {
			desc[5] |= 0x20
		}
		n = 6
	}
	max := mtu - n
	if max < 1 {
		max = 1
	}
	off := 0
	first := true
	splitSizes(len(f.Data), max, func(size int) {
		p.buf = append(p.buf[:0], desc[:n]...)
		if first {
			p.buf[0] |= 0x10 // S, PID 0
			first = false
		}
		p.buf = append(p.buf, f.Data[off:off+size]...)
		off += size
		emit(p.buf, off == len(f.Data))
	})
}

// VP8Depacketizer parses the RFC 7741 payload descriptor.
type VP8Depacketizer struct{}

// ParseVP8Descriptor parses the descriptor; it returns the info (Payload
// set to the VP8 data) and the descriptor length.
func ParseVP8Descriptor(payload []byte) (PacketInfo, int, error) {
	info := emptyInfo()
	if len(payload) < 1 {
		return info, 0, errPayload
	}
	b := payload[0]
	off := 1
	start := b&0x10 != 0 && b&0x07 == 0
	info.NonReference = b&0x20 != 0
	if b&0x80 != 0 { // X
		if len(payload) < 2 {
			return info, 0, errPayload
		}
		x := payload[1]
		off = 2
		if x&0x80 != 0 { // I
			if len(payload) < off+1 {
				return info, 0, errPayload
			}
			if payload[off]&0x80 != 0 {
				if len(payload) < off+2 {
					return info, 0, errPayload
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
		if x&0x40 != 0 { // L
			if len(payload) < off+1 {
				return info, 0, errPayload
			}
			info.TL0PicIdx = int(payload[off])
			off++
		}
		if x&0x30 != 0 { // T or K
			if len(payload) < off+1 {
				return info, 0, errPayload
			}
			if x&0x20 != 0 {
				info.TemporalID = int(payload[off] >> 6)
				info.LayerSync = payload[off]&0x20 != 0
			}
			off++
		}
	}
	if off >= len(payload) {
		return info, 0, errPayload
	}
	info.StartOfFrame = start
	info.Payload = payload[off:]
	if start {
		d := info.Payload
		info.Key = d[0]&1 == 0
		if info.Key && len(d) >= 10 && d[3] == 0x9d && d[4] == 0x01 && d[5] == 0x2a {
			info.Width = int(binary.LittleEndian.Uint16(d[6:]) & 0x3FFF)
			info.Height = int(binary.LittleEndian.Uint16(d[8:]) & 0x3FFF)
		}
	}
	return info, off, nil
}

// Push implements Depacketizer.
func (d *VP8Depacketizer) Push(h *Header, payload []byte) (PacketInfo, error) {
	info, _, err := ParseVP8Descriptor(payload)
	if err != nil {
		return info, err
	}
	info.EndOfFrame = h.Marker
	info.EndOfPicture = h.Marker
	return info, nil
}
