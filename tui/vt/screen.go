package vt

import (
	"io"
	"slices"
	"strconv"
	"unicode/utf8"
)

// Attr is a set of text attributes.
type Attr uint8

// Attributes.
const (
	AttrBold Attr = 1 << iota
	AttrDim
	AttrItalic
	AttrUnderline
	AttrReverse
	AttrStrike

	attrMask = AttrBold | AttrDim | AttrItalic | AttrUnderline | AttrReverse | AttrStrike
)

var attrSGR = [...]string{"1", "2", "3", "4", "7", "9"}

// Cell is one character cell.
//
// R is the character (0 and ' ' are blank). Comb holds combining marks drawn
// on top of R; only nonspacing/enclosing marks (Mn, Me) are kept, at most
// four. W is the width: 1 normal, 2 wide (the cell to the right is its
// continuation, W=0). Screen.Set computes W from R (RuneWidth), so callers
// may leave it zero; a W=0 cell written right after a wide cell is taken as
// that cell's continuation and ignored.
type Cell struct {
	R      rune
	Comb   string
	W      uint8
	FG, BG Color
	Attr   Attr
}

// Size limits of a Screen; larger sizes are clamped.
const (
	MaxCols  = 2048
	MaxRows  = 1024
	maxCells = 1 << 20
)

var blank = Cell{R: ' ', W: 1}

// Screen is a double-buffered cell grid for a VT-compatible terminal
// (xterm, Windows Terminal/conhost VT mode, the linux console, ...).
// Drawing calls change the back buffer; Flush writes the difference to the
// terminal in one Write. Every rune that reaches the terminal goes through
// SafeRune, so cell content can never inject control sequences. A Screen is
// not safe for concurrent use.
type Screen struct {
	w     io.Writer
	cols  int
	rows  int
	prof  Profile
	back  []Cell
	front []Cell // what the terminal shows; meaningful when valid
	valid bool

	cursorOn bool
	cx, cy   int

	// Terminal state, tracked during and across Flushes.
	termCursor     int // -1 unknown, 0 hidden, 1 shown
	termCX, termCY int // where the visible cursor was left
	curX, curY     int // output position during Flush; curX -1 = unknown
	sgrValid       bool
	sgrFG, sgrBG   mapped
	sgrAttr        Attr

	ascii bool     // write ASCII only (see SetASCII)
	bidi  BidiMode // how lines with right-to-left text are sent (bidi.go)

	out []byte
}

// NewScreen returns a Screen of cols x rows cells writing to w with colour
// profile p. Nothing is written until Enter or Flush. A nil w discards
// the output.
func NewScreen(w io.Writer, cols, rows int, p Profile) *Screen {
	if w == nil {
		w = io.Discard
	}
	s := &Screen{w: w, prof: p, termCursor: -1}
	s.Resize(cols, rows)
	return s
}

// SetASCII makes the screen write ASCII only: every other character is
// replaced by an ASCII stand-in (box drawing by +-|, the rest by '?')
// and combining marks are dropped. For terminals whose locale is not
// UTF-8: there the continuation bytes 0x80-0xBF of UTF-8 are C1 control
// codes (0x9B CSI, 0x9D OSC, ...), so page text such as "\u011d52;c;..."
// would become an escape sequence.
func (s *Screen) SetASCII(on bool) {
	if s.ascii != on {
		s.ascii = on
		s.valid = false
	}
}

// Size returns the grid size.
func (s *Screen) Size() (cols, rows int) { return s.cols, s.rows }

// Profile returns the colour profile.
func (s *Screen) Profile() Profile { return s.prof }

// SetProfile changes the colour profile; the next Flush repaints everything.
func (s *Screen) SetProfile(p Profile) {
	s.prof = p
	s.valid = false
}

