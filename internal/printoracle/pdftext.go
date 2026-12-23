package printoracle

import (
	"bytes"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Glyph is one positioned character (or ligature) on a page, in CSS px
// with a top-left origin.
type Glyph struct {
	X, Y  float64 // origin on the baseline
	W     float64 // advance
	Size  float64 // font size (vertical scale of the text matrix)
	Text  string
	Space bool // the code was a word space
}

// Page is the extracted text of one page.
type Page struct {
	W, H   float64 // CSS px
	Glyphs []Glyph
}

// Limits for content interpretation.
const (
	maxPages       = 5000
	maxOps         = 20_000_000 // per document
	maxGlyphs      = 1_000_000
	maxFormDepth   = 12
	maxStateDepth  = 256
	maxPageTreeLvl = 64
)

const ptToPx = 96.0 / 72.0

// ExtractText parses a PDF and returns the positioned text of every page.
func ExtractText(data []byte) (pages []Page, err error) {
	if recoverPanics {
		defer func() {
			if r := recover(); r != nil {
				err = errors.New("pdf: internal error while extracting text")
			}
		}()
	}
	f, err := Open(data)
	if err != nil {
		return nil, err
	}
	root := f.dict(f.trailer["Root"])
	if root == nil {
		return nil, errors.New("pdf: no catalog")
	}
	var walk func(n any, inh Dict, depth int)
	seen := map[Ref]bool{}
	walk = func(n any, inh Dict, depth int) {
		if depth > maxPageTreeLvl || len(pages) >= maxPages {
			return
		}
		if r, ok := n.(Ref); ok {
			if seen[r] {
				return
			}
			seen[r] = true
		}
		d := f.dict(n)
		if d == nil {
			return
		}
		// inheritable attributes
		ni := Dict{}
		for k, v := range inh {
			ni[k] = v
		}
		for _, k := range []Name{"MediaBox", "CropBox", "Resources", "Rotate"} {
			if v, ok := d[k]; ok {
				ni[k] = v
			}
		}
		if d.name("Type") == "Pages" || (d["Kids"] != nil && d.name("Type") != "Page") {
			for _, k := range f.array(d["Kids"]) {
				walk(k, ni, depth+1)
			}
			return
		}
		pages = append(pages, f.extractPage(d, ni))
	}
	walk(root["Pages"], Dict{}, 0)
	return pages, nil
}

type matrix [6]float64

var identity = matrix{1, 0, 0, 1, 0, 0}

// mul returns m × n (m applied first).
func (m matrix) mul(n matrix) matrix {
	return matrix{
		m[0]*n[0] + m[1]*n[2], m[0]*n[1] + m[1]*n[3],
		m[2]*n[0] + m[3]*n[2], m[2]*n[1] + m[3]*n[3],
		m[4]*n[0] + m[5]*n[2] + n[4], m[4]*n[1] + m[5]*n[3] + n[5],
	}
}

func (m matrix) apply(x, y float64) (float64, float64) {
	return m[0]*x + m[2]*y + m[4], m[1]*x + m[3]*y + m[5]
}

func matrixOf(a Array) (matrix, bool) {
	if len(a) != 6 {
		return identity, false
	}
	var m matrix
	for i := range m {
		v, ok := num(a[i])
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			return identity, false
		}
		m[i] = v
	}
	return m, true
}

type gstate struct {
	ctm  matrix
	clip [4]float64 // device-space bounding box of the clip (x0 y0 x1 y1, pt)
	// text state (part of the graphics state)
	font               *font
	size               float64
	tc, tw, th, tl, ts float64
}

type interp struct {
	f      *File
	page   *Page
	box    [4]float64
	fonts  map[any]*font
	stack  []gstate
	gs     gstate
	tm     matrix
	tlm    matrix
	formOn map[*Stream]bool
	// current path bounding box (device space) and pending W/W*
	path     [4]float64
	hasPath  bool
	clipNext bool
}

func (in *interp) addPoint(x, y float64) {
	dx, dy := in.gs.ctm.apply(x, y)
	if !in.hasPath {
		in.path = [4]float64{dx, dy, dx, dy}
		in.hasPath = true
		return
	}
	in.path[0] = math.Min(in.path[0], dx)
	in.path[1] = math.Min(in.path[1], dy)
	in.path[2] = math.Max(in.path[2], dx)
	in.path[3] = math.Max(in.path[3], dy)
}

