// Package pagesave holds the file formats of "Save page as": MHTML
// archives (RFC 2557 multipart/related, Chromium's "Webpage, Single
// File"; writer and a bounded parser for hostile files), the CSS url()
// rewriter used to point saved style sheets at their saved resources,
// and the naming of the resource files of "Webpage, complete".
//
// It does not touch the DOM or the network: engine/savepage.go takes the
// snapshot and fetches resources, the UI writes the files.
package pagesave

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/textproto"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"browser/internal/brand"
)

// Part is one resource of an archive.
type Part struct {
	// ContentType is the media type without parameters, lower case
	// ("text/html"); Charset its charset parameter, if any.
	ContentType string
	Charset     string
	// Location is the Content-Location (the resource's URL); ContentID
	// the Content-ID without angle brackets ("" if none). A part is found
	// by either (Archive.Lookup).
	Location  string
	ContentID string
	Data      []byte
}

// Archive is an MHTML document: the first text/html part (or the one at
// SnapshotLocation) is the page, the others its resources and frames.
type Archive struct {
	Subject          string
	Date             time.Time
	SnapshotLocation string
	Parts            []*Part

	index map[string]*Part
}

// Limits bound the parser.
type Limits struct {
	MaxParts     int   // default 20000
	MaxPartBytes int64 // decoded size of one part, default 64 MiB
	MaxBytes     int64 // decoded size of all parts, default 256 MiB
}

// DefaultLimits returns the limits used for zero fields.
func DefaultLimits() Limits { return Limits{}.norm() }

func (l Limits) norm() Limits {
	if l.MaxParts <= 0 {
		l.MaxParts = 20000
	}
	if l.MaxPartBytes <= 0 {
		l.MaxPartBytes = 64 << 20
	}
	if l.MaxBytes <= 0 {
		l.MaxBytes = 256 << 20
	}
	return l
}

// Parse errors.
var (
	ErrNotMHTML    = errors.New("pagesave: not an MHTML archive")
	ErrTooManyPart = errors.New("pagesave: too many parts")
	ErrTooLarge    = errors.New("pagesave: archive too large")
)

const maxHeaderBytes = 64 << 10

// ParseMHTML parses an MHTML archive. A truncated or partly malformed
// archive yields the parts read so far (err is nil when at least one part
// was read); the result is bounded by lim.
func ParseMHTML(data []byte, lim Limits) (*Archive, error) {
	lim = lim.norm()
	br := bufio.NewReaderSize(io.LimitReader(bytes.NewReader(data), int64(len(data))), 32<<10)
	// top-level headers, bounded
	hdrEnd := headerEnd(data)
	if hdrEnd < 0 || hdrEnd > maxHeaderBytes {
		return nil, ErrNotMHTML
	}
	tp := textproto.NewReader(bufio.NewReader(bytes.NewReader(data[:hdrEnd])))
	h, err := tp.ReadMIMEHeader()
	if err != nil && len(h) == 0 {
		return nil, ErrNotMHTML
	}
	mt, params, err := mime.ParseMediaType(h.Get("Content-Type"))
	if err != nil || mt != "multipart/related" || params["boundary"] == "" || len(params["boundary"]) > 200 {
		return nil, ErrNotMHTML
	}
	a := &Archive{
		Subject:          decodeHeaderWord(h.Get("Subject")),
		SnapshotLocation: cleanLocation(h.Get("Snapshot-Content-Location")),
	}
	if d, err := mail822Date(h.Get("Date")); err == nil {
		a.Date = d
	}
	if _, err := br.Discard(hdrEnd); err != nil {
		return nil, ErrNotMHTML
	}
	mr := multipart.NewReader(br, params["boundary"])
	var total int64
	for {
		p, err := mr.NextRawPart()
		if err != nil {
			break
		}
		if len(a.Parts) >= lim.MaxParts {
			if len(a.Parts) == 0 {
				return nil, ErrTooManyPart
			}
			break
		}
		part, n, perr := readPart(p, min(lim.MaxPartBytes, lim.MaxBytes-total))
		total += n
		if part != nil {
			a.Parts = append(a.Parts, part)
		}
		if errors.Is(perr, ErrTooLarge) || total >= lim.MaxBytes {
			break
		}
	}
	if len(a.Parts) == 0 {
		return nil, ErrNotMHTML
	}
	a.buildIndex()
	return a, nil
}

// headerEnd returns the offset just past the blank line ending the
// top-level header block (-1 if none within maxHeaderBytes).
func headerEnd(data []byte) int {
	lim := min(len(data), maxHeaderBytes+4)
	for i := 0; i < lim; i++ {
		if data[i] != '\n' {
			continue
		}
		if i+1 < len(data) && data[i+1] == '\n' {
			return i + 2
		}
		if i+2 < len(data) && data[i+1] == '\r' && data[i+2] == '\n' {
			return i + 3
		}
	}
	return -1
}

