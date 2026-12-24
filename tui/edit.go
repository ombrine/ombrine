package tui

import (
	"context"
	"strings"
	"time"
	"unicode"

	"browser/dom"
	"browser/engine"
	"browser/internal/i18n"
	"browser/textgrid"
	"browser/tui/vt"
)

var timeZero time.Time

// maxEditLen bounds edited text (runes).
const maxEditLen = 1 << 20

// lineEditor is a one-line text editor (prompts, text fields).
type lineEditor struct {
	buf []rune
	pos int
}

func newLineEditor(s string) lineEditor {
	r := []rune(s)
	if len(r) > maxEditLen {
		r = r[:maxEditLen]
	}
	return lineEditor{buf: r, pos: len(r)}
}

func (e *lineEditor) String() string { return string(e.buf) }

func (e *lineEditor) insert(s string) {
	r := []rune(s)
	if len(e.buf)+len(r) > maxEditLen {
		r = r[:max(0, maxEditLen-len(e.buf))]
	}
	e.buf = append(e.buf[:e.pos], append(r, e.buf[e.pos:]...)...)
	e.pos += len(r)
}

// key applies an editing key; it reports whether the key was used.
func (e *lineEditor) key(ev vt.Event) bool {
	if ev.Kind == vt.EvPaste {
		e.insert(cleanLine(ev.Text))
		return true
	}
	if ev.Kind != vt.EvKey {
		return false
	}
	if ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0 {
		switch ev.Rune {
		case 'a':
			e.pos = 0
		case 'e':
			e.pos = len(e.buf)
		case 'b':
			e.pos = max(0, e.pos-1)
		case 'f':
			e.pos = min(len(e.buf), e.pos+1)
		case 'd':
			if e.pos < len(e.buf) {
				e.buf = append(e.buf[:e.pos], e.buf[e.pos+1:]...)
			}
		case 'u':
			e.buf = append([]rune{}, e.buf[e.pos:]...)
			e.pos = 0
		case 'k':
			e.buf = e.buf[:e.pos]
		case 'w':
			i := e.pos
			for i > 0 && e.buf[i-1] == ' ' {
				i--
			}
			for i > 0 && e.buf[i-1] != ' ' {
				i--
			}
			e.buf = append(e.buf[:i], e.buf[e.pos:]...)
			e.pos = i
		default:
			return false
		}
		return true
	}
	switch ev.Key {
	case vt.KeyRune:
		if ev.Mod&vt.ModAlt != 0 || !unicode.IsPrint(ev.Rune) && ev.Rune != ' ' {
			return false
		}
		e.insert(string(ev.Rune))
	case vt.KeyBackspace:
		if e.pos > 0 {
			e.buf = append(e.buf[:e.pos-1], e.buf[e.pos:]...)
			e.pos--
		}
	case vt.KeyDelete:
		if e.pos < len(e.buf) {
			e.buf = append(e.buf[:e.pos], e.buf[e.pos+1:]...)
		}
	case vt.KeyLeft:
		e.pos = max(0, e.pos-1)
	case vt.KeyRight:
		e.pos = min(len(e.buf), e.pos+1)
	case vt.KeyHome:
		e.pos = 0
	case vt.KeyEnd:
		e.pos = len(e.buf)
	default:
		return false
	}
	return true
}

// cleanLine makes pasted text one line: control characters (newlines,
// tabs, escapes) become spaces.
func cleanLine(s string) string {
	if len(s) > maxEditLen {
		s = s[:maxEditLen]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return ' '
		}
		return r
	}, s)
}

// view returns the part of the text to show in w cells with the cursor
// visible, and the cursor's cell offset in it.
func (e *lineEditor) view(w int, mask bool) (string, int) {
	if w <= 0 {
		return "", 0
	}
	buf := e.buf
	rw := func(r rune) int {
		if mask {
			return 1
		}
		return max(1, vt.RuneWidth(r))
	}
	// start so that the cursor fits (walking back from the cursor: linear
	// in what is shown, whatever the length of the text)
	pos := min(max(e.pos, 0), len(buf))
	start, cw := pos, 0
	for start > 0 && cw+rw(buf[start-1]) <= w-1 {
		start--
		cw += rw(buf[start])
	}
	end, n := start, 0
	for end < len(buf) && n+rw(buf[end]) <= w {
		n += rw(buf[end])
		end++
	}
	if mask {
		return strings.Repeat("*", end-start), cw
	}
	return string(buf[start:end]), cw
}

