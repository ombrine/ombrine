package atspi

import (
	"unicode/utf8"

	"browser/a11y"
	"browser/internal/geom"
	"browser/platform/internal/dbus"
)

// AT-SPI text boundary types (GetTextAtOffset) and granularities
// (GetStringAtOffset).
const (
	tbChar = iota
	tbWordStart
	tbWordEnd
	tbSentenceStart
	tbSentenceEnd
	tbLineStart
	tbLineEnd
)

const (
	granChar = iota
	granWord
	granSentence
	granLine
	granParagraph
)

// bounds on geometric line computation
const (
	maxLineText     = 50000 // runes
	maxLineSegments = 512
	maxLineCache    = 256
)

type lineKey struct {
	tree a11y.TreeID
	node a11y.NodeID
}

// lineInfo caches the visual line starts of an object's hypertext.
type lineInfo struct {
	gen    uint64
	starts []int // ascending, starts[0] == 0
}

// snapshot is a copy of what the out-of-lock handlers need.
type snapshot struct {
	n     a11y.Node
	text  []rune
	segs  []a11y.Segment
	kids  map[a11y.NodeID]a11y.Node // embedded children (bounds)
	gen   uint64
	doc   a11y.DocState
	toWin func(geom.Rect) geom.Rect
	from  func(x, y float64) (float64, float64)
}

func (b *Bridge) snap(mr *a11y.Mirror, o obj) (*snapshot, bool) {
	var s *snapshot
	mr.Read(func(v a11y.View) {
		n := v.Node(o.node)
		if n == nil {
			return
		}
		s = &snapshot{n: *n, gen: v.Generation(), doc: v.Doc(), kids: map[a11y.NodeID]a11y.Node{}}
		s.text, s.segs = v.Hypertext(n)
		for _, sg := range s.segs {
			if sg.Embedded && sg.Child != 0 {
				if c := v.Node(sg.Child); c != nil {
					s.kids[sg.Child] = *c
				}
			}
		}
	})
	if s == nil {
		return nil, false
	}
	// coordinate mapping without the lock (the mirror's own methods lock)
	s.toWin = mr.ToWindow
	s.from = mr.FromWindow
	return s, true
}

