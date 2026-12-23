package windows

import (
	"encoding/binary"
	"image"
	"math"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// FuzzWASAPIFormat feeds hostile WAVEFORMATEX(TENSIBLE) blobs (mix formats
// and the endpoint device-format property) to the parser and, when they
// are accepted, converts hostile sample data with them.
func FuzzWASAPIFormat(f *testing.F) {
	f.Add(encodeFloatFormat(48000, 2, 3), []byte{1, 2, 3, 4, 5, 6, 7, 8}, uint16(48000), uint8(1))
	f.Add(waveBlob(waveTagPCM, 2, 44100, 16, false, capGUID{}, 0), make([]byte, 64), uint16(16000), uint8(2))
	f.Add(waveBlob(waveTagExtensible, 6, 96000, 24, true, ksSubtypePCM, 24), make([]byte, 90), uint16(8000), uint8(8))
	f.Add(waveBlob(waveTagFloat, 1, 8000, 64, false, capGUID{}, 0), make([]byte, 40), uint16(48000), uint8(1))
	f.Fuzz(func(t *testing.T, blob, data []byte, outRate uint16, outCh uint8) {
		fuzzcheck.Run(t, func() {
			in, err := parseWaveFormat(blob)
			if err != nil {
				return
			}
			if in.BlockAlign != in.Channels*in.Bits/8 || in.Channels < 1 || in.Rate < minWaveRate {
				t.Fatalf("inconsistent format accepted: %+v", in)
			}
			rate := max(int(outRate), ptypes.AudioMinRate)
			ch := int(outCh)%ptypes.AudioMaxChannels + 1
			c := newPCMConverter(in, rate, ch)
			frames := len(data) / in.BlockAlign
			out := c.convert(nil, data, frames+3) // claims more frames than the data holds
			out = c.convert(out, data, frames)
			out = c.silence(out, frames)
			if len(out)%ch != 0 {
				t.Fatalf("%d samples for %d channels", len(out), ch)
			}
			// Bounded output: at most ratio * input frames (+1 per call).
			limit := (3*frames*rate/in.Rate + 3*2) * ch
			if len(out) > limit+ch*3 {
				t.Fatalf("%d samples from %d frames (%d -> %d Hz)", len(out), frames, in.Rate, rate)
			}
			for _, v := range out {
				if v != v || v < -1 || v > 1 || math.IsInf(float64(v), 0) {
					t.Fatalf("sample %v out of range", v)
				}
			}
		})
	})
}

// FuzzMFSampleLayout feeds hostile buffer geometry (formats, sizes,
// scanline offsets, signed pitches, buffer lengths, as IMF2DBuffer and
// IMFMediaBuffer report them) to the layout code: an accepted layout must
// produce a frame that validates without reading outside the buffer.
func FuzzMFSampleLayout(f *testing.F) {
	f.Add(uint8(ptypes.PixNV12), uint16(640), uint16(480), uint32(640*480*3/2), int32(0), int32(640))
	f.Add(uint8(ptypes.PixBGRA), uint16(4), uint16(3), uint32(48), int32(32), int32(-16))
	f.Add(uint8(ptypes.PixI420), uint16(641), uint16(3), uint32(642*3+321*4), int32(0), int32(642))
	f.Add(uint8(ptypes.PixYUY2), uint16(1280), uint16(720), uint32(1280*720*2), int32(0), int32(2560))
	f.Add(uint8(ptypes.PixMJPEG), uint16(1280), uint16(720), uint32(1000), int32(0), int32(0))
	f.Fuzz(func(t *testing.T, pix uint8, w, h uint16, memLen uint32, scan0, pitch int32) {
		fuzzcheck.Run(t, func() {
			p := ptypes.PixelFormat(pix % 11)
			n := int(memLen % (1 << 22))
			rows := paddedRows(p, int(h), int(pitch), n-int(scan0))
			l, err := computeLayoutRows(p, int(w), int(h), rows, n, int(scan0), int(pitch))
			if err != nil {
				return
			}
			mem := make([]byte, n)
			fr := &ptypes.RawFrame{Format: ptypes.VideoFormat{Width: int(w), Height: int(h), Pix: p}}
			var scratch []byte
			if err := fillFrame(fr, mem, l, &scratch); err != nil {
				t.Fatalf("accepted layout %+v does not validate: %v", l, err)
			}
			if p != ptypes.PixMJPEG && !l.Flip && rows == int(h) {
				if s, span, ok := lock2DSpan(p, int(w), int(h), int(pitch)); !ok || s != 0 || span > n-int(scan0) {
					t.Fatalf("lock2DSpan %d %d %v disagrees with layout %+v (mem %d)", s, span, ok, l, n)
				}
			}
		})
	})
}

// FuzzPointerShape composites hostile pointer shapes (as
// GetFramePointerShape returns them) at hostile positions.
func FuzzPointerShape(f *testing.F) {
	f.Add(uint8(1), uint8(32), uint8(64), uint16(4), int16(10), int16(10), make([]byte, 256))
	f.Add(uint8(2), uint8(16), uint8(16), uint16(64), int16(-5), int16(30), make([]byte, 1024))
	f.Add(uint8(4), uint8(8), uint8(8), uint16(32), int16(60), int16(60), make([]byte, 256))
	f.Fuzz(func(t *testing.T, typ, sw, sh uint8, pitch uint16, x, y int16, data []byte) {
		fuzzcheck.Run(t, func() {
			const w, h = 64, 48
			dst := make([]byte, w*h*4)
			s := &pointerShape{Type: int(typ), Width: int(sw), Height: int(sh), Pitch: int(pitch), Data: data}
			drawPointer(dst, w*4, w, h, s, int(x), int(y))
			// The destination's geometry is hostile too in the scaler.
			if len(data) >= 8 {
				sw2, sh2 := int(binary.LittleEndian.Uint16(data)%300), int(binary.LittleEndian.Uint16(data[2:])%300)
				scaleBGRA(data, sw2*4, sw2, sh2, image.Pt(64, 64))
			}
		})
	})
}
