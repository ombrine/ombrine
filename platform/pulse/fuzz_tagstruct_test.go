package pulse

import (
	"encoding/binary"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// FuzzTagstructDeep walks arbitrary tagstructs with every reader and
// round-trips writer output through the reader.
func FuzzTagstructDeep(f *testing.F) {
	var w tsWriter
	w.u32(42)
	w.u8(7)
	w.boolean(true)
	w.boolean(false)
	w.str("hello")
	w.strNull()
	w.arbitrary([]byte{1, 2, 3})
	w.sampleSpec(sampleFloat32LE, 2, 48000)
	w.channelMap([]uint8{1, 2})
	w.cvolume(2, volumeNorm)
	w.timeval(100, 200)
	w.proplist("k1", "v1", "k2", "v2")
	f.Add(w.b)
	f.Add([]byte{tagPropList, tagString, 'a', 0, tagU32, 0, 0, 0, 2, tagArbitrary, 0, 0, 0, 2, 'x', 0, tagStringNull})
	f.Add([]byte{tagFormatInfo, tagU8, 1, tagPropList, tagStringNull})

	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 200 * time.Millisecond, Alloc: 8 << 20}, func() {
			// 1. Walk tagstruct dispatching by leading tag byte.
			r := tsReader{b: data}
			for steps := 0; steps < 512 && len(r.b) > 0 && r.err == nil; steps++ {
				switch r.b[0] {
				case tagU32:
					r.u32()
				case tagU8:
					r.u8()
				case tagUsec:
					r.usec()
				case tagS64:
					r.s64()
				case tagBoolTrue, tagBoolFalse:
					r.boolean()
				case tagString, tagStringNull:
					r.str()
				case tagTimeval:
					r.timeval()
				case tagSampleSpec:
					r.sampleSpec()
				case tagChannelMap:
					r.channelMap()
				case tagCVolume:
					r.cvolume()
				case tagArbitrary:
					r.arbitrary()
				case tagPropList:
					r.proplist()
				case tagFormatInfo:
					r.formatInfo()
				default:
					r.u32() // force error path
				}
			}

			// 2. Round-trip structured values derived from fuzz bytes.
			if len(data) >= 12 {
				var tw tsWriter
				u32v := binary.BigEndian.Uint32(data[0:4])
				u8v := data[4]
				bval := data[5]&1 != 0
				s := string(data[6:min(len(data), 40)])
				// strip NUL for valid tagString
				clean := make([]byte, 0, len(s))
				for i := 0; i < len(s); i++ {
					if s[i] != 0 {
						clean = append(clean, s[i])
					}
				}
				tw.u32(u32v)
				tw.u8(u8v)
				tw.boolean(bval)
				tw.str(string(clean))
				tw.arbitrary(data)
				tw.timeval(u32v, uint32(u8v))
				tr := tsReader{b: tw.b}
				if got := tr.u32(); got != u32v {
					t.Fatalf("u32 round-trip: %d != %d", got, u32v)
				}
				if got := tr.u8(); got != u8v {
					t.Fatalf("u8 round-trip: %d != %d", got, u8v)
				}
				if got := tr.boolean(); got != bval {
					t.Fatalf("bool round-trip: %v != %v", got, bval)
				}
				if got := tr.str(); got != string(clean) {
					t.Fatalf("str round-trip mismatch")
				}
				if got := tr.arbitrary(); len(got) != len(data) {
					t.Fatalf("arbitrary round-trip len %d != %d", len(got), len(data))
				}
				sec, usec := tr.timeval()
				if tr.err != nil || len(tr.b) != 0 || sec != u32v || usec != uint32(u8v) {
					t.Fatalf("timeval round-trip err=%v rest=%d", tr.err, len(tr.b))
				}
			}
		}, data)
	})
}

