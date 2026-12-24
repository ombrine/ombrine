package darwin

// Portable part of the NSAccessibility bridge (no build tag, unit-tested
// on every OS): which a11y nodes become NSAccessibility elements, their
// parent/children across grafted trees, roles, values, hit testing,
// focus, text ranges (UTF-16) and the notifications posted for events.
// a11y_darwin.go turns these answers into Objective-C objects.

import (
	"unicode/utf16"

	"browser/a11y"
)

// axMaxDepth bounds tree walks (a page controls its tree's depth).
const axMaxDepth = 512

// axMaxVisit bounds the nodes visited by one hit test.
const axMaxVisit = 200000

// axFlattened reports whether n is not exposed as an element: its
// children take its place (Chromium on macOS ignores the same kind of
// nodes). Containers of the chrome (window, web view) are flattened too,
// so the web area sits next to the toolbar in the window.
func axFlattened(n *a11y.Node) bool {
	switch n.Role {
	case a11y.RoleWindow, a11y.RoleWebView, a11y.RoleTitleBar, a11y.RoleLineBreak:
		return true
	case a11y.RoleUnknown, a11y.RoleNone, a11y.RoleGeneric, a11y.RoleLabelText, a11y.RoleEmphasis,
		a11y.RoleStrong, a11y.RoleCode, a11y.RoleMark, a11y.RoleTime, a11y.RoleAbbr, a11y.RoleSubscript,
		a11y.RoleSuperscript, a11y.RoleDeletion, a11y.RoleInsertion, a11y.RolePre, a11y.RoleSection:
		return n.Name == "" && n.Description == "" && n.States&(a11y.StateFocusable|a11y.StateEditable) == 0 &&
			n.Actions&a11y.ActDefault == 0
	}
	return false
}

// axSkipped reports whether a line break child is skipped entirely (it
// carries no element and no children).
func axSkipped(n *a11y.Node) bool { return n.Role == a11y.RoleLineBreak }

// axNode looks a node up (nil if its tree or the node is gone).
func axNode(h *a11y.Hub, ref a11y.NodeRef) (*a11y.Mirror, a11y.Node, bool) {
	m := h.Tree(ref.Tree)
	if m == nil {
		return nil, a11y.Node{}, false
	}
	n, ok := m.Node(ref.Node)
	return m, n, ok
}

// axRawChildren returns the direct children of ref in the a11y model:
// the node's children, then the root of its grafted child tree.
func axRawChildren(h *a11y.Hub, ref a11y.NodeRef) []a11y.NodeRef {
	m, n, ok := axNode(h, ref)
	if !ok {
		return nil
	}
	ids := m.Children(ref.Node)
	out := make([]a11y.NodeRef, 0, len(ids)+1)
	for _, c := range ids {
		out = append(out, a11y.NodeRef{Tree: ref.Tree, Node: c})
	}
	if n.ChildTree != 0 {
		if ct := h.Tree(n.ChildTree); ct != nil {
			if r := ct.Doc().Root; r != 0 && ct.Has(r) {
				out = append(out, a11y.NodeRef{Tree: n.ChildTree, Node: r})
			}
		}
	}
	return out
}

// axLeaf reports whether n is exposed without its content: roles whose
// children are presentational (ARIA "Children Presentational", WebKit's
// canHaveChildren) such as buttons, check boxes, radio buttons, tabs,
// images and sliders, so VoiceOver reads one control instead of "button,
// group". Interactive children stay (a browser tab's Close button,
// axChildren). A collapsed pop-up button (select, menu button) hides its
// options; an expanded one shows them.
func axLeaf(n *a11y.Node) bool {
	switch n.Role {
	case a11y.RoleToggleButton, a11y.RoleCheckBox, a11y.RoleSwitch, a11y.RoleRadio, a11y.RoleTab,
		a11y.RoleImage, a11y.RoleSlider, a11y.RoleProgressBar, a11y.RoleMeter, a11y.RoleSeparator,
		a11y.RoleDisclosureTriangle, a11y.RoleStaticText, a11y.RoleOption:
		return true
	case a11y.RoleButton:
		if n.HasPopup != "" && n.HasPopup != "false" {
			return !n.States.Has(a11y.StateExpanded)
		}
		return true
	case a11y.RoleComboBox:
		return !n.States.Has(a11y.StateEditable) && !n.States.Has(a11y.StateExpanded)
	}
	return false
}

