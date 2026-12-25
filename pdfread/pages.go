package pdfread

import (
	"errors"
	"math"
)

// Page tree, page attributes, outlines, destinations, links and other
// document-level structures.

// MaxPages bounds the page tree walk.
const MaxPages = 100_000

const maxTreeDepth = 64

// maxTreeVisits bounds the page tree nodes walked: repeated references
// (a DAG) must not make the walk exponential.
const maxTreeVisits = 4 * MaxPages

// maxDupEntries bounds the dictionary entries copied for nodes reached
// again through repeated references, so a tree listing a large page
// many times cannot multiply memory.
const maxDupEntries = 1 << 20

// Catalog returns the document catalog.
func (d *Document) Catalog() Dict { return d.Dict(d.Trailer()["Root"]) }

// Info returns the document information dictionary (may be nil).
func (d *Document) Info() Dict { return d.Dict(d.Trailer()["Info"]) }

// Title returns the document title from the info dictionary.
func (d *Document) Title() string {
	if s, ok := d.Resolve(d.Info()["Title"]).(String); ok {
		return TextString(s)
	}
	return ""
}

func (d *Document) loadPages() {
	d.pagesOnce.Do(func() {
		cat := d.Catalog()
		root := cat["Pages"]
		// A node listed more than once in /Kids is walked again, so its
		// pages repeat (as in Poppler and PDFium); only a node among its
		// own ancestors (a cycle) is skipped.
		onPath := map[Ref]bool{}
		visited := map[Ref]bool{}
		visits, dupEntries := 0, 0
		full := func() bool { return len(d.pages) >= MaxPages || visits >= maxTreeVisits }
		var walk func(o Object, inh Dict, depth int, dup bool)
		walk = func(o Object, inh Dict, depth int, dup bool) {
			if depth > maxTreeDepth || full() {
				return
			}
			visits++
			r, isRef := o.(Ref)
			if isRef {
				if onPath[r] {
					return
				}
				dup = dup || visited[r]
				visited[r] = true
				onPath[r] = true
				defer delete(onPath, r)
			}
			node := d.Dict(o)
			if node == nil {
				return
			}
			if dup {
				if dupEntries += len(node) + len(inh); dupEntries > maxDupEntries {
					if dupEntries-len(node)-len(inh) <= maxDupEntries {
						d.warn("page tree: too many repeated pages")
					}
					return
				}
			}
			// inherited attributes
			ni := inh
			copied := false
			for _, k := range []Name{"Resources", "MediaBox", "CropBox", "Rotate"} {
				if v, ok := node[k]; ok {
					if !copied {
						copied = true
						cp := Dict{}
						for kk, vv := range inh {
							cp[kk] = vv
						}
						ni = cp
					}
					ni[k] = v
				}
			}
			kids := d.Array(node["Kids"])
			t := d.Name(node["Type"])
			if t == "Page" || (t != "Pages" && kids == nil) {
				pd := Dict{}
				for k, v := range ni {
					pd[k] = v
				}
				for k, v := range node {
					pd[k] = v
				}
				d.pages = append(d.pages, r)
				d.pageDicts = append(d.pageDicts, pd)
				return
			}
			for _, k := range kids {
				if full() {
					break
				}
				walk(k, ni, depth+1, dup)
			}
		}
		walk(root, nil, 0, false)
		d.pageIdx = make(map[Ref]int, len(d.pages))
		for i, r := range d.pages {
			if _, dup := d.pageIdx[r]; !dup {
				d.pageIdx[r] = i
			}
		}
		if len(d.pages) == 0 {
			d.pagesErr = errors.New("pdf: document has no pages")
		}
	})
}

// NumPages returns the number of pages.
func (d *Document) NumPages() int {
	d.loadPages()
	return len(d.pages)
}

// Page describes one page.
type Page struct {
	Index     int
	Ref       Ref
	Dict      Dict // page dictionary with inherited attributes merged in
	MediaBox  Rect
	CropBox   Rect // already intersected with MediaBox
	Rotate    int  // 0, 90, 180 or 270 (clockwise)
	Resources Dict
	UserUnit  float64
}

