package recorder

import (
	"errors"
	"io"
	"math"
	"sync"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio"
	"browser/media/codec/video"
	"browser/media/container/webm"
	"browser/media/mstream"

	_ "browser/media/codec/video/vp8"
)

// fakeSource is a test source fed by the test.
type fakeSource struct {
	mstream.SourceBase
	kind mstream.Kind
	ch   int
}

func (s *fakeSource) Kind() mstream.Kind                 { return s.kind }
func (s *fakeSource) Label() string                      { return "fake" }
func (s *fakeSource) Remote() bool                       { return false }
func (s *fakeSource) Capabilities() mstream.Capabilities { return mstream.Capabilities{} }
func (s *fakeSource) Apply(c mstream.Constraints) error  { return nil }
func (s *fakeSource) Stop()                              { s.End() }
func (s *fakeSource) Settings() mstream.Settings {
	return mstream.Settings{Width: 64, Height: 48, FrameRate: 30, SampleRate: 48000, ChannelCount: s.ch}
}

type events struct {
	mu  sync.Mutex
	evs []Event
	ch  chan Event
}

func newEvents() *events { return &events{ch: make(chan Event, 1000)} }

func (e *events) notify(ev Event) {
	e.mu.Lock()
	e.evs = append(e.evs, ev)
	e.mu.Unlock()
	select {
	case e.ch <- ev:
	default:
	}
}

func (e *events) waitFor(t *testing.T, k EventKind) Event {
	t.Helper()
	tm := time.After(10 * time.Second)
	for {
		select {
		case ev := <-e.ch:
			if ev.Kind == k {
				return ev
			}
			if ev.Kind == EventError && k != EventError {
				t.Fatalf("error event: %v", ev.Err)
			}
		case <-tm:
			t.Fatalf("timeout waiting for event %d", k)
		}
	}
}

func (e *events) count(k EventKind) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, ev := range e.evs {
		if ev.Kind == k {
			n++
		}
	}
	return n
}

type feeder struct {
	vs, as *fakeSource
	n      int
	phase  float64
}

func newStream(video, audioCh int) (*mstream.Stream, *feeder) {
	f := &feeder{}
	var tracks []*mstream.Track
	if video > 0 {
		f.vs = &fakeSource{kind: mstream.Video}
		tracks = append(tracks, mstream.NewTrack(f.vs))
	}
	if audioCh > 0 {
		f.as = &fakeSource{kind: mstream.Audio, ch: audioCh}
		tracks = append(tracks, mstream.NewTrack(f.as))
	}
	return mstream.NewStream(tracks...), f
}