// endPath finishes the current path (painting operators and n): a
// pending clip intersects the clip box with the path's bounding box.
func (in *interp) endPath() {
	if in.clipNext {
		c := &in.gs.clip
		if !in.hasPath {
			*c = [4]float64{0, 0, 0, 0}
		} else {
			c[0] = math.Max(c[0], in.path[0])
			c[1] = math.Max(c[1], in.path[1])
			c[2] = math.Min(c[2], in.path[2])
			c[3] = math.Min(c[3], in.path[3])
		}
	}
	in.clipNext, in.hasPath = false, false
}

// visible reports whether a glyph origin lies inside the clip box.
func (in *interp) visible(x, y float64) bool {
	const tol = 0.5
	c := in.gs.clip
	return x >= c[0]-tol && x <= c[2]+tol && y >= c[1]-tol && y <= c[3]+tol
}

func (f *File) extractPage(d Dict, inh Dict) Page {
	box := [4]float64{0, 0, 612, 792}
	mb := f.array(inh["MediaBox"])
	if cb := f.array(inh["CropBox"]); len(cb) == 4 {
		mb = cb
	}
	if len(mb) == 4 {
		for i := range box {
			box[i] = numOr(f.Resolve(mb[i]), box[i])
		}
	}
	if box[2] < box[0] {
		box[0], box[2] = box[2], box[0]
	}
	if box[3] < box[1] {
		box[1], box[3] = box[3], box[1]
	}
	pg := Page{W: (box[2] - box[0]) * ptToPx, H: (box[3] - box[1]) * ptToPx}
	in := &interp{f: f, page: &pg, box: box, fonts: map[any]*font{}, formOn: map[*Stream]bool{}}
	in.gs = gstate{ctm: identity, th: 1, clip: box}
	res := f.dict(inh["Resources"])
	var content []byte
	switch c := f.Resolve(d["Contents"]).(type) {
	case *Stream:
		content, _ = f.decodeStream(c)
	case Array:
		for _, e := range c {
			if s, ok := f.Resolve(e).(*Stream); ok {
				b, _ := f.decodeStream(s)
				if len(content)+len(b) > maxStreamBytes {
					break
				}
				content = append(content, b...)
				content = append(content, '\n')
			}
		}
	}
	in.run(content, res, 0)
	return pg
}

func (in *interp) run(content []byte, res Dict, depth int) {
	p := parser{lex: lexer{b: content}}
	var operands []any
	for in.f.ops < maxOps {
		t := p.tok()
		if t.k == tEOF {
			return
		}
		if t.k != tKeyword || t.s == "true" || t.s == "false" || t.s == "null" {
			p.unread(t)
			v, err := p.object(0)
			if err != nil {
				return
			}
			if len(operands) < 64 {
				operands = append(operands, v)
			}
			continue
		}
		in.f.ops++
		op := t.s
		if op == "BI" {
			// inline image: skip to EI
			b := p.lex.b
			i := p.lex.pos
			for i+2 < len(b) {
				if b[i] == 'E' && b[i+1] == 'I' && isWhite(b[i-1]) && (i+2 >= len(b) || isWhite(b[i+2]) || isDelim(b[i+2])) {
					break
				}
				i++
			}
			p.lex.pos = min(len(b), i+2)
			operands = operands[:0]
			continue
		}
		in.op(op, operands, res, depth)
		operands = operands[:0]
	}
}

func nums(ops []any, n int) ([]float64, bool) {
	if len(ops) < n {
		return nil, false
	}
	out := make([]float64, n)
	for i := 0; i < n; i++ {
		v, ok := num(ops[len(ops)-n+i])
		if !ok || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, false
		}
		out[i] = v
	}
	return out, true
}

