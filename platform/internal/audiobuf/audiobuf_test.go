package audiobuf

import (
	"errors"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestRingFIFO(t *testing.T) {
	q := NewRing(2, 4) // 8 samples
	if q.Capacity() != 4 || q.Writable() != 4 {
		t.Fatalf("cap %d writable %d", q.Capacity(), q.Writable())
	}
	if n, err := q.Write([]float32{1, 2, 3, 4, 5, 6}); n != 6 || err != nil {
		t.Fatalf("write %d %v", n, err)
	}
	dst := make([]float32, 5) // rounds down to 4 samples
	if k := q.Read(dst); k != 4 || dst[0] != 1 || dst[3] != 4 {
		t.Fatalf("read %d %v", k, dst)
	}
	// Wrap around.
	if n, err := q.Write([]float32{7, 8, 9, 10, 11, 12}); n != 6 || err != nil {
		t.Fatalf("write %d %v", n, err)
	}
	if q.Buffered() != 4 || q.Writable() != 0 {
		t.Fatalf("buffered %d writable %d", q.Buffered(), q.Writable())
	}
	got := make([]float32, 8)
	if k := q.Read(got); k != 8 {
		t.Fatalf("read %d", k)
	}
	for i, v := range got {
		if v != float32(5+i) {
			t.Fatalf("got %v", got)
		}
	}
	if _, err := q.Write([]float32{1}); !errors.Is(err, ptypes.ErrAudioFormat) {
		t.Fatalf("partial frame: %v", err)
	}
}

func TestRingBlockingWriteAndClose(t *testing.T) {
	q := NewRing(1, 4)
	done := make(chan int)
	go func() {
		n, _ := q.Write(make([]float32, 10))
		done <- n
	}()
	// Drain in pieces; the writer must complete.
	total := 0
	buf := make([]float32, 3)
	deadline := time.Now().Add(5 * time.Second)
	for total < 10 && time.Now().Before(deadline) {
		total += q.Read(buf)
		time.Sleep(time.Millisecond)
	}
	if n := <-done; n != 10 || total != 10 {
		t.Fatalf("n %d total %d", n, total)
	}
	// A writer blocked on a full ring returns the close error.
	q.Write(make([]float32, 4))
	go func() {
		n, err := q.Write(make([]float32, 2))
		if n != 0 || !errors.Is(err, ptypes.ErrAudioLost) {
			t.Errorf("blocked write: %d %v", n, err)
		}
		done <- n
	}()
	time.Sleep(10 * time.Millisecond)
	if !q.Close(ptypes.ErrAudioLost) || q.Close(nil) {
		t.Fatal("close result")
	}
	<-done
	<-q.Done()
	if !errors.Is(q.Err(), ptypes.ErrAudioLost) || q.Writable() != 0 {
		t.Fatal("err after close")
	}
	if err := q.WaitEmpty(); !errors.Is(err, ptypes.ErrAudioLost) {
		t.Fatal(err)
	}
}

func TestRingDiscardWakesWriter(t *testing.T) {
	q := NewRing(1, 2)
	q.Write([]float32{1, 2})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		if n, err := q.Write([]float32{3, 4}); n != 2 || err != nil {
			t.Errorf("%d %v", n, err)
		}
	}()
	time.Sleep(5 * time.Millisecond)
	if d := q.Discard(); d != 2 && d != 0 {
		t.Fatalf("discard %d", d)
	}
	wg.Wait()
	got := make([]float32, 2)
	if q.Read(got) != 2 || got[0] != 3 {
		t.Fatalf("%v", got)
	}
}

