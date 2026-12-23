package rtp

import (
	"encoding/binary"
	"fmt"

	"browser/rtc"
)

// Errors. All wrap rtc sentinels so errors.Is works across the stack.
var (
	errShort       = fmt.Errorf("rtp: packet too short: %w", rtc.ErrCorrupt)
	errVersion     = fmt.Errorf("rtp: bad version: %w", rtc.ErrCorrupt)
	errPadding     = fmt.Errorf("rtp: bad padding: %w", rtc.ErrCorrupt)
	errExtension   = fmt.Errorf("rtp: bad header extension: %w", rtc.ErrCorrupt)
	errBufferSmall = fmt.Errorf("rtp: destination buffer too small: %w", rtc.ErrTooLarge)
	errTooMany     = fmt.Errorf("rtp: too many fields: %w", rtc.ErrTooLarge)
)

// HeaderSize is the size of the fixed RTP header.
const HeaderSize = 12

// MaxExtensions bounds the header extensions kept per packet. RFC 8285
// allows 14 one-byte or 255 two-byte elements; elements beyond this cap are
// ignored (never an error), as unknown extensions are.
const MaxExtensions = 32

// Extension profiles (RFC 8285).
const (
	ProfileOneByte uint16 = 0xBEDE
	ProfileTwoByte uint16 = 0x1000 // low 4 bits: "appbits", ignored
)

// Extension is one header extension; Value aliases the packet.
type Extension struct {
	ID    uint8
	Value []byte
}

// Header is a parsed RTP header. Slices alias the packet passed to
// Unmarshal and the Header's own fixed storage: copying a Header by value
// keeps the slices pointing at the original's storage, so use Clone to
// keep a header beyond the next Unmarshal of the original.
type Header struct {
	Marker         bool
	PayloadType    uint8
	SequenceNumber uint16
	Timestamp      uint32
	SSRC           uint32
	CSRC           []uint32
	ExtProfile     uint16      // 0xBEDE (one-byte), 0x1000-0x100F (two-byte), other = opaque, 0 = none
	Ext            []Extension // id + value slices into the packet (RFC 8285 profiles only)
	PayloadOffset  int
	PaddingLen     int

	// ExtData is the raw extension block (after the 4-byte profile/length
	// word) for any profile; set by Unmarshal. MarshalTo writes it only for
	// a profile other than the RFC 8285 ones.
	ExtData []byte

	csrc [15]uint32
	ext  [MaxExtensions]Extension
}

// Unmarshal parses the header of an RTP packet, bounding every field
// against b; it never allocates (CSRC and Ext use the Header's fixed
// storage). PayloadOffset and PaddingLen locate the payload:
// b[PayloadOffset : len(b)-PaddingLen].
func (h *Header) Unmarshal(b []byte) error {
	if len(b) < HeaderSize {
		return errShort
	}
	if b[0]>>6 != 2 {
		return errVersion
	}
	padding := b[0]&0x20 != 0
	hasExt := b[0]&0x10 != 0
	cc := int(b[0] & 0x0F)
	h.Marker = b[1]&0x80 != 0
	h.PayloadType = b[1] & 0x7F
	h.SequenceNumber = binary.BigEndian.Uint16(b[2:])
	h.Timestamp = binary.BigEndian.Uint32(b[4:])
	h.SSRC = binary.BigEndian.Uint32(b[8:])
	off := HeaderSize
	if len(b) < off+4*cc {
		return errShort
	}
	for i := 0; i < cc; i++ {
		h.csrc[i] = binary.BigEndian.Uint32(b[off:])
		off += 4
	}
	h.CSRC = h.csrc[:cc]
	h.Ext = h.ext[:0]
	h.ExtProfile = 0
	h.ExtData = nil
	if hasExt {
		if len(b) < off+4 {
			return errShort
		}
		h.ExtProfile = binary.BigEndian.Uint16(b[off:])
		n := int(binary.BigEndian.Uint16(b[off+2:])) * 4
		off += 4
		if len(b) < off+n {
			return errShort
		}
		h.ExtData = b[off : off+n : off+n]
		switch {
		case h.ExtProfile == ProfileOneByte:
			if err := h.parseOneByte(h.ExtData); err != nil {
				return err
			}
		case h.ExtProfile&0xFFF0 == ProfileTwoByte:
			if err := h.parseTwoByte(h.ExtData); err != nil {
				return err
			}
		}
		off += n
	}
	h.PayloadOffset = off
	h.PaddingLen = 0
	if padding {
		if len(b) <= off {
			return errPadding
		}
		p := int(b[len(b)-1])
		if p == 0 || p > len(b)-off {
			return errPadding
		}
		h.PaddingLen = p
	}
	return nil
}