func (in *interp) op(op string, ops []any, res Dict, depth int) {
	gs := &in.gs
	switch op {
	case "q":
		if len(in.stack) < maxStateDepth {
			in.stack = append(in.stack, *gs)
		}
	case "Q":
		if n := len(in.stack); n > 0 {
			*gs = in.stack[n-1]
			in.stack = in.stack[:n-1]
		}
	case "cm":
		if v, ok := nums(ops, 6); ok {
			gs.ctm = matrix{v[0], v[1], v[2], v[3], v[4], v[5]}.mul(gs.ctm)
		}
	case "m", "l":
		if v, ok := nums(ops, 2); ok {
			in.addPoint(v[0], v[1])
		}
	case "c":
		if v, ok := nums(ops, 6); ok {
			in.addPoint(v[0], v[1])
			in.addPoint(v[2], v[3])
			in.addPoint(v[4], v[5])
		}
	case "v", "y":
		if v, ok := nums(ops, 4); ok {
			in.addPoint(v[0], v[1])
			in.addPoint(v[2], v[3])
		}
	case "re":
		if v, ok := nums(ops, 4); ok {
			in.addPoint(v[0], v[1])
			in.addPoint(v[0]+v[2], v[1])
			in.addPoint(v[0], v[1]+v[3])
			in.addPoint(v[0]+v[2], v[1]+v[3])
		}
	case "W", "W*":
		in.clipNext = true
	case "n", "f", "F", "f*", "S", "s", "B", "B*", "b", "b*":
		in.endPath()
	case "BT":
		in.tm, in.tlm = identity, identity
	case "ET":
	case "Tf":
		if len(ops) >= 2 {
			if n, ok := ops[len(ops)-2].(Name); ok {
				gs.font = in.font(res, n)
			}
			gs.size = numOr(ops[len(ops)-1], gs.size)
		}
	case "Tc":
		if v, ok := nums(ops, 1); ok {
			gs.tc = v[0]
		}
	case "Tw":
		if v, ok := nums(ops, 1); ok {
			gs.tw = v[0]
		}
	case "Tz":
		if v, ok := nums(ops, 1); ok {
			gs.th = v[0] / 100
		}
	case "TL":
		if v, ok := nums(ops, 1); ok {
			gs.tl = v[0]
		}
	case "Ts":
		if v, ok := nums(ops, 1); ok {
			gs.ts = v[0]
		}
	case "Td":
		if v, ok := nums(ops, 2); ok {
			in.tlm = matrix{1, 0, 0, 1, v[0], v[1]}.mul(in.tlm)
			in.tm = in.tlm
		}
	case "TD":
		if v, ok := nums(ops, 2); ok {
			gs.tl = -v[1]
			in.tlm = matrix{1, 0, 0, 1, v[0], v[1]}.mul(in.tlm)
			in.tm = in.tlm
		}
	case "Tm":
		if v, ok := nums(ops, 6); ok {
			in.tlm = matrix{v[0], v[1], v[2], v[3], v[4], v[5]}
			in.tm = in.tlm
		}
	case "T*":
		in.nextLine()
	case "Tj":
		if len(ops) >= 1 {
			if s, ok := ops[len(ops)-1].([]byte); ok {
				in.show(s)
			}
		}
	case "'":
		in.nextLine()
		if len(ops) >= 1 {
			if s, ok := ops[len(ops)-1].([]byte); ok {
				in.show(s)
			}
		}
	case "\"":
		if len(ops) >= 3 {
			gs.tw = numOr(ops[len(ops)-3], gs.tw)
			gs.tc = numOr(ops[len(ops)-2], gs.tc)
			in.nextLine()
			if s, ok := ops[len(ops)-1].([]byte); ok {
				in.show(s)
			}
		}
	case "TJ":
		if len(ops) >= 1 {
			if a, ok := ops[len(ops)-1].(Array); ok {
				for _, e := range a {
					switch x := e.(type) {
					case []byte:
						in.show(x)
					default:
						if n, ok := num(x); ok && !math.IsNaN(n) && !math.IsInf(n, 0) {
							tx := -n / 1000 * gs.size * gs.th
							in.tm = matrix{1, 0, 0, 1, tx, 0}.mul(in.tm)
						}
					}
				}
			}
		}
	case "Do":
		if len(ops) >= 1 && depth < maxFormDepth {
			n, _ := ops[len(ops)-1].(Name)
			xo := in.f.dict(in.f.Get(res, "XObject"))
			s, ok := in.f.Resolve(xo[n]).(*Stream)
			if !ok || s.Dict.name("Subtype") != "Form" || in.formOn[s] {
				return
			}
			in.formOn[s] = true
			defer delete(in.formOn, s)
			data, ok := in.f.forms[s]
			if !ok {
				var err error
				if data, err = in.f.decodeStream(s); err != nil {
					data = nil
				}
				if in.f.forms == nil {
					in.f.forms = map[*Stream][]byte{}
				}
				in.f.forms[s] = data
			}
			saved, savedStack := *gs, len(in.stack)
			if m, ok := matrixOf(in.f.array(s.Dict["Matrix"])); ok {
				gs.ctm = m.mul(gs.ctm)
			}
			fres := in.f.dict(s.Dict["Resources"])
			if fres == nil {
				fres = res
			}
			savedTm, savedTlm := in.tm, in.tlm
			in.run(data, fres, depth+1)
			*gs = saved
			in.stack = in.stack[:min(savedStack, len(in.stack))]
			in.tm, in.tlm = savedTm, savedTlm
		}
	}
}

