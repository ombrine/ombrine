package neteq

import (
	"encoding/binary"
	"math"
	"math/rand/v2"
	"sort"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/codec/audio"
	"browser/rtc/rtp"
)

// toneDecoder decodes the test "tone codec": payload = 4-byte RTP
// timestamp + 2-byte frame count. Output is a sine whose phase follows the
// timestamp, so perfect playout is a perfectly continuous tone.
type toneDecoder struct {
	freq    float64
	amp     float32
	ch      int
	buf     []float32
	b       audio.Buffer
	decoded int
}

func newToneDecoder(ch int) *toneDecoder {
	return &toneDecoder{freq: 440, amp: 0.5, ch: ch, buf: make([]float32, 5760*2)}
}

func toneSample(freq float64, amp float32, pos int64) float32 {
	return amp * float32(math.Sin(2*math.Pi*freq*float64(pos)/rate))
}

func (d *toneDecoder) Configure([]byte, int, int) error { return nil }
func (d *toneDecoder) Flush()                           {}
func (d *toneDecoder) Close()                           {}
func (d *toneDecoder) Decode(s media.Sample) (*audio.Buffer, error) {
	if len(s.Data) == 1 { // DTX frame
		return nil, nil
	}
	if len(s.Data) < 6 {
		return nil, audio.Corruptf("tone: short")
	}
	ts := int64(binary.BigEndian.Uint32(s.Data))
	n := int(binary.BigEndian.Uint16(s.Data[4:]))
	if n <= 0 || n > 5760 {
		return nil, audio.Corruptf("tone: frames")
	}
	out := d.buf[:n*d.ch]
	for i := 0; i < n; i++ {
		v := toneSample(d.freq, d.amp, ts+int64(i))
		for c := 0; c < d.ch; c++ {
			out[i*d.ch+c] = v
		}
	}
	d.decoded++
	d.b = audio.Buffer{SampleRate: rate, Channels: d.ch, Data: out}
	return &d.b, nil
}

// silentConcealer adds audio.Concealer (silence) to toneDecoder.
type silentConcealer struct{ *toneDecoder }

func (d silentConcealer) Conceal(dur time.Duration) (*audio.Buffer, error) {
	n := int(int64(dur) * rate / int64(time.Second))
	out := d.buf[:n*d.ch]
	clear(out)
	d.b = audio.Buffer{SampleRate: rate, Channels: d.ch, Data: out}
	return &d.b, nil
}

func tonePayload(dst []byte, ts uint32, frames int) []byte {
	dst = dst[:6]
	binary.BigEndian.PutUint32(dst, ts)
	binary.BigEndian.PutUint16(dst[4:], uint16(frames))
	return dst
}

// simConfig describes one simulated call leg.
type simConfig struct {
	Link     vnet.LinkConfig
	Duration time.Duration
	Packet   time.Duration // frame duration (default 20 ms)
	DriftPPM float64       // sender clock faster (+) or slower (-) than ours
	Burst    bool          // Gilbert-Elliott bursts instead of Link.Loss
	BurstP   float64       // P(good -> bad) per packet
	BurstR   float64       // P(bad -> good)
	Conceal  bool          // decoder implements audio.Concealer
	Seed     uint64
	Warmup   time.Duration // excluded from delay statistics (default 2 s)
	DTXEvery int           // every n packets, a silent stretch of n/2 packets (0: none)
}

type simResult struct {
	Out          []float32 // mono output
	Stats        Stats
	Sent, Lost   int
	Delays       []time.Duration // CurrentDelay per GetAudio after warm-up
	MeanDelay    time.Duration
	MaxDelay     time.Duration
	JitterP95    time.Duration // measured from the actual network delays
	ConcealRatio float64
	LossRatio    float64
	MeanJBDelay  time.Duration
	Clicks       int
	PhaseErrMax  float64 // largest deviation from the expected sample-to-sample step
	NetDelays    []time.Duration
	Muted        int
	ExpectedTS   []int64 // per output frame, the ts if perfectly played (for phase checks)
}

