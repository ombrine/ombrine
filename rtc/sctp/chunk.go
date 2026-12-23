package sctp

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"

	"browser/rtc"
)

// Wire format of RFC 9260 (common header, chunks, parameters) plus the
// chunks of RFC 3758 (FORWARD-TSN), RFC 6525 (RE-CONFIG), RFC 8260 (I-DATA,
// I-FORWARD-TSN) and the Zero Checksum Acceptable parameter of RFC 9653.

// Chunk types.
const (
	ctData             = 0
	ctInit             = 1
	ctInitAck          = 2
	ctSack             = 3
	ctHeartbeat        = 4
	ctHeartbeatAck     = 5
	ctAbort            = 6
	ctShutdown         = 7
	ctShutdownAck      = 8
	ctError            = 9
	ctCookieEcho       = 10
	ctCookieAck        = 11
	ctShutdownComplete = 14
	ctIData            = 64
	ctReconfig         = 130
	ctPad              = 132
	ctForwardTSN       = 192
	ctIForwardTSN      = 194
)

// Parameter types.
const (
	ptHeartbeatInfo      = 1
	ptIPv4               = 5
	ptIPv6               = 6
	ptStateCookie        = 7
	ptUnrecognized       = 8
	ptCookiePreservative = 9
	ptHostName           = 11
	ptSupportedAddrTypes = 12
	ptOutgoingReset      = 13
	ptIncomingReset      = 14
	ptSSNTSNReset        = 15
	ptReconfigResponse   = 16
	ptAddOutgoingStreams = 17
	ptAddIncomingStreams = 18
	ptECN                = 0x8000
	ptZeroChecksum       = 0x8001
	ptRandom             = 0x8002
	ptChunkList          = 0x8003
	ptHMACAlgo           = 0x8004
	ptPadding            = 0x8005
	ptSupportedExt       = 0x8008
	ptForwardTSN         = 0xc000
)

// Error causes (RFC 9260 3.3.10, RFC 6525).
const (
	causeInvalidStream       = 1
	causeMissingParam        = 2
	causeStaleCookie         = 3
	causeOutOfResource       = 4
	causeUnrecognizedChunk   = 6
	causeInvalidParam        = 7
	causeUnrecognizedParams  = 8
	causeNoUserData          = 9
	causeCookieWhileShutdown = 10
	causeRestartNewAddrs     = 11
	causeUserAbort           = 12
	causeProtocolViolation   = 13
)

// DATA / I-DATA chunk flags.
const (
	flagEnd       = 1 << 0
	flagBegin     = 1 << 1
	flagUnordered = 1 << 2
	flagImmediate = 1 << 3
	// flagT on ABORT and SHUTDOWN COMPLETE: the verification tag is the
	// sender's own (reflected).
	flagT = 1 << 0
)

// Reconfiguration response results (RFC 6525 4.4).
const (
	reconfigSuccessNothing   = 0
	reconfigSuccessPerformed = 1
	reconfigDenied           = 2
	reconfigErrWrongSSN      = 3
	reconfigErrInProgressReq = 4
	reconfigErrBadSeq        = 5
	reconfigInProgress       = 6
)

// zeroChecksumDTLS is the error detection method id of RFC 9653 for SCTP
// over DTLS.
const zeroChecksumDTLS = 1

const (
	commonHeaderLen = 12
	chunkHeaderLen  = 4
	dataHeaderLen   = 16 // chunk header + TSN, SID, SSN, PPID
	idataHeaderLen  = 20 // chunk header + TSN, SID, reserved, MID, PPID/FSN
	// maxChunksPerPacket bounds the chunks one packet may carry (a 1200
	// byte packet holds at most 75 minimal DATA chunks; DTLS records are at
	// most 16 KiB).
	maxChunksPerPacket = 1024
)

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func errCorrupt(format string, a ...any) error {
	return fmt.Errorf("sctp: "+format+": %w", append(a, rtc.ErrCorrupt)...)
}

