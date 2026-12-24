//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"bytes"
	"errors"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
)

const testEncTimeout = 100 * time.Millisecond

func openFakeEnc(t testing.TB, f *fakeDev, codec Codec, c video.EncoderConfig) *Encoder {
	t.Helper()
	e, err := openEncoder(f.backend(fakePath), fakePath, codec, c, testEncTimeout)
	if err != nil {
		t.Fatalf("openEncoder: %v (violations %v)", err, f.violations)
	}
	return e
}

// testFrame returns an I420 frame with Y(x,y)=seed+x+y, U=seed+1, V=seed+2.
func testFrame(w, h int, seed byte, pts time.Duration) *video.Frame {
	f := video.NewI420(w, h)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			f.Y[y*f.YStride+x] = seed + byte(x+y)
		}
	}
	for i := range f.U {
		f.U[i], f.V[i] = seed+1, seed+2
	}
	f.PTS = pts
	return f
}

func checkPayload(t *testing.T, ef *video.EncodedFrame, codec Codec, w, h int, seed byte) {
	t.Helper()
	d := ef.Data
	var px []byte
	if codec == media.CodecVP8 {
		px = d[6:10]
	} else {
		i := bytes.LastIndex(d, []byte{0, 0, 0, 1})
		px = d[i+5 : i+9]
	}
	want := []byte{seed, seed + 1, seed + 2, seed + byte(w-1+h-1)}
	if !bytes.Equal(px, want) {
		t.Fatalf("device saw Y0,U0,V0,Ylast = %v, want %v", px, want)
	}
}

func TestEncodeFlow(t *testing.T) {
	cases := []struct {
		mplane bool
		raws   []string
	}{
		{false, []string{"NV12"}}, {true, []string{"NV12"}}, {false, []string{"YU12"}}, {true, []string{"YU12"}},
		{true, []string{"NM12"}}, {true, []string{"YM12"}}, {false, []string{"NV21"}}, {true, []string{"YM21"}},
		{false, []string{"RGB3", "YV12"}},
	}
	for _, c := range cases {
		for _, codec := range []Codec{media.CodecH264, media.CodecVP8} {
			t.Run(c.raws[0]+"/"+codec, func(t *testing.T) {
				f := newFakeEncoder(c.mplane, c.raws...)
				cfg := video.EncoderConfig{Width: 100, Height: 60, FPS: 30, StartBitrate: 500_000}
				e := openFakeEnc(t, f, codec, cfg)
				for i := 0; i < 6; i++ {
					ef, err := e.Encode(testFrame(100, 60, byte(10*i), time.Duration(i)*time.Millisecond), i == 4)
					if err != nil || ef == nil {
						t.Fatalf("Encode %d: %v %v (%v)", i, ef, err, f.violations)
					}
					if ef.PTS != time.Duration(i)*time.Millisecond {
						t.Errorf("frame %d PTS %v", i, ef.PTS)
					}
					if wantKey := i == 0 || i == 4; ef.Key != wantKey {
						t.Errorf("frame %d key=%v", i, ef.Key)
					}
					if ef.Width != 100 || ef.Height != 60 {
						t.Errorf("frame %d size %dx%d", i, ef.Width, ef.Height)
					}
					checkPayload(t, ef, codec, 100, 60, byte(10*i))
				}
				if f.ctrls[cidBitrate] != 500_000 || f.ctrls[cidBitrateMode] != bitrateModeCBR || f.ctrls[cidFrameRCEnable] != 1 {
					t.Errorf("rate controls %v", f.ctrls)
				}
				if f.ctrls[cidGOPSize] != 32767 {
					t.Errorf("GOP %d", f.ctrls[cidGOPSize])
				}
				if codec == media.CodecH264 && (f.ctrls[cidH264Profile] != h264ProfileConstrainedBaseline || f.ctrls[cidHeaderMode] != headerModeJoinedWith1stFrm) {
					t.Errorf("H.264 controls %v", f.ctrls)
				}
				if codec == media.CodecVP8 && (f.ctrls[cidVPXMinQP] != 4 || f.ctrls[cidVPXMaxQP] != 112) {
					t.Errorf("VPX QP controls %v", f.ctrls)
				}
				e.SetRates(1_000_000, 15)
				if f.ctrls[cidBitrate] != 1_000_000 {
					t.Errorf("SetRates: bitrate %d", f.ctrls[cidBitrate])
				}
				fr, err := e.Drain()
				if err != nil || len(fr) != 0 {
					t.Errorf("Drain: %v %d", err, len(fr))
				}
				if ef, err := e.Encode(testFrame(100, 60, 1, time.Second), false); err != nil || ef == nil || ef.PTS != time.Second {
					t.Errorf("Encode after Drain: %v %v", ef, err)
				}
				e.Close()
				e.Close()
				checkClean(t, f)
			})
		}
	}
}