// Resize changes the grid size (clamped to MaxCols x MaxRows and 1M cells),
// clears the back buffer and makes the next Flush repaint everything.
func (s *Screen) Resize(cols, rows int) {
	cols = min(max(cols, 0), MaxCols)
	rows = min(max(rows, 0), MaxRows)
	if cols > 0 && cols*rows > maxCells {
		rows = maxCells / cols
	}
	s.cols, s.rows = cols, rows
	n := cols * rows
	if cap(s.back) >= n {
		s.back = s.back[:n]
		s.front = s.front[:n]
	} else {
		s.back = make([]Cell, n)
		s.front = make([]Cell, n)
	}
	s.Clear()
	s.valid = false
}

// Clear sets the back buffer to blanks in the default colours.
func (s *Screen) Clear() {
	for i := range s.back {
		s.back[i] = blank
	}
}

// Invalidate forgets what the terminal shows (e.g. for Ctrl-L or after
// other output): the next Flush clears the terminal and repaints all.
func (s *Screen) Invalidate() { s.valid = false }

// NeedsRepaint reports whether the next Flush repaints everything (after
// Enter, Resize, Invalidate, SetASCII ...): the terminal is cleared, and
// with it any image drawn over the cells.
func (s *Screen) NeedsRepaint() bool { return !s.valid }

// Get returns the back buffer cell at x, y (a blank cell when out of range).
func (s *Screen) Get(x, y int) Cell {
	if x < 0 || y < 0 || x >= s.cols || y >= s.rows {
		return blank
	}
	return s.back[y*s.cols+x]
}

// normalize sanitizes a cell: safe rune, marks only, computed width.
func normalize(c Cell) Cell {
	r := c.R
	if r == 0 {
		r = ' '
	}
	r = SafeRune(r)
	comb := safeComb(c.Comb)
	w := RuneWidth(r)
	if w == 0 { // a combining mark as base: draw it on a space
		comb = safeComb(string(r) + comb)
		r, w = ' ', 1
	}
	return Cell{R: r, Comb: comb, W: uint8(w), FG: c.FG, BG: c.BG, Attr: c.Attr & attrMask}
}

func blankLike(c Cell) Cell {
	return Cell{R: ' ', W: 1, FG: c.FG, BG: c.BG, Attr: c.Attr &^ (AttrUnderline | AttrStrike)}
}

// Set writes c at x, y. Out-of-range positions are ignored. A wide
// character in the last column becomes a blank. Overwriting half of a wide
// character blanks its other half.
func (s *Screen) Set(x, y int, c Cell) {
	if x < 0 || y < 0 || x >= s.cols || y >= s.rows {
		return
	}
	i := y*s.cols + x
	if c.W == 0 && c.R == 0 && x > 0 && s.back[i-1].W == 2 {
		return // continuation of the wide cell on the left
	}
	n := normalize(c)
	if n.W == 2 && x == s.cols-1 {
		n = blankLike(n)
	}
	// Break wide pairs that the new cell overlaps.
	switch s.back[i].W {
	case 0:
		if x > 0 {
			s.back[i-1] = blankLike(s.back[i-1])
		}
	case 2:
		s.back[i+1] = blankLike(s.back[i+1])
	}
	s.back[i] = n
	if n.W == 2 {
		if s.back[i+1].W == 2 {
			s.back[i+2] = blankLike(s.back[i+2])
		}
		s.back[i+1] = Cell{FG: n.FG, BG: n.BG, Attr: n.Attr}
	}
}

