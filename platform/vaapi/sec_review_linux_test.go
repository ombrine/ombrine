//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"testing"
	"unsafe"

	"browser/media/codec/video"
)

// TestMapSurfaceInvalidImageNotCached verifies that if the driver returns an
// invalid NV12 vaImage, mapSurfaceX destroys it and does not set s.hasImg=true
// (which would skip validation on the next call).
func TestMapSurfaceInvalidImageNotCached(t *testing.T) {
	destroyed := 0
	l := &lib{
		deriveImage: func(dpy uintptr, surface uint32, img unsafe.Pointer) int32 {
			return -1 // force createImage path
		},
		createImage: func(dpy uintptr, format unsafe.Pointer, w, h int32, img unsafe.Pointer) int32 {
			vi := (*vaImage)(img)
			vi.ImageID = 77
			vi.Buf = 88
			vi.Width = uint16(w)
			vi.Height = uint16(h)
			vi.NumPlanes = 2
			vi.DataSize = 10 // invalidly small!
			vi.Pitches[0] = uint32(w)
			vi.Pitches[1] = uint32(w)
			vi.Offsets[0] = 0
			vi.Offsets[1] = uint32(w * h)
			return statusSuccess
		},
		destroyImage: func(dpy uintptr, id uint32) int32 {
			destroyed++
			return statusSuccess
		},
		getImage: func(dpy uintptr, surface uint32, x, y int32, w, h uint32, image uint32) int32 {
			return statusSuccess
		},
		mapBuffer: func(dpy uintptr, id uint32, p *unsafe.Pointer) int32 {
			var b [16]byte
			*p = unsafe.Pointer(&b[0])
			return statusSuccess
		},
	}
	s := &session{
		l:           l,
		surfW:       64,
		surfH:       64,
		nv12:        vaImageFormat{Fourcc: fourccNV12},
		haveNV12Fmt: true,
		deriveOK:    -1,
	}
	if _, err := s.mapSurfaceX(1, 64, 64, true); err == nil {
		t.Fatal("first mapSurfaceX succeeded on invalid NV12 image")
	}
	if s.hasImg {
		t.Fatal("s.hasImg remained true after invalid NV12 image")
	}
	if destroyed == 0 {
		t.Fatal("invalid image was not destroyed")
	}
	// A second call must also fail instead of mapping the cached invalid image.
	if _, err := s.mapSurfaceX(1, 64, 64, true); err == nil {
		t.Fatal("second mapSurfaceX mapped cached invalid NV12 image")
	}
}

// TestWriteFrameFallbackNoOOB verifies that writeFrameX's visible-size
// fallback does not write past the validated (w, h) dimensions when the
// driver reports larger img.Width/Height than DataSize supports.
func TestWriteFrameFallbackNoOOB(t *testing.T) {
	// Buffer only large enough for 16x16 NV12 (16*16 + 16*8 = 384 bytes),
	// NOT for 32x32 (1536 bytes).
	buf := make([]byte, 384)
	mapCalls := 0
	l := &lib{
		deriveImage: func(dpy uintptr, surface uint32, img unsafe.Pointer) int32 {
			vi := (*vaImage)(img)
			vi.ImageID = 11
			vi.Buf = 12
			vi.Format.Fourcc = fourccNV12
			vi.Width = 32
			vi.Height = 32
			vi.NumPlanes = 2
			vi.Pitches[0] = 16
			vi.Pitches[1] = 16
			vi.Offsets[0] = 0
			vi.Offsets[1] = 256
			if mapCalls == 0 {
				// First call passes validNV12(32,32) then fails mapBuffer, keeping deriveOK=1.
				vi.Pitches[0] = 32
				vi.Pitches[1] = 32
				vi.Offsets[1] = 1024
				vi.DataSize = 1536
			} else {
				// Fallback call validates for 16x16 only, yet reports Width=32, Height=32.
				vi.DataSize = uint32(len(buf))
			}
			return statusSuccess
		},
		destroyImage: func(dpy uintptr, id uint32) int32 { return statusSuccess },
		createImage:  func(dpy uintptr, format unsafe.Pointer, w, h int32, img unsafe.Pointer) int32 { return -1 },
		errorStr:     func(status int32) string { return "err" },
		mapBuffer: func(dpy uintptr, id uint32, p *unsafe.Pointer) int32 {
			mapCalls++
			if mapCalls == 1 {
				*p = nil
				return statusSuccess // causes mapSurfaceX(32,32) to fail and trigger visible-size fallback
			}
			*p = unsafe.Pointer(&buf[0])
			return statusSuccess
		},
		unmapBuffer: func(dpy uintptr, id uint32) int32 { return statusSuccess },
	}
	s := &session{
		l:           l,
		surfW:       32,
		surfH:       32,
		haveNV12Fmt: true,
	}
	f := video.NewI420(16, 16)
	// Before fix: fallback mapSurfaceX(16,16) validates only 16x16, then
	// writeFrameX computes pw=min(32,32)=32, ph=32 and panics OOB in i420ToNV12Padded!
	if err := s.writeFrameX(1, f); err != nil {
		t.Fatalf("writeFrameX failed: %v", err)
	}
}