// axChildren returns the exposed children of ref: flattened children
// are replaced by their own exposed children.
func axChildren(h *a11y.Hub, ref a11y.NodeRef) []a11y.NodeRef {
	_, n, ok := axNode(h, ref)
	if ok && axLeaf(&n) {
		if n.Role == a11y.RoleComboBox || n.Role == a11y.RoleButton && n.HasPopup != "" && n.HasPopup != "false" {
			return nil // collapsed pop-up: its options
		}
		var out []a11y.NodeRef
		axAppendInteractive(h, axRawChildren(h, ref), &out, 0)
		return out
	}
	var out []a11y.NodeRef
	axAppendExposed(h, axRawChildren(h, ref), &out, 0)
	return out
}

// axAppendInteractive appends the interactive descendants of refs (those
// with actions or focus), not looking inside them.
func axAppendInteractive(h *a11y.Hub, refs []a11y.NodeRef, out *[]a11y.NodeRef, depth int) {
	if depth > axMaxDepth || len(*out) >= a11y.MaxChildren {
		return
	}
	for _, c := range refs {
		_, n, ok := axNode(h, c)
		if !ok || axSkipped(&n) {
			continue
		}
		if n.Actions != 0 || n.States.Has(a11y.StateFocusable) {
			*out = append(*out, c)
			continue
		}
		axAppendInteractive(h, axRawChildren(h, c), out, depth+1)
	}
}

func axAppendExposed(h *a11y.Hub, refs []a11y.NodeRef, out *[]a11y.NodeRef, depth int) {
	if depth > axMaxDepth || len(*out) >= a11y.MaxChildren {
		return
	}
	for _, c := range refs {
		_, n, ok := axNode(h, c)
		if !ok || axSkipped(&n) {
			continue
		}
		if axFlattened(&n) {
			axAppendExposed(h, axRawChildren(h, c), out, depth+1)
			continue
		}
		*out = append(*out, c)
	}
}

// axRoots returns the elements shown directly in the window's content
// view: the exposed nodes at the top of the root tree.
func axRoots(h *a11y.Hub) []a11y.NodeRef {
	m := h.Root()
	if m == nil {
		return nil
	}
	r := m.Doc().Root
	if r == 0 || !m.Has(r) {
		return nil
	}
	var out []a11y.NodeRef
	axAppendExposed(h, []a11y.NodeRef{{Tree: m.ID(), Node: r}}, &out, 0)
	return out
}

// axRawParent returns the model parent of ref (crossing from a tree's
// root to its host node); ok false at the top of the root tree.
func axRawParent(h *a11y.Hub, ref a11y.NodeRef) (a11y.NodeRef, bool) {
	_, n, ok := axNode(h, ref)
	if !ok {
		return a11y.NodeRef{}, false
	}
	if n.Parent != 0 {
		return a11y.NodeRef{Tree: ref.Tree, Node: n.Parent}, true
	}
	host := h.Host(ref.Tree)
	if host.Tree == 0 {
		return a11y.NodeRef{}, false
	}
	return host, true
}

// axParent returns the exposed parent of ref; ok false when the parent
// is the content view.
func axParent(h *a11y.Hub, ref a11y.NodeRef) (a11y.NodeRef, bool) {
	cur := ref
	for i := 0; i < axMaxDepth*4; i++ {
		p, ok := axRawParent(h, cur)
		if !ok {
			return a11y.NodeRef{}, false
		}
		_, n, ok := axNode(h, p)
		if !ok {
			return a11y.NodeRef{}, false
		}
		if !axFlattened(&n) {
			return p, true
		}
		cur = p
	}
	return a11y.NodeRef{}, false
}

