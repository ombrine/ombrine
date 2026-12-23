package hw_test

import (
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/hwtest"
)

// FuzzHWDecode drives the wrapper (validation, framing conversion, backend
// failover, PTS reordering) with arbitrary samples, in Annex B and AVCC,
// through fake backends with both framings.
func FuzzHWDecode(f *testing.F) {
	for _, p := range []string{"../h264/testdata/cb.h264", "../h264/testdata/high.h264"} {
		if b, err := os.ReadFile(p); err == nil {
			f.Add(b, uint8(0))
			aus := h264.SplitAccessUnits(b, 4)
			if len(aus) > 1 {
				f.Add(append(append([]byte(nil), aus[0]...), aus[1]...), uint8(1))
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte, mode uint8) {
		caps := hwtest.H264Caps(hw.AccelSoftware, hw.FramingAnnexB)
		if mode&1 != 0 {
			caps = hwtest.H264Caps(hw.AccelHardware, hw.FramingAVCC)
			for i := range caps {
				caps[i].DecodeOrder = true
			}
		}
		b := &hwtest.Backend{ID: "fuzz", Caps: caps, FailDecode: mode&2 != 0}
		setup(t, b)
		d, err := hw.NewDecoder(media.CodecH264, hw.DecoderOptions{LowLatency: mode&4 != 0})
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		if mode&8 != 0 && len(data) > 8 {
			// The first bytes as an avcC record, the rest as samples.
			n := int(data[0]) % len(data)
			if d.Configure(data[1:n+1], 0, 0) != nil {
				return
			}
			data = data[n+1:]
		}
		for i, au := range h264.SplitAccessUnits(data, 32) {
			fr, _ := d.Decode(media.Sample{Data: au, PTS: time.Duration((i*7)%11) * time.Millisecond, Key: i == 0})
			for _, f := range fr {
				f.Release()
			}
		}
		if len(data) > 0 {
			d.Decode(media.Sample{Data: data, Key: true})
		}
		for _, f := range d.Flush() {
			f.Release()
		}
	})
}
