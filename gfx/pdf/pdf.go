// Package pdf writes PDF documents from vector drawing operations.
//
// A Page hands out a gfx.Canvas in vector mode (gfx/vector.go): painters
// draw on it as on any canvas, and the page turns the operations into PDF
// content: paths, text with embedded subset fonts (TrueType glyf and CFF
// subsetting, Type 3 fallback, ToUnicode CMaps so text can be selected
// and searched), images (JPEG passthrough, others Flate with soft masks),
// gradients as shadings, clips, transparency groups and link annotations.
// What PDF cannot express (conic gradients, blurred shadows, ...) is
// rasterized just for the operation concerned.
//
// Objects are written as soon as they are complete (pages at Page.End,
// fonts and the page tree at Document.Close), so memory stays bounded by
// one page plus the fonts' glyph sets.
//
// Everything that comes from web content is untrusted: numbers are
// sanitized, sizes and counts are capped, and every operation runs under
// recover so that a bug drops the operation instead of the process.
package pdf

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/zlib"
	"crypto/sha256"
	"errors"
	"fmt"
	"image"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"browser/gfx"
	"browser/internal/geom"
)

// Limits (hostile documents must not make the writer exhaust memory or
// disk).
const (
	MaxPages       = 20000
	maxObjects     = 4 << 20
	maxOutputBytes = 2 << 30   // whole file
	maxPageContent = 256 << 20 // one content stream (uncompressed)
	maxFonts       = 512
	maxImagePixels = 64 << 20 // one image XObject (larger ones are downsampled)
	maxImageBytes  = 1 << 30  // all raw image data of the document
	maxPageSide    = 14400.0  // points (200 inches, the PDF 1.7 limit)
	maxLinks       = 20000    // per page
	maxDests       = 100000
)

// pxToPt converts CSS px (the canvas device unit) to points.
const pxToPt = 0.75

// Options configure a Document.
type Options struct {
	Title, Author, Subject, Creator, Producer, Lang string
	// CreationDate is written to the Info dictionary when not zero
	// (leave it zero for deterministic output).
	CreationDate time.Time
	// NoCompress writes streams uncompressed (debugging).
	NoCompress bool
	// JPEGData returns the original JPEG file of a decoded image, which
	// is then embedded as is (DCTDecode); nil or a nil result encodes
	// the pixels.
	JPEGData func(img image.Image) []byte
	// RasterDPI is the resolution of raster fallbacks (default 300).
	RasterDPI float64
}

// ErrTooLarge is returned when the output would exceed the size limit.
var ErrTooLarge = errors.New("pdf: document too large")

// ref is an indirect object number.
type ref int

func (r ref) String() string { return strconv.Itoa(int(r)) + " 0 R" }

// Document is a PDF file being written.
type Document struct {
	w    *countWriter
	opts Options
	err  error

	offsets []int64 // by object number (0 unused); -1 = allocated, not written
	hash    []byte

	pagesRef ref
	pages    []ref
	pageSize [][2]float64 // points
	cur      *Page

	fonts        map[fontKey]*font
	fontList     []*font
	images       map[imageKey]ref
	imageMem     int64
	rasterPixels int64 // cumulative raster fallback pixels allocated (raster.go)
	gstates      map[string]ref
	dests        map[string]dest
	destOrder    []string
	outline      []OutlineItem // SetOutline (outline.go)

	closed bool
}

type dest struct {
	page int
	y    float64 // CSS px from the page top
}

// countWriter counts and hashes what it writes and enforces the size cap.
type countWriter struct {
	w   *bufio.Writer
	n   int64
	h   hashWriter
	err error
}

type hashWriter interface {
	io.Writer
	Sum([]byte) []byte
}

func (c *countWriter) Write(p []byte) (int, error) {
	if c.err != nil {
		return 0, c.err
	}
	if c.n+int64(len(p)) > maxOutputBytes {
		c.err = ErrTooLarge
		return 0, c.err
	}
	n, err := c.w.Write(p)
	c.n += int64(n)
	c.h.Write(p[:n])
	if err != nil {
		c.err = err
	}
	return n, err
}