func (in *interp) nextLine() {
	in.tlm = matrix{1, 0, 0, 1, 0, -in.gs.tl}.mul(in.tlm)
	in.tm = in.tlm
}

func (in *interp) show(s []byte) {
	gs := &in.gs
	fnt := gs.font
	if fnt == nil {
		fnt = defaultFont
	}
	for pos := 0; pos < len(s); {
		code, n := fnt.nextCode(s[pos:])
		pos += n
		w0 := fnt.width(code) / 1000
		trm := matrix{gs.size * gs.th, 0, 0, gs.size, 0, gs.ts}.mul(in.tm).mul(gs.ctm)
		x, y := trm.apply(0, 0)
		x2, y2 := trm.apply(w0, 0)
		size := math.Hypot(trm[2], trm[3])
		txt := fnt.text(code)
		isSpace := n == 1 && code == 32
		if len(in.page.Glyphs) < maxGlyphs && in.visible(x, y) {
			in.page.Glyphs = append(in.page.Glyphs, Glyph{
				X:    (x - in.box[0]) * ptToPx,
				Y:    (in.box[3] - y) * ptToPx,
				W:    math.Hypot(x2-x, y2-y) * ptToPx,
				Size: size * ptToPx,
				Text: txt, Space: isSpace || txt == " ",
			})
		}
		tx := w0*gs.size + gs.tc
		if isSpace {
			tx += gs.tw
		}
		tx *= gs.th
		in.tm = matrix{1, 0, 0, 1, tx, 0}.mul(in.tm)
	}
}

// ---- fonts ----

type font struct {
	twoByte  bool
	codeLens []codeRange // from an embedded encoding CMap (Type0)
	toUni    map[uint32]string
	enc      map[uint32]string // simple fonts: code -> unicode via encoding
	widths   map[uint32]float64
	dw       float64
	scale    float64 // Type3: FontMatrix[0]*1000; else 1
}

type codeRange struct {
	n      int
	lo, hi uint32
}

var defaultFont = &font{dw: 500, scale: 1}

func (fn *font) nextCode(b []byte) (uint32, int) {
	if len(fn.codeLens) > 0 {
		for n := 1; n <= 4 && n <= len(b); n++ {
			var c uint32
			for i := 0; i < n; i++ {
				c = c<<8 | uint32(b[i])
			}
			for _, r := range fn.codeLens {
				if r.n == n && c >= r.lo && c <= r.hi {
					return c, n
				}
			}
		}
	}
	if fn.twoByte && len(b) >= 2 {
		return uint32(b[0])<<8 | uint32(b[1]), 2
	}
	return uint32(b[0]), 1
}

func (fn *font) width(c uint32) float64 {
	if w, ok := fn.widths[c]; ok {
		return w * fn.scale
	}
	return fn.dw * fn.scale
}

func (fn *font) text(c uint32) string {
	if s, ok := fn.toUni[c]; ok {
		return s
	}
	if s, ok := fn.enc[c]; ok {
		return s
	}
	if !fn.twoByte && c >= 32 && c < 256 {
		return string(rune(c))
	}
	return "\uFFFD"
}