// Page returns page i (0-based).
func (d *Document) Page(i int) (*Page, error) {
	d.loadPages()
	if d.pagesErr != nil {
		return nil, d.pagesErr
	}
	if i < 0 || i >= len(d.pages) {
		return nil, errors.New("pdf: page index out of range")
	}
	pd := d.pageDicts[i]
	p := &Page{Index: i, Ref: d.pages[i], Dict: pd, UserUnit: 1}
	mb, ok := d.Rect(pd["MediaBox"])
	if !ok || mb.W() < 1 || mb.H() < 1 {
		mb = Rect{0, 0, 612, 792}
	}
	p.MediaBox = mb
	p.CropBox = mb
	if cb, ok := d.Rect(pd["CropBox"]); ok {
		if c := cb.Intersect(mb); c.W() >= 1 && c.H() >= 1 {
			p.CropBox = c
		}
	}
	if r, ok := d.Int(pd["Rotate"]); ok {
		r %= 360
		if r < 0 {
			r += 360
		}
		p.Rotate = r / 90 * 90
	}
	if u, ok := d.Num(pd["UserUnit"]); ok && u > 0 && u < 100 {
		p.UserUnit = u
	}
	p.Resources = d.Dict(pd["Resources"])
	return p, nil
}

// PageIndex returns the index of the page object r, or -1.
func (d *Document) PageIndex(r Ref) int {
	d.loadPages()
	if i, ok := d.pageIdx[r]; ok {
		return i
	}
	return -1
}

// contentsStateCost is charged per Flate/LZW stage of each /Contents
// array entry (the decoder allocates about 40 KiB of state).
const contentsStateCost = 32 << 10

// Contents returns the page's decoded content stream (concatenated
// array streams separated by newlines).
func (d *Document) Contents(p *Page, b *Budget) ([]byte, error) {
	c := d.Resolve(p.Dict["Contents"])
	switch v := c.(type) {
	case *Stream:
		return d.Decode(v, b)
	case Array:
		var out []byte
		var firstErr error
		for i, e := range v {
			if i > 10000 {
				break
			}
			s := d.Stream(e)
			if s == nil {
				continue
			}
			// Every entry is charged: decoder state for each Flate/LZW
			// stage, and the copy of unfiltered data (decodeChain only
			// charges filter output), so an array repeating one tiny,
			// broken or raw stream 10000 times cannot churn or
			// concatenate memory past MaxDecoded.
			fl := filterList(d, s.Dict)
			var cost int64
			for _, f := range fl {
				if f.name == "FlateDecode" || f.name == "LZWDecode" {
					cost += contentsStateCost
				}
			}
			if err := b.ChargeDecoded(cost); err != nil {
				return out, err
			}
			data, err := d.Decode(s, b)
			if err != nil {
				if errors.Is(err, ErrBudget) || errors.Is(err, ErrInterrupted) {
					return out, err
				}
				if firstErr == nil {
					firstErr = err
				}
			}
			if len(fl) == 0 {
				if err := b.ChargeDecoded(int64(len(data))); err != nil {
					return out, err
				}
			}
			out = append(out, data...)
			out = append(out, '\n')
		}
		return out, firstErr
	}
	return nil, nil
}

// ---- destinations ----

// Dest is a resolved destination: a page and an optional position in
// default user space (NaN when unspecified) and zoom.
type Dest struct {
	Page       int // -1 if unresolved
	Kind       Name
	X, Y, Zoom float64
}

func nan() float64 { return math.NaN() }

// ResolveDest resolves a destination value: an explicit array, a name or
// string (named destination), or a dictionary with /D.
func (d *Document) ResolveDest(o Object) (Dest, bool) {
	return d.resolveDest(o, 0)
}

func (d *Document) resolveDest(o Object, depth int) (Dest, bool) {
	if depth > 8 {
		return Dest{Page: -1}, false
	}
	switch v := d.Resolve(o).(type) {
	case Array:
		if len(v) == 0 {
			return Dest{Page: -1}, false
		}
		dest := Dest{Page: -1, X: nan(), Y: nan(), Zoom: nan()}
		switch p := v[0].(type) {
		case Ref:
			dest.Page = d.PageIndex(p)
		case int:
			if p >= 0 && p < d.NumPages() {
				dest.Page = p // remote-style page number
			}
		}
		if len(v) > 1 {
			dest.Kind = d.Name(v[1])
		}
		num := func(i int) float64 {
			if i < len(v) {
				if f, ok := d.Num(v[i]); ok {
					return f
				}
			}
			return nan()
		}
		switch dest.Kind {
		case "XYZ":
			dest.X, dest.Y, dest.Zoom = num(2), num(3), num(4)
		case "FitH", "FitBH":
			dest.Y = num(2)
		case "FitV", "FitBV":
			dest.X = num(2)
		case "FitR":
			dest.X, dest.Y = num(2), num(5)
		}
		return dest, dest.Page >= 0
	case Name:
		return d.resolveDest(d.namedDest(string(v)), depth+1)
	case String:
		return d.resolveDest(d.namedDest(string(v)), depth+1)
	case Dict:
		return d.resolveDest(v["D"], depth+1)
	}
	return Dest{Page: -1}, false
}

