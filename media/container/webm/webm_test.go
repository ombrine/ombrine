package webm

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"browser/media"
)

type genOpts struct {
	unknownSegment bool
	unknownCluster bool
	noCues         bool
	cuesFront      bool
	clusters       int
}

// genFile builds a VP9 + Opus file: per cluster (1 s) 10 video frames
// (100 ms, the first a keyframe) and 50 audio frames (20 ms).
func genFile(o genOpts) ([]byte, []media.Sample) {
	if o.clusters == 0 {
		o.clusters = 3
	}
	var exp []media.Sample
	info := M(idInfo, U(idTimestampScale, 1000000), Fl(idDuration, float64(o.clusters*1000)), Str(0x4D80, "test"))
	tracks := M(idTracks,
		M(idTrackEntry, U(idTrackNumber, 1), U(idTrackType, 1), Str(idCodecID, "V_VP9"), U(idDefaultDuration, 100000000),
			M(idVideo, U(idPixelWidth, 320), U(idPixelHeight, 240), U(idDisplayWidth, 640), U(idDisplayHeight, 240),
				M(idColour, U(idMatrixCoefficients, 1), U(idRange, 2), U(idPrimaries, 1), U(idTransferCharacteristics, 1)))),
		opusTrack(2))
	var clusters [][]byte
	for c := 0; c < o.clusters; c++ {
		ts := int64(c * 1000)
		kids := [][]byte{U(idTimestamp, uint64(ts))}
		a := 0
		for v := 0; v < 10; v++ {
			flags := byte(0)
			if v == 0 {
				flags = 0x80
			}
			data := []byte(fmt.Sprintf("v%d.%d", c, v))
			kids = append(kids, simpleBlock(1, int16(v*100), flags, data))
			exp = append(exp, media.Sample{Track: 1, PTS: time.Duration(ts+int64(v*100)) * time.Millisecond, Duration: 100 * time.Millisecond, Key: v == 0, Data: data})
			for ; a < (v+1)*5; a++ {
				data := []byte(fmt.Sprintf("\xf8a%d.%d", c, a)) // Opus TOC: CELT 20 ms, 1 frame
				kids = append(kids, simpleBlock(2, int16(a*20), 0x80, data))
				exp = append(exp, media.Sample{Track: 2, PTS: time.Duration(ts+int64(a*20)) * time.Millisecond, Duration: 20 * time.Millisecond, Key: true, Data: data})
			}
		}
		if o.unknownCluster {
			clusters = append(clusters, MU(idCluster, kids...))
		} else {
			clusters = append(clusters, M(idCluster, kids...))
		}
	}
	for i := range exp {
		exp[i].DTS = exp[i].PTS
	}
	// Layout: SeekHead (fixed size), Info, Tracks, [Cues], Clusters, [Cues].
	seekHead := func(cuesPos int) []byte {
		return M(idSeekHead, M(idSeek, M(idSeekID, encID(idCues)), cat(encID(idSeekPosition), []byte{0x88}, []byte{0, 0, 0, 0, byte(cuesPos >> 24), byte(cuesPos >> 16), byte(cuesPos >> 8), byte(cuesPos)})))
	}
	cues := func(first int) []byte {
		var pts [][]byte
		off := first
		for c := range clusters {
			pts = append(pts, M(idCuePoint, U(idCueTime, uint64(c*1000)), M(idCueTrackPositions, U(idCueTrack, 1), U(idCueClusterPosition, uint64(off)))))
			off += len(clusters[c])
		}
		return M(idCues, pts...)
	}
	head := len(seekHead(0)) + len(info) + len(tracks)
	var body []byte
	switch {
	case o.noCues:
		body = cat(M(idVoid, make([]byte, len(seekHead(0))-2)), info, tracks, cat(clusters...))
	case o.cuesFront:
		// cue size does not depend on the offsets as long as they fit the same width; iterate
		cl := cues(head)
		cl = cues(head + len(cl))
		body = cat(seekHead(head), info, tracks, cl, cat(clusters...))
	default:
		cl := cat(clusters...)
		body = cat(seekHead(head+len(cl)), info, tracks, cl, cues(head))
	}
	var seg []byte
	if o.unknownSegment {
		seg = MU(idSegment, body)
	} else {
		seg = M(idSegment, body)
	}
	return cat(ebmlHeader("webm"), seg), exp
}

