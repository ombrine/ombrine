package ui

import (
	"image"
	"math"
	"strings"
	"time"
	"unicode"

	"browser/gfx/text"
	"browser/internal/geom"
	"browser/platform"
)

// The assistant panel's input box: multi-line text that wraps at the
// box width and grows up to assistInputLines lines (then scrolls).
// Enter sends (assistant_panel.go), Shift+Enter inserts a line break.
// Input methods: the preedit of a composition is drawn underlined at the
// caret (CompositionEvent) and the committed text arrives as a key event
// (platform/internal/ptypes/ime.go).

const (
	assistInputLines = 8    // the box grows up to this many lines
	assistLineH      = 18.0 // chrome px per line (13 px text)
	assistInputPadY  = 11.0 // above and below the text
)

type mlLine struct{ start, end int } // display rune range; end excludes a '\n'

// mlField is a multi-line text field.
type mlField struct {
	r       []rune
	caret   int
	anchor  int
	max     int // rune limit (0: assistMaxInput)
	blink   time.Time
	scrollY float64 // first visible text px (lines scrolled out above)
	preedit string  // input-method composition, not yet inserted
	goalX   float64 // x kept by vertical moves (when hasGoal)
	hasGoal bool

	ver    int // bumped on every text or preedit change
	layVer int
	layW   float64
	lay    []mlLine
	disp   []rune
	adv    map[rune]float64
	face   text.Face
}

func (f *mlField) text() string { return string(f.r) }

func (f *mlField) limit() int {
	if f.max > 0 {
		return f.max
	}
	return assistMaxInput
}

func (f *mlField) clear() {
	for i := range f.r {
		f.r[i] = 0
	}
	f.r = nil
	f.caret, f.anchor, f.scrollY, f.hasGoal = 0, 0, 0, false
	f.preedit = ""
	f.ver++
}

func (f *mlField) set(s string) {
	f.r = []rune(cleanMultiline(s))
	if lim := f.limit(); len(f.r) > lim {
		f.r = f.r[:lim]
	}
	f.caret, f.anchor, f.hasGoal = len(f.r), len(f.r), false
	f.blink = time.Now()
	f.ver++
}

func (f *mlField) sel() (int, int) {
	a, c := min(f.anchor, len(f.r)), min(f.caret, len(f.r))
	return min(a, c), max(a, c)
}

// cleanMultiline keeps line breaks (CRLF and CR become LF), turns tabs
// into four spaces and drops other control and bidi formatting
// characters.
func cleanMultiline(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.ReplaceAll(s, "\t", "    ")
	return strings.Map(func(r rune) rune {
		if r == '\n' {
			return r
		}
		if r < 0x20 || r == 0x7f || r >= 0x80 && r < 0xa0 || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 {
			return -1
		}
		return r
	}, s)
}

// replace replaces the selection with s.
func (f *mlField) replace(s string) bool {
	s0, s1 := f.sel()
	ins := []rune(cleanMultiline(s))
	if room := f.limit() - (len(f.r) - (s1 - s0)); len(ins) > room {
		ins = ins[:max(0, room)]
	}
	r := make([]rune, 0, len(f.r)-(s1-s0)+len(ins))
	r = append(r, f.r[:s0]...)
	r = append(r, ins...)
	r = append(r, f.r[s1:]...)
	changed := string(r) != string(f.r)
	f.r = r
	f.caret = s0 + len(ins)
	f.anchor = f.caret
	f.ver++
	return changed
}