// serveOutside handles calls that act on the page or query its
// geometry, without holding the mirror's lock.
func (b *Bridge) serveOutside(mr *a11y.Mirror, o obj, m *dbus.Message) (dbus.Signature, []any, error, bool) {
	do := func(a a11y.Action) (dbus.Signature, []any, error, bool) {
		a.Node = o.node
		return "b", []any{mr.Do(a)}, nil, true
	}
	switch m.Interface {
	case ifAction:
		if m.Member != "DoAction" {
			return "", nil, nil, false
		}
		s, ok := b.snap(mr, o)
		if !ok {
			return "", nil, errUnknownObject(), true
		}
		i, ok := argInt(m, 0)
		acts := actionList(&s.n)
		if !ok || i < 0 || i >= len(acts) {
			return "b", []any{false}, nil, true
		}
		if acts[i].name == "showContextMenu" {
			return do(a11y.Action{Kind: a11y.DoShowContextMenu})
		}
		return do(a11y.Action{Kind: a11y.DoDefault})
	case ifComponent:
		switch m.Member {
		case "GrabFocus":
			return do(a11y.Action{Kind: a11y.DoFocus})
		case "ScrollTo":
			return do(a11y.Action{Kind: a11y.DoScrollIntoView})
		case "ScrollToPoint":
			c, _ := argInt(m, 0)
			x, ok1 := argInt(m, 1)
			y, ok2 := argInt(m, 2)
			if !ok1 || !ok2 {
				return "b", []any{false}, nil, true
			}
			ox, oy := b.screenOrigin(c)
			return do(a11y.Action{Kind: a11y.DoScrollToPoint, Start: x - int(ox), End: y - int(oy)})
		case "GetAccessibleAtPoint":
			x, ok1 := argInt(m, 0)
			y, ok2 := argInt(m, 1)
			c, _ := argInt(m, 2)
			if !ok1 || !ok2 {
				return "(so)", []any{b.nullRef()}, nil, true
			}
			ox, oy := b.screenOrigin(c)
			hit, ok := b.hitTest(o, float64(x)-ox, float64(y)-oy)
			if !ok {
				return "(so)", []any{b.nullRef()}, nil, true
			}
			return "(so)", []any{b.ref(hit)}, nil, true
		}
	case ifEditableText:
		s, ok := b.snap(mr, o)
		if !ok {
			return "", nil, errUnknownObject(), true
		}
		if !s.n.States.Has(a11y.StateEditable) {
			return "b", []any{false}, nil, true
		}
		switch m.Member {
		case "SetTextContents":
			t, _ := argString(m, 0)
			return do(a11y.Action{Kind: a11y.DoSetValue, Str: clip(t, maxTextReply)})
		case "InsertText":
			pos, ok1 := argInt(m, 0)
			t, ok2 := argString(m, 1)
			ln, _ := argInt(m, 2)
			if !ok1 || !ok2 {
				return "b", []any{false}, nil, true
			}
			r := []rune(clip(t, maxTextReply))
			if ln >= 0 && ln < len(r) {
				r = r[:ln]
			}
			pos = clampInt(pos, 0, len(s.text))
			return b.replace(mr, s, pos, pos, string(r))
		case "DeleteText", "CutText":
			st, ok1 := argInt(m, 0)
			en, ok2 := argInt(m, 1)
			if !ok1 || !ok2 {
				return "b", []any{false}, nil, true
			}
			st, en = textRange(st, en, len(s.text))
			return b.replace(mr, s, st, en, "")
		case "CopyText":
			return "", nil, nil, true
		case "PasteText":
			return "b", []any{false}, nil, true
		}
	case ifValue:
		return "", nil, nil, false
	case ifSelection:
		switch m.Member {
		case "SelectChild":
			i, ok := argInt(m, 0)
			if !ok {
				return "b", []any{false}, nil, true
			}
			var target obj
			found := false
			mr.Read(func(v a11y.View) {
				if n := v.Node(o.node); n != nil {
					kids := exposedChildren(b, v, o.tree, n)
					if i >= 0 && i < len(kids) && kids[i].tree == o.tree {
						target, found = kids[i], true
					}
				}
			})
			if !found {
				return "b", []any{false}, nil, true
			}
			return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoSelect, Node: target.node})}, nil, true
		}
	case ifText:
		return b.textOutside(mr, o, m)
	}
	return "", nil, nil, false
}

// replace edits [st, en) of an editable object's hypertext.
func (b *Bridge) replace(mr *a11y.Mirror, s *snapshot, st, en int, text string) (dbus.Signature, []any, error, bool) {
	if s.n.Role.IsTextField() || s.n.Role == a11y.RoleSpinButton || s.n.Role == a11y.RoleComboBox {
		return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoReplaceText, Node: s.n.ID, Start: st, End: en, Str: text})}, nil, true
	}
	// contenteditable: only within one text leaf
	ps, pe := leafAt(s, st), leafAt(s, en)
	if ps.Node == 0 || ps.Node != pe.Node {
		return "b", []any{false}, nil, true
	}
	return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoReplaceText, Node: ps.Node, Start: ps.Offset, End: pe.Offset, Str: text})}, nil, true
}

// leafAt maps a hypertext offset to a text leaf position (a snapshot
// version of View.LeafAt).
func leafAt(s *snapshot, off int) a11y.Position {
	for _, sg := range s.segs {
		if off >= sg.Start && off < sg.End || off == sg.End && !sg.Embedded {
			if sg.Child == 0 {
				return a11y.Position{Node: s.n.ID, Offset: off}
			}
			if sg.Embedded {
				return a11y.Position{Node: sg.Child}
			}
			return a11y.Position{Node: sg.Child, Offset: off - sg.Start}
		}
	}
	return a11y.Position{Node: s.n.ID, Offset: off}
}