// namedDest looks a name up in the catalog's /Dests dictionary and the
// /Names /Dests name tree.
func (d *Document) namedDest(name string) Object {
	cat := d.Catalog()
	if dests := d.Dict(cat["Dests"]); dests != nil {
		if v, ok := dests[Name(name)]; ok {
			return v
		}
	}
	d.destsOnce.Do(func() {
		if names := d.Dict(cat["Names"]); names != nil {
			d.destsIdx = d.nameTreeIndex(names["Dests"])
		}
	})
	return d.destsIdx[name]
}

// Name trees are bounded in entries visited (per lookup, and per index).
const maxNameTreeEntries = 1 << 20

// nameTreeIndex reads a whole name tree into a map (the first definition
// of a key wins), bounded like NameTreeLookup. Named destinations are
// resolved through it: a lookup per outline item or link used to scan the
// tree (PDF-5 of security review 3: items x entries on the event loop).
func (d *Document) nameTreeIndex(root Object) map[string]Object {
	idx := map[string]Object{}
	seen := map[Ref]bool{}
	visited := 0
	var walk func(o Object, depth int)
	walk = func(o Object, depth int) {
		if depth > maxTreeDepth || visited >= maxNameTreeEntries {
			return
		}
		if r, ok := o.(Ref); ok {
			if seen[r] {
				return
			}
			seen[r] = true
		}
		node := d.Dict(o)
		if node == nil {
			return
		}
		names := d.Array(node["Names"])
		for i := 0; i+1 < len(names) && visited < maxNameTreeEntries; i += 2 {
			visited++
			if s, ok := d.Resolve(names[i]).(String); ok {
				if _, dup := idx[string(s)]; !dup {
					idx[string(s)] = names[i+1]
				}
			}
		}
		for i, k := range d.Array(node["Kids"]) {
			if i > 10000 || visited >= maxNameTreeEntries {
				break
			}
			visited++
			walk(k, depth+1)
		}
	}
	walk(root, 0)
	return idx
}

// NameTreeLookup finds key in a name tree (bounded depth, fan-out and
// entries visited).
func (d *Document) NameTreeLookup(root Object, key string) Object {
	seen := map[Ref]bool{}
	visited := 0
	var look func(o Object, depth int) Object
	look = func(o Object, depth int) Object {
		if depth > maxTreeDepth || visited >= maxNameTreeEntries {
			return nil
		}
		if r, ok := o.(Ref); ok {
			if seen[r] {
				return nil
			}
			seen[r] = true
		}
		node := d.Dict(o)
		if node == nil {
			return nil
		}
		if names := d.Array(node["Names"]); names != nil {
			for i := 0; i+1 < len(names) && visited < maxNameTreeEntries; i += 2 {
				visited++
				if s, ok := d.Resolve(names[i]).(String); ok && string(s) == key {
					return names[i+1]
				}
			}
		}
		kids := d.Array(node["Kids"])
		for i, k := range kids {
			if i > 10000 || visited >= maxNameTreeEntries {
				break
			}
			visited++
			kd := d.Dict(k)
			if lims := d.Array(kd["Limits"]); len(lims) >= 2 {
				lo, _ := d.Resolve(lims[0]).(String)
				hi, _ := d.Resolve(lims[1]).(String)
				if key < string(lo) || key > string(hi) {
					continue
				}
			}
			if v := look(k, depth+1); v != nil {
				return v
			}
		}
		return nil
	}
	return look(root, 0)
}

// ---- actions ----