func TestTimelineSilenceNotCounted(t *testing.T) {
	var tl Timeline
	tl.Submit(100, 0) // priming silence 0..100
	tl.Submit(50, 50) // real 100..150
	tl.Submit(50, 30) // real 150..180, silence 180..200
	tl.Submit(100, 0) // silence 200..300
	tl.Submit(40, 40) // real 300..340
	tl.Submit(10, 10) // real 340..350 (merges)
	cases := []struct{ pos, want int64 }{
		{0, 0}, {99, 0}, {100, 0}, {120, 20}, {150, 50}, {179, 79}, {180, 80},
		{250, 80}, {300, 80}, {330, 110}, {345, 125}, {350, 130}, {1000, 130},
	}
	for _, c := range cases {
		if got := tl.Played(c.pos); got != c.want {
			t.Errorf("Played(%d) = %d, want %d", c.pos, got, c.want)
		}
	}
	// Monotonic even if the device reports an older position.
	if got := tl.Played(10); got != 130 {
		t.Errorf("non-monotonic: %d", got)
	}
	if tl.SubmittedReal() != 130 || tl.Submitted() != 350 {
		t.Errorf("submitted %d/%d", tl.SubmittedReal(), tl.Submitted())
	}
}

func TestTimelineReset(t *testing.T) {
	var tl Timeline
	tl.Submit(100, 100)
	p := tl.Played(40)
	tl.Reset(p) // flush: 60 frames discarded
	if tl.SubmittedReal() != 40 || tl.Submitted() != 0 {
		t.Fatalf("after reset %d %d", tl.SubmittedReal(), tl.Submitted())
	}
	tl.Submit(20, 0)
	tl.Submit(30, 30)
	if got := tl.Played(10); got != 40 {
		t.Errorf("got %d", got)
	}
	if got := tl.Played(35); got != 55 {
		t.Errorf("got %d", got)
	}
	tl.Reset(0) // never goes backwards
	if tl.Played(0) != 55 {
		t.Error("reset went backwards")
	}
}

func TestTimelineBoundedHistory(t *testing.T) {
	var tl Timeline
	for i := 0; i < 10*maxSegs; i++ {
		tl.Submit(10, 5)
	}
	if len(tl.segs) > maxSegs {
		t.Fatalf("segs %d", len(tl.segs))
	}
	end := tl.Submitted()
	if got := tl.Played(end - 7); got != tl.SubmittedReal()-2 {
		t.Errorf("got %d want %d", got, tl.SubmittedReal()-2)
	}
	if got := tl.Played(end); got != tl.SubmittedReal() {
		t.Errorf("end %d", got)
	}
}

func TestHelpers(t *testing.T) {
	if ClampLatency(0) != DefaultLatency || ClampLatency(time.Millisecond) != MinLatency || ClampLatency(time.Hour) != MaxLatency {
		t.Error("clamp")
	}
	if Frames(10*time.Millisecond, 48000) != 480 || Frames(0, 48000) != 1 {
		t.Error("frames")
	}
	if Duration(48000, 48000) != time.Second || Duration(1, 0) != 0 {
		t.Error("duration")
	}
	// 10 MHz clock, 1 day at 48 kHz.
	if got := ClockFrames(864000000000, 10000000, 48000); got != 86400*48000 {
		t.Errorf("clock %d", got)
	}
	if got := ClockFrames(1<<63, 1, 192000); got != 1<<63-1 {
		t.Errorf("saturate %d", got)
	}
	if ClockFrames(5, 0, 48000) != 0 {
		t.Error("zero freq")
	}
	c := ptypes.AudioConfig{SampleRate: 48000, Channels: 2}
	if ChannelMask(c) != 3 {
		t.Error("default mask")
	}
	c.ChannelMask = 0x5 // FL FC
	if ChannelMask(c) != 5 {
		t.Error("explicit mask")
	}
	c.ChannelMask = 0x7 // 3 speakers for 2 channels: fall back
	if ChannelMask(c) != 3 {
		t.Error("mismatched mask")
	}
	c.Channels, c.ChannelMask = 6, 0
	if ChannelMask(c) != 0x60F {
		t.Errorf("5.1 mask %#x", ChannelMask(c))
	}
}
