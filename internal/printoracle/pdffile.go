package printoracle

import (
	"bytes"
	"compress/flate"
	"compress/zlib"
	"errors"
	"io"
	"regexp"
	"strconv"
)

type xrefEntry struct {
	typ    int // 1: offset, 2: in object stream
	off    int // type 1: byte offset; type 2: object stream number
	idx    int // type 2: index in the stream
	gen    int
	exists bool
}

// File is a parsed PDF file.
type File struct {
	data    []byte
	xref    map[int]xrefEntry
	trailer Dict
	cache   map[int]any
	loading map[int]bool
	objStms map[int]*objStm
	budget  int // remaining object loads (bounds work on hostile files)
	ops     int // content operators interpreted (all pages)
	forms   map[*Stream][]byte
}

type objStm struct {
	data  []byte
	first int
	offs  map[int]int // index -> offset
	nums  []int
}

// Open parses the cross-reference structure of a PDF.
func Open(data []byte) (f *File, err error) {
	if recoverPanics {
		defer func() {
			if r := recover(); r != nil {
				f, err = nil, errors.New("pdf: internal error while parsing")
			}
		}()
	}
	f = &File{data: data, xref: map[int]xrefEntry{}, cache: map[int]any{}, loading: map[int]bool{},
		objStms: map[int]*objStm{}, budget: 200000}
	if !bytes.HasPrefix(bytes.TrimLeft(data[:min(len(data), 1024)], "\x00\t\r\n "), []byte("%PDF-")) &&
		!bytes.Contains(data[:min(len(data), 1024)], []byte("%PDF-")) {
		return nil, errors.New("pdf: not a PDF file")
	}
	if err := f.readXrefChain(); err != nil || f.trailer == nil || f.trailer["Root"] == nil {
		f.xref = map[int]xrefEntry{}
		f.trailer = nil
		f.reconstruct()
	}
	if f.trailer == nil {
		return nil, errors.New("pdf: no trailer")
	}
	return f, nil
}

func (f *File) readXrefChain() error {
	tail := f.data
	if len(tail) > 4096 {
		tail = tail[len(tail)-4096:]
	}
	i := bytes.LastIndex(tail, []byte("startxref"))
	if i < 0 {
		return errSyntax
	}
	l := lexer{b: tail, pos: i + len("startxref")}
	t := l.next()
	if t.k != tNum || !t.int {
		return errSyntax
	}
	off := int(t.i)
	seen := map[int]bool{}
	for n := 0; n < 64; n++ {
		if off <= 0 || off >= len(f.data) || seen[off] {
			break
		}
		seen[off] = true
		tr, err := f.readXrefSection(off)
		if err != nil {
			return err
		}
		if f.trailer == nil {
			f.trailer = tr
		}
		// hybrid files: /XRefStm
		if xs, ok := tr["XRefStm"].(int64); ok && !seen[int(xs)] {
			seen[int(xs)] = true
			f.readXrefSection(int(xs))
		}
		prev, ok := tr["Prev"].(int64)
		if !ok {
			break
		}
		off = int(prev)
	}
	return nil
}

func (f *File) setEntry(num int, e xrefEntry) {
	if num < 0 || num >= maxObjects || len(f.xref) >= maxObjects {
		return
	}
	if _, ok := f.xref[num]; ok {
		return // newer section already set it
	}
	f.xref[num] = e
}

