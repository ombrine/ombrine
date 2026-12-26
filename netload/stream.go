package netload

import (
	"bufio"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
	"time"
	"unicode/utf8"

	"browser/internal/brotli"
	"browser/internal/zstd"
)

// Streaming responses.
//
// A browser parses a navigation's HTML as it arrives: the preload scanner
// finds the style sheets and scripts in the <head> while the server is
// still sending (often rendering) the rest, and the first paint does not
// wait for the end of the document. FetchStream returns once the final
// response's headers and the first bytes of its body are in; Stream
// yields the remaining body, decoded (Content-Encoding) chunk by chunk
// under the same limits as Fetch: the body size limit on the bytes read
// and on the decoded bytes, the decompression ratio limit, the fetch
// timeout. A complete, cacheable body is stored in the HTTP cache at the
// end, as Fetch would have stored it.

const streamChunk = 32 << 10

// streamPrefixMax bounds the bytes FetchStream reads before returning
// beyond the minimum prefix (what has already arrived).
const streamPrefixMax = 16 << 10

// Stream is the rest of a streamed response body (FetchStream). It is not
// safe for concurrent use; Close must be called.
type Stream struct {
	r      io.Reader // decoded body
	body   io.Closer
	cancel context.CancelFunc
	raw    *countReader
	limit  int64
	n      int64 // decoded bytes, prefix included
	err    error
	buf    []byte

	// ft is the fetch timeout (download.go); idleTimeout, when > 0,
	// resets ft on every chunk read (DestMedia streams); strictEOF: a
	// truncated body ends with io.ErrUnexpectedEOF (downloads, live),
	// not io.EOF.
	ft          *fetchTimer
	idleTimeout time.Duration
	strictEOF   bool

	// tap is the Observer's view of the body (observer.go): chunks,
	// then the end once
	tap func(chunk []byte, err error)

	// cache store at the end (nil: not cached)
	store func(body []byte)
	acc   []byte
	accOK bool
	max   int64
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	k, err := c.r.Read(p)
	c.n += int64(k)
	return k, err
}

// streamable reports whether codings can be decoded incrementally: one
// layer of any supported coding (nested codings are read whole).
func streamable(codings []string) bool {
	switch len(codings) {
	case 0:
		return true
	case 1:
		switch codings[0] {
		case "gzip", "x-gzip", "deflate", "br", "zstd":
			return true
		}
	}
	return false
}

// newStream wraps a response body. The decoders are created lazily
// (gzip reads its header on creation).
func newStream(body io.ReadCloser, codings []string, limit int64) *Stream {
	raw := &countReader{r: io.LimitReader(body, limit+1)}
	s := &Stream{body: body, raw: raw, limit: limit}
	var coding string
	if len(codings) == 1 {
		coding = codings[0]
	}
	s.r = &lazyDecoder{coding: coding, src: raw, limit: limit}
	return s
}

// lazyDecoder creates the decompressor on first read.
type lazyDecoder struct {
	coding string
	src    io.Reader
	limit  int64 // decoded size cap (br, zstd stop before producing more)
	r      io.Reader
}

func (d *lazyDecoder) Read(p []byte) (int, error) {
	if d.r == nil {
		switch d.coding {
		case "":
			d.r = d.src
		case "gzip", "x-gzip":
			zr, err := gzip.NewReader(d.src)
			if err != nil {
				return 0, err
			}
			d.r = zr
		case "deflate":
			br := bufio.NewReader(d.src)
			if h, err := br.Peek(2); err == nil && (uint16(h[0])<<8|uint16(h[1]))%31 == 0 && h[0]&0x0f == 8 {
				zr, err := zlib.NewReader(br)
				if err != nil {
					return 0, err
				}
				d.r = zr
			} else {
				d.r = flate.NewReader(br)
			}
		case "br":
			d.r = brotli.NewReader(d.src, d.limit)
		case "zstd":
			d.r = zstd.NewReader(d.src, zstd.Options{MaxOutput: int(min(d.limit, math.MaxInt)), MaxWindow: zstdMaxWindow})
		default:
			return 0, ErrUnsupportedEncoding
		}
	}
	n, err := d.r.Read(p)
	if err != nil && (errors.Is(err, brotli.ErrTooLarge) || errors.Is(err, zstd.ErrTooLarge)) {
		err = ErrTooLarge // the decoder's cap is the body limit
	}
	return n, err
}

