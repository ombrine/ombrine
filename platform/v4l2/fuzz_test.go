package v4l2

import (
	"testing"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

// FuzzV4L2Frames feeds a driver-reported format (struct v4l2_pix_format)
// and buffer contents through format validation and the frame path:
// every delivered frame must pass Validate and be indexable.
func FuzzV4L2Frames(f *testing.F) {
	l := hostLayout
	pf := func(w, h int, fcc uint32, bpl int) []byte {
		b := make([]byte, pixFormatSize)
		l.putPixFormat(b, pixFormat{Width: uint32(w), Height: uint32(h), PixelFormat: fcc, BytesPerLine: uint32(bpl)})
		return b
	}
	f.Add(pf(16, 8, fccYUYV, 32), make([]byte, 16*8*2), uint32(256))
	f.Add(pf(16, 8, fccNV12, 0), make([]byte, 16*12), uint32(192))
	f.Add(pf(16, 8, fccYU12, 16), make([]byte, 16*12), uint32(192))
	f.Add(pf(15, 7, fccYV12, 0), make([]byte, 200), uint32(200))
	f.Add(pf(16, 16, fccMJPEG, 0), stripDHT(testJPEG(f, 16, 16, 0)), uint32(0))
	f.Add(pf(16, 16, fccJPEG, 0), testJPEG(f, 16, 16, 1), uint32(1<<31))
	f.Fuzz(func(t *testing.T, desc, buf []byte, used uint32) {
		fuzzcheck.Run(t, func() {
			if len(desc) < pixFormatSize {
				return
			}
			p := l.pixFormatAt(desc)
			// Keep frames small enough for fast iterations; the size
			// checks themselves are exercised with any value.
			p.Width, p.Height = p.Width%600, p.Height%600
			ff, err := validateFormat(p)
			if err != nil {
				return
			}
			if used == 0 {
				used = uint32(len(buf))
			}
			d := newFrameDecoder(ff, 30)
			for i := 0; i < 2; i++ { // reuse of decoder state
				fr, err := d.decode(buf, used)
				if err != nil {
					continue
				}
				if fr.Validate() != nil {
					t.Fatalf("invalid frame delivered: %v", fr.Format)
				}
				if fr.Format.Pix == ptypes.PixMJPEG || fr.Format.Width != ff.w || fr.Format.Height != ff.h {
					t.Fatalf("format %v", fr.Format)
				}
				n := fr.Format.Pix.Planes()
				for pl := 0; pl < n; pl++ {
					rows := fr.Format.Pix.PlaneRows(pl, ff.h)
					_ = fr.Planes[pl][fr.Strides[pl]*(rows-1)+fr.Format.Pix.MinStride(pl, ff.w)-1]
				}
			}
		}, desc, buf, used)
	})
}

// FuzzUevent parses hostile netlink messages.
func FuzzUevent(f *testing.F) {
	f.Add([]byte("add@/devices/usb1/1-2/1-2:1.0/video4linux/video0\x00ACTION=add\x00SUBSYSTEM=video4linux\x00DEVNAME=video0\x00"))
	f.Add([]byte("remove@/x\x00SUBSYSTEM=video4linux"))
	f.Add([]byte("libudev\x00\xfe\xed\xca\xfe"))
	f.Add([]byte{0, 0, '@', 0, '='})
	f.Fuzz(func(t *testing.T, data []byte) {
		fuzzcheck.Run(t, func() {
			u, ok := parseUevent(data)
			if !ok {
				return
			}
			if len(u.action)+len(u.devpath)+len(u.subsystem)+len(u.devname) > 4*len(data) {
				t.Fatal("fields larger than the message")
			}
			_ = u.relevant()
		}, data)
	})
}
