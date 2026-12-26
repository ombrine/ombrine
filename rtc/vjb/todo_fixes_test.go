package vjb

import (
	"encoding/base64"
	"testing"
	"time"

	"browser/media"
	"browser/rtc/rtp"
)

// TestH264IDRWithoutSPSPPSRequestsKeyFrame verifies that an H.264 IDR frame
// arriving before any SPS and PPS have been seen is not handed to the decoder
// and triggers a key frame request, while an IDR with SPS+PPS (or after
// SPS+PPS were seen, or with sprop-parameter-sets in fmtp) is delivered.
func TestH264IDRWithoutSPSPPSRequestsKeyFrame(t *testing.T) {
	// Minimal valid H.264 NAL units: SPS (type 7), PPS (type 8), IDR (type 5).
	sps := []byte{0x67, 0x42, 0xe0, 0x1f, 0xda, 0x01, 0x40, 0x16, 0xec, 0x04, 0x40, 0x00, 0x00, 0x03, 0x00, 0x40, 0x00, 0x00, 0x0c, 0xa3, 0xc6, 0x0c, 0x65, 0x80}
	pps := []byte{0x68, 0xce, 0x3c, 0x80}
	idr := []byte{0x65, 0x88, 0x84, 0x21, 0xa0}

	t.Run("missing-sps-pps", func(t *testing.T) {
		s := New(Config{Codec: media.CodecH264})
		now := time.Unix(1000, 0)
		// Send IDR alone without SPS or PPS.
		h := rtp.Header{PayloadType: 102, SequenceNumber: 1, Timestamp: 9000, Marker: true}
		s.Insert(now, &h, idr, false)
		if f, _ := s.NextFrame(now.Add(time.Second)); f != nil {
			t.Fatalf("IDR without SPS/PPS was delivered (key=%v)", f.Sample.Key)
		}
		fb, _ := s.Poll(now)
		if !fb.KeyFrameRequest {
			t.Fatalf("expected KeyFrameRequest after IDR without SPS/PPS, got %+v", fb)
		}

		// Now send SPS, PPS, and IDR in the same access unit (same timestamp).
		now = now.Add(33 * time.Millisecond)
		hSPS := rtp.Header{PayloadType: 102, SequenceNumber: 2, Timestamp: 12000, Marker: false}
		hPPS := rtp.Header{PayloadType: 102, SequenceNumber: 3, Timestamp: 12000, Marker: false}
		hIDR := rtp.Header{PayloadType: 102, SequenceNumber: 4, Timestamp: 12000, Marker: true}
		s.Insert(now, &hSPS, sps, false)
		s.Insert(now, &hPPS, pps, false)
		s.Insert(now, &hIDR, idr, false)
		f, _ := s.NextFrame(now.Add(time.Second))
		if f == nil || !f.Sample.Key {
			t.Fatalf("IDR with SPS+PPS not delivered as key frame: %+v", f)
		}

		// A later IDR after SPS+PPS were delivered is decodable even without inline SPS/PPS.
		now = now.Add(33 * time.Millisecond)
		hIDR2 := rtp.Header{PayloadType: 102, SequenceNumber: 5, Timestamp: 15000, Marker: true}
		s.Insert(now, &hIDR2, idr, false)
		f2, _ := s.NextFrame(now.Add(time.Second))
		if f2 == nil || !f2.Sample.Key {
			t.Fatalf("subsequent IDR after SPS+PPS were seen not delivered: %+v", f2)
		}
	})

	t.Run("sprop-parameter-sets", func(t *testing.T) {
		sprop := base64.StdEncoding.EncodeToString(sps) + "," + base64.StdEncoding.EncodeToString(pps)
		s := New(Config{
			Codec: media.CodecH264,
			Fmtp:  map[string]string{"sprop-parameter-sets": sprop},
		})
		now := time.Unix(1000, 0)
		h := rtp.Header{PayloadType: 102, SequenceNumber: 1, Timestamp: 9000, Marker: true}
		s.Insert(now, &h, idr, false)
		f, _ := s.NextFrame(now.Add(time.Second))
		if f == nil || !f.Sample.Key {
			t.Fatalf("IDR with sprop-parameter-sets should be delivered immediately: %+v", f)
		}
	})
}

