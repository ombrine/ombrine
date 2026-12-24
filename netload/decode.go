package netload

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"math"
	"strconv"
	"strings"
	"sync/atomic"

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

// acceptEncodingFor returns the Accept-Encoding header for a destination.
// Every destination gets every coding: all of them decode incrementally
// (stream.go), so a br or zstd document parses as it arrives.
func acceptEncodingFor(d Destination) string {
	return acceptEncoding
}

var (
	ErrTooLarge            = errors.New("netload: response body exceeds size limit")
	ErrDecompressionBomb   = errors.New("netload: decompression ratio limit exceeded")
	ErrUnsupportedEncoding = errors.New("netload: unsupported Content-Encoding")
	ErrTooManyEncodings    = errors.New("netload: too many nested Content-Encodings")
)

// Browser-wide ceiling on response bodies being read into memory
// (RES-01, RES-02). Each body is capped by its own limit (MaxBodySize,
// 50 MiB by default) and script requests by the page's network budget
// (webapi/netbudget.go), but many pages, frames and subresources reading
// large bodies at once could still add up to gigabytes. Every body read
// whole (readLimited) counts the bytes read so far in bufferedBodies
// until it returns; a read that takes the total past
// MaxBufferedBodies fails with ErrInsufficientResources.
var (
	bufferedBodies atomic.Int64
	// MaxBufferedBodies is the ceiling in bytes (<= 0: none).
	MaxBufferedBodies atomic.Int64
)

// ErrInsufficientResources is the error of a body read refused by the
// browser-wide buffer ceiling.
var ErrInsufficientResources = errors.New("netload: browser-wide network buffer ceiling reached (net::ERR_INSUFFICIENT_RESOURCES)")

func init() {
	if strconv.IntSize == 32 {
		MaxBufferedBodies.Store(512 << 20)
	} else {
		MaxBufferedBodies.Store(2 << 30)
	}
}

// BufferedBodyBytes returns the bytes of the bodies being read now (tests).
func BufferedBodyBytes() int64 { return bufferedBodies.Load() }

// ceilingReader counts what it reads in bufferedBodies.
type ceilingReader struct {
	r io.Reader
	n int64
}

func (c *ceilingReader) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	if k > 0 {
		c.n += int64(k)
		if t := bufferedBodies.Add(int64(k)); t > MaxBufferedBodies.Load() && MaxBufferedBodies.Load() > 0 {
			return k, ErrInsufficientResources
		}
	}
	return k, err
}

// readLimited reads r fully, failing with ErrTooLarge beyond limit bytes
// (and with ErrInsufficientResources at the browser-wide ceiling).
func readLimited(r io.Reader, limit int64, sizeHint int64) ([]byte, error) {
	cr := &ceilingReader{r: r}
	defer func() { bufferedBodies.Add(-cr.n) }()
	r = cr
	var buf bytes.Buffer
	// sizeHint comes from a Content-Length header, i.e. from the peer: use
	// it only for a modest initial reservation, so that a header alone
	// cannot make us allocate up to the full limit per request. The
	// buffer grows with the bytes that actually arrive.
	// bytes.MinRead more than the declared length: ReadFrom wants that
	// much room before every read, the one that finds the end included.
	// Without it a body of exactly the declared length was moved to a
	// buffer of twice the size whenever the allocation's rounding left
	// less (half of the bodies under 32 KB): encoded images, which their
	// documents keep, held up to twice their size.
	limit = min(limit, maxLiveStream)
	if sizeHint > 0 && sizeHint <= limit {
		buf.Grow(int(min(sizeHint, maxPrealloc)) + bytes.MinRead)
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
	if g.n > bombMinBytes && g.in <= math.MaxInt64/bombRatio && g.n > bombRatio*max(g.in, 1) {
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
// listed, so decoded in reverse). Every layer's decompression ratio is
// checked against the original wire input size so nested layers cannot
// multiply the ratio allowance, and every layer is charged to the
// browser-wide buffer ceiling (readLimited).
func decodeContent(raw []byte, codings []string, limit int64) ([]byte, error) {
	if len(codings) == 0 {
		return raw, nil
	}
	if len(codings) > maxContentEncodings {
		return nil, ErrTooManyEncodings
	}
	wireIn := int64(len(raw))
	data := raw
	for i := len(codings) - 1; i >= 0; i-- {
		var r io.Reader
		var errCap error
		limitBinds := true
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
			var capLim int64
			capLim, limitBinds = decodeCap(wireIn, limit)
			r, errCap = brotli.NewReader(bytes.NewReader(data), capLim), brotli.ErrTooLarge
		case "zstd":
			var capLim int64
			capLim, limitBinds = decodeCap(wireIn, limit)
			r, errCap = zstd.NewReader(bytes.NewReader(data), zstd.Options{MaxOutput: int(min(capLim, math.MaxInt)), MaxWindow: zstdMaxWindow}), zstd.ErrTooLarge
		default:
			return nil, ErrUnsupportedEncoding
		}
		out, err := readLimited(&bombGuard{r: r, in: wireIn, limit: limit}, limit, 0)
		if err != nil {
			if errCap != nil && errors.Is(err, errCap) {
				if limitBinds {
					return nil, ErrTooLarge
				}
				return nil, ErrDecompressionBomb
			}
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

// decodeCap computes the tighter of the body limit and the decompression
// ratio cap for wireIn compressed bytes.
func decodeCap(wireIn, limit int64) (capLim int64, limitBinds bool) {
	ratioCap := int64(math.MaxInt64)
	if n := max(wireIn, 1); n <= math.MaxInt64/bombRatio {
		ratioCap = max(bombMinBytes, bombRatio*n)
	}
	return min(limit, ratioCap), limit <= ratioCap
}

// decodeWhole runs a whole-buffer decoder under the same limits that
// bombGuard enforces for streaming decoders: the output may not exceed
// limit, nor exceed both bombMinBytes and bombRatio times the input. The
// decoder is given the smaller of the two caps, so it stops (without
// allocating further) as soon as either is crossed.
func decodeWhole(in []byte, limit int64, errTooLarge error, decode func([]byte, int) ([]byte, error)) ([]byte, error) {
	capLim, limitBinds := decodeCap(int64(len(in)), limit)
	c := min(capLim, int64(math.MaxInt))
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
	if maxBuf := MaxBufferedBodies.Load(); maxBuf > 0 {
		if bufferedBodies.Add(int64(len(out))) > maxBuf {
			bufferedBodies.Add(-int64(len(out)))
			return nil, ErrInsufficientResources
		}
		bufferedBodies.Add(-int64(len(out)))
	}
	return out, nil
}