// prompt is a question in the status line.
type prompt struct {
	label  string
	ed     lineEditor
	done   func(string)
	cancel func()
}

func (a *app) openPrompt(label, init string, done func(string)) {
	a.prompt = &prompt{label: label, ed: newLineEditor(init), done: done}
	a.mode = modePrompt
}

func (a *app) promptEvent(ev vt.Event) {
	p := a.prompt
	if p == nil {
		a.mode = modeNormal
		return
	}
	if ev.Kind == vt.EvKey {
		switch {
		case ev.Key == vt.KeyEnter:
			a.mode, a.prompt = modeNormal, nil
			p.done(strings.TrimSpace(p.ed.String()))
			return
		case ev.Key == vt.KeyEscape, ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0 && (ev.Rune == 'c' || ev.Rune == 'g'):
			a.mode, a.prompt = modeNormal, nil
			if p.cancel != nil {
				p.cancel()
			}
			return
		}
	}
	p.ed.key(ev)
}

// valueSetter sends text field values to the page, one at a time, the
// latest winning (each keystroke updates the page so its scripts see
// input events, e.g. search suggestions).
type valueSetter struct {
	busy    bool
	pending bool
	node    *dom.Node
	value   string
	then    func()
}

func (a *app) setValue(n *dom.Node, v string, then func()) {
	s := &a.setter
	s.node, s.value, s.pending = n, v, true
	if then != nil {
		s.then = then
	}
	a.flushValue()
}

func (a *app) flushValue() {
	s := &a.setter
	if s.busy || !s.pending {
		return
	}
	s.busy, s.pending = true, false
	n, v, then := s.node, s.value, s.then
	s.then = nil
	p, t := a.page, a.tabState
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		p.Do(ctx, func(d *engine.Doc) { d.TextSetValue(n, v) })
		cancel()
		a.post(func() {
			a.onTab(t, func() {
				s.busy = false
				if then != nil && !s.pending {
					then()
				} else if then != nil {
					s.then = chain(s.then, then)
				}
				a.flushValue()
			})
		})
	}()
}

// chain returns a function that runs f, then g (either may be nil).
func chain(f, g func()) func() {
	switch {
	case f == nil:
		return g
	case g == nil:
		return f
	}
	return func() { f(); g() }
}

// fieldEdit is inline editing of a single-line text field.
type fieldEdit struct {
	idx  int
	node *dom.Node
	ed   lineEditor
	orig string
	mask bool
	max  int
}

func (a *app) startEdit(i int, typed string) {
	e := a.elem(i)
	if e == nil || e.Disabled || e.ReadOnly {
		return
	}
	a.reveal(i)
	fe := &fieldEdit{idx: i, node: e.Node, ed: newLineEditor(e.Value), orig: e.Value, mask: e.Type == "password", max: e.MaxLength}
	a.edit = fe
	a.mode = modeEdit
	a.status, a.statusErr = "", false
	n := e.Node
	a.do(func(d *engine.Doc) { d.TextFocus(n) })
	if typed != "" {
		fe.ed.insert(typed)
		a.editChanged()
	}
}

func (a *app) editChanged() {
	fe := a.edit
	if fe == nil {
		return
	}
	if fe.max >= 0 && len(fe.ed.buf) > fe.max {
		fe.ed.buf = fe.ed.buf[:fe.max]
		fe.ed.pos = min(fe.ed.pos, fe.max)
	}
	a.setValue(fe.node, fe.ed.String(), nil)
}