func clampInt(v, lo, hi int) int {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

// clampRange clamps [st, en) to [0, n]; en -1 means the end.
func clampRange(st, en, n int) (int, int) {
	if en < 0 || en > n {
		en = n
	}
	st = clampInt(st, 0, n)
	if st > en {
		st, en = en, st
	}
	return st, en
}

// textRange is clampRange for GetText/DeleteText: a reversed range is
// empty (not swapped: DeleteText(5, 2) must not delete [2, 5)).
func textRange(st, en, n int) (int, int) {
	if en < 0 || en > n {
		en = n
	}
	st = clampInt(st, 0, n)
	if st > en {
		st = en
	}
	return st, en
}

// textOut converts text for a D-Bus reply: NUL (not allowed in D-Bus
// strings) becomes U+FFFD, keeping character offsets.
func textOut(r []rune) string {
	for i, c := range r {
		if c == 0 {
			r2 := append([]rune(nil), r...)
			for j := i; j < len(r2); j++ {
				if r2[j] == 0 {
					r2[j] = utf8.RuneError
				}
			}
			return string(r2)
		}
	}
	return string(r)
}

// textOutside serves the Text interface.
func (b *Bridge) textOutside(mr *a11y.Mirror, o obj, m *dbus.Message) (dbus.Signature, []any, error, bool) {
	s, ok := b.snap(mr, o)
	if !ok {
		return "", nil, errUnknownObject(), true
	}
	n := len(s.text)
	switch m.Member {
	case "GetText":
		st, _ := argInt(m, 0)
		en, ok := argInt(m, 1)
		if !ok {
			en = -1
		}
		st, en = textRange(st, en, n)
		return "s", []any{textOut(s.text[st:en])}, nil, true
	case "GetCharacterAtOffset":
		off, ok := argInt(m, 0)
		if !ok || off < 0 || off >= n {
			return "i", []any{int32(0)}, nil, true
		}
		return "i", []any{int32(s.text[off])}, nil, true
	case "GetTextAtOffset", "GetTextBeforeOffset", "GetTextAfterOffset":
		off, ok1 := argInt(m, 0)
		bt, ok2 := argInt(m, 1)
		if !ok1 || !ok2 {
			return "sii", []any{"", int32(0), int32(0)}, nil, true
		}
		st, en := b.unitAt(mr, o, s, clampInt(off, 0, n), bt)
		switch m.Member {
		case "GetTextBeforeOffset":
			if st <= 0 {
				st, en = 0, 0
			} else {
				st, en = b.unitAt(mr, o, s, st-1, bt)
			}
		case "GetTextAfterOffset":
			if en >= n {
				st, en = n, n
			} else {
				st, en = b.unitAt(mr, o, s, en, bt)
			}
		}
		return "sii", []any{textOut(s.text[st:en]), int32(st), int32(en)}, nil, true
	case "GetStringAtOffset":
		off, ok1 := argInt(m, 0)
		g, ok2 := argInt(m, 1)
		if !ok1 || !ok2 {
			return "sii", []any{"", int32(0), int32(0)}, nil, true
		}
		bt := tbChar
		switch g {
		case granWord:
			bt = tbWordStart
		case granSentence:
			bt = tbSentenceStart
		case granLine:
			bt = tbLineStart
		case granParagraph:
			bt = -1
		}
		st, en := b.unitAt(mr, o, s, clampInt(off, 0, n), bt)
		return "sii", []any{textOut(s.text[st:en]), int32(st), int32(en)}, nil, true
	case "SetCaretOffset":
		off, ok := argInt(m, 0)
		if !ok {
			return "b", []any{false}, nil, true
		}
		p := leafAt(s, clampInt(off, 0, n))
		return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoSetCaret, Node: p.Node, Start: p.Offset})}, nil, true
	case "GetNSelections":
		if _, _, ok := selectionIn(mr, s); ok {
			return "i", []any{int32(1)}, nil, true
		}
		return "i", []any{int32(0)}, nil, true
	case "GetSelection":
		i, _ := argInt(m, 0)
		if st, en, ok := selectionIn(mr, s); ok && i == 0 {
			return "ii", []any{int32(st), int32(en)}, nil, true
		}
		return "ii", []any{int32(0), int32(0)}, nil, true
	case "AddSelection", "SetSelection":
		k := 0
		if m.Member == "SetSelection" {
			k = 1
		}
		st, ok1 := argInt(m, k)
		en, ok2 := argInt(m, k+1)
		if !ok1 || !ok2 {
			return "b", []any{false}, nil, true
		}
		st, en = clampRange(st, en, n)
		if s.n.Role.IsTextField() || s.n.Role == a11y.RoleSpinButton {
			return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoSetSelection, Node: s.n.ID, Start: st, End: en})}, nil, true
		}
		ps, pe := leafAt(s, st), leafAt(s, en)
		if ps.Node != pe.Node {
			// across leaves: the model's action takes one node; select
			// to the end of the first leaf
			pe = a11y.Position{Node: ps.Node, Offset: 1 << 30}
		}
		return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoSetSelection, Node: ps.Node, Start: ps.Offset, End: pe.Offset})}, nil, true
	case "RemoveSelection":
		if c := s.doc.Caret; c.Node != 0 {
			return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoSetCaret, Node: c.Node, Start: c.Offset})}, nil, true
		}
		return "b", []any{false}, nil, true
	case "GetAttributes", "GetAttributeRun":
		off, _ := argInt(m, 0)
		st, en := 0, n
		off = clampInt(off, 0, n)
		for _, sg := range s.segs {
			if off >= sg.Start && off < sg.End {
				st, en = sg.Start, sg.End
				break
			}
		}
		return "a{ss}ii", []any{map[string]string{}, int32(st), int32(en)}, nil, true
	case "GetAttributeValue":
		return "s", []any{""}, nil, true
	case "GetDefaultAttributes", "GetDefaultAttributeSet":
		return "a{ss}", []any{map[string]string{}}, nil, true
	case "GetCharacterExtents":
		off, ok := argInt(m, 0)
		c, _ := argInt(m, 1)
		if !ok || off < 0 || off >= n {
			return "iiii", []any{int32(0), int32(0), int32(0), int32(0)}, nil, true
		}
		r := b.rangeRect(mr, s, off, off+1)
		r = b.toCoord(o, s, r, c)
		return "iiii", rectBody(r), nil, true
	case "GetRangeExtents":
		st, ok1 := argInt(m, 0)
		en, ok2 := argInt(m, 1)
		c, _ := argInt(m, 2)
		if !ok1 || !ok2 {
			return "iiii", []any{int32(0), int32(0), int32(0), int32(0)}, nil, true
		}
		st, en = clampRange(st, en, n)
		r := b.toCoord(o, s, b.rangeRect(mr, s, st, en), c)
		return "iiii", rectBody(r), nil, true
	case "GetOffsetAtPoint":
		x, ok1 := argInt(m, 0)
		y, ok2 := argInt(m, 1)
		c, _ := argInt(m, 2)
		if !ok1 || !ok2 {
			return "i", []any{int32(-1)}, nil, true
		}
		ox, oy := b.screenOrigin(c)
		return "i", []any{int32(b.offsetAt(mr, s, float64(x)-ox, float64(y)-oy))}, nil, true
	case "GetBoundedRanges":
		return "a(iisv)", []any{[]any{}}, nil, true
	case "ScrollSubstringTo", "ScrollSubstringToPoint":
		st, _ := argInt(m, 0)
		p := leafAt(s, clampInt(st, 0, n))
		return "b", []any{mr.Do(a11y.Action{Kind: a11y.DoScrollIntoView, Node: p.Node})}, nil, true
	}
	return "", nil, nil, false
}