// Action is the subset of PDF actions the viewer acts on. JavaScript,
// Launch, SubmitForm, ImportData and similar actions are deliberately
// not represented: they are never executed.
type Action struct {
	Kind  Name   // "URI", "GoTo", "Named", "GoToR" (remote: only URI-like file names)
	URI   string // URI actions (raw, to be validated by the caller)
	Dest  Dest   // GoTo
	Named Name   // Named actions: NextPage, PrevPage, FirstPage, LastPage
	File  string // GoToR file specification (informational)
}

// ResolveAction interprets an action dictionary (following /Next is not
// supported).
func (d *Document) ResolveAction(o Object) (Action, bool) {
	a := d.Dict(o)
	if a == nil {
		return Action{}, false
	}
	switch s := d.Name(a["S"]); s {
	case "URI":
		u, ok := d.Resolve(a["URI"]).(String)
		if !ok {
			return Action{}, false
		}
		uri := string(u)
		if len(uri) > 8192 {
			return Action{}, false
		}
		// a base URI from the catalog's /URI dictionary
		if base := d.Dict(d.Catalog()["URI"]); base != nil {
			if b, ok := d.Resolve(base["Base"]).(String); ok && !hasScheme(uri) {
				if len(b)+len(uri) > 8192 {
					return Action{}, false
				}
				uri = string(b) + uri
			}
		}
		return Action{Kind: "URI", URI: uri}, true
	case "GoTo":
		dest, ok := d.ResolveDest(a["D"])
		return Action{Kind: "GoTo", Dest: dest}, ok
	case "Named":
		return Action{Kind: "Named", Named: d.Name(a["N"])}, true
	case "GoToR":
		f := d.fileSpec(a["F"])
		return Action{Kind: "GoToR", File: f}, f != ""
	}
	return Action{}, false
}

func hasScheme(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ':':
			return i > 0
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return false
}

func (d *Document) fileSpec(o Object) string {
	switch v := d.Resolve(o).(type) {
	case String:
		return TextString(v)
	case Dict:
		for _, k := range []Name{"UF", "F", "Unix", "DOS"} {
			if s, ok := d.Resolve(v[k]).(String); ok {
				return TextString(s)
			}
		}
	}
	return ""
}

// ---- outlines ----

// OutlineItem is one bookmark.
type OutlineItem struct {
	Title    string
	Dest     Dest   // Page -1 when the item has no internal destination
	URI      string // URI action target, if any
	Children []*OutlineItem
	Open     bool
}

// MaxOutlineItems bounds the outline tree.
const MaxOutlineItems = 10_000

// Outline returns the document outline (bookmarks), bounded in size and
// depth, with cycles broken. It is computed once: callers share the
// result and must not modify it.
func (d *Document) Outline() []*OutlineItem {
	d.outlineOnce.Do(func() { d.outline = d.readOutline() })
	return d.outline
}

func (d *Document) readOutline() []*OutlineItem {
	root := d.Dict(d.Catalog()["Outlines"])
	if root == nil {
		return nil
	}
	seen := map[Ref]bool{}
	count := 0
	var items func(first Object, depth int) []*OutlineItem
	items = func(first Object, depth int) []*OutlineItem {
		if depth > 32 {
			return nil
		}
		var out []*OutlineItem
		o := first
		for o != nil && count < MaxOutlineItems {
			r, isRef := o.(Ref)
			if !isRef || seen[r] {
				break
			}
			seen[r] = true
			n := d.Dict(r)
			if n == nil {
				break
			}
			count++
			it := &OutlineItem{Dest: Dest{Page: -1}}
			if s, ok := d.Resolve(n["Title"]).(String); ok {
				it.Title = TextString(s)
			}
			if c, ok := d.Int(n["Count"]); ok && c > 0 {
				it.Open = true
			}
			if n["Dest"] != nil {
				if dest, ok := d.ResolveDest(n["Dest"]); ok {
					it.Dest = dest
				}
			} else if a, ok := d.ResolveAction(n["A"]); ok {
				switch a.Kind {
				case "GoTo":
					it.Dest = a.Dest
				case "URI":
					it.URI = a.URI
				}
			}
			it.Children = items(n["First"], depth+1)
			out = append(out, it)
			o = n["Next"]
		}
		return out
	}
	return items(root["First"], 0)
}

// ---- annotations ----

// Annotation is a page annotation relevant to viewing.
type Annotation struct {
	Subtype Name
	Rect    Rect
	Flags   int
	Dict    Dict
	Action  *Action // links: resolved action or destination
	Ref     Ref     // the annotation object (zero for a direct dictionary)
}

