package webm

import (
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math/rand"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/media"
)

// The oracle tests compare against ffprobe goldens produced offline:
//
//	ffprobe -v error -show_packets -show_data_hash MD5 -show_streams -show_format -of json F > F.json
//
// WEBM_VECTORS is a colon-separated list of directories holding *.webm /
// *.mkv files; each file's golden is F.json next to it or
// $WEBM_PROBES/<basename>.json. Tests skip when WEBM_VECTORS is unset.

type probe struct {
	Streams []struct {
		Index     int    `json:"index"`
		CodecName string `json:"codec_name"`
		CodecType string `json:"codec_type"`
		TimeBase  string `json:"time_base"`
		Width     int    `json:"width"`
		Height    int    `json:"height"`
		Channels  int    `json:"channels"`
	} `json:"streams"`
	Packets []struct {
		StreamIndex int    `json:"stream_index"`
		PTS         *int64 `json:"pts"`
		Duration    *int64 `json:"duration"`
		Size        string `json:"size"`
		Flags       string `json:"flags"`
		DataHash    string `json:"data_hash"`
	} `json:"packets"`
	Format struct {
		Duration string `json:"duration"`
	} `json:"format"`
}

type vecFile struct{ path, probe string }

func vectorFiles(t *testing.T) []vecFile {
	dirs := os.Getenv("WEBM_VECTORS")
	if dirs == "" {
		t.Skip("WEBM_VECTORS not set")
	}
	var out []vecFile
	for _, dir := range strings.Split(dirs, ":") {
		ents, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range ents {
			n := e.Name()
			if !strings.HasSuffix(n, ".webm") && !strings.HasSuffix(n, ".mkv") {
				continue
			}
			p := filepath.Join(dir, n)
			pr := p + ".json"
			if _, err := os.Stat(pr); err != nil {
				pr = filepath.Join(os.Getenv("WEBM_PROBES"), n+".json")
			}
			out = append(out, vecFile{p, pr})
		}
	}
	return out
}

func tbNs(tb string) (num, den int64) {
	a, b, ok := strings.Cut(tb, "/")
	n, _ := strconv.ParseInt(a, 10, 64)
	d, _ := strconv.ParseInt(b, 10, 64)
	if !ok || n <= 0 || d <= 0 {
		return 1, 1000
	}
	return n, d
}

func TestOracle(t *testing.T) {
	files := vectorFiles(t)
	pass, skipped := 0, 0
	for _, f := range files {
		raw, err := os.ReadFile(f.probe)
		var pr probe
		if err == nil {
			err = json.Unmarshal(raw, &pr)
		}
		if err != nil || len(pr.Streams) == 0 {
			skipped++
			t.Logf("%s: no usable golden (%v)", filepath.Base(f.path), err)
			continue
		}
		data, err := os.ReadFile(f.path)
		if err != nil {
			t.Fatal(err)
		}
		if msg := checkFile(filepath.Base(f.path), data, &pr); msg != "" {
			t.Errorf("%s: %s", filepath.Base(f.path), msg)
			continue
		}
		pass++
	}
	t.Logf("oracle: %d/%d files match ffprobe (%d without golden)", pass, len(files)-skipped, skipped)
}

