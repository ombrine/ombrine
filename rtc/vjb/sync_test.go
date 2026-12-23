package vjb

import (
	"testing"
	"time"

	"browser/internal/rtctest/vnet"
	"browser/media"
	"browser/media/codec/audio"
	"browser/rtc/neteq"
	"browser/rtc/rtp"
)

// zeroDecoder decodes any payload to 20 ms of a constant.
type zeroDecoder struct {
	buf []float32
	b   audio.Buffer
}

func (d *zeroDecoder) Configure([]byte, int, int) error { return nil }
func (d *zeroDecoder) Flush()                           {}
func (d *zeroDecoder) Close()                           {}
func (d *zeroDecoder) Decode(media.Sample) (*audio.Buffer, error) {
	if d.buf == nil {
		d.buf = make([]float32, 960)
	}
	d.b = audio.Buffer{SampleRate: 48000, Channels: 1, Data: d.buf}
	return &d.b, nil
}

// toNTP converts a time to a 64-bit NTP timestamp (any fixed epoch works:
// only differences matter).
func toNTP(t time.Time) uint64 {
	d := t.Sub(time.Unix(0, 0))
	sec := uint64(d / time.Second)
	frac := uint64(d%time.Second) << 32 / uint64(time.Second)
	return sec<<32 | frac
}

// avSim runs an audio and a video stream from one sender with the video
// sent sendOffset after capture, and returns the final lip-sync error
// (positive: audio plays later than video for the same capture instant).
func avSim(t *testing.T, sendOffset time.Duration, doSync bool, dur time.Duration) (errAtEnd time.Duration, sy *Sync) {
	clk := vnet.NewClock(time.Unix(5000, 0))
	start := clk.Now()
	aHop := vnet.NewHop(clk, vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 10 * time.Millisecond}, 1)
	vHop := vnet.NewHop(clk, vnet.LinkConfig{Delay: 30 * time.Millisecond, Jitter: 10 * time.Millisecond}, 2)
	a := neteq.New(neteq.Config{Decoder: func(uint8) audio.Decoder { return &zeroDecoder{} }})
	v := New(Config{Depacketizer: testDepacketizer{}})
	sy = &Sync{}
	const outLatency = 20 * time.Millisecond
	tsA := func(c time.Time) uint32 { return uint32(c.Sub(start) * 48000 / time.Second) }
	tsV := func(c time.Time) uint32 { return uint32(c.Sub(start) * 90000 / time.Second) }
	end := start.Add(dur)

	var aSeq uint16
	var sendA func()
	sendA = func() {
		now := clk.Now()
		if now.After(end) {
			return
		}
		h := rtp.Header{PayloadType: 111, SequenceNumber: aSeq, Timestamp: tsA(now)}
		aSeq++
		aHop.Send(100, func() { a.Insert(clk.Now(), &h, []byte{1, 2, 3}) })
		clk.AfterFunc(20*time.Millisecond, sendA)
	}
	snd := newSender()
	snd.frameBytes, snd.keyBytes = 2000, 2000
	var sendV func()
	sendV = func() {
		now := clk.Now()
		if now.After(end) {
			return
		}
		pk := snd.nextFrame()
		ts := tsV(now)
		clk.AfterFunc(sendOffset, func() {
			for _, p := range pk {
				h := p.h
				h.Timestamp = ts
				pl := p.payload
				vHop.Send(len(pl), func() { v.Insert(clk.Now(), &h, pl, false) })
			}
		})
		clk.AfterFunc(time.Second/30, sendV)
	}
	out := make([]float32, 480)
	var render func()
	render = func() {
		if clk.Now().After(end) {
			return
		}
		a.GetAudio(clk.Now(), out)
		clk.AfterFunc(10*time.Millisecond, render)
	}
	var decode func()
	decode = func() {
		if clk.Now().After(end) {
			return
		}
		for {
			f, _ := v.NextFrame(clk.Now())
			if f == nil {
				break
			}
			v.Release(f)
		}
		clk.AfterFunc(time.Millisecond, decode)
	}
	var control func()
	control = func() {
		now := clk.Now()
		if now.After(end) {
			return
		}
		// Sender reports (arrive instantly; only the mapping matters).
		a.OnSenderReport(toNTP(now), tsA(now))
		v.OnSenderReport(toNTP(now), tsV(now))
		if doSync {
			ap := a.Playout()
			at := StreamTiming{ap.RTPTimestamp, ap.At, ap.ClockRate, ap.Valid, ap.SRNTP, ap.SRRTP, ap.HaveSR}
			ad, vd, ok := sy.Update(at, v.Playout().Timing(), outLatency)
			if ok {
				a.SetSyncDelay(ad)
				v.SetSyncOffset(vd)
			}
		}
		clk.AfterFunc(time.Second, control)
	}
	clk.AfterFunc(0, sendA)
	clk.AfterFunc(0, sendV)
	clk.AfterFunc(5*time.Millisecond, render)
	clk.AfterFunc(time.Millisecond, decode)
	clk.AfterFunc(500*time.Millisecond, control)
	clk.RunFor(dur, 0)

	// Ground truth: capture times are known exactly from the timestamps.
	ap, vp := a.Playout(), v.Playout()
	capA := start.Add(time.Duration(int64(ap.RTPTimestamp) * int64(time.Second) / 48000))
	capV := start.Add(time.Duration(int64(vp.RTPTimestamp) * int64(time.Second) / 90000))
	da := ap.At.Add(outLatency).Sub(capA)
	dv := vp.At.Sub(capV)
	return da - dv, sy
}

func TestAVSync200msOffset(t *testing.T) {
	before, _ := avSim(t, 200*time.Millisecond, false, 10*time.Second)
	after, sy := avSim(t, 200*time.Millisecond, true, 15*time.Second)
	t.Logf("lip-sync error without sync %v, with sync %v (filtered estimate %v)", before, after, sy.LastDiff)
	if before > -150*time.Millisecond {
		t.Fatalf("test setup: expected video about 200 ms late without sync, error %v", before)
	}
	if after < -45*time.Millisecond || after > 45*time.Millisecond {
		t.Errorf("lip-sync error %v, want within 45 ms", after)
	}
}

func TestAVSyncSentTogether(t *testing.T) {
	// Sent together: the controller only equalises the two receive
	// pipelines' delays and must stay within the 45 ms window.
	after, sy := avSim(t, 0, true, 10*time.Second)
	t.Logf("in-sync streams: error %v, extras %v / %v", after, sy.audioExtra, sy.videoExtra)
	if after < -45*time.Millisecond || after > 45*time.Millisecond {
		t.Errorf("lip-sync error %v", after)
	}
}
