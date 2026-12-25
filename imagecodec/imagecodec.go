// Package imagecodec decodes PNG/APNG, JPEG, GIF, WebP, AVIF, BMP and
// ICO/CUR images with decoders written from scratch in pure Go for
// untrusted network input. No stdlib or x/image decoders are used;
// DEFLATE, LZW, Huffman, VP8/VP8L, AV1, the IDCT and the HEIF container
// are all implemented in internal packages.
//
// Safety model:
//   - Dimensions are checked against Limits before any pixel buffer is
//     allocated; size arithmetic is overflow-checked.
//   - Decompression is bounded by the size the header implies; LZW tables
//     are fixed-size; animations are bounded in frame count and total
//     composed pixels.
//   - Decoders are designed not to panic; as a last line of defense every
//     entry point recovers panics and reports them as ErrFormat.
//   - Truncated input yields the partially decoded image together with an
//     error wrapping ErrTruncated, which callers (browsers) may ignore.
//
// Returned still images have bounds starting at (0,0). Their concrete
// types are the natural ones for the data: *image.Gray, *image.Paletted,
// *image.RGBA (opaque or premultiplied), *image.NRGBA (with alpha), and
// for 16-bit PNGs *image.Gray16, *image.RGBA64 or *image.NRGBA64.
package imagecodec

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/color"
	"io"

	"browser/imagecodec/internal/avif"
	"browser/imagecodec/internal/bmp"
	"browser/imagecodec/internal/common"
	"browser/imagecodec/internal/gif"
	"browser/imagecodec/internal/jpeg"
	"browser/imagecodec/internal/png"
	"browser/imagecodec/internal/webp"
)

// Limits bounds the resources one decode may use. Zero fields mean the
// default (see DefaultLimits).
type Limits = common.Limits

// Options configures a decode beyond limits. The zero value is valid.
type Options = common.Options

// Animation holds all frames of an animated image composed onto the full
// canvas as premultiplied RGBA, with per-frame delays. LoopCount is 0 for
// "loop forever", n>0 for "play n times in total", and -1 for "play once"
// (no looping information, e.g. still images or GIFs without a NETSCAPE
// extension).
type Animation = common.Animation

// Errors. Returned errors wrap one of these with details; test with
// errors.Is.
var (
	ErrFormat      = common.ErrFormat
	ErrUnsupported = common.ErrUnsupported
	ErrLimit       = common.ErrLimit
	ErrTruncated   = common.ErrTruncated
)

// Default limit values.
const (
	DefaultMaxPixels           = common.DefaultMaxPixels
	DefaultMaxDim              = common.DefaultMaxDim
	DefaultMaxFrames           = common.DefaultMaxFrames
	DefaultMaxTotalFramePixels = common.DefaultMaxTotalFramePixels
	DefaultMaxInputBytes       = common.DefaultMaxInputBytes
)

// DefaultLimits returns the default limits: 64M pixels, 32768 per side,
// 1000 frames, 128M total composed frame pixels, 256 MiB of input.
func DefaultLimits() Limits { return common.DefaultLimits() }

// Format names returned by Sniff and the decoders.
const (
	FormatPNG  = "png"
	FormatJPEG = "jpeg"
	FormatGIF  = "gif"
	FormatWebP = "webp"
	FormatBMP  = "bmp"
	FormatICO  = "ico" // also CUR
	FormatAVIF = "avif"
)

type codec struct {
	config func([]byte, common.Options) (image.Config, error)
	decode func([]byte, common.Options) (image.Image, error)
	all    func([]byte, common.Options) (*common.Animation, error)
	orient func([]byte) int
}

func noOrientation([]byte) int { return 1 }

var codecs = map[string]codec{
	FormatPNG:  {png.DecodeConfig, png.Decode, png.DecodeAll, png.Orientation},
	FormatJPEG: {jpeg.DecodeConfig, jpeg.Decode, jpeg.DecodeAll, jpeg.Orientation},
	FormatGIF:  {gif.DecodeConfig, gif.Decode, gif.DecodeAll, noOrientation},
	FormatWebP: {webp.DecodeConfig, webp.Decode, webp.DecodeAll, webp.Orientation},
	FormatBMP:  {bmp.DecodeConfig, bmp.Decode, bmp.DecodeAll, noOrientation},
	FormatICO:  {bmp.DecodeICOConfig, bmp.DecodeICO, bmp.DecodeICOAll, noOrientation},
	FormatAVIF: {avif.DecodeConfig, avif.Decode, avif.DecodeAll, avif.Orientation},
}

