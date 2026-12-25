package pdfread

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/rc4"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
)

// Incremental updates (PDF 32000-1 7.5.6): changed and new objects are
// appended after the original bytes, followed by a cross-reference
// section of the same kind as the file's last one (a table, or a stream
// for files that use cross-reference streams) whose /Prev points to the
// original section. The original bytes are left untouched, so the byte
// ranges covered by digital signatures still verify.

// Write limits.
const (
	maxWriteObjects = 1 << 20
	maxWriteBytes   = 1 << 30
)

// ErrWrite is returned when an update cannot be written.
var ErrWrite = errors.New("pdf: cannot write update")

// MaxObjectNumber returns the largest object number in use (the
// cross-reference data and the trailer's /Size): new objects of an
// update are numbered after it.
func (d *Document) MaxObjectNumber() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	if sz, ok := d.trailer["Size"].(int); ok && sz > 0 && sz <= d.maxObjs+1 {
		n = sz - 1
	}
	for k := range d.xref {
		if k > n {
			n = k
		}
	}
	return n
}

// WriteUpdate returns the document's bytes followed by an incremental
// update that holds objs (replaced and new indirect objects; a nil value
// frees the object). Strings and streams are encrypted for encrypted
// files. Streams must be NewStream streams or streams of this document
// written back under their own reference.
func (d *Document) WriteUpdate(objs map[Ref]Object) ([]byte, error) {
	if len(objs) == 0 {
		return d.data, nil
	}
	if len(objs) > maxWriteObjects {
		return nil, fmt.Errorf("%w: too many objects", ErrWrite)
	}
	refs := make([]Ref, 0, len(objs))
	maxNum := d.MaxObjectNumber()
	for r := range objs {
		if r.Num <= 0 || r.Gen < 0 || r.Gen > 65535 || r.Num > d.maxObjs+maxWriteObjects {
			return nil, fmt.Errorf("%w: bad object number %v", ErrWrite, r)
		}
		refs = append(refs, r)
		maxNum = max(maxNum, r.Num)
	}
	sort.Slice(refs, func(i, j int) bool { return refs[i].Num < refs[j].Num })
	for i := 1; i < len(refs); i++ {
		if refs[i].Num == refs[i-1].Num {
			return nil, fmt.Errorf("%w: object %d given twice", ErrWrite, refs[i].Num)
		}
	}
	out := make([]byte, 0, len(d.data)+4096)
	out = append(out, d.data...)
	if len(out) > 0 && out[len(out)-1] != '\n' && out[len(out)-1] != '\r' {
		out = append(out, '\n')
	}
	// offsets in the file's convention (header-relative when the
	// original offsets ignore junk before %PDF-)
	shift := d.xrefShift
	type ent struct {
		num, gen, off int
		free          bool
	}
	ents := make([]ent, 0, len(refs)+1)
	for _, r := range refs {
		o := objs[r]
		if o == nil {
			ents = append(ents, ent{num: r.Num, gen: r.Gen + 1, free: true})
			continue
		}
		if s, ok := o.(*Stream); ok && s == nil {
			return nil, fmt.Errorf("%w: nil stream for object %d", ErrWrite, r.Num)
		}
		off := len(out) - shift
		var err error
		out = append(out, strconv.Itoa(r.Num)+" "+strconv.Itoa(r.Gen)+" obj\n"...)
		if out, err = d.appendIndirect(out, o, r); err != nil {
			return nil, err
		}
		out = append(out, "\nendobj\n"...)
		if len(out) > maxWriteBytes {
			return nil, fmt.Errorf("%w: update too large", ErrWrite)
		}
		ents = append(ents, ent{num: r.Num, gen: r.Gen, off: off})
	}
	d.mu.Lock()
	recovered := d.recovered
	useStream := d.xrefStream
	var full map[int]xrefEntry
	if recovered {
		// the original cross-reference data is broken: list every object
		full = make(map[int]xrefEntry, len(d.xref))
		for k, e := range d.xref {
			full[k] = e
			if e.kind == 2 {
				useStream = true
			}
		}
	}
	d.mu.Unlock()
	tr := Dict{}
	curTr := d.Trailer()
	for _, k := range []Name{"Root", "Info", "ID", "Encrypt"} {
		if v, ok := curTr[k]; ok {
			tr[k] = v
		}
	}
	if !recovered {
		tr["Prev"] = d.startXref
	}
	xrefOff := len(out) - shift
	if useStream {
		xnum := maxNum + 1
		maxNum = xnum
		type row struct {
			num int
			typ byte
			f2  int
			f3  int
		}
		var rows []row
		if full != nil {
			for _, k := range sortedKeys(full) {
				if _, written := findRef(refs, k); written || k <= 0 {
					continue // object 0 is the free list head, written below
				}
				e := full[k]
				rows = append(rows, row{k, e.kind, e.off, e.gen})
			}
			rows = append(rows, row{0, 0, 0, 65535})
		}
		for _, e := range ents {
			if e.free {
				rows = append(rows, row{e.num, 0, 0, e.gen})
			} else {
				rows = append(rows, row{e.num, 1, e.off, e.gen})
			}
		}
		rows = append(rows, row{xnum, 1, xrefOff, 0})
		sort.Slice(rows, func(i, j int) bool { return rows[i].num < rows[j].num })
		var data []byte
		var index Array
		for i := 0; i < len(rows); {
			j := i + 1
			for j < len(rows) && rows[j].num == rows[j-1].num+1 {
				j++
			}
			index = append(index, rows[i].num, j-i)
			for _, r := range rows[i:j] {
				f3 := min(max(r.f3, 0), 65535)
				data = append(data, r.typ, byte(r.f2>>24), byte(r.f2>>16), byte(r.f2>>8), byte(r.f2), byte(f3>>8), byte(f3))
			}
			i = j
		}
		tr["Type"] = Name("XRef")
		tr["Size"] = maxNum + 1
		tr["W"] = Array{1, 4, 2}
		tr["Index"] = index
		tr["Length"] = len(data)
		out = append(out, strconv.Itoa(xnum)+" 0 obj\n"...)
		var err error
		if out, err = appendObject(out, tr, 0); err != nil {
			return nil, err
		}
		out = append(out, "\nstream\n"...)
		out = append(out, data...)
		out = append(out, "\nendstream\nendobj\n"...)
	} else {
		type row struct {
			num, off, gen int
			free          bool
		}
		var rows []row
		if full != nil {
			rows = append(rows, row{0, 0, 65535, true})
			for _, k := range sortedKeys(full) {
				if _, written := findRef(refs, k); written || k <= 0 {
					continue // object 0 is the free list head above
				}
				e := full[k]
				if e.kind == 2 {
					continue // (a table cannot list them; useStream is set)
				}
				rows = append(rows, row{k, e.off, e.gen, e.kind == 0})
			}
		}
		for _, e := range ents {
			rows = append(rows, row{e.num, e.off, e.gen, e.free})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].num < rows[j].num })
		out = append(out, "xref\n"...)
		for i := 0; i < len(rows); {
			j := i + 1
			for j < len(rows) && rows[j].num == rows[j-1].num+1 {
				j++
			}
			out = append(out, strconv.Itoa(rows[i].num)+" "+strconv.Itoa(j-i)+"\n"...)
			for _, r := range rows[i:j] {
				kind := byte('n')
				if r.free {
					kind = 'f'
				}
				out = append(out, fmt.Sprintf("%010d %05d %c\r\n", max(r.off, 0), min(max(r.gen, 0), 65535), kind)...)
			}
			i = j
		}
		tr["Size"] = maxNum + 1
		out = append(out, "trailer\n"...)
		var err error
		if out, err = appendObject(out, tr, 0); err != nil {
			return nil, err
		}
		out = append(out, '\n')
	}
	out = append(out, "startxref\n"+strconv.Itoa(xrefOff)+"\n%%EOF\n"...)
	return out, nil
}

