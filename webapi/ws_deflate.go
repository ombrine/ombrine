package webapi

// RFC 7692 permessage-deflate compression/decompression and frame header
// parsing for WebSocket connections.

import (
	"bufio"
	"bytes"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"sync"

	"browser/netload"
)

const (
	// Decompression bomb bounds for permessage-deflate: once an
	// inflated message exceeds wsBombMinBytes, its output may not
	// exceed wsBombRatio times its compressed wire length. Inflated
	// output is always capped at wsMaxMessage too.
	wsBombRatio    = 100
	wsBombMinBytes = 4 << 20 // 4 MiB

	// wsMaxEmptyFrames bounds empty continuation frames in one message
	// so a hostile peer cannot spin the reader with zero-length frames.
	wsMaxEmptyFrames = 1024

	// wsDeflateMaxScratch caps the reusable compress output buffer kept
	// between messages so one large send does not pin multi-MiB memory.
	wsDeflateMaxScratch = 256 << 10
)

var (
	errWSDeflateTooLarge = errors.New("websocket: inflated message exceeds max size")
	errWSDeflateBomb     = errors.New("websocket: decompression ratio limit exceeded")
	errWSDeflateCorrupt  = errors.New("websocket: invalid compressed message")
	errWSDeflateBudget   = errors.New("websocket: network memory budget exhausted")
)

var (
	wsFlushTail = []byte{0x00, 0x00, 0xff, 0xff}
	// wsInflateTail appends the RFC 7692 §7.2.2 sync-flush tail
	// (0x00 0x00 0xff 0xff) followed by an empty BFINAL=1 stored block
	// (0x01 0x00 0x00 0xff 0xff) so compress/flate returns io.EOF at
	// the end of a sync-flushed message without mistaking it for a
	// truncated stream.
	wsInflateTail = [9]byte{0x00, 0x00, 0xff, 0xff, 0x01, 0x00, 0x00, 0xff, 0xff}

	// Pools for stateless flate.Writers (client_no_context_takeover or
	// client_max_window_bits < 15) so idle connections do not each pin
	// ~820 KiB of compressor tables.
	wsFlateDefaultPool = sync.Pool{
		New: func() any {
			w, _ := flate.NewWriter(io.Discard, flate.DefaultCompression)
			return w
		},
	}
	wsFlateHuffmanPool = sync.Pool{
		New: func() any {
			w, _ := flate.NewWriter(io.Discard, flate.HuffmanOnly)
			return w
		},
	}
)

// wsTailReader feeds compressed message bytes followed by wsInflateTail.
// It implements io.ByteReader so compress/flate reads without buffering
// ahead, letting us verify that every byte of data was consumed.
type wsTailReader struct {
	data    []byte
	dataOff int
	tailOff int
}

func (r *wsTailReader) Read(p []byte) (int, error) {
	if r.dataOff < len(r.data) {
		n := copy(p, r.data[r.dataOff:])
		r.dataOff += n
		return n, nil
	}
	if r.tailOff < len(wsInflateTail) {
		n := copy(p, wsInflateTail[r.tailOff:])
		r.tailOff += n
		return n, nil
	}
	return 0, io.EOF
}

func (r *wsTailReader) ReadByte() (byte, error) {
	if r.dataOff < len(r.data) {
		b := r.data[r.dataOff]
		r.dataOff++
		return b, nil
	}
	if r.tailOff < len(wsInflateTail) {
		b := wsInflateTail[r.tailOff]
		r.tailOff++
		return b, nil
	}
	return 0, io.EOF
}

// wsDeflater compresses outgoing WebSocket messages (writer goroutine
// only). Go's compress/flate uses a fixed 32 KiB LZ77 window; when the
// server negotiates client_max_window_bits < 15, we use flate.HuffmanOnly
// so zero back-references are emitted (valid for every window size 8..15).
type wsDeflater struct {
	noContextTakeover bool
	huffmanOnly       bool
	buf               bytes.Buffer
	w                 *flate.Writer // persistent only when context takeover is active
}