// axFocus returns the focused node: the root tree's focus, followed into
// grafted trees (the focused web view's document focus).
func axFocus(h *a11y.Hub) (a11y.NodeRef, bool) {
	m := h.Root()
	if m == nil {
		return a11y.NodeRef{}, false
	}
	for i := 0; i < 16 && m != nil; i++ {
		d := m.Doc()
		if d.Focus == 0 {
			return a11y.NodeRef{}, false
		}
		n, ok := m.Node(d.Focus)
		if !ok {
			return a11y.NodeRef{}, false
		}
		ref := a11y.NodeRef{Tree: m.ID(), Node: d.Focus}
		if n.ChildTree == 0 {
			return axExposedSelfOrAncestor(h, ref)
		}
		ct := h.Tree(n.ChildTree)
		if ct == nil || ct.Doc().Focus == 0 {
			// the web view has focus but nothing inside the page: the
			// document itself
			if ct != nil && ct.Doc().Root != 0 {
				return axExposedSelfOrAncestor(h, a11y.NodeRef{Tree: ct.ID(), Node: ct.Doc().Root})
			}
			return axExposedSelfOrAncestor(h, ref)
		}
		m = ct
	}
	return a11y.NodeRef{}, false
}

// axExposedSelfOrAncestor returns ref if it is exposed, else its nearest
// exposed ancestor.
func axExposedSelfOrAncestor(h *a11y.Hub, ref a11y.NodeRef) (a11y.NodeRef, bool) {
	_, n, ok := axNode(h, ref)
	if !ok {
		return a11y.NodeRef{}, false
	}
	out := ref
	if axFlattened(&n) || axSkipped(&n) {
		if out, ok = axParent(h, ref); !ok {
			return a11y.NodeRef{}, false
		}
	}
	// inside a control exposed without its content: the control
	if _, on, ok := axNode(h, out); ok && (on.Actions != 0 || on.States.Has(a11y.StateFocusable)) {
		return out, true
	}
	for p, i := out, 0; i < axMaxDepth; i++ {
		var ok bool
		if p, ok = axParent(h, p); !ok {
			break
		}
		if _, pn, ok := axNode(h, p); ok && axLeaf(&pn) {
			out = p
		}
	}
	return out, true
}

// axWindowRect returns ref's bounds in window device pixels.
func axWindowRect(h *a11y.Hub, ref a11y.NodeRef) (x0, y0, x1, y1 float64, ok bool) {
	m, n, ok := axNode(h, ref)
	if !ok {
		return 0, 0, 0, 0, false
	}
	r := m.ToWindow(n.Bounds)
	return r.Min.X, r.Min.Y, r.Max.X, r.Max.Y, true
}

// axHitTest returns the deepest exposed element containing the window
// device-pixel point (later siblings win: they paint on top).
func axHitTest(h *a11y.Hub, x, y float64) (a11y.NodeRef, bool) {
	var best a11y.NodeRef
	found := false
	visited := 0
	var walk func(refs []a11y.NodeRef, depth int)
	walk = func(refs []a11y.NodeRef, depth int) {
		if depth > axMaxDepth {
			return
		}
		for _, c := range refs {
			if visited >= axMaxVisit {
				return
			}
			visited++
			if x0, y0, x1, y1, ok := axWindowRect(h, c); ok && x1 > x0 && y1 > y0 &&
				x >= x0 && x < x1 && y >= y0 && y < y1 {
				best, found = c, true
			}
			// descendants may overflow their parent: always descend
			walk(axChildren(h, c), depth+1)
		}
	}
	walk(axRoots(h), 0)
	return best, found
}

// AppKit role and subrole strings (the values of the NSAccessibility*
// constants).
const (
	axGroup = "AXGroup"
)