func findRef(refs []Ref, num int) (int, bool) {
	i := sort.Search(len(refs), func(i int) bool { return refs[i].Num >= num })
	return i, i < len(refs) && refs[i].Num == num
}

// appendIndirect appends the body of indirect object o (number r),
// encrypting its strings and stream data for encrypted files.
func (d *Document) appendIndirect(out []byte, o Object, r Ref) ([]byte, error) {
	s, isStream := o.(*Stream)
	if isStream && s == nil {
		return nil, fmt.Errorf("%w: nil stream for object %d", ErrWrite, r.Num)
	}
	if !isStream {
		if d.crypt != nil {
			o = d.crypt.encryptStrings(o, r, 0)
		}
		return appendObject(out, o, 0)
	}
	data := s.raw
	dict := make(Dict, len(s.Dict)+1)
	for k, v := range s.Dict {
		dict[k] = v
	}
	if d.crypt != nil {
		switch {
		case s.plain:
			m := d.crypt.stm
			if dict.Name("Type") == "Metadata" && !d.crypt.encryptMD {
				m = cmNone
			}
			data = d.crypt.encryptBytes(data, r, m)
		case s.ref != r:
			return nil, fmt.Errorf("%w: stream %v moved to %v", ErrWrite, s.ref, r)
		}
		dict = d.crypt.encryptStrings(dict, r, 0).(Dict)
	}
	dict["Length"] = len(data)
	out, err := appendObject(out, dict, 0)
	if err != nil {
		return nil, err
	}
	out = append(out, "\nstream\n"...)
	out = append(out, data...)
	out = append(out, "\nendstream"...)
	return out, nil
}

