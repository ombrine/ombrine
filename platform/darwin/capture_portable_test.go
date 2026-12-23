package darwin

// Unit tests of the GOOS-independent capture helpers (run on Linux too).

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
	"testing"
	"time"
	"unsafe"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

func TestCaptureFourCC(t *testing.T) {
	if got := fourCC("420v"); got != 0x34323076 {
		t.Fatalf("fourCC(420v) = %#x", got)
	}
	if got := fourCC("dIn"); got != 0x64496e20 { // padded with a space, like 'dIn '
		t.Fatalf("fourCC(dIn) = %#x", got)
	}
	for _, s := range []string{"420v", "BGRA", "lpcm", "dev#", "fmt?"} {
		if got := fourCCString(fourCC(s)); got != s {
			t.Errorf("round trip %q -> %q", s, got)
		}
	}
	if got := fourCCString(0xfffefd66); got != "0xfffefd66" {
		t.Errorf("non-printable code rendered as %q", got)
	}
	if got := fourCCString(uint32(0xFFFEFAC6)); got[:2] != "0x" { // -66874
		t.Errorf("negative OSStatus rendered as %q", got)
	}
}

func TestCapturePixelTables(t *testing.T) {
	want := map[string]ptypes.PixelFormat{
		"420v": ptypes.PixNV12, "420f": ptypes.PixNV12, "2vuy": ptypes.PixUYVY, "yuvs": ptypes.PixYUY2,
		"BGRA": ptypes.PixBGRA, "y420": ptypes.PixI420, "dmb1": ptypes.PixMJPEG, "jpeg": ptypes.PixMJPEG,
		"avc1": ptypes.PixUnknown, "x420": ptypes.PixUnknown,
	}
	for s, p := range want {
		if got := pixFromFourCC(fourCC(s)); got != p {
			t.Errorf("pixFromFourCC(%s) = %v, want %v", s, got, p)
		}
	}
	if nativeRank(cvPix420v) >= nativeRank(cvPix2vuy) || nativeRank(cvPix2vuy) >= nativeRank(cmCodecDMB) {
		t.Error("native ranks out of order")
	}
	cases := []struct {
		native uint32
		avail  []uint32
		want   uint32
	}{
		{cvPix2vuy, nil, cvPix420v},
		{cvPix2vuy, []uint32{cvPixBGRA, cvPix420v, cvPix2vuy}, cvPix420v},
		{cvPixYuvs, []uint32{cvPixBGRA, cvPix2vuy, cvPixYuvs}, cvPixYuvs},
		{cmCodecDMB, []uint32{cvPixBGRA, cvPixYuvs, cmCodecDMB}, cvPixYuvs},
		{cmCodecDMB, []uint32{cmCodecDMB, cvPixBGRA}, cvPixBGRA},
		{cvPix420v, []uint32{fourCC("x420")}, 0},
	}
	for _, c := range cases {
		if got := outputPixel(c.native, c.avail); got != c.want {
			t.Errorf("outputPixel(%s, %v) = %s, want %s", fourCCString(c.native), c.avail, fourCCString(got), fourCCString(c.want))
		}
	}
}

