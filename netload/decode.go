package netload

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"math"
	"strings"

	"browser/internal/brotli"
	"browser/internal/zstd"
)

// Decompression limits.
const (
	maxContentEncodings = 2        // nested Content-Encoding layers
	bombRatio           = 100      // max output/input ratio ...
	bombMinBytes        = 10 << 20 // ... once output exceeds this
	maxPrealloc         = 1 << 20  // buffer reserved up front from a declared length
	// zstdMaxWindow is the largest zstd window accepted (RFC 9659 caps
	// the "zstd" content coding at 8 MiB).
	zstdMaxWindow = 8 << 20
)

// acceptEncoding is the Accept-Encoding request header value.
const acceptEncoding = "gzip, deflate, br, zstd"

// acceptEncodingDoc is the Accept-Encoding of top-level navigations: only
// the codings Stream decodes incrementally (streamable), so a document
// always parses as it arrives (preload scan, first paint before the last
// byte). internal/brotli and internal/zstd decode whole buffers; drop
// this once they stream (netload/TODO.md "Streaming").
const acceptEncodingDoc = "gzip, deflate"

// acceptEncodingFor returns the Accept-Encoding header for a destination.
func acceptEncodingFor(d Destination) string {
	if d == DestDocument {
		return acceptEncodingDoc
	}
	return acceptEncoding
}

var (
	ErrTooLarge            = errors.New("netload: response body exceeds size limit")
	ErrDecompressionBomb   = errors.New("netload: decompression ratio limit exceeded")
	ErrUnsupportedEncoding = errors.New("netload: unsupported Content-Encoding")
	ErrTooManyEncodings    = errors.New("netload: too many nested Content-Encodings")
)

// readLimited reads r fully, failing with ErrTooLarge beyond limit bytes.
func readLimited(r io.Reader, limit int64, sizeHint int64) ([]byte, error) {
	var buf bytes.Buffer
	// sizeHint comes from a Content-Length header, i.e. from the peer: use
	// it only for a modest initial reservation, so that a header alone
	// cannot make us allocate up to the full limit per request. The
	// buffer grows with the bytes that actually arrive.
	if sizeHint > 0 && sizeHint <= limit {
		buf.Grow(int(min(sizeHint, maxPrealloc)))
	}
	n, err := buf.ReadFrom(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if n > limit {
		return nil, ErrTooLarge
	}
	return buf.Bytes(), nil
}

// bombGuard wraps a decompressor's output, enforcing the size limit and
// the compression ratio limit.
type bombGuard struct {
	r     io.Reader
	in    int64
	n     int64
	limit int64
}

func (g *bombGuard) Read(p []byte) (int, error) {
	k, err := g.r.Read(p)
	g.n += int64(k)
	if g.n > g.limit {
		return k, ErrTooLarge
	}
	if g.n > bombMinBytes && g.n > bombRatio*max(g.in, 1) {
		return k, ErrDecompressionBomb
	}
	return k, err
}

// parseContentEncoding returns the codings in the order they were applied.
func parseContentEncoding(values []string) []string {
	var out []string
	for _, v := range values {
		for _, t := range strings.Split(v, ",") {
			t = strings.ToLower(trimHTTPWhitespace(t))
			if t != "" && t != "identity" {
				out = append(out, t)
			}
			if len(out) > 16 {
				return out
			}
		}
	}
	return out
}

// decodeContent undoes Content-Encoding codings on raw (applied in order
// listed, so decoded in reverse).
func decodeContent(raw []byte, codings []string, limit int64) ([]byte, error) {
	if len(codings) == 0 {
		return raw, nil
	}
	if len(codings) > maxContentEncodings {
		return nil, ErrTooManyEncodings
	}
	data := raw
	for i := len(codings) - 1; i >= 0; i-- {
		var r io.Reader
		switch codings[i] {
		case "gzip", "x-gzip":
			zr, err := gzip.NewReader(bytes.NewReader(data))
			if err != nil {
				return nil, err
			}
			r = zr
		case "deflate":
			// "deflate" should be zlib-wrapped, but raw deflate is common.
			if len(data) >= 2 && (uint16(data[0])<<8|uint16(data[1]))%31 == 0 && data[0]&0x0f == 8 {
				zr, err := zlib.NewReader(bytes.NewReader(data))
				if err != nil {
					return nil, err
				}
				r = zr
			} else {
				r = flate.NewReader(bytes.NewReader(data))
			}
		case "br":
			out, err := decodeWhole(data, limit, brotli.ErrTooLarge, func(src []byte, max int) ([]byte, error) {
				return brotli.Decode(src, max)
			})
			if err != nil {
				return nil, err
			}
			data = out
			continue
		case "zstd":
			out, err := decodeWhole(data, limit, zstd.ErrTooLarge, func(src []byte, max int) ([]byte, error) {
				return zstd.DecodeOptions(src, zstd.Options{MaxOutput: max, MaxWindow: zstdMaxWindow})
			})
			if err != nil {
				return nil, err
			}
			data = out
			continue
		default:
			return nil, ErrUnsupportedEncoding
		}
		out, err := readLimited(&bombGuard{r: r, in: int64(len(data)), limit: limit}, limit, 0)
		if err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) && len(out) > 0 {
				// Truncated stream: browsers render what arrived.
			} else {
				return nil, err
			}
		}
		data = out
	}
	return data, nil
}

// decodeWhole runs a whole-buffer decoder under the same limits that
// bombGuard enforces for streaming decoders: the output may not exceed
// limit, nor exceed both bombMinBytes and bombRatio times the input. The
// decoder is given the smaller of the two caps, so it stops (without
// allocating further) as soon as either is crossed.
func decodeWhole(in []byte, limit int64, errTooLarge error, decode func([]byte, int) ([]byte, error)) ([]byte, error) {
	ratioCap := int64(math.MaxInt64)
	if n := max(int64(len(in)), 1); n <= math.MaxInt64/bombRatio {
		ratioCap = max(bombMinBytes, bombRatio*n)
	}
	limitBinds := limit <= ratioCap
	c := min(limit, ratioCap, int64(math.MaxInt))
	out, err := decode(in, int(c))
	if err != nil {
		if errors.Is(err, errTooLarge) {
			if limitBinds {
				return nil, ErrTooLarge
			}
			return nil, ErrDecompressionBomb
		}
		return nil, err
	}
	return out, nil
}
