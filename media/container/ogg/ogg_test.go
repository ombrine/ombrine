package ogg

import (
	"bufio"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
)

// memSource is a media.Source over a byte slice of which avail bytes
// have been "received".
type memSource struct {
	b     []byte
	avail int
}

func newMem(b []byte) *memSource { return &memSource{b: b, avail: len(b)} }

func (m *memSource) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 {
		return 0, media.ErrInvalid
	}
	if off >= int64(m.avail) {
		if m.avail == len(m.b) {
			return 0, io.EOF
		}
		return 0, media.ErrNeedMore
	}
	n := copy(p, m.b[off:m.avail])
	if n < len(p) {
		if m.avail == len(m.b) {
			return n, io.EOF
		}
		return n, media.ErrNeedMore
	}
	return n, nil
}

func (m *memSource) Size() (int64, bool) { return int64(m.avail), m.avail == len(m.b) }

func readAll(t testing.TB, d *Demuxer) []media.Sample {
	var out []media.Sample
	for i := 0; ; i++ {
		s, err := d.ReadSample()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("ReadSample: %v", err)
		}
		if i > 1e6 {
			t.Fatal("runaway")
		}
		out = append(out, s)
	}
}

type probePacket struct {
	stream  int
	pts     int64
	dur     int64
	size    int
	discard int64
	hasPTS  bool
	hasDur  bool
}

func readProbe(t *testing.T, path string) []probePacket {
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []probePacket
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var p probePacket
		for _, kv := range strings.Split(sc.Text(), "|") {
			k, v, _ := strings.Cut(kv, "=")
			n, err := strconv.ParseInt(v, 10, 64)
			switch k {
			case "stream_index":
				p.stream = int(n)
			case "pts":
				p.pts, p.hasPTS = n, err == nil
			case "duration":
				p.dur, p.hasDur = n, err == nil
			case "size":
				p.size = int(n)
			case "side_datum/skip_samples:discard_padding":
				p.discard = n
			}
		}
		out = append(out, p)
	}
	return out
}

// audioStreams maps ffprobe stream indexes to our track index (audio
// streams of known codecs, in order), from X.info.
func audioStreams(t *testing.T, path string) map[int]int {
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m := map[int]int{}
	for _, line := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(line, "index=") {
			continue
		}
		var idx int
		var codec string
		for _, kv := range strings.Split(line, "|") {
			k, v, _ := strings.Cut(kv, "=")
			switch k {
			case "index":
				idx, _ = strconv.Atoi(v)
			case "codec_name":
				codec = v
			}
		}
		if codec == "vorbis" || codec == "opus" || codec == "flac" {
			m[idx] = len(m)
		}
	}
	return m
}

func toUnits(d time.Duration, rate int) int64 {
	v := int64(d) * int64(rate)
	if v >= 0 {
		return (v + int64(time.Second)/2) / int64(time.Second)
	}
	return -((-v + int64(time.Second)/2) / int64(time.Second))
}

// TestProbeVectors compares packets and timestamps with ffprobe
// -show_packets for $BROWSERGO_AUDIO_VECTORS/ogg/*.{ogg,ogv}.
func TestProbeVectors(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "ogg", "*.og[gv]"))
	if len(files) == 0 {
		t.Skip("no ogg vectors")
	}
	checkProbe(t, files)
}

// TestProbeTestdata runs the ffprobe comparison on the committed files.
func TestProbeTestdata(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ogg")
	if len(files) < 4 {
		t.Fatal("testdata missing")
	}
	checkProbe(t, files)
}

func checkProbe(t *testing.T, files []string) {
	sort.Strings(files)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			d, err := Open(newMem(data))
			if err != nil {
				t.Fatal(err)
			}
			chained := strings.Contains(f, "chain")
			tracks := d.Tracks()
			got := readAll(t, d)
			probe := readProbe(t, f+".packets")
			amap := audioStreams(t, f+".info")
			for si, ti := range amap {
				if ti >= len(tracks) {
					t.Fatalf("stream %d: only %d tracks", si, len(tracks))
				}
				tr := tracks[ti]
				var want []probePacket
				for _, p := range probe {
					if p.stream == si {
						want = append(want, p)
					}
				}
				var mine []media.Sample
				for _, s := range got {
					if s.Track == tr.ID {
						mine = append(mine, s)
					}
				}
				rate := tr.SampleRate
				if !chained && tr.Duration > 0 {
					t.Logf("track %d %s %d Hz %d ch: %d packets, duration %v", tr.ID, tr.Codec, rate, tr.Channels, len(mine), tr.Duration)
				}
				if len(mine) != len(want) {
					if chained {
						// A link with a different Opus channel count is dropped.
						t.Logf("stream %d: %d packets, ffprobe %d", si, len(mine), len(want))
					} else {
						t.Errorf("stream %d: %d packets, want %d", si, len(mine), len(want))
					}
				}
				var lastPTS time.Duration = -time.Hour
				for i := 0; i < len(mine) && i < len(want); i++ {
					s, w := mine[i], want[i]
					if len(s.Data) != w.size && !(chained && s.Data[0]&1 == 1) {
						t.Errorf("stream %d packet %d: size %d, want %d", si, i, len(s.Data), w.size)
					}
					if s.PTS < lastPTS {
						t.Errorf("stream %d packet %d: PTS %v before %v", si, i, s.PTS, lastPTS)
					}
					lastPTS = s.PTS
					// FFmpeg does not end-trim a single-page Vorbis stream (it
					// shifts the start instead): skip vorbis_short timing.
					if chained || (tr.Codec == media.CodecVorbis && (i == 0 || strings.Contains(f, "short"))) || len(s.Data) > 0 && tr.Codec == media.CodecVorbis && s.Data[0]&1 == 1 {
						continue // FFmpeg restarts timestamps per link; first Vorbis packet convention differs
					}
					// FFmpeg attributes the extra output of a long->short Vorbis
					// transition in interleaved files to a timestamp gap; the
					// packet end times agree.
					if e := toUnits(s.PTS+s.Duration, rate); w.hasPTS && w.hasDur && w.dur < 1<<31 && e != w.pts+w.dur {
						t.Errorf("stream %d packet %d: end %d, want %d", si, i, e, w.pts+w.dur)
					}
					if p := toUnits(s.PTS, rate); w.hasPTS && p != w.pts && tr.Codec != media.CodecVorbis {
						t.Errorf("stream %d packet %d: pts %d, want %d", si, i, p, w.pts)
					}
					if dp := toUnits(s.DiscardPadding, rate); dp != w.discard && !(strings.Contains(f, "short") && tr.Codec == media.CodecVorbis) {
						t.Errorf("stream %d packet %d: discard %d, want %d", si, i, dp, w.discard)
					}
				}
			}
		})
	}
}