func TestCaptureLayouts(t *testing.T) {
	sizes := []struct {
		name      string
		got, want uintptr
	}{
		{"CMTime", unsafe.Sizeof(cmTime{}), 24},
		{"CMTime.timescale", unsafe.Offsetof(cmTime{}.Timescale), 8},
		{"CMTime.flags", unsafe.Offsetof(cmTime{}.Flags), 12},
		{"CMTime.epoch", unsafe.Offsetof(cmTime{}.Epoch), 16},
		{"CMVideoDimensions", unsafe.Sizeof(cmVideoDimensions{}), 8},
		{"AudioStreamBasicDescription", unsafe.Sizeof(lpcmFormat{}), 40},
		{"ASBD.mFormatID", unsafe.Offsetof(lpcmFormat{}.FormatID), 8},
		{"ASBD.mChannelsPerFrame", unsafe.Offsetof(lpcmFormat{}.ChannelsPerFrame), 28},
		{"AudioObjectPropertyAddress", unsafe.Sizeof(aoPropAddr{}), 12},
	}
	if unsafe.Sizeof(uintptr(0)) == 8 {
		sizes = append(sizes,
			struct {
				name      string
				got, want uintptr
			}{"Block_literal", unsafe.Sizeof(blockLiteral{}), 40},
			struct {
				name      string
				got, want uintptr
			}{"Block_literal.invoke", unsafe.Offsetof(blockLiteral{}.invoke), 16},
			struct {
				name      string
				got, want uintptr
			}{"Block_literal.id", unsafe.Offsetof(blockLiteral{}.id), blockIDOffset},
			struct {
				name      string
				got, want uintptr
			}{"Block_descriptor", unsafe.Sizeof(blockDescriptor{}), 40},
			struct {
				name      string
				got, want uintptr
			}{"Block_descriptor.signature", unsafe.Offsetof(blockDescriptor{}.signature), 32})
	}
	for _, s := range sizes {
		if s.got != s.want {
			t.Errorf("%s = %d, want %d", s.name, s.got, s.want)
		}
	}
	f := floatFormat(44100, 2)
	if f.SampleRate != 44100 || f.FormatID != 0x6C70636D || f.FormatFlags != 9 || f.BytesPerFrame != 8 ||
		f.BytesPerPacket != 8 || f.FramesPerPacket != 1 || f.ChannelsPerFrame != 2 || f.BitsPerChannel != 32 {
		t.Errorf("floatFormat = %+v", f)
	}
	if blockHasCopyDispose != 0x02000000 || blockHasSignature != 0x40000000 {
		t.Error("block flags")
	}
}

func TestCaptureCMTime(t *testing.T) {
	if s, ok := (cmTime{Value: 1, Timescale: 30, Flags: 1}).seconds(); !ok || math.Abs(s-1.0/30) > 1e-12 {
		t.Errorf("1/30 = %v %v", s, ok)
	}
	for _, bad := range []cmTime{{Value: 1, Timescale: 0, Flags: 1}, {Value: 1, Timescale: 30}, {Value: 1, Timescale: 30, Flags: 1 | 4}, {Value: 1, Timescale: -3, Flags: 1}} {
		if _, ok := bad.seconds(); ok {
			t.Errorf("%+v accepted", bad)
		}
	}
	if got := frameInterval(30); got.Value != 33333 || got.Timescale != 1e6 || got.Flags != 1 {
		t.Errorf("frameInterval(30) = %+v", got)
	}
	for _, fps := range []float64{0, -1, math.NaN(), math.Inf(1), 1e9} {
		s, ok := frameInterval(fps).seconds()
		if !ok || s < 1.0/ptypes.MaxVideoFPS-1e-6 || s > 1 {
			t.Errorf("frameInterval(%v) = %v s", fps, s)
		}
	}
}

func bufferList(channels ...uint32) []byte {
	b := make([]byte, 8+16*len(channels))
	binary.LittleEndian.PutUint32(b, uint32(len(channels)))
	for i, c := range channels {
		binary.LittleEndian.PutUint32(b[8+16*i:], c)
		binary.LittleEndian.PutUint32(b[12+16*i:], 4096)
	}
	return b
}

func TestCaptureBufferList(t *testing.T) {
	if n, ok := bufferListChannels(bufferList(2)); !ok || n != 2 {
		t.Errorf("one stereo buffer: %d %v", n, ok)
	}
	if n, ok := bufferListChannels(bufferList(1, 1, 1, 1)); !ok || n != 4 {
		t.Errorf("four mono buffers: %d %v", n, ok)
	}
	if n, ok := bufferListChannels(bufferList()); !ok || n != 0 {
		t.Errorf("empty list: %d %v", n, ok)
	}
	b := bufferList(2)
	binary.LittleEndian.PutUint32(b, 1000) // count beyond the bytes
	if _, ok := bufferListChannels(b); ok {
		t.Error("oversized count accepted")
	}
	binary.LittleEndian.PutUint32(b, 0xffffffff)
	if _, ok := bufferListChannels(b); ok {
		t.Error("negative count accepted")
	}
	if _, ok := bufferListChannels(bufferList(1 << 20)); ok {
		t.Error("absurd channel count accepted")
	}
	if _, ok := bufferListChannels(make([]byte, 4)); ok {
		t.Error("short list accepted")
	}
}