// read reads decoded bytes into p, enforcing the limits.
func (s *Stream) read(p []byte) (int, error) {
	k, err := s.r.Read(p)
	s.n += int64(k)
	switch {
	case s.raw.n > s.limit || s.n > s.limit:
		return k, ErrTooLarge
	case s.n > bombMinBytes && s.n > bombRatio*max(s.raw.n, 1):
		return k, ErrDecompressionBomb
	}
	return k, err
}

// readPrefix reads at least n decoded bytes, or up to the end.
func (s *Stream) readPrefix(n int) ([]byte, error) {
	if n <= 0 {
		return nil, nil // a live body (live.go): nothing is awaited
	}
	// at least n bytes, and whatever else is already there (up to
	// streamPrefixMax): a small document that arrived in one piece is
	// handed over whole
	out := make([]byte, 0, max(n, streamPrefixMax))
	for len(out) < n {
		if cap(out)-len(out) < 512 {
			out = append(out, make([]byte, 4096)...)[:len(out)]
		}
		k, err := s.read(out[len(out):cap(out)])
		out = out[:len(out)+k]
		if err != nil {
			s.account(out)
			return out, err
		}
	}
	s.account(out)
	return out, nil
}

func (s *Stream) account(b []byte) {
	if s.store == nil || !s.accOK {
		return
	}
	if int64(len(s.acc)+len(b)) > s.max {
		s.accOK, s.acc = false, nil
		return
	}
	s.acc = append(s.acc, b...)
}

// Next returns the next chunk of the decoded body. At the end of the
// body it returns io.EOF (a body cut short by the network ends as if
// complete: browsers render what arrived); other errors (ErrTooLarge,
// ErrDecompressionBomb, the fetch timeout, a cancelled context) end the
// stream too. The returned slice is valid until the next call.
func (s *Stream) Next() ([]byte, error) {
	if s.err != nil {
		return nil, s.err
	}
	if s.buf == nil {
		s.buf = make([]byte, streamChunk)
	}
	k, err := s.read(s.buf)
	if k > 0 {
		if s.idleTimeout > 0 {
			s.ft.reset(s.idleTimeout)
		}
		s.account(s.buf[:k])
		if s.tap != nil {
			s.tap(s.buf[:k], nil)
		}
	}
	if err != nil {
		truncated := errors.Is(err, io.ErrUnexpectedEOF)
		if err == io.EOF || truncated {
			if !truncated && s.store != nil && s.accOK {
				s.store(s.acc)
			}
			err = io.EOF
			if truncated && s.strictEOF {
				err = io.ErrUnexpectedEOF
			}
		} else {
			err = s.ft.timeoutErr(err)
		}
		s.err = err
		s.acc = nil
		s.Close()
		if k > 0 {
			return s.buf[:k], nil
		}
		return nil, err
	}
	return s.buf[:k], nil
}