// encryptBytes encrypts data for object ref (Algorithm 1; AES with a
// random IV and PKCS#5 padding).
func (s *security) encryptBytes(data []byte, ref Ref, m cryptMethod) []byte {
	switch m {
	case cmRC4:
		c, err := rc4.NewCipher(s.objectKey(ref, m))
		if err != nil {
			return data
		}
		out := make([]byte, len(data))
		c.XORKeyStream(out, data)
		return out
	case cmAESV2, cmAESV3:
		b, err := aes.NewCipher(s.objectKey(ref, m))
		if err != nil {
			return data
		}
		pad := 16 - len(data)%16
		buf := make([]byte, 16+len(data)+pad)
		if _, err := rand.Read(buf[:16]); err != nil {
			return data
		}
		copy(buf[16:], data)
		for i := 16 + len(data); i < len(buf); i++ {
			buf[i] = byte(pad)
		}
		cipher.NewCBCEncrypter(b, buf[:16]).CryptBlocks(buf[16:], buf[16:])
		return buf
	}
	return data
}

func (s *security) encryptStrings(o Object, ref Ref, depth int) Object {
	if depth > maxNesting+2 || s.str == cmNone {
		return o
	}
	switch v := o.(type) {
	case String:
		return String(s.encryptBytes([]byte(v), ref, s.str))
	case Array:
		out := make(Array, len(v))
		for i, e := range v {
			out[i] = s.encryptStrings(e, ref, depth+1)
		}
		return out
	case Dict:
		out := make(Dict, len(v))
		for k, e := range v {
			out[k] = s.encryptStrings(e, ref, depth+1)
		}
		return out
	}
	return o
}

// AppendObject appends the PDF syntax of a direct object (no streams).
func AppendObject(b []byte, o Object) ([]byte, error) { return appendObject(b, o, 0) }

func appendObject(b []byte, o Object, depth int) ([]byte, error) {
	if depth > maxNesting {
		return nil, fmt.Errorf("%w: nesting too deep", ErrWrite)
	}
	switch v := o.(type) {
	case nil:
		return append(b, "null"...), nil
	case bool:
		return strconv.AppendBool(b, v), nil
	case int:
		return strconv.AppendInt(b, int64(v), 10), nil
	case float64:
		return AppendNumber(b, v), nil
	case Name:
		return appendName(b, v), nil
	case String:
		return appendString(b, v), nil
	case Ref:
		return append(b, v.String()...), nil
	case Array:
		b = append(b, '[')
		for i, e := range v {
			if i > 0 {
				b = append(b, ' ')
			}
			var err error
			if b, err = appendObject(b, e, depth+1); err != nil {
				return nil, err
			}
		}
		return append(b, ']'), nil
	case Dict:
		keys := make([]string, 0, len(v))
		for k := range v {
			keys = append(keys, string(k))
		}
		sort.Strings(keys)
		b = append(b, "<<"...)
		for _, k := range keys {
			b = append(b, ' ')
			b = appendName(b, Name(k))
			b = append(b, ' ')
			var err error
			if b, err = appendObject(b, v[Name(k)], depth+1); err != nil {
				return nil, err
			}
		}
		return append(b, " >>"...), nil
	case keyword:
		return append(b, string(v)...), nil
	}
	return nil, fmt.Errorf("%w: cannot write %T", ErrWrite, o)
}

