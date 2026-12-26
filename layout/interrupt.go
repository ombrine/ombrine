package layout

import (
	"unicode"
	"unicode/utf8"

	"browser/dom"
	"browser/gfx/text"
)

// Interrupting layout.
//
// A forced layout (offsetWidth, getBoundingClientRect, ...) of a hostile
// document can take seconds: a million table cells, 100k floats, a 20 MB
// paragraph. Layout polls the document's interrupt hook (dom.Document.
// InterruptHook, set by webapi while a binding runs) through a dom.Poller
// every PollInterval steps, a step being a box laid out, built or painted
// into the display list, an inline item collected or shaped, or a line.
// When the hook reports true, layout unwinds with a private panic that
// Layout recovers, and Layout returns nil: callers then keep their
// previous tree (the engine does not record the new document version, so
// the next request lays out again) and nothing half-built is cached.
//
// Nested layouts (foreignObject subtrees, painted from SVG) do not poll:
// they are cached by the foreignObject code and must not be cut short.

// layoutInterrupted is the panic value used to abandon a layout.
type layoutInterrupted struct{}

// initPoll starts polling doc's interrupt hook for this tree.
func (t *Tree) initPoll(doc *dom.Document) {
	if doc != nil && doc.InterruptHook != nil {
		p := dom.NewPoller(doc)
		t.poll = &p
	}
}

// tick counts one unit of layout work and abandons the layout when the
// script that forced it was interrupted.
func (t *Tree) tick() {
	if t.poll != nil && t.poll.Tick() {
		panic(layoutInterrupted{})
	}
}

// tickN counts n units of work at once.
func (t *Tree) tickN(n int) {
	if t.poll != nil && n > 0 && t.poll.TickN(n) {
		panic(layoutInterrupted{})
	}
}

// interrupted reports whether a layout that panicked with e, or finished,
// was cut short by an interrupt. Style resolution polls the same hook and
// may hand back partial results, so a tree is also discarded when the hook
// fired without layout noticing.
func (t *Tree) interrupted(e any) bool {
	if t.poll == nil {
		return false
	}
	if _, ok := e.(layoutInterrupted); ok {
		return true
	}
	return t.poll.Stopped() || t.doc.Interrupted()
}

// shapeChunk is the size above which a text run is shaped in pieces, so
// that shaping a multi-megabyte paragraph polls for interrupts.
const shapeChunk = 32 << 10

// shapeLong is shapeWith for runs of any length: runs longer than
// shapeChunk bytes are shaped in pieces split at a space or newline (or,
// failing that, before a character that does not combine with the one
// before it), polling between pieces. Kerning and ligatures across a split
// point are lost, which is invisible at these lengths. rtl runs come back
// from shapeWith in visual order, so their pieces are joined last first.
func (l *lctx) shapeLong(f *fontInfo, s string, o text.ShapeOptions, caps synthCaps, rtl bool) text.Glyphs {
	if len(s) <= shapeChunk {
		return shapeWith(f, s, o, caps)
	}
	var pieces []text.Glyphs
	total := 0
	for start := 0; start < len(s); {
		end := splitPoint(s, start+shapeChunk)
		if end <= start {
			end = len(s)
		}
		g := shapeWith(f, s[start:end], o, caps)
		for i := range g {
			g[i].Cluster += start
		}
		pieces = append(pieces, g)
		total += len(g)
		l.t.tickN(pollPerChunk)
		start = end
	}
	out := make(text.Glyphs, 0, total)
	if rtl {
		for i := len(pieces) - 1; i >= 0; i-- {
			out = append(out, pieces[i]...)
		}
	} else {
		for _, p := range pieces {
			out = append(out, p...)
		}
	}
	return out
}

// pollPerChunk is the work one shaped piece counts for (a poll every piece).
const pollPerChunk = dom.PollInterval

// splitPoint returns a byte offset near target (<= target, > target-4096)
// where s may be split for shaping, or len(s) if target is past the end.
func splitPoint(s string, target int) int {
	if target >= len(s) {
		return len(s)
	}
	lo := target - 4096
	if lo < 1 {
		lo = 1
	}
	for i := target; i > lo; i-- {
		if c := s[i-1]; c == ' ' || c == '\n' || c == '\t' {
			return i
		}
	}
	for i := target; i > lo; i-- {
		if !utf8.RuneStart(s[i]) {
			continue
		}
		r, _ := utf8.DecodeRuneInString(s[i:])
		p, _ := utf8.DecodeLastRuneInString(s[:i])
		if r == 0x200D || p == 0x200D || unicode.In(r, unicode.Mn, unicode.Me, unicode.Mc, unicode.Variation_Selector) {
			continue
		}
		return i
	}
	// no good point (pathological input): split at the next character
	for target < len(s) && !utf8.RuneStart(s[target]) {
		target++
	}
	return target
}

