package ogg

import (
	"bytes"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"testing"

	"browser/media"
)

// (File name kept for history: it holds the progressive-download tests.)

// readProgressive opens and reads src while its available size grows in
// random steps, retrying on media.ErrNeedMore.
func readProgressive(t *testing.T, data []byte, seed int64) []media.Sample {
	rng := rand.New(rand.NewSource(seed))
	m := &memSource{b: data}
	grow := func() bool {
		if m.avail == len(m.b) {
			return false
		}
		m.avail = min(len(m.b), m.avail+1+rng.Intn(3000))
		return true
	}
	var d *Demuxer
	for {
		var err error
		d, err = Open(m)
		if err == nil {
			break
		}
		if !errors.Is(err, media.ErrNeedMore) || !grow() {
			t.Fatalf("open: %v at %d/%d", err, m.avail, len(m.b))
		}
	}
	var out []media.Sample
	for {
		s, err := d.ReadSample()
		if err == nil {
			out = append(out, s)
			continue
		}
		if errors.Is(err, media.ErrNeedMore) {
			if !grow() {
				t.Fatal("ErrNeedMore on a complete source")
			}
			continue
		}
		break
	}
	return out
}

func TestProgressiveMatchesComplete(t *testing.T) {
	files, _ := filepath.Glob("testdata/*.ogg")
	files = append(files, "../../codec/audio/vorbis/testdata/st44q5.ogg", "../../codec/audio/vorbis/testdata/ch6q-1.ogg")
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		d, err := Open(newMem(data))
		if err != nil {
			t.Fatal(err)
		}
		want := readAll(t, d)
		for seed := int64(1); seed <= 3; seed++ {
			got := readProgressive(t, data, seed)
			if len(got) != len(want) {
				t.Fatalf("%s seed %d: %d samples, want %d", f, seed, len(got), len(want))
			}
			for i := range got {
				g, w := got[i], want[i]
				if g.PTS != w.PTS || g.Duration != w.Duration || g.DiscardPadding != w.DiscardPadding || !bytes.Equal(g.Data, w.Data) {
					t.Fatalf("%s seed %d sample %d differs: %+v vs %+v", f, seed, i, g.PTS, w.PTS)
				}
			}
		}
	}
}