// selectionIn returns the text selection inside the object, if any.
func selectionIn(mr *a11y.Mirror, s *snapshot) (int, int, bool) {
	if s.n.Role.IsTextField() || s.n.Role == a11y.RoleSpinButton {
		if s.n.SelStart != s.n.SelEnd && s.n.SelStart >= 0 {
			st, en := clampRange(int(s.n.SelStart), int(s.n.SelEnd), len(s.text))
			return st, en, st != en
		}
		return 0, 0, false
	}
	a, f := s.doc.SelAnchor, s.doc.SelFocus
	if a.Node == 0 || f.Node == 0 || a == f {
		return 0, 0, false
	}
	var ao, fo int
	var an, fn a11y.NodeID
	mr.Read(func(v a11y.View) {
		an, ao = v.ExposedObject(a)
		fn, fo = v.ExposedObject(f)
	})
	n := len(s.text)
	switch {
	case an == s.n.ID && fn == s.n.ID:
		st, en := clampRange(ao, fo, n)
		return st, en, st != en
	case an == s.n.ID:
		// the selection starts or ends here and continues elsewhere
		return clampInt(ao, 0, n), n, ao < n
	case fn == s.n.ID:
		return clampInt(fo, 0, n), n, fo < n
	}
	return 0, 0, false
}

