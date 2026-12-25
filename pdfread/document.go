package pdfread

import (
	"bytes"
	"container/list"
	"errors"
	"fmt"
	"sort"
	"sync"
	"sync/atomic"
)

// Errors returned by Open and object access.
var (
	ErrFormat   = errors.New("pdf: malformed file")
	ErrPassword = errors.New("pdf: password required")
	ErrEncrypt  = errors.New("pdf: unsupported encryption")
)

// Options configures Open.
type Options struct {
	// Password is tried as the user and the owner password when the
	// document is encrypted ("" first in any case).
	Password string
	// MaxObjects bounds the number of cross-reference entries
	// (default 4M).
	MaxObjects int
}

// Document is an opened PDF file. Its methods are safe for concurrent
// use.
type Document struct {
	data   []byte
	hdrOff int // offset of "%PDF-" (junk before the header shifts offsets)

	jbig2G jbig2GlobalsCache // decoded JBIG2Globals (filter_bilevel.go)

	mu          sync.Mutex
	xref        map[int]xrefEntry
	trailer     Dict
	trailerSnap atomic.Pointer[Dict]
	cache       map[int]Object
	cacheBytes  int64
	objStms     map[int]*objStm // nil value: being parsed or failed
	objStmLRU   *list.List      // decoded object streams, most recently used first (values: stream numbers)
	objStmBytes int             // decoded bytes held by objStms
	structBytes int64           // object and xref stream bytes decoded over the document's life
	loading     map[int]bool    // objects being parsed (cycle detection)
	recovered   bool            // xref rebuilt by scanning
	startXref   int             // offset of the last cross-reference section (write.go)
	xrefShift   int             // hdrOff when the file's offsets ignore junk before the header
	xrefStream  bool            // the last section is a cross-reference stream
	pendingStms []int           // object streams found by recovery, not yet registered
	endstream   []int           // sorted offsets of "endstream" (lazy)
	esDone      bool

	crypt   *security
	maxObjs int

	pagesOnce sync.Once
	pages     []Ref // page objects in document order
	pageDicts []Dict
	pagesErr  error
	pageIdx   map[Ref]int // page object -> index (first occurrence)

	destsOnce sync.Once
	destsIdx  map[string]Object // the catalog's /Names /Dests name tree, indexed once

	outlineOnce sync.Once
	outline     []*OutlineItem

	// Warnings collects recoverable problems (bounded), for diagnostics.
	warnMu   sync.Mutex
	warnings []string
}

type xrefEntry struct {
	kind uint8 // 1: offset, 2: compressed in object stream
	off  int   // byte offset (kind 1) or object stream number (kind 2)
	gen  int   // generation (kind 1) or index in the object stream (kind 2)
}

type objStm struct {
	data []byte
	offs map[int]int // object number -> offset in data
	mem  int         // data + map overhead accounted in objStmBytes
	err  error
	elem *list.Element
}

const (
	// Structural stream budgets (object streams and xref streams are
	// decoded outside any render budget, on behalf of the document):
	// one object stream decodes to at most maxObjStmBytes (real ones are
	// well under 1 MiB); decoded object streams are kept in an LRU of
	// maxObjStmCacheBytes (objects parsed from them are cached on their
	// own); one xref stream decodes to at most maxXrefStmBytes; and all
	// of them together may decode maxStructDecoded bytes over the
	// document's life, after which further object streams fail.
	maxObjStmBytes      = 16 << 20
	maxObjStmCacheBytes = 64 << 20
	maxObjCacheBytes    = 64 << 20
	maxXrefStmBytes     = 64 << 20
	maxStructDecoded    = 512 << 20

	defaultMaxObjects = 4 << 20
	maxXrefSections   = 1024
	maxRefChain       = 32
	// maxObjNum is the largest object number a cross-reference
	// subsection may describe; beyond it the section is broken and the
	// file is recovered by scanning (as Poppler does).
	maxObjNum = 1<<31 - 1
)