func (f *File) readXrefSection(off int) (Dict, error) {
	l := lexer{b: f.data, pos: off}
	l.skipWS()
	if bytes.HasPrefix(f.data[l.pos:], []byte("xref")) {
		l.pos += 4
		for {
			l.skipWS()
			if bytes.HasPrefix(f.data[l.pos:], []byte("trailer")) {
				l.pos += len("trailer")
				p := parser{lex: l}
				v, err := p.object(0)
				d, _ := v.(Dict)
				if err != nil || d == nil {
					return nil, errSyntax
				}
				return d, nil
			}
			t1 := l.next()
			t2 := l.next()
			if t1.k != tNum || t2.k != tNum || !t1.int || !t2.int || t1.i < 0 || t2.i < 0 || t2.i > maxObjects {
				return nil, errSyntax
			}
			start, count := int(t1.i), int(t2.i)
			for k := 0; k < count; k++ {
				a := l.next()
				b := l.next()
				c := l.next()
				if a.k != tNum || b.k != tNum || c.k != tKeyword {
					return nil, errSyntax
				}
				num := start + k
				if c.s == "n" {
					f.setEntry(num, xrefEntry{typ: 1, off: int(a.i), gen: int(b.i), exists: true})
				} else {
					f.setEntry(num, xrefEntry{})
				}
			}
		}
	}
	// xref stream
	_, v, err := f.parseIndirectAt(off)
	if err != nil {
		return nil, err
	}
	s, ok := v.(*Stream)
	if !ok {
		return nil, errSyntax
	}
	data, err := f.decodeStream(s)
	if err != nil {
		return nil, err
	}
	w, _ := s.Dict["W"].(Array)
	if len(w) != 3 {
		return nil, errSyntax
	}
	var ws [3]int
	for i := range ws {
		x, _ := num(w[i])
		if x < 0 || x > 8 {
			return nil, errSyntax
		}
		ws[i] = int(x)
	}
	size := int(numOr(s.Dict["Size"], 0))
	idx, _ := s.Dict["Index"].(Array)
	if len(idx) == 0 {
		idx = Array{int64(0), int64(size)}
	}
	rec := ws[0] + ws[1] + ws[2]
	if rec == 0 {
		return nil, errSyntax
	}
	pos := 0
	field := func(n int) int {
		v := 0
		for i := 0; i < n; i++ {
			v = v<<8 | int(data[pos])
			pos++
		}
		return v
	}
	for i := 0; i+1 < len(idx); i += 2 {
		start := int(numOr(idx[i], 0))
		count := int(numOr(idx[i+1], 0))
		for k := 0; k < count; k++ {
			if pos+rec > len(data) {
				break
			}
			typ := 1
			if ws[0] > 0 {
				typ = field(ws[0])
			}
			a := field(ws[1])
			b := field(ws[2])
			switch typ {
			case 1:
				f.setEntry(start+k, xrefEntry{typ: 1, off: a, gen: b, exists: true})
			case 2:
				f.setEntry(start+k, xrefEntry{typ: 2, off: a, idx: b, exists: true})
			default:
				f.setEntry(start+k, xrefEntry{})
			}
		}
	}
	return s.Dict, nil
}

var objRe = regexp.MustCompile(`(\d+)\s+(\d+)\s+obj\b`)

// reconstruct rebuilds the xref by scanning for "N G obj".
func (f *File) reconstruct() {
	for _, m := range objRe.FindAllSubmatchIndex(f.data, maxObjects) {
		n, err1 := strconv.Atoi(string(f.data[m[2]:m[3]]))
		g, err2 := strconv.Atoi(string(f.data[m[4]:m[5]]))
		if err1 != nil || err2 != nil || n >= maxObjects {
			continue
		}
		f.xref[n] = xrefEntry{typ: 1, off: m[0], gen: g, exists: true} // later ones win
	}
	// trailer: last "trailer" dict, else an XRef stream with /Root,
	// else any catalog object
	if i := bytes.LastIndex(f.data, []byte("trailer")); i >= 0 {
		p := parser{lex: lexer{b: f.data, pos: i + 7}}
		if v, err := p.object(0); err == nil {
			if d, ok := v.(Dict); ok && d["Root"] != nil {
				f.trailer = d
				return
			}
		}
	}
	for num := range f.xref {
		v := f.Resolve(Ref{num, 0})
		if s, ok := v.(*Stream); ok && s.Dict.name("Type") == "XRef" && s.Dict["Root"] != nil {
			f.trailer = s.Dict
			return
		}
		if d, ok := v.(Dict); ok && d.name("Type") == "Catalog" {
			f.trailer = Dict{"Root": Ref{num, 0}}
		}
	}
}