// run feeds d of media in real time: 10 ms audio chunks (44.1 kHz, so
// the recorder resamples) and a 30 fps video frame every third or fourth
// chunk.
func (f *feeder) run(d time.Duration) {
	for i := 0; i < int(d/(10*time.Millisecond)); i++ {
		now := time.Now()
		if f.as != nil {
			ch := f.as.ch
			buf := make([]float32, 441*ch)
			for k := 0; k < 441; k++ {
				v := float32(0.3 * math.Sin(f.phase))
				f.phase += 2 * math.Pi * 440 / 44100
				for c := 0; c < ch; c++ {
					buf[k*ch+c] = v
				}
			}
			f.as.DeliverAudio(&mstream.AudioChunk{Data: buf, SampleRate: 44100, Channels: ch, Captured: now})
		}
		if f.vs != nil && i%3 == 0 {
			fr := video.NewI420(64, 48)
			for y := 0; y < 48; y++ {
				for x := 0; x < 64; x++ {
					fr.Y[y*fr.YStride+x] = byte(x*4 + f.n*8)
				}
			}
			f.n++
			f.vs.DeliverVideo(fr, now)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type memSource []byte

func (m memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= int64(len(m)) {
		return 0, io.EOF
	}
	n := copy(p, m[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m memSource) Size() (int64, bool) { return int64(len(m)), true }

type decoded struct {
	tracks      []media.Track
	samples     map[int][]media.Sample
	duration    time.Duration
	videoFrames int
	audioFrames int
}

// decode demuxes file and decodes every sample.
func decode(t *testing.T, file []byte) decoded {
	t.Helper()
	d, err := webm.Open(memSource(file))
	if err != nil {
		t.Fatalf("open: %v (%d bytes)", err, len(file))
	}
	out := decoded{tracks: d.Tracks(), samples: map[int][]media.Sample{}, duration: d.Duration()}
	vdec := map[int]video.Decoder{}
	adec := map[int]audio.Decoder{}
	for _, tr := range out.tracks {
		switch tr.Codec {
		case media.CodecVP8:
			vd := video.New(tr.Codec)
			if err := vd.Configure(tr.Config, tr.Width, tr.Height); err != nil {
				t.Fatal(err)
			}
			vdec[tr.ID] = vd
		case media.CodecOpus:
			ad := audio.New(tr.Codec)
			if err := ad.Configure(tr.Config, tr.SampleRate, tr.Channels); err != nil {
				t.Fatal(err)
			}
			adec[tr.ID] = ad
		}
	}
	for i := 0; i < 100000; i++ {
		s, err := d.ReadSample()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("sample %d: %v", i, err)
		}
		out.samples[s.Track] = append(out.samples[s.Track], s)
		if vd := vdec[s.Track]; vd != nil {
			fr, err := vd.Decode(s)
			if err != nil {
				t.Fatalf("vp8 decode of sample %d (key %v, %d bytes): %v", i, s.Key, len(s.Data), err)
			}
			out.videoFrames += len(fr)
		}
		if ad := adec[s.Track]; ad != nil {
			b, err := ad.Decode(s)
			if err != nil {
				t.Fatalf("opus decode: %v", err)
			}
			out.audioFrames += b.Frames()
		}
	}
	return out
}

func record(t *testing.T, stream *mstream.Stream, cfg Config, body func(r *Recorder)) ([]byte, *events) {
	t.Helper()
	ev := newEvents()
	r, err := Start(stream, cfg, ev.notify)
	if err != nil {
		t.Fatal(err)
	}
	var file []byte
	body(r)
	r.Stop()
	ev.waitFor(t, EventStopped)
	file = append(file, r.Take()...)
	r.Wait()
	return file, ev
}

func avFormat(t *testing.T, mime string, v, a bool) Format {
	t.Helper()
	s, ok := Parse(mime)
	if !ok {
		t.Fatalf("Parse(%q) failed", mime)
	}
	f, err := s.Resolve(v, a)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRecordAudioVideo(t *testing.T) {
	stream, fd := newStream(1, 2)
	f := avFormat(t, "", true, true)
	if f.MimeType != "video/webm;codecs=vp8,opus" {
		t.Fatalf("mime %q", f.MimeType)
	}
	file, ev := record(t, stream, Config{Format: f, AudioBitrate: 128000, VideoBitrate: 2500000}, func(r *Recorder) {
		fd.run(time.Second)
	})
	if ev.count(EventFirstData) != 1 || ev.count(EventData) != 0 {
		t.Errorf("events %+v", ev.evs)
	}
	d := decode(t, file)
	if len(d.tracks) != 2 || d.tracks[0].Codec != media.CodecVP8 || d.tracks[1].Codec != media.CodecOpus {
		t.Fatalf("tracks %+v", d.tracks)
	}
	if d.tracks[0].Width != 64 || d.tracks[0].Height != 48 || d.tracks[1].Channels != 2 || d.tracks[1].SampleRate != 48000 {
		t.Fatalf("track params %+v", d.tracks)
	}
	vs, as := d.samples[d.tracks[0].ID], d.samples[d.tracks[1].ID]
	if len(vs) < 20 || len(as) < 12 || !vs[0].Key {
		t.Fatalf("%d video, %d audio samples", len(vs), len(as))
	}
	if d.videoFrames < 20 || d.audioFrames < 40000 {
		t.Fatalf("decoded %d video frames, %d audio frames", d.videoFrames, d.audioFrames)
	}
	if d.duration < 900*time.Millisecond || d.duration > 1300*time.Millisecond {
		t.Errorf("duration %v (finalized file expected)", d.duration)
	}
	for _, ss := range [][]media.Sample{vs, as} {
		for i := 1; i < len(ss); i++ {
			if ss[i].PTS < ss[i-1].PTS {
				t.Fatalf("pts goes back at %d: %v < %v", i, ss[i].PTS, ss[i-1].PTS)
			}
		}
	}
	if as[len(as)-1].PTS > 1200*time.Millisecond || vs[len(vs)-1].PTS > 1200*time.Millisecond {
		t.Errorf("last pts %v / %v", as[len(as)-1].PTS, vs[len(vs)-1].PTS)
	}
}

func TestPauseResume(t *testing.T) {
	stream, fd := newStream(0, 1)
	f := avFormat(t, "audio/webm", false, true)
	file, ev := record(t, stream, Config{Format: f, AudioBitrate: 64000}, func(r *Recorder) {
		fd.run(300 * time.Millisecond)
		r.Pause()
		fd.run(500 * time.Millisecond)
		r.Resume()
		fd.run(300 * time.Millisecond)
	})
	_ = ev
	d := decode(t, file)
	as := d.samples[d.tracks[0].ID]
	last := as[len(as)-1].PTS
	if last > 750*time.Millisecond || last < 450*time.Millisecond {
		t.Fatalf("last audio pts %v: the pause should leave no gap", last)
	}
	if d.tracks[0].Channels != 1 {
		t.Errorf("channels %d", d.tracks[0].Channels)
	}
}

func TestTimeslice(t *testing.T) {
	stream, fd := newStream(1, 1)
	f := avFormat(t, "video/webm;codecs=vp8,opus", true, true)
	ev := newEvents()
	r, err := Start(stream, Config{Format: f, AudioBitrate: 64000, VideoBitrate: 500000, Timeslice: 100 * time.Millisecond}, ev.notify)
	if err != nil {
		t.Fatal(err)
	}
	var file []byte
	slices := 0
	done := make(chan struct{})
	go func() {
		fd.run(800 * time.Millisecond)
		close(done)
	}()
loop:
	for {
		select {
		case e := <-ev.ch:
			if e.Kind == EventData {
				b := r.Take()
				if len(b) > 0 {
					slices++
				}
				file = append(file, b...)
			}
		case <-done:
			break loop
		}
	}
	r.Stop()
	for e := range ev.ch {
		if e.Kind == EventStopped {
			break
		}
	}
	file = append(file, r.Take()...)
	if slices < 4 {
		t.Errorf("%d slices", slices)
	}
	d := decode(t, file)
	if d.duration != 0 {
		t.Errorf("a sliced recording is live, got duration %v", d.duration)
	}
	if d.videoFrames < 15 || d.audioFrames < 20000 {
		t.Errorf("decoded %d video, %d audio frames", d.videoFrames, d.audioFrames)
	}
}

func TestTrackChanges(t *testing.T) {
	stream, fd := newStream(1, 1)
	f := avFormat(t, "", true, true)
	ev := newEvents()
	r, err := Start(stream, Config{Format: f}, ev.notify)
	if err != nil {
		t.Fatal(err)
	}
	fd.run(50 * time.Millisecond)
	stream.RemoveTrack(stream.Tracks()[1])
	ev.waitFor(t, EventTracksRemoved)
	r.Stop()
	ev.waitFor(t, EventStopped)
	r.Wait()

	stream2, _ := newStream(1, 0)
	ev2 := newEvents()
	r2, err := Start(stream2, Config{Format: avFormat(t, "", true, false)}, ev2.notify)
	if err != nil {
		t.Fatal(err)
	}
	stream2.AddTrack(mstream.NewTrack(&fakeSource{kind: mstream.Audio, ch: 1}))
	ev2.waitFor(t, EventTracksAdded)
	r2.Abort()
	r2.Wait()

	// all tracks ending
	stream3, _ := newStream(1, 1)
	ev3 := newEvents()
	r3, err := Start(stream3, Config{Format: f}, ev3.notify)
	if err != nil {
		t.Fatal(err)
	}
	ts := stream3.Tracks()
	ts[0].Stop()
	time.Sleep(20 * time.Millisecond)
	if ev3.count(EventEnded) != 0 {
		t.Fatal("ended after the first track")
	}
	ts[1].Stop()
	ev3.waitFor(t, EventEnded)
	r3.Stop()
	ev3.waitFor(t, EventStopped)
	file := r3.Take()
	d := decode(t, file)
	if len(d.tracks) != 2 {
		t.Fatalf("empty recording tracks %+v", d.tracks)
	}
}

func TestPCM(t *testing.T) {
	stream, fd := newStream(0, 2)
	f := avFormat(t, "audio/webm;codecs=pcm", false, true)
	if f.DocType != "matroska" || f.MimeType != "audio/webm;codecs=pcm" {
		t.Fatalf("format %+v", f)
	}
	file, _ := record(t, stream, Config{Format: f}, func(r *Recorder) { fd.run(300 * time.Millisecond) })
	d := decode(t, file)
	if len(d.tracks) != 1 || d.tracks[0].Codec != media.CodecPCM || d.tracks[0].Channels != 2 {
		t.Fatalf("tracks %+v", d.tracks)
	}
	n := 0
	for _, s := range d.samples[d.tracks[0].ID] {
		n += len(s.Data) / 8
	}
	if n < 48000*25/100 || n > 48000*40/100 {
		t.Errorf("%d PCM frames for 300 ms", n)
	}
}

func TestBufferCap(t *testing.T) {
	stream, fd := newStream(0, 1)
	f := avFormat(t, "", false, true)
	ev := newEvents()
	r, err := Start(stream, Config{Format: f, MaxBuffered: 1000, AudioBitrate: 128000}, ev.notify)
	if err != nil {
		t.Fatal(err)
	}
	fd.run(300 * time.Millisecond)
	// EventData asked for a Take; nobody takes: past twice the cap the
	// recording fails
	ev.waitFor(t, EventData)
	e := ev.waitFor(t, EventError)
	if !errors.Is(e.Err, ErrBufferFull) {
		t.Fatalf("error %v", e.Err)
	}
	r.Stop()
	r.Wait()
}

func TestStartErrors(t *testing.T) {
	stream, _ := newStream(1, 1)
	if _, err := Start(stream, Config{Format: avFormat(t, "", false, true)}, nil); err == nil {
		t.Error("format without the video track accepted")
	}
	if _, err := Start(mstream.NewStream(), Config{}, nil); err == nil {
		t.Error("empty stream accepted")
	}
	if _, err := Start(nil, Config{}, nil); err == nil {
		t.Error("nil stream accepted")
	}
}

// TestOddMedia feeds chunks and frames the recorder must survive.
func TestOddMedia(t *testing.T) {
	stream, fd := newStream(1, 2)
	f := avFormat(t, "", true, true)
	file, _ := record(t, stream, Config{Format: f}, func(r *Recorder) {
		as, vs := fd.as, fd.vs
		now := time.Now()
		for _, c := range []*mstream.AudioChunk{
			{Data: make([]float32, 10), SampleRate: 0, Channels: 2},
			{Data: make([]float32, 11), SampleRate: 48000, Channels: 2, Captured: now},
			{Data: make([]float32, 960), SampleRate: 48000, Channels: 9},
			{Data: []float32{float32(math.NaN()), float32(math.Inf(1)), -5, 5}, SampleRate: 8000, Channels: 1, Captured: now},
			{Data: make([]float32, 6*480), SampleRate: 48000, Channels: 6, Captured: now.Add(time.Hour)},
			{Data: make([]float32, 1<<20), SampleRate: 96000, Channels: 2, Captured: now.Add(-time.Hour)},
			nil,
		} {
			as.DeliverAudio(c)
		}
		vs.DeliverVideo(&video.Frame{Width: 64, Height: 48}, now) // no planes
		vs.DeliverVideo(video.NewI420(17, 9), now)                // size change
		hb := video.NewI420(64, 48)
		hb.BitDepth = 10
		vs.DeliverVideo(hb, now)
		vs.DeliverVideo(nil, now)
		fd.run(100 * time.Millisecond)
	})
	decode(t, file)
}
