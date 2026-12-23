package h264syntax

import (
	"errors"
	"fmt"
)

// ErrCorrupt is wrapped by every error caused by a bitstream that violates
// the H.264 syntax or semantics (out-of-range values, truncation, missing
// parameter sets).
var ErrCorrupt = errors.New("h264syntax: corrupt bitstream")

// ErrUnsupported is wrapped by errors for valid streams that use a feature
// this package does not handle (data partitioning, values beyond Limits).
var ErrUnsupported = errors.New("h264syntax: unsupported feature")

func corruptf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrCorrupt}, args...)...)
}

func unsupportedf(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrUnsupported}, args...)...)
}

// recoverErr converts a panic into an ErrCorrupt error. It is defence in
// depth only: no code path is expected to panic.
func recoverErr(err *error) {
	if r := recover(); r != nil {
		*err = corruptf("internal error: %v", r)
	}
}

// Limits bounds the resources a stream may make this package use. Zero
// fields take the defaults of DefaultLimits.
type Limits struct {
	// MaxNALSize is the largest NAL unit accepted, in bytes (escaped).
	MaxNALSize int
	// MaxNALsPerAU bounds the NAL units returned by one SplitAnnexB or
	// SplitAVCC call (one access unit or sample).
	MaxNALsPerAU int
	// MaxParamSetSize bounds an SPS or PPS NAL unit, in bytes.
	MaxParamSetSize int
	// MaxFrameMBs bounds PicWidthInMbs * FrameHeightInMbs.
	MaxFrameMBs int
	// MaxDimensionMBs bounds PicWidthInMbs and FrameHeightInMbs each.
	MaxDimensionMBs int
	// MaxSlicesPerPicture bounds the slices of one picture; further
	// slices are dropped with an error.
	MaxSlicesPerPicture int
}

// DefaultLimits returns the limits used for zero Limits fields: 16 MiB
// NAL units, 4096 NAL units per access unit, 64 KiB parameter sets,
// 139264 macroblocks per frame (level 6.2, 8192x4352) and 1024 macroblocks
// (16384 pixels) per dimension, 8160 slices per picture.
func DefaultLimits() Limits {
	return Limits{
		MaxNALSize:          16 << 20,
		MaxNALsPerAU:        4096,
		MaxParamSetSize:     64 << 10,
		MaxFrameMBs:         139264,
		MaxDimensionMBs:     1024,
		MaxSlicesPerPicture: 8160,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	if l.MaxNALSize <= 0 {
		l.MaxNALSize = d.MaxNALSize
	}
	if l.MaxNALsPerAU <= 0 {
		l.MaxNALsPerAU = d.MaxNALsPerAU
	}
	if l.MaxParamSetSize <= 0 {
		l.MaxParamSetSize = d.MaxParamSetSize
	}
	if l.MaxFrameMBs <= 0 {
		l.MaxFrameMBs = d.MaxFrameMBs
	}
	if l.MaxDimensionMBs <= 0 {
		l.MaxDimensionMBs = d.MaxDimensionMBs
	}
	if l.MaxSlicesPerPicture <= 0 {
		l.MaxSlicesPerPicture = d.MaxSlicesPerPicture
	}
	return l
}