func newWSDeflater(cfg netload.WebSocketDeflate) *wsDeflater {
	bits := cfg.ClientMaxWindowBits
	if bits == 0 {
		bits = 15
	}
	return &wsDeflater{
		noContextTakeover: cfg.ClientNoContextTakeover,
		huffmanOnly:       bits < 15,
	}
}

// trimScratch resets the compression output buffer, releasing its backing
// slice if it grew beyond wsDeflateMaxScratch. Safe to call with a
// persistent flate.Writer because &d.buf does not move.
func (d *wsDeflater) trimScratch() {
	if d.buf.Cap() > wsDeflateMaxScratch {
		d.buf = bytes.Buffer{}
	} else {
		d.buf.Reset()
	}
}

// compress deflates payload according to RFC 7692 §7.2.1 and returns
// the compressed bytes without the trailing 0x00 0x00 0xff 0xff.
// The returned slice aliases d.buf until trimScratch or the next compress call.
func (d *wsDeflater) compress(payload []byte) ([]byte, error) {
	d.trimScratch()
	var w *flate.Writer
	if d.noContextTakeover || d.huffmanOnly {
		pool := &wsFlateDefaultPool
		if d.huffmanOnly {
			pool = &wsFlateHuffmanPool
		}
		w = pool.Get().(*flate.Writer)
		w.Reset(&d.buf)
		defer func() {
			w.Reset(io.Discard)
			pool.Put(w)
		}()
	} else {
		if d.w == nil {
			fw, err := flate.NewWriter(&d.buf, flate.DefaultCompression)
			if err != nil {
				return nil, err
			}
			d.w = fw
		}
		w = d.w
	}
	if len(payload) > 0 {
		if _, err := w.Write(payload); err != nil {
			return nil, err
		}
	}
	if err := w.Flush(); err != nil {
		return nil, err
	}
	b := d.buf.Bytes()
	if len(b) < 4 || !bytes.Equal(b[len(b)-4:], wsFlushTail) {
		return nil, errWSDeflateCorrupt
	}
	return b[:len(b)-4], nil
}

// wsInflater decompresses incoming WebSocket messages (reader goroutine
// only) under strict size and expansion-ratio bounds.
//
// Go's compress/flate uses a 32 KiB inflate window, which decodes every
// stream compressed with server_max_window_bits in [8, 15]. When context
// takeover is active, dict retains at most 1<<ServerMaxWindowBits bytes
// of prior uncompressed output.
type wsInflater struct {
	noContextTakeover bool
	winSize           int
	maxMsg            int64
	bombMin           int64
	bombRatio         int64

	dict    []byte
	scratch []byte
	r       io.ReadCloser
}

func newWSInflater(cfg netload.WebSocketDeflate) *wsInflater {
	bits := cfg.ServerMaxWindowBits
	if bits < 8 || bits > 15 {
		bits = 15
	}
	return &wsInflater{
		noContextTakeover: cfg.ServerNoContextTakeover,
		winSize:           1 << bits,
		maxMsg:            wsMaxMessage,
		bombMin:           wsBombMinBytes,
		bombRatio:         wsBombRatio,
	}
}