// axRole returns the NSAccessibility role and subrole of n.
func axRole(n *a11y.Node, webArea bool) (role, subrole string) {
	switch n.Role {
	case a11y.RoleRootWebArea:
		if webArea {
			return "AXWebArea", ""
		}
		return axGroup, "AXDocument"
	case a11y.RoleDocument, a11y.RoleGraphicsDocument:
		return axGroup, "AXDocument"
	case a11y.RoleStaticText, a11y.RoleLineBreak:
		return "AXStaticText", ""
	case a11y.RoleHeading:
		return "AXHeading", ""
	case a11y.RoleLink:
		return "AXLink", ""
	case a11y.RoleImage, a11y.RoleSvgRoot, a11y.RoleGraphicsSymbol:
		return "AXImage", ""
	case a11y.RoleCanvas:
		if n.Name != "" {
			return "AXImage", ""
		}
		return axGroup, ""
	case a11y.RoleList, a11y.RoleDirectory, a11y.RoleFeed:
		return "AXList", "AXContentList"
	case a11y.RoleDescriptionList:
		return "AXList", "AXDescriptionList"
	case a11y.RoleListMarker:
		return "AXListMarker", ""
	case a11y.RoleTerm:
		return axGroup, "AXTerm"
	case a11y.RoleDefinition:
		return axGroup, "AXDefinition"
	case a11y.RoleButton:
		if n.HasPopup == "menu" || n.HasPopup == "true" || n.HasPopup == "listbox" {
			return "AXPopUpButton", ""
		}
		if n.States.Has(a11y.StatePressable) {
			return "AXCheckBox", "AXToggle"
		}
		return "AXButton", ""
	case a11y.RoleToggleButton:
		return "AXCheckBox", "AXToggle"
	case a11y.RoleDisclosureTriangle:
		return "AXDisclosureTriangle", ""
	case a11y.RoleCheckBox, a11y.RoleMenuItemCheckBox:
		if n.Role == a11y.RoleMenuItemCheckBox {
			return "AXMenuItem", ""
		}
		return "AXCheckBox", ""
	case a11y.RoleSwitch:
		return "AXCheckBox", "AXSwitch"
	case a11y.RoleRadio:
		return "AXRadioButton", ""
	case a11y.RoleRadioGroup:
		return "AXRadioGroup", ""
	case a11y.RoleTextField, a11y.RoleSearchBox:
		switch {
		case n.States.Has(a11y.StateProtected):
			return "AXTextField", "AXSecureTextField"
		case n.States.Has(a11y.StateMultiline):
			return "AXTextArea", ""
		case n.Role == a11y.RoleSearchBox:
			return "AXTextField", "AXSearchField"
		}
		return "AXTextField", ""
	case a11y.RoleSpinButton:
		return "AXIncrementor", ""
	case a11y.RoleSlider:
		return "AXSlider", ""
	case a11y.RoleComboBox:
		if n.States.Has(a11y.StateEditable) {
			return "AXComboBox", ""
		}
		return "AXPopUpButton", ""
	case a11y.RoleMenuListPopup, a11y.RoleMenu:
		return "AXMenu", ""
	case a11y.RoleMenuBar:
		return "AXMenuBar", ""
	case a11y.RoleMenuItem, a11y.RoleMenuItemRadio:
		return "AXMenuItem", ""
	case a11y.RoleListBox:
		return "AXList", ""
	case a11y.RoleOption:
		return "AXStaticText", ""
	case a11y.RoleTable, a11y.RoleGrid, a11y.RoleTreeGrid:
		return "AXTable", ""
	case a11y.RoleRow:
		return "AXRow", ""
	case a11y.RoleCell, a11y.RoleGridCell, a11y.RoleColumnHeader, a11y.RoleRowHeader:
		return "AXCell", ""
	case a11y.RoleTabList:
		return "AXTabGroup", ""
	case a11y.RoleTab:
		return "AXRadioButton", "AXTabButton"
	case a11y.RoleTabPanel:
		return axGroup, "AXTabPanel"
	case a11y.RoleTree:
		return "AXOutline", ""
	case a11y.RoleTreeItem:
		return "AXRow", "AXOutlineRow"
	case a11y.RoleToolbar:
		return "AXToolbar", ""
	case a11y.RoleSeparator, a11y.RoleSplitter:
		return "AXSplitter", ""
	case a11y.RoleProgressBar:
		return "AXProgressIndicator", ""
	case a11y.RoleMeter:
		return "AXLevelIndicator", ""
	case a11y.RoleScrollBar:
		return "AXScrollBar", ""
	case a11y.RoleColorWell:
		return "AXColorWell", ""
	case a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime:
		return "AXDateField", ""
	case a11y.RoleBanner:
		return axGroup, "AXLandmarkBanner"
	case a11y.RoleNavigation:
		return axGroup, "AXLandmarkNavigation"
	case a11y.RoleMain:
		return axGroup, "AXLandmarkMain"
	case a11y.RoleContentInfo:
		return axGroup, "AXLandmarkContentInfo"
	case a11y.RoleComplementary:
		return axGroup, "AXLandmarkComplementary"
	case a11y.RoleRegion:
		return axGroup, "AXLandmarkRegion"
	case a11y.RoleSearch:
		return axGroup, "AXLandmarkSearch"
	case a11y.RoleForm:
		if n.Name != "" {
			return axGroup, "AXLandmarkForm"
		}
		return axGroup, ""
	case a11y.RoleArticle:
		return axGroup, "AXDocumentArticle"
	case a11y.RoleNote:
		return axGroup, "AXDocumentNote"
	case a11y.RoleMath, a11y.RoleMathMLMath:
		return axGroup, "AXDocumentMath"
	case a11y.RoleDialog:
		return axGroup, "AXApplicationDialog"
	case a11y.RoleAlertDialog:
		return axGroup, "AXApplicationAlertDialog"
	case a11y.RoleAlert:
		return axGroup, "AXApplicationAlert"
	case a11y.RoleStatus:
		return axGroup, "AXApplicationStatus"
	case a11y.RoleLog:
		return axGroup, "AXApplicationLog"
	case a11y.RoleMarquee:
		return axGroup, "AXApplicationMarquee"
	case a11y.RoleTimer:
		return axGroup, "AXApplicationTimer"
	case a11y.RoleTooltip:
		return axGroup, "AXUserInterfaceTooltip"
	case a11y.RoleApplication:
		return axGroup, "AXLandmarkApplication"
	}
	return axGroup, ""
}

