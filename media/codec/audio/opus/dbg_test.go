package opus

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPLCReference decodes opus_demo-format streams with lost (empty)
// packets and compares the output with libopus opus_demo -d 48000 2
// (float build): $BROWSERGO_AUDIO_VECTORS/opus-plc/NAME.bit and
// NAME.c.pcm. The streams are the testdata files with packets 10-16 and
// 20-21 dropped. SILK concealment is integer code and must match exactly;
// CELT concealment is float and may differ by a few LSBs.
func TestPLCReference(t *testing.T) {
	dir := os.Getenv("BROWSERGO_AUDIO_VECTORS")
	if dir == "" {
		t.Skip("BROWSERGO_AUDIO_VECTORS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "opus-plc", "*.bit"))
	if len(files) == 0 {
		t.Skip("no opus-plc streams")
	}
	for _, f := range files {
		base := strings.TrimSuffix(f, ".bit")
		ref := readPCM16(t, base+".c.pcm")
		got, _, _ := decodeLikeOpusDemo(t, readBitFile(t, f), 48000, 2)
		if len(got) != len(ref) {
			t.Errorf("%s: %d samples, reference %d", base, len(got), len(ref))
		}
		diff, maxd := 0, 0
		for i := 0; i < min(len(got), len(ref)); i++ {
			if d := int(got[i]) - int(ref[i]); d != 0 {
				diff++
				maxd = max(maxd, d, -d)
			}
		}
		t.Logf("%s: %d/%d samples differ, max %d", filepath.Base(base), diff, len(ref), maxd)
		if maxd > 64 || (strings.Contains(base, "silk") && diff != 0) {
			t.Errorf("%s: concealment differs from libopus (%d samples, max %d)", base, diff, maxd)
		}
	}
}