// New starts a document written to w.
func New(w io.Writer, opts Options) *Document {
	if !(opts.RasterDPI >= 36 && opts.RasterDPI <= 1200) {
		opts.RasterDPI = 300
	}
	d := &Document{
		w:       &countWriter{w: bufio.NewWriterSize(w, 64<<10), h: sha256.New()},
		opts:    opts,
		offsets: []int64{0},
		fonts:   map[fontKey]*font{},
		images:  map[imageKey]ref{},
		gstates: map[string]ref{},
		dests:   map[string]dest{},
	}
	io.WriteString(d.w, "%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	d.pagesRef = d.alloc()
	return d
}

// alloc reserves an object number.
func (d *Document) alloc() ref {
	if len(d.offsets) >= maxObjects {
		if d.err == nil {
			d.err = ErrTooLarge
		}
		return 0
	}
	d.offsets = append(d.offsets, -1)
	return ref(len(d.offsets) - 1)
}

// beginObj starts writing object r.
func (d *Document) beginObj(r ref) bool {
	if r <= 0 || int(r) >= len(d.offsets) || d.err != nil || d.w.err != nil {
		return false
	}
	d.offsets[r] = d.w.n
	fmt.Fprintf(d.w, "%d 0 obj\n", r)
	return true
}

func (d *Document) endObj() { io.WriteString(d.w, "\nendobj\n") }

// writeObj writes object r with body (a dictionary, array, ...).
func (d *Document) writeObj(r ref, body string) {
	if d.beginObj(r) {
		io.WriteString(d.w, body)
		d.endObj()
	}
}

// newObj allocates and writes an object.
func (d *Document) newObj(body string) ref {
	r := d.alloc()
	d.writeObj(r, body)
	return r
}

// writeStream writes object r as a stream with the extra dictionary
// entries dict (without << >>), compressing data unless raw or disabled.
// filter, if set, names the encoding data already has (DCTDecode).
func (d *Document) writeStream(r ref, dict string, data []byte, filter string) {
	if !d.beginObj(r) {
		return
	}
	if filter == "" && !d.opts.NoCompress && len(data) > 32 {
		var b bytes.Buffer
		zw, _ := zlib.NewWriterLevel(&b, flate.DefaultCompression)
		zw.Write(data)
		zw.Close()
		data, filter = b.Bytes(), "FlateDecode"
	}
	io.WriteString(d.w, "<<")
	io.WriteString(d.w, dict)
	if filter != "" {
		io.WriteString(d.w, "/Filter/"+filter)
	}
	fmt.Fprintf(d.w, "/Length %d>>\nstream\n", len(data))
	d.w.Write(data)
	io.WriteString(d.w, "\nendstream")
	d.endObj()
}

// newStream allocates and writes a stream object.
func (d *Document) newStream(dict string, data []byte, filter string) ref {
	r := d.alloc()
	d.writeStream(r, dict, data, filter)
	return r
}

// BeginPage starts a page of the given size in points (clamped to the PDF
// limits). The previous page, if still open, is ended.
func (d *Document) BeginPage(widthPt, heightPt float64) *Page {
	if d.cur != nil {
		d.cur.End()
	}
	widthPt = clampSide(widthPt)
	heightPt = clampSide(heightPt)
	p := &Page{d: d, wPt: widthPt, hPt: heightPt, index: len(d.pages)}
	if len(d.pages) >= MaxPages || d.closed {
		p.dead = true
	} else {
		p.ref = d.alloc()
		d.pages = append(d.pages, p.ref)
		d.pageSize = append(d.pageSize, [2]float64{widthPt, heightPt})
	}
	p.init()
	d.cur = p
	return p
}

func clampSide(v float64) float64 {
	if !(v >= 3) {
		return 3
	}
	if v > maxPageSide {
		return maxPageSide
	}
	return v
}

// PageCount returns the number of pages begun so far.
func (d *Document) PageCount() int { return len(d.pages) }

// AddDestination defines the named destination name (an internal link
// target, e.g. an element id) at y CSS px from the top of page page
// (0-based). The first definition of a name wins.
func (d *Document) AddDestination(name string, page int, y float64) {
	if name == "" || len(name) > 1024 || page < 0 || len(d.dests) >= maxDests {
		return
	}
	if _, ok := d.dests[name]; ok {
		return
	}
	d.dests[name] = dest{page, num(y)}
	d.destOrder = append(d.destOrder, name)
}

// Close ends the open page, writes the fonts, page tree, catalog, cross
// reference table and trailer, and flushes the output. It does not close
// the underlying writer.
func (d *Document) Close() error {
	if d.closed {
		return d.err
	}
	if d.cur != nil {
		d.cur.End()
	}
	if len(d.pages) == 0 {
		// a PDF needs at least one page
		d.BeginPage(612, 792).End()
	}
	d.closed = true
	for _, f := range d.fontList {
		d.safely(func() { f.write(d) })
	}
	// page tree
	var kids strings.Builder
	for _, r := range d.pages {
		kids.WriteString(r.String())
		kids.WriteByte(' ')
	}
	d.writeObj(d.pagesRef, fmt.Sprintf("<</Type/Pages/Kids[%s]/Count %d>>", kids.String(), len(d.pages)))
	// catalog
	var cat strings.Builder
	fmt.Fprintf(&cat, "<</Type/Catalog/Pages %s", d.pagesRef)
	if len(d.destOrder) > 0 {
		cat.WriteString("/Dests<<")
		for _, name := range d.destOrder {
			ds := d.dests[name]
			if ds.page >= len(d.pages) {
				continue
			}
			h := d.pageSize[ds.page][1]
			y := h - ds.y*pxToPt
			if y > h {
				y = h
			}
			fmt.Fprintf(&cat, "%s[%s/XYZ 0 %s null]", pdfName(name), d.pages[ds.page], fnum(y))
		}
		cat.WriteString(">>")
	}
	if l := d.opts.Lang; l != "" {
		cat.WriteString("/Lang" + pdfString(l))
	}
	if r := d.writeOutline(); r != 0 { // outline.go
		cat.WriteString("/Outlines " + r.String())
	}
	if d.opts.Title != "" {
		cat.WriteString("/ViewerPreferences<</DisplayDocTitle true>>")
	}
	cat.WriteString(">>")
	catRef := d.newObj(cat.String())
	// info
	var info strings.Builder
	info.WriteString("<<")
	for _, kv := range [][2]string{{"Title", d.opts.Title}, {"Author", d.opts.Author}, {"Subject", d.opts.Subject},
		{"Creator", d.opts.Creator}, {"Producer", d.opts.Producer}} {
		if kv[1] != "" {
			info.WriteString("/" + kv[0] + pdfString(kv[1]))
		}
	}
	if !d.opts.CreationDate.IsZero() {
		t := d.opts.CreationDate.UTC()
		info.WriteString("/CreationDate" + pdfString("D:"+t.Format("20060102150405")+"Z"))
		info.WriteString("/ModDate" + pdfString("D:"+t.Format("20060102150405")+"Z"))
	}
	info.WriteString(">>")
	infoRef := d.newObj(info.String())
	// cross reference table
	if d.w.err == nil {
		xref := d.w.n
		var b strings.Builder
		fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(d.offsets))
		for i := 1; i < len(d.offsets); i++ {
			off := d.offsets[i]
			if off < 0 {
				// allocated but never written (a dropped object):
				// a free entry keeps the table valid
				b.WriteString("0000000000 65535 f \n")
				continue
			}
			fmt.Fprintf(&b, "%010d 00000 n \n", off)
		}
		io.WriteString(d.w, b.String())
		sum := d.w.h.Sum(nil)[:16]
		id := fmt.Sprintf("<%x>", sum)
		fmt.Fprintf(d.w, "trailer\n<</Size %d/Root %s/Info %s/ID[%s %s]>>\nstartxref\n%d\n%%%%EOF\n",
			len(d.offsets), catRef, infoRef, id, id, xref)
	}
	if err := d.w.w.Flush(); err != nil && d.w.err == nil {
		d.w.err = err
	}
	if d.err == nil {
		d.err = d.w.err
	}
	return d.err
}