// readPart reads and decodes one part, at most max decoded bytes (a
// larger part is dropped and ends the parse).
func readPart(p *multipart.Part, max int64) (*Part, int64, error) {
	if max <= 0 {
		return nil, 0, ErrTooLarge
	}
	var r io.Reader = p
	switch strings.ToLower(strings.TrimSpace(p.Header.Get("Content-Transfer-Encoding"))) {
	case "base64":
		r = base64.NewDecoder(base64.StdEncoding, &b64Filter{r: p})
	case "quoted-printable":
		r = quotedprintable.NewReader(p)
	}
	data, err := io.ReadAll(io.LimitReader(r, max+1))
	if int64(len(data)) > max {
		return nil, int64(len(data)), ErrTooLarge
	}
	n := int64(len(data))
	if err != nil && len(data) == 0 {
		return nil, n, err
	}
	pt := &Part{Data: data}
	mt, params, perr := mime.ParseMediaType(p.Header.Get("Content-Type"))
	if perr == nil {
		pt.ContentType = strings.ToLower(mt)
		pt.Charset = params["charset"]
	} else if ct := p.Header.Get("Content-Type"); ct != "" {
		pt.ContentType = strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	}
	if len(pt.ContentType) > 100 {
		pt.ContentType = ""
	}
	if len(pt.Charset) > 40 {
		pt.Charset = ""
	}
	pt.Location = cleanLocation(p.Header.Get("Content-Location"))
	id := strings.TrimSpace(p.Header.Get("Content-ID"))
	id = strings.TrimSuffix(strings.TrimPrefix(id, "<"), ">")
	if len(id) <= 1000 {
		pt.ContentID = id
	}
	return pt, n, err
}

// b64Filter drops everything that is not base64 alphabet or padding
// (line breaks, white space, garbage), so the decoder sees one stream.
type b64Filter struct {
	r   io.Reader
	buf [4096]byte
}

func (f *b64Filter) Read(p []byte) (int, error) {
	for {
		n := min(len(p), len(f.buf))
		m, err := f.r.Read(f.buf[:n])
		k := 0
		for _, c := range f.buf[:m] {
			if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' || c == '=' {
				p[k] = c
				k++
			}
		}
		if k > 0 || err != nil {
			return k, err
		}
	}
}

func cleanLocation(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 8192 || !utf8.ValidString(s) {
		return ""
	}
	return s
}

func decodeHeaderWord(s string) string {
	if len(s) > 4096 {
		s = s[:4096]
	}
	d := mime.WordDecoder{}
	if out, err := d.DecodeHeader(s); err == nil {
		s = out
	}
	return strings.ToValidUTF8(s, "\uFFFD")
}

func mail822Date(s string) (time.Time, error) {
	if len(s) > 200 {
		return time.Time{}, errors.New("long date")
	}
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, "Mon, 2 Jan 2006 15:04:05 -0700", "Mon, 2 Jan 2006 15:04:05 MST"} {
		if t, err := time.Parse(layout, strings.TrimSpace(s)); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("bad date")
}

// locationKey normalizes a URL for lookups: no fragment.
func locationKey(s string) string {
	if i := strings.IndexByte(s, '#'); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse(s); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		u.Fragment, u.RawFragment = "", ""
		if u.Path == "" {
			u.Path = "/"
		}
		u.Host = strings.ToLower(u.Host)
		u.Scheme = strings.ToLower(u.Scheme)
		return u.String()
	}
	return s
}

func (a *Archive) buildIndex() {
	a.index = make(map[string]*Part, 2*len(a.Parts))
	for _, p := range a.Parts {
		if p.Location != "" {
			k := locationKey(p.Location)
			if _, dup := a.index[k]; !dup {
				a.index[k] = p
			}
		}
		if p.ContentID != "" {
			k := "cid:" + p.ContentID
			if _, dup := a.index[k]; !dup {
				a.index[k] = p
			}
		}
	}
}

// Lookup finds the part for a URL (by Content-Location, fragment
// ignored) or a "cid:" URL (by Content-ID); nil if none.
func (a *Archive) Lookup(u string) *Part {
	if a == nil {
		return nil
	}
	if a.index == nil {
		a.buildIndex()
	}
	if strings.HasPrefix(strings.ToLower(u), "cid:") {
		id := u[4:]
		if dec, err := url.PathUnescape(id); err == nil {
			id = dec
		}
		return a.index["cid:"+id]
	}
	return a.index[locationKey(u)]
}

// Main returns the page part: the part at SnapshotLocation if it is
// HTML, else the first text/html (or XHTML) part; nil if none.
func (a *Archive) Main() *Part {
	if a == nil {
		return nil
	}
	if a.SnapshotLocation != "" {
		if p := a.Lookup(a.SnapshotLocation); p != nil && isHTMLType(p.ContentType) {
			return p
		}
	}
	for _, p := range a.Parts {
		if isHTMLType(p.ContentType) {
			return p
		}
	}
	return nil
}

