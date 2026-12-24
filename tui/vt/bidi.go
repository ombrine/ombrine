package vt

import (
	"strings"

	"golang.org/x/text/unicode/bidi"
)

// Bidirectional text. The grid a Screen draws is in visual order: the
// layout engine has already applied the Unicode bidi algorithm and
// placed every character in the cell where it is seen. Most terminals
// show cells as written, so that is what a Screen sends (BidiVisual),
// and Enter asks terminals that do implement bidi to keep out of it
// (ECMA-48 BDSM explicit mode, CSI 8 l: VTE, mintty).
//
// Some terminals reorder each line themselves and have no way to turn
// that off (Terminal.app, Konsole): there visual order is reversed a
// second time and Arabic and Hebrew read backwards. For those a Screen
// can send BidiLogical: each line holding right-to-left characters is
// written whole, in an order that the terminal's own reordering turns
// back into the visual line (LogicalLine).

// BidiMode is how a Screen sends lines with right-to-left text.
type BidiMode uint8

const (
	// BidiVisual sends cells in visual order (the terminal does not
	// reorder).
	BidiVisual BidiMode = iota
	// BidiLogical sends lines in logical order for a terminal that
	// applies the bidi algorithm to each line.
	BidiLogical
)

// ParseBidiMode parses "visual", "logical" or "auto"/"" (auto: false).
func ParseBidiMode(s string) (m BidiMode, auto, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "auto":
		return BidiVisual, true, true
	case "visual", "off", "none":
		return BidiVisual, false, true
	case "logical", "terminal":
		return BidiLogical, false, true
	}
	return BidiVisual, false, false
}

// DetectBidi returns the mode for the terminal described by the
// environment: logical for terminals known to reorder lines on their
// own without a way to switch it off.
func DetectBidi(getenv func(string) string) BidiMode {
	if getenv("TMUX") != "" || strings.HasPrefix(getenv("TERM"), "screen") {
		return BidiVisual // the multiplexer draws the screen
	}
	if getenv("TERM_PROGRAM") == "Apple_Terminal" || getenv("KONSOLE_VERSION") != "" {
		return BidiLogical
	}
	return BidiVisual
}

// bidiSeq / bidiRestore: BDSM explicit (the terminal does not reorder)
// and implicit (its default). Terminals without BDSM ignore an unknown
// ANSI mode.
const (
	bidiExplicit = "\x1b[8l"
	bidiImplicit = "\x1b[8h"
)

// SetBidi sets how lines with right-to-left text are sent; the next
// Flush repaints. Call it before Enter, which tells the terminal whether
// to reorder (BDSM).
func (s *Screen) SetBidi(m BidiMode) {
	if m != s.bidi {
		s.bidi = m
		s.valid = false
	}
}

// Bidi returns the mode set with SetBidi.
func (s *Screen) Bidi() BidiMode { return s.bidi }

// unit classes for the reordering
const (
	clN = iota // neutral or weak
	clL        // strong left-to-right
	clR        // strong right-to-left (R, AL)
	clD        // digits and the separators inside numbers
)

func runeClass(r rune) int {
	if r < 0x80 {
		switch {
		case r >= '0' && r <= '9':
			return clD
		case r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z':
			return clL
		}
		return clN
	}
	p, _ := bidi.LookupRune(r)
	switch p.Class() {
	case bidi.L:
		return clL
	case bidi.R, bidi.AL:
		return clR
	case bidi.EN, bidi.AN:
		return clD
	}
	return clN
}

// isRTL reports a strong right-to-left character.
func isRTL(r rune) bool { return r >= 0x590 && runeClass(r) == clR }

