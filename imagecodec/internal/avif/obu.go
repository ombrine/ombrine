package avif

// Minimal AV1 OBU scanning (AV1 spec 5.3): enough to tell whether an item's
// payload starts with a sequence header OBU, so the one from av1C can be
// prepended when it does not.

const (
	obuSequenceHeader = 1
	obuFrameHeader    = 3
	obuFrame          = 6
)

// leb128 reads an unsigned LEB128 value (AV1 spec 4.10.5): at most 8 bytes.
func leb128(b []byte) (v uint64, n int, ok bool) {
	for i := 0; i < 8; i++ {
		if i >= len(b) {
			return 0, 0, false
		}
		v |= uint64(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1, true
		}
	}
	return 0, 0, false
}

// hasSequenceHeader reports whether a sequence header OBU occurs in data
// before the first frame (header) OBU. Malformed data yields false.
func hasSequenceHeader(data []byte) bool {
	for len(data) > 0 {
		h := data[0]
		typ := int(h>>3) & 15
		hdr := 1
		if h&4 != 0 { // obu_extension_flag
			hdr = 2
		}
		if len(data) < hdr {
			return false
		}
		if typ == obuSequenceHeader {
			return true
		}
		if typ == obuFrameHeader || typ == obuFrame {
			return false
		}
		if h&2 == 0 { // no obu_has_size_field: the OBU runs to the end
			return false
		}
		size, n, ok := leb128(data[hdr:])
		if !ok || size > uint64(len(data)-hdr-n) {
			return false
		}
		data = data[hdr+n+int(size):]
	}
	return false
}
