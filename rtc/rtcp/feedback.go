package rtcp

import (
	"encoding/binary"
	"sort"
)

// MaxNackSeqs bounds the sequence numbers one NACK packet expands to.
const MaxNackSeqs = 4096

// Nack is a generic NACK (RTPFB FMT 1), expanded to sequence numbers.
type Nack struct {
	SenderSSRC, MediaSSRC uint32
	Seqs                  []uint16
}

func parseNack(b []byte) (Packet, error) {
	if len(b) < 12 || len(b)%4 != 0 {
		return nil, errShort
	}
	p := &Nack{SenderSSRC: binary.BigEndian.Uint32(b), MediaSSRC: binary.BigEndian.Uint32(b[4:])}
	for o := 8; o+4 <= len(b); o += 4 {
		pid := binary.BigEndian.Uint16(b[o:])
		blp := binary.BigEndian.Uint16(b[o+2:])
		if len(p.Seqs) >= MaxNackSeqs {
			break
		}
		p.Seqs = append(p.Seqs, pid)
		for i := uint16(0); i < 16 && len(p.Seqs) < MaxNackSeqs; i++ {
			if blp&(1<<i) != 0 {
				p.Seqs = append(p.Seqs, pid+i+1)
			}
		}
	}
	return p, nil
}

// nackItems groups Seqs into PID/BLP pairs (sequence order with wrap).
func (p *Nack) nackItems(fn func(pid, blp uint16)) {
	if len(p.Seqs) == 0 {
		return
	}
	s := append([]uint16(nil), p.Seqs...)
	base := s[0]
	sort.Slice(s, func(i, j int) bool { return s[i]-base < s[j]-base })
	pid, blp, have := uint16(0), uint16(0), false
	for _, q := range s {
		if have {
			d := q - pid
			if d == 0 {
				continue
			}
			if d <= 16 {
				blp |= 1 << (d - 1)
				continue
			}
			fn(pid, blp)
		}
		pid, blp, have = q, 0, true
	}
	if have {
		fn(pid, blp)
	}
}

// MarshalSize implements Sizer.
func (p *Nack) MarshalSize() int {
	n := 0
	p.nackItems(func(uint16, uint16) { n++ })
	return 12 + 4*n
}

// MarshalTo implements Packet.
func (p *Nack) MarshalTo(dst []byte) (int, error) {
	n := p.MarshalSize()
	if n == 12 {
		return 0, errField
	}
	if n/4-1 > 0xFFFF {
		return 0, errField
	}
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, FmtNACK, TypeRTPFB, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	binary.BigEndian.PutUint32(dst[8:], p.MediaSSRC)
	o := 12
	p.nackItems(func(pid, blp uint16) {
		binary.BigEndian.PutUint16(dst[o:], pid)
		binary.BigEndian.PutUint16(dst[o+2:], blp)
		o += 4
	})
	return n, nil
}

// PLI is a picture loss indication (PSFB FMT 1).
type PLI struct{ SenderSSRC, MediaSSRC uint32 }

func parsePLI(b []byte) (Packet, error) {
	if len(b) < 8 {
		return nil, errShort
	}
	return &PLI{SenderSSRC: binary.BigEndian.Uint32(b), MediaSSRC: binary.BigEndian.Uint32(b[4:])}, nil
}

// MarshalSize implements Sizer.
func (p *PLI) MarshalSize() int { return 12 }

// MarshalTo implements Packet.
func (p *PLI) MarshalTo(dst []byte) (int, error) {
	if len(dst) < 12 {
		return 0, errBufSmall
	}
	header(dst, FmtPLI, TypePSFB, 12, false)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	binary.BigEndian.PutUint32(dst[8:], p.MediaSSRC)
	return 12, nil
}

// FIREntry is one full intra request.
type FIREntry struct {
	SSRC uint32
	Seq  uint8
}

// FIR is a full intra request (PSFB FMT 4, RFC 5104).
type FIR struct {
	SenderSSRC uint32
	Entries    []FIREntry
}

// maxFIREntries bounds a parsed FIR.
const maxFIREntries = 256

func parseFIR(b []byte) (Packet, error) {
	if len(b) < 16 || len(b)%8 != 0 {
		return nil, errShort
	}
	p := &FIR{SenderSSRC: binary.BigEndian.Uint32(b)}
	for o := 8; o+8 <= len(b) && len(p.Entries) < maxFIREntries; o += 8 {
		p.Entries = append(p.Entries, FIREntry{SSRC: binary.BigEndian.Uint32(b[o:]), Seq: b[o+4]})
	}
	return p, nil
}

// MarshalSize implements Sizer.
func (p *FIR) MarshalSize() int { return 12 + 8*len(p.Entries) }

// MarshalTo implements Packet.
func (p *FIR) MarshalTo(dst []byte) (int, error) {
	if len(p.Entries) == 0 || len(p.Entries) > maxFIREntries {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, FmtFIR, TypePSFB, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	binary.BigEndian.PutUint32(dst[8:], 0)
	o := 12
	for _, e := range p.Entries {
		binary.BigEndian.PutUint32(dst[o:], e.SSRC)
		dst[o+4], dst[o+5], dst[o+6], dst[o+7] = e.Seq, 0, 0, 0
		o += 8
	}
	return n, nil
}

// REMB is receiver estimated maximum bitrate (PSFB FMT 15, "REMB").
type REMB struct {
	SenderSSRC uint32
	Bitrate    uint64
	SSRCs      []uint32
}

func parseREMB(b []byte) (Packet, error) {
	if len(b) < 16 {
		return nil, errShort
	}
	p := &REMB{SenderSSRC: binary.BigEndian.Uint32(b)}
	num := int(b[12])
	exp := uint(b[13] >> 2)
	mant := uint64(b[13]&3)<<16 | uint64(binary.BigEndian.Uint16(b[14:]))
	br := mant << exp
	if br>>exp != mant {
		return nil, errMalform
	}
	p.Bitrate = br
	if len(b) < 16+4*num {
		return nil, errShort
	}
	for i := 0; i < num; i++ {
		p.SSRCs = append(p.SSRCs, binary.BigEndian.Uint32(b[16+4*i:]))
	}
	return p, nil
}

// MarshalSize implements Sizer.
func (p *REMB) MarshalSize() int { return 20 + 4*len(p.SSRCs) }

// MarshalTo implements Packet.
func (p *REMB) MarshalTo(dst []byte) (int, error) {
	if len(p.SSRCs) > 255 {
		return 0, errField
	}
	n := p.MarshalSize()
	if len(dst) < n {
		return 0, errBufSmall
	}
	header(dst, FmtAFB, TypePSFB, n, false)
	binary.BigEndian.PutUint32(dst[4:], p.SenderSSRC)
	binary.BigEndian.PutUint32(dst[8:], 0)
	copy(dst[12:], "REMB")
	exp := uint(0)
	mant := p.Bitrate
	for mant >= 1<<18 {
		mant >>= 1
		exp++
	}
	dst[16] = byte(len(p.SSRCs))
	dst[17] = byte(exp<<2) | byte(mant>>16)
	binary.BigEndian.PutUint16(dst[18:], uint16(mant))
	for i, s := range p.SSRCs {
		binary.BigEndian.PutUint32(dst[20+4*i:], s)
	}
	return n, nil
}
