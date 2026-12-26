// Package xml is a non-validating XML 1.0 (5th edition) + Namespaces in
// XML 1.0 parser that builds a *dom.Document. It is used for standalone SVG
// files and XHTML.
//
// The parser is draconian: it stops at the first well-formedness error and
// returns the partial document built so far together with a *SyntaxError.
// Limit violations are reported the same way.
//
// DTDs are tokenized but not validated. Only internal general entity
// declarations from the internal subset are used (with strict expansion
// budgets). External entities and parameter entities are never loaded or
// expanded: the parser performs no I/O except reading the given reader. A
// reference to an external parsed entity in content is silently dropped; in
// an attribute value it is an error (WFC: No External Entity References).
package xml

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// Limits bounds the resources a parse may use. Zero (or negative) fields
// mean the default from DefaultLimits.
type Limits struct {
	MaxDepth            int // open element nesting; default 512
	MaxAttrs            int // attributes per element; default 1024
	MaxNameLen          int // element/attribute/PI/entity names, bytes; default 1024
	MaxAttrValueLen     int // default 1 MiB
	MaxCommentLen       int // comment / PI / CDATA section data; default 16 MiB
	MaxNodes            int // total nodes created; default 2,000,000
	MaxInputSize        int // bytes; default 64 MiB
	MaxEntityExpansions int // total custom entity references expanded; default 10000
	MaxEntityBytes      int // total bytes produced by custom entity expansion; default 1 MiB
	MaxEntityDepth      int // nesting of entity references inside entity text; default 8 (values above 1000 are clamped)
}

// DefaultLimits returns the default limits.
func DefaultLimits() Limits {
	return Limits{
		MaxDepth:            512,
		MaxAttrs:            1024,
		MaxNameLen:          1024,
		MaxAttrValueLen:     1 << 20,
		MaxCommentLen:       16 << 20,
		MaxNodes:            2_000_000,
		MaxInputSize:        64 << 20,
		MaxEntityExpansions: 10000,
		MaxEntityBytes:      1 << 20,
		MaxEntityDepth:      8,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	def := func(v *int, dv int) {
		if *v <= 0 {
			*v = dv
		}
	}
	def(&l.MaxDepth, d.MaxDepth)
	def(&l.MaxAttrs, d.MaxAttrs)
	def(&l.MaxNameLen, d.MaxNameLen)
	def(&l.MaxAttrValueLen, d.MaxAttrValueLen)
	def(&l.MaxCommentLen, d.MaxCommentLen)
	def(&l.MaxNodes, d.MaxNodes)
	def(&l.MaxInputSize, d.MaxInputSize)
	def(&l.MaxEntityExpansions, d.MaxEntityExpansions)
	def(&l.MaxEntityBytes, d.MaxEntityBytes)
	def(&l.MaxEntityDepth, d.MaxEntityDepth)
	if l.MaxEntityDepth > 1000 {
		l.MaxEntityDepth = 1000 // attribute-value expansion recurses
	}
	return l
}

// Options configures a parse.
type Options struct {
	URL         string // stored in doc.URL
	ContentType string // stored in doc.ContentType; default "application/xml"
	Limits      Limits

	// Charset is the transport-layer character encoding label (the
	// charset parameter of the Content-Type header). A known label
	// overrides the XML declaration; a byte order mark overrides both.
	Charset string

	// Document, when non-nil, is the (empty) document to parse into
	// instead of a new one; the parser makes it an XML document. URL is
	// stored only when non-empty.
	Document *dom.Document

	// OnScript, when non-nil, is called after the end tag of an HTML or
	// SVG script element has been parsed (HTML "XML parser": prepare the
	// script element), so the caller can run it. The element is
	// connected and complete; the callback may run script that mutates
	// the document.
	OnScript func(script *dom.Node)

	// Abort, when non-nil, is polled periodically during parsing and after
	// each OnScript call; when it returns true the parse stops with
	// ErrAborted (the caller navigated away, stopped the load or hit a
	// script time limit). The document's InterruptHook and DOM budget are
	// also honoured and report ErrAborted.
	Abort func() bool
}

// ErrAborted is returned when Options.Abort stopped the parse.
var ErrAborted = errors.New("xml: parse aborted")

// SyntaxError is a well-formedness error or a limit violation.
// Line and Col are 1-based; Col counts characters (runes) within the line.
// Offset is the byte offset in the decoded, line-end-normalized UTF-8 input.
// Errors inside entity replacement text are reported at the position of the
// outermost entity reference in the document.
type SyntaxError struct {
	Line, Col, Offset int
	Msg               string
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("xml: line %d, column %d: %s", e.Line, e.Col, e.Msg)
}

// newSyntaxError builds a SyntaxError for byte offset off in src.
func newSyntaxError(src string, off int, msg string) *SyntaxError {
	if off < 0 {
		off = 0
	}
	if off > len(src) {
		off = len(src)
	}
	pre := src[:off]
	line := 1 + strings.Count(pre, "\n")
	ls := strings.LastIndexByte(pre, '\n') + 1
	return &SyntaxError{Line: line, Col: 1 + utf8.RuneCountInString(pre[ls:]), Offset: off, Msg: msg}
}

func newDoc(opts Options) *dom.Document {
	doc := opts.Document
	if doc == nil {
		doc = dom.NewXMLDocument()
	} else {
		doc.IsHTML = false
	}
	if opts.URL != "" {
		doc.URL = opts.URL
	}
	if opts.ContentType != "" {
		doc.ContentType = opts.ContentType
	} else {
		doc.ContentType = "application/xml"
	}
	return doc
}

// Parse reads all of r and parses it. It always returns a non-nil document;
// on error the document holds what was parsed before the error.
func Parse(r io.Reader, opts Options) (*dom.Document, error) {
	lim := opts.Limits.withDefaults()
	b, err := io.ReadAll(io.LimitReader(r, int64(lim.MaxInputSize)+1))
	if err != nil {
		return newDoc(opts), err
	}
	return ParseBytes(b, opts)
}

// ParseString parses s, which is already decoded text (as for DOMParser):
// an encoding declaration and Options.Charset are ignored, and
// doc.CharacterSet is "UTF-8". Invalid UTF-8 in s is a well-formedness
// error.
func ParseString(s string, opts Options) (*dom.Document, error) {
	return parse([]byte(s), opts, true)
}

// ParseBytes parses b, detecting its encoding (BOM, Options.Charset, the
// XML declaration). b is not retained.
func ParseBytes(b []byte, opts Options) (*dom.Document, error) {
	return parse(b, opts, false)
}

func parse(b []byte, opts Options, text bool) (*dom.Document, error) {
	doc := newDoc(opts)
	lim := opts.Limits.withDefaults()
	if len(b) > lim.MaxInputSize {
		return doc, &SyntaxError{Line: 1, Col: 1, Msg: fmt.Sprintf("input exceeds limit of %d bytes", lim.MaxInputSize)}
	}
	var in input
	var err error
	if text {
		in = decodeText(b)
	} else {
		in, err = decodeInput(b, lim, opts.Charset)
	}
	if err != nil {
		return doc, err
	}
	doc.CharacterSet = in.charset
	p := newParser(doc, lim, in)
	p.onScript, p.abort = opts.OnScript, opts.Abort
	if err := p.parse(); err != nil {
		p.flushOnError()
		return doc, err
	}
	return doc, nil
}
