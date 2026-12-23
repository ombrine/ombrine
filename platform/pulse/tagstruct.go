package pulse

import (
	"encoding/binary"
	"errors"
)

// Tagstruct type tags (pulsecore/tagstruct.h).
const (
	tagInvalid     = 0
	tagString      = 't'
	tagStringNull  = 'N'
	tagU32         = 'L'
	tagU8          = 'B'
	tagU64         = 'R'
	tagS64         = 'r'
	tagSampleSpec  = 'a'
	tagArbitrary   = 'x'
	tagBoolTrue    = '1'
	tagBoolFalse   = '0'
	tagTimeval     = 'T'
	tagUsec        = 'U'
	tagChannelMap  = 'm'
	tagCVolume     = 'v'
	tagPropList    = 'P'
	tagVolume      = 'V'
	tagFormatInfo  = 'f'
	maxStringBytes = 64 << 10 // longest string we accept from a server
	maxPropEntries = 256
	channelsMax    = 32 // PA_CHANNELS_MAX
)

var errTag = errors.New("pulse: malformed tagstruct")

// tsWriter builds a tagstruct.
type tsWriter struct{ b []byte }

func (w *tsWriter) u32(v uint32) {
	w.b = append(w.b, tagU32)
	w.b = binary.BigEndian.AppendUint32(w.b, v)
}

func (w *tsWriter) u8(v uint8) { w.b = append(w.b, tagU8, v) }

func (w *tsWriter) boolean(v bool) {
	if v {
		w.b = append(w.b, tagBoolTrue)
	} else {
		w.b = append(w.b, tagBoolFalse)
	}
}

func (w *tsWriter) str(s string) {
	w.b = append(w.b, tagString)
	w.b = append(w.b, s...)
	w.b = append(w.b, 0)
}

func (w *tsWriter) strNull() { w.b = append(w.b, tagStringNull) }

func (w *tsWriter) arbitrary(p []byte) {
	w.b = append(w.b, tagArbitrary)
	w.b = binary.BigEndian.AppendUint32(w.b, uint32(len(p)))
	w.b = append(w.b, p...)
}

func (w *tsWriter) sampleSpec(format uint8, channels uint8, rate uint32) {
	w.b = append(w.b, tagSampleSpec, format, channels)
	w.b = binary.BigEndian.AppendUint32(w.b, rate)
}

func (w *tsWriter) channelMap(pos []uint8) {
	w.b = append(w.b, tagChannelMap, uint8(len(pos)))
	w.b = append(w.b, pos...)
}

func (w *tsWriter) cvolume(n int, v uint32) {
	w.b = append(w.b, tagCVolume, uint8(n))
	for i := 0; i < n; i++ {
		w.b = binary.BigEndian.AppendUint32(w.b, v)
	}
}

func (w *tsWriter) timeval(sec, usec uint32) {
	w.b = append(w.b, tagTimeval)
	w.b = binary.BigEndian.AppendUint32(w.b, sec)
	w.b = binary.BigEndian.AppendUint32(w.b, usec)
}

// proplist writes a property list of string values (each stored as an
// arbitrary blob including the terminating NUL, as libpulse does).
func (w *tsWriter) proplist(kv ...string) {
	w.b = append(w.b, tagPropList)
	for i := 0; i+1 < len(kv); i += 2 {
		w.str(kv[i])
		v := append([]byte(kv[i+1]), 0)
		w.u32(uint32(len(v)))
		w.arbitrary(v)
	}
	w.strNull()
}

// tsReader parses a tagstruct. Every getter is bounds checked; after the
// first error all further reads fail and err stays set.
type tsReader struct {
	b   []byte
	err error
}

func (r *tsReader) fail() { r.err = errTag; r.b = nil }

func (r *tsReader) tag(t byte) bool {
	if r.err != nil {
		return false
	}
	if len(r.b) < 1 || r.b[0] != t {
		r.fail()
		return false
	}
	r.b = r.b[1:]
	return true
}