// parseIndirectAt parses "N G obj <object> [stream...]" at off.
func (f *File) parseIndirectAt(off int) (int, any, error) {
	if off < 0 || off >= len(f.data) {
		return 0, nil, errSyntax
	}
	p := parser{lex: lexer{b: f.data, pos: off}}
	t1, t2, t3 := p.tok(), p.tok(), p.tok()
	if t1.k != tNum || t2.k != tNum || t3.k != tKeyword || t3.s != "obj" {
		return 0, nil, errSyntax
	}
	v, err := p.object(0)
	if err != nil {
		return 0, nil, err
	}
	d, isDict := v.(Dict)
	if !isDict {
		return int(t1.i), v, nil
	}
	// stream?
	save := p.lex.pos
	if len(p.peek) == 0 {
		p.lex.skipWS()
		if bytes.HasPrefix(f.data[p.lex.pos:], []byte("stream")) {
			start := p.lex.pos + len("stream")
			if start < len(f.data) && f.data[start] == '\r' {
				start++
			}
			if start < len(f.data) && f.data[start] == '\n' {
				start++
			}
			n := -1
			if lv := f.resolveDepth(d["Length"], 1); lv != nil {
				if x, ok := num(lv); ok && x >= 0 && start+int(x) <= len(f.data) {
					n = int(x)
					// sanity: endstream should follow
					rest := f.data[start+n : min(len(f.data), start+n+32)]
					if !bytes.Contains(rest, []byte("endstream")) {
						n = -1
					}
				}
			}
			if n < 0 {
				e := bytes.Index(f.data[start:], []byte("endstream"))
				if e < 0 {
					e = len(f.data) - start
				}
				n = e
				for n > 0 && (f.data[start+n-1] == '\n' || f.data[start+n-1] == '\r') {
					n--
				}
			}
			return int(t1.i), &Stream{Dict: d, Raw: f.data[start : start+n]}, nil
		}
	}
	_ = save
	return int(t1.i), d, nil
}

// Resolve follows a reference (any other value is returned as is).
func (f *File) Resolve(v any) any { return f.resolveDepth(v, 0) }

func (f *File) resolveDepth(v any, depth int) any {
	r, ok := v.(Ref)
	if !ok {
		return v
	}
	if depth > 16 {
		return nil
	}
	if c, ok := f.cache[r.Num]; ok {
		return c
	}
	if f.loading[r.Num] || f.budget <= 0 {
		return nil
	}
	f.budget--
	f.loading[r.Num] = true
	defer delete(f.loading, r.Num)
	e, ok := f.xref[r.Num]
	var out any
	if ok && e.exists {
		switch e.typ {
		case 1:
			if _, obj, err := f.parseIndirectAt(e.off); err == nil {
				out = obj
			}
		case 2:
			out = f.fromObjStm(e.off, r.Num, e.idx, depth)
		}
	}
	f.cache[r.Num] = out
	return out
}

func (f *File) fromObjStm(stmNum, num, idx, depth int) any {
	os := f.objStms[stmNum]
	if os == nil {
		s, ok := f.resolveDepth(Ref{stmNum, 0}, depth+1).(*Stream)
		if !ok {
			return nil
		}
		data, err := f.decodeStream(s)
		if err != nil {
			return nil
		}
		n := int(numOr(s.Dict["N"], 0))
		first := int(numOr(s.Dict["First"], 0))
		if n < 0 || n > maxObjects || first < 0 || first > len(data) {
			return nil
		}
		os = &objStm{data: data, first: first, offs: map[int]int{}}
		l := lexer{b: data[:first]}
		for i := 0; i < n; i++ {
			a, b := l.next(), l.next()
			if a.k != tNum || b.k != tNum {
				break
			}
			os.offs[i] = int(b.i)
			os.nums = append(os.nums, int(a.i))
		}
		f.objStms[stmNum] = os
	}
	off, ok := os.offs[idx]
	if !ok || idx >= len(os.nums) || os.nums[idx] != num {
		// index mismatch: search by number
		ok = false
		for i, n := range os.nums {
			if n == num {
				off, ok = os.offs[i], true
				break
			}
		}
		if !ok {
			return nil
		}
	}
	pos := os.first + off
	if pos < 0 || pos >= len(os.data) {
		return nil
	}
	p := parser{lex: lexer{b: os.data, pos: pos}}
	v, err := p.object(0)
	if err != nil {
		return nil
	}
	return v
}

