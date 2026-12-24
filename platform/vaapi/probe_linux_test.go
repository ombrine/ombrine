//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"errors"
	"testing"
)

func TestProbe(t *testing.T) {
	infos := Probe()
	if len(infos) == 0 {
		t.Skip("no VA-API device")
	}
	for _, d := range infos {
		t.Logf("%s: VA-API %d.%d, %s", d.Path, d.Major, d.Minor, d.Vendor)
		for _, c := range d.Caps {
			t.Logf("  %-24s dec=%v enc=%v lp=%v max=%dx%d rc=%#x packed=%#x refs=%#x slices=%d",
				c.Name, c.Decode, c.Encode, c.EncodeLP, c.MaxWidth, c.MaxHeight, c.RateControl, c.PackedHeaders, c.MaxRefFrames, c.MaxSlices)
		}
		t.Logf("  image formats: %d", len(d.ImageFormats))
	}
}

func TestOpenMissingDevice(t *testing.T) {
	d, err := openDevice("/nonexistent/renderD999")
	if err == nil || d != nil {
		t.Fatalf("got %v, %v", d, err)
	}
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
}