func TestEncodeSeparateHeaders(t *testing.T) {
	f := newFakeEncoder(true, "NV12")
	f.separate = true
	e := openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 64, Height: 64, FPS: 30})
	ef, err := e.Encode(testFrame(64, 64, 5, 0), false)
	if err != nil || ef == nil {
		t.Fatalf("%v %v", ef, err)
	}
	if !ef.Key || !bytes.HasPrefix(ef.Data, []byte{0, 0, 0, 1, 0x67}) || bytes.Count(ef.Data, []byte{0, 0, 0, 1}) != 3 {
		t.Fatalf("key frame without its parameter sets: key=%v % x", ef.Key, ef.Data)
	}
	checkPayload(t, ef, media.CodecH264, 64, 64, 5)
	ef, err = e.Encode(testFrame(64, 64, 6, 1), false)
	if err != nil || ef == nil || ef.Key || ef.Data[4] != 0x41 {
		t.Fatalf("inter frame: %v %v", ef, err)
	}
	e.Close()
	checkClean(t, f)
}

func TestEncodeBitstreamKey(t *testing.T) {
	for _, codec := range []Codec{media.CodecH264, media.CodecVP8} {
		f := newFakeEncoder(false, "NV12")
		f.noFlags = true
		e := openFakeEnc(t, f, codec, video.EncoderConfig{Width: 32, Height: 32})
		for i := 0; i < 3; i++ {
			ef, err := e.Encode(testFrame(32, 32, 1, time.Duration(i)), i == 2)
			if err != nil || ef == nil {
				t.Fatal(err)
			}
			if ef.Key != (i != 1) {
				t.Errorf("%s frame %d key=%v", codec, i, ef.Key)
			}
		}
		e.Close()
		checkClean(t, f)
	}
	// VP9 uncompressed header: key, inter, show_existing_frame, profile 3.
	for _, c := range []struct {
		b   []byte
		key bool
	}{{[]byte{0x80, 0x00}, true}, {[]byte{0x84, 0x00}, false}, {[]byte{0x88, 0x00}, false}, {[]byte{0xb0, 0x00}, true}, {[]byte{0xb2, 0x00}, false}, {[]byte{0x40}, false}} {
		if got := bitstreamKey(media.CodecVP9, c.b); got != c.key {
			t.Errorf("VP9 % x: key=%v", c.b, got)
		}
	}
	if !bitstreamKey(media.CodecHEVC, []byte{0, 0, 1, 0x40, 1, 0, 0, 1, 0x26, 1}) || bitstreamKey(media.CodecHEVC, []byte{0, 0, 1, 0x02, 1}) {
		t.Error("HEVC key detection")
	}
	if !headerOnly(media.CodecHEVC, []byte{0, 0, 1, 0x40, 1, 0, 0, 1, 0x42, 1, 0, 0, 1, 0x44, 1}) || headerOnly(media.CodecVP8, []byte{0, 0, 1, 0x67}) || headerOnly(media.CodecH264, nil) {
		t.Error("headerOnly")
	}
}