// safely runs fn, turning a panic into a dropped operation.
func (d *Document) safely(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			_ = r // drop the operation
		}
	}()
	fn()
}

// ---- syntax helpers ----

// num sanitizes a coordinate: NaN → 0, clamped to ±1e7.
func num(v float64) float64 {
	if v != v {
		return 0
	}
	if v > 1e7 {
		return 1e7
	}
	if v < -1e7 {
		return -1e7
	}
	return v
}

// fnum formats a number compactly (at most 4 decimals).
func fnum(v float64) string {
	v = num(v)
	if v == math.Trunc(v) {
		return strconv.FormatInt(int64(v), 10)
	}
	s := strconv.FormatFloat(v, 'f', 4, 64)
	s = strings.TrimRight(s, "0")
	s = strings.TrimSuffix(s, ".")
	if s == "-0" {
		return "0"
	}
	return s
}

// appendNum appends fnum(v) and a space.
func appendNum(b []byte, v float64) []byte {
	v = num(v)
	if v == math.Trunc(v) {
		b = strconv.AppendInt(b, int64(v), 10)
	} else {
		n := len(b)
		b = strconv.AppendFloat(b, v, 'f', 4, 64)
		for b[len(b)-1] == '0' {
			b = b[:len(b)-1]
		}
		if b[len(b)-1] == '.' {
			b = b[:len(b)-1]
		}
		if string(b[n:]) == "-0" {
			b = append(b[:n], '0')
		}
	}
	return append(b, ' ')
}

