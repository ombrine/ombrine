package video

import (
	"errors"
	"image"
	"math"
	"testing"

	"browser/media"
)

// TestSecVideoRGBAOKOverflowNoPanic verifies rgbaOK does not overflow 4*w on
// huge image.RGBA rectangles (which would bypass the buffer size check and
// panic with slice bounds out of range in ToRGBA).
func TestSecVideoRGBAOKOverflowNoPanic(t *testing.T) {
	// (math.MaxInt/4) + 1 overflows 4*w into a negative int!
	hugeW := (math.MaxInt / 4) + 1
	dst := &image.RGBA{
		Rect:   image.Rect(0, 0, hugeW, 1),
		Stride: 4,
		Pix:    make([]byte, 16),
	}
	if rgbaOK(dst) {
		t.Fatalf("rgbaOK returned true for overflowing width %d with 16-byte Pix", hugeW)
	}
}

// TestSecVideoCheckI420MaxPixels verifies CheckI420 enforces
// media.MaxVideoPixels rather than only checking MaxVideoWidth and
// MaxVideoHeight individually.
func TestSecVideoCheckI420MaxPixels(t *testing.T) {
	// 8192x8192 = 67,108,864 > MaxVideoPixels (33,554,432), even though each
	// dimension equals MaxVideoWidth/MaxVideoHeight (8192).
	w, h := media.MaxVideoWidth, media.MaxVideoHeight
	if int64(w)*int64(h) <= media.MaxVideoPixels {
		t.Skip("MaxVideoWidth*MaxVideoHeight <= MaxVideoPixels")
	}
	// Use zero-stride or fake slice? planeFits requires len >= (h-1)*stride+w,
	// so allocate just enough? No, 8192*8192 is 64 MiB + 32 MiB = 96 MiB — wait:
	// we can test a smaller pixel count? No, MaxVideoPixels is 33.5M so 6000x6000
	// is 36M (36 MB Y + 9 MB U + 9 MB V = 54 MB).
	w, h = 6000, 6000
	f := &Frame{
		Width: w, Height: h,
		ChromaShiftX: 1, ChromaShiftY: 1, BitDepth: 8,
		Y: make([]byte, w*h), YStride: w,
		U: make([]byte, (w/2)*(h/2)), V: make([]byte, (w/2)*(h/2)), UVStride: w / 2,
	}
	if err := CheckI420(f, w, h); err == nil {
		t.Fatalf("CheckI420 accepted %dx%d (%d px > MaxVideoPixels=%d)", w, h, w*h, media.MaxVideoPixels)
	}
}

// TestSecVideoFrameChromaSizeNegativeShiftNoPanic verifies Frame.ChromaSize
// does not panic on negative ChromaShiftX/Y.
func TestSecVideoFrameChromaSizeNegativeShiftNoPanic(t *testing.T) {
	f := &Frame{Width: 16, Height: 16, ChromaShiftX: -1, ChromaShiftY: -1}
	w, h := f.ChromaSize()
	if w <= 0 || h <= 0 {
		t.Fatalf("unexpected ChromaSize(%d, %d)", w, h)
	}
}

// TestSecVideoConvertMJPEGMaxSampleSize verifies convertMJPEG rejects payloads
// exceeding media.MaxSampleSize with ErrTooLarge before calling withDefaultDHT.
func TestSecVideoConvertMJPEGMaxSampleSize(t *testing.T) {
	big := make([]byte, media.MaxSampleSize+1)
	big[0], big[1] = 0xff, 0xd8
	src := &RawImage{
		Format: PixMJPEG,
		Width:  16,
		Height: 16,
		Planes: [3][]byte{big},
	}
	var dst Frame
	err := ConvertToI420(&dst, src)
	if !errors.Is(err, ErrTooLarge) && !errors.Is(err, media.ErrTooLarge) {
		t.Fatalf("Convert(MJPEG > MaxSampleSize): err=%v, want ErrTooLarge", err)
	}
}
