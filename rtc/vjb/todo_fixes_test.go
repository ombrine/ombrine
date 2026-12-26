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