// ReadAll reads the rest of the stream (for a caller that turns out to
// need the whole body) and closes it.
func (s *Stream) ReadAll() ([]byte, error) {
	var out []byte
	for {
		b, err := s.Next()
		out = append(out, b...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

// Close aborts the stream (idempotent).
func (s *Stream) Close() {
	if s.err == nil {
		s.err = io.ErrClosedPipe
	}
	if tap := s.tap; tap != nil {
		s.tap = nil
		tap(nil, s.err) // observer.go
	}
	if s.body != nil {
		s.body.Close()
		s.body = nil
	}
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// FetchStream is Fetch for a body the caller consumes as it arrives. If
// stream is nil, the response is complete (Response.Body holds the whole
// body): non-HTTP schemes, cache hits, bodiless responses, codings that
// cannot be decoded incrementally, or a body that ended within the
// prefix. Otherwise Response.Body holds the first bytes (enough for MIME
// and HTML encoding sniffing unless the Content-Type names a charset),
// stream yields the rest, and the caller must Close it; the fetch
// timeout keeps running until then.
func (l *Loader) FetchStream(ctx context.Context, req Request) (*Response, *Stream, error) {
	req.stream = true
	resp, err := l.Fetch(ctx, req)
	if err != nil || resp == nil {
		return resp, nil, err
	}
	s := resp.stream
	resp.stream = nil
	return resp, s, nil
}

// streamPrefixLen is how much of a streamed body FetchStream waits for:
// the MIME sniffing window (it also covers the 1024-byte <meta charset>
// prescan), or nothing when the Content-Type gives the type and charset.
func streamPrefixLen(values ...string) int {
	if mt, ok := ExtractMIMEType(values); ok && (mt.IsHTML() || mt.IsXML()) {
		if cs := mt.Param("charset"); cs != "" {
			if _, _, valid := LookupEncoding(cs); valid {
				return 3 // enough for a UTF-8/UTF-16 BOM override
			}
		}
	}
	return sniffLen
}

// streamHop turns a response whose body is to be streamed into a hop: it
// reads the prefix and, if the body continues, hands the body (and the
// fetch's cancel function, taken by Fetch) to a Stream. It returns nil,
// nil if the response is not streamed (the caller reads it whole).
func (l *Loader) streamHop(hresp *http.Response, codings []string, limit int64, store func([]byte), maxStore int64, live bool) (body []byte, s *Stream, err error) {
	s = newStream(hresp.Body, codings, limit)
	if store != nil {
		s.store, s.accOK, s.max = store, true, maxStore
	}
	prefix := streamPrefixLen(hresp.Header.Values("Content-Type")...)
	if live {
		prefix = 0 // returns at the headers (live.go)
	}
	pre, err := s.readPrefix(prefix)
	switch {
	case err == nil:
		return pre, s, nil
	case err == io.EOF, errors.Is(err, io.ErrUnexpectedEOF) && len(pre) > 0:
		// the whole body was in the prefix
		if err == io.EOF && s.store != nil && s.accOK {
			s.store(s.acc)
		}
		s.acc = nil
		return pre, nil, nil
	}
	return nil, nil, err
}

// cacheStoreFunc returns the function that stores a streamed body in the
// cache once complete, or nil if the response is not cacheable.
func (l *Loader) cacheStoreFunc(cache *Cache, partition string, u *url.URL, reqHeader http.Header, status int, header http.Header,
	reqTime, respTime time.Time, space AddressSpace) (func([]byte), int64) {
	if cache == nil {
		return nil, 0
	}
	maxEntry := cache.maxEntry()
	if !storable("GET", status, reqHeader, header, 0, maxEntry) {
		return nil, 0
	}
	return func(body []byte) {
		cache.storeSpace(partition, u, reqHeader, status, header, body, reqTime, respTime, space)
	}, maxEntry
}

// TextDecoder decodes a byte stream in one encoding (a canonical name, as
// returned by SniffHTMLEncodingParent) to UTF-8 chunk by chunk, with the
// same result as decoding the whole stream at once (DecodeHTMLParent):
// sequences split between chunks are completed, a BOM matching the
// encoding is dropped.
type TextDecoder struct {
	name    string
	d       *Decoder
	pend    []byte // undecided bytes (BOM check, a split UTF-8 sequence)
	started bool   // the BOM check is done
	repl    bool   // replacement: U+FFFD was emitted
}

// NewTextDecoder returns a decoder for a canonical encoding name; unknown
// names decode as UTF-8.
func NewTextDecoder(name string) *TextDecoder {
	t := &TextDecoder{name: name}
	if name != "UTF-8" && name != "replacement" {
		t.d = NewDecoder(name)
		if t.d == nil {
			t.name = "UTF-8"
		}
	}
	return t
}

// Decode decodes the next chunk; final marks the end of the stream.
func (t *TextDecoder) Decode(b []byte, final bool) string {
	if len(t.pend) > 0 {
		b = append(t.pend, b...)
		t.pend = nil
	}
	if !t.started {
		if len(b) < 3 && !final {
			t.pend = append([]byte(nil), b...)
			return ""
		}
		t.started = true
		if bn, n := bomSniff(b); bn != "" && bn == t.name {
			b = b[n:]
		}
	}
	switch {
	case t.name == "replacement":
		if len(b) > 0 && !t.repl {
			t.repl = true
			return "\uFFFD"
		}
		return ""
	case t.d != nil:
		out, _ := t.d.Decode(make([]byte, 0, len(b)+len(b)/2+4), b, final, false)
		return string(out)
	}
	if !final {
		// keep an incomplete trailing sequence for the next chunk
		for k := 1; k <= utf8.UTFMax-1 && k <= len(b); k++ {
			c := b[len(b)-k]
			if c < 0x80 {
				break
			}
			if utf8.RuneStart(c) {
				if !utf8.FullRune(b[len(b)-k:]) {
					t.pend = append([]byte(nil), b[len(b)-k:]...)
					b = b[:len(b)-k]
				}
				break
			}
		}
	}
	return DecodeUTF8(b)
}
