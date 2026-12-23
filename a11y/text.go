package a11y

import (
	"unicode"
)

// EmbeddedChar is the object replacement character standing for a child
// object in its parent's hypertext.
const EmbeddedChar = '\uFFFC'

// Segment is one piece of a node's hypertext: a run of text from a text
// leaf child, or one EmbeddedChar for a child object.
type Segment struct {
	Start, End int    // rune offsets in the hypertext
	Child      NodeID // the child the segment comes from (0: the node itself)
	Embedded   bool   // Child is exposed as an object (EmbeddedChar)
}

// maxHypertext bounds the hypertext computed for one node (runes).
const maxHypertext = 1 << 20

// Hypertext returns the text a platform Text interface exposes for n, as
// Chromium does on Linux: a text field's value, a text leaf's text, and
// otherwise the text of its text leaf children with one EmbeddedChar per
// child object.
func (v View) Hypertext(n *Node) ([]rune, []Segment) {
	if n == nil {
		return nil, nil
	}
	switch {
	case n.Role.IsTextField() || n.Role == RoleSpinButton || n.Role == RoleComboBox && n.States.Has(StateEditable):
		r := []rune(n.Value)
		return r, []Segment{{0, len(r), 0, false}}
	case n.Role == RoleLineBreak:
		return []rune{'\n'}, []Segment{{0, 1, 0, false}}
	case n.Role.IsText():
		r := []rune(n.Name)
		return r, []Segment{{0, len(r), 0, false}}
	}
	var out []rune
	var segs []Segment
	for _, cid := range n.Children {
		c := v.Node(cid)
		if c == nil {
			continue
		}
		start := len(out)
		if len(out) >= maxHypertext {
			break
		}
		switch {
		case c.Role == RoleLineBreak:
			out = append(out, '\n')
			segs = append(segs, Segment{start, len(out), cid, false})
		case c.Role.IsText():
			out = append(out, []rune(c.Name)...)
			segs = append(segs, Segment{start, len(out), cid, false})
		default:
			out = append(out, EmbeddedChar)
			segs = append(segs, Segment{start, len(out), cid, true})
		}
	}
	if n.ChildTree != 0 {
		out = append(out, EmbeddedChar)
		segs = append(segs, Segment{len(out) - 1, len(out), 0, true})
	}
	return out, segs
}

// ExposedObject returns the object a text position belongs to on
// platforms that fold text leaves into their parent, and the offset in
// that object's hypertext.
func (v View) ExposedObject(p Position) (NodeID, int) {
	n := v.Node(p.Node)
	if n == nil {
		return 0, 0
	}
	if !n.Role.IsText() {
		return p.Node, p.Offset
	}
	par := v.Node(n.Parent)
	if par == nil {
		return p.Node, p.Offset
	}
	_, segs := v.Hypertext(par)
	if len(segs) == 1 && segs[0].Child == 0 && !segs[0].Embedded {
		// the parent's text is its own value (a text field): the leaf
		// mirrors it
		off := p.Offset
		if off > segs[0].End {
			off = segs[0].End
		}
		return n.Parent, off
	}
	for _, s := range segs {
		if s.Child == p.Node {
			off := s.Start + p.Offset
			if off > s.End {
				off = s.End
			}
			return n.Parent, off
		}
	}
	return n.Parent, 0
}

// LeafAt maps an offset in n's hypertext back to a text position in a
// text leaf (or n itself), for setting the caret.
func (v View) LeafAt(n *Node, off int) Position {
	if n == nil {
		return Position{}
	}
	_, segs := v.Hypertext(n)
	for _, s := range segs {
		if off >= s.Start && off < s.End || off == s.End && !s.Embedded {
			if s.Child == 0 || s.Embedded {
				if s.Embedded && s.Child != 0 {
					return Position{s.Child, 0}
				}
				return Position{n.ID, off}
			}
			return Position{s.Child, off - s.Start}
		}
	}
	return Position{n.ID, off}
}

// Boundary is a text unit for platform text queries.
type Boundary uint8

const (
	BoundaryChar Boundary = iota
	BoundaryWordStart
	BoundaryWordEnd
	BoundarySentenceStart
	BoundarySentenceEnd
	BoundaryLineStart
	BoundaryLineEnd
	BoundaryParagraph
)

func isWordRune(r rune) bool {
	return unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' || r == '\'' || r == '\u2019'
}

// TextAt returns the [start, end) range of the unit containing off in
// text. Lines are approximated by paragraph breaks ('\n') and embedded
// objects, since line layout is not part of the model.
func TextAt(text []rune, off int, b Boundary) (int, int) {
	n := len(text)
	if off < 0 {
		off = 0
	}
	if off > n {
		off = n
	}
	switch b {
	case BoundaryChar:
		if off >= n {
			return n, n
		}
		return off, off + 1
	case BoundaryWordStart, BoundaryWordEnd:
		if off < n && text[off] == EmbeddedChar {
			return off, off + 1 // an embedded object is a unit of its own
		}
		// word with its trailing spaces (WordStart, ATK semantics)
		s := off
		for s > 0 && isWordRune(text[s-1]) {
			s--
		}
		if s == off && off < n && !isWordRune(text[off]) {
			// in whitespace: belongs to the preceding word (not across an
			// embedded object)
			for s > 0 && !isWordRune(text[s-1]) && text[s-1] != EmbeddedChar {
				s--
			}
			for s > 0 && isWordRune(text[s-1]) {
				s--
			}
		}
		e := off
		for e < n && isWordRune(text[e]) {
			e++
		}
		for e < n && !isWordRune(text[e]) && text[e] != EmbeddedChar {
			e++
		}
		if e == s && e < n {
			e++
		}
		return s, e
	case BoundarySentenceStart, BoundarySentenceEnd:
		s := off
		for s > 0 && !isSentenceEnd(text, s-1) {
			s--
		}
		for s < off && text[s] == ' ' { // spaces end the previous sentence
			s++
		}
		e := off
		for e < n && !isSentenceEnd(text, e) {
			e++
		}
		for e < n && (text[e] == ' ' || isSentenceEnd(text, e)) {
			e++
		}
		return s, e
	default: // lines, paragraphs
		s := off
		for s > 0 && text[s-1] != '\n' {
			s--
		}
		e := off
		for e < n && text[e] != '\n' {
			e++
		}
		if e < n {
			e++ // include the newline
		}
		return s, e
	}
}

func isSentenceEnd(text []rune, i int) bool {
	switch text[i] {
	case '.', '!', '?', '\n':
		return i+1 >= len(text) || text[i+1] == ' ' || text[i+1] == '\n'
	}
	return false
}