// Open parses the file structure of a PDF (header, cross-reference
// data, trailer, encryption). Objects are parsed lazily. A file whose
// cross-reference data is broken is recovered by scanning for objects.
// Encrypted files are opened with the empty user password or
// opts.Password; ErrPassword means another password is needed.
func Open(data []byte, opts Options) (doc *Document, err error) {
	defer func() {
		if r := recover(); r != nil {
			doc, err = nil, fmt.Errorf("%w: internal error: %v", ErrFormat, r)
		}
	}()
	d := &Document{data: data, cache: map[int]Object{}, loading: map[int]bool{}}
	d.resetObjStmsLocked()
	d.maxObjs = opts.MaxObjects
	if d.maxObjs <= 0 {
		d.maxObjs = defaultMaxObjects
	}
	head := data[:min(len(data), 1024)]
	i := bytes.Index(head, []byte("%PDF-"))
	if i < 0 {
		// no header: still try (some servers send PDFs with garbage),
		// but only if objects can be found
		i = 0
	}
	d.hdrOff = i
	if err := d.readXref(); err != nil || d.trailer == nil || d.trailer["Root"] == nil {
		d.warn("rebuilding cross-reference table: %v", err)
		if err := d.recover(); err != nil {
			return nil, err
		}
	} else if !d.rootOK() {
		d.warn("catalog unreachable through cross-reference data; rebuilding")
		if err := d.recover(); err != nil {
			return nil, err
		}
	}
	if enc := d.trailer["Encrypt"]; enc != nil {
		if err := d.setupSecurity(opts.Password); err != nil {
			return nil, err
		}
		d.mu.Lock()
		d.cache = map[int]Object{}
		d.cacheBytes = 0
		d.resetObjStmsLocked()
		var err error
		if d.recovered {
			err = d.finishRecoveryLocked()
		}
		d.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *Document) warn(format string, args ...any) {
	d.warnMu.Lock()
	defer d.warnMu.Unlock()
	if len(d.warnings) < 100 {
		d.warnings = append(d.warnings, fmt.Sprintf(format, args...))
	}
}

// Warnings returns the recoverable problems seen so far.
func (d *Document) Warnings() []string {
	d.warnMu.Lock()
	defer d.warnMu.Unlock()
	return append([]string(nil), d.warnings...)
}

// Trailer returns the (merged) trailer dictionary (immutable snapshot).
func (d *Document) Trailer() Dict {
	if p := d.trailerSnap.Load(); p != nil {
		return *p
	}
	return nil
}

func (d *Document) publishTrailerLocked(tr Dict) {
	d.trailer = tr
	if tr == nil {
		d.trailerSnap.Store(nil)
		return
	}
	cp := make(Dict, len(tr))
	for k, v := range tr {
		cp[k] = v
	}
	d.trailerSnap.Store(&cp)
}

// Data returns the file bytes.
func (d *Document) Data() []byte { return d.data }

// Encrypted reports whether the file uses the standard security handler.
func (d *Document) Encrypted() bool { return d.crypt != nil }

func (d *Document) rootOK() bool {
	cat, ok := d.Resolve(d.trailer["Root"]).(Dict)
	if !ok || cat["Pages"] == nil {
		return false
	}
	if d.trailer["Encrypt"] != nil {
		// the page tree root may sit in an object stream that cannot be
		// decrypted yet
		return true
	}
	_, ok = d.Resolve(cat["Pages"]).(Dict)
	return ok
}

// ---- cross-reference reading ----

func (d *Document) readXref() error {
	data := d.data
	tail := max(0, len(data)-4096)
	i := bytes.LastIndex(data[tail:], []byte("startxref"))
	if i < 0 {
		return errors.New("no startxref")
	}
	lx := lexer{data: data, pos: tail + i + len("startxref")}
	t := lx.next()
	if t.kind != tokInt || t.i < 0 {
		return errors.New("bad startxref")
	}
	d.xref = map[int]xrefEntry{}
	queue := []int{t.i}
	seen := map[int]bool{}
	first := true
	for len(queue) > 0 && len(seen) < maxXrefSections {
		off := queue[0]
		queue = queue[1:]
		if seen[off] {
			continue
		}
		seen[off] = true
		trailer, err := d.readXrefSection(off)
		shift := 0
		if err != nil && d.hdrOff > 0 {
			trailer, err = d.readXrefSection(off + d.hdrOff)
			shift = d.hdrOff
		}
		if err != nil {
			if first {
				return err
			}
			d.warn("xref section at %d: %v", off, err)
			break
		}
		if first {
			d.trailer = Dict{}
			first = false
			d.startXref, d.xrefShift = off, shift
			lx := lexer{data: data, pos: off + shift}
			lx.skipWhite()
			d.xrefStream = !bytes.HasPrefix(data[lx.pos:], []byte("xref"))
		}
		for k, v := range trailer {
			if _, ok := d.trailer[k]; !ok && k != "Prev" && k != "XRefStm" {
				d.trailer[k] = v
			}
		}
		if p, ok := trailer["Prev"].(int); ok && p >= 0 {
			queue = append(queue, p)
		}
	}
	d.publishTrailerLocked(d.trailer)
	return nil
}

func (d *Document) addEntry(num int, e xrefEntry) {
	if num <= 0 || len(d.xref) >= d.maxObjs {
		return
	}
	if _, ok := d.xref[num]; !ok {
		d.xref[num] = e
	}
}

// readXrefSection reads a classic table (with its trailer) or an xref
// stream at off and returns the trailer dictionary.
func (d *Document) readXrefSection(off int) (Dict, error) {
	if off < 0 || off >= len(d.data) {
		return nil, errors.New("xref offset out of range")
	}
	lx := lexer{data: d.data, pos: off}
	lx.skipWhite()
	if bytes.HasPrefix(d.data[lx.pos:], []byte("xref")) {
		return d.readXrefTable(lx.pos + 4)
	}
	return d.readXrefStream(lx.pos)
}

func (d *Document) readXrefTable(pos int) (Dict, error) {
	p := newParser(d.data, pos)
	type ent struct {
		num int
		e   xrefEntry
	}
	var ents []ent
	for {
		t := p.peekTok(0)
		if t.kind == tokKeyword && string(t.b) == "trailer" {
			p.nextTok()
			break
		}
		if t.kind != tokInt {
			return nil, errors.New("bad xref subsection header")
		}
		p.nextTok()
		start := t.i
		t2 := p.nextTok()
		if t2.kind != tokInt || t2.i < 0 || start < 0 {
			return nil, errors.New("bad xref subsection header")
		}
		count := t2.i
		if count > (len(d.data)-p.lex.pos)/5+1 {
			return nil, errors.New("xref subsection too long")
		}
		if start > maxObjNum-count {
			return nil, errors.New("xref subsection out of range")
		}
		for k := 0; k < count; k++ {
			a, b, c := p.nextTok(), p.nextTok(), p.nextTok()
			if a.kind != tokInt || b.kind != tokInt || c.kind != tokKeyword {
				return nil, errors.New("bad xref entry")
			}
			if k == 0 && start == 1 && c.b[0] == 'f' && b.i == 65535 {
				start = 0 // common off-by-one: "1 n" starting with the free head
			}
			if c.b[0] == 'n' && a.i > 0 {
				ents = append(ents, ent{start + k, xrefEntry{kind: 1, off: a.i, gen: b.i}})
			}
		}
	}
	tr, err := p.object()
	trailer, ok := tr.(Dict)
	if err != nil || !ok {
		return nil, errors.New("bad trailer")
	}
	// hybrid file: the xref stream's entries take precedence
	if xs, ok := trailer["XRefStm"].(int); ok && xs > 0 && xs < len(d.data) {
		if _, err := d.readXrefStream(xs); err != nil {
			d.warn("XRefStm: %v", err)
		}
	}
	for _, e := range ents {
		d.addEntry(e.num, e.e)
	}
	return trailer, nil
}

func (d *Document) readXrefStream(pos int) (Dict, error) {
	p := newParser(d.data, pos)
	a, b, c := p.nextTok(), p.nextTok(), p.nextTok()
	if a.kind != tokInt || b.kind != tokInt || c.kind != tokKeyword || string(c.b) != "obj" {
		return nil, errors.New("xref offset does not point to an object")
	}
	o, err := p.object()
	dict, ok := o.(Dict)
	if err != nil || !ok || dict.Name("Type") != "XRef" {
		return nil, errors.New("not an xref stream")
	}
	s, err := d.streamAfterDict(p, dict, Ref{a.i, b.i}, true)
	if err != nil {
		return nil, err
	}
	s.plain = true // xref streams are never encrypted
	data, err := d.decodeStructural(s, maxXrefStmBytes)
	if err != nil && len(data) == 0 {
		return nil, err
	}
	w, ok := dict["W"].(Array)
	if !ok || len(w) < 3 {
		return nil, errors.New("xref stream without W")
	}
	var ws [3]int
	row := 0
	for i := 0; i < 3; i++ {
		v, ok := Int(w[i])
		if !ok || v < 0 || v > 8 {
			return nil, errors.New("bad W")
		}
		ws[i] = v
		row += v
	}
	if row == 0 {
		return nil, errors.New("bad W")
	}
	size, _ := Int(dict["Size"])
	index := Array{0, size}
	if idx, ok := dict["Index"].(Array); ok && len(idx) >= 2 {
		index = idx
	}
	field := func(b []byte, def int) int {
		if len(b) == 0 {
			return def
		}
		var v int64
		for _, c := range b {
			v = v<<8 | int64(c)
			if v > 1<<40 || int64(int(v)) != v {
				return -1
			}
		}
		return int(v)
	}
	pos = 0
	for i := 0; i+1 < len(index); i += 2 {
		start, ok1 := Int(index[i])
		count, ok2 := Int(index[i+1])
		if !ok1 || !ok2 || start < 0 || count < 0 {
			break
		}
		if start > maxObjNum-count {
			return nil, errors.New("xref stream /Index out of range")
		}
		for k := 0; k < count; k++ {
			if pos+row > len(data) {
				break
			}
			r := data[pos : pos+row]
			pos += row
			typ := field(r[:ws[0]], 1)
			f2 := field(r[ws[0]:ws[0]+ws[1]], 0)
			f3 := field(r[ws[0]+ws[1]:], 0)
			switch typ {
			case 1:
				if f2 > 0 {
					d.addEntry(start+k, xrefEntry{kind: 1, off: f2, gen: f3})
				}
			case 2:
				if f2 > 0 {
					d.addEntry(start+k, xrefEntry{kind: 2, off: f2, gen: f3})
				}
			}
		}
	}
	return dict, nil
}

// ---- recovery ----

// recover rebuilds the cross-reference table by scanning the whole
// file for "n g obj" and "trailer" keywords (later definitions win).
func (d *Document) recover() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.recoverLocked()
}