// inflate decompresses one RFC 7692 message payload. If charge is non-nil,
// every decoded chunk is charged before growing the output buffer, and
// the total charged bytes are returned (including on error so the caller
// can release them).
func (d *wsInflater) inflate(compressed []byte, charge func(int64) bool) ([]byte, int64, error) {
	src := &wsTailReader{data: compressed}
	// Clear src.data before returning so the reused flate.Reader never
	// pins a large compressed input buffer while the socket is idle.
	defer func() { src.data = nil }()
	var dict []byte
	if !d.noContextTakeover {
		dict = d.dict
	}
	if d.r == nil {
		d.r = flate.NewReaderDict(src, dict)
	} else {
		d.r.(flate.Resetter).Reset(src, dict)
	}
	if d.scratch == nil {
		d.scratch = make([]byte, wsReadChunk)
	}
	inLen := max(int64(len(compressed)), 1)
	ratioCap := d.maxMsg
	if d.bombRatio > 0 && inLen <= math.MaxInt64/d.bombRatio {
		ratioCap = max(d.bombMin, d.bombRatio*inLen)
	}
	var out []byte
	var charged int64
	for {
		n, rerr := d.r.Read(d.scratch)
		if n > 0 {
			newLen := int64(len(out)) + int64(n)
			if newLen > d.maxMsg {
				return nil, charged, errWSDeflateTooLarge
			}
			if newLen > ratioCap {
				return nil, charged, errWSDeflateBomb
			}
			if charge != nil {
				if !charge(int64(n)) {
					return nil, charged, errWSDeflateBudget
				}
				charged += int64(n)
			}
			out = append(out, d.scratch[:n]...)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return nil, charged, fmt.Errorf("%w: %v", errWSDeflateCorrupt, rerr)
		}
	}
	// Reject trailing bytes after a BFINAL=1 block and truncated blocks that
	// accidentally borrowed bytes from our synthetic EOF tail: valid RFC 7692
	// streams consume 0 bytes (complete BFINAL=1), 4 bytes (BFINAL=1 empty
	// stored block with 00 00 ff ff stripped), or all 9 bytes (BFINAL=0
	// sync-flushed block followed by our synthetic BFINAL=1 empty block).
	if src.dataOff != len(src.data) || (src.tailOff != 0 && src.tailOff != 4 && src.tailOff != len(wsInflateTail)) {
		return nil, charged, errWSDeflateCorrupt
	}
	d.updateDict(out)
	return out, charged, nil
}

func (d *wsInflater) updateDict(out []byte) {
	if d.noContextTakeover || len(out) == 0 {
		return
	}
	if len(out) >= d.winSize {
		d.dict = append(d.dict[:0], out[len(out)-d.winSize:]...)
		return
	}
	if len(d.dict)+len(out) <= d.winSize {
		d.dict = append(d.dict, out...)
		return
	}
	keep := d.winSize - len(out)
	copy(d.dict, d.dict[len(d.dict)-keep:])
	d.dict = append(d.dict[:keep], out...)
}

// readWSFrameHeader reads and validates one server-to-client WebSocket
// frame header. On a framing violation it returns a non-zero WebSocket
// close status code in protoErr (1002 or 1009).
func readWSFrameHeader(br *bufio.Reader, deflateEnabled bool, maxMsg uint64) (fin, rsv1 bool, op byte, n uint64, protoErr int, ioErr error) {
	var h [2]byte
	if _, err := io.ReadFull(br, h[:]); err != nil {
		return false, false, 0, 0, 0, err
	}
	fin = h[0]&0x80 != 0
	rsv := h[0] & 0x70
	op = h[0] & 0x0f
	rsv1 = rsv&0x40 != 0
	if rsv&0x30 != 0 {
		return false, false, 0, 0, 1002, nil
	}
	switch op {
	case 0, 1, 2, 8, 9, 10:
	default:
		return false, false, 0, 0, 1002, nil
	}
	if rsv1 && (!deflateEnabled || op == 0 || op >= 8) {
		// RFC 7692 §6: RSV1 is only valid when permessage-deflate was
		// negotiated and only on the first frame of a data message.
		return false, false, 0, 0, 1002, nil
	}
	if h[1]&0x80 != 0 { // server frames must not be masked
		return false, false, 0, 0, 1002, nil
	}
	n = uint64(h[1] & 0x7f)
	switch n {
	case 126:
		var b [2]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return false, false, 0, 0, 0, err
		}
		n = uint64(binary.BigEndian.Uint16(b[:]))
	case 127:
		var b [8]byte
		if _, err := io.ReadFull(br, b[:]); err != nil {
			return false, false, 0, 0, 0, err
		}
		n = binary.BigEndian.Uint64(b[:])
		if n&(1<<63) != 0 { // RFC 6455 §5.2: MSB must be 0
			return false, false, 0, 0, 1002, nil
		}
	}
	if op >= 8 && (n > 125 || !fin) {
		return false, false, 0, 0, 1002, nil
	}
	if n > maxMsg {
		return false, false, 0, 0, 1009, nil
	}
	return fin, rsv1, op, n, 0, nil
}