func FuzzCaptureBufferList(f *testing.F) {
	f.Add(bufferList(2))
	f.Add(bufferList(1, 1))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, b []byte) {
		fuzzcheck.Run(t, func() {
			if n, ok := bufferListChannels(b); ok && (n < 0 || n > 1024*len(b)) {
				t.Fatalf("channels %d from %d bytes", n, len(b))
			}
		})
	})
}

func TestCaptureErrorMapping(t *testing.T) {
	status := []struct {
		st   int32
		want error
	}{
		{aqeInvalidDevice, ptypes.ErrDeviceNotFound},
		{osBadDevice, ptypes.ErrDeviceNotFound},
		{aqePermissions, ptypes.ErrCaptureDenied},
		{aqeCannotStart, ptypes.ErrDeviceBusy},
		{osHogged, ptypes.ErrDeviceBusy},
		{osFmtUnsupported, ptypes.ErrCaptureFormat},
		{aqeQueueInvalidated, ptypes.ErrDeviceLost},
		{osNotRunning, ptypes.ErrDeviceLost},
	}
	for _, c := range status {
		err := statusError("op", c.st)
		if !errors.Is(err, c.want) {
			t.Errorf("statusError(%d) = %v, want %v", c.st, err, c.want)
		}
	}
	if s := statusError("AudioQueueStart", osHogged).Error(); !contains(s, "'!hog'") && !contains(s, "!hog") {
		t.Errorf("message %q", s)
	}
	av := []struct {
		code int64
		open bool
		want error
	}{
		{averrNotAuthorized, true, ptypes.ErrCaptureDenied},
		{averrNotAuthorized, false, ptypes.ErrCaptureDenied},
		{averrDeviceInUseByOtherApp, true, ptypes.ErrDeviceBusy},
		{averrDeviceAlreadyUsed, false, ptypes.ErrDeviceBusy},
		{averrDeviceNotConnected, true, ptypes.ErrDeviceNotFound},
		{averrDeviceWasDisconnected, false, ptypes.ErrDeviceLost},
		{averrFormatUnsupported, true, ptypes.ErrCaptureFormat},
		{averrUnknown, false, ptypes.ErrDeviceLost},
		{averrUnknown, true, ptypes.ErrDeviceBusy},
	}
	for _, c := range av {
		if got := avError(c.code, c.open); got != c.want {
			t.Errorf("avError(%d, %v) = %v, want %v", c.code, c.open, got, c.want)
		}
	}
	sck := []struct {
		code int64
		open bool
		want error
	}{
		{scerrUserDeclined, true, ptypes.ErrCaptureDenied},
		{scerrMissingEntitlements, false, ptypes.ErrCaptureDenied},
		{scerrNoCaptureSource, true, ptypes.ErrDeviceNotFound},
		{scerrNoCaptureSource, false, ptypes.ErrDeviceLost},
		{scerrUserStopped, false, ptypes.ErrDeviceLost},
		{scerrFailedToStart, true, ptypes.ErrDeviceBusy},
		{-1, false, ptypes.ErrDeviceLost},
	}
	for _, c := range sck {
		if got := sckError(c.code, c.open); got != c.want {
			t.Errorf("sckError(%d, %v) = %v, want %v", c.code, c.open, got, c.want)
		}
	}
	tcc := []struct {
		st   int64
		err  error
		ask  bool
		name string
	}{
		{avAuthAuthorized, nil, false, "authorized"},
		{avAuthNotDetermined, nil, true, "not determined"},
		{avAuthDenied, ptypes.ErrCaptureDenied, false, "denied"},
		{avAuthRestricted, ptypes.ErrCaptureDenied, false, "restricted"},
		{-1, ptypes.ErrCaptureDenied, false, "unavailable"},
		{99, ptypes.ErrCaptureDenied, false, "unknown"},
	}
	for _, c := range tcc {
		if err, ask := tccDecision(c.st); err != c.err || ask != c.ask {
			t.Errorf("tccDecision(%s) = %v %v", c.name, err, ask)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestCaptureIDs(t *testing.T) {
	if u, ok := nativeID("coreaudio:BuiltInMicrophoneDevice", idCoreAudio); !ok || u != "BuiltInMicrophoneDevice" {
		t.Errorf("coreaudio id: %q %v", u, ok)
	}
	if u, ok := nativeID("avf:0x1420000005ac8600", idAVF); !ok || u != "0x1420000005ac8600" {
		t.Errorf("avf id: %q %v", u, ok)
	}
	for _, bad := range []string{"", "avf:", "coreaudio:x", "avf:a\x00b", "avf:" + string(make([]byte, maxNativeID+1))} {
		if _, ok := nativeID(bad, idAVF); ok {
			t.Errorf("nativeID(%q) accepted", bad)
		}
	}
	for _, c := range []struct {
		id   string
		kind ptypes.DisplayKind
		n    uint32
	}{{"sck:display:1", ptypes.DisplayMonitor, 1}, {"sck:window:4294967295", ptypes.DisplayWindow, math.MaxUint32}, {"sck:window:0", ptypes.DisplayWindow, 0}} {
		k, n, ok := parseSourceID(c.id)
		if !ok || k != c.kind || n != c.n {
			t.Errorf("parseSourceID(%q) = %v %d %v", c.id, k, n, ok)
		}
		if sourceID(k, n) != c.id {
			t.Errorf("sourceID round trip %q -> %q", c.id, sourceID(k, n))
		}
	}
	for _, bad := range []string{"", "sck:display:", "sck:display:-1", "sck:window:4294967296", "sck:window:12345678901", "sck:display:1a", "x11:1", "sck:display: 1"} {
		if _, _, ok := parseSourceID(bad); ok {
			t.Errorf("parseSourceID(%q) accepted", bad)
		}
	}
}

func TestCaptureOrderDevices(t *testing.T) {
	long := "\x01"
	for i := 0; i < 300; i++ {
		long += "é"
	}
	devs := []ptypes.DeviceInfo{
		{ID: "coreaudio:spk", Kind: ptypes.AudioOutput, Default: true},
		{ID: "avf:b", Kind: ptypes.VideoInput},
		{ID: "coreaudio:mic2", Kind: ptypes.AudioInput, Label: long},
		{ID: "avf:a", Kind: ptypes.VideoInput, Default: true},
		{ID: "coreaudio:mic1", Kind: ptypes.AudioInput, Default: true},
		{ID: "coreaudio:mic3", Kind: ptypes.AudioInput, Default: true}, // a second default is demoted
	}
	got := orderDevices(devs)
	order := []string{"coreaudio:mic1", "coreaudio:mic3", "coreaudio:mic2", "avf:a", "avf:b", "coreaudio:spk"}
	if len(got) != len(order) {
		t.Fatalf("got %d devices", len(got))
	}
	for i, id := range order {
		if got[i].ID != id {
			t.Errorf("position %d: %s, want %s", i, got[i].ID, id)
		}
	}
	if !got[0].Default || got[1].Default {
		t.Error("second default kept")
	}
	if l := got[2].Label; l == "" || len(l) > ptypes.MaxDeviceLabel || l[0] == 1 {
		t.Errorf("label not bounded/cleaned: %d bytes", len(l))
	}
	var many []ptypes.DeviceInfo
	for i := 0; i < 3*ptypes.MaxCaptureDevices; i++ {
		many = append(many, ptypes.DeviceInfo{Kind: ptypes.AudioInput})
	}
	if n := len(orderDevices(many)); n != ptypes.MaxCaptureDevices {
		t.Errorf("kept %d devices of one kind", n)
	}
}

func TestCaptureCameraFormats(t *testing.T) {
	fs := []camFormat{
		{sub: cmCodecDMB, w: 1280, h: 720, maxFPS: []float64{30}},
		{sub: cvPix2vuy, w: 1280, h: 720, maxFPS: []float64{10}},
		{sub: cvPix420v, w: 640, h: 480, maxFPS: []float64{30, 15}},
		{sub: cvPix2vuy, w: 640, h: 480, maxFPS: []float64{30}},
		{sub: cvPix420v, w: 1920, h: 1080, maxFPS: []float64{29.97002997}},
		{sub: cvPix420v, w: -1, h: 480, maxFPS: []float64{30}},                      // hostile size
		{sub: cvPix420v, w: 320, h: 240, maxFPS: []float64{math.NaN(), 1e9, -5, 0}}, // hostile rates
		{sub: cvPix420v, w: 99999, h: 240, maxFPS: []float64{30}},
	}
	list := cameraFormats(fs, ptypes.PixNV12)
	want := map[ptypes.VideoFormat]bool{
		{Width: 1280, Height: 720, FPS: 30, Pix: ptypes.PixNV12}:     true,
		{Width: 1280, Height: 720, FPS: 10, Pix: ptypes.PixNV12}:     true,
		{Width: 640, Height: 480, FPS: 30, Pix: ptypes.PixNV12}:      true,
		{Width: 640, Height: 480, FPS: 15, Pix: ptypes.PixNV12}:      true,
		{Width: 1920, Height: 1080, FPS: 29.97, Pix: ptypes.PixNV12}: true,
	}
	if len(list) != len(want) {
		t.Fatalf("formats %v", list)
	}
	for _, f := range list {
		if !want[f] {
			t.Errorf("unexpected format %v", f)
		}
	}
	// 640x480@30 exists as 420v and 2vuy: the 420v one is opened.
	fi, ri, vf, ok := pickCameraFormat(fs, ptypes.VideoFormat{}, ptypes.PixNV12)
	if !ok || fi != 2 || ri != 0 || vf.Width != 640 || vf.FPS != 30 {
		t.Errorf("default pick: %d %d %v %v", fi, ri, vf, ok)
	}
	// 720p at 30 only as MJPEG: still chosen (size dominates).
	fi, ri, vf, ok = pickCameraFormat(fs, ptypes.VideoFormat{Width: 1280, Height: 720, FPS: 30}, ptypes.PixNV12)
	if !ok || fi != 0 || ri != 0 || vf.FPS != 30 {
		t.Errorf("720p pick: %d %d %v %v", fi, ri, vf, ok)
	}
	fi, ri, _, ok = pickCameraFormat(fs, ptypes.VideoFormat{Width: 640, Height: 480, FPS: 15, Pix: ptypes.PixI420}, ptypes.PixNV12)
	if !ok || fi != 2 || ri != 1 {
		t.Errorf("15 fps pick: %d %d %v", fi, ri, ok)
	}
	if _, _, _, ok := pickCameraFormat(nil, ptypes.VideoFormat{}, ptypes.PixNV12); ok {
		t.Error("pick from no formats")
	}
	if _, _, _, ok := pickCameraFormat(fs[5:8], ptypes.VideoFormat{}, ptypes.PixNV12); ok {
		t.Error("pick from only hostile formats")
	}
	var many []camFormat
	for i := 0; i < 5000; i++ {
		many = append(many, camFormat{sub: cvPix420v, w: 16 + i, h: 16, maxFPS: []float64{30}})
	}
	if n := len(cameraFormats(many, ptypes.PixNV12)); n > ptypes.MaxVideoFormats {
		t.Errorf("%d formats listed", n)
	}
}

func TestCapturePlaneSpan(t *testing.T) {
	cases := []struct {
		pix                  ptypes.PixelFormat
		plane, w, h, bpr, ph int
		want                 int
		ok                   bool
	}{
		{ptypes.PixNV12, 0, 640, 480, 640, 480, 640*479 + 640, true},
		{ptypes.PixNV12, 1, 640, 480, 704, 240, 704*239 + 640, true},
		{ptypes.PixNV12, 1, 641, 481, 642, 241, 642*240 + 642, true},
		{ptypes.PixNV12, 1, 640, 480, 639, 240, 0, false}, // stride too small
		{ptypes.PixNV12, 1, 640, 480, 640, 239, 0, false}, // too few rows
		{ptypes.PixNV12, 2, 640, 480, 640, 240, 0, false}, // no such plane
		{ptypes.PixBGRA, 0, 100, 10, 448, 10, 448*9 + 400, true},
		{ptypes.PixBGRA, 0, 100, 10, 1 << 40, 10, 0, false},
		{ptypes.PixUYVY, 0, 3, 2, 8, 2, 8 + 8, true},
		{ptypes.PixI420, 2, 5, 5, 3, 3, 3*2 + 3, true},
		{ptypes.PixBGRA, 0, 0, 10, 448, 10, 0, false},
		{ptypes.PixBGRA, 0, 100, ptypes.MaxVideoDimension + 1, 448, 10, 0, false},
		{ptypes.PixBGRA, 0, 100, 10, 448, -1, 0, false},
		{ptypes.PixMJPEG, 0, 100, 10, 448, 10, 0, false},
	}
	for _, c := range cases {
		got, ok := planeSpan(c.pix, c.plane, c.w, c.h, c.bpr, c.ph)
		if got != c.want || ok != c.ok {
			t.Errorf("planeSpan(%v, %d, %dx%d, bpr %d, rows %d) = %d %v, want %d %v", c.pix, c.plane, c.w, c.h, c.bpr, c.ph, got, ok, c.want, c.ok)
		}
	}
	// A frame built from the spans validates.
	f := ptypes.RawFrame{Format: ptypes.VideoFormat{Width: 641, Height: 481, Pix: ptypes.PixNV12}}
	for i := 0; i < 2; i++ {
		bpr := 704
		n, ok := planeSpan(ptypes.PixNV12, i, 641, 481, bpr, 481)
		if !ok {
			t.Fatal("span refused")
		}
		f.Planes[i], f.Strides[i] = make([]byte, n), bpr
	}
	if err := f.Validate(); err != nil {
		t.Errorf("frame from spans: %v", err)
	}
}

func FuzzCapturePlaneSpan(f *testing.F) {
	f.Add(int(ptypes.PixNV12), 1, 640, 480, 640, 240)
	f.Add(int(ptypes.PixBGRA), 0, 1, 1, 4, 1)
	f.Fuzz(func(t *testing.T, pix, plane, w, h, bpr, ph int) {
		fuzzcheck.Run(t, func() {
			n, ok := planeSpan(ptypes.PixelFormat(pix), plane, w, h, bpr, ph)
			if !ok {
				return
			}
			if n <= 0 || n > bpr*ph || bpr > maxPlaneStride {
				t.Fatalf("span %d beyond plane %d*%d", n, bpr, ph)
			}
		})
	})
}

func TestCaptureScreenGeometry(t *testing.T) {
	cases := []struct{ src, max, want image.Point }{
		{image.Pt(1920, 1080), image.Pt(320, 320), image.Pt(320, 180)},
		{image.Pt(1080, 1920), image.Pt(320, 320), image.Pt(180, 320)},
		{image.Pt(10000, 1), image.Pt(100, 100), image.Pt(100, 1)},
		{image.Pt(0, 10), image.Pt(100, 100), image.Point{}},
		{image.Pt(math.MaxInt32, math.MaxInt32), image.Pt(100, 50), image.Pt(50, 50)},
	}
	for _, c := range cases {
		if got := fitSize(c.src, c.max); got != c.want {
			t.Errorf("fitSize(%v, %v) = %v, want %v", c.src, c.max, got, c.want)
		}
	}
	if w, h, ok := streamSize(1440, 900, 2); !ok || w != 2880 || h != 1800 {
		t.Errorf("streamSize retina = %d %d %v", w, h, ok)
	}
	if w, h, ok := streamSize(1001, 601, 1); !ok || w != 1000 || h != 600 {
		t.Errorf("streamSize odd = %d %d %v", w, h, ok)
	}
	if w, h, ok := streamSize(20000, 10000, 1); !ok || w != ptypes.MaxVideoDimension || h != ptypes.MaxVideoDimension/2 {
		t.Errorf("streamSize huge = %d %d %v", w, h, ok)
	}
	for _, bad := range [][3]float64{{0, 100, 1}, {100, math.NaN(), 1}, {math.Inf(1), 10, 1}, {1, 1, 1}} {
		if _, _, ok := streamSize(bad[0], bad[1], bad[2]); ok {
			t.Errorf("streamSize(%v) accepted", bad)
		}
	}
	if w, _, ok := streamSize(100, 100, math.NaN()); !ok || w != 100 {
		t.Errorf("NaN scale: %d %v", w, ok)
	}
	if r := cgRect(10, 20, 300, 200); r != image.Rect(10, 20, 310, 220) {
		t.Errorf("cgRect = %v", r)
	}
	if r := cgRect(math.Inf(-1), math.NaN(), 1e300, 5); r.Min.X != -1e6 || r.Dx() != 1e6 || r.Min.Y != 0 {
		t.Errorf("hostile cgRect = %v", r)
	}
	if r := cgRect(0, 0, -5, 5); !r.Empty() {
		t.Errorf("negative cgRect = %v", r)
	}
	titles := []struct{ app, title, want string }{
		{"Safari", "Apple", "Safari: Apple"},
		{"Finder", "", "Finder"},
		{"", "Untitled", "Untitled"},
		{"Notes", "Notes", "Notes"},
		{" ", "\t", ""},
	}
	for _, c := range titles {
		if got := windowTitle(c.app, c.title); got != c.want {
			t.Errorf("windowTitle(%q, %q) = %q", c.app, c.title, got)
		}
	}
}

func TestCaptureSelectorEncodings(t *testing.T) {
	for _, m := range []objcMethodSpec{selCaptureSample, selSCKSample, selSCKStopped, selNotification} {
		if got, want := encodingArgs(m.types), selectorArgs(m.sel)+2; got != want {
			t.Errorf("%s: encoding %q has %d arguments, selector needs %d", m.sel, m.types, got, want)
		}
	}
	blocks := map[string]int{sigBlockBool: 2, sigBlockError: 2, sigBlockObjError: 3, sigBlockImageErr: 3, sigBlockEnumerate: 4}
	for sig, want := range blocks {
		if got := encodingArgs(sig); got != want {
			t.Errorf("block %q: %d arguments, want %d", sig, got, want)
		}
	}
	for enc, want := range map[string]int{
		"v24@0:8@16": 3,
		"{CGRect={CGPoint=dd}{CGSize=dd}}@:{_NSRange=QQ}^{_NSRange=QQ}": 4,
		"@\"NSString\"@:": 2,
		"rv@:r^v":         3,
		"v@:{bad":         -1,
		"v@:{a)":          -1,
		"v@:%":            -1,
		"":                -1,
	} {
		if got := encodingArgs(enc); got != want {
			t.Errorf("encodingArgs(%q) = %d, want %d", enc, got, want)
		}
	}
}

func FuzzCaptureEncoding(f *testing.F) {
	f.Add(selCaptureSample.types)
	f.Add("^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^^v")
	f.Add("{{{{{{{")
	f.Fuzz(func(t *testing.T, s string) {
		fuzzcheck.Run(t, func() {
			if n := encodingArgs(s); n < -1 || n > len(s) {
				t.Fatalf("encodingArgs(%q) = %d", s, n)
			}
		})
	})
}

func TestCaptureRingBasic(t *testing.T) {
	q := newCaptureRing(2, 4) // 8 samples
	t0 := time.Unix(100, 0)
	q.write([]float32{1, 1, 2, 2, 3}, t0) // trailing half frame ignored
	if q.buffered() != 2 {
		t.Fatalf("buffered %d", q.buffered())
	}
	if n, at := q.position(); n != 2 || !at.Equal(t0) {
		t.Errorf("position %d %v", n, at)
	}
	p := make([]float32, 4)
	if n, err := q.read(p); n != 4 || err != nil || p[0] != 1 || p[3] != 2 {
		t.Fatalf("read %d %v %v", n, err, p)
	}
	// Overflow drops the oldest frames.
	q.write([]float32{1, 1, 2, 2, 3, 3}, t0)
	q.write([]float32{4, 4, 5, 5, 6, 6}, t0)
	if q.buffered() != 4 || q.dropped != 2 {
		t.Fatalf("buffered %d dropped %d", q.buffered(), q.dropped)
	}
	p = make([]float32, 8)
	if _, err := q.read(p); err != nil || p[0] != 3 || p[7] != 6 {
		t.Fatalf("after overflow %v %v", p, err)
	}
	// One write larger than the ring keeps its tail.
	q.write([]float32{1, 1, 2, 2, 3, 3, 4, 4, 5, 5, 6, 6}, t0)
	if _, err := q.read(p); err != nil || p[0] != 3 || p[7] != 6 {
		t.Fatalf("after big write %v %v", p, err)
	}
	if n, _ := q.position(); n != 2+3+3+6 {
		t.Errorf("total %d", n)
	}
	for _, bad := range [][]float32{nil, make([]float32, 3)} {
		if _, err := q.read(bad); err != ptypes.ErrCaptureFormat {
			t.Errorf("read(len %d) = %v", len(bad), err)
		}
	}
}

func TestCaptureRingBlockingAndClose(t *testing.T) {
	q := newCaptureRing(1, 8)
	// A read larger than the ring completes as the producer writes; the
	// producer writes the next chunk only once the reader drained the
	// ring and waits (nothing is dropped).
	waiting := make(chan struct{}, 8)
	q.waitHook = func() { waiting <- struct{}{} }
	got := make(chan error, 1)
	p := make([]float32, 20)
	go func() {
		_, err := q.read(p)
		got <- err
	}()
	for i := 0; i < 20; i += 4 {
		select {
		case <-waiting:
		case err := <-got:
			t.Fatalf("read returned early: %v", err)
		case <-time.After(10 * time.Second):
			t.Fatal("reader never waited")
		}
		q.write([]float32{float32(i), float32(i + 1), float32(i + 2), float32(i + 3)}, time.Now())
	}
	q.waitHook = nil
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("read did not complete")
	}
	for i := range p {
		if p[i] != float32(i) {
			t.Fatalf("sample %d = %v", i, p[i])
		}
	}
	// Close wakes a blocked reader with the error.
	go func() {
		_, err := q.read(make([]float32, 4))
		got <- err
	}()
	q.close(ptypes.ErrDeviceLost)
	select {
	case err := <-got:
		if err != ptypes.ErrDeviceLost {
			t.Fatalf("blocked read after close: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("close did not wake the reader")
	}
	if q.close(ptypes.ErrCaptureClosed) {
		t.Error("second close won")
	}
	q.write([]float32{1}, time.Now()) // ignored after close
	if _, err := q.read(make([]float32, 1)); err != ptypes.ErrDeviceLost || q.errValue() != ptypes.ErrDeviceLost {
		t.Errorf("read after close: %v", err)
	}
}

func TestCaptureMicBuffers(t *testing.T) {
	cases := []struct{ rate, frames, size, count int }{
		{48000, 480, 480, 6},
		{48000, 48000, 4800, 3},
		{48000, 1, 240, 12},
		{8000, 80, 80, 6},
		{192000, 1920, 1920, 6},
	}
	for _, c := range cases {
		if s, n := micBuffers(c.rate, c.frames); s != c.size || n != c.count {
			t.Errorf("micBuffers(%d, %d) = %d x %d, want %d x %d", c.rate, c.frames, s, n, c.size, c.count)
		}
	}
}