// logicalPerm returns the order in which to send units of the given
// classes (visual order, left to right) so that a terminal applying the
// bidi algorithm to a left-to-right line shows them in visual order
// again; lrm: the line must start with a LEFT-TO-RIGHT MARK to keep the
// terminal from choosing a right-to-left paragraph. Each run from a
// right-to-left character to the last one before a left-to-right
// character is reversed, keeping numbers inside it in reading order (the
// terminal shows them left to right); flags[k] says to mirror the
// bracket sent k-th (the terminal mirrors it back) and to send a
// LEFT-TO-RIGHT MARK after it (keeping a number that follows a run out
// of it). Linear in len(cls).
func logicalPerm(cls []int, mirror func(i int) bool) (perm []int, flags []uint8, lrm bool) {
	n := len(cls)
	perm = make([]int, n)
	flags = make([]uint8, n)
	for i := range perm {
		perm[i] = i
	}
	for i := 0; i < n; {
		if cls[i] != clR {
			i++
			continue
		}
		// the run: up to the last R before an L (or the end)
		end, j := i, i
		for ; j < n && cls[j] != clL; j++ {
			if cls[j] == clR {
				end = j
			}
		}
		// reverse [i, end], then put digit groups back in order
		for a, b := i, end; a < b; a, b = a+1, b-1 {
			perm[a], perm[b] = perm[b], perm[a]
		}
		for k := i; k <= end; {
			if cls[perm[k]] != clD {
				if cls[perm[k]] == clN && mirror(perm[k]) {
					flags[k] |= flagMirror
				}
				k++
				continue
			}
			m := k
			for m <= end && (cls[perm[m]] == clD || numSep(cls, perm, m, end)) {
				m++
			}
			for a, b := k, m-1; a < b; a, b = a+1, b-1 {
				perm[a], perm[b] = perm[b], perm[a]
			}
			k = m
		}
		for k := end + 1; k < j; k++ {
			if cls[k] == clD {
				flags[end] |= flagLRM
				break
			}
		}
		i = j
	}
	for _, p := range perm {
		if c := cls[p]; c == clL {
			break
		} else if c == clR {
			lrm = true
			break
		}
	}
	return perm, flags, lrm
}

const (
	flagMirror = 1 << iota
	flagLRM
)

// numSep: the unit at perm[m] is a neutral between two digits (1,000).
func numSep(cls, perm []int, m, end int) bool {
	return m > 0 && m < end && cls[perm[m]] == clN && cls[perm[m-1]] == clD && cls[perm[m+1]] == clD
}

// mirrored returns the mirror image of a paired bracket, or r.
func mirrored(r rune) rune {
	switch r {
	case '(':
		return ')'
	case ')':
		return '('
	case '[':
		return ']'
	case ']':
		return '['
	case '{':
		return '}'
	case '}':
		return '{'
	case '<':
		return '>'
	case '>':
		return '<'
	case '«':
		return '»'
	case '»':
		return '«'
	case '‹':
		return '›'
	case '›':
		return '‹'
	}
	return r
}

// LogicalLine converts a line in visual order (one rune per position,
// as -dump prints it) to the order a bidi-applying terminal or editor
// shows as that visual line. Lines without right-to-left characters are
// returned unchanged.
func LogicalLine(s string) string {
	rtl := false
	for _, r := range s {
		if isRTL(r) {
			rtl = true
			break
		}
	}
	if !rtl {
		return s
	}
	rs := []rune(s)
	cls := make([]int, len(rs))
	for i, r := range rs {
		cls[i] = runeClass(r)
	}
	perm, flags, lrm := logicalPerm(cls, func(i int) bool { return mirrored(rs[i]) != rs[i] })
	var b strings.Builder
	b.Grow(len(s) + 3)
	if lrm {
		b.WriteRune('\u200e')
	}
	for k, p := range perm {
		r := rs[p]
		if flags[k]&flagMirror != 0 {
			r = mirrored(r)
		}
		b.WriteRune(r)
		if flags[k]&flagLRM != 0 {
			b.WriteRune('\u200e')
		}
	}
	return b.String()
}

// rowHasRTL reports a strong right-to-left character in a row.
func rowHasRTL(row []Cell) bool {
	for _, c := range row {
		if c.R >= 0x590 && isRTL(c.R) {
			return true
		}
	}
	return false
}

// appendLogicalRow writes a whole row (from column 0) in logical order
// for a terminal that reorders lines (BidiLogical). Wide characters
// move with their second cell.
func (s *Screen) appendLogicalRow(b []byte, row []Cell, y int) []byte {
	var lead []int // the units: lead cells
	for x, c := range row {
		if c.W != 0 {
			lead = append(lead, x)
		}
	}
	cls := make([]int, len(lead))
	for i, x := range lead {
		cls[i] = runeClass(row[x].R)
	}
	perm, flags, lrm := logicalPerm(cls, func(i int) bool {
		r := row[lead[i]].R
		return mirrored(r) != r
	})
	b = appendCUP(b, 0, y)
	if lrm {
		b = append(b, "\u200e"...)
	}
	for k, p := range perm {
		c := row[lead[p]]
		if flags[k]&flagMirror != 0 {
			c.R = mirrored(c.R)
		}
		b = s.appendSGR(b, c)
		b = appendCellText(b, c, s.ascii)
		if flags[k]&flagLRM != 0 {
			b = append(b, "\u200e"...)
		}
	}
	return b
}
