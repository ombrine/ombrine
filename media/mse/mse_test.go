package mse

import (
	"testing"
	"time"

	"browser/media"
	"browser/media/internal/fakemedia"
	"browser/media/support"
)

func newSB(t *testing.T) *SourceBuffer {
	fakemedia.Register()
	f, essence, codecs := support.MSEContainer(`video/x-fake; codecs="fakev,fakea"`)
	if f == nil {
		t.Fatal("no fake container")
	}
	return New(essence, codecs, f)
}

const ms = time.Millisecond

func rangesString(rs media.Ranges) string {
	s := ""
	for _, r := range rs {
		s += "[" + r.Start.String() + "," + r.End.String() + ")"
	}
	return s
}

func TestAppendBuffered(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, Audio: true, FPS: 10, Duration: 4 * time.Second}
	var inits int
	sb.OnInit = func(first bool, tracks []*media.Track, d time.Duration) {
		inits++
		if !first && inits == 1 {
			t.Error("first init not reported as first")
		}
	}
	if err := sb.Append(fakemedia.Header(spec)); err != nil {
		t.Fatal(err)
	}
	if !sb.FirstInitReceived() || len(sb.TrackBuffers()) != 2 {
		t.Fatal("init not processed")
	}
	// media for [0,1s) and [2s,3s) split across arbitrary chunk boundaries
	seg := fakemedia.EncodeSamples(spec.Samples(0, time.Second))
	for i := 0; i < len(seg); i += 7 {
		e := min(i+7, len(seg))
		if err := sb.Append(seg[i:e]); err != nil {
			t.Fatal(err)
		}
	}
	if err := sb.Append(fakemedia.EncodeSamples(spec.Samples(2*time.Second, 3*time.Second))); err != nil {
		t.Fatal(err)
	}
	if got := rangesString(sb.Buffered(false)); got != "[0s,1s)[2s,3s)" {
		t.Fatalf("buffered %s", got)
	}
	// remove [500ms, 2.5s): video GOPs restart at key frames (every 1s)
	sb.Remove(500*ms, 2500*ms)
	got := rangesString(sb.Buffered(false))
	if got != "[0s,500ms)" {
		t.Fatalf("after remove %s", got)
	}
	// ended extends each track's last range to the highest end
	if got := rangesString(sb.Buffered(true)); got != "[0s,500ms)[2.5s,3s)" {
		t.Fatalf("ended %s", got)
	}
}

func TestTimestampOffsetAndWindow(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 2 * time.Second}
	sb.Append(fakemedia.Header(spec))
	sb.SetTimestampOffset(10 * time.Second)
	sb.Append(fakemedia.EncodeSamples(spec.Samples(0, time.Second)))
	if got := rangesString(sb.Buffered(false)); got != "[10s,11s)" {
		t.Fatalf("offset %s", got)
	}
	// append window drops frames outside [20.3s, 20.8s): the first kept
	// frame must be a key frame, so nothing before 21s survives
	sb2 := newSB(t)
	sb2.Append(fakemedia.Header(spec))
	sb2.AppendWindowStart = 300 * ms
	sb2.Append(fakemedia.EncodeSamples(spec.Samples(0, 2*time.Second)))
	if got := rangesString(sb2.Buffered(false)); got != "[1s,2s)" {
		t.Fatalf("window %s", got)
	}
}

func TestSequenceMode(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 2 * time.Second}
	sb.Append(fakemedia.Header(spec))
	sb.SetMode(ModeSequence)
	seg := fakemedia.EncodeSamples(spec.Samples(0, time.Second))
	sb.Append(seg)
	sb.Append(seg) // same timestamps again: appended after the first
	if got := rangesString(sb.Buffered(false)); got != "[0s,2s)" {
		t.Fatalf("sequence %s", got)
	}
	if sb.TimestampOffset != time.Second {
		t.Fatalf("timestampOffset %v", sb.TimestampOffset)
	}
}

