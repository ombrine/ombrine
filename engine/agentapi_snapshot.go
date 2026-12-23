package engine

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/dom"
	"browser/internal/geom"
)

// Accessibility snapshot for agents: a compact YAML-like outline of the
// page's accessibility tree (frames included) with refs, in the format
// of DESIGN section 4 (Playwright MCP-like):
//
//	- document "Example Domain" [ref=e1]
//	  - heading "Example Domain" [level=1] [ref=e2]
//	  - paragraph [ref=e3]:
//	    - text: This domain is for use in illustrative examples.
//	    - link "More information..." [ref=e4] [url=https://www.iana.org/domains/example]
//	  - textbox "Search" [ref=e5]: current value
//
// The tree comes from a11y/axtree (which bounds nodes and depth and
// excludes hidden content); unnamed generic containers and inline
// formatting roles are dropped with their children hoisted (unless All),
// adjacent text is merged, and text equal to its parent's name is
// folded into the parent.

// AgentSnapshotOptions selects what AgentSnapshot outputs.
type AgentSnapshotOptions struct {
	Root         *dom.Node // nil: whole page (frames included)
	MaxNodes     int       // default 4000, max 20000
	MaxText      int       // per name/value/text, default 160 runes ("…" when cut)
	ViewportOnly bool      // only nodes whose bounds intersect the viewport (and their ancestors)
	All          bool      // keep generic/ignored containers (default: drop unnamed generic nodes, hoisting children)
}

// AgentSnapshot is the result of Doc.AgentSnapshot.
type AgentSnapshot struct {
	Text      string // the outline
	Nodes     int    // nodes (lines) in Text
	Truncated bool
}

// agentSnapMaxDepth bounds the outline's recursion (axtree's own depth
// cap is 512 per document).
const agentSnapMaxDepth = 1024

// snode is a node of the outline being built.
type snode struct {
	n      *a11y.Node // nil for text
	dn     *dom.Node
	kids   []*snode
	text   string // text nodes: the (merged) text
	bounds geom.Rect
	keep   bool // ViewportOnly filter
}

func (s *snode) isText() bool { return s.n == nil }

// AgentSnapshot returns the accessibility outline of the page (or of
// o.Root's subtree). Refs of the nodes output are assigned (AgentRef).
func (d *Doc) AgentSnapshot(o AgentSnapshotOptions) (res AgentSnapshot) {
	defer agentQuiet()
	if d.ds == nil {
		return AgentSnapshot{}
	}
	if o.MaxNodes <= 0 {
		o.MaxNodes = 4000
	}
	o.MaxNodes = min(o.MaxNodes, 20000)
	if o.MaxText <= 0 {
		o.MaxText = 160
	}
	o.MaxText = min(o.MaxText, 10000)
	if agentInternal(d.ds) {
		return AgentSnapshot{Text: "- document [internal page]\n", Nodes: 1}
	}
	t := d.agentTreeFresh(true)
	if t == nil {
		return AgentSnapshot{}
	}
	tops := agentBuildSnodes(t.Walk, o.Root)
	b := &snapBuilder{o: o}
	var roots []*snode
	for _, s := range tops {
		roots = append(roots, b.transform(s, 0)...)
	}
	if o.ViewportOnly {
		vp := d.ds.viewport()
		view := geom.RectXYWH(d.ds.scrollX, d.ds.scrollY, vp.W, vp.H)
		kept := roots[:0]
		for _, r := range roots {
			if agentMarkVisible(r, view, 0) {
				kept = append(kept, r)
			}
		}
		roots = kept
	}
	return b.emit(d, roots)
}

