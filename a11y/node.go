package a11y

import "browser/internal/geom"

// TreeID identifies one accessibility tree in a Hub (the browser chrome,
// one per tab document).
type TreeID uint32

// NodeID identifies a node within its tree. 0 is "no node". IDs are
// stable for the lifetime of the DOM node (or chrome widget) a node
// represents, and are not reused within a tree.
type NodeID int64

// NameFrom tells where a node's accessible name came from (accname 1.2).
type NameFrom uint8

const (
	NameFromNone           NameFrom = iota
	NameFromAttribute               // aria-label, alt, title as main source, value of buttons
	NameFromRelatedElement          // aria-labelledby, <label>, <legend>, <caption>, <figcaption>
	NameFromContents                // descendants
	NameFromTitle                   // title attribute (tooltip)
	NameFromPlaceholder             // placeholder / aria-placeholder
	NameFromValue                   // button value
	NameFromProhibited              // name computed but not exposed (role prohibits it)
)

// Node is one accessibility node: a value snapshot, safe to copy and to
// share between goroutines once published in a Mirror.
type Node struct {
	ID       NodeID
	Parent   NodeID
	Children []NodeID
	// ChildTree, when non-zero, grafts the root of that tree below this
	// node, after Children (an iframe's document, a tab's document under
	// the browser window).
	ChildTree TreeID

	Role            Role
	Name            string
	NameFrom        NameFrom
	Description     string
	Value           string // text field contents, slider value text, select's selected option, link URL is in URL
	Placeholder     string
	RoleDescription string // aria-roledescription
	KeyShortcuts    string // aria-keyshortcuts
	AccessKey       string
	Tag             string // HTML local name ("" for text and chrome nodes)
	Lang            string
	InputType       string // type of an <input>
	HasPopup        string // aria-haspopup token ("menu", "listbox", ...), "" if none
	AutoComplete    string // aria-autocomplete
	Current         string // aria-current token, "" if false
	Live            string // aria-live politeness of the region containing the node ("" off)
	LiveRelevant    string
	URL             string // links, images (src), the document (URL)
	States          State

	// Bounds is the border box in the tree's coordinate space: CSS px of
	// the top-level document (scroll offset not applied: a Mirror maps it
	// to window pixels with its transform).
	Bounds geom.Rect

	Level, PosInSet, SetSize int32 // heading/tree level, position in a set (0 = none)

	HasRange                     bool
	ValueMin, ValueMax, ValueNow float64
	ValueStep                    float64

	// Tables (0-based; -1 when unknown).
	RowIndex, ColIndex, RowSpan, ColSpan int32
	RowCount, ColCount                   int32

	// Relations (targets in the same tree).
	LabelledBy, DescribedBy, Controls, FlowTo, Details, ErrorMessage, LabelFor, Owns []NodeID

	// Text selection inside a text field (offsets in runes of Value),
	// -1 when the field has no selection.
	SelStart, SelEnd int32

	Actions ActionSet
}

// ActionSet is the set of actions a node supports.
type ActionSet uint32

const (
	ActDefault        ActionSet = 1 << iota // click / press / jump / activate
	ActFocus                                // focusable
	ActSetValue                             // editable value
	ActExpand                               // expand/collapse
	ActIncrement                            // slider/spinbutton
	ActScrollIntoView                       // any rendered node
	ActSelect                               // option, tab
	ActShowMenu                             // context menu
)

// DefaultActionName returns the verb a screen reader announces for the
// node's default action (as Chromium: "click", "press", "jump",
// "activate", "check", "uncheck", "select", "open", "expand", "collapse").
func (n *Node) DefaultActionName() string {
	if n.Actions&ActDefault == 0 {
		return ""
	}
	switch n.Role {
	case RoleLink:
		return "jump"
	case RoleCheckBox, RoleSwitch, RoleMenuItemCheckBox:
		if n.States.Has(StateChecked) {
			return "uncheck"
		}
		return "check"
	case RoleRadio, RoleMenuItemRadio, RoleOption, RoleTab, RoleTreeItem:
		return "select"
	case RoleButton, RoleToggleButton:
		return "press"
	case RoleComboBox:
		return "open"
	case RoleDisclosureTriangle:
		if n.States.Has(StateExpanded) {
			return "collapse"
		}
		return "expand"
	case RoleTextField, RoleSearchBox, RoleSpinButton:
		return "activate"
	}
	return "click"
}

// Position is a text position: a node and a rune offset into its text
// (Name of a text leaf, Value of a text field).
type Position struct {
	Node   NodeID
	Offset int
}

// EventKind is the type of an accessibility event.
type EventKind uint8