// vp8Packet builds a single-packet VP8 RTP payload with descriptor flags.
func vp8Packet(key bool, pid int, pidBits int, tl0 int, tid int, layerSync, nonRef bool) []byte {
	var b []byte
	b0 := byte(0x90) // X=1, S=1
	if nonRef {
		b0 |= 0x20 // N=1
	}
	b = append(b, b0)
	x := byte(0x80) // I=1
	if tl0 >= 0 {
		x |= 0x40 | 0x20 // L=1, T=1
	}
	b = append(b, x)
	if pidBits == 7 {
		b = append(b, byte(pid&0x7f))
	} else {
		b = append(b, 0x80|byte((pid>>8)&0x7f), byte(pid&0xff))
	}
	if tl0 >= 0 {
		b = append(b, byte(tl0))
		tk := byte((tid & 3) << 6)
		if layerSync {
			tk |= 0x20 // Y=1
		}
		b = append(b, tk)
	}
	// Minimal VP8 frame tag: bit 0 is 0 for key frame, 1 for inter frame.
	if key {
		b = append(b, 0x00, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x01, 0xf0, 0x00)
	} else {
		b = append(b, 0x01, 0x00, 0x00, 0x00)
	}
	return b
}

// TestVP8LayerSyncAnd7BitPictureID verifies that VP8 LayerSync (Y=1) makes
// TID>0 frames decodable after a lost higher-layer frame without waiting for
// the next TL0, and that 7-bit picture IDs wrap cleanly at 127 -> 0.
func TestVP8LayerSyncAnd7BitPictureID(t *testing.T) {
	t.Run("layer-sync-after-lost-tid2", func(t *testing.T) {
		s := New(Config{Codec: media.CodecVP8})
		now := time.Unix(1000, 0)
		// Frame 0: key, pid=10, tl0=1, tid=0
		s.Insert(now, &rtp.Header{PayloadType: 96, SequenceNumber: 1, Timestamp: 3000, Marker: true},
			vp8Packet(true, 10, 15, 1, 0, false, false), false)
		f0, _ := s.NextFrame(now.Add(time.Second))
		if f0 == nil || !f0.Sample.Key {
			t.Fatalf("key frame not delivered: %+v", f0)
		}
		// Frame 1: tid=2, pid=11, tl0=1, N=1 -> LOST (not inserted).
		// Frame 2: tid=1, pid=12, tl0=1, Y=1 (LayerSync): depends only on TL0.
		now = now.Add(66 * time.Millisecond)
		s.Insert(now, &rtp.Header{PayloadType: 96, SequenceNumber: 3, Timestamp: 9000, Marker: true},
			vp8Packet(false, 12, 15, 1, 1, true, false), false)
		f2, _ := s.NextFrame(now.Add(time.Second))
		if f2 == nil || f2.PictureID != 12 {
			t.Fatalf("LayerSync TID=1 frame after lost TID=2 not delivered: %+v", f2)
		}
		// Frame 3: tid=2, pid=13, tl0=1, Y=0, N=1: depends on pid=12 (T1) and TL0.
		now = now.Add(33 * time.Millisecond)
		s.Insert(now, &rtp.Header{PayloadType: 96, SequenceNumber: 4, Timestamp: 12000, Marker: true},
			vp8Packet(false, 13, 15, 1, 2, false, true), false)
		f3, _ := s.NextFrame(now.Add(time.Second))
		if f3 == nil || f3.PictureID != 13 {
			t.Fatalf("TID=2 frame following delivered LayerSync TID=1 not delivered: %+v", f3)
		}
	})

	t.Run("7bit-picture-id-wrap", func(t *testing.T) {
		s := New(Config{Codec: media.CodecVP8})
		now := time.Unix(1000, 0)
		pids := []int{125, 126, 127, 0, 1, 2}
		for i, pid := range pids {
			h := rtp.Header{PayloadType: 96, SequenceNumber: uint16(i + 1), Timestamp: uint32((i + 1) * 3000), Marker: true}
			s.Insert(now, &h, vp8Packet(i == 0, pid, 7, -1, 0, false, false), false)
			f, _ := s.NextFrame(now.Add(time.Second))
			if f == nil {
				t.Fatalf("frame %d (7-bit pid=%d) stalled across wrap", i, pid)
			}
			now = now.Add(33 * time.Millisecond)
		}
	})
}