func (d *Document) recoverLocked() error {
	if d.recovered {
		return nil
	}
	d.recovered = true
	data := d.data
	d.xref = map[int]xrefEntry{}
	d.cache = map[int]Object{}
	d.cacheBytes = 0
	d.resetObjStmsLocked()
	trailer := Dict{}
	var stmNums []int
	pos := 0
	for pos < len(data) {
		i := bytes.Index(data[pos:], []byte("obj"))
		if i < 0 {
			break
		}
		at := pos + i
		pos = at + 3
		if at+3 < len(data) && isRegular(data[at+3]) {
			continue // "objects", "endobj" handled below
		}
		if at >= 3 && string(data[at-3:at]) == "end" {
			continue
		}
		// walk back over "num gen "
		j := at - 1
		for j >= 0 && isWhite(data[j]) {
			j--
		}
		ge := j + 1
		for j >= 0 && data[j] >= '0' && data[j] <= '9' {
			j--
		}
		gs := j + 1
		if gs == ge || ge-gs > 5 {
			continue
		}
		for j >= 0 && isWhite(data[j]) {
			j--
		}
		ne := j + 1
		for j >= 0 && data[j] >= '0' && data[j] <= '9' {
			j--
		}
		ns := j + 1
		if ns == ne || ne-ns > 10 || (j >= 0 && isRegular(data[j])) {
			continue
		}
		num, gen := atoi(data[ns:ne]), atoi(data[gs:ge])
		if num <= 0 || len(d.xref) >= d.maxObjs {
			continue
		}
		d.xref[num] = xrefEntry{kind: 1, off: ns, gen: gen} // later wins
		// object streams: their objects are registered afterwards
		peek := data[at+3 : min(len(data), at+3+256)]
		if bytes.Contains(peek, []byte("/ObjStm")) {
			stmNums = append(stmNums, num)
		}
	}
	// trailers (last wins per key)
	pos = 0
	for pos < len(data) {
		i := bytes.Index(data[pos:], []byte("trailer"))
		if i < 0 {
			break
		}
		start := pos + i + 7
		p := newParser(data, start)
		o, err := p.object()
		if err == nil {
			if t, ok := o.(Dict); ok {
				for k, v := range t {
					trailer[k] = v
				}
			}
		}
		if p.lex.pos > start {
			pos = p.lex.pos
		} else {
			pos = start
		}
	}
	// xref streams also carry trailer keys
	if trailer["Root"] == nil {
		scanBudget := max(len(data)*4, 1<<20)
		for _, num := range sortedKeys(d.xref) {
			if scanBudget <= 0 {
				break
			}
			e := d.xref[num]
			p := newParser(data, e.off)
			p.nextTok()
			p.nextTok()
			p.nextTok()
			p.lex.skipWhite()
			if p.lex.pos+1 >= len(data) || data[p.lex.pos] != '<' || data[p.lex.pos+1] != '<' {
				scanBudget -= max(64, p.lex.pos-e.off)
				continue
			}
			o, _ := p.object()
			scanBudget -= max(64, p.lex.pos-e.off)
			if dict, ok := o.(Dict); ok {
				if dict.Name("Type") == "XRef" {
					for _, k := range []Name{"Root", "Info", "Encrypt", "ID"} {
						if v, ok := dict[k]; ok {
							trailer[k] = v
						}
					}
				}
			}
		}
	}
	d.publishTrailerLocked(trailer)
	d.pendingStms = stmNums
	if trailer["Encrypt"] != nil && d.crypt == nil {
		// object streams are encrypted: Open registers them once the
		// security handler is set up
		return nil
	}
	return d.finishRecoveryLocked()
}

