package atspi

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/internal/geom"
	"browser/platform/internal/dbus"
)

// ctxObj is a node being served, inside its mirror's read lock.
type ctxObj struct {
	b *Bridge
	m *a11y.Mirror
	v a11y.View
	o obj
	n *a11y.Node
	// host: what a parentless node of a grafted tree needs from its graft
	// host in the other tree, read before this mirror was locked (nil
	// when not needed or unknown).
	host *hostInfo
}

// hostInfo is the graft host's side of a grafted tree's root: mirrors
// are only ever locked host tree first, then grafted tree (exposedChildren
// reads the grafted tree's Doc under the host's lock), so code holding the
// grafted tree's lock must not lock the host's: with a writer waiting on
// either mirror that deadlocks (RWMutex read locks are not reentrant).
type hostInfo struct {
	index        int       // the object among the host's exposed children, or -1
	rect         geom.Rect // the host's bounds in window coordinates
	linkS, linkE int       // the graft's range in the host's hypertext, or -1
}

// hostInfoOf reads o's graft host (h, in another tree); no mirror lock
// may be held by the caller.
func (b *Bridge) hostInfoOf(o obj, h a11y.NodeRef) *hostInfo {
	hm := b.hub.Tree(h.Tree)
	if hm == nil {
		return nil
	}
	var hi *hostInfo
	hm.Read(func(v a11y.View) {
		pn := v.Node(h.Node)
		if pn == nil {
			return
		}
		hi = &hostInfo{index: -1, rect: v.ToWindow(pn.Bounds), linkS: -1, linkE: -1}
		for i, c := range exposedChildren(b, v, h.Tree, pn) {
			if c == o {
				hi.index = i
				break
			}
		}
		_, segs := v.Hypertext(pn)
		for _, sg := range segs {
			if sg.Embedded && sg.Child == 0 {
				hi.linkS, hi.linkE = sg.Start, sg.End
				break
			}
		}
	})
	return hi
}

// isLeafText reports whether a node is folded into its parent's text.
func isLeafText(n *a11y.Node) bool { return n.Role.IsText() }

// exposedChildren lists the objects under n: its non-text children and
// the root of a grafted tree.
func exposedChildren(b *Bridge, v a11y.View, t a11y.TreeID, n *a11y.Node) []obj {
	out := make([]obj, 0, len(n.Children)+1)
	for _, c := range n.Children {
		cn := v.Node(c)
		if cn == nil || isLeafText(cn) {
			continue
		}
		if len(out) >= maxChildrenReply {
			break
		}
		out = append(out, obj{tree: t, node: c})
	}
	if n.ChildTree != 0 {
		if ct := b.hub.Tree(n.ChildTree); ct != nil {
			if r := ct.Doc().Root; r != 0 {
				out = append(out, obj{tree: n.ChildTree, node: r})
			}
		}
	}
	return out
}

// parentOf returns the parent object of a node (the application root for
// the root tree's root, ok false when detached).
func parentOf(b *Bridge, t a11y.TreeID, n *a11y.Node) (obj, bool) {
	if n.Parent != 0 {
		return obj{tree: t, node: n.Parent}, true
	}
	if h := b.hub.Host(t); h.Tree != 0 {
		return obj{tree: h.Tree, node: h.Node}, true
	}
	if rt := b.hub.Root(); rt != nil && rt.ID() == t {
		return obj{root: true}, true
	}
	return obj{}, false
}

// readObj runs fn on another object's node with its own read lock (never
// the mirror already locked by the caller: the parent of a node is in
// the same tree unless it is a graft host, which is in another tree).
func (x *ctxObj) withNode(o obj, fn func(v a11y.View, n *a11y.Node)) bool {
	if o.tree != x.o.tree {
		return false // never lock another mirror here: see hostInfo
	}
	n := x.v.Node(o.node)
	if n == nil {
		return false
	}
	fn(x.v, n)
	return true
}

