package v4l2

import (
	"encoding/binary"
	"testing"
)

// Values from compiling a probe against include/uapi/linux/videodev2.h
// with clang for each target (sizeof, offsetof, the VIDIOC_* macros).
func TestLayoutABI(t *testing.T) {
	type abi struct {
		formatSize, formatFmt, bufSize, ts, seq, mem, m, length       int
		querycap, enumFmt, gFmt, sFmt, reqbufs, querybuf, qbuf, dqbuf uintptr
		streamon, streamoff, gParm, sParm, frameSizes, frameIntervals uintptr
	}
	b64 := abi{208, 8, 88, 24, 56, 60, 64, 72,
		0x80685600, 0xc0405602, 0xc0d05604, 0xc0d05605, 0xc0145608, 0xc0585609, 0xc058560f, 0xc0585611,
		0x40045612, 0x40045613, 0xc0cc5615, 0xc0cc5616, 0xc02c564a, 0xc034564b}
	b32 := abi{204, 4, 68, 20, 44, 48, 52, 56,
		0x80685600, 0xc0405602, 0xc0cc5604, 0xc0cc5605, 0xc0145608, 0xc0445609, 0xc044560f, 0xc0445611,
		0x40045612, 0x40045613, 0xc0cc5615, 0xc0cc5616, 0xc02c564a, 0xc034564b}
	// powerpc encoding: _IOC_READ=2, _IOC_WRITE=4 at bit 29.
	ppc := b64
	ppc.querycap, ppc.streamon, ppc.streamoff = 0x40685600, 0x80045612, 0x80045613
	for arch, want := range map[string]abi{"amd64": b64, "arm64": b64, "riscv64": b64, "386": b32, "arm": b32, "ppc64le": ppc} {
		l := layoutFor(arch)
		if l == nil {
			t.Fatalf("%s: no layout", arch)
		}
		r := l.req
		got := abi{l.formatSize, l.formatFmt, l.bufSize, l.bufTimestamp, l.bufSequence, l.bufMemory, l.bufM, l.bufLength,
			r.querycap, r.enumFmt, r.gFmt, r.sFmt, r.reqbufs, r.querybuf, r.qbuf, r.dqbuf,
			r.streamon, r.streamoff, r.gParm, r.sParm, r.enumFrameSizes, r.enumFrameIntervals}
		if got != want {
			t.Errorf("%s:\n got %#v\nwant %#v", arch, got, want)
		}
	}
	if layoutFor("wasm") != nil {
		t.Error("wasm has a layout")
	}
}