func (in *interp) font(res Dict, n Name) *font {
	fd := in.f.dict(in.f.Get(res, "Font"))
	ref := fd[n]
	r, isRef := ref.(Ref)
	if !isRef {
		return in.f.loadFont(in.f.dict(ref)) // direct font dict: not cached
	}
	if fn, ok := in.fonts[r]; ok {
		return fn
	}
	fn := in.f.loadFont(in.f.dict(ref))
	if len(in.fonts) < 4096 {
		in.fonts[r] = fn
	}
	return fn
}

func (f *File) loadFont(d Dict) *font {
	fn := &font{dw: 1000, scale: 1, widths: map[uint32]float64{}}
	if d == nil {
		return defaultFont
	}
	sub := d.name("Subtype")
	if sub == "Type0" {
		fn.twoByte = true
		if s, ok := f.Resolve(d["Encoding"]).(*Stream); ok {
			if b, err := f.decodeStream(s); err == nil {
				fn.codeLens = parseCodespace(b)
			}
		}
		desc := f.array(d["DescendantFonts"])
		if len(desc) > 0 {
			cd := f.dict(desc[0])
			fn.dw = numOr(f.Resolve(cd["DW"]), 1000)
			w := f.array(cd["W"])
			for i := 0; i < len(w) && len(fn.widths) < 1<<17; {
				first, ok := num(f.Resolve(w[i]))
				if !ok || i+1 >= len(w) {
					break
				}
				if arr, ok := f.Resolve(w[i+1]).(Array); ok {
					for k, e := range arr {
						if len(fn.widths) >= 1<<17 {
							break
						}
						fn.widths[uint32(first)+uint32(k)] = numOr(f.Resolve(e), fn.dw)
					}
					i += 2
					continue
				}
				if i+2 >= len(w) {
					break
				}
				last, _ := num(f.Resolve(w[i+1]))
				wv := numOr(f.Resolve(w[i+2]), fn.dw)
				for c := first; c <= last && c-first < 1<<16 && len(fn.widths) < 1<<17; c++ {
					fn.widths[uint32(c)] = wv
				}
				i += 3
			}
		}
	} else {
		first := int(numOr(f.Resolve(d["FirstChar"]), 0))
		for i, e := range f.array(d["Widths"]) {
			if i > 1<<16 {
				break
			}
			fn.widths[uint32(first+i)] = numOr(f.Resolve(e), 0)
		}
		fn.dw = 0
		if fdsc := f.dict(d["FontDescriptor"]); fdsc != nil {
			fn.dw = numOr(f.Resolve(fdsc["MissingWidth"]), 0)
		}
		if sub == "Type3" {
			if m, ok := matrixOf(f.array(d["FontMatrix"])); ok {
				fn.scale = m[0] * 1000
			}
		}
		fn.enc = simpleEncoding(f, f.Resolve(d["Encoding"]))
	}
	if s, ok := f.Resolve(d["ToUnicode"]).(*Stream); ok {
		if b, err := f.decodeStream(s); err == nil {
			fn.toUni = parseToUnicode(b)
		}
	}
	return fn
}

// parseCodespace reads begincodespacerange entries of a CMap.
func parseCodespace(b []byte) []codeRange {
	var out []codeRange
	p := parser{lex: lexer{b: b}}
	in := false
	var pend [][]byte
	for i := 0; i < 1<<20; i++ {
		t := p.tok()
		if t.k == tEOF {
			break
		}
		switch {
		case t.k == tKeyword && t.s == "begincodespacerange":
			in, pend = true, nil
		case t.k == tKeyword && t.s == "endcodespacerange":
			in = false
		case in && t.k == tString:
			pend = append(pend, t.b)
			if len(pend) == 2 {
				lo, hi := pend[0], pend[1]
				if len(lo) == len(hi) && len(lo) >= 1 && len(lo) <= 4 && len(out) < 256 {
					out = append(out, codeRange{n: len(lo), lo: beUint(lo), hi: beUint(hi)})
				}
				pend = nil
			}
		}
	}
	return out
}