func (h *Header) parseOneByte(d []byte) error {
	for i := 0; i < len(d); {
		id := d[i] >> 4
		l := int(d[i]&0x0F) + 1
		if id == 0 { // padding byte
			i++
			continue
		}
		if id == 15 { // RFC 8285 4.2: stop processing
			return nil
		}
		i++
		if i+l > len(d) {
			return errExtension
		}
		if len(h.Ext) < MaxExtensions {
			h.Ext = append(h.Ext, Extension{ID: id, Value: d[i : i+l : i+l]})
		}
		i += l
	}
	return nil
}

func (h *Header) parseTwoByte(d []byte) error {
	for i := 0; i < len(d); {
		id := d[i]
		if id == 0 { // padding byte
			i++
			continue
		}
		if i+2 > len(d) {
			return errExtension
		}
		l := int(d[i+1])
		i += 2
		if i+l > len(d) {
			return errExtension
		}
		if len(h.Ext) < MaxExtensions {
			h.Ext = append(h.Ext, Extension{ID: id, Value: d[i : i+l : i+l]})
		}
		i += l
	}
	return nil
}

// Clone returns a deep copy that shares no memory with the packet or h.
func (h *Header) Clone() Header {
	c := *h
	c.CSRC = c.csrc[:copy(c.csrc[:], h.CSRC)]
	c.Ext = c.ext[:0]
	for _, e := range h.Ext {
		if len(c.Ext) == MaxExtensions {
			break
		}
		c.Ext = append(c.Ext, Extension{ID: e.ID, Value: append([]byte(nil), e.Value...)})
	}
	if h.ExtData != nil {
		c.ExtData = append([]byte(nil), h.ExtData...)
	}
	return c
}

// GetExtension returns the value of extension id, or nil.
func (h *Header) GetExtension(id uint8) []byte {
	for i := range h.Ext {
		if h.Ext[i].ID == id {
			return h.Ext[i].Value
		}
	}
	return nil
}

// SetExtension sets (or replaces) extension id. value is aliased, not
// copied. Without allocation while fewer than MaxExtensions are set.
func (h *Header) SetExtension(id uint8, value []byte) error {
	if id == 0 || (h.ExtProfile == ProfileOneByte && (id > 14 || len(value) == 0 || len(value) > 16)) || len(value) > 255 {
		return errExtension
	}
	for i := range h.Ext {
		if h.Ext[i].ID == id {
			h.Ext[i].Value = value
			return nil
		}
	}
	if h.Ext == nil {
		h.Ext = h.ext[:0]
	}
	if len(h.Ext) >= MaxExtensions {
		return errTooMany
	}
	h.Ext = append(h.Ext, Extension{ID: id, Value: value})
	return nil
}

// DelExtension removes extension id.
func (h *Header) DelExtension(id uint8) {
	for i := range h.Ext {
		if h.Ext[i].ID == id {
			h.Ext = append(h.Ext[:i], h.Ext[i+1:]...)
			return
		}
	}
}

// extProfile returns the profile MarshalTo writes.
func (h *Header) extProfile() uint16 {
	if len(h.Ext) == 0 {
		if h.ExtProfile != 0 && h.ExtProfile != ProfileOneByte && h.ExtProfile&0xFFF0 != ProfileTwoByte {
			return h.ExtProfile
		}
		return 0
	}
	if h.ExtProfile == ProfileOneByte || h.ExtProfile&0xFFF0 == ProfileTwoByte {
		if h.ExtProfile == ProfileOneByte && !oneByteOK(h.Ext) {
			return ProfileTwoByte
		}
		return h.ExtProfile
	}
	if oneByteOK(h.Ext) {
		return ProfileOneByte
	}
	return ProfileTwoByte
}