func TestEncodePipelined(t *testing.T) {
	f := newFakeEncoder(true, "NV12")
	f.latency = 2
	e := openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 48, Height: 32, FPS: 240})
	var got []*video.EncodedFrame
	for i := 0; i < 5; i++ {
		ef, err := e.Encode(testFrame(48, 32, byte(i), time.Duration(i)), false)
		if err != nil {
			t.Fatal(err)
		}
		if i < 2 && ef != nil {
			t.Fatalf("frame %d came out before the device produced it", i)
		}
		if ef != nil {
			got = append(got, ef)
		}
	}
	rest, err := e.Drain()
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, rest...)
	if len(got) != 5 {
		t.Fatalf("%d frames", len(got))
	}
	for i, ef := range got {
		if ef.PTS != time.Duration(i) {
			t.Errorf("frame %d PTS %v", i, ef.PTS)
		}
	}
	e.Close()
	checkClean(t, f)
}

func TestEncodeReconfigure(t *testing.T) {
	f := newFakeEncoder(true, "NV12")
	e := openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 64, Height: 48})
	if _, err := e.Encode(testFrame(64, 48, 1, 0), false); err != nil {
		t.Fatal(err)
	}
	// Rate-only change: no reallocation.
	if err := e.Configure(video.EncoderConfig{Width: 64, Height: 48, StartBitrate: 200_000, FPS: 60}); err != nil {
		t.Fatal(err)
	}
	if f.ctrls[cidBitrate] != 200_000 {
		t.Errorf("bitrate %d", f.ctrls[cidBitrate])
	}
	if err := e.Configure(video.EncoderConfig{Width: 128, Height: 96}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Encode(testFrame(64, 48, 1, 0), false); !errors.Is(err, video.ErrCorrupt) {
		t.Errorf("old-size frame: %v", err)
	}
	ef, err := e.Encode(testFrame(128, 96, 3, 7), false)
	if err != nil || ef == nil || !ef.Key || ef.Width != 128 {
		t.Fatalf("after resize: %v %v", ef, err)
	}
	checkPayload(t, ef, media.CodecH264, 128, 96, 3)
	if _, err := e.Encode(nil, false); err == nil {
		t.Error("nil frame accepted")
	}
	if err := e.Configure(video.EncoderConfig{Width: 0, Height: 10}); !errors.Is(err, video.ErrTooLarge) {
		t.Errorf("bad size: %v", err)
	}
	e.Close()
	if _, err := e.Encode(testFrame(128, 96, 3, 7), false); !errors.Is(err, ErrClosed) {
		t.Errorf("after Close: %v", err)
	}
	e.SetRates(1, 1)
	checkClean(t, f)
}

func TestEncodeNoDrainCmd(t *testing.T) {
	f := newFakeEncoder(false, "NV12")
	f.encStopOK = false
	f.latency = 1
	e := openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 32, Height: 32, FPS: 240})
	if ef, _ := e.Encode(testFrame(32, 32, 1, 0), false); ef != nil {
		t.Fatal("unexpected output")
	}
	fr, err := e.Drain()
	if err != nil || len(fr) != 0 {
		// Without ENC_CMD_STOP a held frame cannot be forced out.
		t.Fatalf("Drain: %v, %d frames", err, len(fr))
	}
	e.Close()
	checkClean(t, f)
}

func TestEncoderOpenFailures(t *testing.T) {
	f := newFakeEncoder(false, "NV12")
	cfg := video.EncoderConfig{Width: 64, Height: 64}
	if _, err := openEncoder(f.backend(fakePath), fakePath, media.CodecAV1, cfg, testEncTimeout); !errors.Is(err, ErrUnsupported) {
		t.Errorf("AV1: %v", err)
	}
	if _, err := openEncoder(f.backend(fakePath), fakePath, media.CodecVP9, cfg, testEncTimeout); !errors.Is(err, ErrUnsupported) {
		t.Errorf("codec not offered: %v", err)
	}
	f.outFmts = []v4l2Fmtdesc{fmtd("RGB3", false)}
	if _, err := openEncoder(f.backend(fakePath), fakePath, media.CodecH264, cfg, testEncTimeout); !errors.Is(err, ErrUnsupported) {
		t.Errorf("no raw format: %v", err)
	}
	f = newFakeEncoder(false, "NV12")
	f.maxW = 32
	if _, err := openEncoder(f.backend(fakePath), fakePath, media.CodecH264, cfg, testEncTimeout); !errors.Is(err, ErrUnsupported) {
		t.Errorf("size above the device maximum: %v", err)
	}
	checkClean(t, f)
	d := newFakeDecoder(false, "H264")
	if _, err := openEncoder(d.backend(fakePath), fakePath, media.CodecH264, cfg, testEncTimeout); !errors.Is(err, ErrUnsupported) {
		t.Errorf("decoder opened as encoder: %v", err)
	}
}