func beUint(b []byte) uint32 {
	var v uint32
	for _, c := range b {
		v = v<<8 | uint32(c)
	}
	return v
}

func utf16BE(b []byte) string {
	if len(b)%2 == 1 {
		return string(b)
	}
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
	}
	return string(utf16.Decode(u))
}

// parseToUnicode reads bfchar/bfrange entries of a ToUnicode CMap.
func parseToUnicode(b []byte) map[uint32]string {
	m := map[uint32]string{}
	p := parser{lex: lexer{b: b}}
	mode := ""
	var args []any
	for i := 0; i < 1<<22 && len(m) < 1<<20; i++ {
		t := p.tok()
		if t.k == tEOF {
			break
		}
		if t.k == tKeyword {
			switch t.s {
			case "beginbfchar", "beginbfrange":
				mode, args = t.s, nil
				continue
			case "endbfchar", "endbfrange":
				mode, args = "", nil
				continue
			}
		}
		if mode == "" {
			continue
		}
		p.unread(t)
		v, err := p.object(0)
		if err != nil {
			break
		}
		args = append(args, v)
		if mode == "beginbfchar" && len(args) == 2 {
			src, _ := args[0].([]byte)
			if dst, ok := args[1].([]byte); ok {
				m[beUint(src)] = utf16BE(dst)
			}
			args = nil
		} else if mode == "beginbfrange" && len(args) == 3 {
			lo, _ := args[0].([]byte)
			hi, _ := args[1].([]byte)
			l, h := beUint(lo), beUint(hi)
			if h >= l && h-l < 1<<16 {
				switch dst := args[2].(type) {
				case []byte:
					base := []rune(utf16BE(dst))
					for c := l; c <= h && len(m) < 1<<20; c++ {
						if len(base) == 0 {
							break
						}
						r := append([]rune(nil), base...)
						r[len(r)-1] += rune(c - l)
						m[c] = string(r)
					}
				case Array:
					for k, e := range dst {
						if s, ok := e.([]byte); ok && l+uint32(k) <= h {
							m[l+uint32(k)] = utf16BE(s)
						}
					}
				}
			}
			args = nil
		}
	}
	return m
}

// simpleEncoding maps codes of a simple font through /Encoding
// Differences glyph names (base encodings are approximated by Latin-1).
func simpleEncoding(f *File, v any) map[uint32]string {
	d, ok := v.(Dict)
	if !ok {
		return nil
	}
	m := map[uint32]string{}
	code := 0
	for _, e := range f.array(d["Differences"]) {
		switch x := f.Resolve(e).(type) {
		case int64:
			code = int(x)
		case float64:
			code = int(x)
		case Name:
			if code >= 0 && code < 256 {
				if s := glyphNameText(string(x)); s != "" {
					m[uint32(code)] = s
				}
			}
			code++
		}
	}
	return m
}

var glyphNames = map[string]string{
	"space": " ", "exclam": "!", "quotedbl": "\"", "numbersign": "#", "dollar": "$", "percent": "%",
	"ampersand": "&", "quotesingle": "'", "quoteright": "\u2019", "parenleft": "(", "parenright": ")",
	"asterisk": "*", "plus": "+", "comma": ",", "hyphen": "-", "period": ".", "slash": "/",
	"zero": "0", "one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6",
	"seven": "7", "eight": "8", "nine": "9", "colon": ":", "semicolon": ";", "less": "<", "equal": "=",
	"greater": ">", "question": "?", "at": "@", "bracketleft": "[", "backslash": "\\", "bracketright": "]",
	"asciicircum": "^", "underscore": "_", "grave": "`", "quoteleft": "\u2018", "braceleft": "{", "bar": "|",
	"braceright": "}", "asciitilde": "~", "bullet": "\u2022", "endash": "\u2013", "emdash": "\u2014",
	"fi": "fi", "fl": "fl", "ff": "ff", "ffi": "ffi", "ffl": "ffl",
}

