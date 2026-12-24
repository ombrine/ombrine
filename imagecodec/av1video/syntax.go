package av1video

import (
	"browser/imagecodec/internal/avif/av1"
	"browser/imagecodec/internal/common"
)

// Header-only parsing for hardware decoders (media/codec/video/hw,
// platform/vaapi): the decoder's own sequence and frame header parsers
// with the reference state they read, run without decoding tiles. See
// HeaderParser.Parse.
type (
	HeaderParser = av1.HeaderParser
	TemporalUnit = av1.TemporalUnit
	ParsedFrame  = av1.ParsedFrame
	FrameHeader  = av1.FrameHeader
	SeqHeader    = av1.SeqHeader
	FilmGrain    = av1.FilmGrain
	Tile         = av1.Tile
)

// NewHeaderParser returns a header parser bounded by o's size limits.
func NewHeaderParser(o Options) *HeaderParser {
	l := common.Limits{MaxWidth: o.MaxWidth, MaxHeight: o.MaxHeight, MaxPixels: int64(o.MaxPixels)}
	return av1.NewHeaderParser(av1.Options{Limits: l})
}

// ApplyFilmGrain applies film grain to a decoded picture with the
// software decoder's synthesis (for drivers that do not apply it).
func ApplyFilmGrain(fg *FilmGrain, planes [3][]uint16, strides [3]int, w, h, subX, subY, bitDepth int,
	mono bool, matrix int) ([3][]uint16, [3]int, error) {
	return av1.ApplyFilmGrain(fg, planes, strides, w, h, subX, subY, bitDepth, mono, matrix)
}
