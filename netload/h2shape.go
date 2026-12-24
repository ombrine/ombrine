package netload

import (
	"bytes"
	"cmp"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"
)

// Chromium HTTP/2 connection shape.
//
// net/http's HTTP/2 client fixes wire details that differ from
// Chromium's: the SETTINGS order and set (it always sends
// SETTINGS_MAX_FRAME_SIZE), the pseudo-header order (:authority,
// :method, :path, :scheme, where Chromium sends :method, :authority,
// :scheme, :path), a random regular header order (map iteration), no
// RFC 7540 priority in HEADERS frames, no RFC 9218 Priority header, and
// :path values added to the HPACK dynamic table. HTTPConfig and Transport
// options cannot change any of these.
//
// For Chromium identities (UAFamilyChromium: Chrome, Edge, the default
// identity, custom "Chrome/" strings) the connection pools are separate
// (poolKey.h2) and:
//  1. the transport's own HTTP/2 configuration carries Chromium's decoder
//     table size, stream window and connection window
//     (configureChromiumHTTP2), so the flow-control and HPACK state the
//     transport keeps is exactly what goes on the wire;
//  2. negotiated "h2" TLS connections are wrapped in h2ShapeConn, which
//     reorders the transport's first SETTINGS frame (keeping its values,
//     less MAX_FRAME_SIZE), and decodes, reorders and re-encodes every
//     outgoing HEADERS block, adding the Priority header and the RFC
//     7540 priority Chromium sends. Every other frame (DATA,
//     WINDOW_UPDATE, PING, RST_STREAM, GOAWAY, SETTINGS ACK) passes
//     through byte for byte, so stream IDs and flow control are the
//     transport's.
//
// HPACK stays consistent because the shaper is the only encoder the
// server sees: it decodes the transport's blocks with a decoder that
// follows the transport's encoder (every block passes through it, in
// order), and encodes them again with its own encoder, whose dynamic
// table the server's decoder follows. Its table size is capped by the
// server's SETTINGS_HEADER_TABLE_SIZE (read from the incoming frames).
//
// Not shaped: connections through an HTTPS proxy (the transport runs TLS
// inside the tunnel itself, without the dialer), which keep net/http's
// frame layout with the Chromium window sizes; HTTP/1.1 is unchanged.

// h2Profile selects the HTTP/2 wire profile of a connection pool.
type h2Profile uint8

const (
	// h2ProfileChromium is the zero value: the default identity's.
	h2ProfileChromium h2Profile = iota
	h2ProfilePlain              // net/http's own (Firefox, Safari, curl, wget, other strings)
)

func h2ProfileFor(p *UAProfile) h2Profile {
	if p != nil && p.Family == UAFamilyChromium {
		return h2ProfileChromium
	}
	return h2ProfilePlain
}

// Chromium's HTTP/2 connection settings (captured from Chromium 156).
const (
	chromiumH2HeaderTableSize   = 65536    // SETTINGS_HEADER_TABLE_SIZE
	chromiumH2InitialWindowSize = 6291456  // SETTINGS_INITIAL_WINDOW_SIZE, 6 MiB
	chromiumH2MaxHeaderListSize = 262144   // SETTINGS_MAX_HEADER_LIST_SIZE, 256 KiB
	chromiumH2ConnWindowUpdate  = 15663105 // stream 0 WINDOW_UPDATE: a 15 MiB connection window
	h2DefaultMaxFrame           = 16384    // RFC 9113 default frame size (no SETTINGS_MAX_FRAME_SIZE)

	h2DefaultHeaderTableSize = 4096      // RFC 7541 initial HPACK dynamic table size
	h2MaxRequestHeaderBlock  = 256 << 10 // bound on a buffered outgoing header block
	h2MaxClientSettings      = 1024      // bound on the transport's SETTINGS payload we reorder
	h2RetainBufCap           = 32 << 10  // larger scratch buffers are dropped after use
	h2MaxTrackedStreams      = 512       // bound on the open streams the priority tree tracks
)