func isWordRune(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' }

func (f *mlField) wordLeft(i int) int {
	i = max(0, min(i, len(f.r)))
	for i > 0 && !isWordRune(f.r[i-1]) {
		i--
	}
	for i > 0 && isWordRune(f.r[i-1]) {
		i--
	}
	return i
}

func (f *mlField) wordRight(i int) int {
	i = max(0, min(i, len(f.r)))
	for i < len(f.r) && !isWordRune(f.r[i]) {
		i++
	}
	for i < len(f.r) && isWordRune(f.r[i]) {
		i++
	}
	return i
}

// layout wraps the text (with the preedit at the caret) at width.
func (f *mlField) layout(p *painter, width float64) []mlLine {
	if f.layVer == f.ver && f.layW == width && f.lay != nil && f.face == p.face {
		return f.lay
	}
	if f.face != p.face {
		f.adv = nil
		f.face = p.face
	}
	if f.adv == nil {
		f.adv = map[rune]float64{}
	}
	d := f.r
	if f.preedit != "" {
		c := min(f.caret, len(f.r))
		d = make([]rune, 0, len(f.r)+len(f.preedit))
		d = append(d, f.r[:c]...)
		d = append(d, []rune(f.preedit)...)
		d = append(d, f.r[c:]...)
	}
	f.disp = d
	width = math.Max(width, 20)
	adv := func(r rune) float64 {
		if a, ok := f.adv[r]; ok {
			return a
		}
		a := text.Measure(p.face, p.size, string(r), text.ShapeOptions{})
		if len(f.adv) < 4096 {
			f.adv[r] = a
		}
		return a
	}
	var lines []mlLine
	start, x, lastSpace := 0, 0.0, -1
	for i := 0; i < len(d); i++ {
		r := d[i]
		if r == '\n' {
			lines = append(lines, mlLine{start, i})
			start, x, lastSpace = i+1, 0, -1
			continue
		}
		w := adv(r)
		if x+w > width && i > start && r != ' ' {
			if lastSpace >= start {
				lines = append(lines, mlLine{start, lastSpace + 1})
				start = lastSpace + 1
			} else {
				lines = append(lines, mlLine{start, i})
				start = i
			}
			x = 0
			for j := start; j < i; j++ {
				x += adv(d[j])
			}
			lastSpace = -1
		}
		if r == ' ' {
			lastSpace = i
		}
		x += w
	}
	lines = append(lines, mlLine{start, len(d)})
	f.lay, f.layVer, f.layW = lines, f.ver, width
	return lines
}

// dispCaret is the caret's index in the display runes.
func (f *mlField) dispCaret() int {
	c := min(f.caret, len(f.r))
	if f.preedit != "" {
		return c + len([]rune(f.preedit))
	}
	return c
}

// lineOf returns the line holding display index i (a caret at a wrap
// point belongs to the next line).
func lineOf(lines []mlLine, i int) int {
	for k := len(lines) - 1; k >= 0; k-- {
		if i >= lines[k].start {
			return k
		}
	}
	return 0
}

// height is the box's text area height for the current text.
func (f *mlField) height(p *painter, width float64) float64 {
	n := len(f.layout(p, width))
	return float64(max(1, min(n, assistInputLines))) * assistLineH
}

// xAt is the x offset of display index i on its line.
func (f *mlField) xAt(p *painter, ln mlLine, i int) float64 {
	i = max(ln.start, min(i, ln.end))
	return p.measure(string(f.disp[ln.start:i]))
}

// indexOnLine returns the index on line ln closest to x.
func (f *mlField) indexOnLine(p *painter, ln mlLine, x float64) int {
	best, bd := ln.start, math.Inf(1)
	end := ln.end
	if end > ln.start && end <= len(f.disp) && f.disp[end-1] == ' ' && end < len(f.disp) && f.disp[end] != '\n' {
		end-- // a wrapped line's trailing space: the caret goes before it
	}
	for i := ln.start; i <= end; i++ {
		w := p.measure(string(f.disp[ln.start:i]))
		if d := math.Abs(w - x); d < bd {
			best, bd = i, d
		}
		if w > x+40 {
			break
		}
	}
	return best
}

// indexAt maps a point relative to the text area's top-left to a caret
// position.
func (f *mlField) indexAt(p *painter, width float64, pt geom.Point) int {
	lines := f.layout(p, width)
	k := int(math.Floor((pt.Y + f.scrollY) / assistLineH))
	k = max(0, min(k, len(lines)-1))
	i := f.indexOnLine(p, lines[k], pt.X)
	return min(i, len(f.r))
}

// key edits the field; it reports whether the key was consumed and
// whether the text changed. Enter without Shift is not handled here.
func (f *mlField) key(e platform.KeyEvent, clip platform.Clipboard, p *painter, width float64) (used, changed bool) {
	s0, s1 := f.sel()
	ctrl := accelMods(e.Mods)
	shift := e.Mods.Shift()
	move := func(i int) {
		f.caret = max(0, min(i, len(f.r)))
		if !shift {
			f.anchor = f.caret
		}
		f.ver++ // repaint (the layout is kept: only the caret moved)
		f.layVer = f.ver
	}
	vertical := false
	f.blink = time.Now()
	used = true
	switch {
	case e.Key == "Process" || e.Key == "Dead" || e.Key == "Compose":
	case e.Key == "Enter" && shift && !ctrl && !e.Mods.Alt():
		changed = f.replace("\n")
	case e.Key == "Backspace":
		if s0 == s1 && s0 > 0 {
			f.anchor = s0 - 1
			if ctrl {
				f.anchor = f.wordLeft(s0)
			}
			f.caret = s1
		}
		changed = f.replace("")
	case e.Key == "Delete":
		if s0 == s1 && s1 < len(f.r) {
			f.anchor, f.caret = s0, s1+1
			if ctrl {
				f.caret = f.wordRight(s1)
			}
		}
		changed = f.replace("")
	case e.Key == "ArrowLeft":
		switch {
		case s0 != s1 && !shift:
			move(s0)
		case ctrl:
			move(f.wordLeft(f.caret))
		default:
			move(f.caret - 1)
		}
	case e.Key == "ArrowRight":
		switch {
		case s0 != s1 && !shift:
			move(s1)
		case ctrl:
			move(f.wordRight(f.caret))
		default:
			move(f.caret + 1)
		}
	case e.Key == "ArrowUp" || e.Key == "ArrowDown":
		vertical = true
		lines := f.layout(p, width)
		k := lineOf(lines, f.caret)
		if !f.hasGoal {
			f.goalX, f.hasGoal = f.xAt(p, lines[k], f.caret), true
		}
		switch {
		case e.Key == "ArrowUp" && k == 0:
			move(0)
		case e.Key == "ArrowDown" && k >= len(lines)-1:
			move(len(f.r))
		case e.Key == "ArrowUp":
			move(f.indexOnLine(p, lines[k-1], f.goalX))
		default:
			move(f.indexOnLine(p, lines[k+1], f.goalX))
		}
	case e.Key == "Home":
		if ctrl {
			move(0)
		} else {
			lines := f.layout(p, width)
			move(lines[lineOf(lines, f.caret)].start)
		}
	case e.Key == "End":
		if ctrl {
			move(len(f.r))
		} else {
			lines := f.layout(p, width)
			ln := lines[lineOf(lines, f.caret)]
			end := ln.end
			if end > ln.start && end < len(f.r) && f.r[end-1] == ' ' && f.r[end] != '\n' {
				end-- // before a wrapped line's trailing space
			}
			move(end)
		}
	case ctrl && strings.EqualFold(e.Key, "a"):
		f.anchor, f.caret = 0, len(f.r)
		f.ver++
		f.layVer = f.ver
	case ctrl && (strings.EqualFold(e.Key, "c") || strings.EqualFold(e.Key, "x")):
		if clip != nil && s0 != s1 {
			_ = clip.WriteClipboard(string(f.r[s0:s1]))
			if strings.EqualFold(e.Key, "x") {
				changed = f.replace("")
			}
		}
	case ctrl && strings.EqualFold(e.Key, "v"):
		if clip != nil {
			if s, err := clip.ReadClipboard(); err == nil {
				if len(s) > 64<<10 {
					s = s[:64<<10]
				}
				changed = f.replace(s)
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		if r := []rune(e.Text); len(r) > 0 && r[0] >= 0x20 && r[0] != 0x7f {
			changed = f.replace(e.Text)
		}
	default:
		used = false
	}
	if used && !vertical {
		f.hasGoal = false
	}
	return used, changed
}

// paint draws the text, selection, preedit and caret in r (the text
// area: its height is f.height).
func (f *mlField) paint(p *painter, r geom.Rect, focused bool, placeholder string) {
	lines := f.layout(p, r.W())
	dc := f.dispCaret()
	k := lineOf(lines, dc)
	// keep the caret line visible
	maxScroll := math.Max(0, float64(len(lines))*assistLineH-r.H())
	if cy := float64(k) * assistLineH; cy < f.scrollY {
		f.scrollY = cy
	} else if cy+assistLineH > f.scrollY+r.H() {
		f.scrollY = cy + assistLineH - r.H()
	}
	f.scrollY = math.Max(0, math.Min(f.scrollY, maxScroll))
	p.c.Save()
	p.c.ClipRect(r.Inset(-2, 0, -2, 0))
	if len(f.disp) == 0 && placeholder != "" {
		p.text(placeholder, r.Min.X, p.baseline(r.Min.Y, assistLineH), r.W(), colTextDim)
	}
	s0, s1 := f.sel()
	if f.preedit != "" {
		s0, s1 = 0, 0
	}
	pre0, pre1 := -1, -1
	if f.preedit != "" {
		pre0 = min(f.caret, len(f.r))
		pre1 = pre0 + len([]rune(f.preedit))
	}
	first := int(f.scrollY / assistLineH)
	for i := first; i < len(lines); i++ {
		ln := lines[i]
		top := r.Min.Y + float64(i)*assistLineH - f.scrollY
		if top > r.Max.Y {
			break
		}
		if focused && s0 != s1 && s0 <= ln.end && s1 >= ln.start {
			a, b := max(s0, ln.start), min(s1, ln.end)
			x0, x1 := f.xAt(p, ln, a), f.xAt(p, ln, b)
			if s1 > ln.end && ln.end < len(f.disp) {
				x1 += 4 // the selection continues past the line break
			}
			if x1 > x0 {
				p.rect(geom.Rect{Min: geom.Pt(r.Min.X+x0, top+1), Max: geom.Pt(r.Min.X+x1, top+assistLineH-1)}, colSel)
			}
		}
		base := p.baseline(top, assistLineH)
		p.text(string(f.disp[ln.start:ln.end]), r.Min.X, base, 0, colText)
		if pre0 >= 0 && pre0 < ln.end && pre1 > ln.start {
			x0, x1 := f.xAt(p, ln, max(pre0, ln.start)), f.xAt(p, ln, min(pre1, ln.end))
			p.rect(geom.RectXYWH(r.Min.X+x0, base+2, x1-x0, 1), colText)
		}
	}
	if focused && (time.Since(f.blink)/(530*time.Millisecond))%2 == 0 && k < len(lines) {
		ln := lines[k]
		cx := f.xAt(p, ln, dc)
		top := r.Min.Y + float64(k)*assistLineH - f.scrollY
		p.rect(geom.RectXYWH(r.Min.X+cx, top+2, 1.2, assistLineH-4), colText)
	}
	p.c.Restore()
}

// caretRect is the caret's rectangle relative to the text area (chrome
// px), for the input method's candidate window.
func (f *mlField) caretRect(p *painter, width float64) geom.Rect {
	lines := f.layout(p, width)
	dc := f.dispCaret()
	k := lineOf(lines, dc)
	cx := f.xAt(p, lines[k], dc)
	return geom.RectXYWH(cx, float64(k)*assistLineH-f.scrollY, 1, assistLineH)
}

// devRect converts a chrome px rectangle at panel offset to device px.
func (b *Browser) assistDevRect(r geom.Rect) image.Rectangle {
	pr := b.assistRect()
	return image.Rect(int((pr.Min.X+r.Min.X)*b.scale), int((pr.Min.Y+r.Min.Y)*b.scale),
		int(math.Ceil((pr.Min.X+r.Max.X)*b.scale)), int(math.Ceil((pr.Min.Y+r.Max.Y)*b.scale)))
}
