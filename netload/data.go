package netload

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"browser/internal/whatwgurl"
)

// maxDataURLLen bounds the serialized length of a data: URL.
const maxDataURLLen = 64 << 20

// ErrBadDataURL is returned for malformed data: URLs.
var ErrBadDataURL = errors.New("netload: malformed data: URL")

// DataURL is a decoded data: URL (Fetch "data: URL processor").
type DataURL struct {
	MIMEType MIMEType
	Data     []byte
}

// parseDataURLString parses a data: URL (s preprocessed, scheme "data").
// URLs up to the URL parser's input limit go through the parser; longer
// opaque ones (up to maxDataURLLen) are split here with the same
// percent-encoding the parser applies to an opaque path, query and
// fragment (raw control bytes never reach the *url.URL: net/url.Parse of
// its String() must succeed wherever the browser re-parses document URLs).
func parseDataURLString(s string) (*url.URL, error) {
	var rec *whatwgurl.URL
	if len(s) <= whatwgurl.MaxInput {
		r, ok := whatwgurl.Parse(s, nil)
		if !ok || r.Scheme != "data" {
			return nil, ErrInvalidURL
		}
		rec = r
	} else {
		_, rest := urlScheme(s)
		if strings.HasPrefix(rest, "/") {
			return nil, ErrInvalidURL // hierarchical: only the parser handles those
		}
		rec = splitOpaqueDataURL(rest)
	}
	if rec.Opaque && rec.OpaquePath == "" && !rec.HasQuery {
		return nil, ErrBadDataURL
	}
	return rec.NetURL(), nil
}

// splitOpaqueDataURL builds the record the URL parser produces for
// "data:"+rest when rest does not start with '/' (opaque path state).
func splitOpaqueDataURL(rest string) *whatwgurl.URL {
	rec := &whatwgurl.URL{Scheme: "data", Port: -1, Opaque: true}
	if i := strings.IndexByte(rest, '#'); i >= 0 {
		rec.Fragment = whatwgurl.PercentEncode(rest[i+1:], &whatwgurl.FragmentSet)
		rec.HasFragment = true
		rest = rest[:i]
	}
	path := rest
	if i := strings.IndexByte(rest, '?'); i >= 0 {
		path = rest[:i]
		rec.Query = whatwgurl.PercentEncode(rest[i+1:], &whatwgurl.QuerySet)
		rec.HasQuery = true
	}
	sp := ""
	if (rec.HasQuery || rec.HasFragment) && strings.HasSuffix(path, " ") {
		path, sp = path[:len(path)-1], "%20" // a space before '?' or '#'
	}
	rec.OpaquePath = whatwgurl.PercentEncode(path, &whatwgurl.C0ControlSet) + sp
	return rec
}

// dataURLBody returns the part of a data: URL after "data:" without the
// fragment.
func dataURLBody(u *url.URL) string {
	c := *u
	c.Fragment, c.RawFragment = "", ""
	s := c.String()
	_, rest := urlScheme(s)
	return rest
}

func isASCIIWS(c byte) bool { return c == '\t' || c == '\n' || c == '\f' || c == '\r' || c == ' ' }

func trimASCIIWS(s string) string {
	i, j := 0, len(s)
	for i < j && isASCIIWS(s[i]) {
		i++
	}
	for j > i && isASCIIWS(s[j-1]) {
		j--
	}
	return s[i:j]
}