// Annotation flags.
const (
	AnnotInvisible = 1 << 0
	AnnotHidden    = 1 << 1
	AnnotPrint     = 1 << 2
	AnnotNoZoom    = 1 << 3
	AnnotNoRotate  = 1 << 4
	AnnotNoView    = 1 << 5
)

// MaxAnnotations bounds the annotations read per page.
const MaxAnnotations = 5000

// Annotations returns the page's annotations.
func (d *Document) Annotations(p *Page) []Annotation {
	arr := d.Array(p.Dict["Annots"])
	var out []Annotation
	for i, o := range arr {
		if i >= MaxAnnotations {
			break
		}
		a := d.Dict(o)
		if a == nil {
			continue
		}
		r, ok := d.Rect(a["Rect"])
		if !ok {
			continue
		}
		an := Annotation{Subtype: d.Name(a["Subtype"]), Rect: r, Dict: a}
		an.Ref, _ = o.(Ref)
		an.Flags, _ = d.Int(a["F"])
		if an.Subtype == "Link" {
			if a["Dest"] != nil {
				if dest, ok := d.ResolveDest(a["Dest"]); ok {
					an.Action = &Action{Kind: "GoTo", Dest: dest}
				}
			} else if act, ok := d.ResolveAction(a["A"]); ok {
				an.Action = &act
			}
		}
		out = append(out, an)
	}
	return out
}

// PageLabel returns the page label of page i ("" when the document has
// none), per the catalog's /PageLabels number tree.
func (d *Document) PageLabel(i int) string {
	pl := d.Dict(d.Catalog()["PageLabels"])
	if pl == nil {
		return ""
	}
	// collect (start, dict) pairs from the number tree, bounded
	type rng struct {
		start int
		d     Dict
	}
	var best *rng
	seen := map[Ref]bool{}
	var walk func(o Object, depth int)
	n := 0
	walk = func(o Object, depth int) {
		if depth > maxTreeDepth || n > 10000 {
			return
		}
		if r, ok := o.(Ref); ok {
			if seen[r] {
				return
			}
			seen[r] = true
		}
		node := d.Dict(o)
		if node == nil {
			return
		}
		nums := d.Array(node["Nums"])
		for k := 0; k+1 < len(nums) && n <= 10000; k += 2 {
			n++
			s, ok := d.Int(nums[k])
			if !ok || s > i {
				continue
			}
			if best == nil || s >= best.start {
				best = &rng{s, d.Dict(nums[k+1])}
			}
		}
		for _, kid := range d.Array(node["Kids"]) {
			if n > 10000 {
				break
			}
			n++
			walk(kid, depth+1)
		}
	}
	walk(pl, 0)
	if best == nil {
		return ""
	}
	prefix := ""
	if s, ok := d.Resolve(best.d["P"]).(String); ok {
		prefix = TextString(s)
	}
	first := 1
	if st, ok := d.Int(best.d["St"]); ok && st >= 1 {
		first = st
	}
	num := i - best.start + first
	switch d.Name(best.d["S"]) {
	case "D":
		return prefix + itoa(num)
	case "R":
		return prefix + roman(num, true)
	case "r":
		return prefix + roman(num, false)
	case "A":
		return prefix + letters(num, true)
	case "a":
		return prefix + letters(num, false)
	}
	return prefix
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var b [24]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}

func roman(n int, upper bool) string {
	if n <= 0 || n > 4999 {
		return itoa(n)
	}
	vals := []int{1000, 900, 500, 400, 100, 90, 50, 40, 10, 9, 5, 4, 1}
	syms := []string{"m", "cm", "d", "cd", "c", "xc", "l", "xl", "x", "ix", "v", "iv", "i"}
	out := ""
	for i, v := range vals {
		for n >= v {
			out += syms[i]
			n -= v
		}
	}
	if upper {
		b := []byte(out)
		for i := range b {
			b[i] -= 'a' - 'A'
		}
		return string(b)
	}
	return out
}

func letters(n int, upper bool) string {
	if n <= 0 || n > 26*100 {
		return itoa(n)
	}
	c := byte('a' + (n-1)%26)
	if upper {
		c -= 'a' - 'A'
	}
	reps := (n-1)/26 + 1
	b := make([]byte, reps)
	for i := range b {
		b[i] = c
	}
	return string(b)
}