// axRoleDescription returns the role description for roles AppKit's
// NSAccessibilityRoleDescription does not know (AXHeading, landmarks,
// ...), or the page's aria-roledescription; "" lets AppKit describe the
// role.
func axRoleDescription(n *a11y.Node, role, subrole string) string {
	if n.RoleDescription != "" {
		return n.RoleDescription
	}
	switch subrole {
	case "AXLandmarkBanner":
		return "banner"
	case "AXLandmarkNavigation":
		return "navigation"
	case "AXLandmarkMain":
		return "main"
	case "AXLandmarkContentInfo":
		return "content information"
	case "AXLandmarkComplementary":
		return "complementary"
	case "AXLandmarkRegion":
		return "region"
	case "AXLandmarkSearch":
		return "search"
	case "AXLandmarkForm":
		return "form"
	case "AXDocumentArticle":
		return "article"
	case "AXDocumentNote":
		return "note"
	case "AXDocumentMath":
		return "math"
	case "AXApplicationDialog":
		return "dialog"
	case "AXApplicationAlertDialog":
		return "alert dialog"
	case "AXApplicationAlert":
		return "alert"
	case "AXApplicationStatus":
		return "status"
	case "AXApplicationLog":
		return "log"
	case "AXApplicationTimer":
		return "timer"
	case "AXApplicationMarquee":
		return "marquee"
	case "AXUserInterfaceTooltip":
		return "tooltip"
	case "AXTabPanel":
		return "tab panel"
	case "AXTerm":
		return "term"
	case "AXDefinition":
		return "definition"
	case "AXDescriptionList":
		return "description list"
	case "AXTabButton":
		return "tab"
	case "AXSwitch":
		return "switch"
	}
	switch role {
	case "AXHeading":
		return "heading"
	case "AXWebArea":
		return "HTML content"
	case "AXLink":
		return "link"
	case "AXListMarker":
		return "list marker"
	}
	return ""
}

