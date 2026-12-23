package mp4

import (
	"errors"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"browser/media"
)

// watchdog crashes the fuzz worker with all goroutine stacks when one
// input runs longer than d (hangs show up as crashers with a stack).
func watchdog(d time.Duration) func() {
	done := make(chan struct{})
	go func() {
		select {
		case <-done:
		case <-time.After(d):
			buf := make([]byte, 1<<20)
			n := runtime.Stack(buf, true)
			panic("fuzz input too slow:\n" + string(buf[:n]))
		}
	}()
	return func() { close(done) }
}

func addSeeds(f *testing.F, add func([]byte)) {
	m, _ := filepath.Glob("testdata/*.m*")
	for _, p := range m {
		b, err := os.ReadFile(p)
		if err != nil || len(b) == 0 {
			continue
		}
		add(b)
		add(b[:len(b)/3])
	}
}

func checkSample(t *testing.T, s media.Sample) {
	if len(s.Data) > media.MaxSampleSize {
		t.Fatalf("sample of %d bytes", len(s.Data))
	}
}

func drain(t *testing.T, d *Demuxer, max int) {
	errs := 0
	for i := 0; i < max; i++ {
		s, err := d.ReadSample()
		if err == io.EOF || errors.Is(err, media.ErrNeedMore) {
			return
		}
		if err != nil {
			if errs++; errs > 16 {
				return
			}
			continue
		}
		checkSample(t, s)
	}
}

func FuzzOpen(f *testing.F) {
	addSeeds(f, func(b []byte) { f.Add(b) })
	f.Fuzz(func(t *testing.T, data []byte) {
		defer watchdog(20 * time.Second)()
		for _, avail := range []int{len(data), len(data) / 2} {
			src := &memSource{b: data, avail: avail}
			d, err := Open(src)
			if err != nil {
				continue
			}
			if len(d.Tracks()) == 0 || len(d.Tracks()) > media.MaxTracks {
				t.Fatalf("%d tracks", len(d.Tracks()))
			}
			drain(t, d, 5000)
			_ = d.Seek(time.Duration(len(data)) * time.Millisecond)
			drain(t, d, 2000)
			_ = d.Seek(0)
			drain(t, d, 2000)
		}
	})
}

type fuzzSink struct {
	samples []media.Sample
	inits   int
}

func (s *fuzzSink) InitSegment(tr []media.Track, d time.Duration) error {
	s.inits++
	return nil
}

func (s *fuzzSink) Samples(x []media.Sample) error {
	s.samples = append(s.samples, x...)
	return nil
}

func FuzzSegmentParser(f *testing.F) {
	addSeeds(f, func(b []byte) { f.Add(b, int64(1)); f.Add(b, int64(7)) })
	f.Fuzz(func(t *testing.T, data []byte, seed int64) {
		defer watchdog(20 * time.Second)()
		whole := &fuzzSink{}
		pw := NewSegmentParser()
		errW := pw.Append(data, whole)

		chunked := &fuzzSink{}
		pc := NewSegmentParser()
		rng := rand.New(rand.NewSource(seed))
		var errC error
		for b := data; len(b) > 0 && errC == nil; {
			n := 1 + rng.Intn(64)
			if rng.Intn(4) == 0 {
				n = 1 + rng.Intn(4096)
			}
			n = min(n, len(b))
			errC = pc.Append(b[:n], chunked)
			b = b[n:]
		}
		if (errW == nil) != (errC == nil) {
			t.Fatalf("whole err %v, chunked err %v", errW, errC)
		}
		if errW != nil {
			// After an error the parser is reset by the SourceBuffer;
			// make sure that works too.
			pw.Reset()
			_ = pw.Append(data, whole)
			return
		}
		if whole.inits != chunked.inits || len(whole.samples) != len(chunked.samples) {
			t.Fatalf("whole %d inits %d samples, chunked %d inits %d samples", whole.inits, len(whole.samples), chunked.inits, len(chunked.samples))
		}
		for i := range whole.samples {
			checkSample(t, whole.samples[i])
			if sampleKey(whole.samples[i]) != sampleKey(chunked.samples[i]) || whole.samples[i].Key != chunked.samples[i].Key ||
				whole.samples[i].Duration != chunked.samples[i].Duration {
				t.Fatalf("sample %d differs between whole and chunked parsing", i)
			}
		}
	})
}

// FuzzBoxes exercises the box-level parsers directly.
func FuzzBoxes(f *testing.F) {
	addSeeds(f, func(b []byte) {
		it := boxIter{b: b}
		for it.next() {
			if it.typ == typMoov || it.typ == typMoof {
				f.Add(it.data)
			}
		}
	})
	initSeg := func() *movie {
		b, err := os.ReadFile("testdata/frag_sidx.mp4")
		if err != nil {
			return nil
		}
		it := boxIter{b: b}
		for it.next() {
			if it.typ == typMoov {
				mv, _ := parseMoov(it.data, false)
				return mv
			}
		}
		return nil
	}()
	f.Fuzz(func(t *testing.T, data []byte) {
		defer watchdog(20 * time.Second)()
		for _, qt := range []bool{false, true} {
			mv, err := parseMoov(data, qt)
			if err == nil {
				budget := MaxSamples
				for _, tr := range mv.tracks {
					tab, err := buildTable(tr, &budget, int64(len(data))+1<<16)
					if err == nil && len(tab) > len(data)+1<<16 {
						t.Fatalf("%d samples from %d bytes", len(tab), len(data))
					}
				}
			}
		}
		if initSeg != nil {
			for _, strict := range []bool{false, true} {
				s, err := parseMoof(data, 0, initSeg, strict)
				if err == nil {
					for i := 1; i < len(s); i++ {
						if s[i].off < s[i-1].off {
							t.Fatal("moof samples not sorted by offset")
						}
					}
				}
			}
		}
		for _, kind := range []media.TrackKind{media.KindVideo, media.KindAudio} {
			for _, typ := range []string{"avc1", "hvc1", "vp09", "av01", "mp4a", "Opus", "fLaC", "ipcm", "lpcm", "sowt", "encv", "enca"} {
				tr := &track{}
				tr.t.Kind = kind
				_ = parseSampleEntry(tr, fourcc(typ), data, kind == media.KindAudio)
			}
		}
		_ = applyEsds(&track{}, data)
		_, _, _, _ = opusHeadFromDOps(data)
		_, _ = flacStreamInfo(data)
		_, _, _, _ = parseASC(data)
		_, _ = parseColr(data)
		_, _, _ = parseVpcC(data)
		if len(data) >= 23 {
			_ = hevcCodecString("hvc1", data)
		}
		if len(data) >= 4 {
			_ = av1CodecString(data)
		}
		Sniff(data)
	})
}
