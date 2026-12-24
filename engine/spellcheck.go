package engine

import (
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"browser/dom"
	"browser/gfx"
	"browser/layout"
)

// Spell checking of editable fields (Config.Spell).
//
// The focused text field (textarea, input type text/search) or
// contenteditable host is checked off the event loop as the user types:
// each rendering step compares the field's text with what was checked
// last, and the changed paragraphs are sent to Config.Spell on a worker
// goroutine; results come back as a task. Markers are painted as red
// wavy underlines over the field (paintSpelling, an editing overlay like
// the caret), stay on fields that lost focus while their text is
// unchanged, and the word being typed is not marked until the caret
// leaves it (as in Chromium). The spellcheck attribute (inherited,
// "false" turns checking off) and lang (the nearest ancestor's, which
// picks the dictionary) are honoured.

// SpellChecker checks text. Implementations must be goroutine-safe.
type SpellChecker interface {
	// Misspelled returns the byte ranges of the misspelled words of
	// text in language lang (BCP 47; "" = the default languages).
	Misspelled(text, lang string) [][2]int
	// Suggest returns up to max corrections of word.
	Suggest(word, lang string, max int) []string
	// Generation changes whenever results may change (dictionaries
	// loaded, words added, checking turned off).
	Generation() uint64
}

// SpellFieldNoter is an optional interface of a SpellChecker:
// SpellFieldFocused is called on the page's event loop (it must not
// block) when a field that is spell-checked (spellTextControl, or a
// contenteditable host with spellcheck on) gains focus, so that missing
// dictionaries are fetched only once someone is about to type.
type SpellFieldNoter interface {
	SpellFieldFocused()
}

const (
	maxSpellFields   = 16
	maxSpellText     = 1 << 20 // bytes of a field checked
	maxSpellNodes    = 20000   // text nodes of a contenteditable host
	spellPendingWait = 5 * time.Second
)

// spellSeg maps part of a contenteditable host's text to a text node.
type spellSeg struct {
	node  *dom.Node
	start int    // byte offset in the host text
	data  string // node data at extraction
}

type spellField struct {
	node   *dom.Node
	ce     bool
	text   string // text of the last completed check
	lang   string
	gen    uint64
	ranges [][2]int // misspelled byte ranges in text
	segs   []spellSeg

	// in flight
	pending      bool
	pendingSince time.Time
	want         string // latest text seen (rechecked when the check returns)
	wantLang     string
	wantSegs     []spellSeg
	ceVer        uint64 // document version of wantSegs

	// the word being typed: hidden while the caret stays at its end
	typedText string
	typedAt   int
	lastUse   time.Time
}

type spellState struct {
	fields map[*dom.Node]*spellField
	gen    uint64    // checker generation seen last
	noted  *dom.Node // the checked field SpellFieldFocused was called for last
}

// spellEnabledFor reports whether n's text is spell-checked: the
// spellcheck attribute of the nearest inclusive ancestor that has one,
// default true.
func spellAttrOn(n *dom.Node) bool {
	for x, i := n, 0; x != nil && i < 4096; x, i = x.Parent, i+1 {
		if x.Type != dom.ElementNode {
			continue
		}
		if v, ok := x.GetAttribute("spellcheck"); ok {
			v = strings.ToLower(strings.TrimSpace(v))
			if v == "" || v == "true" {
				return true
			}
			if v == "false" {
				return false
			}
		}
	}
	return true
}

// spellTextControl reports whether text control n is checked (Chromium
// checks textareas and text/search inputs).
func spellTextControl(n *dom.Node) bool {
	if n.IsReadOnly() || n.IsDisabled() {
		return false
	}
	if !n.IsHTMLElement("textarea") {
		switch n.InputType() {
		case "text", "search", "":
		default:
			return false
		}
	}
	return spellAttrOn(n)
}

func (ds *docState) spellChecker() SpellChecker {
	if ds.p == nil {
		return nil
	}
	return ds.p.cfg.Spell
}

