package webm

import (
	"errors"
	"io"
	"testing"
	"time"

	"browser/media"
)

func seedInputs() [][]byte {
	var out [][]byte
	for _, o := range []genOpts{{clusters: 1}, {unknownCluster: true, unknownSegment: true, clusters: 2}, {cuesFront: true, clusters: 2}, {noCues: true, clusters: 1}} {
		b, _ := genFile(o)
		out = append(out, b)
	}
	tracks := M(idTracks,
		M(idTrackEntry, U(idTrackNumber, 1), U(idTrackType, 2), Str(idCodecID, "A_VORBIS"), U(idDefaultDuration, 10000000)),
		M(idTrackEntry, U(idTrackNumber, 2), U(idTrackType, 1), Str(idCodecID, "V_MPEG4/ISO/AVC"),
			M(idContentEncodings, M(idContentEncoding, M(idContentCompression, U(idContentCompAlgo, 3), M(idContentCompSettings, []byte{0, 0, 0, 1}))))),
		M(idTrackEntry, U(idTrackNumber, 3), U(idTrackType, 2), Str(idCodecID, "A_AAC/MPEG4/LC/SBR"), Fl(idTrackTimestampScale, 2),
			M(idAudio, Fl(idSamplingFrequency, 24000), U(idChannels, 2))))
	out = append(out, cat(ebmlHeader("matroska"), MU(idSegment, M(idInfo, U(idTimestampScale, 1000)), tracks,
		MU(idCluster, U(idTimestamp, 7),
			simpleBlock(1, 10, 0x80|0x02, []byte("\x02\x01\x02abcdef")),
			simpleBlock(1, 11, 0x80|0x06, []byte("\x02\x81\x40\x01abc")),
			simpleBlock(1, 12, 0x80|0x04, []byte("\x02abc")),
			blockGroup(2, 5, []byte("NAL"), U(idBlockDuration, 40), U(idReferenceBlock, 0)),
			blockGroup(3, 7, []byte("aac"), U(idBlockDuration, 20), U(idDiscardPadding, 1234))),
		M(idCues, M(idCuePoint, U(idCueTime, 7), M(idCueTrackPositions, U(idCueTrack, 2), U(idCueClusterPosition, 0)))))))
	return out
}

func fuzzSeeds(f *testing.F) {
	for _, b := range seedInputs() {
		f.Add(b)
	}
}

// FuzzOpen: Open + ReadSample + Seek on a complete source must not panic
// or loop; a progressively downloading source must give the same samples.
func FuzzOpen(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(fuzzOpen)
}

func fuzzOpen(t *testing.T, b []byte) {
	{
		if len(b) > 1<<20 {
			return
		}
		d, err := Open(newMem(b))
		if err != nil {
			return
		}
		_ = d.Tracks()
		var all []media.Sample
		var endErr error
		for i := 0; ; i++ {
			if i > 4*len(b)+16 {
				t.Fatal("too many samples")
			}
			s, err := d.ReadSample()
			if err != nil {
				endErr = err
				break
			}
			if len(s.Data) > media.MaxSampleSize {
				t.Fatal("oversized sample")
			}
			all = append(all, s)
		}
		if errors.Is(endErr, media.ErrNeedMore) {
			t.Fatal("ErrNeedMore from a complete source")
		}
		for _, st := range []time.Duration{0, time.Second, 5 * time.Second, 1 << 40} {
			if d.Seek(st) != nil {
				break
			}
			for i := 0; i < 64; i++ {
				if _, err := d.ReadSample(); err != nil {
					break
				}
			}
		}
		// progressive: same samples (up to the same terminal error)
		step := 1 + len(b)/37
		src := &memSource{b: b}
		var pd *Demuxer
		var got []media.Sample
		for n := 0; ; n += step {
			src.setAvail(n)
			if pd == nil {
				pd, err = Open(src)
				if errors.Is(err, media.ErrNeedMore) {
					continue
				}
				if err != nil {
					return // different Info/Tracks visibility can legitimately fail
				}
			}
			for len(got) <= len(all) {
				s, err := pd.ReadSample()
				if err != nil {
					if errors.Is(err, media.ErrNeedMore) && n < len(b) {
						break
					}
					if len(got) != len(all) {
						t.Fatalf("progressive: %d samples then %v; complete: %d then %v", len(got), err, len(all), endErr)
					}
					return
				}
				if len(got) == len(all) {
					t.Fatalf("progressive: extra samples")
				}
				w := all[len(got)]
				if s.PTS != w.PTS || s.Track != w.Track || string(s.Data) != string(w.Data) || s.Key != w.Key {
					t.Fatalf("progressive sample %d differs", len(got))
				}
				got = append(got, s)
			}
			if n >= len(b) {
				return
			}
		}
	}
}

type fuzzSink struct {
	events []string
}