func oneByteOK(ext []Extension) bool {
	for _, e := range ext {
		if e.ID < 1 || e.ID > 14 || len(e.Value) < 1 || len(e.Value) > 16 {
			return false
		}
	}
	return true
}

func extBodyLen(profile uint16, h *Header) int {
	switch {
	case profile == 0:
		return 0
	case profile == ProfileOneByte:
		n := 0
		for _, e := range h.Ext {
			n += 1 + len(e.Value)
		}
		return (n + 3) &^ 3
	case profile&0xFFF0 == ProfileTwoByte:
		n := 0
		for _, e := range h.Ext {
			n += 2 + len(e.Value)
		}
		return (n + 3) &^ 3
	default:
		return (len(h.ExtData) + 3) &^ 3
	}
}

// MarshalSize returns the number of bytes MarshalTo writes.
func (h *Header) MarshalSize() int {
	n := HeaderSize + 4*len(h.CSRC)
	if p := h.extProfile(); p != 0 {
		n += 4 + extBodyLen(p, h)
	}
	return n
}

// MarshalTo writes the header to dst and returns its length. The P bit is
// set when PaddingLen > 0; the caller appends the padding after the
// payload (AppendPacket does both). When ExtProfile is 0 and extensions are
// set, the one-byte form is used if every element fits it.
func (h *Header) MarshalTo(dst []byte) (int, error) {
	if len(h.CSRC) > 15 || h.PayloadType > 127 || h.PaddingLen > 255 {
		return 0, errTooMany
	}
	for _, e := range h.Ext {
		if e.ID == 0 || len(e.Value) > 255 {
			return 0, errExtension
		}
	}
	n := h.MarshalSize()
	if len(dst) < n {
		return 0, errBufferSmall
	}
	p := h.extProfile()
	b0 := byte(2<<6) | byte(len(h.CSRC))
	if h.PaddingLen > 0 {
		b0 |= 0x20
	}
	if p != 0 {
		b0 |= 0x10
	}
	dst[0] = b0
	dst[1] = h.PayloadType
	if h.Marker {
		dst[1] |= 0x80
	}
	binary.BigEndian.PutUint16(dst[2:], h.SequenceNumber)
	binary.BigEndian.PutUint32(dst[4:], h.Timestamp)
	binary.BigEndian.PutUint32(dst[8:], h.SSRC)
	off := HeaderSize
	for _, c := range h.CSRC {
		binary.BigEndian.PutUint32(dst[off:], c)
		off += 4
	}
	if p != 0 {
		body := extBodyLen(p, h)
		if body/4 > 0xFFFF {
			return 0, errTooMany
		}
		binary.BigEndian.PutUint16(dst[off:], p)
		binary.BigEndian.PutUint16(dst[off+2:], uint16(body/4))
		off += 4
		start := off
		switch {
		case p == ProfileOneByte:
			for _, e := range h.Ext {
				dst[off] = e.ID<<4 | byte(len(e.Value)-1)
				off++
				off += copy(dst[off:], e.Value)
			}
		case p&0xFFF0 == ProfileTwoByte:
			for _, e := range h.Ext {
				dst[off] = e.ID
				dst[off+1] = byte(len(e.Value))
				off += 2
				off += copy(dst[off:], e.Value)
			}
		default:
			off += copy(dst[off:], h.ExtData)
		}
		for off < start+body {
			dst[off] = 0
			off++
		}
	}
	return off, nil
}