func TestOverlapReplaces(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 3 * time.Second}
	sb.Append(fakemedia.Header(spec))
	sb.Append(fakemedia.EncodeSamples(spec.Samples(0, 3*time.Second)))
	n := len(sb.TrackBuffers()[0].frames)
	sb.ResetParserState()
	sb.Append(fakemedia.EncodeSamples(spec.Samples(time.Second, 2*time.Second)))
	if m := len(sb.TrackBuffers()[0].frames); m != n {
		t.Fatalf("frames %d -> %d", n, m)
	}
	if got := rangesString(sb.Buffered(false)); got != "[0s,3s)" {
		t.Fatalf("overlap %s", got)
	}
}

func TestReaderWaitsAtGap(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 3 * time.Second}
	sb.Append(fakemedia.Header(spec))
	sb.Append(fakemedia.EncodeSamples(spec.Samples(0, time.Second)))
	r := sb.TrackBuffers()[0].NewReader()
	woke := 0
	r.SetWake(func() { woke++ })
	n := 0
	for {
		_, _, st := r.Next()
		if st != ReadOK {
			if st != ReadWait {
				t.Fatalf("status %v", st)
			}
			break
		}
		n++
	}
	if n != 10 {
		t.Fatalf("read %d frames", n)
	}
	sb.Append(fakemedia.EncodeSamples(spec.Samples(2*time.Second, 3*time.Second)))
	if woke == 0 {
		t.Fatal("reader not woken")
	}
	if _, _, st := r.Next(); st != ReadWait {
		t.Fatal("reader jumped a gap")
	}
	sb.Append(fakemedia.EncodeSamples(spec.Samples(time.Second, 2*time.Second)))
	s, _, st := r.Next()
	if st != ReadOK || s.PTS != time.Second {
		t.Fatalf("after fill: %v %v", st, s.PTS)
	}
	// seek into the middle of a GOP: starts at the key frame before
	r.Seek(2500 * ms)
	s, _, st = r.Next()
	if st != ReadOK || s.PTS != 2*time.Second || !s.Key {
		t.Fatalf("seek: %v %v %v", st, s.PTS, s.Key)
	}
	sb.SetEOS(true)
	for i := 0; i < 9; i++ {
		r.Next()
	}
	if _, _, st := r.Next(); st != ReadEOF {
		t.Fatalf("eos: %v", st)
	}
}

func TestInitMismatchAndUnsupported(t *testing.T) {
	sb := newSB(t)
	sb.Append(fakemedia.Header(fakemedia.Spec{Video: true, Audio: true}))
	if err := sb.Append(fakemedia.Header(fakemedia.Spec{Video: true})); err != ErrInitMismatch {
		t.Fatalf("mismatch: %v", err)
	}
	// a media segment first
	sb2 := newSB(t)
	if err := sb2.Append(fakemedia.EncodeSamples(fakemedia.Spec{Video: true, Duration: time.Second}.Samples(0, time.Second))); err != ErrMediaBeforeInit {
		t.Fatalf("before init: %v", err)
	}
	// codec not announced in the type
	f, essence, _ := support.MSEContainer(`video/x-fake; codecs="fakea"`)
	sb3 := New(essence, []string{"fakea"}, f)
	if err := sb3.Append(fakemedia.Header(fakemedia.Spec{Video: true})); err != ErrUnsupportedCodec {
		t.Fatalf("unannounced: %v", err)
	}
}

func TestEviction(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 10, Duration: 60 * time.Second}
	sb.Append(fakemedia.Header(spec))
	sb.Append(fakemedia.EncodeSamples(spec.Samples(0, 60*time.Second)))
	have := sb.Bytes()
	sb.Now = func() time.Duration { return 30 * time.Second }
	sb.Quota = have + 1000
	if err := sb.PrepareAppend(2000); err != nil {
		t.Fatal(err)
	}
	if sb.Bytes() >= have {
		t.Fatal("nothing evicted")
	}
	rs := sb.Buffered(false)
	if !rs.Contains(30*time.Second) || rs.Contains(0) {
		t.Fatalf("eviction kept %s", rangesString(rs))
	}
	if err := sb.PrepareAppend(MaxAppendSize + 1); err != ErrQuota {
		t.Fatalf("huge append: %v", err)
	}
}

