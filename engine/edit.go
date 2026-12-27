package engine

import (
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/internal/geom"
	"browser/layout"
	"browser/platform"
)

// isTextControl reports whether n is an editable single- or multi-line
// text field.
func isTextControl(n *dom.Node) bool {
	if n == nil {
		return false
	}
	if n.IsHTMLElement("textarea") {
		return true
	}
	if !n.IsHTMLElement("input") {
		return false
	}
	switch n.InputType() {
	case "text", "search", "url", "tel", "email", "password", "number", "":
		return true
	}
	return false
}

func (ds *docState) syncEdit(n *dom.Node) []rune {
	in := &ds.in
	v := n.EditText()
	r := []rune(v)
	if v != in.editValue {
		// changed by script: caret to end
		in.editValue = v
		in.caret, in.anchor = len(r), len(r)
	}
	if in.caret > len(r) {
		in.caret = len(r)
	}
	if in.anchor > len(r) {
		in.anchor = len(r)
	}
	if in.caret < 0 {
		in.caret = 0
	}
	if in.anchor < 0 {
		in.anchor = 0
	}
	return r
}

func (in *inputState) selection() (int, int) {
	a, b := in.anchor, in.caret
	if a > b {
		a, b = b, a
	}
	return a, b
}

// edit replaces the selection with s after a cancelable beforeinput, then
// fires input.
func (ds *docState) edit(n *dom.Node, r []rune, s string, inputType string, delStart, delEnd int) {
	in := &ds.in
	if n.IsReadOnly() || n.IsDisabled() {
		return
	}
	if !n.IsHTMLElement("textarea") {
		s = strings.Map(func(c rune) rune {
			if c == '\n' || c == '\r' {
				return -1
			}
			return c
		}, s)
	}
	ins := []rune(s)
	if ml, ok := n.GetAttribute("maxlength"); ok && (inputType == "insertText" || inputType == "insertFromPaste") && n.InputType() != "number" {
		if m := atoiSafe(ml); m >= 0 {
			room := m - (len(r) - (delEnd - delStart))
			if room < 0 {
				room = 0
			}
			if len(ins) > room {
				ins = ins[:room]
			}
		}
	}
	bi := dom.NewEvent("beforeinput", true, true)
	bi.Interface = "InputEvent"
	bi.Composed = true
	hasData := strings.HasPrefix(inputType, "insert") && inputType != "insertLineBreak"
	bi.Detail = &InputDetail{InputType: inputType, Data: string(ins), HasData: hasData, IsComposing: ds.composing()}
	// execCommand edits fire no beforeinput (Input Events)
	if in.execCmd == 0 && !ds.dispatch(n, bi) || !ds.current() {
		return
	}
	if in.editNode != n || !isTextControl(n) {
		return
	}
	r = []rune(n.EditText())
	if delEnd > len(r) {
		delEnd = len(r)
	}
	if delStart > delEnd {
		delStart = delEnd
	}
	nv := string(r[:delStart]) + string(ins) + string(r[delEnd:])
	n.SetEditText(nv)
	nv = n.EditText()
	if in.execCmd == 0 && nv != string(r) {
		ds.userEdited = true
	}
	before := string(r)
	if delStart == 0 && delEnd == len(r) {
		before = "" // the whole value replaced
	}
	ds.afTyped(n, before, nv) // password manager: what the user typed (autofill.go)
	if n == in.editNode {
		ds.tcRecord(n, r, nv, in.anchor, in.caret, inputType) // editundo.go
	}
	in.editValue = nv
	in.caret = delStart + len(ins)
	if in.caret > len([]rune(nv)) {
		in.caret = len([]rune(nv))
	}
	in.anchor = in.caret
	in.blinkStart = time.Now()
	ds.p.dirty = true
	ie := dom.NewEvent("input", true, false)
	ie.Interface = "InputEvent"
	ie.Composed = true
	ie.Detail = &InputDetail{InputType: inputType, Data: string(ins), HasData: hasData, IsComposing: ds.composing()}
	ds.dispatch(n, ie)
	if ds.current() {
		ds.afEdited(n) // password manager: provisional login (autofill.go)
		// after the input event: the page may have resized the field
		ds.revealFieldCaret(n)
	}
}