// spellTick runs in the rendering step: it notices text changes of the
// focused field and starts checks.
func (ds *docState) spellTick() {
	sc := ds.spellChecker()
	if sc == nil || ds.unloaded {
		return
	}
	st := &ds.spell
	gen := sc.Generation()
	genChanged := gen != st.gen
	st.gen = gen
	// forget removed fields
	for n, f := range st.fields {
		if !n.IsConnected() || n.OwnerDocument != ds.doc {
			delete(st.fields, n)
			continue
		}
		if genChanged && !f.pending {
			// dictionaries or user words changed: recheck everything
			f.gen = ^uint64(0)
			if !f.ce {
				ds.spellStart(sc, f, n.Value(), f.lang, nil)
			} else if text, segs, ok := ds.spellCEText(n); ok {
				ds.spellStart(sc, f, text, f.lang, segs)
			}
		}
	}
	foc := ds.doc.Focused()
	if foc == nil {
		st.noted = nil
		return
	}
	in := &ds.in
	switch {
	case foc == in.editNode && isTextControl(foc):
		if !spellTextControl(foc) {
			delete(st.fields, foc)
			st.noted = nil
			return
		}
		ds.spellNoteFocus(sc, foc)
		f := ds.spellFieldFor(foc, false)
		text := foc.Value()
		if text != f.want || f.gen != gen && !f.pending {
			ds.spellNoteTyping(f, text, runeToByte(text, in.caret), in.caret == in.anchor)
			ds.spellStart(sc, f, text, spellLangTag(foc.Lang()), nil)
		}
	case in.ceHost != nil && foc == in.ceHost:
		host := in.ceHost
		if !spellAttrOn(host) {
			delete(st.fields, host)
			st.noted = nil
			return
		}
		ds.spellNoteFocus(sc, host)
		f := ds.spellFieldFor(host, true)
		if f.ceVer == ds.doc.Version && f.gen == gen {
			return
		}
		text, segs, ok := ds.spellCEText(host)
		f.ceVer = ds.doc.Version
		if !ok {
			return
		}
		if text != f.want || f.gen != gen && !f.pending {
			if pos, ok := ds.spellCECaret(segs); ok {
				ds.spellNoteTyping(f, text, pos, ds.doc.Selection().IsCollapsed())
			}
			ds.spellStart(sc, f, text, spellLangTag(host.Lang()), segs)
		}
	default:
		st.noted = nil
	}
}

// spellNoteFocus tells a SpellFieldNoter that checked field n has focus
// (once per focus).
func (ds *docState) spellNoteFocus(sc SpellChecker, n *dom.Node) {
	if ds.spell.noted == n {
		return
	}
	ds.spell.noted = n
	if fn, ok := sc.(SpellFieldNoter); ok {
		fn.SpellFieldFocused()
	}
}

// maxSpellLang bounds the language tag handed to the SpellChecker
// (BCP 47 well-formed tags in practice fit in 35 characters, RFC 5646
// section 4.4.1).
const maxSpellLang = 35