// AppendPacket appends a complete RTP packet (header, payload, and
// h.PaddingLen bytes of padding) to dst.
func AppendPacket(dst []byte, h *Header, payload []byte) ([]byte, error) {
	n := h.MarshalSize()
	l := len(dst)
	total := n + len(payload) + h.PaddingLen
	if cap(dst)-l < total {
		nd := make([]byte, l, l+total)
		copy(nd, dst)
		dst = nd
	}
	dst = dst[:l+total]
	if _, err := h.MarshalTo(dst[l:]); err != nil {
		return dst[:l], err
	}
	copy(dst[l+n:], payload)
	if h.PaddingLen > 0 {
		pad := dst[l+n+len(payload):]
		clear(pad)
		pad[len(pad)-1] = byte(h.PaddingLen)
	}
	return dst, nil
}

// Payload returns the payload of packet b given its parsed header.
func (h *Header) Payload(b []byte) []byte {
	end := len(b) - h.PaddingLen
	if h.PayloadOffset > end || end > len(b) {
		return nil
	}
	return b[h.PayloadOffset:end]
}

// ExtensionMap maps extension ids to URIs for one direction of one
// m-section (or bundle).
type ExtensionMap struct {
	byID [256]string
}

// Set binds id to uri ("" unbinds).
func (m *ExtensionMap) Set(id uint8, uri string) { m.byID[id] = uri }

// URI returns the URI bound to id.
func (m *ExtensionMap) URI(id uint8) string { return m.byID[id] }

// ID returns the id bound to uri.
func (m *ExtensionMap) ID(uri string) (uint8, bool) {
	for i := 1; i < len(m.byID); i++ {
		if m.byID[i] == uri && uri != "" {
			return uint8(i), true
		}
	}
	return 0, false
}

// Lookup returns the value of the extension bound to uri in h, or nil.
func (m *ExtensionMap) Lookup(h *Header, uri string) []byte {
	for i := range h.Ext {
		if m.byID[h.Ext[i].ID] == uri {
			return h.Ext[i].Value
		}
	}
	return nil
}

// Unit is one encoded frame with the codec metadata the payloader needs.
type Unit struct {
	Data       []byte
	Key        bool
	TemporalID int
	LayerSync  bool
	Droppable  bool
	Width      int // key frames (VP9/AV1 scalability structures)
	Height     int
	// Timestamp is the frame's RTP timestamp (RED needs the offsets of the
	// redundant blocks; other payloaders ignore it).
	Timestamp uint32
	// SpatialID and the spatial-layer count of VP9 SVC (0/1 for single
	// layer streams).
	SpatialID, SpatialLayers int
}

// Payloader splits a Unit into RTP payloads of at most mtu bytes; emit is
// called per payload with the marker bit for the last one. The payload
// slice is valid only during the emit call.
type Payloader interface {
	Payload(f *Unit, mtu int, emit func(payload []byte, marker bool))
}

// PacketInfo is what a depacketizer learned from one packet.
type PacketInfo struct {
	StartOfFrame, EndOfFrame bool
	Key                      bool
	TemporalID, SpatialID    int
	PictureID                int // -1 when absent
	PictureIDBits            int // 7 or 15 (the M bit), 0 when absent
	TL0PicIdx                int // -1 when absent
	Width, Height            int // from key frame headers when present
	// Payload is the codec bitstream to append to the frame (descriptor
	// stripped; H.264 as Annex B with start codes; AV1 as low-overhead OBUs
	// with size fields). It aliases the packet or the depacketizer's
	// scratch storage and is valid until the next Push.
	Payload []byte

	// Codec details (additions to the M0 contract).
	EndOfPicture        bool     // VP9: marker (all spatial layers done); else = EndOfFrame
	LayerSync           bool     // VP8 Y / VP9 U: switching-up point
	NonReference        bool     // VP8 N; VP9: not used for reference by later frames (no info: false)
	InterLayerPredicted bool     // VP9 D
	Flexible            bool     // VP9 F
	RefDiffs            [3]uint8 // VP9 flexible mode P_DIFFs
	NumRefDiffs         int
	H264NALTypes        uint32 // bit n set: NAL unit type n present in this packet
	NewSequence         bool   // AV1 N bit
}

// Depacketizer interprets the payload format of one stream.
type Depacketizer interface {
	Push(h *Header, payload []byte) (info PacketInfo, err error)
}

func emptyInfo() PacketInfo { return PacketInfo{PictureID: -1, TL0PicIdx: -1} }
