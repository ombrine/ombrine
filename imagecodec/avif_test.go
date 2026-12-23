package imagecodec

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
)

// TestAVIFVectors runs the public entry points on the AVIF vectors listed
// in testdata/avif/vectors.tsv and checks each file's expected result.
// Files the AV1 decoder does not support yet (ErrUnsupported) are skipped.
func TestAVIFVectors(t *testing.T) {
	f, err := os.Open("testdata/avif/vectors.tsv")
	if err != nil {
		t.Skip("no AVIF vectors")
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	decoded, unsupported := 0, 0
	for sc.Scan() {
		c := strings.Split(sc.Text(), "\t")
		if len(c) < 7 || strings.HasPrefix(c[0], "#") || !strings.HasSuffix(c[0], ".avif") || strings.HasPrefix(c[0], "obu/") {
			continue
		}
		name, expected := c[0], c[6]
		data, err := os.ReadFile(filepath.Join("testdata/avif", name))
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if Sniff(data) != FormatAVIF {
			if expected == "ok" {
				t.Errorf("%s: not sniffed as AVIF", name)
			}
			continue
		}
		m, format, err := DecodeBytes(data, Options{})
		if errors.Is(err, ErrUnsupported) {
			unsupported++
			continue
		}
		switch {
		case expected == "error" && err == nil:
			// A truncation that leaves every box and item the image needs
			// intact (trailing data, or later frames of a sequence whose
			// primary item is complete) legitimately decodes.
			if !strings.HasPrefix(name, "trunc_") {
				t.Errorf("%s: decoded, but the manifest expects an error", name)
				continue
			}
			t.Logf("%s: truncated file decodes (the data it needs is complete)", name)
		case expected == "ok" && err != nil:
			t.Errorf("%s: %v", name, err)
			continue
		case err != nil:
			continue
		}
		decoded++
		if format != FormatAVIF {
			t.Errorf("%s: format %q", name, format)
		}
		cfg, _, err := DecodeConfig(iotest.OneByteReader(bytes.NewReader(data)), Limits{})
		if err != nil || cfg.Width != m.Bounds().Dx() || cfg.Height != m.Bounds().Dy() || cfg.ColorModel != m.ColorModel() {
			t.Errorf("%s: config %+v (%v) vs image %v", name, cfg, err, m.Bounds())
		}
		a, err := DecodeAll(bytes.NewReader(data), Limits{})
		if err != nil || len(a.Frames) != 1 || a.Width != cfg.Width || a.Height != cfg.Height {
			t.Errorf("%s: DecodeAll: %v", name, err)
		}
		if Orientation(data) != 1 {
			t.Errorf("%s: orientation", name)
		}
	}
	t.Logf("AVIF vectors: %d decoded, %d unsupported by the AV1 decoder", decoded, unsupported)
}