// axValueKind is the type of an element's AXValue.
type axValueKind uint8

const (
	axValueNone axValueKind = iota
	axValueString
	axValueInt
	axValueFloat
)

// axValue is an element's AXValue.
type axValue struct {
	Kind axValueKind
	S    string
	I    int64
	F    float64
}

// axIsText reports whether n's AXValue is editable or static text that
// the text-range attributes describe.
func axIsText(n *a11y.Node) bool {
	return n.Role.IsTextField() || n.Role == a11y.RoleStaticText ||
		n.Role == a11y.RoleComboBox && n.States.Has(a11y.StateEditable)
}

// axValueOf returns n's AXValue.
func axValueOf(n *a11y.Node) axValue {
	switch n.Role {
	case a11y.RoleStaticText:
		return axValue{Kind: axValueString, S: n.Name}
	case a11y.RoleCheckBox, a11y.RoleRadio, a11y.RoleSwitch, a11y.RoleMenuItemCheckBox, a11y.RoleMenuItemRadio:
		return axValue{Kind: axValueInt, I: axCheckValue(n)}
	case a11y.RoleToggleButton:
		return axValue{Kind: axValueInt, I: axPressValue(n)}
	case a11y.RoleButton:
		if n.States.Has(a11y.StatePressable) {
			return axValue{Kind: axValueInt, I: axPressValue(n)}
		}
		return axValue{}
	case a11y.RoleTab:
		if n.States.Has(a11y.StateSelected) {
			return axValue{Kind: axValueInt, I: 1}
		}
		return axValue{Kind: axValueInt, I: 0}
	case a11y.RoleHeading:
		if n.Level > 0 {
			return axValue{Kind: axValueInt, I: int64(n.Level)}
		}
		return axValue{}
	case a11y.RoleSlider, a11y.RoleProgressBar, a11y.RoleMeter, a11y.RoleScrollBar:
		if n.HasRange {
			return axValue{Kind: axValueFloat, F: n.ValueNow}
		}
	case a11y.RoleSpinButton:
		if n.Value == "" && n.HasRange {
			return axValue{Kind: axValueFloat, F: n.ValueNow}
		}
	case a11y.RoleLink, a11y.RoleImage, a11y.RoleRootWebArea:
		return axValue{}
	}
	if n.Value != "" || axIsText(n) {
		return axValue{Kind: axValueString, S: n.Value}
	}
	return axValue{}
}

func axCheckValue(n *a11y.Node) int64 {
	switch {
	case n.States.Has(a11y.StateMixed):
		return 2
	case n.States.Has(a11y.StateChecked):
		return 1
	}
	return 0
}

func axPressValue(n *a11y.Node) int64 {
	switch {
	case n.States.Has(a11y.StateMixed):
		return 2
	case n.States.Has(a11y.StatePressed):
		return 1
	}
	return 0
}

// axLabel returns n's AXDescription (accessibilityLabel): the
// accessible name, except for static text whose name is its value.
func axLabel(n *a11y.Node) string {
	if n.Role == a11y.RoleStaticText || n.Role == a11y.RoleLineBreak {
		return ""
	}
	return n.Name
}

// axText returns the text the text-range attributes describe.
func axText(n *a11y.Node) string {
	if n.Role == a11y.RoleStaticText {
		return n.Name
	}
	return n.Value
}

// axUTF16Len returns the length of s in UTF-16 code units.
func axUTF16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// axRunesToUTF16 converts a rune offset in s to UTF-16 units (clamped).
func axRunesToUTF16(s string, off int) int {
	if off <= 0 {
		return 0
	}
	u, i := 0, 0
	for _, r := range s {
		if i >= off {
			break
		}
		if r >= 0x10000 {
			u += 2
		} else {
			u++
		}
		i++
	}
	return u
}