// Sniff identifies the image format from its first bytes (at least 12
// bytes are needed for WebP and AVIF; fewer suffice for the others; AVIF
// files whose major brand is not avif/avis are recognized from the
// compatible brands when the whole ftyp box is present). It returns one
// of the Format* names, or "" if unknown.
func Sniff(header []byte) string {
	h := header
	switch {
	case len(h) >= 8 && string(h[:8]) == "\x89PNG\r\n\x1a\n":
		return FormatPNG
	case len(h) >= 3 && h[0] == 0xff && h[1] == 0xd8 && h[2] == 0xff:
		return FormatJPEG
	case len(h) >= 6 && (string(h[:6]) == "GIF87a" || string(h[:6]) == "GIF89a"):
		return FormatGIF
	case len(h) >= 12 && string(h[:4]) == "RIFF" && string(h[8:12]) == "WEBP":
		return FormatWebP
	case len(h) >= 2 && h[0] == 'B' && h[1] == 'M':
		return FormatBMP
	case avif.Sniff(h): // before ICO: an ftyp box of 256 bytes starts 00 00 01 00
		return FormatAVIF
	case len(h) >= 4 && h[0] == 0 && h[1] == 0 && (h[2] == 1 || h[2] == 2) && h[3] == 0:
		return FormatICO
	}
	return ""
}

// sniffMinBytes is enough header for Sniff to recognize every format.
const sniffMinBytes = 12

// readAll reads r fully, up to max bytes. It returns ErrLimit if the input
// is larger. A read error other than EOF is returned with the data read so
// far.
func readAll(r io.Reader, max int64) ([]byte, error) {
	var buf bytes.Buffer
	n, err := buf.ReadFrom(io.LimitReader(r, max+1))
	if n > max {
		return nil, common.Errorf(ErrLimit, "input larger than %d bytes", max)
	}
	return buf.Bytes(), err
}

// recoverPanics is cleared by fuzz tests so that decoder panics surface.
var recoverPanics = true

// guard converts a panic into ErrFormat. It must be deferred directly.
func guard(err *error) {
	if !recoverPanics {
		return
	}
	if r := recover(); r != nil {
		*err = common.Errorf(ErrFormat, "decoder panic: %v", r)
	}
}

func unknownFormat(data []byte) error {
	if len(data) < sniffMinBytes {
		return common.Errorf(ErrTruncated, "too little data to identify format")
	}
	return common.Errorf(ErrFormat, "unknown image format")
}

// withReadErr attaches a read error to the decode result: the data was cut
// short, so the result is reported as truncated.
func withReadErr(err, readErr error) error {
	if readErr == nil {
		return err
	}
	re := fmt.Errorf("%w: read error: %w", ErrTruncated, readErr)
	if err == nil {
		return re
	}
	return errors.Join(err, re)
}

// DecodeConfig returns the dimensions and color model of the image and its
// format, reading only as much input as needed for the headers.
func DecodeConfig(r io.Reader, l Limits) (image.Config, string, error) {
	return DecodeConfigOptions(r, Options{Limits: l})
}

// DecodeConfigOptions is DecodeConfig with full options.
func DecodeConfigOptions(r io.Reader, o Options) (cfg image.Config, format string, err error) {
	defer guard(&err)
	o = o.Norm()
	max := o.Limits.MaxInputBytes
	buf := make([]byte, 0, 4096)
	chunk := 4096
	eof := false
	var readErr error
	for {
		// Read the next chunk.
		if !eof {
			want := chunk
			if int64(len(buf))+int64(want) > max {
				want = int(max - int64(len(buf)))
			}
			if want > 0 {
				if cap(buf)-len(buf) < want {
					ncap := cap(buf) * 2
					if ncap < len(buf)+want {
						ncap = len(buf) + want
					}
					if int64(ncap) > max {
						ncap = int(max)
					}
					nb := make([]byte, len(buf), ncap)
					copy(nb, buf)
					buf = nb
				}
				n, e := io.ReadFull(r, buf[len(buf):len(buf)+want])
				buf = buf[:len(buf)+n]
				if e != nil {
					eof = true
					if e != io.EOF && e != io.ErrUnexpectedEOF {
						readErr = e
					}
				}
			} else {
				// Probe one byte past max to report ErrLimit on oversize inputs.
				var probe [1]byte
				n, e := r.Read(probe[:])
				if n > 0 {
					return image.Config{}, "", common.Errorf(ErrLimit, "input larger than %d bytes", max)
				}
				eof = true
				if e != nil && e != io.EOF {
					readErr = e
				}
			}
		}
		format = Sniff(buf)
		if format == "" {
			if len(buf) < sniffMinBytes && !eof {
				continue
			}
			return image.Config{}, "", withReadErr(unknownFormat(buf), readErr)
		}
		cfg, err = codecs[format].config(buf, o)
		if err == nil {
			return cfg, format, nil
		}
		if eof && format == FormatICO && errors.Is(err, ErrTruncated) {
			if c2, e2 := bmp.DecodeICOConfigComplete(buf, o); e2 == nil {
				return c2, format, nil
			}
		}
		if !errors.Is(err, ErrTruncated) || eof {
			return image.Config{}, format, withReadErr(err, readErr)
		}
		if int64(chunk) < max/2 {
			chunk *= 2
		} else {
			chunk = int(max)
		}
	}
}

