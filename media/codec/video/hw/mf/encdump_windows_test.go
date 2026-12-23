//go:build windows

package mf

import (
	"os"
	"testing"
	"time"

	"browser/media/codec/video"
	"browser/media/codec/video/h264syntax"
	"browser/media/codec/video/hw"
)

// TestEncoderDump writes the raw MF encoder output to $BROWSERGO_MF_DUMP.
func TestEncoderDump(t *testing.T) {
	out := os.Getenv("BROWSERGO_MF_DUMP")
	if out == "" {
		t.Skip("BROWSERGO_MF_DUMP not set")
	}
	e, err := newEncoder(hw.Capability{})
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	w, h := 320, 240
	maxNAL := 0
	if os.Getenv("BROWSERGO_MF_MAXNAL") != "" {
		maxNAL = 1200
	}
	if err := e.Configure(video.EncoderConfig{Width: w, Height: h, FPS: 30, StartBitrate: 1_000_000, TemporalLayers: 1, MaxNALSize: maxNAL}); err != nil {
		t.Fatal(err)
	}
	t.Logf("sequence header: %x; ICodecAPI %v; failed settings %v", e.seqHdr, e.api != 0, e.apiErrs)
	var all []byte
	for i := 0; i < 60; i++ {
		f := &video.Frame{Width: w, Height: h, BitDepth: 8, ChromaShiftX: 1, ChromaShiftY: 1,
			Y: make([]byte, w*h), U: make([]byte, w*h/4), V: make([]byte, w*h/4), YStride: w, UVStride: w / 2,
			PTS: time.Duration(i) * 33 * time.Millisecond}
		for j := range f.Y {
			f.Y[j] = byte(j + i*3)
		}
		if i == 30 {
			e.SetRates(300_000, 30)
		}
		for j := range f.Y {
			if (j*7+i*13)%97 == 0 {
				f.Y[j] ^= 0x5a // noise: large frames for the slice size check
			}
		}
		ef, err := e.Encode(f, i == 45)
		if err != nil {
			t.Fatalf("%d: %v", i, err)
		}
		if ef != nil {
			nals, _ := h264syntax.SplitAnnexB(nil, ef.Data, h264syntax.Limits{})
			maxN := 0
			for _, n := range nals {
				maxN = max(maxN, len(n))
			}
			t.Logf("frame %d (pts %v): %d bytes key=%v nals=%d max NAL %d", i, ef.PTS, len(ef.Data), ef.Key, len(nals), maxN)
			all = append(all, ef.Data...)
		}
	}
	t.Logf("failed settings after encoding: %v", e.apiErrs)
	os.WriteFile(out, all, 0o644)
}
