package vjb

import (
	"encoding/binary"
	"testing"
	"time"

	"browser/media"
	"browser/rtc"
	"browser/rtc/rtp"
)

// fuzzCodecs are the codecs FuzzVJBInsert drives; each uses
// rtp.NewDepacketizer when RTP-CC provides one (the raw fallback until
// then), plus the test payload format with picture ids and layers.
var fuzzCodecs = []string{"test", media.CodecVP8, media.CodecVP9, media.CodecH264, media.CodecAV1, "raw"}

// FuzzVJBInsert feeds arbitrary packets (header fields, payloads, RTX
// flag) interleaved with Poll and NextFrame on a virtual clock, per codec.
// Invariants: no panic, buffers within the limits, frames never larger
// than the frame cap.
func FuzzVJBInsert(f *testing.F) {
	f.Add(byte(0), []byte{0, 0, 0, 0, 0, 1, 0, 7, 0x07 | 8, 0, 0, 1, 0, 'a', 'b', 2, 3})
	f.Add(byte(1), []byte{0, 0, 1, 0, 0, 0, 1, 4, 0x90, 0x80, 0x01, 0x10, 1, 3, 4})
	f.Add(byte(3), []byte{0, 0, 2, 0, 0, 0, 2, 4, 0x7c, 0x85, 0xaa, 0xbb, 1, 3})
	f.Fuzz(func(t *testing.T, codec byte, data []byte) {
		fuzzVJB(t, fuzzCodecs[int(codec)%len(fuzzCodecs)], data)
	})
}

func fuzzVJB(t *testing.T, codec string, data []byte) {
	wd := time.AfterFunc(10*time.Second, func() { panic("fuzzVJB: hang") })
	defer wd.Stop()
	lim := rtc.Limits{MaxPacketBufferPackets: 64, MaxFramePackets: 16, MaxFrameBytes: 4096, MaxFrameBufferFrames: 8, MaxNACKList: 32}
	cfg := Config{Codec: codec, Limits: lim, PlayoutDelayExtID: 3}
	if codec == "test" {
		cfg.Depacketizer = testDepacketizer{}
	}
	s := New(cfg)
	now := time.Unix(0, 0)
	for ops := 0; len(data) > 0 && ops < 3000; ops++ {
		op := data[0]
		data = data[1:]
		switch op % 4 {
		case 0, 1: // insert: seq(2) ts(2, scaled) marker/rtx/ext flags, len, payload
			if len(data) < 6 {
				return
			}
			h := rtp.Header{SequenceNumber: binary.BigEndian.Uint16(data), Timestamp: uint32(binary.BigEndian.Uint16(data[2:])) * 3000,
				Marker: data[4]&1 != 0, PayloadType: 96}
			if data[4]&4 != 0 {
				h.Ext = []rtp.Extension{{ID: 3, Value: data[:3]}}
			}
			n := min(int(data[5]), len(data)-6)
			s.Insert(now, &h, data[6:6+n], data[4]&2 != 0)
			data = data[6+n:]
		case 2:
			fb, _ := s.Poll(now)
			if len(fb.Nack) > maxNackPerPoll {
				t.Fatalf("%d nacks in one poll", len(fb.Nack))
			}
			now = now.Add(5 * time.Millisecond)
		case 3:
			if len(data) < 1 {
				return
			}
			now = now.Add(time.Duration(data[0]) * time.Millisecond)
			s.SetRTT(time.Duration(data[0]) * time.Millisecond)
			s.ReportDecodeTime(time.Duration(data[0]) * time.Millisecond)
			data = data[1:]
			for {
				fr, _ := s.NextFrame(now)
				if fr == nil {
					break
				}
				if len(fr.Sample.Data) > lim.MaxFrameBytes {
					t.Fatalf("frame of %d bytes", len(fr.Sample.Data))
				}
				s.Release(fr)
			}
		}
		s.mu.Lock()
		if len(s.frames) > lim.MaxFrameBufferFrames || len(s.nack.entries) > lim.MaxNACKList || s.frameMem < 0 {
			t.Fatalf("limits: %d frames, %d nacks, mem %d", len(s.frames), len(s.nack.entries), s.frameMem)
		}
		s.mu.Unlock()
	}
	_ = s.Stats()
	_ = s.Playout()
}

// FuzzSenderReport drives Sync with arbitrary sender reports and playout
// positions: no panic, extra delays within bounds.
func FuzzSenderReport(f *testing.F) {
	f.Add(uint64(1)<<32, uint32(0), uint32(4800), int64(0), uint64(1)<<32, uint32(0), uint32(9000), int64(10e6), int64(20e6))
	f.Fuzz(func(t *testing.T, antp uint64, artp, ats uint32, aat int64, vntp uint64, vrtp, vts uint32, vat int64, lat int64) {
		var sy Sync
		for i := 0; i < 20; i++ {
			a := StreamTiming{RTPTimestamp: ats + uint32(i*48000), At: time.Unix(0, aat).Add(time.Duration(i) * time.Second), ClockRate: 48000, Valid: true, SRNTP: antp, SRRTP: artp, HaveSR: true}
			v := StreamTiming{RTPTimestamp: vts + uint32(i*90000), At: time.Unix(0, vat).Add(time.Duration(i) * time.Second), ClockRate: 90000, Valid: true, SRNTP: vntp, SRRTP: vrtp, HaveSR: true}
			ad, vd, _ := sy.Update(a, v, time.Duration(lat))
			if ad < 0 || vd < 0 || ad > MaxSyncDelay || vd > MaxSyncDelay || (ad > 0 && vd > 0) {
				t.Fatalf("delays %v %v", ad, vd)
			}
		}
	})
}
