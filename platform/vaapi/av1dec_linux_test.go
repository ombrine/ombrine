//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"os"
	"testing"

	"browser/media"
)

func av1DecodeAvailable() bool {
	for _, info := range Probe() {
		if len(av1DeviceProfiles(&info)) > 0 {
			return true
		}
	}
	return false
}

// TestAV1Vectors runs the libaom test vectors (or any IVF with per-frame
// MD5 lists) in $AV1_VECTORS on the VA decoder ($AV1_FILTER restricts by
// substring); with $AV1_GO_GRAIN set, film grain runs in Go instead of
// the driver.
func TestAV1Vectors(t *testing.T) {
	if !av1DecodeAvailable() {
		t.Skip("no VA-API AV1 decode")
	}
	if goGrainEnv() {
		av1DriverGrain = false
		defer func() { av1DriverGrain = true }()
	}
	runVectorDir(t, "AV1_VECTORS", "AV1_FILTER", media.CodecAV1, []string{"av1-", "av1core-"})
}

func goGrainEnv() bool { return os.Getenv("AV1_GO_GRAIN") != "" }