func (a *app) editEvent(ev vt.Event) {
	fe := a.edit
	if fe == nil {
		a.mode = modeNormal
		return
	}
	if ev.Kind == vt.EvMouse {
		if ev.Action == vt.MousePress && ev.Button == vt.MouseLeft && a.elemAt(ev.X, ev.Y) != fe.idx {
			a.endEdit()
			a.mouse(ev)
		}
		return
	}
	if ev.Kind == vt.EvKey {
		switch ev.Key {
		case vt.KeyEnter:
			// submit what this field holds: its own edited text (never
			// the value last sent for another field or document)
			n, v := fe.node, fe.ed.String()
			a.edit, a.mode = nil, modeNormal
			submit := func() { a.do(func(d *engine.Doc) { d.TextSubmit(n) }) }
			switch {
			case v != fe.orig || a.setter.node == n:
				a.setValue(n, v, submit) // after the value is in
			case a.setter.busy || a.setter.pending:
				a.setter.then = chain(a.setter.then, submit) // in order
			default:
				submit()
			}
			return
		case vt.KeyRune:
			if ev.Mod&vt.ModCtrl != 0 && ev.Rune == 'q' {
				a.endEdit()
				a.askQuit()
				return
			}
			if !(ev.Mod&vt.ModCtrl != 0 && (ev.Rune == 'c' || ev.Rune == 'g')) {
				break
			}
			fallthrough
		case vt.KeyEscape:
			// cancel: the page gets its old value back if it saw changes
			if a.setter.node == fe.node {
				a.setValue(fe.node, fe.orig, nil)
			}
			a.edit, a.mode = nil, modeNormal
			return
		case vt.KeyTab, vt.KeyDown:
			a.endEdit()
			if ev.Key == vt.KeyTab {
				a.tab(1)
			} else {
				a.move(1)
			}
			return
		case vt.KeyBacktab, vt.KeyUp:
			a.endEdit()
			if ev.Key == vt.KeyBacktab {
				a.tab(-1)
			} else {
				a.move(-1)
			}
			return
		}
	}
	before := fe.ed.String()
	fe.ed.key(ev)
	if fe.ed.String() != before {
		a.editChanged()
	}
}

func (a *app) endEdit() {
	if fe := a.edit; fe != nil && fe.ed.String() != a.setter.value && a.setter.node == fe.node {
		a.setValue(fe.node, fe.ed.String(), nil)
	}
	a.edit = nil
	a.mode = modeNormal
}

// areaEdit edits a textarea in a box.
type areaEdit struct {
	idx    int
	node   *dom.Node
	buf    []rune
	pos    int
	scroll int // first visual line shown
	orig   string
}

func (a *app) startArea(i int) {
	e := a.elem(i)
	if e == nil {
		return
	}
	if e.Node != nil && !isTextArea(e) {
		a.setStatus(i18n.T("tui.edit.no_regions", "editable regions are not supported in text mode"), true)
		return
	}
	r := []rune(e.Value)
	a.area = &areaEdit{idx: i, node: e.Node, buf: r, pos: len(r), orig: e.Value}
	a.mode = modeArea
	a.status, a.statusErr = "", false
	n := e.Node
	a.do(func(d *engine.Doc) { d.TextFocus(n) })
}

func isTextArea(e *textgrid.Elem) bool { return e.Type == "textarea" }

// areaBox returns the editor box (screen cells) and its text width.
func (a *app) areaBox() (x, y, w, h int) {
	w = max(10, min(a.cols-4, 76))
	h = max(3, min(a.rows-4, 16))
	return (a.cols - w) / 2, (a.rows - h) / 2, w, h
}

// areaLines wraps the text into visual lines of width w: each line's
// start offset in buf.
func areaLines(buf []rune, w int) []int {
	starts := []int{0}
	col := 0
	for i, r := range buf {
		if r == '\n' {
			starts = append(starts, i+1)
			col = 0
			continue
		}
		cw := max(1, vt.RuneWidth(r))
		if col+cw > w {
			starts = append(starts, i)
			col = 0
		}
		col += cw
		if len(starts) > 100000 {
			break
		}
	}
	return starts
}

func lineOf(starts []int, pos int) int {
	l := 0
	for i, s := range starts {
		if s <= pos {
			l = i
		}
	}
	return l
}