// configureChromiumHTTP2 gives tr Chromium's flow-control windows and
// HPACK decoder table size. The transport then sends these values and
// keeps its accounting by them; h2ShapeConn only reorders them.
// MaxReadFrameSize stays (the shaper drops SETTINGS_MAX_FRAME_SIZE from
// the wire, so peers send at most 16 KiB frames, within it). The encoder
// table stays at the 4096 bytes the shaper's decoder allows.
func configureChromiumHTTP2(tr *http.Transport) {
	var c http.HTTP2Config
	if tr.HTTP2 != nil {
		c = *tr.HTTP2
	}
	c.MaxDecoderHeaderTableSize = chromiumH2HeaderTableSize
	c.MaxEncoderHeaderTableSize = h2DefaultHeaderTableSize
	c.MaxReceiveBufferPerConnection = chromiumH2ConnWindowUpdate
	c.MaxReceiveBufferPerStream = chromiumH2InitialWindowSize
	tr.HTTP2 = &c
}

// chromiumPriorityFor is the RFC 9218 Priority header Chromium sends for
// a request with Sec-Fetch-Dest dest.
func chromiumPriorityFor(dest string) string {
	switch dest {
	case "document", "iframe", "frame":
		return "u=0, i"
	case "style", "font":
		return "u=0"
	case "script":
		return "u=2"
	case "image", "video", "audio", "track", "object", "embed":
		return "i"
	}
	return "u=1, i"
}

// chromiumPriorityLevel maps a Priority header to Chromium's request
// priority (0 HIGHEST, 1 MEDIUM, 2 LOW, 3 LOWEST, 4 IDLE): the urgency,
// RFC 9218's default 3 when the header has none.
func chromiumPriorityLevel(prio string) int {
	for part := range strings.SplitSeq(prio, ",") {
		part = strings.TrimSpace(part)
		if len(part) == 3 && part[0] == 'u' && part[1] == '=' && part[2] >= '0' && part[2] <= '7' {
			return min(int(part[2]-'0'), h2PrioLevels-1)
		}
	}
	return 3
}

// h2PrioLevels is the number of Chromium request priorities; their RFC
// 7540 weights, as wire bytes (weight-1), are chromiumWeights.
const h2PrioLevels = 5

var chromiumWeights = [h2PrioLevels]byte{255, 219, 182, 146, 109}

// h2StreamPrios mirrors Chromium's HTTP/2 priority dependencies: a new
// stream depends, exclusively, on the newest open stream of the same or
// a higher priority (the root when there is none), which keeps the tree
// a chain in priority order. Streams leave it when they end (END_STREAM
// from the server, RST_STREAM either way).
type h2StreamPrios struct {
	mu   sync.Mutex
	open [h2PrioLevels][]uint32
	n    int
}

func (t *h2StreamPrios) add(id uint32, level int) (parent uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := level; i >= 0; i-- {
		if s := t.open[i]; len(s) > 0 {
			parent = s[len(s)-1]
			break
		}
	}
	if t.n >= h2MaxTrackedStreams {
		// ends we never saw: start over (a dependency on a closed
		// stream is allowed, the server gives it default priority)
		for i := range t.open {
			t.open[i] = t.open[i][:0]
		}
		t.n = 0
	}
	t.open[level] = append(t.open[level], id)
	t.n++
	return parent
}

func (t *h2StreamPrios) remove(id uint32) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.open {
		if j := slices.Index(t.open[i], id); j >= 0 {
			t.open[i] = slices.Delete(t.open[i], j, j+1)
			t.n--
			return
		}
	}
}

type tlsConnStater interface {
	ConnectionState() tls.ConnectionState
}

// wrapH2ShapeConn wraps c in the Chromium HTTP/2 shaper if c negotiated
// ALPN "h2"; other connections are returned unchanged.
func wrapH2ShapeConn(c net.Conn) net.Conn {
	st, ok := c.(tlsConnStater)
	if !ok || st.ConnectionState().NegotiatedProtocol != "h2" {
		return c
	}
	return newH2ShapeConn(c, st)
}