// Text writes str from x, y in one row with the given colours and
// attributes and returns the number of cells the pen advanced (clipped at
// the right edge). Runes are sanitized like SafeString: format characters
// are dropped, combining marks join the preceding character, controls
// become U+FFFD; wide characters take two cells.
func (s *Screen) Text(x, y int, str string, fg, bg Color, a Attr) int {
	if y < 0 || y >= s.rows {
		return 0
	}
	start, last, marks := x, -1, 0
	for _, r := range str {
		if x >= s.cols {
			break
		}
		if isFormat(r) {
			continue
		}
		r = SafeRune(r)
		if isMark(r) || RuneWidth(r) == 0 {
			// combining marks, and other zero-width characters (Hangul
			// medial vowels U+1160...) join the previous cell: written as
			// a cell they would clobber it without advancing
			if last >= 0 && marks < maxComb {
				c := &s.back[y*s.cols+last]
				c.Comb += string(r)
				marks++
			}
			continue
		}
		w := RuneWidth(r)
		switch {
		case x >= 0:
			s.Set(x, y, Cell{R: r, FG: fg, BG: bg, Attr: a})
			last = x
		case x+w > 0: // wide character cut by the left edge
			s.Set(0, y, Cell{R: ' ', FG: fg, BG: bg, Attr: a})
			last = -1
		default:
			last = -1
		}
		x += w
		marks = 0
	}
	return max(min(x, s.cols)-start, 0)
}

// ShowCursor shows the terminal cursor at x, y after the next Flush.
func (s *Screen) ShowCursor(x, y int) {
	s.cursorOn, s.cx, s.cy = true, x, y
}

// HideCursor hides the terminal cursor after the next Flush.
func (s *Screen) HideCursor() { s.cursorOn = false }

// Flush brings the terminal up to date with the back buffer: only changed
// cells are written, each run starting with an absolute cursor position, and
// the position is re-established after every non-ASCII or wide character so
// that disagreements about character widths cannot shift later cells. The
// output is wrapped in synchronized-update marks and written with a single
// Write. On a write error the terminal state is forgotten (Invalidate).
func (s *Screen) Flush() error {
	b := s.out[:0]
	drew := false
	if !s.valid {
		b = append(b, "\x1b[?2026h\x1b[0m\x1b[H\x1b[2J"...)
		drew = true
		for i := range s.front {
			s.front[i] = blank
		}
		s.sgrValid, s.sgrFG, s.sgrBG, s.sgrAttr = true, mappedDefault, mappedDefault, 0
		s.termCursor = -1
		s.valid = true
	}
	s.curX = -1
	cols := s.cols
	for y := 0; y < s.rows; y++ {
		row := s.back[y*cols : (y+1)*cols]
		frow := s.front[y*cols : (y+1)*cols]
		if s.bidi == BidiLogical && !s.ascii && (rowHasRTL(row) || rowHasRTL(frow)) {
			// the terminal reorders the line: positions within it are
			// not cells, so a changed line is sent whole (bidi.go)
			if !slices.Equal(row, frow) {
				if !drew {
					b = append(b, "\x1b[?2026h"...)
					drew = true
				}
				if s.termCursor != 0 {
					b = append(b, "\x1b[?25l"...)
					s.termCursor = 0
				}
				b = s.appendLogicalRow(b, row, y)
				copy(frow, row)
				s.curX = -1
			}
			continue
		}
		for x := 0; x < cols; x++ {
			c := row[x]
			if c.W == 0 {
				continue // drawn with its lead cell
			}
			wide := c.W == 2 && x+1 < cols
			if c == frow[x] && (!wide || row[x+1] == frow[x+1]) {
				continue
			}
			if !drew {
				b = append(b, "\x1b[?2026h"...)
				drew = true
			}
			if s.termCursor != 0 {
				b = append(b, "\x1b[?25l"...)
				s.termCursor = 0
			}
			if s.curX != x || s.curY != y {
				if s.curX >= 0 && s.curY == y && x > s.curX && x-s.curX <= maxGap && s.plainGap(row[s.curX:x]) {
					// Rewriting a few unchanged plain cells is shorter than a CUP.
					for _, g := range row[s.curX:x] {
						b = append(b, byte(g.R))
					}
				} else {
					b = appendCUP(b, x, y)
				}
			}
			b = s.appendSGR(b, c)
			b = appendCellText(b, c, s.ascii)
			frow[x] = c
			if wide {
				frow[x+1] = row[x+1]
			}
			if (c.R < 0x80 && c.Comb == "" || s.ascii) && c.W == 1 && x+1 < cols {
				s.curX, s.curY = x+1, y
			} else {
				s.curX = -1
			}
		}
	}
	if s.cursorOn && s.cx >= 0 && s.cy >= 0 && s.cx < s.cols && s.cy < s.rows {
		if drew || s.termCursor != 1 || s.termCX != s.cx || s.termCY != s.cy {
			b = appendCUP(b, s.cx, s.cy)
			s.termCX, s.termCY = s.cx, s.cy
		}
		if s.termCursor != 1 {
			b = append(b, "\x1b[?25h"...)
			s.termCursor = 1
		}
	} else if s.termCursor != 0 {
		b = append(b, "\x1b[?25l"...)
		s.termCursor = 0
	}
	if drew {
		b = append(b, "\x1b[?2026l"...)
	}
	if cap(b) <= 1<<20 {
		s.out = b[:0]
	} else {
		s.out = nil
	}
	if len(b) == 0 {
		return nil
	}
	if _, err := s.w.Write(b); err != nil {
		s.valid = false
		s.termCursor = -1
		return err
	}
	return nil
}

