//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"bytes"
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/hw"
)

// testPattern draws a moving gradient with a moving box (frame n).
func testPattern(f *video.Frame, n int) {
	w, h := f.Width, f.Height
	for y := 0; y < h; y++ {
		row := f.Y[y*f.YStride : y*f.YStride+w]
		for x := range row {
			v := (x + y + 3*n) & 0xff
			if x/16%2 == y/16%2 {
				v = v/2 + 64
			}
			if x >= 40+4*n%(w-80) && x < 80+4*n%(w-80) && y >= h/3 && y < h/3+40 {
				v = 235
			}
			row[x] = byte(v)
		}
	}
	cw, ch := (w+1)/2, (h+1)/2
	for y := 0; y < ch; y++ {
		for x := 0; x < cw; x++ {
			f.U[y*f.UVStride+x] = byte(128 + (x-cw/2)/4)
			f.V[y*f.UVStride+x] = byte(128 + (y-ch/2)/4 + n%16)
		}
	}
}

// nalTypes lists the NAL unit types of an Annex B stream.
func nalTypes(b []byte) []int {
	var t []int
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
			t = append(t, int(b[i+3]&0x1f))
			i += 3
		}
	}
	return t
}

func TestH264EncodeVAAPI(t *testing.T) {
	if !H264EncodeAvailable() {
		t.Skip("no VA-API H.264 encoder")
	}
	e, err := NewH264Encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	const w, h, n = 640, 360, 90
	if err := e.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30, StartBitrate: 800_000}); err != nil {
		t.Fatal(err)
	}
	f := newI420(w, h)
	var stream bytes.Buffer
	total := 0
	var maxDur time.Duration
	for i := 0; i < n; i++ {
		testPattern(f, i)
		f.PTS = time.Duration(i) * time.Second / 30
		t0 := time.Now()
		out, err := e.Encode(f, i == 45)
		d := time.Since(t0)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if d > maxDur {
			maxDur = d
		}
		types := nalTypes(out.Data)
		if i == 0 || i == 45 {
			if !out.Key || !contains(types, 7) || !contains(types, 8) || !contains(types, 5) {
				t.Fatalf("frame %d: key=%v NAL types %v, want SPS, PPS, IDR (%d bytes: % x)", i, out.Key, types, len(out.Data), out.Data[:min(64, len(out.Data))])
			}
		} else if out.Key || contains(types, 5) {
			t.Fatalf("frame %d: unexpected key frame (types %v)", i, types)
		}
		total += len(out.Data)
		stream.Write(out.Data)
	}
	kbps := float64(total*8) / (float64(n) / 30) / 1000
	t.Logf("%d frames %dx%d: %d bytes, %.0f kb/s (target 800), max encode %v", n, w, h, total, kbps, maxDur)
	if kbps > 800*1.5 || kbps < 800*0.3 {
		t.Errorf("bitrate %.0f kb/s far from the 800 kb/s target", kbps)
	}
	if p := os.Getenv("BROWSERGO_VAAPI_DUMP"); p != "" {
		os.WriteFile(p, stream.Bytes(), 0o644)
	}
}

func TestH264EncodeTemporalLayers(t *testing.T) {
	if !H264EncodeAvailable() {
		t.Skip("no VA-API H.264 encoder")
	}
	e, err := NewH264Encoder()
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	if err := e.Configure(video.EncoderConfig{Width: 320, Height: 180, FPS: 30, StartBitrate: 300_000, TemporalLayers: 3}); err != nil {
		t.Fatal(err)
	}
	f := newI420(320, 180)
	var base bytes.Buffer
	for i := 0; i < 30; i++ {
		testPattern(f, i)
		out, err := e.Encode(f, false)
		if err != nil {
			t.Fatal(err)
		}
		wantTID := 0
		if i > 0 && i%2 == 1 {
			wantTID = 1
		}
		if out.TemporalID != wantTID || out.Droppable != (wantTID == 1) {
			t.Fatalf("frame %d: tid %d droppable %v", i, out.TemporalID, out.Droppable)
		}
		if out.TemporalID == 0 {
			base.Write(out.Data)
		}
	}
	if p := os.Getenv("BROWSERGO_VAAPI_DUMP_TL0"); p != "" {
		os.WriteFile(p, base.Bytes(), 0o644)
	}
}

func contains(s []int, v int) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// TestH264EncodeThroughRegistry drives the encoder through the hw
// wrapper, which validates the output with seat 10's H.264 parser.
func TestH264EncodeThroughRegistry(t *testing.T) {
	if !H264EncodeAvailable() {
		t.Skip("no VA-API H.264 encoder")
	}
	e := hw.NewEncoder(media.CodecH264)
	defer e.Close()
	if err := e.Configure(video.EncoderConfig{Width: 640, Height: 360, FPS: 30, StartBitrate: 600_000,
		Fmtp: map[string]string{"profile-level-id": "42e01f", "packetization-mode": "1"}}); err != nil {
		t.Fatal(err)
	}
	f := newI420(640, 360)
	for i := 0; i < 20; i++ {
		testPattern(f, i)
		out, err := e.Encode(f, i == 10)
		if err != nil {
			t.Fatalf("frame %d: %v", i, err)
		}
		if out.Key != (i == 0 || i == 10) {
			t.Fatalf("frame %d: key=%v", i, out.Key)
		}
	}
	t.Log(hw.Describe())
}