func sameSamples(t *testing.T, got, want []media.Sample) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %d samples, want %d", len(got), len(want))
	}
	for i := range got {
		g, w := got[i], want[i]
		if g.Track != w.Track || g.PTS != w.PTS || g.DTS != w.DTS || g.Duration != w.Duration || g.Key != w.Key || !bytes.Equal(g.Data, w.Data) || g.DiscardPadding != w.DiscardPadding {
			t.Fatalf("sample %d: got %+v (%q), want %+v (%q)", i, g, g.Data, w, w.Data)
		}
	}
}

func readAll(t *testing.T, d *Demuxer) []media.Sample {
	t.Helper()
	var out []media.Sample
	for i := 0; i < 1e6; i++ {
		s, err := d.ReadSample()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatalf("ReadSample: %v", err)
		}
		out = append(out, s)
	}
	t.Fatal("no EOF")
	return nil
}

func TestOpenAndRead(t *testing.T) {
	for _, o := range []genOpts{{}, {unknownSegment: true}, {unknownCluster: true}, {unknownCluster: true, unknownSegment: true}, {noCues: true}, {cuesFront: true}} {
		t.Run(fmt.Sprintf("%+v", o), func(t *testing.T) {
			file, exp := genFile(o)
			d, err := Open(newMem(file))
			if err != nil {
				t.Fatal(err)
			}
			if d.Duration() != 3*time.Second {
				t.Errorf("duration %v", d.Duration())
			}
			tr := d.Tracks()
			if len(tr) != 2 {
				t.Fatalf("tracks %+v", tr)
			}
			v, a := tr[0], tr[1]
			if v.Codec != media.CodecVP9 || v.Kind != media.KindVideo || v.Width != 320 || v.Height != 240 || v.DisplayWidth != 640 || v.DisplayHeight != 240 ||
				v.Color != (media.ColorInfo{Matrix: 1, Primaries: 1, Transfer: 1, FullRange: true}) || v.Duration != 3*time.Second {
				t.Errorf("video track %+v", v)
			}
			if a.Codec != media.CodecOpus || a.Kind != media.KindAudio || a.SampleRate != 48000 || a.Channels != 2 || string(a.Config[:8]) != "OpusHead" ||
				a.CodecDelay != 6500*time.Microsecond || a.SeekPreRoll != 80*time.Millisecond {
				t.Errorf("audio track %+v", a)
			}
			sameSamples(t, readAll(t, d), exp)
			if o.noCues == (d.cuesState == 1) {
				t.Errorf("cues state %d", d.cuesState)
			}
		})
	}
}

func TestSeek(t *testing.T) {
	for _, o := range []genOpts{{}, {noCues: true}, {noCues: true, unknownCluster: true}, {cuesFront: true}, {unknownCluster: true}} {
		t.Run(fmt.Sprintf("%+v", o), func(t *testing.T) {
			file, exp := genFile(o)
			d, err := Open(newMem(file))
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				t     time.Duration
				first time.Duration
			}{{1500 * time.Millisecond, time.Second}, {2 * time.Second, 2 * time.Second}, {999 * time.Millisecond, 0},
				{10 * time.Second, 2 * time.Second}, {0, 0}, {1001 * time.Millisecond, time.Second}} {
				if err := d.Seek(tc.t); err != nil {
					t.Fatal(err)
				}
				s, err := d.ReadSample()
				if err != nil {
					t.Fatal(err)
				}
				if s.PTS != tc.first || !s.Key || s.Track != 1 {
					t.Errorf("seek %v: first sample %+v", tc.t, s)
				}
				// the rest follows in file order
				i := 0
				for exp[i].PTS != s.PTS || exp[i].Track != 1 {
					i++
				}
				rest := readAll(t, d)
				sameSamples(t, rest, exp[i+1:])
			}
		})
	}
}

