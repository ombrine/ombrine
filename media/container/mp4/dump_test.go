package mp4

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDumpTracks(t *testing.T) {
	dir := os.Getenv("MP4_DUMP")
	if dir == "" {
		t.Skip()
	}
	m, _ := filepath.Glob(filepath.Join(dir, "*.m*"))
	for _, f := range m {
		b, _ := os.ReadFile(f)
		d, err := Open(newMem(b))
		if err != nil {
			t.Logf("%s: %v", filepath.Base(f), err)
			continue
		}
		t.Logf("%s dur=%v", filepath.Base(f), d.Duration())
		for i, tr := range d.Tracks() {
			cfg := tr.Config
			if len(cfg) > 24 {
				cfg = cfg[:24]
			}
			t.Logf("  id=%d kind=%v codec=%q cs=%q %dx%d disp=%dx%d color=%+v sr=%d ch=%d bits=%d delay=%v preroll=%v lang=%q dur=%v enc=%v edit=%d ts=%d cfg=%x",
				tr.ID, tr.Kind, tr.Codec, tr.CodecString, tr.Width, tr.Height, tr.DisplayWidth, tr.DisplayHeight, tr.Color, tr.SampleRate, tr.Channels, tr.BitsPerSample, tr.CodecDelay, tr.SeekPreRoll, tr.Language, tr.Duration, tr.Encrypted, d.mv.tracks[i].editOffset, d.mv.tracks[i].timescale, cfg)
		}
	}
}
