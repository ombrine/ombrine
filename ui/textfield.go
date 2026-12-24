package ui

import (
	"math"
	"strings"
	"time"

	"browser/internal/geom"
	"browser/platform"
)

// textField is a single-line text input drawn by the chrome (find bar,
// bookmark editor): caret, selection, clipboard, word-less editing.
type textField struct {
	r      []rune
	caret  int
	anchor int
	max    int // rune limit (0: 2048)
	blink  time.Time
	scroll float64 // horizontal text offset (chrome px)
	// secret: a password field: drawn as bullets, never copied or cut
	secret bool
	// pre is a soft keyboard's composition, drawn at the caret
	// (phone_chrome.go)
	pre string
}

func (f *textField) text() string { return string(f.r) }

// shown is the text as drawn.
func (f *textField) shown() []rune {
	if !f.secret {
		return f.r
	}
	return []rune(strings.Repeat("•", len(f.r)))
}

// clear empties the field, overwriting the old runes (secrets).
func (f *textField) clear() {
	for i := range f.r {
		f.r[i] = 0
	}
	f.r = nil
	f.caret, f.anchor, f.scroll = 0, 0, 0
	f.pre = ""
}

func (f *textField) set(s string) {
	f.r = []rune(s)
	if lim := f.limit(); len(f.r) > lim {
		f.r = f.r[:lim]
	}
	f.caret, f.anchor = len(f.r), 0
	f.blink = time.Now()
	f.pre = ""
}

func (f *textField) limit() int {
	if f.max > 0 {
		return f.max
	}
	return 2048
}

func (f *textField) selectAll() { f.anchor, f.caret = 0, len(f.r) }

func (f *textField) sel() (int, int) {
	a, c := min(f.anchor, len(f.r)), min(f.caret, len(f.r))
	return min(a, c), max(a, c)
}

// key edits the field; it reports whether the key was consumed and
// whether the text changed.
func (f *textField) key(e platform.KeyEvent, clip platform.Clipboard) (used, changed bool) {
	s0, s1 := f.sel()
	ctrl := accelMods(e.Mods)
	replace := func(s string) {
		s = strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' || r == '\t' {
				return ' '
			}
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, s)
		ins := []rune(s)
		if len(f.r)-(s1-s0)+len(ins) > f.limit() {
			ins = ins[:max(0, f.limit()-(len(f.r)-(s1-s0)))]
		}
		r := append([]rune{}, f.r[:s0]...)
		r = append(r, ins...)
		r = append(r, f.r[s1:]...)
		changed = string(r) != string(f.r)
		f.r = r
		f.caret = s0 + len(ins)
		f.anchor = f.caret
	}
	move := func(i int) {
		f.caret = max(0, min(i, len(f.r)))
		if !e.Mods.Shift() {
			f.anchor = f.caret
		}
	}
	f.blink = time.Now()
	used = true
	switch {
	case e.Key == "Process" || e.Key == "Dead" || e.Key == "Compose":
	case e.Key == "Backspace":
		if s0 == s1 && s0 > 0 {
			s0--
			if ctrl {
				s0 = wordStart(f.r, s0)
			}
		}
		replace("")
	case e.Key == "Delete":
		if s0 == s1 && s1 < len(f.r) {
			s1++
		}
		replace("")
	case e.Key == "ArrowLeft":
		if s0 != s1 && !e.Mods.Shift() {
			move(s0)
		} else if ctrl {
			move(wordStart(f.r, f.caret-1))
		} else {
			move(f.caret - 1)
		}
	case e.Key == "ArrowRight":
		if s0 != s1 && !e.Mods.Shift() {
			move(s1)
		} else {
			move(f.caret + 1)
		}
	case e.Key == "Home":
		move(0)
	case e.Key == "End":
		move(len(f.r))
	case ctrl && strings.EqualFold(e.Key, "a"):
		f.selectAll()
	case ctrl && (strings.EqualFold(e.Key, "c") || strings.EqualFold(e.Key, "x")):
		if clip != nil && s0 != s1 && !f.secret {
			_ = clip.WriteClipboard(string(f.r[s0:s1]))
			if strings.EqualFold(e.Key, "x") {
				replace("")
			}
		}
	case ctrl && strings.EqualFold(e.Key, "v"):
		if clip != nil {
			if s, err := clip.ReadClipboard(); err == nil {
				if len(s) > 16<<10 {
					s = s[:16<<10]
				}
				replace(strings.TrimSpace(s))
			}
		}
	case e.Text != "" && !ctrl && !e.Mods.Alt():
		if r := []rune(e.Text); len(r) > 0 && r[0] >= 0x20 && r[0] != 0x7f {
			replace(e.Text)
		}
	default:
		used = false
	}
	return used, changed
}

// wordStart returns the start of the word containing or before rune i.
func wordStart(r []rune, i int) int {
	i = max(0, min(i, len(r)))
	for i > 0 && r[i-1] == ' ' {
		i--
	}
	for i > 0 && r[i-1] != ' ' {
		i--
	}
	return i
}

// indexAt returns the caret position for chrome x within the field's text
// starting at tx.
func (f *textField) indexAt(p *painter, tx, x float64) int {
	x -= tx - f.scroll
	best, bd := 0, math.Inf(1)
	sr := f.shown()
	for i := 0; i <= len(sr); i++ {
		w := p.measure(string(sr[:i]))
		if d := math.Abs(w - x); d < bd {
			best, bd = i, d
		}
		if w > x+40 {
			break
		}
	}
	return best
}

// paint draws the field's text, selection and caret (when focused) in r
// (the inner text area, chrome px).
func (f *textField) paint(p *painter, r geom.Rect, focused bool, placeholder string) {
	base := p.baseline(r.Min.Y, r.H())
	sr := f.shown()
	preW, c := 0.0, min(f.caret, len(sr))
	if f.pre != "" && focused { // the composition: inserted at the caret, underlined
		pre := []rune(clipRunes(f.pre, 1024))
		if f.secret {
			pre = []rune(strings.Repeat("•", len(pre)))
		}
		sr = append(append(append([]rune{}, sr[:c]...), pre...), sr[c:]...)
		preW = p.measure(string(pre))
	}
	cx := p.measure(string(sr[:c])) + preW
	if cx-f.scroll > r.W()-4 {
		f.scroll = cx - (r.W() - 4)
	} else if cx < f.scroll {
		f.scroll = cx
	}
	p.c.Save()
	p.c.ClipRect(r.Inset(-1, 0, -1, 0))
	tx := r.Min.X - f.scroll
	if len(sr) == 0 && placeholder != "" {
		p.text(placeholder, r.Min.X, base, r.W(), colTextDim)
	}
	if s0, s1 := f.sel(); focused && s0 != s1 {
		x0 := tx + p.measure(string(sr[:s0]))
		x1 := tx + p.measure(string(sr[:s1]))
		p.rect(geom.Rect{Min: geom.Pt(x0, r.Min.Y+2), Max: geom.Pt(x1, r.Max.Y-2)}, colSel)
	}
	p.text(string(sr), tx, base, 0, colText)
	if preW > 0 {
		p.rect(geom.RectXYWH(tx+cx-preW, base+2, preW, 1), colText)
	}
	if focused && (time.Since(f.blink)/(530*time.Millisecond))%2 == 0 {
		p.rect(geom.RectXYWH(tx+cx, r.Min.Y+3, 1.2, r.H()-6), colText)
	}
	p.c.Restore()
}