func glyphNameText(n string) string {
	if s, ok := glyphNames[n]; ok {
		return s
	}
	if len(n) == 1 {
		return n
	}
	if strings.HasPrefix(n, "uni") && len(n) >= 7 {
		if v, err := strconv.ParseUint(n[3:7], 16, 32); err == nil {
			return string(rune(v))
		}
	}
	if strings.HasPrefix(n, "u") && len(n) >= 5 && len(n) <= 7 {
		if v, err := strconv.ParseUint(n[1:], 16, 32); err == nil && v <= 0x10FFFF {
			return string(rune(v))
		}
	}
	return ""
}

// ---- lines ----

// Line is a run of glyphs sharing a baseline, left to right.
type Line struct {
	X, Y, W float64 // left, baseline, width (CSS px)
	Size    float64
	Text    string // normalized: single spaces, trimmed
}

// lineGroups groups a page's glyphs by baseline, top to bottom, each
// group sorted left to right.
func (p *Page) lineGroups() [][]Glyph {
	gs := make([]Glyph, 0, len(p.Glyphs))
	for _, g := range p.Glyphs {
		if g.Text == "" || g.Size <= 0 {
			continue
		}
		gs = append(gs, g)
	}
	sort.SliceStable(gs, func(i, j int) bool { return gs[i].Y < gs[j].Y })
	var groups [][]Glyph
	for _, g := range gs {
		n := len(groups)
		if n > 0 {
			last := groups[n-1]
			ref := last[0]
			tol := math.Max(1, 0.3*math.Min(ref.Size, g.Size))
			if math.Abs(g.Y-ref.Y) <= tol {
				groups[n-1] = append(last, g)
				continue
			}
		}
		groups = append(groups, []Glyph{g})
	}
	for _, grp := range groups {
		sort.SliceStable(grp, func(i, j int) bool { return grp[i].X < grp[j].X })
	}
	return groups
}

// Lines groups a page's glyphs into lines, top to bottom.
func (p *Page) Lines() []Line {
	var out []Line
	for _, grp := range p.lineGroups() {
		var sb strings.Builder
		x0, x1 := grp[0].X, grp[0].X
		size := 0.0
		prevEnd := math.Inf(-1)
		for _, g := range grp {
			if prevEnd > math.Inf(-1) && g.X-prevEnd > 0.2*g.Size {
				sb.WriteByte(' ')
			}
			sb.WriteString(g.Text)
			prevEnd = g.X + g.W
			x1 = math.Max(x1, g.X+g.W)
			size = math.Max(size, g.Size)
		}
		t := normalize(sb.String())
		if t == "" {
			continue
		}
		out = append(out, Line{X: x0, Y: grp[0].Y, W: x1 - x0, Size: size, Text: t})
	}
	return out
}

// Word is a run of non-space glyphs on one line.
type Word struct {
	X0, X1, Y float64 // left, right, baseline (CSS px)
	Size      float64
	Text      string
}

// Words splits the page's lines into words (at space glyphs and gaps).
func (p *Page) Words() []Word {
	var out []Word
	for _, grp := range p.lineGroups() {
		var cur *Word
		prevEnd := math.Inf(-1)
		flush := func() {
			if cur != nil && strings.TrimSpace(cur.Text) != "" {
				cur.Text = normalize(cur.Text)
				out = append(out, *cur)
			}
			cur = nil
		}
		for _, g := range grp {
			gap := prevEnd > math.Inf(-1) && g.X-prevEnd > 0.2*g.Size
			if g.Space || strings.TrimSpace(g.Text) == "" || gap {
				flush()
			}
			prevEnd = g.X + g.W
			if g.Space || strings.TrimSpace(g.Text) == "" {
				continue
			}
			if cur == nil {
				cur = &Word{X0: g.X, Y: g.Y}
			}
			cur.Text += g.Text
			cur.X1 = g.X + g.W
			cur.Size = math.Max(cur.Size, g.Size)
		}
		flush()
	}
	return out
}

func normalize(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u00a0', '\t', '\n', '\r':
			return ' '
		case '\u00ad', '\u200b', '\ufeff':
			return -1
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// pageText returns the page's lines joined by newlines (debugging).
func pageText(p *Page) string {
	var b bytes.Buffer
	for _, l := range p.Lines() {
		b.WriteString(l.Text)
		b.WriteByte('\n')
	}
	return b.String()
}
