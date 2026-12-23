package h264

import (
	"bytes"
	"os"
	"testing"
)

func testPicture(w, h, seed int) (y, u, v []byte) {
	cw, ch := (w+1)/2, (h+1)/2
	y, u, v = make([]byte, w*h), make([]byte, cw*ch), make([]byte, cw*ch)
	for i := range y {
		y[i] = byte(i*7 + seed)
		if i%97 == 0 {
			y[i] = 0 // exercise emulation prevention
		}
	}
	for i := range u {
		u[i] = byte(i*3 + seed)
		v[i] = byte(255 - i - seed)
	}
	return
}

func TestPCMRoundTrip(t *testing.T) {
	for _, sz := range [][2]int{{16, 16}, {100, 60}, {34, 18}, {320, 240}} {
		w, h := sz[0], sz[1]
		p := &PCMWriter{W: w, H: h}
		val := NewValidator(Limits{})
		for n := 0; n < 3; n++ {
			y, u, v := testPicture(w, h, n)
			au := p.AppendAccessUnit(nil, y, u, v, w, (w+1)/2, n == 0)
			a, err := val.Parse(au, AnnexB)
			if err != nil {
				t.Fatalf("%dx%d frame %d: %v", w, h, n, err)
			}
			if gw, gh := a.SPS.Size(); gw != w || gh != h {
				t.Fatalf("size %dx%d, want %dx%d", gw, gh, w, h)
			}
			cw, ch := (w+1)/2, (h+1)/2
			y2, u2, v2 := make([]byte, w*h), make([]byte, cw*ch), make([]byte, cw*ch)
			if !DecodePCM(a, y2, u2, v2, w, cw) {
				t.Fatalf("%dx%d frame %d: DecodePCM failed", w, h, n)
			}
			if !bytes.Equal(y, y2) || !bytes.Equal(u, u2) || !bytes.Equal(v, v2) {
				t.Fatalf("%dx%d frame %d: planes differ", w, h, n)
			}
		}
	}
}

// TestPCMWriteFile writes a PCM stream and its raw I420 frames for an
// external decoder check (BROWSERGO_H264_PCM_OUT=prefix): a reference
// decoder must reproduce prefix.yuv exactly from prefix.h264.
func TestPCMWriteFile(t *testing.T) {
	out := os.Getenv("BROWSERGO_H264_PCM_OUT")
	if out == "" {
		t.Skip("BROWSERGO_H264_PCM_OUT not set")
	}
	w, h := 100, 60
	p := &PCMWriter{W: w, H: h}
	var stream, raw []byte
	for n := 0; n < 5; n++ {
		y, u, v := testPicture(w, h, n)
		stream = p.AppendAccessUnit(stream, y, u, v, w, w/2, n%3 == 0)
		raw = append(append(append(raw, y...), u...), v...)
	}
	if err := os.WriteFile(out+".h264", stream, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(out+".yuv", raw, 0o644); err != nil {
		t.Fatal(err)
	}
}