// pdfString encodes s as a PDF text string: PDFDocEncoding-compatible
// ASCII as a literal string, anything else as UTF-16BE with BOM (hex).
func pdfString(s string) string {
	if len(s) > 1<<16 {
		s = s[:1<<16]
	}
	ascii := true
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] >= 0x7f {
			ascii = false
			break
		}
	}
	if ascii {
		var b strings.Builder
		b.WriteByte('(')
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c == '(' || c == ')' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte(')')
		return b.String()
	}
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(strings.ToValidUTF8(s, "\uFFFD"))) {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteByte('>')
	return b.String()
}

// pdfLiteral encodes raw bytes as a literal string (URIs: 7-bit ASCII).
func pdfLiteral(s string) string {
	var b strings.Builder
	b.WriteByte('(')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '(' || c == ')' || c == '\\':
			b.WriteByte('\\')
			b.WriteByte(c)
		case c < 0x20 || c >= 0x7f:
			fmt.Fprintf(&b, "\\%03o", c)
		default:
			b.WriteByte(c)
		}
	}
	b.WriteByte(')')
	return b.String()
}

// pdfName encodes s as a name object.
func pdfName(s string) string {
	var b strings.Builder
	b.WriteByte('/')
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e || strings.IndexByte("#()<>[]{}/%", c) >= 0 {
			fmt.Fprintf(&b, "#%02X", c)
		} else {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func fmatrix(m geom.Matrix) string {
	b := make([]byte, 0, 64)
	for _, v := range [6]float64{m.A, m.B, m.C, m.D, m.E, m.F} {
		b = appendNum(b, v)
	}
	return string(b[:len(b)-1])
}

func sortedKeys[V any](m map[string]V) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

var _ gfx.VectorSink = (*Page)(nil)
