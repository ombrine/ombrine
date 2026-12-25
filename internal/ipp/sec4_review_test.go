package ipp

import (
	"errors"
	"net/netip"
	"testing"
)

// PRT-6 [Medium]: cloud metadata IP (169.254.169.254) must be refused by LocalAddr and NewDevice.
func TestSec4RejectsCloudMetadata(t *testing.T) {
	imds := netip.MustParseAddr("169.254.169.254")
	if LocalAddr(imds) {
		t.Errorf("LocalAddr(%s) = true, want false", imds)
	}
	if _, err := NewDevice("ipp://169.254.169.254/latest/meta-data/", Config{}); !errors.Is(err, ErrNotLocal) {
		t.Errorf("NewDevice(IMDS): err=%v, want ErrNotLocal", err)
	}
}