// Get resolves d[k].
func (f *File) Get(d Dict, k Name) any {
	if d == nil {
		return nil
	}
	return f.Resolve(d[k])
}

func (f *File) dict(v any) Dict {
	switch x := f.Resolve(v).(type) {
	case Dict:
		return x
	case *Stream:
		return x.Dict
	}
	return nil
}

func (f *File) array(v any) Array {
	a, _ := f.Resolve(v).(Array)
	return a
}

// decodeStream applies the stream's filters (FlateDecode with
// predictors, ASCIIHexDecode; others are left as is).
func (f *File) decodeStream(s *Stream) ([]byte, error) {
	data := s.Raw
	filters := []any{}
	switch x := f.Resolve(s.Dict["Filter"]).(type) {
	case Name:
		filters = append(filters, x)
	case Array:
		filters = append(filters, x...)
	}
	parmsV := f.Resolve(s.Dict["DecodeParms"])
	for i, fv := range filters {
		name, _ := f.Resolve(fv).(Name)
		var parms Dict
		switch p := parmsV.(type) {
		case Dict:
			if i == 0 {
				parms = p
			}
		case Array:
			if i < len(p) {
				parms, _ = f.Resolve(p[i]).(Dict)
			}
		}
		var err error
		switch name {
		case "FlateDecode", "Fl":
			data, err = inflate(data)
			if err != nil {
				return nil, err
			}
			data, err = unpredict(data, parms)
			if err != nil {
				return nil, err
			}
		case "ASCIIHexDecode", "AHx":
			l := lexer{b: append(append([]byte{}, data...), '>')}
			data = l.hexString()
		default:
			return data, errors.New("pdf: unsupported filter " + string(name))
		}
	}
	return data, nil
}

func inflate(b []byte) ([]byte, error) {
	var r io.Reader
	zr, err := zlib.NewReader(bytes.NewReader(b))
	if err == nil {
		r = zr
	} else {
		r = flate.NewReader(bytes.NewReader(b))
	}
	out, err := io.ReadAll(io.LimitReader(r, maxStreamBytes+1))
	if len(out) > maxStreamBytes {
		return nil, errors.New("pdf: stream too large")
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, nil // tolerate truncated streams (checksum errors)
}

func unpredict(b []byte, parms Dict) ([]byte, error) {
	if parms == nil {
		return b, nil
	}
	pred := int(numOr(parms["Predictor"], 1))
	if pred < 10 {
		return b, nil // TIFF predictor 2 unsupported (unused by our producers)
	}
	cols := int(numOr(parms["Columns"], 1))
	colors := int(numOr(parms["Colors"], 1))
	bpc := int(numOr(parms["BitsPerComponent"], 8))
	if cols <= 0 || cols > 1<<20 || colors <= 0 || colors > 32 || bpc <= 0 || bpc > 16 {
		return nil, errSyntax
	}
	bpp := max(1, colors*bpc/8)
	row := (cols*colors*bpc + 7) / 8
	var out []byte
	prev := make([]byte, row)
	for pos := 0; pos+1+row <= len(b); pos += 1 + row {
		t := b[pos]
		cur := append([]byte(nil), b[pos+1:pos+1+row]...)
		for i := range cur {
			var left, up, ul byte
			if i >= bpp {
				left = cur[i-bpp]
				ul = prev[i-bpp]
			}
			up = prev[i]
			switch t {
			case 1:
				cur[i] += left
			case 2:
				cur[i] += up
			case 3:
				cur[i] += byte((int(left) + int(up)) / 2)
			case 4:
				cur[i] += paeth(left, up, ul)
			}
		}
		out = append(out, cur...)
		prev = cur
	}
	return out, nil
}

func paeth(a, b, c byte) byte {
	p := int(a) + int(b) - int(c)
	pa, pb, pc := abs(p-int(a)), abs(p-int(b)), abs(p-int(c))
	if pa <= pb && pa <= pc {
		return a
	}
	if pb <= pc {
		return b
	}
	return c
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