func TestStructOffsets(t *testing.T) {
	l := layoutFor("amd64")
	b := l.encodeBuffer(buffer{Index: 1, Type: 2, BytesUsed: 3, Flags: 4, Field: 5, Sec: 6, Usec: 7, Sequence: 8, Memory: 9, Offset: 10, Length: 11})
	le := binary.LittleEndian
	for off, v := range map[int]uint64{0: 1, 4: 2, 8: 3, 12: 4, 16: 5, 56: 8, 60: 9, 64: 10, 72: 11} {
		if got := le.Uint32(b[off:]); uint64(got) != v {
			t.Errorf("amd64 buffer @%d = %d, want %d", off, got, v)
		}
	}
	if le.Uint64(b[24:]) != 6 || le.Uint64(b[32:]) != 7 {
		t.Error("amd64 timestamp")
	}
	l32 := layoutFor("386")
	b = l32.encodeBuffer(buffer{Sec: 6, Usec: 7, Sequence: 8, Memory: 9, Offset: 10, Length: 11})
	for off, v := range map[int]uint32{20: 6, 24: 7, 44: 8, 48: 9, 52: 10, 56: 11} {
		if got := le.Uint32(b[off:]); got != v {
			t.Errorf("386 buffer @%d = %d, want %d", off, got, v)
		}
	}
	// Round trips on a big-endian 64-bit layout.
	be := layoutFor("s390x")
	in := buffer{Index: 3, BytesUsed: 1 << 20, Flags: bufFlagTimestampMono, Sec: -1, Usec: 999999, Offset: 0x123000, Length: 614400}
	if out := be.decodeBuffer(be.encodeBuffer(in)); out != in {
		t.Errorf("s390x buffer %+v", out)
	}
	if binary.BigEndian.Uint32(be.encodeBuffer(in)[64:]) != 0x123000 {
		t.Error("s390x m.offset")
	}
	f := l.encodeFormat(1, pixFormat{Width: 640, Height: 480, PixelFormat: fccYUYV, BytesPerLine: 1280, SizeImage: 614400})
	if le.Uint32(f[8:]) != 640 || le.Uint32(f[16:]) != fccYUYV || le.Uint32(f[24:]) != 1280 || le.Uint32(f[28:]) != 614400 {
		t.Error("amd64 v4l2_format offsets")
	}
	f = l32.encodeFormat(1, pixFormat{Width: 640})
	if le.Uint32(f[4:]) != 640 {
		t.Error("386 v4l2_format offsets")
	}
	c := capability{Driver: "uvcvideo", Card: "HD Pro Webcam C920", BusInfo: "usb-0000:00:14.0-2", Caps: 0x84a00001, DevCaps: 0x04200001}
	if got := l.decodeCapability(l.encodeCapability(c)); got != c {
		t.Errorf("capability %+v", got)
	}
	cb := l.encodeCapability(c)
	if le.Uint32(cb[84:]) != c.Caps || le.Uint32(cb[88:]) != c.DevCaps || string(cb[16:34]) != c.Card {
		t.Error("capability offsets")
	}
	if !c.usable() {
		t.Error("C920 caps not usable")
	}
	if (capability{Caps: capDeviceCaps | capVideoCapture | capStreaming, DevCaps: capMetaCapture | capStreaming}).usable() {
		t.Error("metadata node usable")
	}
	fs := frmSize{Index: 2, PixelFormat: fccMJPEG, Type: frmsizeStepwise, MinW: 1, MaxW: 2, StepW: 3, MinH: 4, MaxH: 5, StepH: 6}
	if got := l.decodeFrmSize(l.encodeFrmSize(fs)); got != fs {
		t.Errorf("frmsize %+v", got)
	}
	if le.Uint32(l.encodeFrmSize(fs)[32:]) != 6 {
		t.Error("frmsize step_height offset")
	}
	fi := frmIval{Index: 1, PixelFormat: fccYUYV, Width: 640, Height: 480, Type: frmivalStepwise, MinNum: 1, MinDen: 30, MaxNum: 1, MaxDen: 5}
	if got := l.decodeFrmIval(l.encodeFrmIval(fi)); got != fi {
		t.Errorf("frmival %+v", got)
	}
	sp := streamParm{Type: 1, Capability: capTimePerFrame, Num: 1, Den: 30}
	if got := l.decodeStreamParm(l.encodeStreamParm(sp)); got != sp || le.Uint32(l.encodeStreamParm(sp)[16:]) != 30 {
		t.Errorf("streamparm %+v", got)
	}
	d := fmtdesc{Index: 1, Type: 1, Flags: 1, Description: "Motion-JPEG", PixelFormat: fccMJPEG}
	if got := l.decodeFmtdesc(l.encodeFmtdesc(d)); got != d || le.Uint32(l.encodeFmtdesc(d)[44:]) != fccMJPEG {
		t.Errorf("fmtdesc %+v", got)
	}
	if fourcc("YUYV") != 0x56595559 || fourcc("MJPG") != 0x47504a4d {
		t.Error("fourcc")
	}
}

func TestFPS(t *testing.T) {
	for _, c := range []struct {
		num, den uint32
		want     float64
	}{{1, 30, 30}, {1001, 30000, 29.97}, {0, 30, 0}, {1, 0, 0}, {1, 1000000, 0}, {333333, 10000000, 30}} {
		if got := fpsOf(c.num, c.den); got != c.want {
			t.Errorf("fpsOf(%d,%d) = %v, want %v", c.num, c.den, got, c.want)
		}
	}
}