func (s *fuzzSink) InitSegment(t []media.Track, d time.Duration) error {
	s.events = append(s.events, "init")
	return nil
}

func (s *fuzzSink) Samples(smp []media.Sample) error {
	for _, x := range smp {
		if len(x.Data) > media.MaxSampleSize {
			panic("oversized sample")
		}
		s.events = append(s.events, x.PTS.String()+"/"+string(rune('0'+x.Track%10))+"/"+string(x.Data))
	}
	return nil
}

// FuzzSegmentParser: whole-buffer and randomly chunked appends produce
// the same events and the same failure.
func FuzzSegmentParser(f *testing.F) {
	fuzzSeeds(f)
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) > 1<<20 || len(b) < 1 {
			return
		}
		seed := b[0]
		b = b[1:]
		whole := &fuzzSink{}
		p := NewSegmentParser()
		werr := p.Append(b, whole)
		chunked := &fuzzSink{}
		q := NewSegmentParser()
		var cerr error
		x := uint32(seed) | 1
		for off := 0; off < len(b) && cerr == nil; {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			n := min(len(b)-off, 1+int(x%64))
			cerr = q.Append(b[off:off+n], chunked)
			off += n
		}
		if (werr == nil) != (cerr == nil) {
			t.Fatalf("whole err %v, chunked err %v", werr, cerr)
		}
		if len(whole.events) != len(chunked.events) {
			t.Fatalf("whole %d events, chunked %d", len(whole.events), len(chunked.events))
		}
		for i := range whole.events {
			if whole.events[i] != chunked.events[i] {
				t.Fatalf("event %d: %q vs %q", i, whole.events[i], chunked.events[i])
			}
		}
		if len(q.buf)-q.off > maxTracksSize+16 {
			t.Fatal("buffer not bounded")
		}
		q.Reset()
		_ = q.Append(b, &fuzzSink{})
	})
}

// FuzzLacing: lace splitting never panics and frames tile the payload.
func FuzzLacing(f *testing.F) {
	f.Add([]byte{1, 3, 4, 255, 45, 0, 'a', 'b'})
	f.Add([]byte{3, 3, 0x84, 0x61, 0x27, 0x5e, 0xd3, 'x'})
	f.Add([]byte{2, 2, 'a', 'b', 'c'})
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 1 {
			return
		}
		frames, err := splitLaces(b[1:], int(b[0]&3))
		if err != nil {
			return
		}
		total := 0
		for _, fr := range frames {
			if cap(fr) != len(fr) {
				t.Fatal("frame capacity not clamped")
			}
			total += len(fr)
		}
		if total > len(b) || len(frames) > 256 {
			t.Fatal("frames exceed payload")
		}
		// the same payload through parseBlock with a track table
		h := &header{maxSizeLen: 8, tsScale: defaultTSScale, tracks: []*trackInfo{{number: 1, scale: 1, defaultDur: 1000, t: media.Track{ID: 1, Kind: media.KindAudio}}}}
		blk := append([]byte{0x81, 0, 1, b[0] << 1}, b[1:]...)
		out, err := h.parseBlock(blk, nil, 5, nil)
		if err == nil && len(out) != len(frames) {
			t.Fatal("parseBlock frame count")
		}
	})
}

// FuzzEBML: header element parsers on arbitrary bytes.
func FuzzEBML(f *testing.F) {
	b, _ := genFile(genOpts{clusters: 1})
	f.Add(b)
	f.Add(M(idTracks, opusTrack(2), videoTrack(1, "V_AV1", 10, 10)))
	f.Add(M(idCues, M(idCuePoint, U(idCueTime, 1), M(idCueTrackPositions, U(idCueTrack, 1), U(idCueClusterPosition, 5)))))
	f.Fuzz(func(t *testing.T, b []byte) {
		Sniff(b)
		_, _ = parseEBMLHeader(b)
		h := &header{maxSizeLen: 8, tsScale: defaultTSScale}
		_ = parseInfo(b, h)
		_ = parseTracks(b, h)
		_ = h.publicTracks()
		_, _ = parseCues(b, h.tsScale)
		parseSeekHead(b, map[uint32]int64{})
		_, _, _ = parseBlockGroup(b)
		var walk func(b []byte, depth int)
		walk = func(b []byte, depth int) {
			it := elemIter{b: b}
			for i := 0; i < 1000; i++ {
				_, d, ok := it.next()
				if !ok {
					return
				}
				getUint(d)
				getInt(d)
				getFloat(d)
				getString(d)
				if depth < 6 {
					walk(d, depth+1)
				}
			}
		}
		walk(b, 0)
		for off := 0; off < len(b) && off < 64; off++ {
			readHeaderBytes(b[off:], 8)
		}
		_, _ = io.Discard.Write(b)
	})
}
