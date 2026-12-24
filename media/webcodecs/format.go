package webcodecs

import "strings"

// PixelFormat is a WebCodecs VideoPixelFormat.
type PixelFormat uint8

// Pixel formats, in VideoPixelFormat enum order.
const (
	FormatNone PixelFormat = iota
	I420
	I420P10
	I420P12
	I420A
	I420AP10
	I420AP12
	I422
	I422P10
	I422P12
	I422A
	I422AP10
	I422AP12
	I444
	I444P10
	I444P12
	I444A
	I444AP10
	I444AP12
	NV12
	RGBA
	RGBX
	BGRA
	BGRX
	formatCount
)

var formatNames = [formatCount]string{"", "I420", "I420P10", "I420P12", "I420A", "I420AP10", "I420AP12",
	"I422", "I422P10", "I422P12", "I422A", "I422AP10", "I422AP12",
	"I444", "I444P10", "I444P12", "I444A", "I444AP10", "I444AP12",
	"NV12", "RGBA", "RGBX", "BGRA", "BGRX"}

func (f PixelFormat) String() string {
	if f < formatCount {
		return formatNames[f]
	}
	return ""
}

// ParsePixelFormat maps a VideoPixelFormat enum value to a format
// (case-sensitive, as WebIDL enums are).
func ParsePixelFormat(s string) (PixelFormat, bool) {
	for i := PixelFormat(1); i < formatCount; i++ {
		if formatNames[i] == s {
			return i, true
		}
	}
	return FormatNone, false
}

// IsRGB reports a packed 4-byte RGB format.
func (f PixelFormat) IsRGB() bool { return f >= RGBA && f <= BGRX }

// IsYUVPlanar reports one of the I4xx formats.
func (f PixelFormat) IsYUVPlanar() bool { return f >= I420 && f <= I444AP12 }

// yuvIndex is the position of an I4xx format in its 6-format group
// (0: 8-bit, 1: 10, 2: 12, 3: alpha 8, 4: alpha 10, 5: alpha 12).
func (f PixelFormat) yuvIndex() int { return int(f-I420) % 6 }

// Chroma returns the subsampling of an I4xx or NV12 format: 420, 422 or
// 444 (0 for RGB).
func (f PixelFormat) Chroma() int {
	switch {
	case f == NV12:
		return 420
	case f >= I420 && f <= I420AP12:
		return 420
	case f >= I422 && f <= I422AP12:
		return 422
	case f >= I444 && f <= I444AP12:
		return 444
	}
	return 0
}

// BitDepth returns 8, 10 or 12.
func (f PixelFormat) BitDepth() int {
	if !f.IsYUVPlanar() {
		return 8
	}
	switch f.yuvIndex() % 3 {
	case 1:
		return 10
	case 2:
		return 12
	}
	return 8
}

// HasAlpha reports a format with an alpha channel (RGBA, BGRA, I4xxA*).
func (f PixelFormat) HasAlpha() bool {
	if f == RGBA || f == BGRA {
		return true
	}
	return f.IsYUVPlanar() && f.yuvIndex() >= 3
}

// Opaque returns the format without its alpha channel (I420A -> I420,
// RGBA -> RGBX, BGRA -> BGRX); other formats are returned unchanged.
func (f PixelFormat) Opaque() PixelFormat {
	switch {
	case f == RGBA:
		return RGBX
	case f == BGRA:
		return BGRX
	case f.IsYUVPlanar() && f.yuvIndex() >= 3:
		return f - 3
	}
	return f
}

// WithAlpha returns the alpha variant of an opaque YUV format.
func (f PixelFormat) withAlpha() PixelFormat {
	if f.IsYUVPlanar() && f.yuvIndex() < 3 {
		return f + 3
	}
	return f
}

// yuvFormat returns the I4xx format of a chroma subsampling and depth.
func yuvFormat(chroma, depth int, alpha bool) PixelFormat {
	base := I420
	switch chroma {
	case 422:
		base = I422
	case 444:
		base = I444
	}
	switch depth {
	case 10:
		base++
	case 12:
		base += 2
	}
	if alpha {
		base += 3
	}
	return base
}

// Planes returns the number of planes.
func (f PixelFormat) Planes() int {
	switch {
	case f.IsRGB():
		return 1
	case f == NV12:
		return 2
	case f.HasAlpha():
		return 4
	case f.IsYUVPlanar():
		return 3
	}
	return 0
}

// SampleBytes is the size in bytes of one sample of a plane (RGB: one
// pixel; NV12 plane 1: one U,V pair).
func (f PixelFormat) SampleBytes(plane int) int {
	switch {
	case f.IsRGB():
		return 4
	case f == NV12:
		if plane == 1 {
			return 2
		}
		return 1
	case f.BitDepth() > 8:
		return 2
	}
	return 1
}

// SubSampling returns the horizontal and vertical subsampling factors of
// a plane (1 or 2).
func (f PixelFormat) SubSampling(plane int) (sx, sy int) {
	if plane == 0 || plane == 3 || f.IsRGB() {
		return 1, 1
	}
	switch f.Chroma() {
	case 420:
		return 2, 2
	case 422:
		return 2, 1
	}
	return 1, 1
}

// rgbOrder returns the byte offsets of R, G, B, A in a pixel of an RGB
// format.
func (f PixelFormat) rgbOrder() (r, g, b, a int) {
	if f == BGRA || f == BGRX {
		return 2, 1, 0, 3
	}
	return 0, 1, 2, 3
}

// ColorSpace is a VideoColorSpace: the enum strings, "" for null.
// FullRange is -1 (null), 0 or 1.
type ColorSpace struct {
	Primaries, Transfer, Matrix string
	FullRange                   int8
}

