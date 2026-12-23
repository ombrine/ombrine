package ptypes

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBestVideoFormat(t *testing.T) {
	c920 := []VideoFormat{
		{640, 480, 30, PixYUY2}, {1280, 720, 10, PixYUY2}, {1920, 1080, 5, PixYUY2},
		{640, 480, 30, PixMJPEG}, {1280, 720, 30, PixMJPEG}, {1920, 1080, 30, PixMJPEG},
		{320, 240, 30, PixYUY2},
	}
	cases := []struct {
		want, got VideoFormat
	}{
		{VideoFormat{}, VideoFormat{640, 480, 30, PixYUY2}},                                    // default: raw beats MJPEG
		{VideoFormat{Width: 1280, Height: 720, FPS: 30}, VideoFormat{1280, 720, 30, PixMJPEG}}, // rate needs MJPEG
		{VideoFormat{Width: 1280, Height: 720, FPS: 10}, VideoFormat{1280, 720, 10, PixYUY2}},
		{VideoFormat{Width: 1280, Height: 720}, VideoFormat{1280, 720, 10, PixYUY2}},
		{VideoFormat{Width: 1000, Height: 600, FPS: 30}, VideoFormat{1280, 720, 30, PixMJPEG}},
		{VideoFormat{Width: 640, Height: 480, FPS: 30, Pix: PixMJPEG}, VideoFormat{640, 480, 30, PixMJPEG}},
		{VideoFormat{Height: 240}, VideoFormat{320, 240, 30, PixYUY2}},
	}
	for _, c := range cases {
		got, ok := BestVideoFormat(c920, c.want)
		if !ok || got != c.got {
			t.Errorf("want %v: got %v, expected %v", c.want, got, c.got)
		}
	}
	if _, ok := BestVideoFormat(nil, VideoFormat{}); ok {
		t.Error("empty list")
	}
	if _, ok := BestVideoFormat([]VideoFormat{{0, 0, 30, PixI420}, {10, 10, 30, PixUnknown}}, VideoFormat{}); ok {
		t.Error("invalid formats chosen")
	}
}

func TestRawFrameValidate(t *testing.T) {
	ok := []RawFrame{
		{Format: VideoFormat{Width: 3, Height: 3, Pix: PixI420}, Planes: [3][]byte{make([]byte, 9), make([]byte, 4), make([]byte, 4)}, Strides: [3]int{3, 2, 2}},
		{Format: VideoFormat{Width: 3, Height: 3, Pix: PixNV12}, Planes: [3][]byte{make([]byte, 9), make([]byte, 8)}, Strides: [3]int{3, 4}},
		{Format: VideoFormat{Width: 3, Height: 2, Pix: PixYUY2}, Planes: [3][]byte{make([]byte, 8+8)}, Strides: [3]int{8}},
		{Format: VideoFormat{Width: 2, Height: 2, Pix: PixBGRA}, Planes: [3][]byte{make([]byte, 16+8)}, Strides: [3]int{16}}, // padded rows, last row short
		{Format: VideoFormat{Width: 2, Height: 2, Pix: PixMJPEG}, Planes: [3][]byte{{0xff, 0xd8}}},
	}
	for i, f := range ok {
		if err := f.Validate(); err != nil {
			t.Errorf("ok[%d]: %v", i, err)
		}
	}
	bad := []RawFrame{
		{Format: VideoFormat{Width: 3, Height: 3, Pix: PixI420}, Planes: [3][]byte{make([]byte, 9), make([]byte, 4), make([]byte, 3)}, Strides: [3]int{3, 2, 2}},
		{Format: VideoFormat{Width: 3, Height: 3, Pix: PixI420}, Planes: [3][]byte{make([]byte, 9), make([]byte, 4), make([]byte, 4)}, Strides: [3]int{3, 1, 2}},
		{Format: VideoFormat{Width: 3, Height: 2, Pix: PixYUY2}, Planes: [3][]byte{make([]byte, 11)}, Strides: [3]int{6}},
		{Format: VideoFormat{Width: 0, Height: 2, Pix: PixBGRA}},
		{Format: VideoFormat{Width: 9000, Height: 2, Pix: PixBGRA}},
		{Format: VideoFormat{Width: 2, Height: 2, Pix: PixMJPEG}},
		{Format: VideoFormat{Width: 2, Height: 2, Pix: PixUnknown}},
		{Format: VideoFormat{Width: 2, Height: 2, Pix: PixelFormat(77)}},
	}
	for i, f := range bad {
		if err := f.Validate(); !errors.Is(err, ErrCaptureFormat) {
			t.Errorf("bad[%d] accepted", i)
		}
	}
}

func TestNormalizeAudioCaptureConfig(t *testing.T) {
	c, err := NormalizeAudioCaptureConfig(AudioCaptureConfig{})
	if err != nil || c.SampleRate != 48000 || c.Channels != 1 || c.Frames != 480 {
		t.Fatalf("%+v %v", c, err)
	}
	c, err = NormalizeAudioCaptureConfig(AudioCaptureConfig{SampleRate: 16000, Channels: 2})
	if err != nil || c.Frames != 160 {
		t.Fatalf("%+v %v", c, err)
	}
	for _, b := range []AudioCaptureConfig{{SampleRate: 1}, {Channels: 9}, {Frames: -1}, {Frames: 1 << 20}, {SampleRate: 1 << 20}} {
		if _, err := NormalizeAudioCaptureConfig(b); err == nil {
			t.Errorf("%+v accepted", b)
		}
	}
}

func TestTruncateLabel(t *testing.T) {
	if got := TruncateLabel("HD Pro\x00 Webcam\n C920\u0085"); got != "HD Pro Webcam C920" {
		t.Fatalf("%q", got)
	}
	long := strings.Repeat("é", 200) // 400 bytes
	got := TruncateLabel(long)
	if len(got) > MaxDeviceLabel || !utf8.ValidString(got) || len(got) != 256 {
		t.Fatalf("len %d valid %v", len(got), utf8.ValidString(got))
	}
}

func TestPixelFormatStrides(t *testing.T) {
	if PixI420.MinStride(1, 5) != 3 || PixNV12.MinStride(1, 5) != 6 || PixYUY2.MinStride(0, 5) != 12 || PixRGB24.MinStride(0, 5) != 15 {
		t.Fatal("strides")
	}
	if PixI420.PlaneRows(2, 5) != 3 || PixYUY2.PlaneRows(1, 5) != 0 || PixMJPEG.Planes() != 1 {
		t.Fatal("rows")
	}
	if PixNV21.String() != "NV21" || PixelFormat(99).String() != "PixelFormat(99)" || VideoInput.String() != "videoinput" {
		t.Fatal("names")
	}
}

func TestWatchers(t *testing.T) {
	var w Watchers
	n := 0
	c1, first := w.Add(func() { n++ })
	if !first {
		t.Fatal("first")
	}
	c2, first := w.Add(func() { n += 10 })
	if first {
		t.Fatal("second marked first")
	}
	w.Notify()
	c1()
	c1()
	w.Notify()
	c2()
	if n != 21 || w.Len() != 0 {
		t.Fatalf("n=%d len=%d", n, w.Len())
	}
}
