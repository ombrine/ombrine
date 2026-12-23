package video

import (
	"bytes"
	"errors"
	"image"
	"image/jpeg"
	"testing"
)

// cvFuzzReader hands out bytes of the fuzz input (zeros when exhausted).
type cvFuzzReader struct{ b []byte }

func (r *cvFuzzReader) u8() int {
	if len(r.b) == 0 {
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return int(v)
}

func (r *cvFuzzReader) s8() int { return int(int8(r.u8())) }

func (r *cvFuzzReader) rest() []byte {
	b := r.b
	r.b = nil
	return b
}

// fuzzJPEG returns a small baseline JPEG for the seed corpus.
func fuzzJPEG(f *testing.F, w, h int) []byte {
	var b bytes.Buffer
	if err := jpeg.Encode(&b, gradientRGBA(w, h), &jpeg.Options{Quality: 75}); err != nil {
		f.Fatal(err)
	}
	return b.Bytes()
}

// FuzzConvert derives a raw image (format, size 1..64, strides at, above
// or below the minimum, possibly short planes, rotation; or an arbitrary
// MJPEG payload) from the input and checks: ConvertToI420 never panics
// and, on success, yields a frame passing CheckI420 for the rotated size;
// I420ToNV12 / NV12ToI420 round-trip that frame exactly; ScaleI420 to a
// fuzz-chosen size, crop and quality (from the converted frame or from a
// broken one) never panics and yields a valid frame.
//
// Input layout: kind, w-1, h-1, rotation, ctl, dst w-1, dst h-1, crop x0,
// y0, x1, y1 (signed), quality, then per plane (stride delta, cut) and a
// fill seed; for MJPEG everything after the quality byte is the payload.
func FuzzConvert(f *testing.F) {
	hdr := func(kind, w, h, rot, ctl, dw, dh int, crop [4]int8, q int) []byte {
		return []byte{byte(kind), byte(w - 1), byte(h - 1), byte(rot), byte(ctl), byte(dw - 1), byte(dh - 1),
			byte(crop[0]), byte(crop[1]), byte(crop[2]), byte(crop[3]), byte(q)}
	}
	f.Add(append(hdr(int(PixYUY2), 16, 8, 0, 0, 8, 4, [4]int8{}, 2), 2, 0, 0, 0, 7))
	f.Add(append(hdr(int(PixNV12), 17, 9, 1, 0, 5, 33, [4]int8{1, 1, 9, 9}, 1), 3, 0, 4, 0, 9))
	f.Add(append(hdr(int(PixI420), 3, 5, 2, 1, 64, 64, [4]int8{}, 0), 2, 1, 2, 0, 2, 0, 1))
	f.Add(append(hdr(int(PixBGRA), 33, 2, 3, 0, 11, 1, [4]int8{-3, 0, 100, 1}, 2), 4, 0, 5))
	f.Add(append(hdr(int(PixRGB24), 1, 1, 0, 0, 1, 1, [4]int8{}, 1), 2, 3, 0))
	f.Add(append(hdr(int(PixUYVY), 7, 64, 1, 0, 3, 7, [4]int8{}, 0), 0, 5, 0))
	f.Add(append(hdr(int(PixNV21), 64, 64, 3, 0, 32, 32, [4]int8{}, 2), 2, 0, 2, 9, 0))
	f.Add(append(hdr(int(PixRGBA), 49, 50, 5, 0, 7, 9, [4]int8{}, 1), 2, 0, 3)) // rotation 450
	jp := fuzzJPEG(f, 16, 16)
	f.Add(append(hdr(int(PixMJPEG), 16, 16, 1, 0, 8, 8, [4]int8{}, 2), jp...))
	f.Add(append(hdr(int(PixMJPEG), 16, 16, 0, 0, 8, 8, [4]int8{}, 2), stripDHT(jp)...))
	f.Add(append(hdr(int(PixMJPEG), 9, 7, 0, 0, 3, 3, [4]int8{}, 1), fuzzJPEG(f, 9, 7)...))
	f.Add(append(hdr(int(PixMJPEG), 33, 17, 3, 0, 16, 9, [4]int8{1, 2, 30, 15}, 2), stripDHT(fuzzJPEG(f, 33, 17))...))
	f.Fuzz(func(t *testing.T, data []byte) {
		r := &cvFuzzReader{b: data}
		kind := PixelFormat(r.u8() % 10) // 9: unknown format
		w, h := r.u8()%64+1, r.u8()%64+1
		rot := r.u8() % 6 * 90 // 360 and 450 are normalized
		ctl := r.u8()
		if ctl&1 != 0 {
			rot = 45
		}
		dw, dh := r.u8()%64+1, r.u8()%64+1
		crop := image.Rect(r.s8(), r.s8(), r.s8(), r.s8())
		q := ScaleQuality(r.u8() % 5) // 3, 4: unknown qualities
		src := &RawImage{Format: kind, Width: w, Height: h, Rotation: rot}
		if ctl&2 != 0 {
			src.Width = -w
		}
		if kind == PixMJPEG {
			src.Planes[0] = r.rest()
		} else {
			rb, rows, n := planeGeom(kind, w, h)
			for i := 0; i < n; i++ {
				st := rb[i] + r.u8()%8 - 2
				cut := r.u8()
				ln := (rows[i]-1)*st + rb[i]
				if cut&0x80 != 0 {
					ln -= cut & 15
				}
				src.Strides[i] = st
				if ln > 0 {
					src.Planes[i] = make([]byte, ln)
				}
			}
			seed := byte(r.u8())
			for i := 0; i < n; i++ {
				for k := range src.Planes[i] {
					src.Planes[i][k] = byte(k*7) ^ seed ^ byte(k>>5)
				}
			}
		}
		var dst Frame
		err := ConvertToI420(&dst, src)
		if err != nil {
			if !errors.Is(err, ErrCorrupt) && !errors.Is(err, ErrUnsupported) {
				t.Fatalf("unexpected error kind: %v", err)
			}
			if dst.Y != nil {
				t.Fatal("dst modified on error")
			}
		} else {
			ow, oh := w, h
			if rot%180 == 90 { // 450 is normalized to 90
				ow, oh = h, w
			}
			if err := CheckI420(&dst, ow, oh); err != nil {
				t.Fatalf("output invalid: %v", err)
			}
			var nv RawImage
			if err := I420ToNV12(&nv, &dst); err != nil {
				t.Fatalf("I420ToNV12: %v", err)
			}
			var back Frame
			if err := NV12ToI420(&back, nv.Planes[0], nv.Strides[0], nv.Planes[1], nv.Strides[1], ow, oh); err != nil {
				t.Fatalf("NV12ToI420: %v", err)
			}
			for p := 0; p < 3; p++ {
				a, _, _ := planeOf(&dst, p)
				b, _, _ := planeOf(&back, p)
				if !bytes.Equal(a, b) {
					t.Fatalf("NV12 round trip differs in plane %d", p)
				}
			}
		}
		// Scale from the converted frame, or from a broken one.
		sf := &dst
		if err != nil {
			sf = &Frame{Width: w, Height: h, BitDepth: int(ctl>>4) & 9, ChromaShiftX: 1, ChromaShiftY: 1,
				YStride: w + int(ctl>>2&3) - 1, UVStride: (w+1)/2 + int(ctl>>4&3) - 1}
			sf.Y = make([]byte, max(w*h-int(ctl&8), 0))
			sf.U = make([]byte, max((w+1)/2*((h+1)/2)-int(ctl&4), 0))
			sf.V = make([]byte, (w+1)/2*((h+1)/2))
			var nv RawImage
			_ = I420ToNV12(&nv, sf)
		}
		sd := &Frame{Width: dw, Height: dh}
		ScaleI420(sd, sf, crop, q)
		if err := CheckI420(sd, dw, dh); err != nil {
			t.Fatalf("scaled frame invalid: %v", err)
		}
	})
}