// agentBuildSnodes builds the outline tree from an axtree walk: the
// whole tree, or the subtrees at root (the node's own entry, else the
// topmost entries of its descendants when the accessibility tree
// ignores root itself).
func agentBuildSnodes(walk func(func(n *a11y.Node, dn *dom.Node, depth int) bool), root *dom.Node) []*snode {
	var tops []*snode
	var stack []*snode // stack[i]: the open node at relative depth i
	base := -1         // depth of the current subtree's top (root mode)
	walk(func(n *a11y.Node, dn *dom.Node, depth int) bool {
		if depth > agentSnapMaxDepth {
			return false
		}
		if n.States.Has(a11y.StateInvisible) || n.Role == a11y.RoleListMarker {
			return false
		}
		if root != nil {
			if base >= 0 && depth <= base {
				base = -1
			}
			if base < 0 {
				if dn == nil || !(dn == root || root.IsInclusiveAncestorOf(dn)) {
					return true
				}
				base = depth
				stack = stack[:0]
			}
			depth -= base
		}
		s := &snode{n: n, dn: dn, bounds: n.Bounds}
		if n.Role.IsText() {
			s.n = nil
			if n.Role == a11y.RoleLineBreak {
				s.text = "\n"
			} else {
				s.text = n.Name
			}
		}
		if depth > len(stack) {
			depth = len(stack) // (never happens: Walk is depth-first)
		}
		stack = stack[:depth]
		if depth == 0 {
			tops = append(tops, s)
		} else {
			p := stack[depth-1]
			p.kids = append(p.kids, s)
		}
		stack = append(stack, s)
		return true
	})
	return tops
}

type snapBuilder struct {
	o AgentSnapshotOptions
}

// agentHoisted reports roles whose nodes are dropped (children hoisted)
// by default: inline formatting and layout-only roles, and Chromium's
// internal roles that carry nothing an agent needs.
func agentHoisted(r a11y.Role) bool {
	switch r {
	case a11y.RoleEmphasis, a11y.RoleStrong, a11y.RoleMark, a11y.RoleCode, a11y.RoleDeletion,
		a11y.RoleInsertion, a11y.RoleSubscript, a11y.RoleSuperscript, a11y.RoleAbbr, a11y.RoleTime,
		a11y.RoleLabelText, a11y.RolePre, a11y.RoleSection, a11y.RoleRuby, a11y.RoleRubyAnnotation,
		a11y.RoleLayoutTable, a11y.RoleLayoutTableRow, a11y.RoleLayoutTableCell, a11y.RoleMenuListPopup:
		return true
	}
	return false
}

// transform applies the outline rules to s and returns its replacement
// (s itself, or its hoisted children).
func (b *snapBuilder) transform(s *snode, depth int) []*snode {
	if depth > agentSnapMaxDepth {
		return nil
	}
	if s.isText() {
		if s.text == "" {
			return nil
		}
		return []*snode{s}
	}
	var kids []*snode
	for _, k := range s.kids {
		kids = append(kids, b.transform(k, depth+1)...)
	}
	kids = agentMergeText(kids)
	r := s.n.Role
	if !b.o.All && s.dn != nil && s.dn.Type != dom.DocumentNode {
		generic := r == a11y.RoleGeneric || r == a11y.RoleNone || r == a11y.RoleUnknown
		if generic && strings.TrimSpace(s.n.Name) == "" || agentHoisted(r) {
			return kids
		}
	}
	if r == a11y.RoleComboBox && len(kids) == 0 && s.dn != nil && s.dn.IsHTMLElement("select") {
		kids = agentSelectOptionNodes(s.dn) // a collapsed <select>: its options are what an agent picks from
	}
	// text equal to the node's name is folded into it
	if name := agentCollapse(s.n.Name); name != "" && len(kids) == 1 && kids[0].isText() && agentCollapse(kids[0].text) == name {
		kids = nil
	}
	s.kids = kids
	return []*snode{s}
}

// agentMaxSelectOptions bounds the options listed under a collapsed
// <select>.
const agentMaxSelectOptions = 100

// agentSelectOptionNodes lists the options of a <select> whose
// accessibility node has no children (a collapsed drop-down).
func agentSelectOptionNodes(sel *dom.Node) []*snode {
	opts := sel.Options()
	var out []*snode
	for i, o := range opts {
		if i == agentMaxSelectOptions {
			out = append(out, &snode{text: "… (" + strconv.Itoa(len(opts)-i) + " more options)"})
			break
		}
		an := &a11y.Node{Role: a11y.RoleOption, Name: agentCollapse(agentOptionLabel(o))}
		an.States |= a11y.StateSelectable
		if o.Selected() {
			an.States |= a11y.StateSelected
		}
		if o.IsDisabled() {
			an.States |= a11y.StateDisabled
		}
		out = append(out, &snode{n: an, dn: o})
	}
	return out
}