func isHTMLType(t string) bool { return t == "text/html" || t == "application/xhtml+xml" }

// ---------------------------------------------------------------------------
// Writing

// WriteMHTML writes a as an MHTML file (Chromium's layout: a From/Subject/
// Date/Snapshot-Content-Location header, quoted-printable text parts,
// base64 binary parts, CRLF line ends). The first part should be the page.
func WriteMHTML(w io.Writer, a *Archive) error {
	if a == nil || len(a.Parts) == 0 {
		return errors.New("pagesave: empty archive")
	}
	boundary, err := newBoundary(a)
	if err != nil {
		return err
	}
	bw := bufio.NewWriterSize(w, 64<<10)
	date := a.Date
	if date.IsZero() {
		date = time.Now()
	}
	fmt.Fprintf(bw, "From: <Saved by %s>\r\n", brand.Name)
	if a.SnapshotLocation != "" {
		fmt.Fprintf(bw, "Snapshot-Content-Location: %s\r\n", headerValue(a.SnapshotLocation))
	}
	fmt.Fprintf(bw, "Subject: %s\r\n", mime.QEncoding.Encode("utf-8", headerText(a.Subject)))
	fmt.Fprintf(bw, "Date: %s\r\n", date.UTC().Format(time.RFC1123Z))
	fmt.Fprintf(bw, "MIME-Version: 1.0\r\n")
	fmt.Fprintf(bw, "Content-Type: multipart/related;\r\n\ttype=\"text/html\";\r\n\tboundary=\"%s\"\r\n\r\n\r\n", boundary)
	for _, p := range a.Parts {
		fmt.Fprintf(bw, "--%s\r\n", boundary)
		ct := p.ContentType
		if ct == "" {
			ct = "application/octet-stream"
		}
		ct = headerValue(ct)
		if p.Charset != "" {
			ct += "; charset=" + headerValue(p.Charset)
		}
		fmt.Fprintf(bw, "Content-Type: %s\r\n", ct)
		if p.ContentID != "" {
			fmt.Fprintf(bw, "Content-ID: <%s>\r\n", headerValue(p.ContentID))
		}
		text := isTextType(p.ContentType)
		if text {
			fmt.Fprintf(bw, "Content-Transfer-Encoding: quoted-printable\r\n")
		} else {
			fmt.Fprintf(bw, "Content-Transfer-Encoding: base64\r\n")
		}
		if p.Location != "" {
			fmt.Fprintf(bw, "Content-Location: %s\r\n", headerValue(p.Location))
		}
		bw.WriteString("\r\n")
		if text {
			qw := quotedprintable.NewWriter(bw)
			qw.Binary = true // exact bytes: line ends are escaped, not normalized
			qw.Write(p.Data)
			qw.Close()
		} else {
			writeBase64Lines(bw, p.Data)
		}
		bw.WriteString("\r\n")
	}
	fmt.Fprintf(bw, "--%s--\r\n", boundary)
	return bw.Flush()
}

func isTextType(t string) bool {
	return strings.HasPrefix(t, "text/") || t == "image/svg+xml" || t == "application/xhtml+xml" ||
		t == "application/javascript" || t == "application/json"
}

// headerValue strips what would break a header line (CR, LF, other
// controls) and caps its length.
func headerValue(s string) string {
	if len(s) > 8192 {
		s = s[:8192]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, s)
}

func headerText(s string) string {
	s = strings.ToValidUTF8(headerValue(s), "")
	if r := []rune(s); len(r) > 500 {
		s = string(r[:500])
	}
	return s
}

func writeBase64Lines(w *bufio.Writer, data []byte) {
	const line = 57 // 76 encoded chars
	var buf [80]byte
	for len(data) > 0 {
		n := min(line, len(data))
		k := base64.StdEncoding.EncodedLen(n)
		base64.StdEncoding.Encode(buf[:k], data[:n])
		w.Write(buf[:k])
		w.WriteString("\r\n")
		data = data[n:]
	}
}

// newBoundary picks a random boundary that occurs in no text part (base64
// output cannot contain '-').
func newBoundary(a *Archive) (string, error) {
	const alpha = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	for range 8 {
		var raw [40]byte
		if _, err := rand.Read(raw[:]); err != nil {
			return "", err
		}
		var b strings.Builder
		b.WriteString("----MultipartBoundary--")
		for _, c := range raw {
			b.WriteByte(alpha[int(c)%len(alpha)])
		}
		b.WriteString("----")
		s := b.String()
		clash := false
		for _, p := range a.Parts {
			if isTextType(p.ContentType) && bytes.Contains(p.Data, []byte(s)) {
				clash = true
				break
			}
		}
		if !clash {
			return s, nil
		}
	}
	return "", errors.New("pagesave: no usable boundary")
}
