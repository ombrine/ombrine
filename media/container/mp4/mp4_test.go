package mp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"browser/media"
	"browser/media/codec/audio/pcm"
)

func readTestdata(t testing.TB, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func openTestdata(t *testing.T, name string) *Demuxer {
	t.Helper()
	d, err := Open(newMem(readTestdata(t, name)))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return d
}

func TestRegistered(t *testing.T) {
	for _, m := range []string{"video/mp4", "audio/mp4", "audio/x-m4a", "video/x-m4v"} {
		if f := media.ContainerForMIME(m); f == nil || f.Name != "mp4" {
			t.Errorf("%s not registered", m)
		}
	}
	f := media.ContainerForMIME("video/mp4")
	d, err := f.Open(newMem([]byte("not an mp4 file at all")))
	if err == nil || d != nil {
		t.Errorf("Open(garbage) = %v, %v; want nil interface and an error", d, err)
	}
}

func TestSniff(t *testing.T) {
	for _, n := range []string{"h264_aac_moovend.mp4", "vp9_opus.mp4", "frag_sidx.mp4", "pcm_sowt_short.mov", "dash_v.mp4"} {
		if !Sniff(readTestdata(t, n)[:64]) {
			t.Errorf("Sniff(%s) = false", n)
		}
	}
	neg := [][]byte{
		nil,
		[]byte("\x1aE\xdf\xa3\x9fB\x86\x81\x01B\xf7\x81"), // WebM
		[]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmif1miaf"),
		[]byte("ID3\x04\x00\x00\x00\x00\x00\x00"),
		[]byte("\x00\x00\x00\x04ftyp"),
	}
	for _, b := range neg {
		if Sniff(b) {
			t.Errorf("Sniff(%q) = true", b)
		}
	}
	if !Sniff([]byte("\x00\x00\x00\x1cftypavif\x00\x00\x00\x00avifmp42iso8")) {
		t.Error("avif major brand with mp42 compatible brand should sniff as mp4")
	}
	qt := append([]byte("\x00\x00\x00\x08wide\x00\x00\x00\x10mdat"), make([]byte, 8)...)
	if !Sniff(qt) {
		t.Error("QuickTime wide+mdat not sniffed")
	}
}

func TestTrackInfo(t *testing.T) {
	type want struct {
		file  string
		codec []string
		cs    []string
	}
	for _, w := range []want{
		{"h264_aac_moovend.mp4", []string{"h264", "aac"}, []string{"avc1.4D400A", "mp4a.40.2"}},
		{"vp9_opus.mp4", []string{"vp9", "opus"}, []string{"vp09.00.10.08", "opus"}},
		{"av1_flac.mp4", []string{"av1", "flac"}, []string{"av01.0.00M.08", "flac"}},
		{"hevc.mp4", []string{"hevc"}, nil},
		// empty av1C (FFmpeg empty_moov): the AV1 track must still be there
		{"av1_aac_emptymoov.mp4", []string{"av1", "aac"}, []string{"av01", "mp4a.40.2"}},
		{"mp3_m4a.mp4", []string{"mp3"}, []string{"mp4a.69"}},
		{"pcm_sowt_short.mov", []string{"pcm"}, nil},
		{"pcm_ipcm_short.mp4", []string{"pcm"}, nil},
	} {
		d := openTestdata(t, w.file)
		tr := d.Tracks()
		if len(tr) != len(w.codec) {
			t.Errorf("%s: %d tracks", w.file, len(tr))
			continue
		}
		for i := range tr {
			if tr[i].Codec != w.codec[i] {
				t.Errorf("%s: track %d codec %q want %q", w.file, i, tr[i].Codec, w.codec[i])
			}
			if w.cs != nil && tr[i].CodecString != w.cs[i] {
				t.Errorf("%s: track %d codec string %q want %q", w.file, i, tr[i].CodecString, w.cs[i])
			}
		}
		if d.Duration() <= 0 {
			t.Errorf("%s: duration %v", w.file, d.Duration())
		}
	}

	op := openTestdata(t, "vp9_opus.mp4").Tracks()[1]
	if !bytes.HasPrefix(op.Config, []byte("OpusHead\x01")) || len(op.Config) != 19 || op.Channels != 1 ||
		op.SampleRate != 48000 || op.CodecDelay != time.Duration(binary.LittleEndian.Uint16(op.Config[10:]))*time.Second/48000 ||
		op.SeekPreRoll != 80*time.Millisecond {
		t.Errorf("opus track: %+v", op)
	}
	fl := openTestdata(t, "av1_flac.mp4").Tracks()[1]
	if len(fl.Config) != 34 || fl.SampleRate != 16000 || fl.Channels != 1 || fl.BitsPerSample != 16 {
		t.Errorf("flac track: rate %d ch %d bits %d cfg %d bytes", fl.SampleRate, fl.Channels, fl.BitsPerSample, len(fl.Config))
	}
	for _, n := range []string{"pcm_sowt_short.mov", "pcm_ipcm_short.mp4"} {
		p := openTestdata(t, n).Tracks()[0]
		f, err := pcm.ParseConfig(p.Config)
		if err != nil || f.Encoding != pcm.S16LE || f.Channels != 1 || p.SampleRate != 8000 {
			t.Errorf("%s: pcm config %+v %v rate %d", n, f, err, p.SampleRate)
		}
	}
	v := openTestdata(t, "h264_sar_color.mp4").Tracks()[0]
	if v.Width != 64 || v.Height != 48 || v.DisplayWidth != 85 || v.DisplayHeight != 48 ||
		v.Color.Matrix != media.MatrixBT709 || !v.Color.FullRange {
		t.Errorf("sar/colr track: %dx%d disp %dx%d color %+v", v.Width, v.Height, v.DisplayWidth, v.DisplayHeight, v.Color)
	}
	vp := openTestdata(t, "vp9_opus.mp4").Tracks()[0]
	if vp.Width != 64 || vp.Height != 48 || vp.Color.Matrix != media.MatrixUnspecified {
		t.Errorf("vp9 track %+v", vp)
	}
}

// TestEditListShift: B-frame streams start presenting at 0 and AAC
// priming gets negative timestamps (Chromium semantics).
func TestEditListShift(t *testing.T) {
	d := openTestdata(t, "h264_aac_moovend.mp4")
	samples := readAll(t, d)
	minPTS := map[int]time.Duration{}
	for _, s := range samples {
		if m, ok := minPTS[s.Track]; !ok || s.PTS < m {
			minPTS[s.Track] = s.PTS
		}
	}
	if minPTS[1] != 0 {
		t.Errorf("video starts at %v, want 0", minPTS[1])
	}
	if minPTS[2] != -64*time.Millisecond {
		t.Errorf("audio starts at %v, want -64ms (1024 priming samples at 16 kHz)", minPTS[2])
	}
	// interleaved, not track after track
	switches := 0
	for i := 1; i < len(samples); i++ {
		if samples[i].Track != samples[i-1].Track {
			switches++
		}
	}
	if switches < 4 {
		t.Errorf("samples not interleaved (%d track switches)", switches)
	}
}

func sampleKey(s media.Sample) [4]any { return [4]any{s.Track, s.PTS, s.DTS, string(s.Data)} }

// TestProgressiveDownload: reading while the file downloads returns
// ErrNeedMore and, retried, yields exactly the complete file's samples.
func TestProgressiveDownload(t *testing.T) {
	for _, n := range []string{"h264_aac_moovend.mp4", "frag_sidx.mp4", "vp9_opus.mp4", "dash_v.mp4"} {
		data := readTestdata(t, n)
		full := readAll(t, openTestdata(t, n))
		src := &memSource{b: data, avail: 0}
		var d *Demuxer
		var got []media.Sample
		needMore := 0
		for steps := 0; steps < 100000; steps++ {
			var err error
			if d == nil {
				d, err = Open(src)
				if err != nil {
					d = nil
				}
			} else {
				var s media.Sample
				s, err = d.ReadSample()
				if err == nil {
					got = append(got, s)
					continue
				}
			}
			if err == io.EOF {
				break
			}
			if errors.Is(err, media.ErrNeedMore) {
				needMore++
				if src.avail == len(data) {
					t.Fatalf("%s: ErrNeedMore with the whole file available", n)
				}
				src.avail = min(len(data), src.avail+997)
				continue
			}
			if err != nil {
				t.Fatalf("%s: %v (avail %d)", n, err, src.avail)
			}
		}
		if needMore == 0 {
			t.Errorf("%s: never returned ErrNeedMore", n)
		}
		if len(got) != len(full) {
			t.Fatalf("%s: %d samples while downloading, %d complete", n, len(got), len(full))
		}
		for i := range got {
			if sampleKey(got[i]) != sampleKey(full[i]) {
				t.Fatalf("%s: sample %d differs", n, i)
			}
		}
	}
}

func TestSeek(t *testing.T) {
	for _, n := range []string{"h264_aac_moovend.mp4", "frag_sidx.mp4", "vp9_opus.mp4", "dash_v.mp4"} {
		d := openTestdata(t, n)
		full := readAll(t, d)
		gov := d.Tracks()[0].ID
		for _, target := range []time.Duration{0, 450 * time.Millisecond, 1050 * time.Millisecond, 1900 * time.Millisecond, 10 * time.Second} {
			if err := d.Seek(target); err != nil {
				t.Fatalf("%s: Seek(%v): %v", n, target, err)
			}
			after := readAll(t, d)
			if len(after) == 0 {
				if target < d.Duration() {
					t.Errorf("%s: nothing after Seek(%v)", n, target)
				}
				continue
			}
			// The governing track restarts at its last key frame <= target.
			var first *media.Sample
			for i := range after {
				if after[i].Track == gov {
					first = &after[i]
					break
				}
			}
			if first == nil {
				t.Errorf("%s: no video after Seek(%v)", n, target)
				continue
			}
			var want *media.Sample
			for i := range full {
				s := &full[i]
				if s.Track == gov && s.Key && s.PTS <= target {
					want = s
				}
			}
			if want == nil { // target before the first key frame
				for i := range full {
					if full[i].Track == gov && full[i].Key {
						want = &full[i]
						break
					}
				}
			}
			if first.PTS != want.PTS || !first.Key {
				t.Errorf("%s: Seek(%v) restarts video at %v (key %v), want %v", n, target, first.PTS, first.Key, want.PTS)
			}
			// The tail after the seek equals the full list's tail for the
			// governing track.
			var tailFull, tailGot []media.Sample
			for _, s := range full {
				if s.Track == gov && s.DTS >= want.DTS {
					tailFull = append(tailFull, s)
				}
			}
			for _, s := range after {
				if s.Track == gov {
					tailGot = append(tailGot, s)
				}
			}
			if len(tailFull) != len(tailGot) {
				t.Errorf("%s: Seek(%v): %d video samples after seek, want %d", n, target, len(tailGot), len(tailFull))
			}
			// Other tracks start at or before the key frame time.
			seen := map[int]bool{}
			for _, s := range after {
				if s.Track != gov && !seen[s.Track] {
					seen[s.Track] = true
					if s.PTS > want.PTS {
						t.Errorf("%s: Seek(%v): track %d starts at %v after the key frame %v", n, target, s.Track, s.PTS, want.PTS)
					}
				}
			}
		}
		if err := d.Seek(0); err != nil {
			t.Fatal(err)
		}
		again := readAll(t, d)
		if len(again) != len(full) {
			t.Errorf("%s: Seek(0) gives %d samples, want %d", n, len(again), len(full))
		}
	}
}

func TestSegmentParserErrors(t *testing.T) {
	frag := readTestdata(t, "frag_sidx.mp4")
	// Find the first moof.
	moofAt := bytes.Index(frag, []byte("moof")) - 4
	if moofAt < 0 {
		t.Fatal("no moof")
	}
	p := NewSegmentParser()
	s := &sink{}
	if err := p.Append(frag[moofAt:], s); err == nil {
		t.Error("media segment before init segment accepted")
	}
	p = NewSegmentParser()
	if err := p.Append([]byte("\x00\x00\x00\x00mdat"), s); err == nil {
		t.Error("size-0 box accepted")
	}
	p = NewSegmentParser()
	big := []byte("\x00\x00\x00\x01moov\x00\x00\x00\x00\x40\x00\x00\x00")
	if err := p.Append(big, s); !errors.Is(err, media.ErrTooLarge) {
		t.Errorf("oversized moov: %v", err)
	}
	p = NewSegmentParser()
	if err := p.Append([]byte("\x00\x00\x00\x04free"), s); err == nil {
		t.Error("box smaller than its header accepted")
	}
}

// TestSegmentParserReset: abort() in the middle of a media segment drops
// it; the init segment stays known and the next segment parses.
func TestSegmentParserReset(t *testing.T) {
	data := readTestdata(t, "frag_sidx.mp4")
	whole, _, err := segmentParse(data, 0)
	if err != nil {
		t.Fatal(err)
	}
	var moofs []int
	for i := 0; ; {
		j := bytes.Index(data[i:], []byte("moof"))
		if j < 0 {
			break
		}
		moofs = append(moofs, i+j-4)
		i += j + 4
	}
	if len(moofs) < 3 {
		t.Fatalf("%d moofs", len(moofs))
	}
	p := NewSegmentParser()
	s := &sink{}
	if err := p.Append(data[:moofs[0]], s); err != nil {
		t.Fatal(err)
	}
	// half of the first media segment, then abort
	if err := p.Append(data[moofs[0]:moofs[0]+(moofs[1]-moofs[0])/2], s); err != nil {
		t.Fatal(err)
	}
	p.Reset()
	n0 := len(s.samples)
	if err := p.Append(data[moofs[1]:], s); err != nil {
		t.Fatal(err)
	}
	if s.inits != 1 {
		t.Errorf("%d init segments", s.inits)
	}
	// The samples after the reset equal the whole parse's samples from
	// the second fragment on.
	got := s.samples[n0:]
	tail := whole.samples[len(whole.samples)-len(got):]
	for i := range got {
		if sampleKey(got[i]) != sampleKey(tail[i]) {
			t.Fatalf("sample %d after reset differs", i)
		}
	}
	if len(got) == 0 || len(got) >= len(whole.samples) {
		t.Errorf("%d samples after reset of %d", len(got), len(whole.samples))
	}
}

// DASH-like: an init segment followed by separately appended media
// segments (YouTube style), in any chunking.
func TestSegmentParserDASH(t *testing.T) {
	for _, n := range []string{"dash_v.mp4", "dash_a.mp4"} {
		data := readTestdata(t, n)
		ref, _, err := segmentParse(data, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(ref.tracks) != 1 || ref.inits != 1 || len(ref.samples) < 10 {
			t.Fatalf("%s: tracks %d inits %d samples %d", n, len(ref.tracks), ref.inits, len(ref.samples))
		}
		for _, chunk := range []int{1, 3, 100, 1000} {
			s, _, err := segmentParse(data, chunk)
			if err != nil {
				t.Fatalf("%s chunk %d: %v", n, chunk, err)
			}
			if len(s.samples) != len(ref.samples) {
				t.Fatalf("%s chunk %d: %d samples, want %d", n, chunk, len(s.samples), len(ref.samples))
			}
			for i := range s.samples {
				if sampleKey(s.samples[i]) != sampleKey(ref.samples[i]) || s.samples[i].Key != ref.samples[i].Key {
					t.Fatalf("%s chunk %d: sample %d differs", n, chunk, i)
				}
			}
		}
	}
}

// --- box tree editing helpers (tests only) ---

type tbox struct {
	typ  string
	head []byte // bytes before the children (FullBox fields, sample entry fields)
	kids []*tbox
	leaf []byte // payload of non-container boxes
}

var containerHead = map[string]int{"moov": 0, "trak": 0, "mdia": 0, "minf": 0, "stbl": 0, "edts": 0, "mvex": 0,
	"moof": 0, "traf": 0, "stsd": 8, "avc1": 78, "mp4a": 28, "sinf": 0, "schi": 0}

func parseTree(t *testing.T, b []byte) []*tbox {
	var out []*tbox
	it := boxIter{b: b}
	for it.next() {
		bx := &tbox{typ: fourccString(it.typ)}
		if h, ok := containerHead[bx.typ]; ok && len(it.data) >= h {
			bx.head = it.data[:h]
			bx.kids = parseTree(t, it.data[h:])
		} else {
			bx.leaf = it.data
		}
		out = append(out, bx)
	}
	if it.err != nil {
		t.Fatal(it.err)
	}
	return out
}

func (b *tbox) bytes() []byte {
	var p []byte
	if b.kids != nil || b.head != nil {
		p = append(p, b.head...)
		for _, k := range b.kids {
			p = append(p, k.bytes()...)
		}
	} else {
		p = b.leaf
	}
	out := binary.BigEndian.AppendUint32(nil, uint32(8+len(p)))
	out = append(out, b.typ...)
	return append(out, p...)
}

func walk(bs []*tbox, f func(*tbox)) {
	for _, b := range bs {
		f(b)
		walk(b.kids, f)
	}
}

func TestEncryptedEntry(t *testing.T) {
	data := readTestdata(t, "h264_aac_moovend.mp4") // moov at the end: offsets stay valid
	top := parseTree(t, data)
	walk(top, func(b *tbox) {
		switch b.typ {
		case "avc1", "mp4a":
			orig := b.typ
			b.typ = map[string]string{"avc1": "encv", "mp4a": "enca"}[orig]
			sinf := &tbox{typ: "sinf", kids: []*tbox{
				{typ: "frma", leaf: []byte(orig)},
				{typ: "schm", leaf: []byte("\x00\x00\x00\x00cenc\x00\x01\x00\x00")},
				{typ: "schi", kids: []*tbox{{typ: "tenc", leaf: make([]byte, 24)}}},
			}}
			b.kids = append(b.kids, sinf)
		}
	})
	var out []byte
	for _, b := range top {
		out = append(out, b.bytes()...)
	}
	d, err := Open(newMem(out))
	if err != nil {
		t.Fatal(err)
	}
	tr := d.Tracks()
	if len(tr) != 2 || !tr[0].Encrypted || !tr[1].Encrypted || tr[0].Codec != media.CodecH264 || tr[1].Codec != media.CodecAAC {
		t.Fatalf("encrypted tracks: %+v", tr)
	}
	if n := len(readAll(t, d)); n == 0 {
		t.Error("no samples from encrypted file")
	}
}

func TestHostileTables(t *testing.T) {
	data := readTestdata(t, "h264_aac_moovend.mp4")
	// stsz sample count inflated to 2^31-1 with a constant size: rejected
	// by the file-size bound without allocating.
	top := parseTree(t, data)
	walk(top, func(b *tbox) {
		if b.typ == "stsz" {
			l := append([]byte(nil), b.leaf[:12]...)
			binary.BigEndian.PutUint32(l[4:], 100)
			binary.BigEndian.PutUint32(l[8:], 1<<31-1)
			b.leaf = l
		}
	})
	var out []byte
	for _, b := range top {
		out = append(out, b.bytes()...)
	}
	if _, err := Open(newMem(out)); err == nil {
		t.Error("inflated stsz accepted")
	}
	// trun with a huge sample count and no per-sample fields.
	frag := readTestdata(t, "frag_sidx.mp4")
	top = parseTree(t, frag)
	walk(top, func(b *tbox) {
		if b.typ == "trun" {
			l := []byte{0, 0, 0, 0, 0x7f, 0xff, 0xff, 0xff}
			b.leaf = l
		}
	})
	out = nil
	for _, b := range top {
		out = append(out, b.bytes()...)
	}
	if _, _, err := segmentParse(out, 0); err == nil {
		t.Error("huge trun accepted by the segment parser")
	}
	d, err := Open(newMem(out))
	if err == nil {
		for i := 0; i < 1000; i++ {
			if _, err := d.ReadSample(); err == io.EOF {
				break
			}
		}
	}
}

// TestEmptyEdit: a leading empty edit delays the track by its duration,
// then the next edit's media time is subtracted (Chromium's
// TrackRunIterator).
func TestEmptyEdit(t *testing.T) {
	data := readTestdata(t, "h264_aac_moovend.mp4")
	ref := readAll(t, openTestdata(t, "h264_aac_moovend.mp4"))
	top := parseTree(t, data)
	var mvTS uint32
	walk(top, func(b *tbox) {
		if b.typ == "mvhd" {
			mvTS = binary.BigEndian.Uint32(b.leaf[12:])
		}
	})
	video := true
	walk(top, func(b *tbox) {
		if b.typ != "elst" || !video {
			return
		}
		video = false // first trak (video) only
		mediaTime := binary.BigEndian.Uint32(b.leaf[12:])
		l := []byte{0, 0, 0, 0, 0, 0, 0, 2}
		l = binary.BigEndian.AppendUint32(l, mvTS/2) // 500 ms empty edit
		l = binary.BigEndian.AppendUint32(l, 0xffffffff)
		l = binary.BigEndian.AppendUint32(l, 1<<16)
		l = binary.BigEndian.AppendUint32(l, 20*mvTS)
		l = binary.BigEndian.AppendUint32(l, mediaTime)
		l = binary.BigEndian.AppendUint32(l, 1<<16)
		b.leaf = l
	})
	var out []byte
	for _, b := range top {
		out = append(out, b.bytes()...)
	}
	d, err := Open(newMem(out))
	if err != nil {
		t.Fatal(err)
	}
	got := readAll(t, d)
	if len(got) != len(ref) {
		t.Fatalf("%d samples, want %d", len(got), len(ref))
	}
	for i := range got {
		want := ref[i].PTS
		if got[i].Track == 1 {
			want += 500 * time.Millisecond
		}
		if got[i].PTS != want {
			t.Fatalf("sample %d (track %d) PTS %v, want %v", i, got[i].Track, got[i].PTS, want)
		}
	}
}
