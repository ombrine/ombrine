package jpx

import (
	"errors"
	"fmt"
)

// Errors. Returned errors wrap one of these with details; test with
// errors.Is.
var (
	// ErrFormat reports malformed data (bad signature, bad marker
	// segments, inconsistent sizes).
	ErrFormat = errors.New("jpx: invalid JPEG 2000 data")
	// ErrUnsupported reports valid data using a feature this decoder does
	// not implement (Part 2 wavelets, HTJ2K code-blocks, more than
	// MaxComponents components, samples deeper than MaxPrecision bits).
	ErrUnsupported = errors.New("jpx: unsupported JPEG 2000 feature")
	// ErrLimit reports an image larger than Options.MaxPixels or the
	// fixed structural caps.
	ErrLimit = errors.New("jpx: image exceeds decoder limits")
)

// Limits. Inputs beyond these are rejected before any large allocation.
const (
	// DefaultMaxPixels is the default Options.MaxPixels.
	DefaultMaxPixels = 64 << 20
	// MaxComponents caps the number of codestream components (the
	// standard allows 16384).
	MaxComponents = 256
	// MaxPrecision caps the component bit depth (the standard allows 38).
	MaxPrecision = 24
	// MaxLevels is the maximum number of decomposition levels (per the
	// standard).
	MaxLevels = 32
	// MaxTiles is the maximum number of tiles (Isot is a 16-bit index).
	MaxTiles = 65535

	maxSide         = 1 << 30 // full-resolution width or height
	maxPixelsCeil   = 1 << 36 // Options.MaxPixels is clamped to this
	maxCmapChannels = 1024
)

// ColorSpace is the colour space announced by the JP2 'colr' box.
type ColorSpace int

// Colour spaces. Decode converts YCC data to RGB and reports CSsRGB, so
// CSsYCC is defined for completeness only.
const (
	// CSUnknown: no 'colr' box (raw codestream) or an enumerated space
	// this package does not classify; interpret by NumComps.
	CSUnknown ColorSpace = iota
	// CSGray is enumerated greyscale (EnumCS 17).
	CSGray
	// CSsRGB is sRGB (EnumCS 16) and the RGB-like e-sRGB (20) and
	// ROMM-RGB (21), and any YCC space after conversion to RGB.
	CSsRGB
	// CSsYCC is sYCC (EnumCS 18); never returned by Decode, which
	// converts it to RGB.
	CSsYCC
	// CSCMYK is CMYK (EnumCS 12); YCCK (13) is converted to CMYK.
	CSCMYK
	// CSICC means the colour space is described by Image.ICC (restricted
	// or full ICC 'colr' methods 2 and 3).
	CSICC
	// CSLab is CIELab (EnumCS 14); samples are returned unconverted.
	CSLab
)

var csNames = [...]string{"unknown", "gray", "sRGB", "sYCC", "CMYK", "ICC", "Lab"}

func (c ColorSpace) String() string {
	if c >= 0 && int(c) < len(csNames) {
		return csNames[c]
	}
	return fmt.Sprintf("ColorSpace(%d)", int(c))
}

// Options configures a decode. The zero value is valid.
type Options struct {
	// MaxPixels bounds width*height of the decoded image and also the
	// total number of decoded component samples (the sum over components
	// of their possibly subsampled sizes). Zero or negative means
	// DefaultMaxPixels; values above 2^36 are clamped. Checked before any
	// image-sized allocation; the
	// per-code-block bookkeeping and tier-1 work budgets are derived from
	// it as well.
	MaxPixels int64
	// Reduce discards the Reduce highest resolution levels (each halves
	// both dimensions, rounding up), which is much faster for thumbnails.
	// It is clamped to the smallest number of decomposition levels used
	// by any tile-component. 0 means full resolution.
	Reduce int
}

// Image is a decoded JPEG 2000 image.
type Image struct {
	// Width and Height are the image size on the (possibly reduced)
	// reference grid, i.e. Xsiz-XOsiz by Ysiz-YOsiz at full resolution.
	Width, Height int
	// NumComps is the number of interleaved samples per pixel in Data,
	// after applying a JP2 palette (pclr + cmap) when present.
	NumComps int
	// Data holds Width*Height*NumComps samples, row-major and pixel
	// interleaved, 8 bits per sample: deeper samples are scaled down,
	// shallower ones scaled up to the full 0..255 range, signed samples
	// are offset by half their range. Subsampled components are
	// upsampled to the full grid (nearest neighbour), YCC data (sYCC,
	// YCbCr, YCCK) is converted to RGB (CMYK for YCCK), and channels are
	// reordered as described by a 'cdef' box (colour channels in
	// association order, then the opacity channel).
	Data []byte
	// ColorSpace is the colour space from the JP2 'colr' box, CSUnknown
	// for raw codestreams.
	ColorSpace ColorSpace
	// ICC is a copy of the raw ICC profile when ColorSpace == CSICC.
	ICC []byte
	// AlphaComp is the index in a pixel of an opacity channel from the
	// 'cdef' box (PDF SMaskInData), or -1 if there is none.
	AlphaComp int
	// Signed reports, per output component, whether the source samples
	// were signed (informational: Data is always unsigned).
	Signed []bool
}

// DecodeConfig returns the image size and the number of output components
// (after a palette) without decoding sample data. data is a JP2 file or a
// raw codestream, as for Decode. The size is at full resolution.
func DecodeConfig(data []byte) (width, height, numComps int, err error) {
	defer func() {
		if r := recover(); r != nil {
			width, height, numComps = 0, 0, 0
			err = fmt.Errorf("%w: internal error: %v", ErrFormat, r)
		}
	}()
	box, err := parseContainer(data)
	if err != nil {
		return 0, 0, 0, err
	}
	siz, err := parseSIZOnly(box.codestream)
	if err != nil {
		return 0, 0, 0, err
	}
	width = int(siz.x1 - siz.x0)
	height = int(siz.y1 - siz.y0)
	numComps = len(siz.comps)
	if box.pal != nil && len(box.cmap) > 0 {
		numComps = len(box.cmap)
	}
	return width, height, numComps, nil
}

// Decode decodes a JPEG 2000 image: a JP2/JPX file (box structure, as
// embedded in PDF with /JPXDecode) or a raw J2K codestream (starting with
// the SOC marker FF4F). Truncated or partly damaged tile data is common in
// the wild and is tolerated: whatever was decoded is returned with a nil
// error (missing code-block data decodes as zero coefficients, i.e. a flat
// mid-grey contribution), as other PDF viewers do. Errors are returned
// only when the headers are unusable or a limit is exceeded.
func Decode(data []byte, o Options) (img *Image, err error) {
	defer func() {
		if r := recover(); r != nil {
			img = nil
			err = fmt.Errorf("%w: internal error: %v", ErrFormat, r)
		}
	}()
	maxPix := o.MaxPixels
	if maxPix <= 0 {
		maxPix = DefaultMaxPixels
	}
	maxPix = min(maxPix, maxPixelsCeil)
	box, err := parseContainer(data)
	if err != nil {
		return nil, err
	}
	cs, err := parseCodestream(box.codestream)
	if err != nil {
		return nil, err
	}
	d, err := newDecoder(cs, box, maxPix, o.Reduce)
	if err != nil {
		return nil, err
	}
	return d.decode()
}