func newH2ShapeConn(c net.Conn, st tlsConnStater) *h2ShapeConn {
	sc := &h2ShapeConn{
		Conn:   c,
		stater: st,
		// follows the transport's encoder, whose table is at most
		// h2DefaultHeaderTableSize (configureChromiumHTTP2)
		hdec:         hpack.NewDecoder(h2DefaultHeaderTableSize, nil),
		encTableSize: h2DefaultHeaderTableSize,
	}
	sc.henc = hpack.NewEncoder(&sc.outHbuf)
	return sc
}

type h2WriteState uint8

const (
	h2WPreface h2WriteState = iota
	h2WFrameHeader
	h2WSettingsPayload
	h2WHeadersPayload
	h2WPassPayload
)

type h2ReadState uint8

const (
	h2RFrameHeader h2ReadState = iota
	h2RSettingsPayload
	h2RSkipPayload
)

var (
	errH2RequestHeadersTooLarge = errors.New("netload: outgoing HTTP/2 request header block too large")
	errH2MalformedHeaderFrame   = errors.New("netload: malformed outgoing HTTP/2 HEADERS frame")
)

// h2ShapeConn is a negotiated HTTP/2 TLS connection whose outgoing
// SETTINGS and HEADERS frames are given Chromium's form.
type h2ShapeConn struct {
	net.Conn
	stater tlsConnStater

	prios h2StreamPrios // own lock: never held across I/O

	// read side (the transport's single reader goroutine): frame
	// boundaries of the server's stream, for its
	// SETTINGS_HEADER_TABLE_SIZE and the ends of streams
	rState h2ReadState
	rHdr   [9]byte
	rHdrN  int
	rRem   uint32
	rEnt   [6]byte // a SETTINGS entry so far
	rEntN  int

	// the server's SETTINGS_HEADER_TABLE_SIZE: the latest value and the
	// lowest since the last header block (the encoder must signal both)
	peerMu       sync.Mutex
	peerSet      bool
	peerTable    uint32
	peerTableLow uint32

	// write side (wmu)
	wmu          sync.Mutex
	passthrough  bool
	wState       h2WriteState
	preface      [len(http2.ClientPreface)]byte
	prefaceN     int
	wHdr         [9]byte
	wHdrN        int
	wFrameType   http2.FrameType
	wFrameFlags  http2.Flags
	wRem         uint32
	sentSettings bool
	setBuf       []byte
	inHeaders    bool
	hdrStreamID  uint32
	hdrEndStream bool
	hdrFrameBuf  []byte // payload of the current HEADERS/CONTINUATION frame
	hdrBlock     []byte // the header block so far (HEADERS + CONTINUATION)
	hdec         *hpack.Decoder
	henc         *hpack.Encoder
	outHbuf      bytes.Buffer
	encTableSize uint32
	outWire      []byte
}

func (c *h2ShapeConn) ConnectionState() tls.ConnectionState { return c.stater.ConnectionState() }

func (c *h2ShapeConn) NetConn() net.Conn { return c.Conn }

// Close closes the connection. Like net/http does for a *tls.Conn (which
// it no longer sees), it closes the TCP connection under it when the TLS
// close_notify has not gone out after 250 ms (an unresponsive peer).
func (c *h2ShapeConn) Close() error {
	tc, ok := c.Conn.(*tls.Conn)
	if !ok {
		return c.Conn.Close()
	}
	t := time.AfterFunc(250*time.Millisecond, func() {
		if nc := tc.NetConn(); nc != nil {
			nc.Close()
		}
	})
	defer t.Stop()
	return tc.Close()
}

func (c *h2ShapeConn) notePeerTableSize(v uint32) {
	c.peerMu.Lock()
	if !c.peerSet || v < c.peerTableLow {
		c.peerTableLow = v
	}
	c.peerSet, c.peerTable = true, v
	c.peerMu.Unlock()
}

// applyPeerTableSize gives the encoder the server's table size changes
// since the last header block: the lowest value, then the latest one
// (the encoder then opens the block with both updates), capped at
// h2DefaultHeaderTableSize.
func (c *h2ShapeConn) applyPeerTableSize() {
	c.peerMu.Lock()
	set, low, last := c.peerSet, min(c.peerTableLow, h2DefaultHeaderTableSize), min(c.peerTable, h2DefaultHeaderTableSize)
	c.peerTableLow = c.peerTable
	c.peerMu.Unlock()
	if !set || low == c.encTableSize && last == c.encTableSize {
		return
	}
	if low < last {
		c.henc.SetMaxDynamicTableSize(low)
	}
	c.henc.SetMaxDynamicTableSize(last)
	c.encTableSize = last
}

