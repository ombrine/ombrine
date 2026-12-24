//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

var fuzzRaws = [][]string{{"NV12"}, {"YU12"}, {"NM12"}, {"YM12"}, {"NV21"}, {"YV12"}, {"Q08C", "NV12"}, {"Q08C"}}

// FuzzFakeDevice drives a decode session and an encode session against
// the simulated device. The input picks the device's shape (buffer API,
// raw format, quirks), the client's operations and every fault the
// device injects (sizes, flags, counts, event order, errors, timeouts).
// Nothing may panic, hang or leak a mapping.
func FuzzFakeDevice(f *testing.F) {
	f.Add([]byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 7, 12, 3, 4, 5})
	f.Add([]byte{1, 2, 1, 0, 0, 0, 0, 0, 14, 0, 4, 0, 9, 3, 13, 0, 1, 2, 12, 200, 220, 240})
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1, 1, 1, 1, 1, 255, 254, 253, 252, 251, 250})
	f.Add([]byte{3, 1, 2, 1, 1, 1, 1, 0, 0, 0, 3, 3, 10, 11, 12, 13, 15, 0, 0, 200, 210, 230, 250, 170, 180})
	f.Add(append([]byte{5, 3, 0, 2, 0, 1, 0, 1}, make([]byte, 64)...))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 8 || len(data) > 4096 {
			return
		}
		cfg, rest := data[:8], data[8:]
		ops, faults := rest[:len(rest)/2], rest[len(rest)/2:]
		fuzzDecode(t, cfg, ops, faults)
		fuzzEncode(t, cfg, ops, faults)
	})
}

type opReader struct {
	b   []byte
	pos int
}

func (r *opReader) next() byte {
	if r.pos >= len(r.b) {
		return 0
	}
	v := r.b[r.pos]
	r.pos++
	return v
}

func (r *opReader) done() bool { return r.pos >= len(r.b) }

func fuzzDecode(t *testing.T, cfg, ops, faults []byte) {
	codecs := []string{"H264", "HEVC", "VP80", "VP90", "AV01"}
	names := []Codec{media.CodecH264, media.CodecHEVC, media.CodecVP8, media.CodecVP9, media.CodecAV1}
	ci := int(cfg[2]) % len(codecs)
	fd := newFakeDecoder(cfg[0]&1 != 0, codecs[ci], fuzzRaws[int(cfg[1])%len(fuzzRaws)]...)
	fd.latency = int(cfg[3] % 4)
	fd.noDecCmd = cfg[4]&1 != 0
	fd.noCompose = cfg[4]&2 != 0
	fd.visL, fd.visT = int(cfg[5]%8), int(cfg[6]%8)
	fd.minCap = int32(cfg[7] % 6)
	fd.maxIoctls = 20000
	bf := &byteFaults{data: faults}
	fd.fault = bf.pick
	d, err := openDecoder(fd.backend(fakePath), fakePath, names[ci], DecoderOptions{Timeout: 2 * time.Millisecond, MaxWidth: 1024, MaxHeight: 1024})
	if err != nil {
		if fd.maps != fd.unmaps {
			t.Fatalf("open failure leaked mappings: %d/%d", fd.maps, fd.unmaps)
		}
		return
	}
	r := &opReader{b: ops}
	check := func(frames []*video.Frame) {
		for _, fr := range frames {
			if err := video.CheckI420(fr, fr.Width, fr.Height); err != nil || fr.Width > 1024 || fr.Height > 1024 {
				t.Fatalf("bad frame %dx%d: %v", fr.Width, fr.Height, err)
			}
		}
	}
	for i := 0; i < 48 && !r.done(); i++ {
		op := r.next()
		pts := time.Duration(i) * time.Millisecond
		var s []byte
		key := op&0x80 != 0
		switch op & 0x0f {
		case 0, 1, 2, 3:
			s, key = keySample(16+int(r.next()), 16+int(r.next()), r.next()), true
		case 4, 5, 6, 7, 8, 9:
			s = interSample(r.next())
		case 10:
			s = []byte{'E'}
		case 11:
			s = []byte{'M'}
		case 12:
			check(d.Flush())
			continue
		case 13:
			d.Reset()
			continue
		case 14:
			s, key = hdrSample(16+int(r.next()), 16+int(r.next())), true
		case 15:
			n := int(r.next())
			s = make([]byte, n)
			for j := range s {
				s[j] = r.next()
			}
		}
		fr, _ := d.Decode(s, pts, key)
		check(fr)
	}
	check(d.Flush())
	d.Close()
	if fd.maps != fd.unmaps {
		t.Fatalf("leaked mappings: %d maps, %d unmaps", fd.maps, fd.unmaps)
	}
}

func fuzzEncode(t *testing.T, cfg, ops, faults []byte) {
	fe := newFakeEncoder(cfg[0]&1 != 0, fuzzRaws[int(cfg[1])%len(fuzzRaws)]...)
	fe.outFmts = append(fe.outFmts, fmtd("YU12", false))
	fe.latency = int(cfg[3] % 3)
	fe.separate = cfg[4]&4 != 0
	fe.noFlags = cfg[4]&8 != 0
	fe.encStopOK = cfg[4]&16 == 0
	fe.minOut = int32(cfg[7] % 5)
	fe.maxIoctls = 20000
	bf := &byteFaults{data: faults}
	fe.fault = bf.pick
	codec := []Codec{media.CodecH264, media.CodecVP8, media.CodecHEVC}[int(cfg[2])%3]
	w, h := 16+int(cfg[5]), 16+int(cfg[6])
	e, err := openEncoder(fe.backend(fakePath), fakePath, codec, video.EncoderConfig{Width: w, Height: h, FPS: float64(cfg[7])}, 2*time.Millisecond)
	if err != nil {
		if fe.maps != fe.unmaps {
			t.Fatalf("open failure leaked mappings: %d/%d", fe.maps, fe.unmaps)
		}
		return
	}
	check := func(ef *video.EncodedFrame) {
		if ef != nil && (len(ef.Data) == 0 || len(ef.Data) > MaxSampleSize+maxHeaderBytes) {
			t.Fatalf("bad encoded frame of %d bytes", len(ef.Data))
		}
	}
	r := &opReader{b: ops}
	for i := 0; i < 32 && !r.done(); i++ {
		op := r.next()
		switch op % 8 {
		case 0, 1, 2, 3, 4:
			ef, _ := e.Encode(testFrame(w, h, op, time.Duration(i)), op&0x40 != 0)
			check(ef)
		case 5:
			e.SetRates(int(r.next())*10000, float64(r.next()))
		case 6:
			nw, nh := 16+int(r.next()), 16+int(r.next())
			if e.Configure(video.EncoderConfig{Width: nw, Height: nh}) == nil {
				w, h = nw, nh
			}
		case 7:
			fr, _ := e.Drain()
			for _, ef := range fr {
				check(ef)
			}
		}
	}
	e.Close()
	if fe.maps != fe.unmaps {
		t.Fatalf("leaked mappings: %d maps, %d unmaps", fe.maps, fe.unmaps)
	}
}
