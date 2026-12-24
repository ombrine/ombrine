package pdfread

import (
	"bytes"
	"math"
)

// Operand is one operand of a content-stream operator. Numbers are kept
// unboxed (IsNum, Num); everything else is in Obj.
type Operand struct {
	Num   float64
	Obj   Object
	IsNum bool
}

// maxOperands bounds the operand stack of a content stream; operands
// beyond it are discarded (they would be garbage anyway).
const maxOperands = 1 << 14

// ContentParser tokenizes a content stream into operators with their
// operands. Inline images (BI ... ID ... EI) are returned as operator
// "BI" with a single operand holding an inline *Stream.
type ContentParser struct {
	p    parser
	args []Operand
}

// NewContentParser returns a parser over data.
func NewContentParser(data []byte) *ContentParser {
	return &ContentParser{p: parser{lex: lexer{data: data}}}
}

// SetBudget makes the parser poll b (interrupt, deadline) while it skips
// long malformed runs (stray delimiters, white space, junk tokens) that
// produce no operator; a stopped budget ends the stream.
func (c *ContentParser) SetBudget(b *Budget) { c.p.lex.budget = b }

// maxSkippedTokens is how many tokens Next skips (stray delimiters,
// keywords inside objects) between budget polls.
const maxSkippedTokens = 4096

// Next returns the next operator and its operands. The operator bytes
// and the operand slice are valid until the next call. ok is false at
// the end of the data.
func (c *ContentParser) Next() (op []byte, args []Operand, ok bool) {
	c.args = c.args[:0]
	for skipped := 1; ; skipped++ {
		if skipped%maxSkippedTokens == 0 && c.p.lex.budget.Err() != nil {
			c.p.lex.pos = len(c.p.lex.data)
			c.p.peek = c.p.peek[:0]
			return nil, nil, false
		}
		t := c.p.nextTok()
		switch t.kind {
		case tokEOF:
			return nil, nil, false
		case tokInt:
			c.push(Operand{Num: float64(t.i), IsNum: true})
		case tokReal:
			c.push(Operand{Num: t.f, IsNum: true})
		case tokKeyword:
			switch string(t.b) {
			case "true":
				c.push(Operand{Obj: true})
				continue
			case "false":
				c.push(Operand{Obj: false})
				continue
			case "null":
				c.push(Operand{})
				continue
			case "BI":
				img := c.inlineImage()
				if img == nil {
					continue
				}
				c.args = append(c.args[:0], Operand{Obj: img})
				return []byte("BI"), c.args, true
			}
			return t.b, c.args, true
		case tokArrayClose, tokDictClose, tokBraceClose:
			continue // stray delimiters
		case tokBraceOpen:
			continue
		default:
			o, err := c.p.objectFrom(t)
			if err != nil {
				return nil, nil, false
			}
			if _, kw := o.(keyword); kw {
				continue
			}
			c.push(Operand{Obj: o})
		}
	}
}

func (c *ContentParser) push(o Operand) {
	if len(c.args) >= maxOperands {
		copy(c.args, c.args[1:])
		c.args = c.args[:len(c.args)-1]
	}
	c.args = append(c.args, o)
}

// Pos returns the current byte offset.
func (c *ContentParser) Pos() int { return c.p.lex.pos }