// agentMergeText merges adjacent text nodes: pieces on one line join
// directly, a piece on a later line after a space.
func agentMergeText(kids []*snode) []*snode {
	out := kids[:0]
	for _, k := range kids {
		if k.isText() && len(out) > 0 && out[len(out)-1].isText() {
			prev := out[len(out)-1]
			sep := ""
			newLine := k.text == "\n" || prev.bounds.Empty() || k.bounds.Empty() || k.bounds.Min.Y >= prev.bounds.Max.Y-1
			if newLine && !strings.HasSuffix(prev.text, " ") && !strings.HasPrefix(k.text, " ") {
				sep = " "
			}
			merged := &snode{text: prev.text + sep + k.text, bounds: k.bounds}
			if len(merged.text) > 1<<20 {
				merged.text = merged.text[:1<<20]
			}
			out[len(out)-1] = merged
			continue
		}
		out = append(out, k)
	}
	// drop text that is only white space
	res := out[:0]
	for _, k := range out {
		if k.isText() && strings.TrimSpace(k.text) == "" {
			continue
		}
		res = append(res, k)
	}
	return res
}

// agentMarkVisible marks the nodes intersecting view and their
// ancestors (ViewportOnly); it reports whether s is kept.
func agentMarkVisible(s *snode, view geom.Rect, depth int) bool {
	if depth > agentSnapMaxDepth {
		return false
	}
	keep := !s.bounds.Empty() && !s.bounds.Intersect(view).Empty()
	for _, k := range s.kids {
		if agentMarkVisible(k, view, depth+1) {
			keep = true
		}
	}
	if s.dn != nil && s.dn.Type == dom.DocumentNode && depth == 0 {
		keep = true // the page's document line
	}
	s.keep = keep
	if keep {
		kept := s.kids[:0]
		for _, k := range s.kids {
			if k.keep {
				kept = append(kept, k)
			}
		}
		s.kids = kept
	}
	return keep
}

// emit writes the outline (pre-order, explicit stack) up to MaxNodes
// lines.
func (b *snapBuilder) emit(d *Doc, roots []*snode) AgentSnapshot {
	type item struct {
		s     *snode
		depth int
	}
	var out strings.Builder
	stack := make([]item, 0, 64)
	for i := len(roots) - 1; i >= 0; i-- {
		stack = append(stack, item{roots[i], 0})
	}
	nodes := 0
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if nodes >= b.o.MaxNodes {
			more := agentCount(it.s, 0)
			for _, x := range stack {
				more += agentCount(x.s, 0)
			}
			out.WriteString(strings.Repeat("  ", it.depth))
			out.WriteString("- ... (" + strconv.Itoa(more) + " more nodes; use ref= to expand a subtree or viewport_only)\n")
			return AgentSnapshot{Text: out.String(), Nodes: nodes, Truncated: true}
		}
		b.line(&out, d, it.s, it.depth)
		nodes++
		for i := len(it.s.kids) - 1; i >= 0; i-- {
			stack = append(stack, item{it.s.kids[i], it.depth + 1})
		}
	}
	return AgentSnapshot{Text: out.String(), Nodes: nodes}
}

// agentCount counts the nodes of s's subtree.
func agentCount(s *snode, depth int) int {
	if depth > agentSnapMaxDepth {
		return 0
	}
	n := 1
	for _, k := range s.kids {
		n += agentCount(k, depth+1)
	}
	return n
}

