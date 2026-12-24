package engine

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/dom"
	"browser/internal/geom"
	"browser/webapi"
)

// Accessibility snapshot for agents: a compact YAML-like outline of the
// page's accessibility tree (frames included) with refs, in the format
// of DESIGN section 4 (Playwright MCP-like):
//
//	- document "Example Domain" [ref=e1]
//	  - heading "Example Domain" [level=1] [ref=e2]
//	  - paragraph [ref=e3]:
//	    - text: This domain is for use in illustrative examples.
//	    - link "More information..." [ref=e4]
//	  - textbox "Search" [ref=e5]: current value
//
// The tree comes from a11y/axtree (which bounds nodes and depth and
// excludes hidden content); unnamed generic containers and inline
// formatting roles are dropped with their children hoisted (unless All),
// adjacent text is merged, and text equal to its parent's name is
// folded into the parent. Link URLs are only output with URLs. The
// outline is bounded by MaxChars: when the page is larger, the nodes
// that do not fit are summarized by their headings and landmarks (with
// refs, to expand with Root) and a count.

// AgentSnapshotOptions selects what AgentSnapshot outputs.
type AgentSnapshotOptions struct {
	Root         *dom.Node // nil: whole page (frames included)
	MaxNodes     int       // default 4000, max 20000
	MaxText      int       // per name/value/text, default 160 runes ("…" when cut)
	ViewportOnly bool      // only nodes whose bounds intersect the viewport (and their ancestors)
	All          bool      // keep generic/ignored containers (default: drop unnamed generic nodes, hoisting children)
	URLs         bool      // add [url=...] to links (off by default: URLs were most of the bytes of link-heavy pages)
	MaxChars     int       // bound of Text in bytes, default 32000 (about 8k tokens), max 1000000
}

// AgentSnapshot is the result of Doc.AgentSnapshot.
type AgentSnapshot struct {
	Text      string // the outline
	Nodes     int    // nodes (lines) in Text
	Truncated bool
	Omitted   int // nodes left out (Truncated)
}