func (x *ctxObj) indexInParent() int {
	p, ok := parentOf(x.b, x.o.tree, x.n)
	if !ok {
		return -1
	}
	if p.root {
		return 0
	}
	if p.tree != x.o.tree {
		if x.host == nil {
			return -1
		}
		return x.host.index
	}
	idx := -1
	x.withNode(p, func(v a11y.View, pn *a11y.Node) {
		for i, c := range exposedChildren(x.b, v, p.tree, pn) {
			if c == x.o {
				idx = i
				return
			}
		}
	})
	return idx
}

func (x *ctxObj) focused() bool {
	return x.v.Doc().Focus == x.n.ID
}

func (x *ctxObj) states() []uint32 {
	w := stateSet(x.n, x.focused())
	if x.n.Role == a11y.RoleRootWebArea && x.v.Doc().Loading {
		w[stBusy/32] |= 1 << (stBusy % 32)
	}
	return []uint32{w[0], w[1]}
}

// hasText reports whether the node gets the Text interface.
func (x *ctxObj) hasText() bool {
	n := x.n
	if n.Role.IsTextField() || n.Role == a11y.RoleSpinButton || n.States.Has(a11y.StateEditable) || isLeafText(n) {
		return true
	}
	switch n.Role {
	case a11y.RoleImage, a11y.RoleCanvas, a11y.RoleSeparator, a11y.RoleSlider, a11y.RoleProgressBar,
		a11y.RoleScrollBar, a11y.RoleWindow, a11y.RoleTitleBar, a11y.RoleWebView:
		return false
	case a11y.RoleRootWebArea:
		return true
	}
	for _, c := range n.Children {
		if cn := x.v.Node(c); cn != nil && isLeafText(cn) {
			return true
		}
	}
	return len(n.Children) > 0
}

func hasSelection(r a11y.Role) bool {
	switch r {
	case a11y.RoleListBox, a11y.RoleMenuListPopup, a11y.RoleTabList, a11y.RoleTree, a11y.RoleTreeGrid,
		a11y.RoleGrid, a11y.RoleMenu, a11y.RoleMenuBar, a11y.RoleRadioGroup:
		return true
	}
	return false
}

func (x *ctxObj) interfaces() []string {
	out := []string{ifAccessible, ifComponent, ifHyperlink}
	n := x.n
	if x.hasText() {
		out = append(out, ifText)
		if !n.Role.IsTextField() && !isLeafText(n) {
			out = append(out, ifHypertext)
		}
	}
	if n.States.Has(a11y.StateEditable) {
		out = append(out, ifEditableText)
	}
	if len(actionList(n)) > 0 {
		out = append(out, ifAction)
	}
	if n.HasRange {
		out = append(out, ifValue)
	}
	if hasSelection(n.Role) {
		out = append(out, ifSelection)
	}
	if n.Role == a11y.RoleRootWebArea {
		out = append(out, ifDocument)
	}
	if len(n.Children) > 0 || n.ChildTree != 0 {
		out = append(out, ifCollection)
	}
	return out
}

type action struct{ name, desc string }

func actionList(n *a11y.Node) []action {
	var out []action
	if d := n.DefaultActionName(); d != "" {
		out = append(out, action{d, d})
	}
	if n.Actions&a11y.ActShowMenu != 0 {
		out = append(out, action{"showContextMenu", "show context menu"})
	}
	return out
}