func (c *h2ShapeConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.sniffServerFrames(p[:n])
	}
	return n, err
}

// sniffServerFrames follows the frames of the server's stream, without
// changing or holding back any byte the transport reads.
func (c *h2ShapeConn) sniffServerFrames(data []byte) {
	for len(data) > 0 {
		switch c.rState {
		case h2RFrameHeader:
			take := min(len(data), 9-c.rHdrN)
			copy(c.rHdr[c.rHdrN:], data[:take])
			c.rHdrN += take
			data = data[take:]
			if c.rHdrN < 9 {
				return
			}
			c.rHdrN = 0
			fLen := uint32(c.rHdr[0])<<16 | uint32(c.rHdr[1])<<8 | uint32(c.rHdr[2])
			fType := http2.FrameType(c.rHdr[3])
			fFlags := http2.Flags(c.rHdr[4])
			fStream := binary.BigEndian.Uint32(c.rHdr[5:9]) & 0x7fffffff
			switch {
			case fStream != 0 && fType == http2.FrameRSTStream,
				fStream != 0 && (fType == http2.FrameData || fType == http2.FrameHeaders) && fFlags&http2.FlagDataEndStream != 0:
				c.prios.remove(fStream)
			}
			if fLen == 0 {
				continue
			}
			c.rRem = fLen
			c.rState = h2RSkipPayload
			if fType == http2.FrameSettings && fFlags&http2.FlagSettingsAck == 0 {
				c.rEntN = 0
				c.rState = h2RSettingsPayload
			}
		case h2RSettingsPayload:
			// entry by entry, whatever the frame's size
			take := min(len(data), int(c.rRem), len(c.rEnt)-c.rEntN)
			c.rEntN += copy(c.rEnt[c.rEntN:], data[:take])
			c.rRem -= uint32(take)
			data = data[take:]
			if c.rEntN == len(c.rEnt) {
				c.rEntN = 0
				if http2.SettingID(binary.BigEndian.Uint16(c.rEnt[:])) == http2.SettingHeaderTableSize {
					c.notePeerTableSize(binary.BigEndian.Uint32(c.rEnt[2:]))
				}
			}
			if c.rRem == 0 {
				c.rState = h2RFrameHeader
			}
		case h2RSkipPayload:
			take := min(len(data), int(c.rRem))
			c.rRem -= uint32(take)
			data = data[take:]
			if c.rRem == 0 {
				c.rState = h2RFrameHeader
			}
		}
	}
}