// axUTF16ToRunes converts a UTF-16 offset in s to runes (clamped; an
// offset inside a surrogate pair maps to the rune's end).
func axUTF16ToRunes(s string, off int) int {
	if off <= 0 {
		return 0
	}
	u, i := 0, 0
	for _, r := range s {
		if u >= off {
			break
		}
		if r >= 0x10000 {
			u += 2
		} else {
			u++
		}
		i++
	}
	return i
}

// axSubstringUTF16 returns s[loc, loc+n) in UTF-16 units (clamped).
func axSubstringUTF16(s string, loc, n uint64) string {
	u := utf16.Encode([]rune(s))
	if loc > uint64(len(u)) {
		return ""
	}
	end := loc + n
	if n > uint64(len(u)) || end > uint64(len(u)) {
		end = uint64(len(u))
	}
	return string(utf16.Decode(u[loc:end]))
}

// axSelection returns n's selected range in runes: the field's own
// selection, else the caret when the document caret is in n, else
// (len, 0).
func axSelection(n *a11y.Node, d a11y.DocState) (start, length int) {
	if n.Role != a11y.RoleStaticText && n.SelStart >= 0 && n.SelEnd >= 0 {
		s, e := int(n.SelStart), int(n.SelEnd)
		if s > e {
			s, e = e, s
		}
		return s, e - s
	}
	if d.Caret.Node == n.ID && d.Caret.Node != 0 {
		return d.Caret.Offset, 0
	}
	return len([]rune(axText(n))), 0
}

// axLineOf returns the 0-based line number of rune offset off in s.
func axLineOf(s string, off int) int {
	line, i := 0, 0
	for _, r := range s {
		if i >= off {
			break
		}
		if r == '\n' {
			line++
		}
		i++
	}
	return line
}

// Notification names (values of the NSAccessibility*Notification
// constants).
const (
	axNoteFocus           = "AXFocusedUIElementChanged"
	axNoteValue           = "AXValueChanged"
	axNoteTitle           = "AXTitleChanged"
	axNoteLayout          = "AXLayoutChanged"
	axNoteSelectedText    = "AXSelectedTextChanged"
	axNoteSelectedKids    = "AXSelectedChildrenChanged"
	axNoteAnnouncement    = "AXAnnouncementRequested"
	axNoteDestroyed       = "AXUIElementDestroyed"
	axNoteCreated         = "AXCreated"
	axNoteLoadComplete    = "AXLoadComplete"
	axNoteExpanded        = "AXRowExpanded"
	axNoteCollapsed       = "AXRowCollapsed"
	axNoteMenuOpened      = "AXMenuOpened"
	axNoteMenuClosed      = "AXMenuClosed"
	axNoteLiveRegion      = "AXLiveRegionChanged"
	axNoteInvalidStatus   = "AXInvalidStatusChanged"
	axNoteExpandedChanged = "AXExpandedChanged"
)

// axNote is a notification to post: on Node (in the event's tree), or
// on the window's content view when Window is set. Announcement is the
// text of an AXAnnouncementRequested, with Priority (10 low, 50 medium,
// 90 high).
type axNote struct {
	Name         string
	Node         a11y.NodeID
	Window       bool
	Announcement string
	Priority     int
	Sweep        bool // structure changed: drop elements of removed nodes
}

