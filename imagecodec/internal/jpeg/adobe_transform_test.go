package jpeg

import (
	"bytes"
	"image"
	"os"
	"path/filepath"
	"testing"
)

// A 4-component JPEG whose Adobe APP14 transform is neither 0 (CMYK) nor
// 2 (YCCK) is YCCK, as libjpeg-turbo (and so Chromium) assume.
func TestAdobeUnknownTransform4(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(testdataDir, "cmyk.jpg"))
	if err != nil {
		t.Skip("no testdata")
	}
	i := bytes.Index(data, []byte("Adobe"))
	if i < 0 || i+11 >= len(data) || data[i+11] != 0 {
		t.Fatal("cmyk.jpg: no Adobe APP14 marker with transform 0")
	}
	with := func(tr byte) image.Image {
		d := bytes.Clone(data)
		d[i+11] = tr
		m, err := Decode(d, opts())
		if err != nil {
			t.Fatalf("transform %d: %v", tr, err)
		}
		return m
	}
	cmyk, ycck := with(0), with(2)
	if _, maxDiff := compare(cmyk, ycck); maxDiff == 0 {
		t.Fatal("transforms 0 and 2 decode alike")
	}
	for _, tr := range []byte{1, 3, 4, 255} {
		if _, maxDiff := compare(with(tr), ycck); maxDiff != 0 {
			t.Errorf("transform %d: differs from YCCK by %d", tr, maxDiff)
		}
	}
}
