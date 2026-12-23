package rtcp

import "encoding/binary"

// SDES item types (RFC 3550 6.5).
const (
	SDESEnd   = 0
	SDESCNAME = 1
	SDESName  = 2
	SDESEmail = 3
	SDESPhone = 4
	SDESLoc   = 5
	SDESTool  = 6
	SDESNote  = 7
	SDESPriv  = 8
	// RFC 7941 SDES items for MID and RID (rarely sent in RTCP).
	SDESMID         = 10
	SDESRID         = 12
	SDESRepairedRID = 13
)

// maxSDESItems bounds the items kept per chunk.
const maxSDESItems = 16

// SDESItem is one item of a chunk.
type SDESItem struct {
	Type uint8
	Text string
}

// SDESChunk is the items of one source.
type SDESChunk struct {
	Source uint32
	Items  []SDESItem
}

// SDES is a source description packet (PT 202).
type SDES struct {
	Chunks []SDESChunk
}

func parseSDES(count int, b []byte) (Packet, error) {
	p := &SDES{}
	o := 0
	for i := 0; i < count; i++ {
		if o+4 > len(b) {
			return nil, errShort
		}
		c := SDESChunk{Source: binary.BigEndian.Uint32(b[o:])}
		o += 4
		for {
			if o >= len(b) {
				return nil, errShort
			}
			t := b[o]
			if t == SDESEnd {
				o++
				o = (o + 3) &^ 3 // chunks end on a 32-bit boundary
				break
			}
			if o+2 > len(b) {
				return nil, errShort
			}
			l := int(b[o+1])
			if o+2+l > len(b) {
				return nil, errShort
			}
			if len(c.Items) < maxSDESItems {
				c.Items = append(c.Items, SDESItem{Type: t, Text: string(b[o+2 : o+2+l])})
			}
			o += 2 + l
		}
		p.Chunks = append(p.Chunks, c)
	}
	return p, nil
}

// CNAME returns the CNAME of the first chunk that has one.
func (p *SDES) CNAME() (ssrc uint32, cname string, ok bool) {
	for _, c := range p.Chunks {
		for _, it := range c.Items {
			if it.Type == SDESCNAME {
				return c.Source, it.Text, true
			}
		}
	}
	return 0, "", false
}

func chunkSize(c SDESChunk) int {
	n := 4
	for _, it := range c.Items {
		n += 2 + len(it.Text)
	}
	n++ // end item
	return (n + 3) &^ 3
}

// MarshalSize implements Sizer.
func (p *SDES) MarshalSize() int {
	n := 4
	for _, c := range p.Chunks {
		n += chunkSize(c)
	}
	return n
}

// MarshalTo implements Packet.
func (p *SDES) MarshalTo(dst []byte) (int, error) {
	if len(p.Chunks) > 31 {
		return 0, errField
	}
	for _, c := range p.Chunks {
		for _, it := range c.Items {
			if len(it.Text) > 255 || it.Type == SDESEnd {
				return 0, errField
			}
		}
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, len(p.Chunks), TypeSDES, n, false)
	o := 4
	for _, c := range p.Chunks {
		start := o
		binary.BigEndian.PutUint32(dst[o:], c.Source)
		o += 4
		for _, it := range c.Items {
			dst[o] = it.Type
			dst[o+1] = byte(len(it.Text))
			o += 2
			o += copy(dst[o:], it.Text)
		}
		end := start + chunkSize(c)
		for o < end {
			dst[o] = 0
			o++
		}
	}
	return n, nil
}

// Bye is a goodbye packet (PT 203).
type Bye struct {
	Sources []uint32
	Reason  string
}

func parseBye(count int, b []byte) (Packet, error) {
	if len(b) < 4*count {
		return nil, errShort
	}
	p := &Bye{}
	for i := 0; i < count; i++ {
		p.Sources = append(p.Sources, binary.BigEndian.Uint32(b[4*i:]))
	}
	rest := b[4*count:]
	if len(rest) > 0 {
		l := int(rest[0])
		if 1+l > len(rest) {
			return nil, errShort
		}
		p.Reason = string(rest[1 : 1+l])
	}
	return p, nil
}