func (x *ctxObj) relations() []any {
	n := x.n
	var out []any
	add := func(typ uint32, ids []a11y.NodeID) {
		if len(ids) == 0 {
			return
		}
		refs := make([]any, 0, len(ids))
		for _, id := range ids {
			if len(refs) >= maxRelTargets {
				break
			}
			t := x.v.Node(id)
			if t == nil {
				continue
			}
			o := obj{tree: x.o.tree, node: id}
			if isLeafText(t) && t.Parent != 0 {
				o.node = t.Parent
			}
			refs = append(refs, x.b.ref(o))
		}
		if len(refs) > 0 {
			out = append(out, dbus.Struct{typ, refs})
		}
	}
	add(relLabelledBy, n.LabelledBy)
	add(relDescribedBy, n.DescribedBy)
	add(relControllerFor, n.Controls)
	add(relFlowsTo, n.FlowTo)
	add(relDetails, n.Details)
	add(relErrorMessage, n.ErrorMessage)
	add(relLabelFor, n.LabelFor)
	if n.ChildTree != 0 {
		if ct := x.b.hub.Tree(n.ChildTree); ct != nil {
			if r := ct.Doc().Root; r != 0 {
				out = append(out, dbus.Struct{uint32(relEmbeds), []any{x.b.ref(obj{tree: n.ChildTree, node: r})}})
			}
		}
	}
	if n.Parent == 0 {
		if h := x.b.hub.Host(x.o.tree); h.Tree != 0 {
			out = append(out, dbus.Struct{uint32(relEmbeddedBy), []any{x.b.ref(obj{tree: h.Tree, node: h.Node})}})
		}
	}
	return out
}

func (x *ctxObj) attributes() map[string]string {
	n := x.n
	a := map[string]string{}
	if rt := x.b.hub.Root(); rt == nil || rt.ID() != x.o.tree {
		// web content: Orca picks its web script by this attribute, and
		// our exposure follows Chromium's (ATK/AT-SPI mapping, hypertext)
		a["toolkit"] = "Chromium"
	}
	switch {
	case n.Tag != "":
		a["tag"] = n.Tag
	case n.Role == a11y.RoleRootWebArea:
		a["tag"] = "#document" // as Chromium; Orca treats tagged objects as web elements
	case n.Role == a11y.RoleListMarker:
		a["tag"] = "::marker"
	}
	if r := n.Role.String(); r != "" {
		a["xml-roles"] = r
	}
	if n.Level > 0 {
		a["level"] = strconv.Itoa(int(n.Level))
	}
	if n.PosInSet > 0 {
		a["posinset"] = strconv.Itoa(int(n.PosInSet))
	}
	if n.SetSize > 0 {
		a["setsize"] = strconv.Itoa(int(n.SetSize))
	}
	if n.Placeholder != "" {
		a["placeholder-text"] = n.Placeholder
	}
	if n.RoleDescription != "" {
		a["roledescription"] = n.RoleDescription
	}
	if n.KeyShortcuts != "" {
		a["keyshortcuts"] = n.KeyShortcuts
	}
	if n.HasPopup != "" && n.HasPopup != "false" {
		a["haspopup"] = n.HasPopup
	}
	if n.AutoComplete != "" {
		a["autocomplete"] = n.AutoComplete
	}
	if n.Current != "" && n.Current != "false" {
		a["current"] = n.Current
	}
	if n.InputType != "" {
		a["text-input-type"] = n.InputType
	}
	if n.Live != "" && n.Live != "off" {
		a["live"] = n.Live
		a["container-live"] = n.Live
		if n.LiveRelevant != "" {
			a["relevant"] = n.LiveRelevant
			a["container-relevant"] = n.LiveRelevant
		}
		if n.States.Has(a11y.StateAtomic) {
			a["atomic"] = "true"
			a["container-atomic"] = "true"
		}
	}
	if n.NameFrom == a11y.NameFromAttribute || n.NameFrom == a11y.NameFromRelatedElement {
		a["explicit-name"] = "true"
	}
	if n.RowIndex > 0 {
		a["rowindex"] = strconv.Itoa(int(n.RowIndex))
	}
	if n.ColIndex > 0 {
		a["colindex"] = strconv.Itoa(int(n.ColIndex))
	}
	if n.HasRange && n.Value != "" {
		a["valuetext"] = n.Value
	}
	if n.Lang != "" {
		a["language"] = n.Lang
	}
	if strings.HasPrefix(n.Tag, "h") && len(n.Tag) == 2 {
		a["display"] = "block"
	}
	return a
}