// inlineImage parses an inline image after "BI".
func (c *ContentParser) inlineImage() *Stream {
	dict := Dict{}
	for n := 0; n < 1000; n++ {
		t := c.p.nextTok()
		if t.kind == tokEOF {
			return nil
		}
		if t.kind == tokKeyword && string(t.b) == "ID" {
			break
		}
		if t.kind != tokName {
			continue
		}
		key := internName(t.b)
		v, err := c.p.object()
		if err != nil {
			return nil
		}
		if kw, ok := v.(keyword); ok {
			if kw == "ID" {
				dict[key] = nil
				break
			}
			continue
		}
		dict[expandInlineKey(key)] = expandInlineValue(v)
	}
	if len(c.p.peek) > 0 {
		c.p.peek = c.p.peek[:0]
	}
	d := c.p.lex.data
	start := c.p.lex.pos
	if start < len(d) && isWhite(d[start]) {
		start++
	}
	end := -1
	// unfiltered images have a computable size
	if dict["Filter"] == nil {
		if n := inlineImageSize(dict); n > 0 && start <= len(d) && n <= len(d)-start {
			q := start + n
			for q < len(d) && isWhite(d[q]) && q < start+n+8 {
				q++
			}
			if bytes.HasPrefix(d[q:], []byte("EI")) && (q+2 == len(d) || !isRegular(d[q+2])) {
				c.p.lex.pos = q + 2
				return NewInlineStream(dict, d[start:start+n:start+n])
			}
		}
	}
	for p := start; p+1 < len(d); {
		i := bytes.Index(d[p:], []byte("EI"))
		if i < 0 {
			break
		}
		at := p + i
		p = at + 2
		if at > start && !isWhite(d[at-1]) {
			continue
		}
		if at+2 < len(d) && !isWhite(d[at+2]) {
			continue
		}
		// the following bytes should look like content operators
		if !looksLikeOps(d[at+2 : min(len(d), at+2+16)]) {
			continue
		}
		end = at
		c.p.lex.pos = at + 2
		break
	}
	if end < 0 {
		end = len(d)
		c.p.lex.pos = len(d)
	}
	data := d[start:end]
	// strip the single white-space before EI
	if n := len(data); n > 0 && isWhite(data[n-1]) {
		data = data[:n-1]
	}
	return NewInlineStream(dict, data[:len(data):len(data)])
}

func looksLikeOps(b []byte) bool {
	for _, c := range b {
		if c < 0x09 || c > 0x7e || (c > 0x0d && c < 0x20) {
			return false
		}
	}
	return true
}

var inlineKeys = map[Name]Name{
	"BPC": "BitsPerComponent", "CS": "ColorSpace", "D": "Decode", "DP": "DecodeParms", "F": "Filter",
	"H": "Height", "IM": "ImageMask", "I": "Interpolate", "W": "Width", "L": "Length",
}

func expandInlineKey(k Name) Name {
	if f, ok := inlineKeys[k]; ok {
		return f
	}
	return k
}

var inlineValues = map[Name]Name{
	"G": "DeviceGray", "RGB": "DeviceRGB", "CMYK": "DeviceCMYK", "I": "Indexed",
	"AHx": "ASCIIHexDecode", "A85": "ASCII85Decode", "LZW": "LZWDecode", "Fl": "FlateDecode",
	"RL": "RunLengthDecode", "CCF": "CCITTFaxDecode", "DCT": "DCTDecode",
}

func expandInlineValue(v Object) Object {
	switch x := v.(type) {
	case Name:
		if f, ok := inlineValues[x]; ok {
			return f
		}
	case Array:
		out := make(Array, len(x))
		for i, e := range x {
			out[i] = expandInlineValue(e)
		}
		return out
	}
	return v
}

// inlineImageSize computes the byte size of unfiltered inline image
// data, or -1 when unknown (named color spaces) or invalid (a bit depth
// other than 1, 2, 4, 8 or 16). The size is computed in int64 (up to
// 2^35 bytes for 65536×65536 CMYK at 16 bits) and refused above
// math.MaxInt32, so it cannot wrap, even with a 32-bit int.
func inlineImageSize(d Dict) int {
	w, _ := Int(d["Width"])
	h, _ := Int(d["Height"])
	if w <= 0 || h <= 0 || w > 1<<16 || h > 1<<16 {
		return -1
	}
	bpc := 1
	comps := 1
	if im, _ := d["ImageMask"].(bool); !im {
		bpc, _ = Int(d["BitsPerComponent"])
		switch {
		case bpc <= 0:
			bpc = 8
		case bpc != 1 && bpc != 2 && bpc != 4 && bpc != 8 && bpc != 16:
			return -1 // not a PDF bit depth: the data is found by its EI
		}
		switch cs := d["ColorSpace"].(type) {
		case Name:
			switch cs {
			case "DeviceGray", "CalGray":
				comps = 1
			case "DeviceRGB", "CalRGB":
				comps = 3
			case "DeviceCMYK":
				comps = 4
			default:
				return -1
			}
		case Array:
			if len(cs) > 0 && (cs[0] == Name("Indexed") || cs[0] == Name("I")) {
				comps = 1
			} else {
				return -1
			}
		default:
			return -1
		}
	}
	n := (int64(w)*int64(comps)*int64(bpc) + 7) / 8 * int64(h)
	if n <= 0 || n > math.MaxInt32 {
		return -1
	}
	return int(n)
}