// finishRecoveryLocked registers the objects of the object streams found
// by recoverLocked and locates the catalog.
func (d *Document) finishRecoveryLocked() error {
	stmNums := d.pendingStms
	d.pendingStms = nil
	stmBudget := max(len(d.data)*4, 1<<20)
	seenStm := make(map[int]bool, len(stmNums))
	for _, num := range stmNums {
		if stmBudget <= 0 {
			break
		}
		if seenStm[num] {
			continue
		}
		seenStm[num] = true
		e, exists := d.xref[num]
		if !exists || e.kind != 1 {
			continue
		}
		p := newParser(d.data, e.off)
		a, b, c := p.nextTok(), p.nextTok(), p.nextTok()
		p.lex.skipWhite()
		if a.kind != tokInt || a.i != num || b.kind != tokInt || c.kind != tokKeyword || string(c.b) != "obj" ||
			p.lex.pos+1 >= len(d.data) || d.data[p.lex.pos] != '<' || d.data[p.lex.pos+1] != '<' {
			stmBudget -= max(64, p.lex.pos-e.off)
			continue
		}
		o, _ := p.object()
		stmBudget -= max(64, p.lex.pos-e.off)
		dt, isDict := o.(Dict)
		if !isDict || dt.Name("Type") != "ObjStm" {
			continue
		}
		if t := p.peekTok(0); t.kind != tokKeyword || string(t.b) != "stream" {
			continue
		}
		st, ok := d.loadLocked(Ref{num, e.gen}).(*Stream)
		if !ok || st.Dict.Name("Type") != "ObjStm" {
			continue
		}
		os := d.objStmLocked(num)
		if os == nil {
			continue
		}
		for n := range os.offs {
			if _, exists := d.xref[n]; !exists && n > 0 && len(d.xref) < d.maxObjs {
				d.xref[n] = xrefEntry{kind: 2, off: num}
			}
		}
	}
	if d.trailer["Root"] == nil || !d.catalogOK(d.trailer["Root"]) {
		// find a catalog by its type
		scanBudget := max(len(d.data)*4, 1<<20)
		for _, num := range sortedKeys(d.xref) {
			if scanBudget <= 0 {
				break
			}
			e := d.xref[num]
			var dict Dict
			var ok bool
			if e.kind == 1 {
				// Parse dictionary candidates directly and charge actual lexed
				// bytes so unclosed strings or comments stay linear.
				p := newParser(d.data, e.off)
				a, b, c := p.nextTok(), p.nextTok(), p.nextTok()
				p.lex.skipWhite()
				if a.kind != tokInt || a.i != num || b.kind != tokInt || c.kind != tokKeyword || string(c.b) != "obj" ||
					p.lex.pos+1 >= len(d.data) || d.data[p.lex.pos] != '<' || d.data[p.lex.pos+1] != '<' {
					scanBudget -= max(64, p.lex.pos-e.off)
					continue
				}
				o, _ := p.object()
				scanBudget -= max(64, p.lex.pos-e.off)
				if dt, isDict := o.(Dict); isDict {
					if t := p.peekTok(0); t.kind != tokKeyword || string(t.b) != "stream" {
						dict, ok = dt, true
					}
				}
			} else if e.kind == 2 {
				os := d.objStmLocked(e.off)
				if os == nil {
					scanBudget -= 64
					continue
				}
				off, has := os.offs[num]
				if !has {
					scanBudget -= 64
					continue
				}
				p := newParser(os.data, off)
				p.lex.skipWhite()
				if p.lex.pos+1 >= len(os.data) || os.data[p.lex.pos] != '<' || os.data[p.lex.pos+1] != '<' {
					scanBudget -= max(64, p.lex.pos-off)
					continue
				}
				o, _ := p.object()
				scanBudget -= max(64, p.lex.pos-off)
				if dt, isDict := o.(Dict); isDict {
					dict, ok = dt, true
				}
			} else {
				scanBudget -= 64
			}
			if ok && dict.Name("Type") == "Catalog" && dict["Pages"] != nil {
				tr := make(Dict, len(d.trailer)+1)
				for k, v := range d.trailer {
					tr[k] = v
				}
				tr["Root"] = Ref{num, e.gen}
				d.publishTrailerLocked(tr)
				break
			}
		}
	}
	if d.trailer["Root"] == nil {
		return fmt.Errorf("%w: no document catalog", ErrFormat)
	}
	return nil
}