// line writes one outline line.
func (b *snapBuilder) line(out *strings.Builder, d *Doc, s *snode, depth int) {
	out.WriteString(strings.Repeat("  ", min(depth, 200)))
	if s.isText() {
		out.WriteString("- text: ")
		out.WriteString(agentClean(agentCollapse(s.text), b.o.MaxText))
		out.WriteByte('\n')
		return
	}
	n := s.n
	r := n.Role
	out.WriteString("- ")
	out.WriteString(agentRoleName(r))
	if name := agentClean(agentCollapse(n.Name), b.o.MaxText); name != "" {
		out.WriteString(" \"")
		out.WriteString(agentQuote(name))
		out.WriteByte('"')
	}
	st := n.States
	if r == a11y.RoleHeading && n.Level > 0 {
		out.WriteString(" [level=" + strconv.Itoa(int(n.Level)) + "]")
	}
	if st.Has(a11y.StateCheckable) || r == a11y.RoleCheckBox || r == a11y.RoleRadio || r == a11y.RoleSwitch ||
		r == a11y.RoleMenuItemCheckBox || r == a11y.RoleMenuItemRadio {
		switch {
		case st.Has(a11y.StateMixed):
			out.WriteString(" [checked=mixed]")
		case st.Has(a11y.StateChecked):
			out.WriteString(" [checked]")
		}
	}
	if st.Has(a11y.StateSelected) {
		out.WriteString(" [selected]")
	}
	if st.Has(a11y.StateDisabled) {
		out.WriteString(" [disabled]")
	}
	switch {
	case st.Has(a11y.StateExpanded):
		out.WriteString(" [expanded=true]")
	case st.Has(a11y.StateCollapsed):
		out.WriteString(" [expanded=false]")
	}
	if st.Has(a11y.StatePressed) {
		if st.Has(a11y.StateMixed) && !st.Has(a11y.StateCheckable) {
			out.WriteString(" [pressed=mixed]")
		} else {
			out.WriteString(" [pressed]")
		}
	}
	if st.Has(a11y.StateRequired) {
		out.WriteString(" [required]")
	}
	if st.Has(a11y.StateInvalid) {
		out.WriteString(" [invalid]")
	}
	if st.Has(a11y.StateFocused) {
		out.WriteString(" [focused]")
	}
	if st.Has(a11y.StateReadOnly) && (r.IsControl() || r == a11y.RoleGrid || r == a11y.RoleTreeGrid) {
		out.WriteString(" [readonly]")
	}
	if s.dn != nil {
		out.WriteString(" [ref=" + d.AgentRef(s.dn) + "]")
	}
	if r == a11y.RoleLink && n.URL != "" {
		u := agentClean(n.URL, max(b.o.MaxText, 400))
		u = strings.NewReplacer(" ", "%20", "]", "%5D", "[", "%5B").Replace(u)
		out.WriteString(" [url=" + u + "]")
	}
	if ph := agentClean(agentCollapse(n.Placeholder), b.o.MaxText); ph != "" && ph != agentClean(agentCollapse(n.Name), b.o.MaxText) {
		out.WriteString(" [placeholder=\"" + agentQuote(ph) + "\"]")
	}
	if agentShowsValue(r) && len(s.kids) == 0 && n.Value != "" {
		out.WriteString(": ")
		out.WriteString(agentClean(n.Value, b.o.MaxText))
	} else if len(s.kids) > 0 {
		out.WriteByte(':')
	}
	out.WriteByte('\n')
}

// agentShowsValue: roles whose value follows ": ".
func agentShowsValue(r a11y.Role) bool {
	switch r {
	case a11y.RoleTextField, a11y.RoleSearchBox, a11y.RoleComboBox, a11y.RoleSlider, a11y.RoleSpinButton,
		a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime, a11y.RoleColorWell, a11y.RoleProgressBar, a11y.RoleMeter:
		return true
	}
	return false
}

// agentQuote escapes a name for a double-quoted outline string.
func agentQuote(s string) string {
	if !strings.ContainsAny(s, `"\`) {
		return s
	}
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// agentRoleName returns the outline (ARIA-style) name of a role.
func agentRoleName(r a11y.Role) string {
	switch r {
	case a11y.RoleRootWebArea:
		return "document"
	case a11y.RoleStaticText, a11y.RoleLineBreak:
		return "text"
	case a11y.RoleImage:
		return "img"
	case a11y.RoleIframe:
		return "iframe"
	case a11y.RoleToggleButton, a11y.RoleDisclosureTriangle:
		return "button"
	case a11y.RoleParagraphLike:
		return "paragraph"
	case a11y.RoleDescriptionList:
		return "list"
	case a11y.RoleFigcaption:
		return "caption"
	case a11y.RoleLabelText:
		return "label"
	case a11y.RoleLegend:
		return "legend"
	case a11y.RoleDetails:
		return "group"
	case a11y.RoleListMarker:
		return "marker"
	case a11y.RoleMenuListPopup:
		return "listbox"
	case a11y.RoleSectionHeader:
		return "banner"
	case a11y.RoleSectionFooter:
		return "contentinfo"
	case a11y.RoleLayoutTable, a11y.RoleLayoutTableRow, a11y.RoleLayoutTableCell, a11y.RolePre,
		a11y.RoleSection, a11y.RoleRuby, a11y.RoleRubyAnnotation, a11y.RoleAbbr:
		return "generic"
	case a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime:
		return "textbox"
	case a11y.RoleColorWell:
		return "button"
	case a11y.RoleEmbeddedObject:
		return "embed"
	case a11y.RoleSvgRoot:
		return "img"
	}
	return strings.ToLower(r.String())
}