const (
	EventFocus                   EventKind = iota + 1 // Node got focus
	EventStateChanged                                 // State flipped on Node (State, On)
	EventChildrenChanged                              // Node's children changed (Child added if On, else removed; Index)
	EventTextInserted                                 // text inserted into Node (Offset, Text)
	EventTextRemoved                                  // text removed from Node (Offset, Text)
	EventCaretMoved                                   // caret now at (Node, Offset)
	EventTextSelectionChanged                         // text selection changed in Node
	EventNameChanged                                  // Node's name changed
	EventDescriptionChanged                           // Node's description changed
	EventValueChanged                                 // Node's value (text or range) changed
	EventRoleChanged                                  // Node's role changed
	EventSelectedChildrenChanged                      // selection in a container (listbox, tablist, select) changed
	EventLiveRegionChanged                            // a live region changed: Text is what to announce, Politeness in Str
	EventAlert                                        // an alert appeared (role=alert, alertdialog)
	EventLoadComplete                                 // document finished loading
	EventLoadStart                                    // navigation started
	EventBoundsChanged                                // Node moved/resized
	EventMenuPopupStart                               // a menu/listbox popup opened
	EventMenuPopupEnd                                 // it closed
	EventDocumentChanged                              // the tree was replaced (new document)
	EventActiveDescendantChanged                      // aria-activedescendant moved (Child)
	EventScrolled                                     // the document or a scroller scrolled
)

// Event is one accessibility event, delivered with the Update that
// carries the node data it refers to.
type Event struct {
	Kind   EventKind
	Node   NodeID
	Child  NodeID
	Index  int
	State  State
	On     bool
	Offset int
	Text   string
	Str    string
}

// Update is a batch of changes to one tree, produced on the page's loop
// (or the ui goroutine) and applied to a Mirror.
type Update struct {
	// Reset drops every node before applying Nodes (a new document).
	Reset bool
	Root  NodeID
	// Nodes are full copies of new or changed nodes. A node's Children
	// must all be present in the tree after the update.
	Nodes []Node
	// Removed lists nodes that left the tree (their subtrees too, which
	// need not be listed).
	Removed []NodeID
	Events  []Event

	// Document state (always set).
	Focus            NodeID   // focused node (0 none)
	Caret            Position // caret (text fields, contenteditable, caret browsing); Node 0 none
	SelAnchor        Position // document text selection (Node 0 none)
	SelFocus         Position
	ScrollX, ScrollY float64 // top-level viewport scroll, CSS px
	Scale            float64 // device px per CSS px (zoom × display scale)
	ViewW, ViewH     float64 // viewport size, CSS px
	Title, URL       string
	Loading          bool
}

// Action is a request from an assistive technology.
type Action struct {
	Kind   ActionKind
	Node   NodeID
	Str    string  // SetValue
	Start  int     // SetSelection / SetCaret / ScrollToPoint x
	End    int     // SetSelection / ScrollToPoint y
	Number float64 // SetValue for range widgets
}

// ActionKind is the type of an Action.
type ActionKind uint8

const (
	DoDefault         ActionKind = iota + 1 // click / press / jump
	DoFocus                                 // move focus to Node
	DoBlur                                  // blur
	DoSetValue                              // replace the value of a text field (Str) or range (Number)
	DoSetSelection                          // select [Start, End) of Node's text (runes)
	DoSetCaret                              // put the caret at Start in Node's text
	DoScrollIntoView                        // scroll Node into view
	DoScrollToPoint                         // scroll so Node's top-left is at window point (Start, End) device px
	DoExpand                                // expand
	DoCollapse                              // collapse
	DoIncrement                             // slider/spinbutton step up
	DoDecrement                             // step down
	DoShowContextMenu                       // context menu
	DoSelect                                // select an option / tab
	DoReplaceText                           // EditableText: replace [Start, End) with Str
)

// Handler performs actions on a tree's source (the page loop, the ui).
// Calls come from bridge goroutines: implementations must not block on
// the source (post the work instead) and must ignore unknown nodes.
type Handler interface {
	Do(a Action) bool // false: unsupported/unknown node
}

// TextQuerier optionally answers geometric text queries synchronously
// (called from bridge goroutines; implementations bound their wait).
type TextQuerier interface {
	// CharRects returns the bounds (tree coordinates) of the runes
	// [start, end) of node's text; nil when unknown.
	CharRects(node NodeID, start, end int) []geom.Rect
	// OffsetAt returns the rune offset in node's text nearest to the
	// tree-coordinate point, -1 when unknown.
	OffsetAt(node NodeID, x, y float64) int
}