func appendCUP(b []byte, x, y int) []byte {
	b = append(b, "\x1b["...)
	b = strconv.AppendInt(b, int64(y+1), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(x+1), 10)
	return append(b, 'H')
}

func appendCellText(b []byte, c Cell, ascii bool) []byte {
	// The back buffer is normalized by Set; re-check anyway so that nothing
	// unsafe, zero-width or mis-sized can reach the terminal.
	r := SafeRune(c.R)
	w := RuneWidth(r)
	if w == 0 || w > int(max(c.W, 1)) {
		r, w = Replacement, 1
	}
	if ascii {
		b = append(b, asciiStandIn(r))
		if c.W == 2 {
			b = append(b, ' ')
		}
		return b
	}
	b = utf8.AppendRune(b, r)
	for _, m := range c.Comb {
		if isMark(m) {
			b = utf8.AppendRune(b, m)
		}
	}
	if c.W == 2 && w == 1 {
		b = append(b, ' ')
	}
	return b
}

// asciiStandIn is the ASCII character written for r in ASCII mode.
func asciiStandIn(r rune) byte {
	if r >= 0x20 && r < 0x7f {
		return byte(r)
	}
	switch {
	case r == 0xa0, r == 0x3000, r >= 0x2000 && r <= 0x200a:
		return ' '
	case r == 0x2026: // ellipsis
		return '.'
	case r == 0x2022, r == 0x25cf, r == 0x25e6, r == 0x00b7:
		return '*'
	case r == 0x2500, r == 0x2501, r == 0x2550, r == 0x2504, r == 0x2505, r == 0x2508, r == 0x2509, r == 0x254c, r == 0x254d:
		return '-'
	case r == 0x2502, r == 0x2503, r == 0x2551, r == 0x2506, r == 0x2507, r == 0x250a, r == 0x250b, r == 0x254e, r == 0x254f:
		return '|'
	case r >= 0x2500 && r <= 0x257f:
		return '+'
	case r >= 0x2580 && r <= 0x259f:
		return '#'
	}
	return '?'
}

// maxGap is the longest run of unchanged cells Flush rewrites instead of
// repositioning the cursor.
const maxGap = 6

// plainGap reports whether all cells are narrow ASCII without marks and
// drawn with the current SGR state, so they can be rewritten verbatim.
func (s *Screen) plainGap(cells []Cell) bool {
	if !s.sgrValid {
		return false
	}
	for _, c := range cells {
		if c.W != 1 || c.R < 0x20 || c.R >= 0x7f || c.Comb != "" {
			return false
		}
		if fg, bg, a := s.sgrOf(c); fg != s.sgrFG || bg != s.sgrBG || a != s.sgrAttr {
			return false
		}
	}
	return true
}

