package netload

import (
	"encoding/base64"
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

// percentDecode decodes %XX sequences, leaving invalid ones verbatim.
func percentDecode(s string) []byte {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		out = append(out, c)
	}
	return out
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
	clean := make([]byte, 0, len(b))
	for _, c := range b {
		if !isASCIIWS(c) {
			clean = append(clean, c)
		}
	}
	if len(clean)%4 == 0 {
		if len(clean) >= 2 && clean[len(clean)-1] == '=' && clean[len(clean)-2] == '=' {
			clean = clean[:len(clean)-2]
		} else if len(clean) >= 1 && clean[len(clean)-1] == '=' {
			clean = clean[:len(clean)-1]
		}
	}
	if len(clean)%4 == 1 {
		return nil, ErrBadDataURL
	}
	for _, c := range clean {
		if !(isASCIIAlpha(c) || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return nil, ErrBadDataURL
		}
	}
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, err := base64.RawStdEncoding.Decode(out, clean)
	if err != nil {
		return nil, ErrBadDataURL
	}
	return out[:n], nil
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
	// Percent-decoding never grows the data; base64 shrinks it.
	body := percentDecode(encodedBody)
	// ";base64" suffix (ASCII case-insensitive, optional spaces before it).
	if len(mimeStr) >= 6 && strings.EqualFold(mimeStr[len(mimeStr)-6:], "base64") {
		head := strings.TrimRight(mimeStr[:len(mimeStr)-6], " ")
		if strings.HasSuffix(head, ";") {
			decoded, err := ForgivingBase64Decode(body)
			if err != nil {
				return nil, err
			}
			body = decoded
			mimeStr = head[:len(head)-1]
		}
	}
	if int64(len(body)) > maxSize {
		return nil, ErrTooLarge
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