func (a *app) areaEvent(ev vt.Event) {
	ae := a.area
	if ae == nil {
		a.mode = modeNormal
		return
	}
	_, _, w, h := a.areaBox()
	tw := w - 2
	insert := func(s string) {
		r := []rune(s)
		if len(ae.buf)+len(r) > maxEditLen {
			return
		}
		ae.buf = append(ae.buf[:ae.pos], append(r, ae.buf[ae.pos:]...)...)
		ae.pos += len(r)
	}
	switch ev.Kind {
	case vt.EvPaste:
		insert(strings.Map(func(r rune) rune {
			if r == '\r' {
				return '\n'
			}
			if r < 0x20 && r != '\n' || r == 0x7f {
				return ' '
			}
			return r
		}, ev.Text))
		return
	case vt.EvKey:
	default:
		return
	}
	starts := areaLines(ae.buf, tw)
	line := lineOf(starts, ae.pos)
	if ev.Key == vt.KeyRune && ev.Mod&vt.ModCtrl != 0 {
		switch ev.Rune {
		case 's', 'd', 'x':
			v := string(ae.buf)
			if v != ae.orig {
				a.setValue(ae.node, v, nil)
			}
			a.area, a.mode = nil, modeNormal
		case 'c', 'g':
			a.area, a.mode = nil, modeNormal
		case 'a':
			ae.pos = starts[line]
		case 'e':
			if line+1 < len(starts) {
				ae.pos = max(starts[line], starts[line+1]-1)
			} else {
				ae.pos = len(ae.buf)
			}
		case 'k':
			end := len(ae.buf)
			for i := ae.pos; i < len(ae.buf); i++ {
				if ae.buf[i] == '\n' {
					end = i
					break
				}
			}
			ae.buf = append(ae.buf[:ae.pos], ae.buf[end:]...)
		}
		return
	}
	switch ev.Key {
	case vt.KeyEscape:
		a.area, a.mode = nil, modeNormal
		return
	case vt.KeyEnter:
		insert("\n")
	case vt.KeyTab:
		insert("\t")
	case vt.KeyRune:
		if ev.Mod&vt.ModAlt == 0 && (unicode.IsPrint(ev.Rune) || ev.Rune == ' ') {
			insert(string(ev.Rune))
		}
	case vt.KeyBackspace:
		if ae.pos > 0 {
			ae.buf = append(ae.buf[:ae.pos-1], ae.buf[ae.pos:]...)
			ae.pos--
		}
	case vt.KeyDelete:
		if ae.pos < len(ae.buf) {
			ae.buf = append(ae.buf[:ae.pos], ae.buf[ae.pos+1:]...)
		}
	case vt.KeyLeft:
		ae.pos = max(0, ae.pos-1)
	case vt.KeyRight:
		ae.pos = min(len(ae.buf), ae.pos+1)
	case vt.KeyHome:
		ae.pos = starts[line]
	case vt.KeyEnd:
		if line+1 < len(starts) {
			ae.pos = max(starts[line], starts[line+1]-1)
		} else {
			ae.pos = len(ae.buf)
		}
	case vt.KeyUp, vt.KeyDown, vt.KeyPgUp, vt.KeyPgDn:
		d := map[vt.Key]int{vt.KeyUp: -1, vt.KeyDown: 1, vt.KeyPgUp: -(h - 3), vt.KeyPgDn: h - 3}[ev.Key]
		nl := max(0, min(len(starts)-1, line+d))
		off := ae.pos - starts[line]
		end := len(ae.buf)
		if nl+1 < len(starts) {
			end = starts[nl+1] - 1
			if end < starts[nl] {
				end = starts[nl]
			}
		}
		ae.pos = min(starts[nl]+off, end)
	}
}

// followEdits keeps the open editor, text area and list on their element
// when a new grid of the same document renumbers the elements (a script
// inserted something above): the element is looked up by node; when it
// is gone the editor closes.
func (a *app) followEdits(g *textgrid.Grid) {
	find := func(n *dom.Node) int {
		if n == nil {
			return -1
		}
		for i := range g.Elems {
			if g.Elems[i].Node == n {
				return i
			}
		}
		return -1
	}
	if fe := a.edit; fe != nil {
		if fe.idx = find(fe.node); fe.idx < 0 {
			a.endEdit()
		}
	}
	if ae := a.area; ae != nil {
		if ae.idx = find(ae.node); ae.idx < 0 && ae.node != nil {
			a.area, a.mode = nil, modeNormal
		}
	}
	if pp := a.popup; pp != nil && !pp.tabs {
		if pp.idx = find(pp.node); pp.idx < 0 {
			a.popup, a.mode = nil, modeNormal
		}
	}
}
