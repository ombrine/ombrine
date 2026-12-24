package tui

import (
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"browser/tui/vt"
)

// emu is a minimal terminal emulator for tests: it interprets what the
// TUI writes (cursor positioning, clearing, SGR reverse video, OSC
// titles) into a character screen.
type emu struct {
	mu        sync.Mutex
	cols      int
	rows      int
	cells     [][]rune
	rev       [][]bool
	x, y      int
	reverse   bool
	title     string
	pending   []byte
	raw       []byte // everything written
	altScreen bool
	// gfx: the emulator understands DCS/APC strings and iTerm2 images
	// (recorded in images); without it, like a terminal that does not
	// know them, it drops the introducer and prints the rest.
	gfx    bool
	images []emuImage
	kitty  map[string]bool // stored kitty image ids
}

// emuImage is an image drawn by the TUI: the protocol ("sixel",
// "kitty", "iterm2"), the cell where it starts and the escape body.
type emuImage struct {
	proto string
	x, y  int
	body  string
}

func newEmu(cols, rows int) *emu {
	e := &emu{cols: cols, rows: rows}
	e.clear()
	return e
}

func (e *emu) clear() {
	e.cells = make([][]rune, e.rows)
	e.rev = make([][]bool, e.rows)
	for i := range e.cells {
		e.cells[i] = []rune(strings.Repeat(" ", e.cols))
		e.rev[i] = make([]bool, e.cols)
	}
}