// Null color space (every member null).
var NullColorSpace = ColorSpace{FullRange: -1}

// Default color spaces of frames built from buffers (Chromium: BT.709
// limited range for YUV, sRGB for RGB).
var (
	BT709ColorSpace = ColorSpace{Primaries: "bt709", Transfer: "bt709", Matrix: "bt709", FullRange: 0}
	SRGBColorSpace  = ColorSpace{Primaries: "bt709", Transfer: "iec61966-2-1", Matrix: "rgb", FullRange: 1}
	BT601ColorSpace = ColorSpace{Primaries: "smpte170m", Transfer: "smpte170m", Matrix: "smpte170m", FullRange: 0}
)

// Valid enum values of VideoColorSpaceInit members.
var (
	primariesNames = []string{"bt709", "bt470bg", "smpte170m", "bt2020", "smpte432"}
	transferNames  = []string{"bt709", "smpte170m", "iec61966-2-1", "linear", "pq", "hlg"}
	matrixNames    = []string{"rgb", "bt709", "bt470bg", "smpte170m", "bt2020-ncl"}
)

func inList(s string, l []string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// ValidPrimaries, ValidTransfer and ValidMatrix check enum values.
func ValidPrimaries(s string) bool { return inList(s, primariesNames) }
func ValidTransfer(s string) bool  { return inList(s, transferNames) }
func ValidMatrix(s string) bool    { return inList(s, matrixNames) }

// ColorSpaceFromInfo maps a bitstream colour description (H.273 codes)
// to WebCodecs names; codes without a WebCodecs name are null.
func ColorSpaceFromInfo(c ColorInfoLike) ColorSpace {
	cs := ColorSpace{FullRange: 0}
	if c.FullRange {
		cs.FullRange = 1
	}
	switch c.Primaries {
	case 1:
		cs.Primaries = "bt709"
	case 5:
		cs.Primaries = "bt470bg"
	case 6, 7:
		cs.Primaries = "smpte170m"
	case 9:
		cs.Primaries = "bt2020"
	case 12:
		cs.Primaries = "smpte432"
	}
	switch c.Transfer {
	case 1:
		cs.Transfer = "bt709"
	case 6, 14, 15:
		cs.Transfer = "smpte170m"
	case 13:
		cs.Transfer = "iec61966-2-1"
	case 8:
		cs.Transfer = "linear"
	case 16:
		cs.Transfer = "pq"
	case 18:
		cs.Transfer = "hlg"
	}
	switch c.Matrix {
	case 0:
		cs.Matrix = "rgb"
	case 1:
		cs.Matrix = "bt709"
	case 5:
		cs.Matrix = "bt470bg"
	case 6:
		cs.Matrix = "smpte170m"
	case 9:
		cs.Matrix = "bt2020-ncl"
	}
	return cs
}

// ColorInfoLike is the subset of media.ColorInfo the mapping needs
// (kept separate so the conversion is trivially testable).
type ColorInfoLike struct {
	Matrix, Primaries, Transfer int
	FullRange                   bool
}

// matrixCode returns the H.273 matrix code of a color space for YUV to
// RGB conversion (2 = unspecified).
func (cs ColorSpace) matrixCode() int {
	switch cs.Matrix {
	case "rgb":
		return 0
	case "bt709":
		return 1
	case "bt470bg":
		return 5
	case "smpte170m":
		return 6
	case "bt2020-ncl":
		return 9
	}
	return 2
}

func (cs ColorSpace) primariesCode() int {
	switch cs.Primaries {
	case "bt709":
		return 1
	case "bt470bg":
		return 5
	case "smpte170m":
		return 6
	case "bt2020":
		return 9
	case "smpte432":
		return 12
	}
	return 2
}

func (cs ColorSpace) transferCode() int {
	switch cs.Transfer {
	case "bt709":
		return 1
	case "smpte170m":
		return 6
	case "iec61966-2-1":
		return 13
	case "linear":
		return 8
	case "pq":
		return 16
	case "hlg":
		return 18
	}
	return 2
}

// SampleFormat is a WebCodecs AudioSampleFormat.
type SampleFormat uint8

// Audio sample formats in enum order.
const (
	SampleNone SampleFormat = iota
	U8
	S16
	S32
	F32
	U8Planar
	S16Planar
	S32Planar
	F32Planar
	sampleFormatCount
)

var sampleNames = [sampleFormatCount]string{"", "u8", "s16", "s32", "f32", "u8-planar", "s16-planar", "s32-planar", "f32-planar"}

func (f SampleFormat) String() string {
	if f < sampleFormatCount {
		return sampleNames[f]
	}
	return ""
}

// ParseSampleFormat maps an AudioSampleFormat enum value.
func ParseSampleFormat(s string) (SampleFormat, bool) {
	for i := SampleFormat(1); i < sampleFormatCount; i++ {
		if sampleNames[i] == s {
			return i, true
		}
	}
	return SampleNone, false
}

// Planar reports a planar format.
func (f SampleFormat) Planar() bool { return f >= U8Planar }

// Bytes is the size of one sample.
func (f SampleFormat) Bytes() int {
	switch f {
	case U8, U8Planar:
		return 1
	case S16, S16Planar:
		return 2
	case S32, S32Planar, F32, F32Planar:
		return 4
	}
	return 0
}

// interleavedOf returns the interleaved variant of f.
func (f SampleFormat) interleaved() SampleFormat {
	if f.Planar() {
		return f - 4
	}
	return f
}

// lowerASCII is strings.ToLower restricted to ASCII.
func lowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' || c >= 0x80 {
			return strings.Map(func(r rune) rune {
				if r >= 'A' && r <= 'Z' {
					return r + 32
				}
				return r
			}, s)
		}
	}
	return s
}