// Write shapes the transport's frames. Bytes of a SETTINGS or header
// block are held until the frame (or block) is complete; the transport
// always finishes a frame it starts, under its own write lock.
func (c *h2ShapeConn) Write(p []byte) (int, error) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	if c.passthrough {
		return c.Conn.Write(p)
	}
	origLen := len(p)
	c.outWire = c.outWire[:0]
	flushOut := func() error {
		if len(c.outWire) == 0 {
			return nil
		}
		err := writeFull(c.Conn, c.outWire)
		c.outWire = c.outWire[:0]
		return err
	}

	for len(p) > 0 {
		switch c.wState {
		case h2WPreface:
			take := min(len(p), len(c.preface)-c.prefaceN)
			copy(c.preface[c.prefaceN:], p[:take])
			c.prefaceN += take
			p = p[take:]
			if c.prefaceN < len(c.preface) {
				continue
			}
			c.outWire = append(c.outWire, c.preface[:]...)
			if string(c.preface[:]) != http2.ClientPreface {
				// not HTTP/2: leave the connection alone
				c.passthrough = true
				c.outWire = append(c.outWire, p...)
				if err := flushOut(); err != nil {
					return 0, err
				}
				return origLen, nil
			}
			c.wState = h2WFrameHeader

		case h2WFrameHeader:
			take := min(len(p), 9-c.wHdrN)
			copy(c.wHdr[c.wHdrN:], p[:take])
			c.wHdrN += take
			p = p[take:]
			if c.wHdrN < 9 {
				continue
			}
			c.wHdrN = 0
			fLen := uint32(c.wHdr[0])<<16 | uint32(c.wHdr[1])<<8 | uint32(c.wHdr[2])
			fType := http2.FrameType(c.wHdr[3])
			fFlags := http2.Flags(c.wHdr[4])
			fStream := binary.BigEndian.Uint32(c.wHdr[5:9]) & 0x7fffffff
			c.wFrameType = fType
			c.wFrameFlags = fFlags
			c.wRem = fLen

			switch {
			case !c.sentSettings && fType == http2.FrameSettings && fFlags&http2.FlagSettingsAck == 0 &&
				fStream == 0 && fLen <= h2MaxClientSettings && fLen%6 == 0:
				c.setBuf = c.setBuf[:0]
				c.wState = h2WSettingsPayload
				if fLen == 0 {
					c.sentSettings = true
					c.outWire = appendChromiumSettings(c.outWire, nil)
					c.wState = h2WFrameHeader
				}
			case fType == http2.FrameHeaders && !c.inHeaders:
				if fLen > h2MaxRequestHeaderBlock {
					return 0, errH2RequestHeadersTooLarge
				}
				c.inHeaders = true
				c.hdrStreamID = fStream
				c.hdrEndStream = fFlags&http2.FlagHeadersEndStream != 0
				c.hdrBlock = c.hdrBlock[:0]
				c.hdrFrameBuf = c.hdrFrameBuf[:0]
				c.wState = h2WHeadersPayload
				if fLen == 0 {
					if err := c.finishHeadersFrame(); err != nil {
						return 0, err
					}
					c.wState = h2WFrameHeader
				}
			case fType == http2.FrameContinuation && c.inHeaders && fStream == c.hdrStreamID:
				if uint64(len(c.hdrBlock))+uint64(fLen) > h2MaxRequestHeaderBlock {
					return 0, errH2RequestHeadersTooLarge
				}
				c.hdrFrameBuf = c.hdrFrameBuf[:0]
				c.wState = h2WHeadersPayload
				if fLen == 0 {
					if err := c.finishHeadersFrame(); err != nil {
						return 0, err
					}
					c.wState = h2WFrameHeader
				}
			case c.inHeaders:
				// RFC 9113 §6.10: nothing may come between a HEADERS
				// frame and its CONTINUATION frames
				return 0, errH2MalformedHeaderFrame
			default:
				if fType == http2.FrameRSTStream && fStream != 0 {
					c.prios.remove(fStream)
				}
				c.outWire = append(c.outWire, c.wHdr[:]...)
				if fLen > 0 {
					c.wState = h2WPassPayload
				}
			}

		case h2WSettingsPayload:
			take := min(len(p), int(c.wRem))
			c.setBuf = append(c.setBuf, p[:take]...)
			c.wRem -= uint32(take)
			p = p[take:]
			if c.wRem == 0 {
				c.sentSettings = true
				c.outWire = appendChromiumSettings(c.outWire, c.setBuf)
				c.setBuf = c.setBuf[:0]
				c.wState = h2WFrameHeader
			}

		case h2WHeadersPayload:
			take := min(len(p), int(c.wRem))
			c.hdrFrameBuf = append(c.hdrFrameBuf, p[:take]...)
			c.wRem -= uint32(take)
			p = p[take:]
			if c.wRem == 0 {
				if err := c.finishHeadersFrame(); err != nil {
					return 0, err
				}
				c.wState = h2WFrameHeader
			}

		case h2WPassPayload:
			if err := flushOut(); err != nil {
				return 0, err
			}
			take := min(len(p), int(c.wRem))
			if err := writeFull(c.Conn, p[:take]); err != nil {
				return 0, err
			}
			c.wRem -= uint32(take)
			p = p[take:]
			if c.wRem == 0 {
				c.wState = h2WFrameHeader
			}
		}
	}

	if err := flushOut(); err != nil {
		return 0, err
	}
	if cap(c.outWire) > h2RetainBufCap {
		c.outWire = nil
	}
	return origLen, nil
}