// Info is what an image's headers tell before it is decoded (DecodeInfo).
type Info struct {
	image.Config
	Format string
	// WorkingBytes estimates the peak memory DecodeBytes needs for the
	// first frame: the returned image and the decoder's own buffers, not
	// the input. Callers can admit a decode by it before anything is
	// allocated.
	WorkingBytes int64
}

// DecodeInfo returns the size, color model and format of an in-memory
// image, as DecodeConfigOptions does, and an estimate of the memory
// decoding it takes.
func DecodeInfo(data []byte, o Options) (info Info, err error) {
	defer guard(&err)
	o = o.Norm()
	if int64(len(data)) > o.Limits.MaxInputBytes {
		return Info{}, common.Errorf(ErrLimit, "input larger than %d bytes", o.Limits.MaxInputBytes)
	}
	format := Sniff(data)
	if format == "" {
		return Info{}, unknownFormat(data)
	}
	var cfg image.Config
	if format == FormatICO {
		cfg, err = bmp.DecodeICOConfigComplete(data, o)
	} else {
		cfg, err = codecs[format].config(data, o)
	}
	if err != nil {
		return Info{Format: format}, err
	}
	info = Info{Config: cfg, Format: format, WorkingBytes: plainWorkingBytes(cfg, format)}
	switch format {
	case FormatAVIF:
		// AV1 planes are padded 16-bit samples, grids and alpha planes
		// add canvases: the container knows.
		ws, err := avif.WorkingSet(data, o)
		if err != nil {
			return Info{Format: format}, err
		}
		info.WorkingBytes = ws
	case FormatICO:
		// DecodeICO may fall back past a corrupt preferred entry; account for
		// the worst-case candidate entry's working memory.
		for _, ec := range bmp.ICOConfigs(data, o) {
			if ws := plainWorkingBytes(ec, FormatICO); ws > info.WorkingBytes {
				info.WorkingBytes = ws
			}
		}
	}
	return info, nil
}

// plainWorkingBytes estimates the decode memory of formats whose decoders
// hold about one intermediate copy of the picture (scanlines, planes)
// besides the result; progressive JPEG also keeps every coefficient.
func plainWorkingBytes(cfg image.Config, format string) int64 {
	px := int64(cfg.Width) * int64(cfg.Height)
	bpp := int64(4)
	switch cfg.ColorModel {
	case color.GrayModel, color.AlphaModel:
		bpp = 1
	case color.Gray16Model, color.Alpha16Model:
		bpp = 2
	case color.RGBA64Model, color.NRGBA64Model:
		bpp = 8
	default:
		if _, ok := cfg.ColorModel.(color.Palette); ok {
			bpp = 1
		}
	}
	n := 2 * bpp * px
	if format == FormatJPEG {
		n += 6 * px // int16 coefficients of three full-size components
	}
	return n + 64<<10
}

// Decode decodes the first frame of an image. On truncated input it
// returns the partial image along with an error wrapping ErrTruncated. For
// other errors the image may also be non-nil (a partial decode); callers
// that want strictness should treat any error as failure.
func Decode(r io.Reader, l Limits) (image.Image, string, error) {
	return DecodeOptions(r, Options{Limits: l})
}

