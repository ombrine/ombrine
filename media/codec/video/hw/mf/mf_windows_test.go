//go:build windows

package mf_test

import (
	"testing"

	"browser/media"

	"browser/media/codec/video/hw/hwtest"
	"browser/media/codec/video/hw/mf"
)

func TestPCMDecodeIsExact(t *testing.T) {
	t.Logf("hardware encoder MFTs: %q", mf.HardwareEncoders())
	hwtest.PCMDecodeIsExact(t)
}

func TestDecodeMP4(t *testing.T) {
	hwtest.DecodeMP4(t, "../../h264/testdata/high.mp4", media.CodecH264, 100, 60)
}

func TestDecodeHEVCMP4(t *testing.T) {
	hwtest.DecodeMP4(t, "../../hevc/testdata/hevc8.mp4", media.CodecHEVC, 96, 64)
}

func TestEncodeDecodeRoundTrip(t *testing.T) { hwtest.EncodeDecodeRoundTrip(t) }

func TestConformance(t *testing.T) { hwtest.RunConformance(t) }