// spellLangTag returns the page's lang value if it can be a language tag
// (at most maxSpellLang bytes of [A-Za-z0-9-_]) and "" (the default
// dictionaries) otherwise. lang is page-controlled and unbounded; the
// checker normalizes further (spell.NormalizeLang).
func spellLangTag(lang string) string {
	if len(lang) > maxSpellLang {
		return ""
	}
	for i := 0; i < len(lang); i++ {
		c := lang[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	return lang
}

func (ds *docState) spellFieldFor(n *dom.Node, ce bool) *spellField {
	st := &ds.spell
	if st.fields == nil {
		st.fields = map[*dom.Node]*spellField{}
	}
	f := st.fields[n]
	if f == nil {
		if len(st.fields) >= maxSpellFields {
			// drop the least recently used field
			var old *dom.Node
			var t time.Time
			for k, v := range st.fields {
				if old == nil || v.lastUse.Before(t) {
					old, t = k, v.lastUse
				}
			}
			delete(st.fields, old)
		}
		f = &spellField{node: n, ce: ce, gen: ^uint64(0), want: "\x00"}
		st.fields[n] = f
	}
	f.lastUse = time.Now()
	return f
}

// spellNoteTyping remembers the word the caret sits at the end of after
// an edit: it stays unmarked until the caret leaves it.
func (ds *docState) spellNoteTyping(f *spellField, text string, caret int, collapsed bool) {
	f.typedText, f.typedAt = "", -1
	if !collapsed || caret <= 0 || caret > len(text) || f.want == "\x00" || len(text) <= len(f.want) {
		return // first sight of the field, or a deletion: show every marker
	}
	r, _ := utf8.DecodeLastRuneInString(text[:caret])
	if isWordRune(r) || r == '\'' || r == '’' {
		f.typedText, f.typedAt = text, caret
	}
}

// spellStart checks text, incrementally against the last result: the
// markers outside the changed paragraphs are kept (shifted) and shown
// right away, and only the changed paragraphs are checked.
func (ds *docState) spellStart(sc SpellChecker, f *spellField, text, lang string, segs []spellSeg) {
	f.want, f.wantLang, f.wantSegs = text, lang, segs
	if f.pending && time.Since(f.pendingSince) < spellPendingWait {
		return // rechecked when the running check returns
	}
	if len(text) > maxSpellText {
		text = strings.ToValidUTF8(text[:maxSpellText], "")
	}
	gen := sc.Generation()
	old := f.text
	full := f.gen != gen || f.lang != lang
	if !full && text == old {
		f.segs = segs
		return
	}
	a, b := 0, len(text)
	var ranges [][2]int
	if !full {
		ob := len(old)
		for a < len(text) && a < len(old) && text[a] == old[a] {
			a++
		}
		for b > a && ob > a && text[b-1] == old[ob-1] {
			b--
			ob--
		}
		a = paragraphStart(text, a)
		b = paragraphEnd(text, b)
		ob = len(old) - (len(text) - b)
		delta := len(text) - len(old)
		for _, r := range f.ranges {
			switch {
			case r[1] <= a:
				ranges = append(ranges, r)
			case r[0] >= ob:
				ranges = append(ranges, [2]int{r[0] + delta, r[1] + delta})
			}
		}
	} else if text == old {
		ranges = f.ranges // keep showing until the new results arrive
	}
	f.text, f.lang, f.segs, f.ranges = text, lang, segs, ranges
	sub := text[a:b]
	f.pending, f.pendingSince = true, time.Now()
	go func() {
		rs := sc.Misspelled(sub, lang)
		ds.post("spellcheck", func() {
			f.pending = false
			if f.text != text || f.lang != lang {
				f.gen = ^uint64(0) // superseded: check everything again
			} else {
				out := make([][2]int, 0, len(f.ranges)+len(rs))
				k := 0
				for k < len(f.ranges) && f.ranges[k][1] <= a {
					out = append(out, f.ranges[k])
					k++
				}
				if full {
					k = len(f.ranges) // replaced by the new results
				}
				for _, r := range rs {
					if r[0] >= 0 && r[1] <= len(sub) && r[0] < r[1] {
						out = append(out, [2]int{r[0] + a, r[1] + a})
					}
				}
				for ; k < len(f.ranges); k++ {
					if f.ranges[k][0] >= b {
						out = append(out, f.ranges[k])
					}
				}
				if len(out) > 4096 {
					out = out[:4096]
				}
				f.ranges, f.gen = out, gen
				ds.p.dirty = true
			}
			if f.want != f.text || f.wantLang != f.lang || f.gen != sc.Generation() {
				ds.spellStart(sc, f, f.want, f.wantLang, f.wantSegs)
			}
		})
	}()
}

func paragraphStart(s string, i int) int {
	if i > len(s) {
		i = len(s)
	}
	j := strings.LastIndexByte(s[:i], '\n')
	if j < 0 || i-j > 4096 {
		// long paragraph: back to a space
		k := max(0, i-64)
		if sp := strings.LastIndexAny(s[k:i], " \t"); sp >= 0 && j < k+sp {
			return k + sp
		}
		if j < 0 {
			return 0
		}
	}
	return j + 1
}

func paragraphEnd(s string, i int) int {
	if i >= len(s) {
		return len(s)
	}
	j := strings.IndexByte(s[i:], '\n')
	if j < 0 || j > 4096 {
		end := min(len(s), i+64)
		if sp := strings.IndexAny(s[i:end], " \t"); sp >= 0 && (j < 0 || sp < j) {
			return i + sp
		}
		if j < 0 {
			return len(s)
		}
	}
	return i + j
}

func runeToByte(s string, ri int) int {
	if ri <= 0 {
		return 0
	}
	n := 0
	for i := range s {
		if n == ri {
			return i
		}
		n++
	}
	return len(s)
}

func byteToRune(s string, bi int) int {
	if bi > len(s) {
		bi = len(s)
	}
	return utf8.RuneCountInString(s[:bi])
}

// spellCEText returns the text of a contenteditable host: its text nodes
// in order, "\n" at blocks and line breaks; elements with
// spellcheck=false and non-editable or invisible content are left out.
func (ds *docState) spellCEText(host *dom.Node) (string, []spellSeg, bool) {
	var b strings.Builder
	var segs []spellSeg
	nl := func() {
		if b.Len() > 0 && !strings.HasSuffix(b.String(), "\n") {
			b.WriteByte('\n')
		}
	}
	nodes := 0
	var walk func(n *dom.Node, depth int) bool
	walk = func(n *dom.Node, depth int) bool {
		if depth > 256 || nodes > maxSpellNodes || b.Len() > maxSpellText {
			return false
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			nodes++
			switch c.Type {
			case dom.TextNode:
				if c.Data != "" {
					segs = append(segs, spellSeg{node: c, start: b.Len(), data: c.Data})
					b.WriteString(c.Data)
				}
			case dom.ElementNode:
				if c.LocalName == "br" {
					b.WriteByte('\n')
					continue
				}
				if ceAtomic(c) || ceInvisibleElement(c) {
					b.WriteByte(' ')
					continue
				}
				if v, ok := c.GetAttribute("spellcheck"); ok && strings.EqualFold(strings.TrimSpace(v), "false") {
					b.WriteByte(' ')
					continue
				}
				block := ds.ceIsBlock(c)
				if block {
					nl()
				}
				if !walk(c, depth+1) {
					return false
				}
				if block {
					nl()
				}
			}
		}
		return true
	}
	if !walk(host, 0) {
		return "", nil, false
	}
	return b.String(), segs, true
}

// spellCECaret maps the collapsed selection to a byte offset of the host
// text.
func (ds *docState) spellCECaret(segs []spellSeg) (int, bool) {
	r := ds.doc.Selection().Range()
	if r == nil {
		return 0, false
	}
	n, off := r.StartContainer(), r.StartOffset()
	for _, s := range segs {
		if s.node == n {
			return s.start + utf16ToByte(s.data, off), true
		}
	}
	return 0, false
}

func utf16ToByte(s string, off int) int {
	n := 0
	for i, r := range s {
		if n >= off {
			return i
		}
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return len(s)
}

func byteToUTF16(s string, bi int) int {
	if bi > len(s) {
		bi = len(s)
	}
	n := 0
	for _, r := range s[:bi] {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// spellMarkersActive reports whether some field shows markers (an
// editing overlay: frames repaint it).
func (ds *docState) spellMarkersActive() bool {
	for _, f := range ds.spell.fields {
		if len(f.ranges) > 0 {
			return true
		}
	}
	return false
}

// spellVisible returns the ranges of f to paint now.
func (ds *docState) spellVisible(f *spellField, focused bool, caret int) [][2]int {
	out := f.ranges
	if focused && f.typedText == f.text && f.typedAt == caret {
		out = nil
		for _, r := range f.ranges {
			if r[1] != caret {
				out = append(out, r)
			}
		}
	}
	return out
}

var spellColor = gfx.SolidRGBA(255, 0, 0, 255)

// paintSquiggle draws Chromium's spelling marker: a red wave under
// [x0, x1] at y (document coordinates, CSS px).
func paintSquiggle(c *gfx.Canvas, x0, x1, y float64) {
	if x1-x0 < 1 || x1-x0 > 1e5 || math.IsNaN(x0+x1+y) {
		return
	}
	const period, amp = 4.0, 2.0 // amp: control-point offset (peaks at amp/2)
	p := gfx.NewPath()
	p.MoveTo(x0, y)
	up := true
	for x := x0; x < x1; x += period / 2 {
		nx := math.Min(x+period/2, x1)
		cy := y - amp
		if !up {
			cy = y + amp
		}
		p.QuadTo((x+nx)/2, cy, nx, y)
		up = !up
	}
	c.Stroke(p, gfx.StrokeStyle{Width: 1, Cap: gfx.ButtCap, Join: gfx.RoundJoin}, spellColor)
}

// paintSpelling paints the markers of every checked field.
func (ds *docState) paintSpelling(c *gfx.Canvas) {
	if len(ds.spell.fields) == 0 {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	foc := ds.doc.Focused()
	for n, f := range ds.spell.fields {
		if len(f.ranges) == 0 || !n.IsConnected() || n.OwnerDocument != ds.doc {
			continue
		}
		if f.ce {
			ds.paintSpellingCE(c, t, f, n == foc)
		} else {
			ds.paintSpellingField(c, f, n == foc)
		}
	}
}

func (ds *docState) paintSpellingField(c *gfx.Canvas, f *spellField, focused bool) {
	n := f.node
	text := n.Value()
	if text != f.text && !(len(text) > maxSpellText && strings.HasPrefix(text, f.text)) {
		return // stale: a check is coming
	}
	g, ok := ds.fieldGeometry(n)
	if !ok {
		return
	}
	caret := -1
	if focused && n == ds.in.editNode {
		caret = runeToByte(text, ds.in.caret)
	}
	r := []rune(text)
	c.Save()
	c.ClipRect(g.content.Inset(-1, -1, -3, -1))
	for _, rg := range ds.spellVisible(f, focused, caret) {
		a, b := byteToRune(text, rg[0]), byteToRune(text, rg[1])
		ra := ds.caretRect(n, g, r, a)
		rb := ds.caretRect(n, g, r, b)
		y := ra.Min.Y + g.asc + math.Max(1.5, g.desc*0.45)
		if math.Abs(ra.Min.Y-rb.Min.Y) < 0.5 {
			x0, x1 := math.Min(ra.Min.X, rb.Min.X), math.Max(ra.Min.X, rb.Min.X)
			paintSquiggle(c, x0, x1, y)
		} else {
			// wrapped word: to the end of the first line, then from the start of the next
			paintSquiggle(c, ra.Min.X, g.content.Max.X, y)
			paintSquiggle(c, g.content.Min.X, rb.Min.X, rb.Min.Y+g.asc+math.Max(1.5, g.desc*0.45))
		}
	}
	c.Restore()
}

func (ds *docState) paintSpellingCE(c *gfx.Canvas, t *layout.Tree, f *spellField, focused bool) {
	// stale segments: the text changed since the check
	for _, s := range f.segs {
		if !s.node.IsConnected() || s.node.Data != s.data {
			return
		}
	}
	caret := -1
	if focused {
		if p, ok := ds.spellCECaret(f.segs); ok && ds.doc.Selection().IsCollapsed() {
			caret = p
		}
	}
	for _, rg := range ds.spellVisible(f, focused, caret) {
		for _, s := range f.segs {
			end := s.start + len(s.data)
			if end <= rg[0] || s.start >= rg[1] {
				continue
			}
			a := max(rg[0], s.start) - s.start
			b := min(rg[1], end) - s.start
			ra := t.CaretRect(s.node, byteToUTF16(s.data, a))
			rb := t.CaretRect(s.node, byteToUTF16(s.data, b))
			if ra.H() <= 0 || rb.H() <= 0 || math.Abs(ra.Min.Y-rb.Min.Y) > 0.5 {
				continue
			}
			y := ra.Max.Y - 1.5
			paintSquiggle(c, math.Min(ra.Min.X, rb.Min.X), math.Max(ra.Min.X, rb.Min.X), y)
		}
	}
}

// misspelledAt returns the misspelled word range containing byte offset
// pos of the field's checked text.
func (f *spellField) misspelledAt(pos int) ([2]int, bool) {
	for _, r := range f.ranges {
		if pos >= r[0] && pos <= r[1] {
			return r, true
		}
	}
	return [2]int{}, false
}

// RecheckSpelling makes every page field check again (the user added a
// word or changed languages). Goroutine-safe.
func (p *Page) RecheckSpelling() {
	p.post("rendering", func() {
		for _, ds := range p.allDocs() {
			ds.spell.gen = ^uint64(0) - 1
		}
		p.dirty = true
	})
}