// screenOrigin returns the window's screen offset for a coordinate type
// (0 screen, 1 window, 2 parent: handled by callers).
func (b *Bridge) screenOrigin(coord int) (float64, float64) {
	if coord != 0 || b.opts.ScreenPosition == nil {
		return 0, 0
	}
	x, y, ok := b.opts.ScreenPosition()
	if !ok {
		return 0, 0
	}
	return float64(x), float64(y)
}

// extents returns the node's rectangle in the requested coordinates.
func (x *ctxObj) extents(coord int) geom.Rect {
	r := x.v.ToWindow(x.n.Bounds)
	if x.n.Role == a11y.RoleWindow && x.n.Parent == 0 {
		r = x.n.Bounds
	}
	switch coord {
	case 2:
		if p, ok := parentOf(x.b, x.o.tree, x.n); ok && !p.root {
			var pr geom.Rect
			if p.tree != x.o.tree {
				if x.host != nil {
					pr = x.host.rect
				}
			} else {
				x.withNode(p, func(v a11y.View, pn *a11y.Node) { pr = v.ToWindow(pn.Bounds) })
			}
			return r.Translate(-pr.Min.X, -pr.Min.Y)
		}
	default:
		ox, oy := x.b.screenOrigin(coord)
		return r.Translate(ox, oy)
	}
	return r
}

func rectBody(r geom.Rect) []any {
	return []any{int32(r.Min.X + 0.5), int32(r.Min.Y + 0.5), int32(r.W() + 0.5), int32(r.H() + 0.5)}
}