// Snapshot size bounds (bytes of outline text).
const (
	AgentSnapDefaultChars = 32000
	agentSnapMaxChars     = 1000000
	agentSnapMinChars     = 2000
)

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
	if o.MaxChars <= 0 {
		o.MaxChars = AgentSnapDefaultChars
	}
	o.MaxChars = max(agentSnapMinChars, min(o.MaxChars, agentSnapMaxChars))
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
		if generic && strings.TrimSpace(s.n.Name) == "" && !agentEditableHost(s.dn) || agentHoisted(r) {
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
// lines and MaxChars bytes. What does not fit is summarized: its
// headings and landmarks (in a reserved eighth of the budget), then a
// count of the nodes left out.
func (b *snapBuilder) emit(d *Doc, roots []*snode) AgentSnapshot {
	type item struct {
		s     *snode
		depth int
	}
	var out, line strings.Builder
	stack := make([]item, 0, 64)
	for i := len(roots) - 1; i >= 0; i-- {
		stack = append(stack, item{roots[i], 0})
	}
	budget := b.o.MaxChars
	main := budget - budget/8
	nodes := 0
	for len(stack) > 0 {
		it := stack[len(stack)-1]
		if nodes >= b.o.MaxNodes {
			break
		}
		line.Reset()
		b.line(&line, d, it.s, it.depth)
		if out.Len()+line.Len() > main && nodes > 0 {
			break
		}
		stack = stack[:len(stack)-1]
		out.WriteString(line.String())
		nodes++
		for i := len(it.s.kids) - 1; i >= 0; i-- {
			stack = append(stack, item{it.s.kids[i], it.depth + 1})
		}
	}
	if len(stack) == 0 {
		return AgentSnapshot{Text: out.String(), Nodes: nodes}
	}
	// the rest: its headings and landmarks, in document order
	omitted := 0
	for _, x := range stack {
		omitted += agentCount(x.s, 0)
	}
	if nodes >= b.o.MaxNodes { // the caller's node limit: no summary either
		out.WriteString("- ... (" + strconv.Itoa(omitted) + " more nodes; raise max_nodes, expand a subtree with ref= or use viewport_only)\n")
		return AgentSnapshot{Text: out.String(), Nodes: nodes, Truncated: true, Omitted: omitted}
	}
	out.WriteString("- ... (" + strconv.Itoa(omitted) + " more nodes do not fit; their headings and landmarks follow. Expand one with ref=, or use viewport_only or a larger max_chars):\n")
	full := false
	region := "" // name of the last region listed: its own heading is not listed again
	for len(stack) > 0 && !full {
		it := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if it.depth > agentSnapMaxDepth {
			continue
		}
		if !it.s.isText() && agentOutlineRole(it.s.n.Role) {
			name := agentCollapse(it.s.n.Name)
			if it.s.n.Role == a11y.RoleHeading && name != "" && name == region {
				region = ""
				omitted--
				goto kids
			}
			region = ""
			if it.s.n.Role == a11y.RoleRegion {
				region = name
			}
			line.Reset()
			b.line(&line, d, &snode{n: it.s.n, dn: it.s.dn}, 1)
			if out.Len()+line.Len() > budget-80 || nodes >= b.o.MaxNodes {
				full = true
				break
			}
			out.WriteString(line.String())
			nodes++
			omitted--
		}
	kids:
		for i := len(it.s.kids) - 1; i >= 0; i-- {
			stack = append(stack, item{it.s.kids[i], it.depth + 1})
		}
	}
	if full {
		out.WriteString("  - ... (more headings not shown)\n")
	}
	return AgentSnapshot{Text: out.String(), Nodes: nodes, Truncated: true, Omitted: omitted}
}

// agentOutlineRole: roles listed in the summary of a cut snapshot.
func agentOutlineRole(r a11y.Role) bool {
	switch r {
	case a11y.RoleHeading, a11y.RoleBanner, a11y.RoleNavigation, a11y.RoleMain, a11y.RoleContentInfo,
		a11y.RoleComplementary, a11y.RoleSearch, a11y.RoleForm, a11y.RoleRegion, a11y.RoleDialog,
		a11y.RoleAlertDialog, a11y.RoleSectionHeader, a11y.RoleSectionFooter, a11y.RoleIframe:
		return true
	}
	return false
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
	if s.dn != nil && s.dn.Type == dom.ElementNode {
		agentElementMarks(out, s.dn, r)
	}
	if st.Has(a11y.StateModal) {
		out.WriteString(" [modal]")
	}
	if b.o.URLs && r == a11y.RoleLink && n.URL != "" {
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

// agentElementMarks writes what the role does not tell about an
// element: the type of inputs whose role hides it (date, file, ...) with
// the chosen file names, and [editable] for contenteditable hosts.
func agentElementMarks(out *strings.Builder, n *dom.Node, r a11y.Role) {
	if n.IsHTMLElement("input") {
		switch t := n.InputType(); t {
		case "date", "time", "datetime-local", "month", "week", "color", "email", "password", "tel", "url", "range", "number":
			out.WriteString(" [type=" + t + "]")
		case "file":
			out.WriteString(" [type=file]")
			if names := agentFileNames(n); names != "" {
				out.WriteString(" [files=\"" + agentQuote(agentClean(names, 200)) + "\"]")
			}
		}
		return
	}
	if r != a11y.RoleTextField && r != a11y.RoleSearchBox && !n.IsHTMLElement("textarea") && agentEditableHost(n) {
		out.WriteString(" [editable]")
	}
}

// agentEditableHost reports a contenteditable element (rich text field).
func agentEditableHost(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode || !n.IsHTML() {
		return false
	}
	v, ok := n.GetAttribute("contenteditable")
	return ok && !strings.EqualFold(v, "false")
}

// agentFileNames returns the names of the files chosen in a file input
// (comma-separated; the selection lives in webapi).
func agentFileNames(n *dom.Node) string {
	var b strings.Builder
	for i, f := range webapi.InputFiles(n) {
		if b.Len() > 200 {
			b.WriteString(", ...")
			break
		}
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(f.Name)
	}
	return b.String()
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