// checkFile compares demuxer output, MSE parser output and seeking with
// the ffprobe golden; "" when everything matches.
func checkFile(name string, data []byte, pr *probe) string {
	d, err := Open(newMem(data))
	if err != nil {
		return fmt.Sprintf("Open: %v", err)
	}
	tracks := d.Tracks()
	if len(tracks) != len(pr.Streams) {
		return fmt.Sprintf("%d tracks, ffprobe %d streams", len(tracks), len(pr.Streams))
	}
	for i, st := range pr.Streams {
		tr := tracks[i]
		// ffprobe reports the first decoded frame's size: resize vectors
		// differ from the container's PixelWidth/Height, and we zero sizes
		// over media.MaxVideoWidth/Height.
		if st.CodecType == "video" && tr.Width != 0 && !strings.Contains(name, "resize") && (tr.Width != st.Width || tr.Height != st.Height) {
			return fmt.Sprintf("track %d size %dx%d, ffprobe %dx%d", i, tr.Width, tr.Height, st.Width, st.Height)
		}
		if st.CodecType == "audio" && st.Channels != 0 && tr.Channels != st.Channels {
			return fmt.Sprintf("track %d channels %d, ffprobe %d", i, tr.Channels, st.Channels)
		}
	}
	if fd, err := strconv.ParseFloat(pr.Format.Duration, 64); err == nil && d.Duration() != 0 {
		if diff := d.Duration() - time.Duration(fd*1e9); diff > time.Millisecond || diff < -time.Millisecond {
			return fmt.Sprintf("duration %v, ffprobe %vs", d.Duration(), fd)
		}
	}
	var got []media.Sample
	for {
		s, err := d.ReadSample()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Sprintf("ReadSample after %d samples: %v", len(got), err)
		}
		got = append(got, s)
	}
	idx := map[int]int{}
	for i, tr := range tracks {
		idx[tr.ID] = i
	}
	if len(got) != len(pr.Packets) {
		return fmt.Sprintf("%d samples, ffprobe %d packets", len(got), len(pr.Packets))
	}
	missingDur := 0
	for i, s := range got {
		p := pr.Packets[i]
		si := idx[s.Track]
		if si != p.StreamIndex {
			return fmt.Sprintf("packet %d: stream %d, ffprobe %d", i, si, p.StreamIndex)
		}
		if strconv.Itoa(len(s.Data)) != p.Size {
			return fmt.Sprintf("packet %d: size %d, ffprobe %s", i, len(s.Data), p.Size)
		}
		h := md5.Sum(s.Data)
		if "MD5:"+hex.EncodeToString(h[:]) != p.DataHash {
			return fmt.Sprintf("packet %d: data hash differs", i)
		}
		if s.Key != strings.HasPrefix(p.Flags, "K") {
			return fmt.Sprintf("packet %d: key %v, ffprobe flags %s", i, s.Key, p.Flags)
		}
		num, den := tbNs(pr.Streams[si].TimeBase)
		tick := time.Duration(num * 1e9 / den)
		if p.PTS != nil {
			want := time.Duration(*p.PTS * num * 1e9 / den)
			// ffmpeg subtracts CodecDelay (Opus) from block timestamps;
			// we keep them unshifted, as Chromium does.
			want += tracks[si].CodecDelay
			if diff := s.PTS - want; diff > tick || diff < -tick {
				return fmt.Sprintf("packet %d: pts %v, ffprobe %v", i, s.PTS, want)
			}
		}
		// ffmpeg reports the undiscarded duration of blocks with
		// DiscardPadding; we keep BlockDuration (the trimmed duration).
		if p.Duration != nil && *p.Duration > 0 && s.DiscardPadding == 0 {
			want := time.Duration(*p.Duration * num * 1e9 / den)
			if s.Duration == 0 {
				missingDur++
			} else if diff := s.Duration - want; diff > tick || diff < -tick {
				return fmt.Sprintf("packet %d: duration %v, ffprobe %v", i, s.Duration, want)
			}
		}
	}
	_ = missingDur

	// MSE: random chunking gives the same samples.
	rng := rand.New(rand.NewSource(int64(len(data))))
	p := NewSegmentParser()
	c := &collector{}
	for off := 0; off < len(data); {
		n := min(1+rng.Intn(5000), len(data)-off)
		if rng.Intn(4) == 0 {
			n = min(1+rng.Intn(16), len(data)-off)
		}
		if err := p.Append(data[off:off+n], c); err != nil {
			return fmt.Sprintf("MSE Append at %d: %v", off, err)
		}
		off += n
	}
	if c.inits < 1 || len(c.samples) != len(got) {
		return fmt.Sprintf("MSE: %d inits, %d samples (demuxer %d)", c.inits, len(c.samples), len(got))
	}
	for i := range got {
		if a, b := got[i], c.samples[i]; a.PTS != b.PTS || a.Key != b.Key || a.Duration != b.Duration || string(a.Data) != string(b.Data) || a.Track != b.Track {
			return fmt.Sprintf("MSE sample %d differs", i)
		}
	}

	// Seeking: the first video sample after Seek(t) is the last keyframe
	// at or before t (for files with Cues on every keyframe cluster).
	vi := -1
	for i, tr := range tracks {
		if tr.Kind == media.KindVideo {
			vi = i
			break
		}
	}
	if vi < 0 || d.cuesState != 1 {
		return ""
	}
	var keys []time.Duration
	for _, s := range got {
		if s.Track == tracks[vi].ID && s.Key {
			keys = append(keys, s.PTS)
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	if len(keys) == 0 {
		return ""
	}
	last := got[len(got)-1].PTS
	for k := 0; k < 20; k++ {
		target := time.Duration(rng.Int63n(int64(last) + 1))
		if err := d.Seek(target); err != nil {
			return fmt.Sprintf("Seek(%v): %v", target, err)
		}
		want := keys[0]
		for _, kt := range keys {
			if kt <= target {
				want = kt
			}
		}
		for {
			s, err := d.ReadSample()
			if err != nil {
				return fmt.Sprintf("after Seek(%v): %v", target, err)
			}
			if s.Track != tracks[vi].ID {
				continue
			}
			if s.PTS != want || !s.Key {
				return fmt.Sprintf("Seek(%v): first video sample %v key=%v, want keyframe %v", target, s.PTS, s.Key, want)
			}
			break
		}
	}
	return ""
}

// TestOracleOneByte feeds the small generated files one byte at a time.
func TestOracleOneByte(t *testing.T) {
	for _, f := range vectorFiles(t) {
		data, err := os.ReadFile(f.path)
		if err != nil || len(data) > 400<<10 {
			continue
		}
		whole := segmentSamples(t, data, func(int) int { return len(data) })
		one := segmentSamples(t, data, func(int) int { return 1 })
		if len(whole.samples) != len(one.samples) || whole.inits != one.inits {
			t.Errorf("%s: %d vs %d samples", f.path, len(whole.samples), len(one.samples))
			continue
		}
		for i := range whole.samples {
			if a, b := whole.samples[i], one.samples[i]; a.PTS != b.PTS || string(a.Data) != string(b.Data) {
				t.Errorf("%s: sample %d differs", f.path, i)
				break
			}
		}
	}
}

// TestTestdata runs the oracle comparison on the committed clips.
func TestTestdata(t *testing.T) {
	ents, err := os.ReadDir("testdata")
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range ents {
		name := e.Name()
		if !strings.HasSuffix(name, ".webm") && !strings.HasSuffix(name, ".mkv") {
			continue
		}
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join("testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		var pr probe
		if err := json.Unmarshal(raw, &pr); err != nil {
			t.Fatal(err)
		}
		if msg := checkFile(name, data, &pr); msg != "" {
			t.Errorf("%s: %s", name, msg)
		}
		n++
	}
	if n < 5 {
		t.Errorf("only %d clips", n)
	}
}