func (c *h2ShapeConn) finishHeadersFrame() error {
	frag := c.hdrFrameBuf
	if c.wFrameType == http2.FrameHeaders {
		padLen := 0
		if c.wFrameFlags&http2.FlagHeadersPadded != 0 {
			if len(frag) < 1 {
				return errH2MalformedHeaderFrame
			}
			padLen = int(frag[0])
			frag = frag[1:]
		}
		if c.wFrameFlags&http2.FlagHeadersPriority != 0 {
			if len(frag) < 5 {
				return errH2MalformedHeaderFrame
			}
			frag = frag[5:]
		}
		if padLen > len(frag) {
			return errH2MalformedHeaderFrame
		}
		frag = frag[:len(frag)-padLen]
	}
	if len(c.hdrBlock)+len(frag) > h2MaxRequestHeaderBlock {
		return errH2RequestHeadersTooLarge
	}
	c.hdrBlock = append(c.hdrBlock, frag...)
	c.hdrFrameBuf = c.hdrFrameBuf[:0]

	var endHeaders bool
	if c.wFrameType == http2.FrameHeaders {
		endHeaders = c.wFrameFlags&http2.FlagHeadersEndHeaders != 0
	} else {
		endHeaders = c.wFrameFlags&http2.FlagContinuationEndHeaders != 0
	}
	if !endHeaders {
		return nil
	}
	c.inHeaders = false
	err := c.emitShapedHeaders()
	c.hdrBlock = c.hdrBlock[:0]
	if cap(c.hdrBlock) > h2RetainBufCap {
		c.hdrBlock = nil
	}
	if cap(c.hdrFrameBuf) > h2RetainBufCap {
		c.hdrFrameBuf = nil
	}
	if c.outHbuf.Cap() > h2RetainBufCap {
		c.outHbuf = bytes.Buffer{}
	}
	return err
}

// emitShapedHeaders decodes the transport's header block and appends it
// to outWire in Chromium's order and encoding.
func (c *h2ShapeConn) emitShapedHeaders() error {
	fields, err := c.hdec.DecodeFull(c.hdrBlock)
	if err != nil {
		return err
	}
	c.applyPeerTableSize()

	var pseudos, regulars []hpack.HeaderField
	isNav := false
	prio, dest := "", ""
	for _, f := range fields {
		if strings.HasPrefix(f.Name, ":") {
			pseudos = append(pseudos, f)
			continue
		}
		regulars = append(regulars, f)
		switch f.Name {
		case "sec-fetch-mode":
			isNav = isNav || f.Value == "navigate"
		case "upgrade-insecure-requests":
			isNav = true
		case "priority":
			prio = f.Value
		case "sec-fetch-dest":
			dest = f.Value
		}
	}

	isRequest := len(pseudos) > 0
	// the encoder writes into outHbuf (newH2ShapeConn)
	c.outHbuf.Reset()
	if isRequest {
		if prio == "" {
			prio = chromiumPriorityFor(dest)
			regulars = append(regulars, hpack.HeaderField{Name: "priority", Value: prio})
		}
		slices.SortStableFunc(pseudos, func(a, b hpack.HeaderField) int {
			return cmp.Compare(chromiumPseudoRank(a.Name), chromiumPseudoRank(b.Name))
		})
		order := chromiumSubHeaderRank
		if isNav {
			order = chromiumNavHeaderRank
		}
		slices.SortStableFunc(regulars, func(a, b hpack.HeaderField) int {
			ra, rb := headerRank(order, a.Name), headerRank(order, b.Name)
			if ra != rb {
				return cmp.Compare(ra, rb)
			}
			if ra == chromiumCustomHeaderRank {
				return cmp.Compare(a.Name, b.Name)
			}
			return 0
		})
		for _, f := range pseudos {
			if f.Name == ":path" && f.Value != "/" && f.Value != "/index.html" && !f.Sensitive {
				// Chromium sends other paths as literals without
				// indexing (static name 4). A pending table size
				// update must open the block: :method, written by the
				// encoder, always comes first.
				c.outHbuf.Write(appendHPACKPathNoIdx(nil, f.Value))
				continue
			}
			if err := c.henc.WriteField(f); err != nil {
				return err
			}
		}
	}
	for _, f := range regulars { // trailers keep their order
		if err := c.henc.WriteField(f); err != nil {
			return err
		}
	}

	block := c.outHbuf.Bytes()
	var prioBytes [5]byte
	overhead := 0
	flags := http2.Flags(0)
	if c.hdrEndStream {
		flags |= http2.FlagHeadersEndStream
	}
	if isRequest {
		level := chromiumPriorityLevel(prio)
		parent := c.prios.add(c.hdrStreamID, level)
		flags |= http2.FlagHeadersPriority
		binary.BigEndian.PutUint32(prioBytes[:4], 0x80000000|parent) // exclusive
		prioBytes[4] = chromiumWeights[level]
		overhead = 5
	}

	first := block[:min(len(block), h2DefaultMaxFrame-overhead)]
	rest := block[len(first):]
	if len(rest) == 0 {
		flags |= http2.FlagHeadersEndHeaders
	}
	c.outWire = appendFrameHeader(c.outWire, uint32(overhead+len(first)), http2.FrameHeaders, flags, c.hdrStreamID)
	c.outWire = append(c.outWire, prioBytes[:overhead]...)
	c.outWire = append(c.outWire, first...)
	for len(rest) > 0 {
		chunk := rest[:min(len(rest), h2DefaultMaxFrame)]
		rest = rest[len(chunk):]
		cflags := http2.Flags(0)
		if len(rest) == 0 {
			cflags = http2.FlagContinuationEndHeaders
		}
		c.outWire = appendFrameHeader(c.outWire, uint32(len(chunk)), http2.FrameContinuation, cflags, c.hdrStreamID)
		c.outWire = append(c.outWire, chunk...)
	}
	return nil
}

