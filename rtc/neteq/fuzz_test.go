package neteq

import (
	"encoding/binary"
	"testing"
	"time"

	"browser/media/codec/audio"
	"browser/media/codec/audio/opus"
	"browser/rtc"
	"browser/rtc/rtp"
)

// FuzzNetEqInsert drives a Stream with arbitrary packets (headers and
// payloads) interleaved with pulls, with the real Opus decoder, the tone
// decoder (no PLC) and RED. Invariants: no panic, output always 10 ms of
// finite samples, the packet buffer stays within its limits.
func FuzzNetEqInsert(f *testing.F) {
	f.Add([]byte{0, 111, 0, 1, 0, 0, 0, 0, 6, 0, 0, 0, 0, 3, 192, 1, 1, 1})
	f.Add([]byte{0, 63, 0, 1, 0, 0, 3, 192, 9, 0xef, 0x0f, 0x00, 3, 111, 1, 2, 3, 4, 5, 6, 2})
	f.Add([]byte{0, 100, 0, 1, 0, 0, 0, 0, 3, 0xfc, 0xff, 0xfe, 1, 1})
	f.Fuzz(fuzzNetEq)
}

func fuzzNetEq(t *testing.T, data []byte) {
	wd := time.AfterFunc(10*time.Second, func() { panic("fuzzNetEq: hang") })
	defer wd.Stop()
	{
		lim := rtc.Limits{MaxAudioJitterPackets: 16, MaxAudioJitterDuration: time.Second}
		s := New(Config{Limits: lim, REDPayloadType: 63, ClockRate: func(pt uint8) int {
			if pt == 8 {
				return 8000
			}
			return 0
		}, Decoder: func(pt uint8) audio.Decoder {
			switch pt {
			case 100, 8:
				d := opus.NewDecoder()
				if d.Configure(nil, 48000, 2) != nil {
					return nil
				}
				return d
			case 111:
				return newToneDecoder(1)
			}
			return nil
		}})
		now := time.Unix(0, 0)
		ch := 2
		if len(data) > 0 && data[0] >= 0xf8 { // rare: other output channel counts
			ch = int(data[0]&7) + 1
			data = data[1:]
		}
		out := make([]float32, ch*frame10)
		ops := 0
		for len(data) > 0 && ops < 2000 {
			ops++
			op := data[0]
			data = data[1:]
			switch op % 4 {
			case 0, 1: // insert: pt, seq(2), ts(4), len, payload
				if len(data) < 8 {
					return
				}
				h := rtp.Header{PayloadType: data[0], SequenceNumber: binary.BigEndian.Uint16(data[1:]), Timestamp: binary.BigEndian.Uint32(data[3:])}
				n := int(data[7])
				data = data[8:]
				n = min(n, len(data))
				s.Insert(now, &h, data[:n])
				data = data[n:]
			case 2: // pull
				s.GetAudio(now, out)
				for _, v := range out {
					if v != v || v > 4 || v < -4 {
						t.Fatalf("bad sample %v", v)
					}
				}
				now = now.Add(10 * time.Millisecond)
			case 3: // time jump, delay changes, SR
				if len(data) < 1 {
					return
				}
				now = now.Add(time.Duration(data[0]) * time.Millisecond)
				s.SetMinimumDelay(time.Duration(data[0]) * 3 * time.Millisecond)
				s.OnSenderReport(uint64(data[0])<<32, uint32(data[0]))
				data = data[1:]
				_ = s.Playout()
			}
			s.mu.Lock()
			if len(s.buf) > 16 {
				t.Fatalf("buffer %d > limit", len(s.buf))
			}
			s.mu.Unlock()
		}
		_ = s.Stats()
	}
}
