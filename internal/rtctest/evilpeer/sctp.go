package evilpeer

import (
	"encoding/binary"
	"hash/crc32"
)

// Minimal SCTP (RFC 9260) for the hostile peer: it answers the victim's
// INIT, acknowledges its DATA (cumulative only), echoes HEARTBEATs,
// grants stream resets and DCEP opens, and otherwise sends whatever the
// attack scripts build. It never retransmits.

// SCTP chunk types used by the scripts.
const (
	ChunkData         = 0
	ChunkInit         = 1
	ChunkInitAck      = 2
	ChunkSack         = 3
	ChunkHeartbeat    = 4
	ChunkHeartbeatAck = 5
	ChunkAbort        = 6
	ChunkShutdown     = 7
	ChunkShutdownAck  = 8
	ChunkError        = 9
	ChunkCookieEcho   = 10
	ChunkCookieAck    = 11
	ChunkIData        = 64
	ChunkReconfig     = 130
	ChunkForwardTSN   = 192
)

// DATA chunk flags.
const (
	FlagEnd       = 1
	FlagBegin     = 2
	FlagUnordered = 4
)

// Data channel PPIDs.
const (
	PPIDDCEP   = 50
	PPIDString = 51
	PPIDBinary = 53
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

type sctpState struct {
	victimTag   uint32 // the victim's initiate tag: our verification tag
	myTag       uint32
	victimTSN   uint32 // next expected TSN from the victim (cumulative+1)
	myTSN       uint32 // next TSN we assign
	established bool
	seqs        map[uint16]uint16 // next SSN per stream
	myReq       uint32            // our next reset request sequence
}

// Chunk is one SCTP chunk to send.
type Chunk struct {
	Type  byte
	Flags byte
	Value []byte
}

// SCTPPacket builds an SCTP packet with the victim's tag and a valid
// CRC32c. tag 0 uses the association's tag.
func (p *Peer) SCTPPacket(tag uint32, chunks ...Chunk) []byte {
	if tag == 0 {
		tag = p.sctp.victimTag
	}
	n := 12
	for _, c := range chunks {
		n += (4 + len(c.Value) + 3) &^ 3
	}
	b := make([]byte, 12, n)
	binary.BigEndian.PutUint16(b, 5000)
	binary.BigEndian.PutUint16(b[2:], p.off.sctpPort)
	binary.BigEndian.PutUint32(b[4:], tag)
	for _, c := range chunks {
		b = append(b, c.Type, c.Flags, 0, 0)
		binary.BigEndian.PutUint16(b[len(b)-2:], uint16(4+len(c.Value)))
		b = append(b, c.Value...)
		for len(b)%4 != 0 {
			b = append(b, 0)
		}
	}
	binary.LittleEndian.PutUint32(b[8:], crc32.Checksum(b, castagnoli))
	return b
}

// SendChunks sends chunks in one SCTP packet over DTLS.
func (p *Peer) SendChunks(chunks ...Chunk) { p.SendDTLS(p.SCTPPacket(0, chunks...)) }

// NextTSN returns the TSN the next DataChunk call will use (and reserves
// it).
func (p *Peer) NextTSN() uint32 {
	t := p.sctp.myTSN
	p.sctp.myTSN++
	return t
}

// DataChunk builds a DATA chunk with the next TSN. ssn < 0 takes the
// stream's next SSN (advanced when flags has FlagEnd and no
// FlagUnordered).
func (p *Peer) DataChunk(stream uint16, ssn int, ppid uint32, flags byte, data []byte) Chunk {
	return p.DataChunkTSN(p.NextTSN(), stream, ssn, ppid, flags, data)
}

// DataChunkTSN is DataChunk with an explicit TSN.
func (p *Peer) DataChunkTSN(tsn uint32, stream uint16, ssn int, ppid uint32, flags byte, data []byte) Chunk {
	if p.sctp.seqs == nil {
		p.sctp.seqs = map[uint16]uint16{}
	}
	s := uint16(ssn)
	if ssn < 0 {
		s = p.sctp.seqs[stream]
		if flags&FlagEnd != 0 && flags&FlagUnordered == 0 {
			p.sctp.seqs[stream] = s + 1
		}
	}
	v := make([]byte, 12+len(data))
	binary.BigEndian.PutUint32(v, tsn)
	binary.BigEndian.PutUint16(v[4:], stream)
	binary.BigEndian.PutUint16(v[6:], s)
	binary.BigEndian.PutUint32(v[8:], ppid)
	copy(v[12:], data)
	return Chunk{Type: ChunkData, Flags: flags, Value: v}
}

// SendMessage sends a complete message in one DATA chunk.
func (p *Peer) SendMessage(stream uint16, ppid uint32, data []byte) {
	p.SendChunks(p.DataChunk(stream, -1, ppid, FlagBegin|FlagEnd, data))
}

// DCEPOpen builds a DATA_CHANNEL_OPEN (reliable, ordered).
func DCEPOpen(label, protocol string) []byte {
	b := make([]byte, 12, 12+len(label)+len(protocol))
	b[0] = 0x03
	binary.BigEndian.PutUint16(b[8:], uint16(len(label)))
	binary.BigEndian.PutUint16(b[10:], uint16(len(protocol)))
	b = append(b, label...)
	return append(b, protocol...)
}

// StreamParity is the parity of stream ids the peer must use (even when
// it is the DTLS client).
func (p *Peer) StreamParity() uint16 {
	if p.cfg.Active {
		return 0
	}
	return 1
}

func (p *Peer) handleSCTP(b []byte) {
	if len(b) < 16 {
		return
	}
	p.stats.SCTPPackets++
	var reply []Chunk
	sack := false
	for off := 12; off+4 <= len(b); {
		typ, flags := b[off], b[off+1]
		n := int(binary.BigEndian.Uint16(b[off+2:]))
		if n < 4 || off+n > len(b) {
			break
		}
		v := b[off+4 : off+n]
		off += (n + 3) &^ 3
		switch typ {
		case ChunkInit:
			if len(v) < 16 {
				return
			}
			p.sctp.victimTag = binary.BigEndian.Uint32(v)
			p.sctp.victimTSN = binary.BigEndian.Uint32(v[12:])
			if p.sctp.myTag == 0 {
				p.sctp.myTag = 0x0e71_0001
				p.sctp.myTSN = 1000
				p.sctp.myReq = 1000
			}
			ack := make([]byte, 16)
			binary.BigEndian.PutUint32(ack, p.sctp.myTag)
			binary.BigEndian.PutUint32(ack[4:], 1<<20)
			binary.BigEndian.PutUint16(ack[8:], 65535)
			binary.BigEndian.PutUint16(ack[10:], 65535)
			binary.BigEndian.PutUint32(ack[12:], p.sctp.myTSN)
			ack = append(ack, 0, 7, 0, 12, 'e', 'v', 'i', 'l', 'c', 'o', 'o', 'k') // state cookie
			ack = append(ack, 0xc0, 0, 0, 4)                                       // Forward-TSN supported
			ack = append(ack, 0x80, 0x08, 0, 6, 0x82, 0xc0, 0, 0)                  // supported extensions
			p.SendDTLS(p.SCTPPacket(p.sctp.victimTag, Chunk{Type: ChunkInitAck, Value: ack}))
		case ChunkCookieEcho:
			p.sctp.established = true
			reply = append(reply, Chunk{Type: ChunkCookieAck})
		case ChunkData:
			if len(v) < 12 {
				continue
			}
			p.stats.SCTPData++
			tsn := binary.BigEndian.Uint32(v)
			if tsn == p.sctp.victimTSN {
				p.sctp.victimTSN++
			}
			sack = true
			if flags&3 == 3 && binary.BigEndian.Uint32(v[8:]) == PPIDDCEP && len(v) > 12 && v[12] == 0x03 {
				p.stats.DCEPOpens++
				stream := binary.BigEndian.Uint16(v[4:])
				reply = append(reply, p.DataChunk(stream, -1, PPIDDCEP, FlagBegin|FlagEnd, []byte{0x02}))
			}
		case ChunkHeartbeat:
			reply = append(reply, Chunk{Type: ChunkHeartbeatAck, Value: append([]byte(nil), v...)})
		case ChunkAbort:
			p.stats.SCTPAbort = true
			if len(v) >= 2 {
				p.stats.AbortCause = binary.BigEndian.Uint16(v)
			}
			p.sctp.established = false
		case ChunkError:
			p.stats.SCTPErrors++
		case ChunkShutdown:
			reply = append(reply, Chunk{Type: ChunkShutdownAck})
		case ChunkReconfig:
			// Grant Outgoing SSN Reset Requests (param 13).
			for q := 0; q+4 <= len(v); {
				pt := binary.BigEndian.Uint16(v[q:])
				pl := int(binary.BigEndian.Uint16(v[q+2:]))
				if pl < 4 || q+pl > len(v) {
					break
				}
				if pt == 13 && pl >= 16 {
					p.stats.ResetRequests++
					seq := binary.BigEndian.Uint32(v[q+4:])
					r := make([]byte, 12)
					binary.BigEndian.PutUint16(r, 16)
					binary.BigEndian.PutUint16(r[2:], 12)
					binary.BigEndian.PutUint32(r[4:], seq)
					binary.BigEndian.PutUint32(r[8:], 1) // success performed
					reply = append(reply, Chunk{Type: ChunkReconfig, Value: r})
					// Reset our side of those streams too, as browsers do.
					req := make([]byte, 16, 16+pl-16)
					binary.BigEndian.PutUint16(req, 13)
					binary.BigEndian.PutUint32(req[4:], p.sctp.myReq)
					binary.BigEndian.PutUint32(req[8:], seq)
					binary.BigEndian.PutUint32(req[12:], p.sctp.myTSN-1)
					req = append(req, v[q+16:q+pl]...)
					binary.BigEndian.PutUint16(req[2:], uint16(len(req)))
					p.sctp.myReq++
					reply = append(reply, Chunk{Type: ChunkReconfig, Value: req})
					for s := q + 16; s+2 <= q+pl; s += 2 {
						delete(p.sctp.seqs, binary.BigEndian.Uint16(v[s:]))
					}
				}
				q += (pl + 3) &^ 3
			}
		}
	}
	if sack {
		s := make([]byte, 12)
		binary.BigEndian.PutUint32(s, p.sctp.victimTSN-1)
		binary.BigEndian.PutUint32(s[4:], 1<<20)
		reply = append([]Chunk{{Type: ChunkSack, Value: s}}, reply...)
	}
	if len(reply) > 0 {
		p.SendChunks(reply...)
	}
}