func unhex(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// ForgivingBase64Decode implements the Infra "forgiving-base64 decode".
func ForgivingBase64Decode(b []byte) ([]byte, error) {
	out := make([]byte, 0, len(b)/4*3+3)
	var d b64Decoder
	for _, c := range b {
		var ok bool
		if out, ok = d.feed(out, c); !ok {
			return nil, ErrBadDataURL
		}
	}
	out, ok := d.finish(out)
	if !ok {
		return nil, ErrBadDataURL
	}
	return out, nil
}

// b64Decoder is an incremental forgiving-base64 decoder (Infra): ASCII
// whitespace is skipped anywhere, one or two '=' may end input whose
// non-whitespace length is a multiple of four, and the trailing bits of
// a partial group are discarded. It decodes in one pass without the
// whitespace-stripped copy, so a caller can stop at its output limit.
type b64Decoder struct {
	acc   uint32
	n     int // alphabet symbols in acc (0-3)
	count int // non-whitespace bytes seen, padding included
	pad   int // '=' seen
}

func b64Value(c byte) (uint32, bool) {
	switch {
	case c >= 'A' && c <= 'Z':
		return uint32(c - 'A'), true
	case c >= 'a' && c <= 'z':
		return uint32(c-'a') + 26, true
	case c >= '0' && c <= '9':
		return uint32(c-'0') + 52, true
	case c == '+':
		return 62, true
	case c == '/':
		return 63, true
	}
	return 0, false
}

// feed consumes one input byte, appending any completed bytes to out; ok
// is false once the input cannot be valid.
func (d *b64Decoder) feed(out []byte, c byte) ([]byte, bool) {
	if isASCIIWS(c) {
		return out, true
	}
	d.count++
	if c == '=' {
		d.pad++
		return out, d.pad <= 2
	}
	v, ok := b64Value(c)
	if !ok || d.pad > 0 {
		return out, false
	}
	d.acc = d.acc<<6 | v
	if d.n++; d.n == 4 {
		out = append(out, byte(d.acc>>16), byte(d.acc>>8), byte(d.acc))
		d.acc, d.n = 0, 0
	}
	return out, true
}

// finish appends the bytes of a final partial group; ok is false if the
// input as a whole is invalid.
func (d *b64Decoder) finish(out []byte) ([]byte, bool) {
	if d.pad > 0 && d.count%4 != 0 {
		return out, false
	}
	switch d.n {
	case 1:
		return out, false
	case 2:
		out = append(out, byte(d.acc>>4))
	case 3:
		out = append(out, byte(d.acc>>10), byte(d.acc>>2))
	}
	return out, true
}

// dataPollEvery is how many input bytes decodeDataBody handles between
// two polls of its context.
const dataPollEvery = 1 << 20

// decodeDataBody percent-decodes encoded and, if b64, forgiving-base64
// decodes the result, in one pass. It stops with ErrTooLarge as soon as
// the output passes maxSize (never reserving more than maxSize bytes, nor
// more than the input can produce) and with ctx's error once ctx is done
// (polled every dataPollEvery input bytes).
func decodeDataBody(ctx context.Context, encoded string, b64 bool, maxSize int64) ([]byte, error) {
	// Every output byte of plain percent-decoding takes one to three input
	// bytes: input that must decode to more than maxSize fails unread.
	if !b64 && int64(len(encoded)) > 3*maxSize {
		return nil, ErrTooLarge
	}
	est := int64(len(encoded))
	if b64 {
		est = est/4*3 + 3
	}
	out := make([]byte, 0, min(est, maxSize, maxPrealloc))
	var d b64Decoder
	for i := 0; i < len(encoded); i++ {
		if i&(dataPollEvery-1) == dataPollEvery-1 && ctx != nil {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		c := encoded[i]
		if c == '%' && i+2 < len(encoded) && isHex(encoded[i+1]) && isHex(encoded[i+2]) {
			c = unhex(encoded[i+1])<<4 | unhex(encoded[i+2])
			i += 2
		}
		if b64 {
			var ok bool
			if out, ok = d.feed(out, c); !ok {
				return nil, ErrBadDataURL
			}
		} else {
			out = append(out, c)
		}
		if int64(len(out)) > maxSize {
			return nil, ErrTooLarge
		}
	}
	if b64 {
		var ok bool
		if out, ok = d.finish(out); !ok {
			return nil, ErrBadDataURL
		}
		if int64(len(out)) > maxSize {
			return nil, ErrTooLarge
		}
	}
	return out, nil
}

// ParseDataURL decodes a serialized data: URL. maxSize caps the decoded
// body (<= 0 means 50 MiB).
func ParseDataURL(raw string, maxSize int64) (*DataURL, error) {
	if len(raw) > maxDataURLLen {
		return nil, ErrTooLarge
	}
	u, err := parseDataURLString(preprocessURL(raw))
	if err != nil {
		return nil, err
	}
	return decodeDataURL(u, maxSize)
}

func decodeDataURL(u *url.URL, maxSize int64) (*DataURL, error) {
	return decodeDataURLContext(context.Background(), u, maxSize)
}

// decodeDataURLContext is decodeDataURL that stops with ctx's error once
// ctx is done.
func decodeDataURLContext(ctx context.Context, u *url.URL, maxSize int64) (*DataURL, error) {
	if maxSize <= 0 {
		maxSize = DefaultMaxBodySize
	}
	// Check before serializing: the URL may not have come through Resolve.
	if len(u.Opaque) > maxDataURLLen || len(u.Path) > maxDataURLLen || len(u.RawQuery) > maxDataURLLen {
		return nil, ErrTooLarge
	}
	input := dataURLBody(u)
	if int64(len(input)) > maxDataURLLen {
		return nil, ErrTooLarge
	}
	input = trimASCIIWS(input)
	comma := strings.IndexByte(input, ',')
	if comma < 0 {
		return nil, ErrBadDataURL
	}
	mimeStr := trimASCIIWS(input[:comma])
	encodedBody := input[comma+1:]
	// ";base64" suffix (ASCII case-insensitive, optional spaces before it).
	b64 := false
	if len(mimeStr) >= 6 && strings.EqualFold(mimeStr[len(mimeStr)-6:], "base64") {
		head := strings.TrimRight(mimeStr[:len(mimeStr)-6], " ")
		if strings.HasSuffix(head, ";") {
			b64 = true
			mimeStr = head[:len(head)-1]
		}
	}
	// Percent-decoding and base64 run in one pass that stops at maxSize.
	body, err := decodeDataBody(ctx, encodedBody, b64, maxSize)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(mimeStr, ";") {
		mimeStr = "text/plain" + mimeStr
	}
	mt, ok := ParseMIMEType(mimeStr)
	if !ok {
		mt = MIMEType{Type: "text", Subtype: "plain", Params: []MIMEParam{{"charset", "US-ASCII"}}}
	}
	return &DataURL{MIMEType: mt, Data: body}, nil
}
