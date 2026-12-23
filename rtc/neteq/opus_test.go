package neteq

import (
	"math"
	"os"
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media/codec/audio"
	"browser/media/codec/audio/opus"
	"browser/rtc/rtp"
)

// oggOpusPackets reads the audio packets of an Ogg Opus test file.
func oggOpusPackets(t *testing.T, name string) [][]byte {
	b, err := os.ReadFile("../../media/codec/audio/opus/testdata/" + name)
	if err != nil {
		t.Skip(err)
	}
	var pk [][]byte
	var cur []byte
	for len(b) >= 27 && string(b[:4]) == "OggS" {
		nseg := int(b[26])
		lace := b[27 : 27+nseg]
		body := b[27+nseg:]
		off := 0
		for _, l := range lace {
			cur = append(cur, body[off:off+int(l)]...)
			off += int(l)
			if l < 255 {
				pk = append(pk, cur)
				cur = nil
			}
		}
		b = body[off:]
	}
	if len(pk) < 3 {
		t.Fatalf("%s: %d packets", name, len(pk))
	}
	return pk[2:] // skip OpusHead and OpusTags
}

// TestOpusThroughNetEq plays real Opus packets (looped) over a lossy,
// jittery link through the real decoder's PLC and FEC paths.
func TestOpusThroughNetEq(t *testing.T) {
	for _, file := range []string{"hybrid_stereo.opus", "celt_stereo.opus", "silk_nb_mono.opus"} {
		pk := oggOpusPackets(t, file)
		clk := vnet.NewClock(time.Unix(0, 0))
		hop := vnet.NewHop(clk, vnet.LinkConfig{Delay: 40 * time.Millisecond, Jitter: 30 * time.Millisecond, Loss: 0.08}, 21)
		s := New(Config{Decoder: func(pt uint8) audio.Decoder {
			d := opus.NewDecoder()
			if err := d.Configure(nil, 48000, 2); err != nil {
				t.Fatal(err)
			}
			return d
		}})
		var seq uint16
		var ts uint32
		start := clk.Now()
		dur := 20 * time.Second
		i := 0
		sent, lost := 0, 0
		var send func()
		send = func() {
			if clk.Now().Sub(start) > dur {
				return
			}
			p := pk[i%len(pk)]
			i++
			n, err := opus.PacketSamples(p, 48000)
			if err != nil || n == 0 {
				n = 960
			}
			h := rtp.Header{PayloadType: 111, SequenceNumber: seq, Timestamp: ts}
			seq++
			ts += uint32(n)
			sent++
			if !hop.Send(len(p), func() { s.Insert(clk.Now(), &h, p) }) {
				lost++
			}
			clk.AfterFunc(time.Duration(n)*time.Second/48000, send)
		}
		clk.AfterFunc(0, send)
		out := make([]float32, 2*frame10)
		var all []float32
		var render func()
		render = func() {
			if clk.Now().Sub(start) > dur {
				return
			}
			s.GetAudio(clk.Now(), out)
			all = append(all, out...)
			clk.AfterFunc(quantum, render)
		}
		clk.AfterFunc(3*time.Millisecond, render)
		clk.RunFor(dur+time.Second, 0)
		st := s.Stats()
		ratio := float64(st.ConcealedSamples+st.FECSamples) / float64(st.TotalSamples)
		loss := float64(lost) / float64(sent)
		t.Logf("%s: loss %.1f%% conceal %.1f%% (fec %d) delay %v target %v accel %d pexp %d discarded %d",
			file, 100*loss, 100*ratio, st.FECSamples, st.CurrentDelay, st.TargetDelay, st.Accelerates, st.PreemptiveExpands, st.PacketsDiscarded)
		if ratio > loss+0.04 {
			t.Errorf("%s: concealment %.1f%% for %.1f%% loss", file, 100*ratio, 100*loss)
		}
		for _, v := range all {
			if math.IsNaN(float64(v)) || v > 4 || v < -4 {
				t.Fatalf("%s: bad sample %v", file, v)
			}
		}
	}
}