// unitAt is the [start, end) of the text unit at off (bt: an AT-SPI
// boundary type, -1 for paragraphs). Lines come from the layout when the
// page answers geometry queries.
func (b *Bridge) unitAt(mr *a11y.Mirror, o obj, s *snapshot, off, bt int) (int, int) {
	switch bt {
	case tbChar:
		return a11y.TextAt(s.text, off, a11y.BoundaryChar)
	case tbWordStart, tbWordEnd:
		return a11y.TextAt(s.text, off, a11y.BoundaryWordStart)
	case tbSentenceStart, tbSentenceEnd:
		return a11y.TextAt(s.text, off, a11y.BoundarySentenceStart)
	case tbLineStart, tbLineEnd:
		if starts := b.lineStarts(mr, o, s); len(starts) > 0 {
			st, en := 0, len(s.text)
			for i, ls := range starts {
				if ls <= off {
					st = ls
					if i+1 < len(starts) {
						en = starts[i+1]
					} else {
						en = len(s.text)
					}
				}
			}
			if off == len(s.text) && st == en && len(starts) > 1 {
				// at the very end: the last line
				st = starts[len(starts)-1]
			}
			return st, en
		}
		return a11y.TextAt(s.text, off, a11y.BoundaryLineStart)
	}
	return a11y.TextAt(s.text, off, a11y.BoundaryParagraph)
}

// lineStarts computes (and caches) the visual line starts of an object's
// hypertext from per-character geometry.
func (b *Bridge) lineStarts(mr *a11y.Mirror, o obj, s *snapshot) []int {
	q := mr.Querier()
	if q == nil || len(s.text) == 0 || len(s.text) > maxLineText || len(s.segs) > maxLineSegments {
		return nil
	}
	k := lineKey{o.tree, o.node}
	b.mu.Lock()
	if li := b.lines[k]; li != nil && li.gen == s.gen {
		b.mu.Unlock()
		return li.starts
	}
	b.mu.Unlock()
	rects := b.charRects(q, s)
	if rects == nil {
		return nil
	}
	starts := []int{0}
	var line geom.Rect
	have := false
	for i, r := range rects {
		if i > 0 && s.text[i-1] == '\n' {
			starts = append(starts, i)
			line, have = r, !r.Empty()
			continue
		}
		if r.Empty() {
			continue
		}
		if !have {
			line, have = r, true
			continue
		}
		mid := (r.Min.Y + r.Max.Y) / 2
		if mid > line.Max.Y || mid < line.Min.Y && r.Max.Y <= line.Min.Y {
			if starts[len(starts)-1] != i {
				starts = append(starts, i)
			}
			line = r
			continue
		}
		line = line.Union(r)
	}
	b.mu.Lock()
	if len(b.lines) >= maxLineCache {
		b.lines = map[lineKey]*lineInfo{}
	}
	b.lines[k] = &lineInfo{gen: s.gen, starts: starts}
	b.mu.Unlock()
	return starts
}

// charRects returns one rectangle (tree coordinates) per hypertext rune;
// nil when the page does not answer.
func (b *Bridge) charRects(q a11y.TextQuerier, s *snapshot) []geom.Rect {
	out := make([]geom.Rect, len(s.text))
	got := false
	for _, sg := range s.segs {
		if sg.End > len(out) || sg.Start < 0 || sg.Start >= sg.End {
			continue
		}
		switch {
		case sg.Embedded:
			if c, ok := s.kids[sg.Child]; ok {
				out[sg.Start] = c.Bounds
			}
		default:
			id := sg.Child
			if id == 0 {
				id = s.n.ID
			}
			rs := q.CharRects(id, 0, sg.End-sg.Start)
			if len(rs) == 0 {
				continue
			}
			got = true
			for i := 0; i < len(rs) && sg.Start+i < sg.End; i++ {
				out[sg.Start+i] = rs[i]
			}
		}
	}
	if !got {
		return nil
	}
	return out
}