// chunk is a parsed chunk header; value aliases the packet.
type chunk struct {
	typ   uint8
	flags uint8
	value []byte
}

// packet is a parsed SCTP packet.
type packet struct {
	srcPort, dstPort uint16
	vtag             uint32
	checksum         uint32
	chunks           []chunk
}

// parsePacket splits b into its common header and chunks. Chunks alias b.
// Checksum verification is the caller's (it depends on RFC 9653 state).
func parsePacket(b []byte, scratch []chunk) (packet, error) {
	var p packet
	if len(b) < commonHeaderLen+chunkHeaderLen {
		return p, errCorrupt("packet too short (%d bytes)", len(b))
	}
	p.srcPort = binary.BigEndian.Uint16(b[0:])
	p.dstPort = binary.BigEndian.Uint16(b[2:])
	p.vtag = binary.BigEndian.Uint32(b[4:])
	p.checksum = binary.LittleEndian.Uint32(b[8:])
	p.chunks = scratch[:0]
	rest := b[commonHeaderLen:]
	for len(rest) > 0 {
		if len(rest) < chunkHeaderLen {
			// Trailing bytes that cannot be a chunk: tolerate up to 3
			// bytes of padding, refuse anything else.
			if len(p.chunks) > 0 && allZero(rest) {
				break
			}
			return p, errCorrupt("truncated chunk header")
		}
		l := int(binary.BigEndian.Uint16(rest[2:]))
		if l < chunkHeaderLen || l > len(rest) {
			return p, errCorrupt("chunk length %d of %d", l, len(rest))
		}
		if len(p.chunks) >= maxChunksPerPacket {
			return p, errCorrupt("more than %d chunks", maxChunksPerPacket)
		}
		p.chunks = append(p.chunks, chunk{typ: rest[0], flags: rest[1], value: rest[chunkHeaderLen:l]})
		pl := pad4(l)
		if pl > len(rest) {
			pl = len(rest)
		}
		rest = rest[pl:]
	}
	if len(p.chunks) == 0 {
		return p, errCorrupt("no chunks")
	}
	return p, nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

func pad4(n int) int { return (n + 3) &^ 3 }

// checksumOK verifies the CRC32c of a packet.
func checksumOK(b []byte) bool {
	want := binary.LittleEndian.Uint32(b[8:])
	var zero [4]byte
	c := crc32.Update(0, castagnoli, b[:8])
	c = crc32.Update(c, castagnoli, zero[:])
	c = crc32.Update(c, castagnoli, b[12:])
	return c == want
}

// packetWriter builds one outgoing packet.
type packetWriter struct {
	b []byte
}

func newPacketWriter(src, dst uint16, vtag uint32, capacity int) *packetWriter {
	b := make([]byte, commonHeaderLen, capacity)
	binary.BigEndian.PutUint16(b[0:], src)
	binary.BigEndian.PutUint16(b[2:], dst)
	binary.BigEndian.PutUint32(b[4:], vtag)
	return &packetWriter{b: b}
}

func (w *packetWriter) len() int { return len(w.b) }

func (w *packetWriter) empty() bool { return len(w.b) == commonHeaderLen }

// beginChunk appends a chunk header and returns the offset of the header,
// to be completed by endChunk.
func (w *packetWriter) beginChunk(typ, flags uint8) int {
	off := len(w.b)
	w.b = append(w.b, typ, flags, 0, 0)
	return off
}

func (w *packetWriter) endChunk(off int) {
	l := len(w.b) - off
	binary.BigEndian.PutUint16(w.b[off+2:], uint16(l))
	for len(w.b)%4 != 0 {
		w.b = append(w.b, 0)
	}
}

func (w *packetWriter) u8(v uint8) { w.b = append(w.b, v) }
func (w *packetWriter) u16(v uint16) {
	w.b = binary.BigEndian.AppendUint16(w.b, v)
}
func (w *packetWriter) u32(v uint32) {
	w.b = binary.BigEndian.AppendUint32(w.b, v)
}
func (w *packetWriter) bytes(v []byte) { w.b = append(w.b, v...) }

// param appends a TLV parameter (padded).
func (w *packetWriter) param(typ uint16, v []byte) {
	w.u16(typ)
	w.u16(uint16(4 + len(v)))
	w.bytes(v)
	for len(w.b)%4 != 0 {
		w.b = append(w.b, 0)
	}
}

// finish writes the checksum (zero when zeroChecksum) and returns the
// packet.
func (w *packetWriter) finish(zeroChecksum bool) []byte {
	binary.LittleEndian.PutUint32(w.b[8:], 0)
	if !zeroChecksum {
		binary.LittleEndian.PutUint32(w.b[8:], crc32.Checksum(w.b, castagnoli))
	}
	return w.b
}

// param is a parsed TLV parameter.
type param struct {
	typ   uint16
	value []byte
}

// maxParams bounds the parameters parsed from one chunk.
const maxParams = 128

// parseParams parses TLV parameters; it stops at the first malformed one
// (returning those before it and an error).
func parseParams(b []byte) ([]param, error) {
	var ps []param
	for len(b) > 0 {
		if len(b) < 4 {
			if allZero(b) {
				break
			}
			return ps, errCorrupt("truncated parameter")
		}
		t := binary.BigEndian.Uint16(b)
		l := int(binary.BigEndian.Uint16(b[2:]))
		if l < 4 || l > len(b) {
			return ps, errCorrupt("parameter length %d of %d", l, len(b))
		}
		if len(ps) >= maxParams {
			return ps, errCorrupt("more than %d parameters", maxParams)
		}
		ps = append(ps, param{typ: t, value: b[4:l]})
		pl := pad4(l)
		if pl > len(b) {
			pl = len(b)
		}
		b = b[pl:]
	}
	return ps, nil
}

// initChunk is INIT or INIT ACK.
type initChunk struct {
	initiateTag uint32
	arwnd       uint32
	numOut      uint16
	numIn       uint16
	initialTSN  uint32

	cookie       []byte // INIT ACK only
	forwardTSN   bool   // Forward-TSN-Supported or FORWARD-TSN in supported extensions
	reconfig     bool   // RE-CONFIG in supported extensions
	idata        bool   // I-DATA (and I-FORWARD-TSN) in supported extensions
	zeroChecksum bool   // Zero Checksum Acceptable with the DTLS method
	unrecognized [][]byte
}

func parseInit(v []byte) (initChunk, error) {
	var c initChunk
	if len(v) < 16 {
		return c, errCorrupt("INIT too short")
	}
	c.initiateTag = binary.BigEndian.Uint32(v)
	c.arwnd = binary.BigEndian.Uint32(v[4:])
	c.numOut = binary.BigEndian.Uint16(v[8:])
	c.numIn = binary.BigEndian.Uint16(v[10:])
	c.initialTSN = binary.BigEndian.Uint32(v[12:])
	if c.initiateTag == 0 || c.numOut == 0 || c.numIn == 0 {
		return c, errCorrupt("INIT with zero tag or stream count")
	}
	ps, err := parseParams(v[16:])
	if err != nil {
		return c, err
	}
	idataExt, iftsnExt := false, false
	for _, p := range ps {
		switch p.typ {
		case ptStateCookie:
			c.cookie = p.value
		case ptForwardTSN:
			c.forwardTSN = true
		case ptSupportedExt:
			for _, t := range p.value {
				switch t {
				case ctForwardTSN:
					c.forwardTSN = true
				case ctReconfig:
					c.reconfig = true
				case ctIData:
					idataExt = true
				case ctIForwardTSN:
					iftsnExt = true
				}
			}
		case ptZeroChecksum:
			if len(p.value) == 4 && binary.BigEndian.Uint32(p.value) == zeroChecksumDTLS {
				c.zeroChecksum = true
			}
		case ptIPv4, ptIPv6, ptCookiePreservative, ptHostName, ptSupportedAddrTypes,
			ptECN, ptRandom, ptChunkList, ptHMACAlgo, ptPadding:
			// Understood or irrelevant over DTLS: ignore.
		default:
			switch p.typ >> 14 {
			case 0: // stop processing, discard
				return c, errCorrupt("unrecognized INIT parameter %#x", p.typ)
			case 1: // stop processing, report
				c.unrecognized = append(c.unrecognized, rawParam(p))
				return c, nil
			case 2: // skip
			case 3: // skip, report
				if len(c.unrecognized) < 8 {
					c.unrecognized = append(c.unrecognized, rawParam(p))
				}
			}
		}
	}
	c.idata = idataExt && iftsnExt
	return c, nil
}

func rawParam(p param) []byte {
	if len(p.value) > 256 {
		p.value = p.value[:256] // bounded reporting
	}
	b := make([]byte, 4, 4+len(p.value))
	binary.BigEndian.PutUint16(b, p.typ)
	binary.BigEndian.PutUint16(b[2:], uint16(4+len(p.value)))
	return append(b, p.value...)
}

// dataChunk is DATA or I-DATA.
type dataChunk struct {
	tsn    uint32
	stream uint16
	ssn    uint16 // DATA
	mid    uint32 // I-DATA
	fsn    uint32 // I-DATA (0 on the first fragment)
	ppid   uint32 // DATA, or I-DATA with B set
	flags  uint8
	data   []byte
}

func (d *dataChunk) begin() bool     { return d.flags&flagBegin != 0 }
func (d *dataChunk) end() bool       { return d.flags&flagEnd != 0 }
func (d *dataChunk) unordered() bool { return d.flags&flagUnordered != 0 }

func parseData(c chunk) (dataChunk, error) {
	var d dataChunk
	d.flags = c.flags
	v := c.value
	if c.typ == ctData {
		if len(v) < 12 {
			return d, errCorrupt("DATA too short")
		}
		d.tsn = binary.BigEndian.Uint32(v)
		d.stream = binary.BigEndian.Uint16(v[4:])
		d.ssn = binary.BigEndian.Uint16(v[6:])
		d.ppid = binary.BigEndian.Uint32(v[8:])
		d.data = v[12:]
		return d, nil
	}
	if len(v) < 16 {
		return d, errCorrupt("I-DATA too short")
	}
	d.tsn = binary.BigEndian.Uint32(v)
	d.stream = binary.BigEndian.Uint16(v[4:])
	d.mid = binary.BigEndian.Uint32(v[8:])
	x := binary.BigEndian.Uint32(v[12:])
	if d.begin() {
		d.ppid = x
	} else {
		d.fsn = x
		if d.fsn == 0 {
			return d, errCorrupt("I-DATA middle fragment with FSN 0")
		}
	}
	d.data = v[16:]
	return d, nil
}

// sackChunk is a parsed SACK.
type sackChunk struct {
	cumTSN uint32
	arwnd  uint32
	gaps   []gapBlock // offsets from cumTSN, as on the wire
	dups   int
}

type gapBlock struct{ start, end uint16 }

func parseSack(v []byte, scratch []gapBlock) (sackChunk, error) {
	var s sackChunk
	if len(v) < 12 {
		return s, errCorrupt("SACK too short")
	}
	s.cumTSN = binary.BigEndian.Uint32(v)
	s.arwnd = binary.BigEndian.Uint32(v[4:])
	ng := int(binary.BigEndian.Uint16(v[8:]))
	nd := int(binary.BigEndian.Uint16(v[10:]))
	if 12+4*ng+4*nd > len(v) {
		return s, errCorrupt("SACK with %d gaps and %d dups in %d bytes", ng, nd, len(v))
	}
	s.gaps = scratch[:0]
	for i := 0; i < ng; i++ {
		o := 12 + 4*i
		g := gapBlock{binary.BigEndian.Uint16(v[o:]), binary.BigEndian.Uint16(v[o+2:])}
		if g.start == 0 || g.end < g.start {
			return s, errCorrupt("bad gap block %d-%d", g.start, g.end)
		}
		s.gaps = append(s.gaps, g)
	}
	s.dups = nd
	return s, nil
}

// forwardTSN is FORWARD-TSN or I-FORWARD-TSN.
type forwardTSN struct {
	newCum  uint32
	streams []fwdStream
}

type fwdStream struct {
	stream    uint16
	unordered bool   // I-FORWARD-TSN
	ssn       uint16 // FORWARD-TSN
	mid       uint32 // I-FORWARD-TSN
}

func parseForwardTSN(c chunk) (forwardTSN, error) {
	var f forwardTSN
	v := c.value
	if len(v) < 4 {
		return f, errCorrupt("FORWARD-TSN too short")
	}
	f.newCum = binary.BigEndian.Uint32(v)
	v = v[4:]
	if c.typ == ctForwardTSN {
		if len(v)%4 != 0 {
			return f, errCorrupt("FORWARD-TSN stream list length %d", len(v))
		}
		for ; len(v) >= 4; v = v[4:] {
			f.streams = append(f.streams, fwdStream{stream: binary.BigEndian.Uint16(v), ssn: binary.BigEndian.Uint16(v[2:])})
		}
		return f, nil
	}
	if len(v)%8 != 0 {
		return f, errCorrupt("I-FORWARD-TSN stream list length %d", len(v))
	}
	for ; len(v) >= 8; v = v[8:] {
		f.streams = append(f.streams, fwdStream{
			stream:    binary.BigEndian.Uint16(v),
			unordered: binary.BigEndian.Uint16(v[2:])&1 != 0,
			mid:       binary.BigEndian.Uint32(v[4:]),
		})
	}
	return f, nil
}

// errorCause is one cause of an ERROR or ABORT chunk.
type errorCause struct {
	code uint16
	info []byte
}

func parseCauses(v []byte) []errorCause {
	var cs []errorCause
	for len(v) >= 4 && len(cs) < 16 {
		code := binary.BigEndian.Uint16(v)
		l := int(binary.BigEndian.Uint16(v[2:]))
		if l < 4 || l > len(v) {
			break
		}
		cs = append(cs, errorCause{code: code, info: v[4:l]})
		pl := pad4(l)
		if pl > len(v) {
			pl = len(v)
		}
		v = v[pl:]
	}
	return cs
}

func causeName(code uint16) string {
	switch code {
	case causeInvalidStream:
		return "invalid stream identifier"
	case causeMissingParam:
		return "missing mandatory parameter"
	case causeStaleCookie:
		return "stale cookie"
	case causeOutOfResource:
		return "out of resource"
	case causeUnrecognizedChunk:
		return "unrecognized chunk type"
	case causeInvalidParam:
		return "invalid mandatory parameter"
	case causeUnrecognizedParams:
		return "unrecognized parameters"
	case causeNoUserData:
		return "no user data"
	case causeCookieWhileShutdown:
		return "cookie received while shutting down"
	case causeRestartNewAddrs:
		return "restart with new addresses"
	case causeUserAbort:
		return "user-initiated abort"
	case causeProtocolViolation:
		return "protocol violation"
	}
	return fmt.Sprintf("cause %d", code)
}

// Serial number arithmetic (RFC 1982) for TSNs, MIDs and SSNs.
func tsnLT(a, b uint32) bool  { return int32(a-b) < 0 }
func tsnLTE(a, b uint32) bool { return int32(a-b) <= 0 }
func ssnLT(a, b uint16) bool  { return int16(a-b) < 0 }
func ssnLTE(a, b uint16) bool { return int16(a-b) <= 0 }