// DecodeOptions is Decode with full options.
func DecodeOptions(r io.Reader, o Options) (image.Image, string, error) {
	o = o.Norm()
	data, readErr := readAll(r, o.Limits.MaxInputBytes)
	if data == nil && readErr != nil && errors.Is(readErr, ErrLimit) {
		return nil, "", readErr
	}
	m, f, err := DecodeBytes(data, o)
	return m, f, withReadErr(err, readErr)
}

// DecodeBytes decodes the first frame of an in-memory image.
func DecodeBytes(data []byte, o Options) (m image.Image, format string, err error) {
	defer guard(&err)
	o = o.Norm()
	if int64(len(data)) > o.Limits.MaxInputBytes {
		return nil, "", common.Errorf(ErrLimit, "input larger than %d bytes", o.Limits.MaxInputBytes)
	}
	format = Sniff(data)
	if format == "" {
		return nil, "", unknownFormat(data)
	}
	m, err = codecs[format].decode(data, o)
	return m, format, err
}

// DecodeAll decodes all frames of an animated image (APNG, GIF, animated
// WebP), composed onto the full canvas. Still images yield one frame, and
// so do animated AVIF files for now (their first frame). On
// truncated input the frames decoded so far are returned with an error
// wrapping ErrTruncated; when a frame limit is hit, the frames within the
// limit are returned with an error wrapping ErrLimit.
func DecodeAll(r io.Reader, l Limits) (*Animation, error) {
	return DecodeAllOptions(r, Options{Limits: l})
}

// DecodeAllOptions is DecodeAll with full options.
func DecodeAllOptions(r io.Reader, o Options) (*Animation, error) {
	o = o.Norm()
	data, readErr := readAll(r, o.Limits.MaxInputBytes)
	if data == nil && readErr != nil && errors.Is(readErr, ErrLimit) {
		return nil, readErr
	}
	a, _, err := DecodeAllBytes(data, o)
	return a, withReadErr(err, readErr)
}

// DecodeAllBytes is DecodeAll for in-memory data; it also returns the
// format name.
func DecodeAllBytes(data []byte, o Options) (a *Animation, format string, err error) {
	defer guard(&err)
	o = o.Norm()
	if int64(len(data)) > o.Limits.MaxInputBytes {
		return nil, "", common.Errorf(ErrLimit, "input larger than %d bytes", o.Limits.MaxInputBytes)
	}
	format = Sniff(data)
	if format == "" {
		return nil, "", unknownFormat(data)
	}
	// Cap single-frame pixels to MaxTotalFramePixels for still-only formats so
	// oversize stills are rejected from headers before allocating pixels.
	// Animated formats (GIF, PNG, WebP) enforce MaxTotalFramePixels lazily
	// before allocating their canvas.
	if format != FormatGIF && format != FormatPNG && format != FormatWebP &&
		o.Limits.MaxPixels > o.Limits.MaxTotalFramePixels {
		o.Limits.MaxPixels = o.Limits.MaxTotalFramePixels
	}
	a, err = codecs[format].all(data, o)
	if a != nil {
		// The animated decoders charge every composed frame against
		// MaxTotalFramePixels as they go; still images are wrapped into a
		// single frame without consulting it. Enforce it for every result
		// so that the limit means the same for all formats.
		if px := int64(len(a.Frames)) * int64(a.Width) * int64(a.Height); px > o.Limits.MaxTotalFramePixels {
			return nil, format, common.Errorf(ErrLimit, "total frame pixels exceed %d", o.Limits.MaxTotalFramePixels)
		}
	}
	return a, format, err
}

// Orientation returns the EXIF orientation (1..8, as defined by EXIF/TIFF)
// stored in a JPEG (APP1), WebP (EXIF chunk) or PNG (eXIf chunk), or 1 if
// there is none. The decoders never rotate; callers apply it (CSS
// image-orientation: from-image). AVIF is the exception: its irot/imir
// properties are applied by the decoder and Orientation reports 1.
//
//	1 normal            2 mirror horizontal
//	3 rotate 180        4 mirror vertical
//	5 mirror h + rotate 270 CW   6 rotate 90 CW
//	7 mirror h + rotate 90 CW    8 rotate 270 CW
func Orientation(data []byte) (o int) {
	var err error
	defer func() {
		if err != nil {
			o = 1
		}
	}()
	defer guard(&err)
	f := Sniff(data)
	if f == "" {
		return 1
	}
	return codecs[f].orient(data)
}