// lineBreakChunk is the size above which line-break opportunities are
// computed in pieces (lineBreaksLong).
var lineBreakChunk = 64 << 10

// lineBreakScanLimit bounds how far past lineBreakChunk lineBreaksLong
// scans for an exact ASCII split point before falling back to a
// context-overlapped split, so huge non-letter runs still poll.
var lineBreakScanLimit = 4096

const lineBreakOverlap = 128

func runeFloor(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		return len(s)
	}
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return i
}

func runeCeil(s string, i int) int {
	if i <= 0 {
		return 0
	}
	if i >= len(s) {
		return len(s)
	}
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return i
}

// lineBreaksLong is text.LineBreaks for paragraphs of any length. Long
// paragraphs are split where UAX #14 decides locally, so that the pieces'
// breaks are exactly the paragraph's breaks, and the layout polls between
// pieces:
//   - after a line feed (a mandatory break; nothing looks back across it),
//   - between an ASCII letter followed by a space and an ASCII letter (a
//     soft break: no rule looks back through "letter space"),
//   - between two ASCII letters (no break unless every letter pair may
//     break, with line-break: anywhere or word-break: break-all).
//
// If no exact split point appears within lineBreakScanLimit bytes (e.g. a
// huge run of digits, punctuation, CJK or emoji), the paragraph is split
// at a rune boundary and broken with lineBreakOverlap bytes of surrounding
// context so that polling stays bounded on all inputs.
//
// The end of a piece is reported as a mandatory break by text.LineBreaks;
// it is corrected to what the split point really is.
func (t *Tree) lineBreaksLong(s string, opts text.LineBreakOptions) []text.Break {
	if len(s) <= lineBreakChunk {
		return text.LineBreaks(s, opts)
	}
	letter := func(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }
	var out []text.Break
	prevApprox := false
	for start := 0; start < len(s); {
		end := len(s)
		kind := 0 // 0: end of text or approx split, 1: after LF, 2: after "letter SP", 3: between letters
		if start+lineBreakChunk < len(s) {
			scanEnd := min(len(s), start+lineBreakChunk+lineBreakScanLimit)
			for i := start + lineBreakChunk; i < scanEnd; i++ {
				switch {
				case s[i-1] == '\n':
					kind = 1
				case i >= 2 && s[i-1] == ' ' && letter(s[i-2]) && letter(s[i]):
					kind = 2
				case letter(s[i-1]) && letter(s[i]):
					kind = 3
				default:
					continue
				}
				end = i
				break
			}
			if kind == 0 && scanEnd < len(s) {
				if e := runeCeil(s, scanEnd); e+lineBreakOverlap < len(s) {
					end = e
				}
			}
		}
		approxEnd := kind == 0 && end < len(s)
		lo := start
		if prevApprox {
			lo = runeFloor(s, max(0, start-lineBreakOverlap))
		}
		hi := end
		if approxEnd {
			hi = runeCeil(s, min(len(s), end+lineBreakOverlap))
		}
		bs := text.LineBreaks(s[lo:hi], opts)
		if n := len(bs); n > 0 && kind != 0 {
			switch kind {
			case 2:
				bs[n-1].Mandatory = false
			case 3:
				if opts.Anywhere || opts.WordBreak == text.WordBreakBreakAll {
					bs[n-1].Mandatory = false
				} else {
					bs = bs[:n-1]
				}
			}
		}
		if out == nil {
			est := len(bs) * (len(s)/max(1, end-start) + 1)
			if est > len(s)+1 {
				est = len(s) + 1
			}
			out = make([]text.Break, 0, est)
		}
		if !prevApprox && !approxEnd {
			for i := range bs {
				bs[i].Pos += start
			}
			out = append(out, bs...)
		} else {
			for _, b := range bs {
				pos := lo + b.Pos
				if pos > start && pos <= end {
					b.Pos = pos
					out = append(out, b)
				}
			}
		}
		prevApprox = approxEnd
		t.tickN(pollPerChunk)
		start = end
	}
	return out
}