// TestRawFallbackRecoveryAfterPLI verifies that raw fallback mode (no
// depacketizer) does not stall permanently after a lost frame once a PLI
// has been emitted.
func TestRawFallbackRecoveryAfterPLI(t *testing.T) {
	s := New(Config{Codec: "x-unknown"})
	now := time.Unix(1000, 0)
	// Frame 0 (seq 1).
	s.Insert(now, &rtp.Header{SequenceNumber: 1, Timestamp: 3000, Marker: true}, []byte{1, 2, 3}, false)
	if f, _ := s.NextFrame(now.Add(time.Second)); f == nil {
		t.Fatal("initial raw frame not delivered")
	}
	// Frame 1 (seq 2) lost permanently; frame 2 (seq 3) arrives -> gap.
	now = now.Add(66 * time.Millisecond)
	s.Insert(now, &rtp.Header{SequenceNumber: 3, Timestamp: 9000, Marker: true}, []byte{4, 5, 6}, false)
	// Request key frame (simulates NACK expiry or decoder error) and Poll emits PLI.
	s.RequestKeyFrame()
	fb, _ := s.Poll(now)
	if !fb.KeyFrameRequest {
		t.Fatalf("expected PLI: %+v", fb)
	}
	// Frame 3 arrives after the PLI was sent -> raw mode resumes decoding.
	now = now.Add(100 * time.Millisecond)
	s.Insert(now, &rtp.Header{SequenceNumber: 4, Timestamp: 18000, Marker: true}, []byte{7, 8, 9}, false)
	f, _ := s.NextFrame(now.Add(time.Second))
	if f == nil || len(f.Sample.Data) != 3 || f.Sample.Data[0] != 7 {
		t.Fatalf("raw mode stalled after PLI: %+v", f)
	}
}

// vp9FlexPacket builds a single-packet VP9 flexible-mode RTP payload.
func vp9FlexPacket(key bool, pid int, refDiffs ...uint8) []byte {
	// Byte 0: I=1, P=!key, L=0, F=1, B=1, E=1, V=0
	b0 := byte(0x80 | 0x10 | 0x08 | 0x04)
	if !key {
		b0 |= 0x40
	}
	b := []byte{b0, 0x80 | byte((pid>>8)&0x7f), byte(pid & 0xff)}
	if !key {
		for i, d := range refDiffs {
			v := d << 1
			if i+1 < len(refDiffs) {
				v |= 1 // N bit: more P_DIFFs follow
			}
			b = append(b, v)
		}
	}
	b = append(b, 0x82, 0x49, 0x83, 0x42) // dummy VP9 payload bytes
	return b
}

// TestVP9FlexibleModeRefDiffs verifies that VP9 flexible-mode frames use
// P_DIFF references rather than requiring consecutive picture IDs: a frame
// referencing pid-2 decodes even when pid-1 was lost, and a frame whose
// referenced picture ID was lost waits instead of decoding with a broken ref.
func TestVP9FlexibleModeRefDiffs(t *testing.T) {
	s := New(Config{Codec: media.CodecVP9})
	now := time.Unix(1000, 0)

	// Key frame pid=10.
	s.Insert(now, &rtp.Header{PayloadType: 98, SequenceNumber: 1, Timestamp: 3000, Marker: true},
		vp9FlexPacket(true, 10), false)
	f0, _ := s.NextFrame(now.Add(time.Second))
	if f0 == nil || !f0.Sample.Key || f0.PictureID != 10 {
		t.Fatalf("VP9 key frame not delivered: %+v", f0)
	}

	// Frame pid=11 is LOST.
	// Frame pid=12 references pid=10 (P_DIFF=2): must be decodable without pid=11.
	now = now.Add(66 * time.Millisecond)
	s.Insert(now, &rtp.Header{PayloadType: 98, SequenceNumber: 3, Timestamp: 9000, Marker: true},
		vp9FlexPacket(false, 12, 2), false)
	f2, _ := s.NextFrame(now.Add(time.Second))
	if f2 == nil || f2.PictureID != 12 {
		t.Fatalf("VP9 flexible frame referencing pid-2 stalled on lost pid-1: %+v", f2)
	}

	// Frame pid=13 references pid=11 (P_DIFF=2, lost) and pid=12 (P_DIFF=1):
	// must NOT be delivered because pid=11 is missing.
	now = now.Add(33 * time.Millisecond)
	s.Insert(now, &rtp.Header{PayloadType: 98, SequenceNumber: 4, Timestamp: 12000, Marker: true},
		vp9FlexPacket(false, 13, 1, 2), false)
	if f3, _ := s.NextFrame(now.Add(time.Second)); f3 != nil {
		t.Fatalf("VP9 flexible frame with missing ref pid=11 was delivered: %+v", f3)
	}
}