// rangeRect is the union of the rectangles of [st, en) (tree
// coordinates), falling back to the object's bounds.
func (b *Bridge) rangeRect(mr *a11y.Mirror, s *snapshot, st, en int) geom.Rect {
	q := mr.Querier()
	var u geom.Rect
	if q != nil && en > st {
		for _, sg := range s.segs {
			a, z := max(st, sg.Start), min(en, sg.End)
			if a >= z {
				continue
			}
			if sg.Embedded {
				if c, ok := s.kids[sg.Child]; ok {
					u = unionRect(u, c.Bounds)
				}
				continue
			}
			id := sg.Child
			if id == 0 {
				id = s.n.ID
			}
			for _, r := range q.CharRects(id, a-sg.Start, z-sg.Start) {
				u = unionRect(u, r)
			}
		}
	}
	if u.Empty() {
		return s.n.Bounds
	}
	return u
}

func unionRect(a, b geom.Rect) geom.Rect {
	if a.Empty() {
		return b
	}
	if b.Empty() {
		return a
	}
	return a.Union(b)
}

// toCoord maps a tree rectangle to the requested coordinate type.
func (b *Bridge) toCoord(o obj, s *snapshot, r geom.Rect, coord int) geom.Rect {
	w := s.toWin(r)
	if coord == 2 {
		pb := s.toWin(s.n.Bounds)
		return w.Translate(-pb.Min.X, -pb.Min.Y)
	}
	ox, oy := b.screenOrigin(coord)
	return w.Translate(ox, oy)
}

// offsetAt returns the hypertext offset at a window point (-1: none).
func (b *Bridge) offsetAt(mr *a11y.Mirror, s *snapshot, wx, wy float64) int {
	q := mr.Querier()
	if q == nil {
		return -1
	}
	tx, ty := s.from(wx, wy)
	p := geom.Pt(tx, ty)
	for i, sg := range s.segs {
		if i >= maxLineSegments {
			break
		}
		if sg.Embedded {
			if c, ok := s.kids[sg.Child]; ok && c.Bounds.Contains(p) {
				return sg.Start
			}
			continue
		}
		id := sg.Child
		if id == 0 {
			id = s.n.ID
		}
		rs := q.CharRects(id, 0, sg.End-sg.Start)
		for j, r := range rs {
			if r.Contains(p) {
				return sg.Start + j
			}
		}
	}
	return -1
}

// hitTest returns the deepest object under a window point, starting from
// o (bounded walk, following grafted trees).
func (b *Bridge) hitTest(o obj, wx, wy float64) (obj, bool) {
	cur := o
	var last obj
	found := false
	pt := geom.Pt(wx, wy)
	for depth := 0; depth < 256; depth++ {
		mr := b.hub.Tree(cur.tree)
		if mr == nil {
			break
		}
		var next obj
		have, in := false, false
		mr.Read(func(v a11y.View) {
			n := v.Node(cur.node)
			if n == nil {
				return
			}
			if !v.ToWindow(n.Bounds).Contains(pt) && !(n.Role == a11y.RoleWindow && n.Parent == 0) {
				return
			}
			in = true
			kids := exposedChildren(b, v, cur.tree, n)
			// last child first: later siblings paint on top
			for i := len(kids) - 1; i >= 0 && i >= len(kids)-4096; i-- {
				k := kids[i]
				if k.tree != cur.tree {
					next, have = k, true // checked in its own tree
					break
				}
				if c := v.Node(k.node); c != nil && v.ToWindow(c.Bounds).Contains(pt) {
					next, have = k, true
					break
				}
			}
		})
		if !in {
			break
		}
		last, found = cur, true
		if !have {
			break
		}
		cur = next
	}
	return last, found
}