// MarshalSize implements Sizer.
func (p *Bye) MarshalSize() int {
	n := 4 + 4*len(p.Sources)
	if p.Reason != "" {
		n += (1 + len(p.Reason) + 3) &^ 3
	}
	return n
}

// MarshalTo implements Packet.
func (p *Bye) MarshalTo(dst []byte) (int, error) {
	if len(p.Sources) > 31 || len(p.Reason) > 255 {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, len(p.Sources), TypeBYE, n, false)
	o := 4
	for _, s := range p.Sources {
		binary.BigEndian.PutUint32(dst[o:], s)
		o += 4
	}
	if p.Reason != "" {
		dst[o] = byte(len(p.Reason))
		o++
		o += copy(dst[o:], p.Reason)
		for o < n {
			dst[o] = 0
			o++
		}
	}
	return n, nil
}

// XR block types used by WebRTC (RFC 3611).
const (
	xrRRTR = 4
	xrDLRR = 5
)

// maxDLRRItems bounds a parsed DLRR block.
const maxDLRRItems = 64

// DLRRItem is one sub-block of a DLRR report block.
type DLRRItem struct {
	SSRC   uint32
	LastRR uint32 // middle 32 bits of the RRTR NTP time
	DLRR   uint32 // delay since last RR, 1/65536 s
}

// XR is an extended report (PT 207) with the RRTR and DLRR blocks (used
// for receive-only RTT); other block types are skipped.
type XR struct {
	SSRC uint32
	RRTR *uint64 // receiver reference time (NTP), when present
	DLRR []DLRRItem
}

func parseXR(b []byte) (Packet, error) {
	if len(b) < 4 {
		return nil, errShort
	}
	p := &XR{SSRC: binary.BigEndian.Uint32(b)}
	o := 4
	for o < len(b) {
		if o+4 > len(b) {
			return nil, errShort
		}
		bt := b[o]
		l := int(binary.BigEndian.Uint16(b[o+2:])) * 4
		blk := b[o+4:]
		if l > len(blk) {
			return nil, errShort
		}
		blk = blk[:l]
		switch bt {
		case xrRRTR:
			if l != 8 {
				return nil, errMalform
			}
			v := binary.BigEndian.Uint64(blk)
			p.RRTR = &v
		case xrDLRR:
			if l%12 != 0 {
				return nil, errMalform
			}
			for i := 0; i+12 <= l && len(p.DLRR) < maxDLRRItems; i += 12 {
				p.DLRR = append(p.DLRR, DLRRItem{
					SSRC: binary.BigEndian.Uint32(blk[i:]), LastRR: binary.BigEndian.Uint32(blk[i+4:]),
					DLRR: binary.BigEndian.Uint32(blk[i+8:]),
				})
			}
		}
		o += 4 + l
	}
	return p, nil
}

// MarshalSize implements Sizer.
func (p *XR) MarshalSize() int {
	n := 8
	if p.RRTR != nil {
		n += 12
	}
	if len(p.DLRR) > 0 {
		n += 4 + 12*len(p.DLRR)
	}
	return n
}

// MarshalTo implements Packet.
func (p *XR) MarshalTo(dst []byte) (int, error) {
	if len(p.DLRR) > 0x5555 {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, 0, TypeXR, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SSRC)
	o := 8
	if p.RRTR != nil {
		dst[o], dst[o+1] = xrRRTR, 0
		binary.BigEndian.PutUint16(dst[o+2:], 2)
		binary.BigEndian.PutUint64(dst[o+4:], *p.RRTR)
		o += 12
	}
	if len(p.DLRR) > 0 {
		dst[o], dst[o+1] = xrDLRR, 0
		binary.BigEndian.PutUint16(dst[o+2:], uint16(3*len(p.DLRR)))
		o += 4
		for _, d := range p.DLRR {
			binary.BigEndian.PutUint32(dst[o:], d.SSRC)
			binary.BigEndian.PutUint32(dst[o+4:], d.LastRR)
			binary.BigEndian.PutUint32(dst[o+8:], d.DLRR)
			o += 12
		}
	}
	return n, nil
}