// appendChromiumSettings appends the transport's initial SETTINGS frame
// (payload) in Chromium's order: HEADER_TABLE_SIZE, ENABLE_PUSH,
// MAX_CONCURRENT_STREAMS, INITIAL_WINDOW_SIZE, MAX_HEADER_LIST_SIZE, then
// any other in the transport's order. The values are the transport's,
// so the wire never announces a window or table the transport does not
// keep, with two changes that only ask less of the server:
// MAX_FRAME_SIZE is left out (the server then sends frames of at most
// 16 KiB, within the transport's read limit) and MAX_HEADER_LIST_SIZE is
// at most Chromium's 256 KiB (net/http adds 320 bytes of slack to its
// own limit).
func appendChromiumSettings(dst, payload []byte) []byte {
	var in []http2.Setting
	for i := 0; i+6 <= len(payload); i += 6 {
		in = append(in, http2.Setting{
			ID:  http2.SettingID(binary.BigEndian.Uint16(payload[i:])),
			Val: binary.BigEndian.Uint32(payload[i+2:]),
		})
	}
	rank := func(id http2.SettingID) int {
		switch id {
		case http2.SettingHeaderTableSize:
			return 0
		case http2.SettingEnablePush:
			return 1
		case http2.SettingMaxConcurrentStreams:
			return 2
		case http2.SettingInitialWindowSize:
			return 3
		case http2.SettingMaxHeaderListSize:
			return 4
		}
		return 5
	}
	slices.SortStableFunc(in, func(a, b http2.Setting) int { return cmp.Compare(rank(a.ID), rank(b.ID)) })
	out := in[:0]
	for _, s := range in {
		switch s.ID {
		case http2.SettingMaxFrameSize:
			continue
		case http2.SettingMaxHeaderListSize:
			s.Val = min(s.Val, chromiumH2MaxHeaderListSize)
		}
		out = append(out, s)
	}
	dst = appendFrameHeader(dst, uint32(len(out)*6), http2.FrameSettings, 0, 0)
	var b [6]byte
	for _, s := range out {
		binary.BigEndian.PutUint16(b[:2], uint16(s.ID))
		binary.BigEndian.PutUint32(b[2:], s.Val)
		dst = append(dst, b[:]...)
	}
	return dst
}