func (e *emu) Write(p []byte) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.raw = append(e.raw, p...)
	b := append(e.pending, p...)
	e.pending = nil
	i := 0
	for i < len(b) {
		c := b[i]
		if c == 0x1b {
			n, ok := e.escape(b[i:])
			if !ok {
				e.pending = append([]byte{}, b[i:]...)
				return len(p), nil
			}
			i += n
			continue
		}
		if c < 0x20 {
			switch c {
			case '\r':
				e.x = 0
			case '\n':
				e.y = min(e.y+1, e.rows-1)
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(b[i:])
		if r == utf8.RuneError && size == 1 && !utf8.FullRune(b[i:]) {
			e.pending = append([]byte{}, b[i:]...)
			return len(p), nil
		}
		i += size
		w := vt.RuneWidth(r)
		if w == 0 {
			continue // combining mark
		}
		if e.y >= 0 && e.y < e.rows && e.x >= 0 && e.x < e.cols {
			e.cells[e.y][e.x] = r
			e.rev[e.y][e.x] = e.reverse
			if w == 2 && e.x+1 < e.cols {
				e.cells[e.y][e.x+1] = 0
				e.rev[e.y][e.x+1] = e.reverse
			}
		}
		e.x += w
	}
	return len(p), nil
}

// escape interprets one escape sequence; ok is false if it is incomplete.
func (e *emu) escape(b []byte) (int, bool) {
	if len(b) < 2 {
		return 0, false
	}
	switch b[1] {
	case '[':
		j := 2
		for j < len(b) && (b[j] < 0x40 || b[j] > 0x7e) {
			j++
		}
		if j >= len(b) {
			return 0, false
		}
		e.csi(string(b[2:j]), b[j])
		return j + 1, true
	case 'P', '_':
		if !e.gfx {
			return 2, true
		}
		for j := 2; j+1 < len(b); j++ {
			if b[j] == 0x1b && b[j+1] == '\\' {
				e.str(b[1], string(b[2:j]))
				return j + 2, true
			}
		}
		return 0, false
	case ']':
		for j := 2; j < len(b); j++ {
			if b[j] == 7 {
				e.osc(string(b[2:j]))
				return j + 1, true
			}
			if b[j] == 0x1b && j+1 < len(b) && b[j+1] == '\\' {
				e.osc(string(b[2:j]))
				return j + 2, true
			}
		}
		return 0, false
	}
	return 2, true
}

// str interprets a DCS or APC string (gfx mode).
func (e *emu) str(intro byte, s string) {
	switch {
	case intro == 'P' && strings.Contains(s[:min(len(s), 12)], "q"):
		e.images = append(e.images, emuImage{proto: "sixel", x: e.x, y: e.y, body: s})
	case intro == '_' && strings.HasPrefix(s, "G"):
		ctl, _, _ := strings.Cut(s[1:], ";")
		kv := map[string]string{}
		for _, f := range strings.Split(ctl, ",") {
			k, v, _ := strings.Cut(f, "=")
			kv[k] = v
		}
		if e.kitty == nil {
			e.kitty = map[string]bool{}
		}
		switch kv["a"] {
		case "t":
			e.kitty[kv["i"]] = true
		case "p":
			if e.kitty[kv["i"]] {
				e.images = append(e.images, emuImage{proto: "kitty", x: e.x, y: e.y, body: s})
			}
		case "d":
			if kv["d"] == "a" || kv["d"] == "A" {
				e.images = nil
			}
			if kv["d"] == "A" {
				e.kitty = nil
			}
		}
	}
}

func (e *emu) osc(s string) {
	if strings.HasPrefix(s, "1337;File=") && e.gfx {
		e.images = append(e.images, emuImage{proto: "iterm2", x: e.x, y: e.y, body: s})
		return
	}
	if strings.HasPrefix(s, "0;") || strings.HasPrefix(s, "2;") {
		e.title = s[2:]
	}
}

func (e *emu) csi(params string, final byte) {
	nums := func() []int {
		var out []int
		for _, p := range strings.Split(strings.TrimLeft(params, "?<>="), ";") {
			v, _ := strconv.Atoi(p)
			out = append(out, v)
		}
		return out
	}
	switch final {
	case 'H', 'f':
		n := nums()
		row, col := 1, 1
		if len(n) > 0 && n[0] > 0 {
			row = n[0]
		}
		if len(n) > 1 && n[1] > 0 {
			col = n[1]
		}
		e.y, e.x = row-1, col-1
	case 'J':
		if params == "2" || params == "" {
			e.clear()
			// cell images (sixel, iTerm2) go with the text; kitty's float
			kept := e.images[:0]
			for _, im := range e.images {
				if im.proto == "kitty" {
					kept = append(kept, im)
				}
			}
			e.images = kept
		}
	case 'K':
		if e.y >= 0 && e.y < e.rows {
			for x := max(0, e.x); x < e.cols; x++ {
				e.cells[e.y][x] = ' '
				e.rev[e.y][x] = false
			}
		}
	case 'C':
		n := nums()
		e.x += max(1, n[0])
	case 'm':
		for _, v := range nums() {
			switch v {
			case 0:
				e.reverse = false
			case 7:
				e.reverse = true
			case 27:
				e.reverse = false
			}
		}
	case 'h', 'l':
		if params == "?1049" {
			e.altScreen = final == 'h'
		}
	}
}

// screen returns the screen as text (one line per row, trailing blanks
// trimmed).
func (e *emu) screen() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var b strings.Builder
	for _, row := range e.cells {
		var line []rune
		for _, r := range row {
			if r != 0 {
				line = append(line, r)
			}
		}
		b.WriteString(strings.TrimRight(string(line), " "))
		b.WriteByte('\n')
	}
	return b.String()
}

// reversed returns the reverse-video text of the screen (highlighted
// element), rows joined with "|".
func (e *emu) reversed(fromRow, toRow int) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var parts []string
	for y := max(0, fromRow); y < min(e.rows, toRow); y++ {
		var s []rune
		for x, r := range e.cells[y] {
			if e.rev[y][x] && r != 0 {
				s = append(s, r)
			}
		}
		if t := strings.TrimSpace(string(s)); t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, "|")
}

func (e *emu) rawBytes() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]byte{}, e.raw...)
}

// shownImages returns the images on the screen.
func (e *emu) shownImages() []emuImage {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]emuImage(nil), e.images...)
}