func TestTracksAndRegistration(t *testing.T) {
	for _, tc := range []struct {
		file, codec string
		rate, ch    int
		cfgLen      int
		delay       time.Duration
		dur         time.Duration
	}{
		{"opus_short.ogg", media.CodecOpus, 48000, 1, 19, 312 * time.Second / 48000, 300 * time.Millisecond},
		{"flac_tiny.ogg", media.CodecFLAC, 8000, 1, 34, 0, 400 * time.Millisecond},
		{"vorbis_short.ogg", media.CodecVorbis, 8000, 1, -1, 0, 300 * time.Millisecond},
	} {
		data, err := os.ReadFile("testdata/" + tc.file)
		if err != nil {
			t.Fatal(err)
		}
		if !Sniff(data) || media.SniffContainer(data) == nil || media.SniffContainer(data).Name != "ogg" {
			t.Errorf("%s: sniff failed", tc.file)
		}
		d, err := media.ContainerForMIME("audio/ogg").Open(newMem(data))
		if err != nil {
			t.Fatal(err)
		}
		tr := d.Tracks()
		if len(tr) != 1 {
			t.Fatalf("%s: %d tracks", tc.file, len(tr))
		}
		x := tr[0]
		if x.Codec != tc.codec || x.SampleRate != tc.rate || x.Channels != tc.ch || x.CodecDelay != tc.delay ||
			x.Kind != media.KindAudio || x.ID != 1 || (tc.cfgLen > 0 && len(x.Config) != tc.cfgLen) {
			t.Errorf("%s: track %+v", tc.file, x)
		}
		if d.Duration() != tc.dur || x.Duration != tc.dur {
			t.Errorf("%s: duration %v / %v, want %v", tc.file, d.Duration(), x.Duration, tc.dur)
		}
	}
	for _, m := range []string{"audio/ogg", "application/ogg", "video/ogg", "audio/opus"} {
		if c := media.ContainerForMIME(m); c == nil || c.Name != "ogg" {
			t.Errorf("MIME %s not registered", m)
		}
	}
	if Sniff([]byte("OggS")) || Sniff([]byte("RIFF....")) {
		t.Error("sniff false positive")
	}
}

func TestCorruptPageResync(t *testing.T) {
	data, err := os.ReadFile("testdata/opus_m16_60ms.ogg")
	if err != nil {
		t.Fatal(err)
	}
	d, _ := Open(newMem(data))
	full := readAll(t, d)
	// Find the third page and damage its body: its CRC fails, the reader
	// resyncs on the next page and timestamps stay consistent.
	var offs []int
	for i := 0; i+4 <= len(data); i++ {
		if string(data[i:i+4]) == "OggS" {
			offs = append(offs, i)
		}
	}
	if len(offs) < 4 {
		t.Skip("too few pages")
	}
	bad := append([]byte(nil), data...)
	bad[offs[3]-10] ^= 0x55
	d2, err := Open(newMem(bad))
	if err != nil {
		t.Fatal(err)
	}
	got := readAll(t, d2)
	if len(got) >= len(full) || len(got) == 0 {
		t.Fatalf("%d samples from damaged file, %d from intact", len(got), len(full))
	}
	last := got[len(got)-1]
	if want := full[len(full)-1]; last.PTS != want.PTS || last.DiscardPadding != want.DiscardPadding {
		t.Errorf("last sample %v/%v, want %v/%v", last.PTS, last.DiscardPadding, want.PTS, want.DiscardPadding)
	}
	// Garbage between pages is skipped too.
	junk := append(append(append([]byte(nil), data[:offs[2]]...), []byte("junkOggSjunk")...), data[offs[2]:]...)
	d3, err := Open(newMem(junk))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(readAll(t, d3)); n != len(full) {
		t.Errorf("with junk: %d samples, want %d", n, len(full))
	}
}