// simulate runs a sender -> vnet hop -> Stream -> 10 ms render loop.
func simulate(c simConfig) simResult {
	if c.Packet == 0 {
		c.Packet = 20 * time.Millisecond
	}
	if c.Warmup == 0 {
		c.Warmup = 2 * time.Second
	}
	clk := vnet.NewClock(time.Unix(1000, 0))
	hop := vnet.NewHop(clk, c.Link, c.Seed+1)
	dec := newToneDecoder(1)
	var ad audio.Decoder = dec
	if c.Conceal {
		ad = silentConcealer{dec}
	}
	s := New(Config{Decoder: func(pt uint8) audio.Decoder {
		if pt == 111 {
			return ad
		}
		return nil
	}})
	frames := int(int64(c.Packet) * rate / int64(time.Second))
	interval := time.Duration(float64(c.Packet) / (1 + c.DriftPPM*1e-6))
	rng := rand.New(rand.NewPCG(c.Seed, 7))
	start := clk.Now()
	var res simResult
	var seq uint16
	var ts uint32 = 12345
	bad := false
	n := 0
	var send func()
	send = func() {
		if clk.Now().Sub(start) >= c.Duration {
			return
		}
		n++
		h := rtp.Header{PayloadType: 111, SequenceNumber: seq, Timestamp: ts, SSRC: 1}
		var pl []byte
		silent := c.DTXEvery > 0 && n%c.DTXEvery >= c.DTXEvery/2
		if silent {
			// DTX: the sender stops; one 1-byte frame starts the pause.
			if n%c.DTXEvery == c.DTXEvery/2 {
				pl = []byte{0}
			}
		} else {
			pl = tonePayload(make([]byte, 6), ts, frames)
		}
		sentAt := clk.Now()
		ts += uint32(frames)
		if pl != nil {
			seq++
			res.Sent++
			drop := false
			if c.Burst {
				if bad {
					bad = rng.Float64() >= c.BurstR
				} else {
					bad = rng.Float64() < c.BurstP
				}
				drop = bad
			}
			if drop {
				res.Lost++
			} else {
				hh := h
				ok := hop.Send(len(pl)+40, func() {
					res.NetDelays = append(res.NetDelays, clk.Now().Sub(sentAt))
					s.Insert(clk.Now(), &hh, pl)
				})
				if !ok {
					res.Lost++
				}
			}
		}
		clk.AfterFunc(interval, send)
	}
	clk.AfterFunc(0, send)
	out := make([]float32, frame10)
	var render func()
	render = func() {
		now := clk.Now()
		if now.Sub(start) >= c.Duration {
			return
		}
		if s.GetAudio(now, out) {
			res.Muted++
		}
		res.Out = append(res.Out, out...)
		if now.Sub(start) >= c.Warmup {
			st := s.Stats()
			res.Delays = append(res.Delays, st.CurrentDelay)
		}
		clk.AfterFunc(quantum, render)
	}
	clk.AfterFunc(5*time.Millisecond, render)
	clk.RunFor(c.Duration+time.Second, 0)

	res.Stats = s.Stats()
	var sum time.Duration
	for _, d := range res.Delays {
		sum += d
		res.MaxDelay = max(res.MaxDelay, d)
	}
	if len(res.Delays) > 0 {
		res.MeanDelay = sum / time.Duration(len(res.Delays))
	}
	if len(res.NetDelays) > 0 {
		sorted := append([]time.Duration(nil), res.NetDelays...)
		sortDur(sorted)
		res.JitterP95 = sorted[len(sorted)*95/100] - sorted[0]
	}
	if res.Stats.TotalSamples > 0 {
		res.ConcealRatio = float64(res.Stats.ConcealedSamples) / float64(res.Stats.TotalSamples)
	}
	if res.Sent > 0 {
		res.LossRatio = float64(res.Lost) / float64(res.Sent)
	}
	if res.Stats.JitterBufferEmittedCount > 0 {
		res.MeanJBDelay = res.Stats.JitterBufferDelay / time.Duration(res.Stats.JitterBufferEmittedCount)
	}
	res.Clicks, res.PhaseErrMax = clicks(res.Out, dec.freq, float64(dec.amp))
	return res
}

func sortDur(d []time.Duration) { sort.Slice(d, func(i, j int) bool { return d[i] < d[j] }) }

// clicks counts discontinuities in a tone signal: sample-to-sample steps
// larger than twice the largest step a sine of this frequency and
// amplitude can make.
func clicks(x []float32, freq, amp float64) (n int, worst float64) {
	limit := amp * 2 * math.Pi * freq / rate
	first := 0
	for first < len(x) && x[first] == 0 {
		first++ // the silence before playout starts
	}
	for i := first + 1; i < len(x); i++ {
		d := math.Abs(float64(x[i] - x[i-1]))
		if r := d / limit; r > worst {
			worst = r
		}
		if d > 2*limit {
			n++
		}
	}
	return n, worst
}