func appendFrameHeader(dst []byte, length uint32, ftype http2.FrameType, flags http2.Flags, streamID uint32) []byte {
	return append(dst, byte(length>>16), byte(length>>8), byte(length), byte(ftype), byte(flags),
		byte(streamID>>24)&0x7f, byte(streamID>>16), byte(streamID>>8), byte(streamID))
}

// appendHPACKPathNoIdx encodes ":path: val" as an RFC 7541 §6.2.2
// literal without indexing with static name index 4, Huffman-coded when
// that is shorter.
func appendHPACKPathNoIdx(dst []byte, val string) []byte {
	dst = append(dst, 0x04)
	if hl := hpack.HuffmanEncodeLength(val); hl < uint64(len(val)) {
		dst = appendHPACKInt(dst, 0x80, 7, hl)
		return hpack.AppendHuffmanString(dst, val)
	}
	dst = appendHPACKInt(dst, 0x00, 7, uint64(len(val)))
	return append(dst, val...)
}

func appendHPACKInt(dst []byte, prefix byte, bits uint, n uint64) []byte {
	maxVal := uint64(1)<<bits - 1
	if n < maxVal {
		return append(dst, prefix|byte(n))
	}
	dst = append(dst, prefix|byte(maxVal))
	n -= maxVal
	for n >= 128 {
		dst = append(dst, byte(n&0x7f)|0x80)
		n >>= 7
	}
	return append(dst, byte(n))
}

func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func chromiumPseudoRank(name string) int {
	switch name {
	case ":method":
		return 0
	case ":authority":
		return 1
	case ":scheme":
		return 2
	case ":path":
		return 3
	case ":protocol":
		return 4
	}
	return 5
}

const chromiumCustomHeaderRank = 50

func headerRank(table map[string]int, name string) int {
	if r, ok := table[name]; ok {
		return r
	}
	return chromiumCustomHeaderRank
}

// Chromium's regular header order for navigations (document, iframe).
// Other headers sit at chromiumCustomHeaderRank (after accept, before
// sec-fetch-*), in name order.
var chromiumNavHeaderRank = map[string]int{
	"content-length":              1,
	"cache-control":               2,
	"pragma":                      3,
	"sec-ch-ua":                   10,
	"sec-ch-ua-mobile":            11,
	"sec-ch-ua-platform":          12,
	"sec-ch-ua-full-version":      13,
	"sec-ch-ua-arch":              14,
	"sec-ch-ua-platform-version":  15,
	"sec-ch-ua-model":             16,
	"sec-ch-ua-bitness":           17,
	"sec-ch-ua-wow64":             18,
	"sec-ch-ua-full-version-list": 19,
	"sec-ch-ua-form-factors":      20,
	"upgrade-insecure-requests":   25,
	"origin":                      26,
	"content-type":                27,
	"user-agent":                  30,
	"accept":                      31,
	"sec-gpc":                     55,
	"sec-fetch-site":              60,
	"sec-fetch-mode":              61,
	"sec-fetch-user":              62,
	"sec-fetch-dest":              63,
	"referer":                     70,
	"accept-encoding":             71,
	"accept-language":             72,
	"cookie":                      80,
	"priority":                    90,
}

// Chromium's regular header order for subresources (style, script,
// image, font, fetch/XHR, media).
var chromiumSubHeaderRank = map[string]int{
	"content-length":              1,
	"cache-control":               2,
	"pragma":                      3,
	"origin":                      5,
	"sec-ch-ua-platform":          10,
	"user-agent":                  11,
	"sec-ch-ua":                   12,
	"sec-ch-ua-mobile":            13,
	"sec-ch-ua-full-version":      14,
	"sec-ch-ua-arch":              15,
	"sec-ch-ua-platform-version":  16,
	"sec-ch-ua-model":             17,
	"sec-ch-ua-bitness":           18,
	"sec-ch-ua-wow64":             19,
	"sec-ch-ua-full-version-list": 20,
	"sec-ch-ua-form-factors":      21,
	"content-type":                25,
	"accept":                      30,
	"sec-gpc":                     55,
	"sec-fetch-site":              60,
	"sec-fetch-mode":              61,
	"sec-fetch-dest":              62,
	"referer":                     70,
	"accept-encoding":             71,
	"accept-language":             72,
	"cookie":                      80,
	"priority":                    90,
}