// TestDurationlessFramesAndFrontTrim: frames without a duration (WebM
// SimpleBlocks) get the distance to the next frame, the last one an
// estimate, so consecutive audio frames form one range; an audio frame
// straddling the append window start (Opus codec delay: first block at
// -6.5 ms) is trimmed, not dropped.
func TestDurationlessFramesAndFrontTrim(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Audio: true, Duration: time.Second}
	if err := sb.Append(fakemedia.Header(spec)); err != nil {
		t.Fatal(err)
	}
	ss := spec.Samples(0, time.Second)
	if len(ss) < 3 {
		t.Fatalf("%d samples", len(ss))
	}
	step := ss[1].PTS - ss[0].PTS
	for i := range ss {
		ss[i].Duration = 0
		ss[i].PTS -= 6500 * time.Microsecond
		ss[i].DTS = ss[i].PTS
	}
	if err := sb.Append(fakemedia.EncodeSamples(ss)); err != nil {
		t.Fatal(err)
	}
	last := ss[len(ss)-1].PTS + step
	want := "[0s," + last.String() + ")"
	if got := rangesString(sb.Buffered(false)); got != want {
		t.Fatalf("buffered %s, want %s", got, want)
	}
	var tb *TrackBuffer
	for _, b := range sb.TrackBuffers() {
		tb = b
	}
	r := tb.NewReader()
	r.Seek(0)
	s, _, st := r.Next()
	if st != ReadOK || s.PTS != 0 || s.DiscardFront != 6500*time.Microsecond || s.Duration != step-6500*time.Microsecond {
		t.Fatalf("first frame %v: pts %v dur %v discard %v", st, s.PTS, s.Duration, s.DiscardFront)
	}
}

// TestReaderBFrames: H.264 with B-frames (YouTube's avc1) stores frames in
// decode order with presentation times jumping ahead (I0 P3 B1 B2 ...);
// the reader must not take those jumps for gaps, from the start or after
// a seek, while a real hole is still waited at.
func TestReaderBFrames(t *testing.T) {
	sb := newSB(t)
	spec := fakemedia.Spec{Video: true, FPS: 30, Duration: 4 * time.Second, KeyEvery: 30}
	sb.Append(fakemedia.Header(spec))
	reorder := func(from, to time.Duration) []media.Sample {
		ss := spec.Samples(from, to)
		fd := ss[0].Duration
		// decode order I P B B B per group of 4 after each key frame:
		// PTS 0 4 1 2 3 8 5 6 7 ..., DTS one frame behind, increasing
		out := make([]media.Sample, len(ss))
		copy(out, ss)
		for g := 0; g < len(ss); g += spec.KeyEvery {
			for i := g + 1; i+3 < g+spec.KeyEvery && i+3 < len(ss); i += 4 {
				out[i].PTS, out[i+1].PTS, out[i+2].PTS, out[i+3].PTS = ss[i+3].PTS, ss[i].PTS, ss[i+1].PTS, ss[i+2].PTS
			}
		}
		for i := range out {
			out[i].DTS = ss[i].PTS - fd
		}
		return out
	}
	first := reorder(0, 2*time.Second)
	sb.Append(fakemedia.EncodeSamples(first))
	sb.Append(fakemedia.EncodeSamples(reorder(3*time.Second, 4*time.Second)))
	r := sb.TrackBuffers()[0].NewReader()
	n, last := 0, time.Duration(0)
	for {
		s, _, st := r.Next()
		if st != ReadOK {
			break
		}
		n++
		last = s.PTS
	}
	if n != len(first) {
		t.Fatalf("read %d frames before the hole (last PTS %v), want %d; buffered %s", n, last, len(first), rangesString(sb.Buffered(false)))
	}
	// seek to the middle of a GOP: from its key frame, through the
	// reordered frames
	r.Seek(1500 * ms)
	s, _, st := r.Next()
	if st != ReadOK || (s.PTS-time.Second).Abs() > ms || !s.Key {
		t.Fatalf("seek: %v %v %v", st, s.PTS, s.Key)
	}
	for i := 31; i < len(first); i++ { // the key frame at 1s is frame 30
		if _, _, st := r.Next(); st != ReadOK {
			t.Fatalf("after seek: frame %d: %v", i, st)
		}
	}
	if _, _, st := r.Next(); st != ReadWait {
		t.Fatalf("hole at 2s: %v", st)
	}
}