func (d *Document) catalogOK(o Object) bool {
	r, ok := o.(Ref)
	if !ok {
		return false
	}
	dict, ok := d.loadLocked(r).(Dict)
	return ok && dict["Pages"] != nil
}

func sortedKeys(m map[int]xrefEntry) []int {
	ks := make([]int, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Ints(ks)
	return ks
}

func atoi(b []byte) int {
	var v int64
	for _, c := range b {
		v = v*10 + int64(c-'0')
		if v > 1<<31 || int64(int(v)) != v {
			return -1
		}
	}
	return int(v)
}

// ---- object access ----

// Resolve follows indirect references (a bounded chain); other values
// are returned unchanged. Missing objects resolve to nil.
func (d *Document) Resolve(o Object) Object {
	for i := 0; i < maxRefChain; i++ {
		r, ok := o.(Ref)
		if !ok {
			return o
		}
		o = d.load(r)
	}
	return nil
}

// Object returns the indirect object r (nil if missing).
func (d *Document) Object(r Ref) Object { return d.Resolve(r) }

func (d *Document) load(r Ref) Object {
	d.mu.Lock()
	defer d.mu.Unlock()
	o := d.loadLocked(r)
	if o == nil && !d.recovered && d.xref[r.Num].kind != 0 {
		// the entry pointed somewhere wrong: rebuild once
		d.warn("object %v not found at its offset; rebuilding", r)
		root := d.trailer["Root"]
		enc := d.trailer["Encrypt"]
		id := d.trailer["ID"]
		info := d.trailer["Info"]
		if d.recoverLocked() == nil {
			tr := make(Dict, len(d.trailer)+4)
			for k, v := range d.trailer {
				tr[k] = v
			}
			for k, v := range map[Name]Object{"Root": root, "Encrypt": enc, "ID": id, "Info": info} {
				if v != nil && tr[k] == nil {
					tr[k] = v
				}
			}
			d.publishTrailerLocked(tr)
			o = d.loadLocked(r)
		}
	}
	return o
}

func (d *Document) loadLocked(r Ref) Object {
	if o, ok := d.cache[r.Num]; ok {
		return o
	}
	e, ok := d.xref[r.Num]
	if !ok || d.loading[r.Num] || len(d.loading) > 64 {
		return nil
	}
	d.loading[r.Num] = true
	defer delete(d.loading, r.Num)
	var o Object
	switch e.kind {
	case 1:
		o = d.parseIndirect(r.Num, e.off)
		if o == nil && d.hdrOff > 0 {
			o = d.parseIndirect(r.Num, e.off+d.hdrOff)
		}
	case 2:
		os := d.objStmLocked(e.off)
		if os != nil {
			if off, ok := os.offs[r.Num]; ok {
				p := newParser(os.data, off)
				obj, err := p.object()
				if err == nil {
					if _, kw := obj.(keyword); !kw {
						o = obj
					}
				}
			}
		}
	}
	if o != nil || e.kind == 2 {
		cost := approxObjBytes(o, maxObjCacheBytes/2)
		if cost <= maxObjCacheBytes/2 {
			if len(d.cache) > 1<<20 || d.cacheBytes+cost > maxObjCacheBytes {
				d.cache = map[int]Object{} // bounded: start over
				d.cacheBytes = 0
			}
			d.cache[r.Num] = o
			d.cacheBytes += cost
		}
	}
	return o
}

const maxObjCostNodes = 1 << 20

// approxObjBytes estimates the live heap bytes retained by a cached object.
// It walks the full parsed tree up to maxNesting+2 and stops early once the
// estimate exceeds limit; if depth or node limits are exceeded it returns
// maxObjCacheBytes conservatively so oversized objects are never cached
// uncharged.
func approxObjBytes(o Object, limit int64) int64 {
	nodes := maxObjCostNodes
	const base = 64 // d.cache map entry overhead
	if base > limit {
		return base
	}
	return base + approxObjBytesWalk(o, 0, limit-base, &nodes)
}

func approxObjBytesWalk(o Object, depth int, limit int64, nodes *int) int64 {
	if depth > maxNesting+2 || *nodes <= 0 {
		return maxObjCacheBytes
	}
	*nodes--
	switch v := o.(type) {
	case nil, bool:
		return 0
	case String:
		return 32 + int64(len(v))
	case Name:
		return 32 + int64(len(v))
	case keyword:
		return 32 + int64(len(v))
	case Array:
		n := int64(64) + 16*int64(cap(v))
		if n > limit {
			return n
		}
		for _, elem := range v {
			n += approxObjBytesWalk(elem, depth+1, limit-n, nodes)
			if n > limit {
				return n
			}
		}
		return n
	case Dict:
		n := int64(96) + 64*int64(len(v))
		if n > limit {
			return n
		}
		for k, val := range v {
			n += int64(len(k)) + approxObjBytesWalk(val, depth+1, limit-n, nodes)
			if n > limit {
				return n
			}
		}
		return n
	case *Stream:
		n := int64(128)
		if n > limit {
			return n
		}
		return n + approxObjBytesWalk(v.Dict, depth+1, limit-n, nodes)
	}
	return 16
}

// parseIndirect parses "num gen obj ... endobj" at off.
func (d *Document) parseIndirect(num, off int) Object {
	if off < 0 || off >= len(d.data) {
		return nil
	}
	p := newParser(d.data, off)
	a, b, c := p.nextTok(), p.nextTok(), p.nextTok()
	if a.kind != tokInt || a.i != num || b.kind != tokInt || c.kind != tokKeyword || string(c.b) != "obj" {
		return nil
	}
	ref := Ref{num, b.i}
	o, err := p.object()
	if err != nil && o == nil {
		return nil
	}
	if kw, ok := o.(keyword); ok {
		if kw == "endobj" {
			return nil // empty object = null
		}
		return nil
	}
	if dict, ok := o.(Dict); ok {
		t := p.peekTok(0)
		if t.kind == tokKeyword && string(t.b) == "stream" {
			p.nextTok()
			s, err := d.streamAfterDict(p, dict, ref, false)
			if err != nil {
				return nil
			}
			if d.crypt != nil {
				s.Dict = d.crypt.decryptObject(s.Dict, ref).(Dict)
			}
			return s
		}
	}
	if d.crypt != nil {
		o = d.crypt.decryptObject(o, ref)
	}
	return o
}

// streamAfterDict locates the data of a stream whose dictionary was just
// parsed by p ("stream" keyword consumed, or about to be when
// consumeKw).
func (d *Document) streamAfterDict(p *parser, dict Dict, ref Ref, consumeKw bool) (*Stream, error) {
	if consumeKw {
		t := p.nextTok()
		if t.kind != tokKeyword || string(t.b) != "stream" {
			return nil, errors.New("missing stream keyword")
		}
	}
	if len(p.peek) > 0 {
		// lookahead consumed past "stream": cannot happen for valid
		// input because peekTok is only used after numbers; be safe
		return nil, errors.New("stream lookahead")
	}
	data := d.data
	start := p.lex.pos
	if start < len(data) && data[start] == '\r' {
		start++
	}
	if start < len(data) && data[start] == '\n' {
		start++
	}
	length := -1
	switch l := dict["Length"].(type) {
	case int:
		length = l
	case Ref:
		if l.Num != ref.Num {
			if v, ok := d.loadLocked(l).(int); ok {
				length = v
			}
		}
	}
	end := -1
	if length >= 0 && start+length <= len(data) {
		e := start + length
		q := e
		for q < len(data) && isWhite(data[q]) {
			q++
		}
		if bytes.HasPrefix(data[q:], kwEndstream) {
			end = e
		}
	}
	if end < 0 {
		// wrong or missing /Length: find the next "endstream"
		es := d.nextEndstream(start)
		if es < 0 {
			end = len(data)
		} else {
			end = es
			// strip the EOL before endstream
			if end > start && data[end-1] == '\n' {
				end--
			}
			if end > start && data[end-1] == '\r' {
				end--
			}
		}
	}
	return &Stream{Dict: dict, raw: data[start:end:end], ref: ref}, nil
}

// nextEndstream returns the offset of the first "endstream" at or after
// pos (-1 if none), using a lazily built index so that many streams
// with wrong lengths cost one scan of the file.
func (d *Document) nextEndstream(pos int) int {
	if !d.esDone {
		d.esDone = true
		p := 0
		for len(d.endstream) < 1<<22 {
			i := bytes.Index(d.data[p:], kwEndstream)
			if i < 0 {
				break
			}
			d.endstream = append(d.endstream, p+i)
			p += i + len(kwEndstream)
		}
	}
	k := sort.SearchInts(d.endstream, pos)
	if k < len(d.endstream) {
		return d.endstream[k]
	}
	return -1
}

// resetObjStmsLocked drops every decoded object stream.
func (d *Document) resetObjStmsLocked() {
	d.objStms = map[int]*objStm{}
	d.objStmLRU = list.New()
	d.objStmBytes = 0
}

// decodeStructural decodes an object or xref stream under its own budget
// (at most max bytes) and the document's lifetime budget for structural
// streams (PDF-1 of security review 3: these used to be decoded with no
// budget, 256 MiB per filter stage, and retained).
func (d *Document) decodeStructural(s *Stream, max int64) ([]byte, error) {
	left := maxStructDecoded - d.structBytes
	if left <= 0 {
		return nil, errors.Join(ErrBudget, errors.New("structural streams decoded too many bytes"))
	}
	b := &Budget{MaxDecoded: min(max, left)}
	data, err := d.decode(s, b, false)
	d.structBytes += b.decoded.Load()
	if errors.Is(err, ErrBudget) {
		return nil, err
	}
	return data, err
}

// objStmLocked returns the parsed object stream num (cached in a
// byte-bounded LRU; nil when it cannot be decoded).
func (d *Document) objStmLocked(num int) *objStm {
	if os, ok := d.objStms[num]; ok {
		if os != nil && os.elem != nil {
			d.objStmLRU.MoveToFront(os.elem)
		}
		return os
	}
	if len(d.objStms) > 1<<16 {
		d.resetObjStmsLocked()
	}
	d.objStms[num] = nil // cycle guard (and the cached failure)
	e, ok := d.xref[num]
	if !ok || e.kind != 1 {
		return nil
	}
	s, ok := d.loadLocked(Ref{num, e.gen}).(*Stream)
	if !ok {
		return nil
	}
	n, _ := Int(s.Dict["N"])
	first, _ := Int(s.Dict["First"])
	if n < 0 || first < 0 || first > maxObjStmBytes || (n > 0 && n > first/3+1) {
		return nil
	}
	data, err := d.decodeStructural(s, maxObjStmBytes)
	if err != nil && len(data) == 0 {
		if errors.Is(err, ErrBudget) {
			d.warn("object stream %d: %v", num, err)
		}
		return nil
	}
	if first > len(data) {
		return nil
	}
	os := &objStm{data: data, offs: make(map[int]int, min(n, 4096))}
	lx := lexer{data: data[:first]}
	for i := 0; i < n; i++ {
		a, b := lx.next(), lx.next()
		if a.kind != tokInt || b.kind != tokInt {
			break
		}
		if b.i >= 0 && first+b.i < len(data) {
			if _, dup := os.offs[a.i]; !dup {
				os.offs[a.i] = first + b.i
			}
		}
	}
	os.mem = len(data) + len(os.offs)*24
	d.objStms[num] = os
	os.elem = d.objStmLRU.PushFront(num)
	d.objStmBytes += os.mem
	// evict the least recently used streams over the budget (not this
	// one): they are decoded again if one of their objects is needed
	// and not cached
	for d.objStmBytes > maxObjStmCacheBytes && d.objStmLRU.Len() > 1 {
		el := d.objStmLRU.Back()
		old := el.Value.(int)
		d.objStmLRU.Remove(el)
		if o := d.objStms[old]; o != nil {
			d.objStmBytes -= o.mem
		}
		delete(d.objStms, old)
	}
	return os
}

// ---- resolving helpers ----

// Dict resolves o and returns it as a dictionary (a stream's dictionary
// counts), or nil.
func (d *Document) Dict(o Object) Dict {
	switch v := d.Resolve(o).(type) {
	case Dict:
		return v
	case *Stream:
		return v.Dict
	}
	return nil
}

// Array resolves o as an array (nil otherwise).
func (d *Document) Array(o Object) Array {
	a, _ := d.Resolve(o).(Array)
	return a
}

// Stream resolves o as a stream (nil otherwise).
func (d *Document) Stream(o Object) *Stream {
	s, _ := d.Resolve(o).(*Stream)
	return s
}

// Num resolves o as a number.
func (d *Document) Num(o Object) (float64, bool) { return Num(d.Resolve(o)) }

// Int resolves o as an integer.
func (d *Document) Int(o Object) (int, bool) { return Int(d.Resolve(o)) }

// Name resolves o as a name.
func (d *Document) Name(o Object) Name {
	n, _ := d.Resolve(o).(Name)
	return n
}

// Get resolves dict[key].
func (d *Document) Get(dict Dict, key Name) Object {
	if dict == nil {
		return nil
	}
	return d.Resolve(dict[key])
}

// Rect resolves o as a rectangle [x0 y0 x1 y1] (normalized).
func (d *Document) Rect(o Object) (Rect, bool) {
	a := d.Array(o)
	if len(a) < 4 {
		return Rect{}, false
	}
	var v [4]float64
	for i := 0; i < 4; i++ {
		f, ok := d.Num(a[i])
		if !ok || f != f || f > 1e9 || f < -1e9 {
			return Rect{}, false
		}
		v[i] = f
	}
	return Rect{min(v[0], v[2]), min(v[1], v[3]), max(v[0], v[2]), max(v[1], v[3])}, true
}

// Rect is a PDF rectangle in user space (normalized: X0<=X1, Y0<=Y1).
type Rect struct{ X0, Y0, X1, Y1 float64 }

// W and H return the rectangle's size.
func (r Rect) W() float64 { return r.X1 - r.X0 }
func (r Rect) H() float64 { return r.Y1 - r.Y0 }

// Intersect returns the intersection of r and s.
func (r Rect) Intersect(s Rect) Rect {
	o := Rect{max(r.X0, s.X0), max(r.Y0, s.Y0), min(r.X1, s.X1), min(r.Y1, s.Y1)}
	if o.X1 < o.X0 {
		o.X1 = o.X0
	}
	if o.Y1 < o.Y0 {
		o.Y1 = o.Y0
	}
	return o
}