// AppendNumber appends a real number (at most 4 decimals; non-finite
// values as 0).
func AppendNumber(b []byte, v float64) []byte {
	if math.IsNaN(v) || math.IsInf(v, 0) || math.Abs(v) > 1e9 {
		return append(b, '0')
	}
	v = math.Round(v*10000) / 10000
	if v == math.Trunc(v) {
		return strconv.AppendInt(b, int64(v), 10)
	}
	s := strconv.FormatFloat(v, 'f', 4, 64)
	for s[len(s)-1] == '0' {
		s = s[:len(s)-1]
	}
	return append(b, s...)
}

func appendName(b []byte, n Name) []byte {
	b = append(b, '/')
	for i := 0; i < len(n); i++ {
		c := n[i]
		if c < 0x21 || c > 0x7e || c == '#' || isDelim(c) {
			b = append(b, '#', "0123456789ABCDEF"[c>>4], "0123456789ABCDEF"[c&15])
			continue
		}
		b = append(b, c)
	}
	return b
}

func appendString(b []byte, s String) []byte {
	bin := 0
	for i := 0; i < len(s); i++ {
		if c := s[i]; c < 0x20 && c != '\n' && c != '\r' && c != '\t' || c >= 0x7f {
			bin++
		}
	}
	if bin*4 > len(s) {
		b = append(b, '<')
		for i := 0; i < len(s); i++ {
			b = append(b, "0123456789ABCDEF"[s[i]>>4], "0123456789ABCDEF"[s[i]&15])
		}
		return append(b, '>')
	}
	b = append(b, '(')
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '(', ')', '\\':
			b = append(b, '\\', c)
		case '\r':
			b = append(b, '\\', 'r')
		case '\n':
			b = append(b, '\\', 'n')
		default:
			if c < 0x20 || c >= 0x7f {
				b = append(b, '\\', '0'+c>>6, '0'+c>>3&7, '0'+c&7)
			} else {
				b = append(b, c)
			}
		}
	}
	return append(b, ')')
}

// EncodeTextString encodes s as a PDF text string: PDFDocEncoding when
// every character has a code there (ASCII and Latin-1 mostly), else
// UTF-16BE with a byte order mark.
func EncodeTextString(s string) String {
	var b bytes.Buffer
	ok := true
	for _, r := range s {
		c, has := pdfDocCode(r)
		if !has {
			ok = false
			break
		}
		b.WriteByte(c)
	}
	if ok {
		return String(b.String())
	}
	b.Reset()
	b.WriteString("\xfe\xff")
	for _, r := range s {
		if r > 0xffff {
			r -= 0x10000
			hi, lo := 0xd800+(r>>10), 0xdc00+(r&0x3ff)
			b.WriteByte(byte(hi >> 8))
			b.WriteByte(byte(hi))
			b.WriteByte(byte(lo >> 8))
			b.WriteByte(byte(lo))
			continue
		}
		b.WriteByte(byte(r >> 8))
		b.WriteByte(byte(r))
	}
	return String(b.String())
}

var pdfDocRev = func() map[rune]byte {
	m := make(map[rune]byte, 256)
	for i := 255; i >= 0; i-- {
		if r := pdfDocRune[i]; r != 0xfffd {
			m[r] = byte(i)
		}
	}
	return m
}()

func pdfDocCode(r rune) (byte, bool) {
	if r == '\t' || r == '\n' || r == '\r' {
		return byte(r), true
	}
	c, ok := pdfDocRev[r]
	if !ok || c < 0x20 || c == 0x7f {
		return 0, false
	}
	return c, true
}