// call dispatches a method call (inside the read lock).
func (x *ctxObj) call(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Interface {
	case ifProps:
		return x.props(m)
	case ifAccessible:
		return x.accessible(m)
	case ifComponent:
		return x.component(m)
	case ifAction:
		return x.actionIface(m)
	case ifText:
		// GetText etc. are served by textOutside; only properties here
		return "", nil, errUnknownMethod(m.Interface, m.Member)
	case ifHypertext:
		return x.hypertext(m)
	case ifHyperlink:
		return x.hyperlink(m)
	case ifValue:
		return x.value(m)
	case ifSelection:
		return x.selection(m)
	case ifDocument:
		return x.document(m)
	case ifCollection:
		return x.collection(m)
	case "org.freedesktop.DBus.Peer":
		return "", nil, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) accessible(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Member {
	case "GetChildAtIndex":
		i, ok := argInt(m, 0)
		kids := exposedChildren(x.b, x.v, x.o.tree, x.n)
		if !ok || i < 0 || i >= len(kids) {
			return "(so)", []any{x.b.nullRef()}, nil
		}
		return "(so)", []any{x.b.ref(kids[i])}, nil
	case "GetChildren":
		kids := exposedChildren(x.b, x.v, x.o.tree, x.n)
		out := make([]any, 0, len(kids))
		for _, k := range kids {
			out = append(out, x.b.ref(k))
		}
		return "a(so)", []any{out}, nil
	case "GetIndexInParent":
		return "i", []any{int32(x.indexInParent())}, nil
	case "GetRelationSet":
		return "a(ua(so))", []any{x.relations()}, nil
	case "GetRole":
		return "u", []any{atspiRole(x.n)}, nil
	case "GetRoleName", "GetLocalizedRoleName":
		return "s", []any{roleName(atspiRole(x.n))}, nil
	case "GetState":
		return "au", []any{x.states()}, nil
	case "GetAttributes":
		return "a{ss}", []any{x.attributes()}, nil
	case "GetApplication":
		return "(so)", []any{x.b.ref(obj{root: true})}, nil
	case "GetInterfaces":
		return "as", []any{x.interfaces()}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

var nodeProps = map[string][]string{
	ifAccessible: {"Name", "Description", "Parent", "ChildCount", "Locale", "AccessibleId", "HelpText"},
	ifAction:     {"NActions"},
	ifText:       {"CharacterCount", "CaretOffset"},
	ifValue:      {"MinimumValue", "MaximumValue", "MinimumIncrement", "CurrentValue", "Text"},
	ifSelection:  {"NSelectedChildren"},
	ifHyperlink:  {"NAnchors", "StartIndex", "EndIndex"},
	ifDocument:   {"CurrentPageNumber", "PageCount"},
}

func (x *ctxObj) props(m *dbus.Message) (dbus.Signature, []any, error) {
	iface, prop, ok := propArgs(m)
	if !ok {
		return "", nil, errInvalidArgs()
	}
	switch m.Member {
	case "Get":
		v, ok := x.prop(iface, prop)
		if !ok {
			return "", nil, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", "unknown property")
		}
		return "v", []any{v}, nil
	case "GetAll":
		out := map[string]dbus.Variant{}
		for _, p := range nodeProps[iface] {
			if v, ok := x.prop(iface, p); ok {
				out[p] = v
			}
		}
		return "a{sv}", []any{out}, nil
	case "Set":
		return "", nil, dbus.NewError("org.freedesktop.DBus.Error.PropertyReadOnly", "read-only")
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) prop(iface, prop string) (dbus.Variant, bool) {
	n := x.n
	switch iface {
	case ifAccessible:
		switch prop {
		case "Name":
			name := n.Name
			if n.Role == a11y.RoleRootWebArea && name == "" {
				name = x.v.Doc().Title
			}
			return dbus.MakeVariant(clip(name, maxTextReply)), true
		case "Description":
			return dbus.MakeVariant(clip(n.Description, maxTextReply)), true
		case "Parent":
			p, ok := parentOf(x.b, x.o.tree, n)
			if !ok {
				return dbus.Variant{Sig: "(so)", Value: x.b.nullRef()}, true
			}
			return dbus.Variant{Sig: "(so)", Value: x.b.ref(p)}, true
		case "ChildCount":
			return dbus.MakeVariant(int32(len(exposedChildren(x.b, x.v, x.o.tree, n)))), true
		case "Locale":
			if n.Lang != "" {
				return dbus.MakeVariant(clip(n.Lang, 64)), true
			}
			return dbus.MakeVariant(locale()), true
		case "AccessibleId":
			return dbus.MakeVariant(strconv.FormatUint(uint64(x.o.tree), 10) + "." + strconv.FormatUint(uint64(n.ID), 10)), true
		case "HelpText":
			return dbus.MakeVariant(""), true
		}
	case ifAction:
		if prop == "NActions" {
			return dbus.MakeVariant(int32(len(actionList(n)))), true
		}
	case ifText:
		switch prop {
		case "CharacterCount":
			t, _ := x.v.Hypertext(n)
			return dbus.MakeVariant(int32(len(t))), true
		case "CaretOffset":
			return dbus.MakeVariant(int32(x.caretOffset())), true
		}
	case ifValue:
		switch prop {
		case "MinimumValue":
			return dbus.MakeVariant(n.ValueMin), true
		case "MaximumValue":
			return dbus.MakeVariant(n.ValueMax), true
		case "MinimumIncrement":
			return dbus.MakeVariant(n.ValueStep), true
		case "CurrentValue":
			return dbus.MakeVariant(n.ValueNow), true
		case "Text":
			return dbus.MakeVariant(clip(n.Value, 4096)), true
		}
	case ifSelection:
		if prop == "NSelectedChildren" {
			return dbus.MakeVariant(int32(len(x.selectedChildren()))), true
		}
	case ifHyperlink:
		switch prop {
		case "NAnchors":
			return dbus.MakeVariant(int16(1)), true
		case "StartIndex":
			s, _ := x.linkRange()
			return dbus.MakeVariant(int32(s)), true
		case "EndIndex":
			_, e := x.linkRange()
			return dbus.MakeVariant(int32(e)), true
		}
	case ifDocument:
		switch prop {
		case "CurrentPageNumber", "PageCount":
			return dbus.MakeVariant(int32(-1)), true
		}
	}
	return dbus.Variant{}, false
}

// caretOffset is the caret's offset in this object's text (-1 elsewhere).
func (x *ctxObj) caretOffset() int {
	c := x.v.Doc().Caret
	if c.Node == 0 {
		return -1
	}
	id, off := x.v.ExposedObject(c)
	if id != x.n.ID {
		return -1
	}
	return off
}

// linkRange is the object's [start, end) in its parent's hypertext.
func (x *ctxObj) linkRange() (int, int) {
	p, ok := parentOf(x.b, x.o.tree, x.n)
	if !ok || p.root {
		return -1, -1
	}
	if p.tree != x.o.tree {
		if x.host == nil {
			return -1, -1
		}
		return x.host.linkS, x.host.linkE
	}
	s, e := -1, -1
	x.withNode(p, func(v a11y.View, pn *a11y.Node) {
		_, segs := v.Hypertext(pn)
		for _, sg := range segs {
			if !sg.Embedded {
				continue
			}
			if sg.Child == x.n.ID && p.tree == x.o.tree || sg.Child == 0 && p.tree != x.o.tree {
				s, e = sg.Start, sg.End
				return
			}
		}
	})
	return s, e
}

func (x *ctxObj) hyperlink(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Member {
	case "GetObject":
		i, _ := argInt(m, 0)
		if i != 0 {
			return "(so)", []any{x.b.nullRef()}, nil
		}
		return "(so)", []any{x.b.ref(x.o)}, nil
	case "GetURI":
		i, _ := argInt(m, 0)
		if i != 0 {
			return "s", []any{""}, nil
		}
		return "s", []any{clip(x.n.URL, 8192)}, nil
	case "IsValid":
		return "b", []any{true}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) hypertext(m *dbus.Message) (dbus.Signature, []any, error) {
	_, segs := x.v.Hypertext(x.n)
	var links []a11y.Segment
	for _, s := range segs {
		if s.Embedded {
			links = append(links, s)
		}
	}
	switch m.Member {
	case "GetNLinks":
		return "i", []any{int32(len(links))}, nil
	case "GetLink":
		i, ok := argInt(m, 0)
		if !ok || i < 0 || i >= len(links) {
			return "(so)", []any{x.b.nullRef()}, nil
		}
		return "(so)", []any{x.b.linkRef(x.segObj(links[i]))}, nil
	case "GetLinkIndex":
		off, ok := argInt(m, 0)
		if ok {
			for i, s := range links {
				if off >= s.Start && off < s.End {
					return "i", []any{int32(i)}, nil
				}
			}
		}
		return "i", []any{int32(-1)}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

// segObj is the object of an embedded hypertext segment.
func (x *ctxObj) segObj(s a11y.Segment) obj {
	if s.Child == 0 && x.n.ChildTree != 0 {
		if ct := x.b.hub.Tree(x.n.ChildTree); ct != nil {
			return obj{tree: x.n.ChildTree, node: ct.Doc().Root}
		}
	}
	return obj{tree: x.o.tree, node: s.Child}
}

func (x *ctxObj) selectedChildren() []obj {
	var out []obj
	for _, c := range exposedChildren(x.b, x.v, x.o.tree, x.n) {
		if c.tree != x.o.tree {
			continue
		}
		if cn := x.v.Node(c.node); cn != nil && cn.States.Has(a11y.StateSelected) {
			out = append(out, c)
		}
	}
	return out
}

func (x *ctxObj) selection(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Member {
	case "GetSelectedChild":
		i, ok := argInt(m, 0)
		sel := x.selectedChildren()
		if !ok || i < 0 || i >= len(sel) {
			return "(so)", []any{x.b.nullRef()}, nil
		}
		return "(so)", []any{x.b.ref(sel[i])}, nil
	case "IsChildSelected":
		i, ok := argInt(m, 0)
		kids := exposedChildren(x.b, x.v, x.o.tree, x.n)
		if !ok || i < 0 || i >= len(kids) || kids[i].tree != x.o.tree {
			return "b", []any{false}, nil
		}
		cn := x.v.Node(kids[i].node)
		return "b", []any{cn != nil && cn.States.Has(a11y.StateSelected)}, nil
	case "SelectAll", "ClearSelection", "DeselectChild", "DeselectSelectedChild":
		return "b", []any{false}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) value(m *dbus.Message) (dbus.Signature, []any, error) {
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) document(m *dbus.Message) (dbus.Signature, []any, error) {
	d := x.v.Doc()
	attrs := map[string]string{"DocURL": clip(d.URL, 8192), "Title": clip(d.Title, 4096), "MimeType": "text/html", "DocType": "html"}
	switch m.Member {
	case "GetLocale":
		if x.n.Lang != "" {
			return "s", []any{clip(x.n.Lang, 64)}, nil
		}
		return "s", []any{locale()}, nil
	case "GetAttributeValue":
		k, _ := argString(m, 0)
		return "s", []any{attrs[k]}, nil
	case "GetAttributes":
		return "a{ss}", []any{attrs}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) component(m *dbus.Message) (dbus.Signature, []any, error) {
	switch m.Member {
	case "GetExtents":
		c, _ := argInt(m, 0)
		return "(iiii)", []any{dbus.Struct(rectBody(x.extents(c)))}, nil
	case "GetPosition":
		c, _ := argInt(m, 0)
		r := x.extents(c)
		return "ii", []any{int32(r.Min.X + 0.5), int32(r.Min.Y + 0.5)}, nil
	case "GetSize":
		r := x.extents(1)
		return "ii", []any{int32(r.W() + 0.5), int32(r.H() + 0.5)}, nil
	case "Contains":
		px, ok1 := argInt(m, 0)
		py, ok2 := argInt(m, 1)
		c, _ := argInt(m, 2)
		r := x.extents(c)
		return "b", []any{ok1 && ok2 && r.Contains(geom.Pt(float64(px), float64(py)))}, nil
	case "GetLayer":
		if x.n.Role == a11y.RoleWindow {
			return "u", []any{uint32(7)}, nil // WINDOW
		}
		return "u", []any{uint32(3)}, nil // WIDGET
	case "GetMDIZOrder":
		return "n", []any{int16(0)}, nil
	case "GetAlpha":
		return "d", []any{1.0}, nil
	case "SetExtents", "SetPosition", "SetSize":
		return "b", []any{false}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

func (x *ctxObj) actionIface(m *dbus.Message) (dbus.Signature, []any, error) {
	acts := actionList(x.n)
	i, ok := argInt(m, 0)
	valid := ok && i >= 0 && i < len(acts)
	switch m.Member {
	case "GetName", "GetLocalizedName":
		if !valid {
			return "s", []any{""}, nil
		}
		return "s", []any{acts[i].name}, nil
	case "GetDescription":
		if !valid {
			return "s", []any{""}, nil
		}
		return "s", []any{acts[i].desc}, nil
	case "GetKeyBinding":
		if valid && i == 0 && x.n.AccessKey != "" {
			return "s", []any{"<Alt>" + clip(x.n.AccessKey, 16)}, nil
		}
		return "s", []any{""}, nil
	case "GetActions":
		out := make([]any, 0, len(acts))
		for _, a := range acts {
			out = append(out, dbus.Struct{a.name, a.desc, ""})
		}
		return "a(sss)", []any{out}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}
