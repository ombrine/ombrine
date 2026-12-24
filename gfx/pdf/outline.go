package pdf

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Document outline (bookmarks), e.g. from the headings of a printed page.

// Outline limits.
const (
	maxOutlineItems = 10000
	maxOutlineTitle = 512 // bytes
	maxOutlineLevel = 16
)

// OutlineItem is an entry of the document outline.
type OutlineItem struct {
	Title string
	// Level nests the entry: 1 is the top level; an entry is a child of
	// the closest previous entry with a smaller level.
	Level int
	// Page is the 0-based page index and Y the target's distance from the
	// page top in CSS px.
	Page int
	Y    float64
}

type outlineNode struct {
	item     OutlineItem
	ref      ref
	parent   *outlineNode
	children []*outlineNode
	idx      int // in parent.children
}

// SetOutline sets the document outline written by Close (replacing an
// earlier one). Entries on pages that do not exist when the document is
// closed are dropped with their children; titles are cut to 512 bytes;
// at most 10000 entries are kept.
func (d *Document) SetOutline(items []OutlineItem) {
	if len(items) > maxOutlineItems {
		items = items[:maxOutlineItems]
	}
	d.outline = append(d.outline[:0], items...)
}

// cleanOutlineTitle collapses white space, drops control characters and
// limits the length of an outline title.
func cleanOutlineTitle(s string) string {
	if len(s) > 4*maxOutlineTitle {
		s = s[:4*maxOutlineTitle]
	}
	s = strings.ToValidUTF8(s, "")
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0) {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxOutlineTitle {
		cut := maxOutlineTitle
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + "…"
	}
	return s
}

// writeOutline writes the outline objects and returns the outline
// dictionary's reference (0 when there is no outline).
func (d *Document) writeOutline() ref {
	if len(d.outline) == 0 || len(d.pages) == 0 {
		return 0
	}
	root := &outlineNode{item: OutlineItem{Level: 0}}
	stack := []*outlineNode{root}
	n := 0
	for _, it := range d.outline {
		if it.Page < 0 || it.Page >= len(d.pages) {
			continue
		}
		it.Title = cleanOutlineTitle(it.Title)
		if it.Title == "" {
			continue
		}
		it.Level = max(1, min(it.Level, maxOutlineLevel))
		for len(stack) > 1 && stack[len(stack)-1].item.Level >= it.Level {
			stack = stack[:len(stack)-1]
		}
		par := stack[len(stack)-1]
		nd := &outlineNode{item: it, parent: par, idx: len(par.children)}
		par.children = append(par.children, nd)
		stack = append(stack, nd)
		n++
	}
	if n == 0 {
		return 0
	}
	// allocate in document order (iteratively: depth is bounded by
	// maxOutlineLevel, the count by maxOutlineItems)
	root.ref = d.alloc()
	var all []*outlineNode
	var walk func(nd *outlineNode)
	walk = func(nd *outlineNode) {
		for _, c := range nd.children {
			c.ref = d.alloc()
			all = append(all, c)
			walk(c)
		}
	}
	walk(root)
	count := func(nd *outlineNode) int {
		// every entry is open: Count is the number of descendants
		k := 0
		var rec func(*outlineNode)
		rec = func(x *outlineNode) {
			for _, c := range x.children {
				k++
				rec(c)
			}
		}
		rec(nd)
		return k
	}
	for _, nd := range all {
		par := nd.parent
		var b strings.Builder
		b.WriteString("<</Title")
		b.WriteString(pdfString(nd.item.Title))
		fmt.Fprintf(&b, "/Parent %s", par.ref)
		if i := nd.idx; i > 0 {
			fmt.Fprintf(&b, "/Prev %s", par.children[i-1].ref)
		}
		if i := nd.idx; i+1 < len(par.children) {
			fmt.Fprintf(&b, "/Next %s", par.children[i+1].ref)
		}
		if len(nd.children) > 0 {
			fmt.Fprintf(&b, "/First %s/Last %s/Count %d", nd.children[0].ref, nd.children[len(nd.children)-1].ref, count(nd))
		}
		h := d.pageSize[nd.item.Page][1]
		y := h - num(nd.item.Y)*pxToPt
		y = max(0, min(y, h))
		fmt.Fprintf(&b, "/Dest[%s/XYZ 0 %s null]>>", d.pages[nd.item.Page], fnum(y))
		d.writeObj(nd.ref, b.String())
	}
	d.writeObj(root.ref, fmt.Sprintf("<</Type/Outlines/First %s/Last %s/Count %d>>",
		root.children[0].ref, root.children[len(root.children)-1].ref, count(root)))
	return root.ref
}