func TestEncoderDeviceFaults(t *testing.T) {
	sites := map[string]int{"querycap": 8, "enumfmt": 10, "reqbufs": 8, "querybuf": 12, "gctrl": 8, "queryctrl": 8,
		"dqbuf": 24, "poll": 12, "mmap": 6, "errno": 40, "process": 10}
	for site, n := range sites {
		for v := 1; v < n; v++ {
			for at := 1; at <= 9; at += 4 {
				f := newFakeEncoder(v%2 == 1, "NV12", "YU12")
				f.fault = faultAt(site, at, v)
				f.latency = at % 2
				e, err := openEncoder(f.backend(fakePath), fakePath, media.CodecH264, video.EncoderConfig{Width: 64, Height: 48}, 20*time.Millisecond)
				if err != nil {
					checkClean(t, f)
					continue
				}
				for i := 0; i < 5; i++ {
					_, _ = e.Encode(testFrame(64, 48, byte(i), time.Duration(i)), i == 3)
				}
				_, _ = e.Drain()
				_ = e.Configure(video.EncoderConfig{Width: 96, Height: 64})
				_, _ = e.Encode(testFrame(96, 64, 1, 9), false)
				e.Close()
				if f.maps != f.unmaps {
					t.Errorf("%s=%d@%d: %d maps, %d unmaps", site, v, at, f.maps, f.unmaps)
				}
			}
		}
	}
}

func TestEncoderTimeout(t *testing.T) {
	f := newFakeEncoder(true, "NV12")
	e := openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 32, Height: 32})
	f.stuck = true
	start := time.Now()
	if _, err := e.Encode(testFrame(32, 32, 1, 0), false); !errors.Is(err, ErrTimeout) {
		t.Fatalf("stuck: %v", err)
	}
	e.Close()
	if time.Since(start) > time.Second {
		t.Fatal("stuck device blocked")
	}
	// Device that never encodes: OUTPUT fills up, then Encode times out.
	f = newFakeEncoder(true, "NV12")
	f.fault = func(site string, n int) int {
		if site == "process" {
			return 1
		}
		return 0
	}
	e = openFakeEnc(t, f, media.CodecH264, video.EncoderConfig{Width: 32, Height: 32, FPS: 240})
	var err error
	for i := 0; i < 10 && err == nil; i++ {
		_, err = e.Encode(testFrame(32, 32, 1, time.Duration(i)), false)
	}
	if !errors.Is(err, ErrTimeout) {
		t.Fatalf("stalled: %v", err)
	}
	e.Close()
	checkClean(t, f)
}

func TestH264ProfileLevel(t *testing.T) {
	for _, c := range []struct {
		id          string
		prof, level int32
	}{
		{"42e01f", h264ProfileConstrainedBaseline, 9},
		{"42001f", h264ProfileBaseline, 9},
		{"4d0032", h264ProfileMain, 14},
		{"4d002a", h264ProfileMain, 13},
		{"640c34", h264ProfileHigh, 16},
		{"42f00b", h264ProfileConstrainedBaseline, 1},
		{"zzzzzz", h264ProfileConstrainedBaseline, -1},
		{"42e0", h264ProfileConstrainedBaseline, -1},
	} {
		p, l := h264ProfileLevel(map[string]string{"profile-level-id": c.id})
		if p != c.prof || l != c.level {
			t.Errorf("%s: %d %d, want %d %d", c.id, p, l, c.prof, c.level)
		}
	}
}