func (r *tsReader) take(n int) []byte {
	if r.err != nil {
		return nil
	}
	if n < 0 || len(r.b) < n {
		r.fail()
		return nil
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}

func (r *tsReader) u32() uint32 {
	if !r.tag(tagU32) {
		return 0
	}
	p := r.take(4)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint32(p)
}

func (r *tsReader) u8() uint8 {
	if !r.tag(tagU8) {
		return 0
	}
	p := r.take(1)
	if p == nil {
		return 0
	}
	return p[0]
}

func (r *tsReader) u64(t byte) uint64 {
	if !r.tag(t) {
		return 0
	}
	p := r.take(8)
	if p == nil {
		return 0
	}
	return binary.BigEndian.Uint64(p)
}

func (r *tsReader) usec() uint64 { return r.u64(tagUsec) }
func (r *tsReader) s64() int64   { return int64(r.u64(tagS64)) }

func (r *tsReader) boolean() bool {
	if r.err != nil {
		return false
	}
	if len(r.b) < 1 {
		r.fail()
		return false
	}
	switch r.b[0] {
	case tagBoolTrue:
		r.b = r.b[1:]
		return true
	case tagBoolFalse:
		r.b = r.b[1:]
		return false
	}
	r.fail()
	return false
}

// str reads a string or a null string ("" with ok=false for null).
func (r *tsReader) str() string {
	if r.err != nil {
		return ""
	}
	if len(r.b) < 1 {
		r.fail()
		return ""
	}
	switch r.b[0] {
	case tagStringNull:
		r.b = r.b[1:]
		return ""
	case tagString:
		lim := len(r.b)
		if lim > maxStringBytes+2 {
			lim = maxStringBytes + 2
		}
		for i := 1; i < lim; i++ {
			if r.b[i] == 0 {
				s := string(r.b[1:i])
				r.b = r.b[i+1:]
				return s
			}
		}
	}
	r.fail()
	return ""
}

func (r *tsReader) timeval() (sec, usec uint32) {
	if !r.tag(tagTimeval) {
		return 0, 0
	}
	p := r.take(8)
	if p == nil {
		return 0, 0
	}
	return binary.BigEndian.Uint32(p), binary.BigEndian.Uint32(p[4:])
}

func (r *tsReader) sampleSpec() (format, channels uint8, rate uint32) {
	if !r.tag(tagSampleSpec) {
		return
	}
	p := r.take(6)
	if p == nil {
		return
	}
	return p[0], p[1], binary.BigEndian.Uint32(p[2:])
}

func (r *tsReader) channelMap() []uint8 {
	if !r.tag(tagChannelMap) {
		return nil
	}
	p := r.take(1)
	if p == nil {
		return nil
	}
	n := int(p[0])
	if n > channelsMax {
		r.fail()
		return nil
	}
	return r.take(n)
}

func (r *tsReader) cvolume() {
	if !r.tag(tagCVolume) {
		return
	}
	p := r.take(1)
	if p == nil {
		return
	}
	if int(p[0]) > channelsMax {
		r.fail()
		return
	}
	r.take(4 * int(p[0]))
}

func (r *tsReader) arbitrary() []byte {
	if !r.tag(tagArbitrary) {
		return nil
	}
	p := r.take(4)
	if p == nil {
		return nil
	}
	n := binary.BigEndian.Uint32(p)
	if n > uint32(len(r.b)) {
		r.fail()
		return nil
	}
	return r.take(int(n))
}

// proplist skips a property list (we never need server-side properties).
func (r *tsReader) proplist() {
	if !r.tag(tagPropList) {
		return
	}
	for i := 0; i <= maxPropEntries; i++ {
		if r.err != nil {
			return
		}
		if len(r.b) > 0 && r.b[0] == tagStringNull {
			r.b = r.b[1:]
			return
		}
		r.str()
		n := r.u32()
		v := r.arbitrary()
		if r.err == nil && uint32(len(v)) != n {
			r.fail()
		}
	}
	r.fail()
}

// formatInfo skips a pa_format_info.
func (r *tsReader) formatInfo() {
	if !r.tag(tagFormatInfo) {
		return
	}
	r.u8()
	r.proplist()
}
