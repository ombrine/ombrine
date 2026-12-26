//go:build darwin && !ios

package vt_test

import (
	"testing"

	"browser/media"

	"browser/media/codec/video/hw/hwtest"
	_ "browser/media/codec/video/hw/vt"
)

func TestPCMDecodeIsExact(t *testing.T) { hwtest.PCMDecodeIsExact(t) }

func TestDecodeMP4(t *testing.T) {
	hwtest.DecodeMP4(t, "../../h264/testdata/high.mp4", media.CodecH264, 100, 60)
}

func TestDecodeHEVCMP4(t *testing.T) {
	hwtest.DecodeMP4(t, "../../hevc/testdata/hevc8.mp4", media.CodecHEVC, 96, 64)
}

func TestEncodeDecodeRoundTrip(t *testing.T) { hwtest.EncodeDecodeRoundTrip(t) }

func TestConformance(t *testing.T) { hwtest.RunConformance(t) }
