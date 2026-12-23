package audiodevice

import (
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"browser/media/codec/audio"
	"browser/media/codec/audio/opus"
	"browser/rtc"
	"browser/rtc/neteq"
	"browser/rtc/rtp"
)

// rtOutput models a real-time device: it plays 48 kHz on the wall clock
// from a buffer of capacity frames. Write blocks while the buffer is full;
// a write that finds the device already starved counts a deadline miss.
type rtOutput struct {
	mu       sync.Mutex
	start    time.Time
	written  int64 // frames queued since start (including silence inserted on underrun)
	capacity int64
	misses   int
	writes   int
	done     chan struct{}
	closed   bool
}

func (o *rtOutput) played(now time.Time) int64 {
	return int64(now.Sub(o.start)) * 48000 / int64(time.Second)
}

func (o *rtOutput) Write(p []float32) (int, error) {
	frames := int64(len(p) / 2)
	for {
		o.mu.Lock()
		if o.closed {
			o.mu.Unlock()
			return 0, rtc.ErrClosed
		}
		now := time.Now()
		if o.start.IsZero() {
			o.start = now
		}
		played := o.played(now)
		if played > o.written {
			// The device ran dry before this frame arrived.
			o.misses++
			o.written = played
		}
		if o.written+frames-played <= o.capacity {
			o.written += frames
			o.writes++
			o.mu.Unlock()
			return len(p), nil
		}
		wait := time.Duration((o.written + frames - played - o.capacity) * int64(time.Second) / 48000)
		o.mu.Unlock()
		time.Sleep(wait)
	}
}

func (o *rtOutput) Latency() time.Duration {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.start.IsZero() {
		return 0
	}
	return time.Duration((o.written - o.played(time.Now())) * int64(time.Second) / 48000)
}
func (o *rtOutput) Done() <-chan struct{} { return o.done }
func (o *rtOutput) Err() error            { return nil }
func (o *rtOutput) Close() error {
	o.mu.Lock()
	if !o.closed {
		o.closed = true
		close(o.done)
	}
	o.mu.Unlock()
	return nil
}

// TestRealtimeDeadlines plays 9 Opus streams through neteq and the render
// loop into a 20 ms real-time device while a goroutine churns the GC, and
// counts deadline misses (design acceptance: under 0.1 %). It runs in real
// time, so it is opt-in: RX_REALTIME=<seconds>.
func TestRealtimeDeadlines(t *testing.T) {
	secs, _ := strconv.Atoi(os.Getenv("RX_REALTIME"))
	if secs <= 0 {
		t.Skip("set RX_REALTIME=<seconds> to run")
	}
	pk := opusPackets(t)
	dev := &rtOutput{capacity: 960, done: make(chan struct{})} // 20 ms
	e := New(Config{OpenOutput: func(OutputConfig) (Output, error) { return dev, nil }})
	defer e.Close()
	const streams = 9
	var ss []*neteq.Stream
	for i := 0; i < streams; i++ {
		s := neteq.New(neteq.Config{Decoder: func(uint8) audio.Decoder {
			d := opus.NewDecoder()
			d.Configure(nil, 48000, 2)
			return d
		}})
		ss = append(ss, s)
		e.AddPlayout(s)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Network: one goroutine sends a packet per stream every 20 ms.
	wg.Add(1)
	go func() {
		defer wg.Done()
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		var seq uint16
		var ts uint32
		for n := 0; ; n++ {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			p := pk[n%len(pk)]
			now := time.Now()
			for _, s := range ss {
				h := rtp.Header{PayloadType: 111, SequenceNumber: seq, Timestamp: ts}
				s.Insert(now, &h, p)
			}
			seq++
			ts += 960
		}
	}()
	// GC pressure: about 100 MB/s of short-lived garbage.
	wg.Add(1)
	go func() {
		defer wg.Done()
		var keep [][]byte
		for {
			select {
			case <-stop:
				return
			default:
			}
			for i := 0; i < 100; i++ {
				keep = append(keep, make([]byte, 10<<10))
			}
			if len(keep) > 2000 {
				keep = keep[:0]
			}
			time.Sleep(time.Millisecond)
		}
	}()
	time.Sleep(time.Duration(secs) * time.Second)
	close(stop)
	wg.Wait()
	dev.mu.Lock()
	misses, writes := dev.misses, dev.writes
	dev.mu.Unlock()
	st := e.Stats()
	var conceal float64
	for _, s := range ss {
		x := s.Stats()
		conceal += float64(x.ConcealedSamples) / float64(max(x.TotalSamples, 1))
	}
	t.Logf("%d streams, %d writes, %d deadline misses (%.3f%%), low-water writes %d, mean concealment %.2f%%",
		streams, writes, misses, 100*float64(misses)/float64(max(writes, 1)), st.LowWater, 100*conceal/streams)
	if misses*1000 > writes {
		t.Errorf("deadline misses %d of %d writes exceed 0.1%%", misses, writes)
	}
}

func opusPackets(t *testing.T) [][]byte {
	b, err := os.ReadFile("../../media/codec/audio/opus/testdata/hybrid_stereo.opus")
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
		t.Fatal("no packets")
	}
	return pk[2:]
}
