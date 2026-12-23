package av1

import (
	"encoding/hex"
	"testing"

	"browser/imagecodec/internal/common"
)

// TestVideoCrasherMidStreamResize replays a fuzz crasher (structured AV1
// video fuzzing): six temporal units with frame size changes, an
// intra-only frame and a Reset after the fourth unit. Decode must report
// errors, never panic, with one and with several threads.
func TestVideoCrasherMidStreamResize(t *testing.T) {
	units := []string{
		"0a0c400000fbfc00000019560eae3213198d37b9dca6361cdd0454104bbaca00000000",
		"0a0c000000fbfc00040001c400d8320e1400000040c0cc816a6a4c000000",
		"0a0c000000fbfc00040001c400d8321b5fdc008a0078a581ea4499a8e8787a9244e3144b0c796f426d482e",
		"1a1d2db0196fd0040000037e56e914b8aa1ef68000a0140280500a0140280222038000002203e00000",
		"0a0d400000fbfc00040000f2a9c3c01a01e8",
		"321f289c9a41c181d46536074b832f9db00000000a0140280500a0140280000000",
	}
	lim := common.Limits{MaxWidth: 256, MaxHeight: 256, MaxPixels: 256 * 256}
	for _, threads := range []int{1, 3} {
		v := NewVideoDecoder(VideoOptions{Options: Options{Limits: lim, NoFilmGrain: true}, Threads: threads})
		for i, u := range units {
			tu, err := hex.DecodeString(u)
			if err != nil {
				t.Fatal(err)
			}
			frs, _ := v.Decode(tu)
			for _, fr := range frs {
				checkVideoFrame(t, fr)
				fr.Release()
			}
			if i == 3 {
				v.Reset()
			}
		}
		v.Close()
	}
}