// TestProgressive feeds the file in small steps: the demuxer returns
// ErrNeedMore and then continues with identical output.
func TestProgressive(t *testing.T) {
	for _, o := range []genOpts{{}, {unknownCluster: true, unknownSegment: true, noCues: true}, {cuesFront: true}} {
		file, exp := genFile(o)
		src := &memSource{b: file}
		var d *Demuxer
		var got []media.Sample
		for n := 0; n <= len(file); n += 7 {
			src.setAvail(n)
			if d == nil {
				var err error
				d, err = Open(src)
				if errors.Is(err, media.ErrNeedMore) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			for {
				s, err := d.ReadSample()
				if errors.Is(err, media.ErrNeedMore) {
					break
				}
				if err == io.EOF {
					if n < len(file) && !o.unknownSegment {
						t.Fatalf("EOF at %d/%d", n, len(file))
					}
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, s)
			}
		}
		src.setAvail(len(file))
		got = append(got, readAll(t, d)...)
		sameSamples(t, got, exp)
	}
}

func segmentSamples(t *testing.T, file []byte, chunk func(i int) int) *collector {
	t.Helper()
	p := NewSegmentParser()
	c := &collector{}
	for i, off := 0, 0; off < len(file); i++ {
		n := min(chunk(i), len(file)-off)
		if err := p.Append(file[off:off+n], c); err != nil {
			t.Fatalf("Append at %d: %v", off, err)
		}
		off += n
	}
	return c
}

func TestSegmentParser(t *testing.T) {
	for _, o := range []genOpts{{}, {unknownCluster: true, unknownSegment: true}, {cuesFront: true}} {
		file, exp := genFile(o)
		for _, ch := range []func(int) int{
			func(int) int { return len(file) },
			func(int) int { return 1 },
			func(i int) int { return 1 + i*7919%97 },
		} {
			c := segmentSamples(t, file, ch)
			if c.inits != 1 || len(c.tracks) != 2 || c.dur != int64(3*time.Second) {
				t.Fatalf("init %d %+v %v", c.inits, c.tracks, c.dur)
			}
			sameSamples(t, c.samples, exp)
		}
	}
}

// TestSegmentIncremental checks that blocks of an unknown-size cluster
// are delivered as soon as each is complete.
func TestSegmentIncremental(t *testing.T) {
	init := cat(ebmlHeader("webm"), MU(idSegment), M(idInfo, U(idTimestampScale, 1000000)), M(idTracks, videoTrack(1, "V_VP8", 16, 16)))
	p := NewSegmentParser()
	c := &collector{}
	if err := p.Append(init, c); err != nil || c.inits != 1 {
		t.Fatal(err, c.inits)
	}
	if err := p.Append(cat(MU(idCluster), U(idTimestamp, 5)), c); err != nil {
		t.Fatal(err)
	}
	b1 := simpleBlock(1, 0, 0x80, []byte("frame1"))
	if err := p.Append(b1[:len(b1)-1], c); err != nil || len(c.samples) != 0 {
		t.Fatal(err, len(c.samples))
	}
	if err := p.Append(b1[len(b1)-1:], c); err != nil || len(c.samples) != 1 || c.samples[0].PTS != 5*time.Millisecond {
		t.Fatal(err, c.samples)
	}
	// Reset drops the partial block but keeps the tracks; a new cluster parses.
	b2 := simpleBlock(1, 1, 0, []byte("frame2"))
	if err := p.Append(b2[:4], c); err != nil {
		t.Fatal(err)
	}
	p.Reset()
	if err := p.Append(M(idCluster, U(idTimestamp, 100), b2), c); err != nil || len(c.samples) != 2 || c.samples[1].PTS != 101*time.Millisecond || c.samples[1].Key {
		t.Fatal(err, c.samples)
	}
	// Cues and Tags between clusters are skipped, a new init segment replaces the tracks.
	if err := p.Append(cat(M(idCues, M(idCuePoint)), M(idTags), ebmlHeader("webm"), MU(idSegment), M(idTracks, videoTrack(3, "V_AV1", 16, 16)),
		MU(idCluster, U(idTimestamp, 0), simpleBlock(3, 2, 0x80, []byte("x")), simpleBlock(1, 2, 0x80, []byte("dropped")))), c); err != nil {
		t.Fatal(err)
	}
	if c.inits != 2 || c.tracks[0].ID != 3 || len(c.samples) != 3 || c.samples[2].Track != 3 {
		t.Fatalf("%d %+v %+v", c.inits, c.tracks, c.samples)
	}
}

func TestSegmentErrors(t *testing.T) {
	for name, b := range map[string][]byte{
		"no header":       M(idCluster, U(idTimestamp, 0)),
		"cluster first":   cat(ebmlHeader("webm"), MU(idSegment), MU(idCluster)),
		"bad doctype":     ebmlHeader("foo"),
		"unknown info":    cat(ebmlHeader("webm"), MU(idSegment), MU(idInfo)),
		"block before ts": cat(ebmlHeader("webm"), MU(idSegment), M(idTracks, videoTrack(1, "V_VP8", 16, 16)), MU(idCluster, simpleBlock(1, 0, 0x80, []byte("x")))),
		"child too big":   cat(ebmlHeader("webm"), MU(idSegment), M(idTracks, videoTrack(1, "V_VP8", 16, 16)), cat(encID(idCluster), encSize(4), U(idTimestamp, 0), U(idTimestamp, 1))),
	} {
		p := NewSegmentParser()
		if err := p.Append(b, &collector{}); err == nil {
			t.Errorf("%s: no error", name)
		} else if err2 := p.Append([]byte{0}, &collector{}); err2 == nil {
			t.Errorf("%s: parser not failed after error", name)
		}
	}
}

func TestLacing(t *testing.T) {
	frames := [][]byte{[]byte("aaaa"), bytes.Repeat([]byte("b"), 300), []byte(""), []byte("cc")}
	// Xiph
	xiph := []byte{3, 4, 255, 45, 0}
	// EBML: 4 (0x84), then deltas +296 (2-byte signed: bias 8191), -300
	d1, d2 := 296+8191, -300+8191
	ebml := []byte{3, 0x84, 0x40 | byte(d1>>8), byte(d1), 0x40 | byte(d2>>8), byte(d2)}
	payload := cat(frames...)
	for name, tc := range map[string]struct {
		lacing int
		b      []byte
	}{"xiph": {1, cat(xiph, payload)}, "ebml": {3, cat(ebml, payload)}} {
		got, err := splitLaces(tc.b, tc.lacing)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(got) != 4 {
			t.Fatalf("%s: %d frames", name, len(got))
		}
		for i := range got {
			if !bytes.Equal(got[i], frames[i]) {
				t.Fatalf("%s frame %d: %q", name, i, got[i])
			}
			if cap(got[i]) != len(got[i]) {
				t.Fatalf("%s frame %d: cap not clamped", name, i)
			}
		}
	}
	got, err := splitLaces(cat([]byte{2}, []byte("abcdefghi")), 2)
	if err != nil || len(got) != 3 || string(got[2]) != "ghi" {
		t.Fatal(got, err)
	}
	for _, bad := range []struct {
		lacing int
		b      []byte
	}{{2, []byte{1, 1, 2, 3}}, {1, []byte{1, 255}}, {1, []byte{1, 9, 1}}, {3, []byte{2, 0x81, 0x40}}, {3, []byte{1, 0x85, 1}}, {1, nil}} {
		if _, err := splitLaces(bad.b, bad.lacing); err == nil {
			t.Errorf("%v: no error", bad)
		}
	}
}

// TestBlockTiming covers laced blocks with DefaultDuration, BlockGroups
// (BlockDuration, ReferenceBlock, DiscardPadding), header stripping and
// TrackTimestampScale.
func TestBlockTiming(t *testing.T) {
	tracks := M(idTracks,
		M(idTrackEntry, U(idTrackNumber, 1), U(idTrackType, 2), Str(idCodecID, "A_VORBIS"), M(idCodecPrivate, []byte{2, 1, 1, 'x', 'y', 'z'}),
			U(idDefaultDuration, 10000000), M(idAudio, Fl(idSamplingFrequency, 44100), U(idChannels, 1))),
		M(idTrackEntry, U(idTrackNumber, 2), U(idTrackType, 1), Str(idCodecID, "V_MPEG4/ISO/AVC"), M(idCodecPrivate, []byte{1, 0x64, 0, 0x1f, 0xff}),
			M(idContentEncodings, M(idContentEncoding, M(idContentCompression, U(idContentCompAlgo, 3), M(idContentCompSettings, []byte{0, 0, 0, 1})))),
			M(idVideo, U(idPixelWidth, 64), U(idPixelHeight, 48))),
		M(idTrackEntry, U(idTrackNumber, 3), U(idTrackType, 2), Str(idCodecID, "A_AAC/MPEG4/LC/SBR"), Fl(idTrackTimestampScale, 2),
			M(idAudio, Fl(idSamplingFrequency, 24000), Fl(idOutputSamplingFrequency, 48000), U(idChannels, 2))),
		M(idTrackEntry, U(idTrackNumber, 4), U(idTrackType, 2), Str(idCodecID, "A_AC3")),
		M(idTrackEntry, U(idTrackNumber, 5), U(idTrackType, 2), Str(idCodecID, "A_PCM/INT/LIT"), M(idAudio, U(idChannels, 2), U(idBitDepth, 16))),
		M(idTrackEntry, U(idTrackNumber, 6), U(idTrackType, 1), Str(idCodecID, "V_VP8"),
			M(idContentEncodings, M(idContentEncoding, U(idContentEncodingType, 1), M(idContentEncryption, U(0x47E1, 5))))),
	)
	cl := M(idCluster, U(idTimestamp, 1000),
		simpleBlock(1, 10, 0x80|0x04, []byte("\x02abc")), // fixed lacing, 3 frames
		blockGroup(2, 5, []byte("NAL"), U(idBlockDuration, 40), U(idReferenceBlock, 0)),
		blockGroup(2, 45, []byte("KEY"), U(idBlockDuration, 40)),
		blockGroup(3, 7, []byte("aac"), U(idBlockDuration, 20), U(idDiscardPadding, 1234)),
		simpleBlock(4, 0, 0x80, []byte("ac3")),
		simpleBlock(6, 0, 0x80, []byte("enc")),
	)
	file := cat(ebmlHeader("matroska"), M(idSegment, M(idInfo, U(idTimestampScale, 1000000)), tracks, cl))
	d, err := Open(newMem(file))
	if err != nil {
		t.Fatal(err)
	}
	tr := d.Tracks()
	if len(tr) != 6 || tr[3].Codec != "" || tr[3].Kind != media.KindAudio || tr[3].ID != 4 {
		t.Fatalf("tracks: %+v", tr)
	}
	tr = append(tr[:3], tr[4:]...)
	if tr[1].CodecString != "avc1.64001f" || tr[1].Codec != media.CodecH264 {
		t.Errorf("avc track %+v", tr[1])
	}
	// SBR: AOT 5, core 24000 (idx 6), 2 ch, ext 48000 (idx 3), AOT 2, GA 000
	if want := []byte{0x2B, 0x11, 0x88, 0x00}; !bytes.Equal(tr[2].Config, want) || tr[2].SampleRate != 48000 || tr[2].CodecString != "mp4a.40.5" {
		t.Errorf("aac track %+v %x", tr[2], tr[2].Config)
	}
	if tr[3].Codec != media.CodecPCM || tr[3].BitsPerSample != 16 || len(tr[3].Config) != 12 {
		t.Errorf("pcm track %+v", tr[3])
	}
	if !tr[4].Encrypted || tr[4].Codec != media.CodecVP8 {
		t.Errorf("encrypted track %+v", tr[4])
	}
	got := readAll(t, d)
	ms := time.Millisecond
	want := []media.Sample{
		{Track: 1, PTS: 1010 * ms, Duration: 10 * ms, Key: true, Data: []byte("a")},
		{Track: 1, PTS: 1020 * ms, Duration: 10 * ms, Key: true, Data: []byte("b")},
		{Track: 1, PTS: 1030 * ms, Duration: 10 * ms, Key: true, Data: []byte("c")},
		{Track: 2, PTS: 1005 * ms, Duration: 40 * ms, Key: false, Data: []byte("\x00\x00\x00\x01NAL")},
		{Track: 2, PTS: 1045 * ms, Duration: 40 * ms, Key: true, Data: []byte("\x00\x00\x00\x01KEY")},
		{Track: 3, PTS: 2014 * ms, Duration: 40 * ms, Key: true, Data: []byte("aac"), DiscardPadding: 1234},
		{Track: 4, PTS: 1000 * ms, Key: true, Data: []byte("ac3")},
		{Track: 6, PTS: 1000 * ms, Key: true, Data: []byte("enc")},
	}
	for i := range want {
		want[i].DTS = want[i].PTS
	}
	sameSamples(t, got, want)
}

func TestSniff(t *testing.T) {
	file, _ := genFile(genOpts{})
	for n, want := range map[int]bool{len(file): true, 40: true, 30: true, 4: false} {
		if Sniff(file[:n]) != want {
			t.Errorf("Sniff(%d bytes) != %v", n, want)
		}
	}
	if Sniff(ebmlHeader("foo")) || !Sniff(ebmlHeader("matroska")) || Sniff([]byte("RIFF....WAVE")) {
		t.Error("Sniff doctype")
	}
	if media.ContainerForMIME("video/webm") == nil || media.ContainerForMIME("audio/x-matroska") == nil {
		t.Error("not registered")
	}
}

func TestOpenErrors(t *testing.T) {
	file, _ := genFile(genOpts{})
	for name, b := range map[string][]byte{
		"empty":       nil,
		"doctype":     cat(ebmlHeader("avi"), M(idSegment)),
		"no tracks":   cat(ebmlHeader("webm"), M(idSegment, M(idInfo))),
		"truncated":   file[:60],
		"readversion": cat(M(idEBML, Str(idDocType, "webm"), U(idDocTypeReadVersion, 5)), M(idSegment)),
	} {
		if _, err := Open(newMem(b)); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// TestSegmentLargeElementByteWise: a 2 MB block fed one byte at a time
// must not be quadratic.
func TestSegmentLargeElementByteWise(t *testing.T) {
	big := make([]byte, 2<<20)
	file := cat(ebmlHeader("webm"), MU(idSegment), M(idTracks, videoTrack(1, "V_VP9", 16, 16)),
		MU(idCluster, U(idTimestamp, 0), simpleBlock(1, 0, 0x80, big)))
	start := time.Now()
	c := segmentSamples(t, file, func(int) int { return 1 })
	if len(c.samples) != 1 || len(c.samples[0].Data) != len(big) {
		t.Fatalf("%d samples", len(c.samples))
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("took %v", d)
	}
}

func TestOpusDuration(t *testing.T) {
	ms := time.Millisecond
	for _, tc := range []struct {
		p    []byte
		want time.Duration
	}{{[]byte{0xF8}, 20 * ms}, {[]byte{0x08}, 20 * ms}, {[]byte{0x19}, 120 * ms}, {[]byte{0x83, 0x03}, 7500 * time.Microsecond},
		{[]byte{0x1B, 0x03}, 0}, {[]byte{0x03}, 0}, {nil, 0}, {[]byte{0x6B, 0x06}, 120 * ms}} {
		if got := opusDuration(tc.p); got != tc.want {
			t.Errorf("%x: %v, want %v", tc.p, got, tc.want)
		}
	}
}