// axNotes maps a batch of events of one tree to notifications.
// Structural changes are coalesced into one AXLayoutChanged on the
// window.
func axNotes(evs []a11y.Event) []axNote {
	var out []axNote
	layout := false
	for _, e := range evs {
		switch e.Kind {
		case a11y.EventFocus:
			out = append(out, axNote{Name: axNoteFocus, Node: e.Node})
		case a11y.EventValueChanged, a11y.EventTextInserted, a11y.EventTextRemoved:
			out = append(out, axNote{Name: axNoteValue, Node: e.Node})
		case a11y.EventNameChanged:
			out = append(out, axNote{Name: axNoteTitle, Node: e.Node})
		case a11y.EventCaretMoved, a11y.EventTextSelectionChanged:
			out = append(out, axNote{Name: axNoteSelectedText, Node: e.Node})
		case a11y.EventSelectedChildrenChanged:
			out = append(out, axNote{Name: axNoteSelectedKids, Node: e.Node})
		case a11y.EventStateChanged:
			switch e.State {
			case a11y.StateChecked, a11y.StateMixed, a11y.StatePressed, a11y.StateSelected:
				out = append(out, axNote{Name: axNoteValue, Node: e.Node})
			case a11y.StateExpanded, a11y.StateCollapsed:
				if e.State == a11y.StateExpanded {
					n := axNoteCollapsed
					if e.On {
						n = axNoteExpanded
					}
					out = append(out, axNote{Name: n, Node: e.Node})
					out = append(out, axNote{Name: axNoteExpandedChanged, Node: e.Node})
				}
			case a11y.StateInvalid:
				out = append(out, axNote{Name: axNoteInvalidStatus, Node: e.Node})
			}
		case a11y.EventLiveRegionChanged:
			if e.Text != "" && e.Str != "off" {
				p := 50
				if e.Str == "assertive" {
					p = 90
				}
				out = append(out, axNote{Name: axNoteAnnouncement, Window: true, Announcement: e.Text, Priority: p})
			}
			out = append(out, axNote{Name: axNoteLiveRegion, Node: e.Node})
		case a11y.EventAlert:
			txt := e.Text
			out = append(out, axNote{Name: axNoteAnnouncement, Window: true, Announcement: txt, Priority: 90})
		case a11y.EventLoadComplete:
			out = append(out, axNote{Name: axNoteLoadComplete, Node: e.Node})
			layout = true
		case a11y.EventMenuPopupStart:
			out = append(out, axNote{Name: axNoteMenuOpened, Node: e.Node})
		case a11y.EventMenuPopupEnd:
			out = append(out, axNote{Name: axNoteMenuClosed, Node: e.Node})
		case a11y.EventChildrenChanged, a11y.EventDocumentChanged, a11y.EventRoleChanged, a11y.EventBoundsChanged:
			layout = true
		}
	}
	if layout {
		out = append(out, axNote{Name: axNoteLayout, Window: true, Sweep: true})
	}
	return out
}

// axSelectorAllowed reports whether an action/setter selector applies to
// n (isAccessibilitySelectorAllowed:), so elements advertise only their
// real actions.
func axSelectorAllowed(n *a11y.Node, selector string) bool {
	switch selector {
	case "accessibilityPerformPress":
		return n.Actions&a11y.ActDefault != 0
	case "accessibilityPerformIncrement", "accessibilityPerformDecrement":
		return n.Actions&a11y.ActIncrement != 0
	case "accessibilityPerformShowMenu":
		return n.Actions&a11y.ActShowMenu != 0
	case "setAccessibilityValue:":
		return n.Actions&a11y.ActSetValue != 0 && n.States&a11y.StateReadOnly == 0
	case "setAccessibilityFocused:":
		return n.States.Has(a11y.StateFocusable) || n.Actions&a11y.ActFocus != 0
	case "setAccessibilitySelectedTextRange:":
		return axIsText(n) && n.Role != a11y.RoleStaticText
	case "isAccessibilityExpanded":
		// Only nodes with an expanded/collapsed state: answering NO for
		// every element makes VoiceOver say "collapsed" everywhere.
		return n.States&(a11y.StateExpanded|a11y.StateCollapsed) != 0
	case "isAccessibilitySelected":
		return n.States&(a11y.StateSelectable|a11y.StateSelected) != 0
	case "isAccessibilityRequired":
		return n.States.Has(a11y.StateRequired)
	case "accessibilityPerformConfirm", "accessibilityPerformCancel", "accessibilityPerformRaise",
		"accessibilityPerformPick", "accessibilityPerformDelete":
		return false
	}
	return true
}