// sgrOf returns the colours (mapped to the profile) and attributes of c.
func (s *Screen) sgrOf(c Cell) (fg, bg mapped, a Attr) {
	bg = mapColor(c.BG, s.prof, mappedDefault)
	skip := mappedDefault
	if c.FG != c.BG && !c.FG.IsDefault() && !c.BG.IsDefault() {
		skip = bg
	}
	return mapColor(c.FG, s.prof, skip), bg, c.Attr & attrMask
}

func (s *Screen) appendSGR(b []byte, c Cell) []byte {
	fg, bg, a := s.sgrOf(c)
	if s.sgrValid && fg == s.sgrFG && bg == s.sgrBG && a == s.sgrAttr {
		return b
	}
	b = append(b, "\x1b["...)
	curFG, curBG, curA := s.sgrFG, s.sgrBG, s.sgrAttr
	if !s.sgrValid || curA&^a != 0 {
		b = append(b, '0')
		curFG, curBG, curA = mappedDefault, mappedDefault, 0
	}
	for i, code := range attrSGR {
		if bit := Attr(1) << i; a&bit != 0 && curA&bit == 0 {
			if b[len(b)-1] != '[' {
				b = append(b, ';')
			}
			b = append(b, code...)
		}
	}
	if fg != curFG {
		b = appendSGRColor(b, fg, false)
	}
	if bg != curBG {
		b = appendSGRColor(b, bg, true)
	}
	if b[len(b)-1] == '[' {
		b = append(b, '0') // nothing to set: plain reset
	}
	b = append(b, 'm')
	s.sgrValid, s.sgrFG, s.sgrBG, s.sgrAttr = true, fg, bg, a
	return b
}

const (
	enterSeq = "\x1b[?1049h\x1b[?25l\x1b[?7l\x1b[?1000h\x1b[?1002h\x1b[?1006h\x1b[?2004h\x1b[?1004h\x1b[0m\x1b[H\x1b[2J"
	leaveSeq = "\x1b[8h\x1b[?1004l\x1b[?2004l\x1b[?1006l\x1b[?1002l\x1b[?1000l\x1b[0m\x1b[?7h\x1b[?25h\x1b[?1049l"
)

// Enter switches to the alternate screen, hides the cursor, disables
// auto-wrap, enables mouse reporting (button events and drags, SGR
// encoding), bracketed paste and focus events, and clears the screen.
func (s *Screen) Enter() error {
	s.valid = false
	s.termCursor = 0
	seq := enterSeq + bidiExplicit // the terminal must not reorder visual lines (bidi.go)
	if s.bidi == BidiLogical {
		seq = enterSeq + bidiImplicit
	}
	_, err := io.WriteString(s.w, seq)
	return err
}

// Leave undoes Enter: modes off, attributes reset, cursor shown, auto-wrap
// on, back to the main screen.
func (s *Screen) Leave() error {
	s.valid = false
	s.termCursor = 1
	_, err := io.WriteString(s.w, leaveSeq)
	return err
}

// MaxTitle is the longest window title SetTitle sends, in runes.
const MaxTitle = 200

// SetTitle sets the window title (OSC 0) to t, sanitized with SafeString
// and cut to MaxTitle runes.
func (s *Screen) SetTitle(t string) error {
	t = SafeString(t)
	if utf8.RuneCountInString(t) > MaxTitle {
		n := 0
		for i := range t {
			if n == MaxTitle {
				t = t[:i]
				break
			}
			n++
		}
	}
	b := make([]byte, 0, len(t)+8)
	b = append(b, "\x1b]0;"...)
	if s.ascii {
		// no UTF-8 continuation bytes: they are C1 controls (ST, OSC)
		// on a terminal that is not UTF-8 (SetASCII)
		for _, r := range t {
			b = append(b, asciiStandIn(r))
		}
	} else {
		b = append(b, t...)
	}
	b = append(b, '\a')
	_, err := s.w.Write(b)
	return err
}