func atoiSafe(s string) int {
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 9 {
		return -1
	}
	v := 0
	for _, c := range s {
		if c < '0' || c > '9' {
			return -1
		}
		v = v*10 + int(c-'0')
	}
	return v
}

func isWordRune(c rune) bool { return unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_' }

func wordLeft(r []rune, i int) int {
	for i > 0 && !isWordRune(r[i-1]) {
		i--
	}
	for i > 0 && isWordRune(r[i-1]) {
		i--
	}
	return i
}

func wordRight(r []rune, i int) int {
	for i < len(r) && !isWordRune(r[i]) {
		i++
	}
	for i < len(r) && isWordRune(r[i]) {
		i++
	}
	return i
}

func (ds *docState) selectWord() {
	n := ds.in.editNode
	if n == nil {
		return
	}
	r := ds.syncEdit(n)
	i := ds.in.caret
	a, b := i, i
	for a > 0 && isWordRune(r[a-1]) {
		a--
	}
	for b < len(r) && isWordRune(r[b]) {
		b++
	}
	ds.in.anchor, ds.in.caret = a, b
}

func lineStart(r []rune, i int) int {
	for i > 0 && r[i-1] != '\n' {
		i--
	}
	return i
}

func lineEnd(r []rune, i int) int {
	for i < len(r) && r[i] != '\n' {
		i++
	}
	return i
}

// editKey handles a key in a focused text field; true if consumed. The
// bindings are editCommand's (editkeys.go).
func (ds *docState) editKey(n *dom.Node, k platform.KeyEvent, isChar bool) bool {
	in := &ds.in
	r := ds.syncEdit(n)
	s0, s1 := in.selection()
	mac := ds.p.macKeys()
	cmd := editCommand(k, mac)
	shift := cmd.extend
	move := func(to int) {
		if to < 0 {
			to = 0
		}
		if to > len(r) {
			to = len(r)
		}
		in.caret = to
		if !shift {
			in.anchor = to
		}
		in.blinkStart = time.Now()
		ds.undoSeal()
		ds.p.dirty = true
		ds.revealFieldCaret(n) // fieldscroll.go
	}
	multi := n.IsHTMLElement("textarea")
	password := n.IsHTMLElement("input") && n.InputType() == "password"
	op := cmd.op
	if password {
		// word boundaries of a password are not revealed: word moves and
		// deletions act on the whole line, as in Chrome
		switch op {
		case opWordLeft:
			op = opLineStart
		case opWordRight:
			op = opLineEnd
		case opDelWordBack:
			op = opDelLineStart
		case opDelWordFwd:
			op = opDelLineEnd
		}
	}
	// del deletes the selection, or [a, b) when it is empty
	del := func(a, b int, inputType string) bool {
		if s0 == s1 {
			s0, s1 = max(min(a, b), 0), min(max(a, b), len(r))
		}
		if s0 != s1 {
			ds.edit(n, r, "", inputType, s0, s1)
		}
		return true
	}
	// line edges: the logical line in a textarea, the field otherwise
	lstart := func(i int) int {
		if multi {
			return lineStart(r, i)
		}
		return 0
	}
	lend := func(i int) int {
		if multi {
			return lineEnd(r, i)
		}
		return len(r)
	}
	switch op {
	case opSelectAll:
		in.anchor, in.caret = 0, len(r)
		ds.p.dirty = true
		return true
	case opCopy, opCut:
		ds.tcClipCopy(n, op == opCut) // clipevents.go
		return true
	case opPaste:
		ds.tcPaste(n)
		return true
	case opUndo, opRedo:
		ds.tcHistory(n, op == opRedo)
		return true
	case opCharLeft:
		if s0 != s1 && !shift {
			move(s0)
		} else {
			move(in.caret - 1)
		}
		return true
	case opCharRight:
		if s0 != s1 && !shift {
			move(s1)
		} else {
			move(in.caret + 1)
		}
		return true
	case opWordLeft:
		move(wordLeft(r, in.caret))
		return true
	case opWordRight:
		move(wordRight(r, in.caret))
		return true
	case opLineStart:
		move(lstart(in.caret))
		return true
	case opLineEnd:
		move(lend(in.caret))
		return true
	case opParaStart:
		// at a paragraph start already: the previous one (Cocoa)
		i := lstart(in.caret)
		if mac && i == in.caret && i > 0 && k.Mods.Alt() {
			i = lstart(i - 1)
		}
		move(i)
		return true
	case opParaEnd:
		i := lend(in.caret)
		if mac && i == in.caret && i < len(r) && k.Mods.Alt() {
			i = lend(i + 1)
		}
		move(i)
		return true
	case opDocStart:
		move(0)
		return true
	case opDocEnd:
		move(len(r))
		return true
	case opLineUp, opLineDown:
		up := op == opLineUp
		if !multi {
			if !mac {
				return false
			}
			// single-line field on macOS: to its start or end
			if up {
				move(0)
			} else {
				move(len(r))
			}
			return true
		}
		ls := lineStart(r, in.caret)
		col := in.caret - ls
		if up {
			if ls == 0 {
				move(0)
				return true
			}
			pls := lineStart(r, ls-1)
			move(min(pls+col, ls-1))
		} else {
			le := lineEnd(r, in.caret)
			if le >= len(r) {
				move(len(r))
				return true
			}
			nle := lineEnd(r, le+1)
			move(min(le+1+col, nle))
		}
		return true
	case opDelBack:
		return del(s1-1, s1, "deleteContentBackward")
	case opDelFwd:
		return del(s1, s1+1, "deleteContentForward")
	case opDelWordBack:
		return del(wordLeft(r, s1), s1, "deleteWordBackward")
	case opDelWordFwd:
		return del(s1, wordRight(r, s1), "deleteWordForward")
	case opDelLineStart:
		a := lstart(s1)
		if a == s1 && a > 0 {
			a-- // at a line start: join with the line above
		}
		return del(a, s1, "deleteSoftLineBackward")
	case opDelLineEnd, opDelParaEnd:
		b := lend(s1)
		if b == s1 && b < len(r) {
			b++ // at a line end: join with the line below (Ctrl+K)
		}
		typ := "deleteSoftLineForward"
		if op == opDelParaEnd {
			typ = "deleteHardLineForward"
		}
		return del(s1, b, typ)
	}
	if k.Mods.Ctrl() || k.Mods.Meta() {
		return false // other shortcuts: the page's default actions
	}
	switch k.Key {
	case "Enter":
		if multi {
			ds.edit(n, r, "\n", "insertLineBreak", s0, s1)
			return true
		}
		ds.commitField(n, false)
		if ds.current() && ds.doc.Focused() == n {
			ds.implicitSubmit(n)
		}
		return true
	case "Tab", "Escape", "PageUp", "PageDown":
		return false
	}
	if isChar {
		ds.edit(n, r, k.Text, "insertText", s0, s1)
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Geometry of text fields (caret painting and click-to-caret)

type fieldGeom struct {
	content geom.Rect // document coords
	face    text.Face
	size    float64
	asc     float64
	desc    float64
	lineH   float64
	opts    text.ShapeOptions
	align   css.TextAlign
	cs      *css.ComputedStyle
	wrap    *fieldWrapMemo // last textarea wrap, shared by copies
	// sx, sy is the scroll offset of a textarea: its text starts at
	// content.Min minus it
	sx, sy float64
}

// fieldWrapMemo keeps the visual lines of the last text wrapped with a
// fieldGeom: callers ask for several caret rects per paint (selection
// ends, IME, spelling, a11y character bounds), each needing the lines.
type fieldWrapMemo struct {
	r     []rune
	lines [][2]int
}

func (ds *docState) fieldGeometry(n *dom.Node) (fieldGeom, bool) {
	var g fieldGeom
	t := ds.layoutTree()
	if t == nil {
		return g, false
	}
	bb, ok := t.BorderBox(n)
	if !ok {
		return g, false
	}
	cs := ds.res.Style(n)
	if cs == nil {
		return g, false
	}
	w := bb.W()
	g.content = bb.Inset(
		cs.BorderTopWidth+cs.PaddingTop.ResolvePx(w),
		cs.BorderRightWidth+cs.PaddingRight.ResolvePx(w),
		cs.BorderBottomWidth+cs.PaddingBottom.ResolvePx(w),
		cs.BorderLeftWidth+cs.PaddingLeft.ResolvePx(w))
	st := text.StyleNormal
	switch cs.FontStyle.Kind {
	case css.FontStyleKindItalic:
		st = text.StyleItalic
	case css.FontStyleKindOblique:
		st = text.StyleOblique
	}
	g.face = ds.fontDB().Match(cs.FontFamily, int(cs.FontWeight), st, int(cs.FontStretch))
	if g.face == nil {
		return g, false
	}
	g.size = cs.FontSize
	if g.size <= 0 {
		g.size = 13
	}
	m := text.MetricsAt(g.face, g.size)
	g.asc, g.desc = m.Ascent, m.Descent
	g.lineH = (m.Ascent + m.Descent + m.LineGap)
	if cs.LineHeight.Kind != css.LineHeightNormal {
		if v := cs.LineHeight.Px(g.size); v > 0 {
			g.lineH = v
		}
	}
	if m, ok := t.FieldMetrics(n); ok {
		// what layout paints the text with (letter-spacing, rounded font
		// metrics, scrollbar gutters, ...)
		g.face, g.size, g.opts = m.Face, m.Size, m.Opts
		g.asc, g.desc, g.lineH = m.Ascent, m.Descent, m.LineHeight
		g.content = bb.Inset(m.Top, m.Right, m.Bottom, m.Left)
	}
	if n.IsHTMLElement("textarea") {
		g.sx, g.sy = t.ScrollPosition(n)
	}
	g.align = cs.TextAlign
	g.cs = cs
	g.wrap = &fieldWrapMemo{}
	return g, true
}

func (g *fieldGeom) measure(s string) float64 {
	if s == "" {
		return 0
	}
	return text.Measure(g.face, g.size, s, g.opts)
}

func displayRunes(n *dom.Node, r []rune) []rune {
	if n.IsHTMLElement("input") && n.InputType() == "password" {
		out := make([]rune, len(r))
		for i := range out {
			out[i] = '\u25cf'
		}
		return out
	}
	return r
}

// hasRTLRunes reports whether r contains any character in or above the
// Hebrew/Arabic/bidi-control ranges that may require UAX #9 reordering.
func hasRTLRunes(r []rune) bool {
	for _, c := range r {
		if c >= 0x0590 {
			return true
		}
	}
	return false
}

// fieldBidiRun is one visual bidi run of a text-field line.
type fieldBidiRun struct {
	startByte, endByte int       // byte offsets into line string
	startRune, endRune int       // rune offsets into line slice
	rtl                bool      // odd bidi embedding level
	x0, x1             float64   // visual [x0, x1] relative to line origin
	cum                []float64 // cumulative logical glyph advance per byte in [0, endByte-startByte]
}

// fieldBidiLine lays out a single visual line of a text control using
// UAX #9 bidi runs, matching layout/paintrepl.go shapeBidiLine.
type fieldBidiLine struct {
	runs     []fieldBidiRun // visual left-to-right order
	runeByte []int          // byte offset of each rune [0..len(line)]
	startX   float64        // document x of the line's left edge
	totalW   float64
}

func buildFieldBidiLine(g *fieldGeom, line []rune) *fieldBidiLine {
	rtl := g.cs.Direction == css.DirectionRtl
	if !rtl && !hasRTLRunes(line) {
		return nil // pure LTR fast path
	}
	s := string(line)
	runeByte := make([]int, len(line)+1)
	bi := 0
	for i, c := range line {
		runeByte[i] = bi
		n := utf8.RuneLen(c)
		if n < 0 {
			n = 3 // encoded as U+FFFD
		}
		bi += n
	}
	runeByte[len(line)] = len(s)
	bl := &fieldBidiLine{runeByte: runeByte}
	if len(s) == 0 || g.face == nil {
		bl.startX = g.content.Min.X - g.sx + layout.FieldAlignOffset(g.cs, g.content.W())
		return bl
	}
	base := text.LTR
	if rtl {
		base = text.RTL
	}
	runs, _ := text.BidiParagraph(s, base)
	if len(runs) == 0 || len(runs) > 4096 {
		// Bounded fallback: single run in base direction.
		runs = []text.BidiRun{{Start: 0, End: len(s), Level: 0}}
		if rtl {
			runs[0].Level = 1
		}
	}
	byteToRune := func(b int) int {
		// Binary search runeByte for the first rune index with offset >= b.
		lo, hi := 0, len(line)
		for lo < hi {
			mid := (lo + hi) / 2
			if runeByte[mid] < b {
				lo = mid + 1
			} else {
				hi = mid
			}
		}
		return lo
	}
	order := text.ReorderRuns(runs)
	bl.runs = make([]fieldBidiRun, 0, len(order))
	x := 0.0
	for _, k := range order {
		ru := runs[k]
		if ru.Start < 0 || ru.End > len(s) || ru.End <= ru.Start {
			continue
		}
		sub := s[ru.Start:ru.End]
		opts := g.opts
		opts.RTL = ru.Level%2 == 1
		gs := text.Shape(g.face, g.size, sub, opts)
		cum := make([]float64, len(sub)+1)
		for _, gl := range gs {
			if c := gl.Cluster; c >= 0 && c < len(sub) {
				cum[c+1] += gl.Advance
			}
		}
		for i := 1; i <= len(sub); i++ {
			cum[i] += cum[i-1]
		}
		w := cum[len(sub)]
		bl.runs = append(bl.runs, fieldBidiRun{
			startByte: ru.Start,
			endByte:   ru.End,
			startRune: byteToRune(ru.Start),
			endRune:   byteToRune(ru.End),
			rtl:       opts.RTL,
			x0:        x,
			x1:        x + w,
			cum:       cum,
		})
		x += w
	}
	bl.totalW = x
	bl.startX = g.content.Min.X - g.sx + layout.FieldAlignOffset(g.cs, g.content.W()-bl.totalW)
	return bl
}

func (bl *fieldBidiLine) runeX(ru *fieldBidiRun, ri int) float64 {
	rel := bl.runeByte[ri] - ru.startByte
	if rel < 0 {
		rel = 0
	} else if rel >= len(ru.cum) {
		rel = len(ru.cum) - 1
	}
	if ru.rtl {
		return bl.startX + ru.x1 - ru.cum[rel]
	}
	return bl.startX + ru.x0 + ru.cum[rel]
}

// caretX returns the document x coordinate of logical rune index i in line.
func (bl *fieldBidiLine) caretX(i int) float64 {
	if len(bl.runs) == 0 {
		return bl.startX
	}
	if i < 0 {
		i = 0
	}
	if i >= len(bl.runeByte) {
		i = len(bl.runeByte) - 1
	}
	b := bl.runeByte[i]
	// Find the run containing byte offset b ([startByte, endByte)).
	for idx := range bl.runs {
		ru := &bl.runs[idx]
		if b >= ru.startByte && b < ru.endByte {
			return bl.runeX(ru, i)
		}
	}
	// End of line: trailing edge of the logically last run.
	var last *fieldBidiRun
	for idx := range bl.runs {
		ru := &bl.runs[idx]
		if last == nil || ru.endByte > last.endByte {
			last = ru
		}
	}
	if last == nil {
		return bl.startX
	}
	return bl.runeX(last, i)
}

// hitRune returns the logical rune index in line closest to document x.
func (bl *fieldBidiLine) hitRune(x float64) int {
	if len(bl.runs) == 0 {
		return 0
	}
	best, bestD := 0, 1e18
	for idx := range bl.runs {
		ru := &bl.runs[idx]
		for ri := ru.startRune; ri <= ru.endRune; ri++ {
			d := bl.runeX(ru, ri) - x
			if d < 0 {
				d = -d
			}
			if d < bestD {
				best, bestD = ri, d
			}
		}
	}
	return best
}

// caretRect returns the caret rectangle (document coords) for rune index i.
func (ds *docState) caretRect(n *dom.Node, g fieldGeom, r []rune, i int) geom.Rect {
	r = displayRunes(n, r)
	if i > len(r) {
		i = len(r)
	}
	if n.IsHTMLElement("textarea") {
		lines := wrapLines(&g, r)
		y := g.content.Min.Y - g.sy
		for li, ln := range lines {
			if i >= ln[0] && i <= ln[1] {
				if i == ln[1] && li+1 < len(lines) && lines[li+1][0] == i {
					y += g.lineH
					continue
				}
				var x float64
				if bl := buildFieldBidiLine(&g, r[ln[0]:ln[1]]); bl != nil {
					x = bl.caretX(i - ln[0])
				} else {
					x = g.content.Min.X - g.sx + g.measure(string(r[ln[0]:i]))
				}
				top := y + (g.lineH-(g.asc+g.desc))/2
				return geom.RectXYWH(x, top, 1, g.asc+g.desc)
			}
			y += g.lineH
		}
	}
	var x float64
	if bl := buildFieldBidiLine(&g, r); bl != nil {
		x = bl.caretX(i)
	} else {
		full := g.measure(string(r))
		x = g.content.Min.X + layout.FieldAlignOffset(g.cs, g.content.W()-full) + g.measure(string(r[:i]))
	}
	top := g.content.Min.Y + (g.content.H()-(g.asc+g.desc))/2
	return geom.RectXYWH(x, top, 1, g.asc+g.desc)
}

// maxFieldLines bounds the visual lines of a textarea's caret geometry.
const maxFieldLines = 10000

// wrapLines splits r into visual lines [start,end) (rune indexes) the way
// layout paints a textarea (layout.WrapFieldLines: newlines, line break
// opportunities, long words broken under overflow-wrap). Linear in
// len(r): the text is shaped once per paragraph.
func wrapLines(g *fieldGeom, r []rune) [][2]int {
	if m := g.wrap; m != nil && m.lines != nil && slices.Equal(m.r, r) {
		return m.lines
	}
	s := string(r)
	var shape func(string) text.Glyphs
	if g.face != nil {
		shape = func(x string) text.Glyphs { return text.Shape(g.face, g.size, x, g.opts) }
	}
	bl := layout.WrapFieldLines(s, g.content.W(), layout.FieldWrapOf(g.cs), maxFieldLines, shape)
	// byte offsets (ascending) to rune indexes; string(r) encodes every
	// rune (invalid ones as U+FFFD) as one decodable rune
	out := make([][2]int, len(bl))
	ri, bi := 0, 0
	idx := func(b int) int {
		for bi < b && bi < len(s) {
			_, sz := utf8.DecodeRuneInString(s[bi:])
			bi += sz
			ri++
		}
		return min(ri, len(r))
	}
	for k, ln := range bl {
		out[k] = [2]int{idx(ln[0]), idx(ln[1])}
	}
	if len(out) == 0 {
		out = append(out, [2]int{0, 0})
	}
	if m := g.wrap; m != nil {
		m.r, m.lines = slices.Clone(r), out
	}
	return out
}

// caretFromPoint maps the pointer position to a rune index in field n.
func (ds *docState) caretFromPoint(n *dom.Node) (int, bool) {
	g, ok := ds.fieldGeometry(n)
	if !ok {
		return 0, false
	}
	r := displayRunes(n, ds.syncEdit(n))
	x, y := ds.in.mx+ds.scrollX, ds.in.my+ds.scrollY
	lo, hi := 0, len(r)
	if n.IsHTMLElement("textarea") {
		lines := wrapLines(&g, r)
		li := 0
		if g.lineH > 0 {
			li = int((y - g.content.Min.Y + g.sy) / g.lineH)
		}
		if li < 0 {
			li = 0
		}
		if li >= len(lines) {
			li = len(lines) - 1
		}
		lo, hi = lines[li][0], lines[li][1]
		if bl := buildFieldBidiLine(&g, r[lo:hi]); bl != nil {
			return lo + bl.hitRune(x), true
		}
		x -= g.content.Min.X - g.sx
		return nearestIndex(&g, r, lo, hi, x), true
	}
	if bl := buildFieldBidiLine(&g, r); bl != nil {
		return bl.hitRune(x), true
	}
	base := ds.caretRect(n, g, ds.syncEdit(n), 0).Min.X
	return nearestIndex(&g, r, lo, hi, x-base), true
}

func nearestIndex(g *fieldGeom, r []rune, lo, hi int, x float64) int {
	hi = min(hi, len(r))
	if lo < 0 || lo >= hi {
		return max(0, min(lo, hi))
	}
	// one shaping of the line; the advance before each rune is a prefix
	// sum of its glyph advances (linear, not a measure per index)
	s := string(r[lo:hi])
	cum := make([]float64, len(s)+1)
	if g.face != nil {
		for _, gl := range text.Shape(g.face, g.size, s, g.opts) {
			if c := gl.Cluster; c >= 0 && c < len(s) {
				cum[c+1] += gl.Advance
			}
		}
	}
	for i := 1; i <= len(s); i++ {
		cum[i] += cum[i-1]
	}
	best, bestD := lo, 1e18
	bi := 0
	for i := lo; i <= hi; i++ {
		d := cum[bi] - x
		if d < 0 {
			d = -d
		}
		if d < bestD {
			best, bestD = i, d
		}
		if i < hi {
			n := utf8.RuneLen(r[i])
			if n < 0 {
				n = 3 // encoded as U+FFFD
			}
			bi = min(bi+n, len(s))
		}
	}
	return best
}

// ---------------------------------------------------------------------------
// Selection API bridge (webapi.TextSelectionHost): while a text control is
// being edited its selection is the engine's caret/anchor; script reads it
// through selectionStart/End and sets it with setSelectionRange/select().

// selection16 returns the selection as UTF-16 offsets and a direction.
func (in *inputState) selection16(r []rune) (start, end int, dir string) {
	a, b := in.selection()
	dir = "none"
	switch {
	case in.anchor < in.caret:
		dir = "forward"
	case in.anchor > in.caret:
		dir = "backward"
	}
	return runeToUTF16(r, a), runeToUTF16(r, b), dir
}

// editDoc returns the document state of this page owning n's document
// (scripts may reach a same-origin frame's controls).
func (h *host) editDoc(n *dom.Node) *docState {
	if n == nil || h.ds == nil {
		return nil
	}
	if n.OwnerDocument == h.ds.doc {
		return h.ds
	}
	for _, d := range h.ds.p.allDocs() {
		if d.doc == n.OwnerDocument {
			return d
		}
	}
	return nil
}

func (h *host) TextControlSelection(n *dom.Node) (int, int, string, bool) {
	ds := h.editDoc(n)
	if ds == nil || ds.unloaded || n != ds.in.editNode || ds.doc.Focused() != n {
		return 0, 0, "", false
	}
	r := ds.syncEdit(n)
	a, b, dir := ds.in.selection16(r)
	return a, b, dir, true
}

func (h *host) SetTextControlSelection(n *dom.Node, start, end int, dir string) {
	ds := h.editDoc(n)
	if ds == nil || ds.unloaded || n != ds.in.editNode || ds.doc.Focused() != n {
		return
	}
	r := ds.syncEdit(n)
	a, b := utf16ToRune(r, start), utf16ToRune(r, end)
	if b < a {
		a = b
	}
	if dir == "backward" {
		ds.in.anchor, ds.in.caret = b, a
	} else {
		ds.in.anchor, ds.in.caret = a, b
	}
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
}

// selectionStore is implemented by the webapi window.
type selectionStore interface {
	StoreTextControlSelection(n *dom.Node, start, end int, dir string)
}

// storeEditSelection hands the caret of the edited control to the script
// window before the engine stops editing it (blur), so selectionStart
// keeps reporting it.
func (ds *docState) storeEditSelection() {
	n := ds.in.editNode
	if n == nil || !isTextControl(n) {
		return
	}
	st, ok := ds.win.(selectionStore)
	if !ok {
		return
	}
	r := ds.syncEdit(n)
	a, b, dir := ds.in.selection16(r)
	st.StoreTextControlSelection(n, a, b, dir)
}
