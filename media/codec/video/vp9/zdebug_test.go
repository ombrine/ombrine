package vp9

import (
	"os"
	"strconv"
	"testing"

	"browser/media/codec/video"
)

// TestDebugMI is a development aid: it decodes $VP9_DBG_IN up to sample
// $VP9_DBG_FRAME and prints the mode info around pixel ($VP9_DBG_X,
// $VP9_DBG_Y) of the last frame (use with TestCompareYUV's first diff).
func TestDebugMI(t *testing.T) {
	in := os.Getenv("VP9_DBG_IN")
	if in == "" {
		t.Skip("VP9_DBG_IN not set")
	}
	fr, _ := strconv.Atoi(os.Getenv("VP9_DBG_FRAME"))
	x, _ := strconv.Atoi(os.Getenv("VP9_DBG_X"))
	y, _ := strconv.Atoi(os.Getenv("VP9_DBG_Y"))
	samples, err := readSamples(in)
	if err != nil {
		t.Fatal(err)
	}
	d := New(video.Options{Threads: 1})
	defer d.Close()
	for si := 0; si <= fr; si++ {
		if si >= len(samples) {
			break
		}
		fs, _ := d.Decode(samples[si])
		for _, f := range fs {
			f.Release()
		}
	}
	fs := d.fs
	t.Logf("lf level %d sharp %d deltas %v %v enabled %v", d.lf.level, d.lf.sharpness, d.lf.refDeltas, d.lf.modeDeltas, d.lf.deltaEnabled)
	mr, mc := y/8, x/8
	for r := mr - 2; r <= mr+2; r++ {
		for c := mc - 2; c <= mc+2; c++ {
			if r < 0 || c < 0 || r >= fs.miRows || c >= fs.miCols {
				continue
			}
			b := &fs.blocks[fs.grid[r*fs.miCols+c]]
			t.Logf("mi(%d,%d) blk at (%d,%d) bsize %d tx %d skip %v inter %v ymode %d seg %d lvl %d", r, c, b.miRow, b.miCol, b.bsize, b.txSize, b.skip, b.isInter, b.yMode, b.segID, fs.filterLevel(b))
		}
	}
}
