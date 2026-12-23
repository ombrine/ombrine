package windows

// Portable part of the UI Automation provider (uia_windows.go): UIA ids,
// the mapping from the a11y model to UIA control types, properties and
// patterns, and the tree navigation over an a11y.Hub. No Win32 here, so
// it is unit-tested on every OS.

import (
	"strconv"
	"strings"

	"browser/a11y"
	"browser/internal/geom"
)

// UIA control type ids.
const (
	uiaButton      = 50000
	uiaCalendar    = 50001
	uiaCheckBox    = 50002
	uiaComboBox    = 50003
	uiaEdit        = 50004
	uiaHyperlink   = 50005
	uiaImage       = 50006
	uiaListItem    = 50007
	uiaList        = 50008
	uiaMenu        = 50009
	uiaMenuBar     = 50010
	uiaMenuItem    = 50011
	uiaProgressBar = 50012
	uiaRadioButton = 50013
	uiaScrollBar   = 50014
	uiaSlider      = 50015
	uiaSpinner     = 50016
	uiaStatusBar   = 50017
	uiaTab         = 50018
	uiaTabItem     = 50019
	uiaText        = 50020
	uiaToolBar     = 50021
	uiaToolTip     = 50022
	uiaTree        = 50023
	uiaTreeItem    = 50024
	uiaCustom      = 50025
	uiaGroup       = 50026
	uiaDataGrid    = 50028
	uiaDataItem    = 50029
	uiaDocument    = 50030
	uiaWindow      = 50032
	uiaPane        = 50033
	uiaHeader      = 50034
	uiaHeaderItem  = 50035
	uiaTable       = 50036
	uiaTitleBar    = 50037
	uiaSeparator   = 50038
)

// UIA property ids.
const (
	propRuntimeID             = 30000
	propBoundingRectangle     = 30001
	propProcessID             = 30002
	propControlType           = 30003
	propLocalizedControlType  = 30004
	propName                  = 30005
	propAcceleratorKey        = 30006
	propAccessKey             = 30007
	propHasKeyboardFocus      = 30008
	propIsKeyboardFocusable   = 30009
	propIsEnabled             = 30010
	propAutomationID          = 30011
	propClassName             = 30012
	propHelpText              = 30013
	propCulture               = 30015
	propIsControlElement      = 30016
	propIsContentElement      = 30017
	propLabeledBy             = 30018
	propIsPassword            = 30019
	propNativeWindowHandle    = 30020
	propItemType              = 30021
	propIsOffscreen           = 30022
	propOrientation           = 30023
	propFrameworkID           = 30024
	propIsRequiredForForm     = 30025
	propItemStatus            = 30026
	propValueValue            = 30045
	propValueIsReadOnly       = 30046
	propRangeValueValue       = 30047
	propRangeValueIsReadOnly  = 30048
	propRangeValueMinimum     = 30049
	propRangeValueMaximum     = 30050
	propRangeValueLargeChange = 30051
	propRangeValueSmallChange = 30052
	propExpandCollapseState   = 30070
	propSelectionItemSelected = 30079
	propToggleState           = 30086
	propAriaRole              = 30101
	propAriaProperties        = 30102
	propIsDataValidForForm    = 30103
	propControllerFor         = 30104
	propDescribedBy           = 30105
	propFlowsTo               = 30106
	propLiveSetting           = 30135
	propPositionInSet         = 30152
	propSizeOfSet             = 30153
	propLevel                 = 30154
	propLandmarkType          = 30157
	propLocalizedLandmarkType = 30158
	propFullDescription       = 30159
	propHeadingLevel          = 30173
	propIsDialog              = 30174
)

// UIA pattern ids.
const (
	patInvoke         = 10000
	patSelection      = 10001
	patValue          = 10002
	patRangeValue     = 10003
	patExpandCollapse = 10005
	patSelectionItem  = 10010
	patToggle         = 10015
	patScrollItem     = 10017
)

// UIA event ids.
const (
	evStructureChanged       = 20002
	evMenuOpened             = 20003
	evPropertyChanged        = 20004
	evFocusChanged           = 20005
	evMenuClosed             = 20007
	evSelectionItemSelected  = 20012
	evSelectionInvalidated   = 20013
	evSystemAlert            = 20023
	evLiveRegionChanged      = 20024
	structureChildrenInvalid = 2
	uiaAppendRuntimeID       = 3
	landmarkCustom           = 80000
	landmarkForm             = 80001
	landmarkMain             = 80002
	landmarkNavigation       = 80003
	landmarkSearch           = 80004
	headingLevelNone         = 80050
	headingLevel1            = 80051
	toggleOff, toggleOn      = 0, 1
	toggleIndeterminate      = 2
	expandCollapsed          = 0
	expandExpanded           = 1
	expandLeaf               = 3
	liveOff, livePolite      = 0, 1
	liveAssertive            = 2
	orientationHorizontal    = 1
	orientationVertical      = 2
	maxHitTestVisits         = 200000
	maxNavDepth              = 4096
	maxRuntimeIDParts        = 4
	maxFocusHops             = 16
	maxRelationTargets       = 64
	maxUIAString             = 1 << 20
	maxQueuedUIAEvents       = 4096
)

// uiaControlType maps a role to a UIA control type, following Chromium's
// AXPlatformNodeWin mapping.
func uiaControlType(r a11y.Role) int32 {
	switch r {
	case a11y.RoleButton, a11y.RoleToggleButton, a11y.RoleDisclosureTriangle:
		return uiaButton
	case a11y.RoleCheckBox, a11y.RoleSwitch:
		return uiaCheckBox
	case a11y.RoleComboBox:
		return uiaComboBox
	case a11y.RoleTextField, a11y.RoleSearchBox:
		return uiaEdit
	case a11y.RoleLink:
		return uiaHyperlink
	case a11y.RoleImage, a11y.RoleCanvas, a11y.RoleSvgRoot, a11y.RoleGraphicsDocument, a11y.RoleGraphicsSymbol:
		return uiaImage
	case a11y.RoleListItem, a11y.RoleOption, a11y.RoleTerm, a11y.RoleDefinition:
		return uiaListItem
	case a11y.RoleList, a11y.RoleListBox, a11y.RoleDescriptionList, a11y.RoleMenuListPopup, a11y.RoleDirectory, a11y.RoleFeed:
		return uiaList
	case a11y.RoleMenu:
		return uiaMenu
	case a11y.RoleMenuBar:
		return uiaMenuBar
	case a11y.RoleMenuItem, a11y.RoleMenuItemCheckBox, a11y.RoleMenuItemRadio:
		return uiaMenuItem
	case a11y.RoleProgressBar, a11y.RoleMeter:
		return uiaProgressBar
	case a11y.RoleRadio:
		return uiaRadioButton
	case a11y.RoleScrollBar:
		return uiaScrollBar
	case a11y.RoleSlider:
		return uiaSlider
	case a11y.RoleSpinButton:
		return uiaSpinner
	case a11y.RoleStatusBar:
		return uiaStatusBar
	case a11y.RoleTabList:
		return uiaTab
	case a11y.RoleTab:
		return uiaTabItem
	case a11y.RoleStaticText, a11y.RoleLineBreak, a11y.RoleLabelText, a11y.RoleLegend, a11y.RoleCaption,
		a11y.RoleFigcaption, a11y.RoleHeading, a11y.RoleTime, a11y.RoleAbbr, a11y.RoleListMarker,
		a11y.RoleTimer, a11y.RoleStatus, a11y.RoleRubyAnnotation:
		return uiaText
	case a11y.RoleToolbar:
		return uiaToolBar
	case a11y.RoleTooltip:
		return uiaToolTip
	case a11y.RoleTree:
		return uiaTree
	case a11y.RoleTreeItem:
		return uiaTreeItem
	case a11y.RoleGrid, a11y.RoleTreeGrid:
		return uiaDataGrid
	case a11y.RoleCell, a11y.RoleGridCell:
		return uiaDataItem
	case a11y.RoleColumnHeader, a11y.RoleRowHeader:
		return uiaHeaderItem
	case a11y.RoleTable:
		return uiaTable
	case a11y.RoleRootWebArea, a11y.RoleDocument, a11y.RoleArticle, a11y.RoleIframe:
		return uiaDocument
	case a11y.RoleWindow, a11y.RoleDialog, a11y.RoleAlertDialog:
		return uiaWindow
	case a11y.RoleWebView, a11y.RolePane:
		return uiaPane
	case a11y.RoleTitleBar:
		return uiaTitleBar
	case a11y.RoleSeparator, a11y.RoleSplitter:
		return uiaSeparator
	case a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime:
		return uiaEdit
	case a11y.RoleColorWell:
		return uiaButton
	case a11y.RoleCode, a11y.RoleEmphasis, a11y.RoleStrong, a11y.RoleMark, a11y.RoleDeletion,
		a11y.RoleInsertion, a11y.RoleSubscript, a11y.RoleSuperscript:
		return uiaText
	case a11y.RoleUnknown, a11y.RoleNone, a11y.RoleGeneric, a11y.RoleRow, a11y.RoleRowGroup:
		return uiaGroup
	}
	return uiaGroup
}

// uiaLocalizedType is the LocalizedControlType string: the author's
// aria-roledescription, else a readable name of the role where the
// control type alone would lose it (as Chromium does).
func uiaLocalizedType(n *a11y.Node) string {
	if n.RoleDescription != "" {
		return n.RoleDescription
	}
	switch n.Role {
	case a11y.RoleHeading:
		return "heading"
	case a11y.RoleBanner:
		return "banner"
	case a11y.RoleNavigation:
		return "navigation"
	case a11y.RoleMain:
		return "main"
	case a11y.RoleContentInfo:
		return "content information"
	case a11y.RoleComplementary:
		return "complementary"
	case a11y.RoleRegion:
		return "region"
	case a11y.RoleSearch:
		return "search"
	case a11y.RoleForm:
		return "form"
	case a11y.RoleArticle:
		return "article"
	case a11y.RoleParagraph:
		return "paragraph"
	case a11y.RoleBlockquote:
		return "blockquote"
	case a11y.RoleFigure:
		return "figure"
	case a11y.RoleDialog, a11y.RoleAlertDialog:
		return "dialog"
	case a11y.RoleAlert:
		return "alert"
	case a11y.RoleStatus:
		return "status"
	case a11y.RoleLog:
		return "log"
	case a11y.RoleTimer:
		return "timer"
	case a11y.RoleMarquee:
		return "marquee"
	case a11y.RoleMath, a11y.RoleMathMLMath:
		return "math"
	case a11y.RoleNote:
		return "note"
	case a11y.RoleTabPanel:
		return "tab panel"
	case a11y.RoleSwitch:
		return "switch"
	case a11y.RoleSearchBox:
		return "search box"
	case a11y.RoleMeter:
		return "meter"
	case a11y.RoleTerm:
		return "term"
	case a11y.RoleDefinition:
		return "definition"
	case a11y.RoleDescriptionList:
		return "description list"
	case a11y.RoleVideo:
		return "video"
	case a11y.RoleAudio:
		return "audio"
	case a11y.RoleDetails:
		return "details"
	case a11y.RoleColorWell:
		return "color picker"
	case a11y.RoleDate:
		return "date picker"
	case a11y.RoleDateTime:
		return "local date and time picker"
	case a11y.RoleInputTime:
		return "time picker"
	case a11y.RoleTime:
		return "time"
	case a11y.RoleMark:
		return "highlight"
	case a11y.RoleDeletion:
		return "deletion"
	case a11y.RoleInsertion:
		return "insertion"
	case a11y.RoleToggleButton:
		return "toggle button"
	case a11y.RoleWebView:
		return "web view"
	}
	return ""
}

// uiaLandmark returns the UIA landmark type and its localized name.
func uiaLandmark(r a11y.Role) (int32, string) {
	switch r {
	case a11y.RoleForm:
		return landmarkForm, ""
	case a11y.RoleMain:
		return landmarkMain, ""
	case a11y.RoleNavigation:
		return landmarkNavigation, ""
	case a11y.RoleSearch:
		return landmarkSearch, ""
	case a11y.RoleBanner:
		return landmarkCustom, "banner"
	case a11y.RoleContentInfo:
		return landmarkCustom, "content information"
	case a11y.RoleComplementary:
		return landmarkCustom, "complementary"
	case a11y.RoleRegion:
		return landmarkCustom, "region"
	}
	return 0, ""
}

// uiaAriaRole returns the ARIA role name (AriaRole property).
func uiaAriaRole(r a11y.Role) string {
	switch r {
	case a11y.RoleRootWebArea:
		return "document"
	case a11y.RoleStaticText, a11y.RoleLineBreak, a11y.RoleUnknown, a11y.RoleWindow, a11y.RoleTitleBar,
		a11y.RolePane, a11y.RoleWebView, a11y.RoleStatusBar:
		return ""
	case a11y.RoleTextField:
		return "textbox"
	case a11y.RoleToggleButton, a11y.RoleDisclosureTriangle:
		return "button"
	case a11y.RoleLabelText, a11y.RoleLegend, a11y.RoleCaption, a11y.RoleFigcaption, a11y.RoleAbbr,
		a11y.RoleListMarker, a11y.RolePre, a11y.RoleSection, a11y.RoleDetails, a11y.RoleRuby,
		a11y.RoleRubyAnnotation, a11y.RoleIframe, a11y.RoleCanvas, a11y.RoleVideo, a11y.RoleAudio,
		a11y.RoleColorWell, a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime, a11y.RoleEmbeddedObject,
		a11y.RoleSvgRoot, a11y.RoleMenuListPopup, a11y.RoleDescriptionList:
		return ""
	case a11y.RoleMathMLMath:
		return "math"
	case a11y.RoleParagraphLike:
		return "paragraph"
	}
	return r.String()
}

// uiaAriaProperties builds the AriaProperties string
// ("name=value;name=value", ';' and '=' and '\' escaped with '\').
func uiaAriaProperties(n *a11y.Node) string {
	var parts []string
	add := func(k, v string) {
		esc := strings.NewReplacer(`\`, `\\`, `;`, `\;`, `=`, `\=`).Replace(v)
		parts = append(parts, k+"="+esc)
	}
	s := n.States
	if s.Has(a11y.StateCheckable) {
		switch {
		case s.Has(a11y.StateMixed):
			add("checked", "mixed")
		case s.Has(a11y.StateChecked):
			add("checked", "true")
		default:
			add("checked", "false")
		}
	}
	if s.Has(a11y.StatePressable) {
		switch {
		case s.Has(a11y.StateMixed):
			add("pressed", "mixed")
		case s.Has(a11y.StatePressed):
			add("pressed", "true")
		default:
			add("pressed", "false")
		}
	}
	if s.Has(a11y.StateExpanded) {
		add("expanded", "true")
	} else if s.Has(a11y.StateCollapsed) {
		add("expanded", "false")
	}
	if s.Has(a11y.StateSelectable) {
		add("selected", strconv.FormatBool(s.Has(a11y.StateSelected)))
	}
	if s.Has(a11y.StateDisabled) {
		add("disabled", "true")
	}
	if s.Has(a11y.StateReadOnly) {
		add("readonly", "true")
	}
	if s.Has(a11y.StateRequired) {
		add("required", "true")
	}
	if s.Has(a11y.StateInvalid) {
		add("invalid", "true")
	}
	if s.Has(a11y.StateMultiline) {
		add("multiline", "true")
	}
	if s.Has(a11y.StateMultiselectable) {
		add("multiselectable", "true")
	}
	if s.Has(a11y.StateBusy) {
		add("busy", "true")
	}
	if s.Has(a11y.StateModal) {
		add("modal", "true")
	}
	if n.HasPopup != "" {
		add("haspopup", n.HasPopup)
	}
	if n.AutoComplete != "" {
		add("autocomplete", n.AutoComplete)
	}
	if n.Current != "" {
		add("current", n.Current)
	}
	if n.Live != "" {
		add("live", n.Live)
		if s.Has(a11y.StateAtomic) {
			add("atomic", "true")
		}
		if n.LiveRelevant != "" {
			add("relevant", n.LiveRelevant)
		}
	}
	if n.Level > 0 {
		add("level", strconv.Itoa(int(n.Level)))
	}
	if n.PosInSet > 0 {
		add("posinset", strconv.Itoa(int(n.PosInSet)))
	}
	if n.SetSize > 0 {
		add("setsize", strconv.Itoa(int(n.SetSize)))
	}
	if n.HasRange {
		add("valuenow", strconv.FormatFloat(n.ValueNow, 'g', -1, 64))
		add("valuemin", strconv.FormatFloat(n.ValueMin, 'g', -1, 64))
		add("valuemax", strconv.FormatFloat(n.ValueMax, 'g', -1, 64))
	}
	if s.Has(a11y.StateHorizontal) {
		add("orientation", "horizontal")
	} else if s.Has(a11y.StateVertical) {
		add("orientation", "vertical")
	}
	return strings.Join(parts, ";")
}

// uiaToggleState reports the Toggle pattern state of n (ok false: no
// Toggle pattern).
func uiaToggleState(n *a11y.Node) (int32, bool) {
	s := n.States
	if !s.Has(a11y.StateCheckable) && !s.Has(a11y.StatePressable) {
		return 0, false
	}
	switch n.Role {
	case a11y.RoleRadio, a11y.RoleMenuItemRadio, a11y.RoleOption, a11y.RoleTab, a11y.RoleTreeItem:
		return 0, false // SelectionItem instead
	}
	switch {
	case s.Has(a11y.StateMixed):
		return toggleIndeterminate, true
	case s.Has(a11y.StateChecked), s.Has(a11y.StatePressed):
		return toggleOn, true
	}
	return toggleOff, true
}

// uiaExpandState reports the ExpandCollapse state (ok false: no pattern).
func uiaExpandState(n *a11y.Node) (int32, bool) {
	s := n.States
	switch {
	case s.Has(a11y.StateExpanded):
		return expandExpanded, true
	case s.Has(a11y.StateCollapsed):
		return expandCollapsed, true
	case n.Role == a11y.RoleComboBox || n.HasPopup != "" && n.HasPopup != "false":
		return expandCollapsed, true
	}
	return 0, false
}

func uiaSelectable(n *a11y.Node) bool {
	if n.States.Has(a11y.StateSelectable) {
		return true
	}
	switch n.Role {
	case a11y.RoleTab, a11y.RoleOption, a11y.RoleRadio, a11y.RoleMenuItemRadio, a11y.RoleTreeItem:
		return true
	}
	return false
}

func uiaSelectionContainer(r a11y.Role) bool {
	switch r {
	case a11y.RoleListBox, a11y.RoleTabList, a11y.RoleTree, a11y.RoleTreeGrid, a11y.RoleGrid,
		a11y.RoleRadioGroup, a11y.RoleMenuListPopup:
		return true
	}
	return false
}

func uiaHasValue(n *a11y.Node) bool {
	if n.HasRange && !n.Role.IsTextField() && n.Role != a11y.RoleSpinButton {
		return false // RangeValue instead
	}
	switch {
	case n.Role.IsTextField(), n.Role == a11y.RoleSpinButton, n.Role == a11y.RoleComboBox,
		n.Role == a11y.RoleLink, n.Role == a11y.RoleColorWell, n.Role == a11y.RoleDate,
		n.Role == a11y.RoleDateTime, n.Role == a11y.RoleInputTime:
		return true
	}
	return n.Value != "" || n.States.Has(a11y.StateEditable)
}

// uiaValue is the Value pattern's value (links expose their URL).
func uiaValue(n *a11y.Node) string {
	if n.Role == a11y.RoleLink && n.Value == "" {
		return n.URL
	}
	return n.Value
}

func uiaValueReadOnly(n *a11y.Node) bool {
	if n.States.Has(a11y.StateReadOnly) || n.States.Has(a11y.StateDisabled) {
		return true
	}
	return n.Actions&a11y.ActSetValue == 0
}

// uiaHasPattern decides which control patterns a node offers.
func uiaHasPattern(n *a11y.Node, pat int32) bool {
	switch pat {
	case patInvoke:
		if _, toggle := uiaToggleState(n); toggle {
			return false
		}
		if n.Role.IsTextField() || n.Role == a11y.RoleComboBox || uiaSelectable(n) || n.HasRange {
			return false
		}
		return n.Actions&a11y.ActDefault != 0
	case patToggle:
		_, ok := uiaToggleState(n)
		return ok
	case patValue:
		return uiaHasValue(n)
	case patRangeValue:
		return n.HasRange
	case patExpandCollapse:
		_, ok := uiaExpandState(n)
		return ok
	case patSelectionItem:
		return uiaSelectable(n)
	case patSelection:
		return uiaSelectionContainer(n.Role)
	case patScrollItem:
		return n.Actions&a11y.ActScrollIntoView != 0
	}
	return false
}

// rangeStep is the RangeValue small (or large) change.
func rangeStep(n *a11y.Node, large bool) float64 {
	span := n.ValueMax - n.ValueMin
	step := n.ValueStep
	if step <= 0 {
		step = span / 100
	}
	if large {
		if span/10 > step {
			return span / 10
		}
	}
	return step
}

func uiaHeadingLevel(n *a11y.Node) int32 {
	if n.Role != a11y.RoleHeading {
		return headingLevelNone
	}
	l := n.Level
	if l < 1 || l > 9 {
		l = 2 // ARIA default level
	}
	return headingLevel1 + l - 1
}

func uiaLiveSetting(n *a11y.Node) int32 {
	switch n.Live {
	case "polite":
		return livePolite
	case "assertive":
		return liveAssertive
	}
	return liveOff
}

// uiaIsControl is IsControlElement: everything but unnamed generic
// containers and text inside named controls (as Chromium).
func uiaIsControl(n *a11y.Node) bool {
	switch n.Role {
	case a11y.RoleGeneric, a11y.RoleNone, a11y.RoleUnknown:
		return n.Name != "" || n.States.Has(a11y.StateFocusable)
	}
	return true
}

// uiaRuntimeID is the runtime id of a (non-root) fragment.
func uiaRuntimeID(r a11y.NodeRef) []int32 {
	return []int32{uiaAppendRuntimeID, int32(r.Tree), int32(uint32(r.Node)), int32(uint32(uint64(r.Node) >> 32))}
}

// clipUIAString bounds a string handed to UIA and drops NULs.
func clipUIAString(s string) string {
	if len(s) > maxUIAString {
		s = s[:maxUIAString]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0xC0 {
			s = s[:len(s)-1]
		}
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	return s
}

// --- COM object slots ---

// A provider object is a block of interface slots, two words each: the
// vtable pointer and a key naming the provider and the interface.
const uiaIfaceBits = 5

func packSlotKey(id uint32, iface int) uintptr { return uintptr(id)<<uiaIfaceBits | uintptr(iface) }
func unpackSlotKey(k uintptr) (uint32, int) {
	return uint32(k >> uiaIfaceBits), int(k & (1<<uiaIfaceBits - 1))
}

// --- navigation over the hub ---

// uiaNav navigates an a11y.Hub the way UIA sees it: the root tree's root
// node is the window's fragment root, and a node with a ChildTree has
// that tree's root as its last child.
type uiaNav struct{ hub *a11y.Hub }

func (t uiaNav) root() a11y.NodeRef {
	m := t.hub.Root()
	if m == nil {
		return a11y.NodeRef{}
	}
	r := m.Doc().Root
	if !m.Has(r) {
		return a11y.NodeRef{}
	}
	return a11y.NodeRef{Tree: m.ID(), Node: r}
}

func (t uiaNav) node(r a11y.NodeRef) (*a11y.Mirror, a11y.Node, bool) {
	m := t.hub.Tree(r.Tree)
	if m == nil {
		return nil, a11y.Node{}, false
	}
	n, ok := m.Node(r.Node)
	return m, n, ok
}

func (t uiaNav) treeRoot(id a11y.TreeID) a11y.NodeRef {
	m := t.hub.Tree(id)
	if m == nil {
		return a11y.NodeRef{}
	}
	r := m.Doc().Root
	if !m.Has(r) {
		return a11y.NodeRef{}
	}
	return a11y.NodeRef{Tree: id, Node: r}
}

// children lists r's children, grafted tree last.
func (t uiaNav) children(r a11y.NodeRef) []a11y.NodeRef {
	m, n, ok := t.node(r)
	if !ok {
		return nil
	}
	var out []a11y.NodeRef
	for _, c := range m.Children(r.Node) {
		out = append(out, a11y.NodeRef{Tree: r.Tree, Node: c})
	}
	if n.ChildTree != 0 && n.ChildTree != r.Tree {
		if cr := t.treeRoot(n.ChildTree); cr.Tree != 0 && t.hub.Host(n.ChildTree) == r {
			out = append(out, cr)
		}
	}
	return out
}

// parent returns r's parent (zero at the fragment root or when unknown).
func (t uiaNav) parent(r a11y.NodeRef) a11y.NodeRef {
	_, n, ok := t.node(r)
	if !ok || r == t.root() {
		return a11y.NodeRef{}
	}
	if n.Parent != 0 {
		return a11y.NodeRef{Tree: r.Tree, Node: n.Parent}
	}
	if h := t.hub.Host(r.Tree); h.Tree != 0 && h.Tree != r.Tree {
		return h
	}
	return a11y.NodeRef{}
}

// sibling returns the next (d=1) or previous (d=-1) sibling of r.
func (t uiaNav) sibling(r a11y.NodeRef, d int) a11y.NodeRef {
	p := t.parent(r)
	if p.Tree == 0 {
		return a11y.NodeRef{}
	}
	kids := t.children(p)
	for i, k := range kids {
		if k == r {
			if j := i + d; j >= 0 && j < len(kids) {
				return kids[j]
			}
			return a11y.NodeRef{}
		}
	}
	return a11y.NodeRef{}
}

// connected reports whether r is reachable from the fragment root
// (bounded walk up).
func (t uiaNav) connected(r a11y.NodeRef) bool {
	root := t.root()
	for i := 0; i < maxNavDepth && r.Tree != 0; i++ {
		if r == root {
			return true
		}
		r = t.parent(r)
	}
	return false
}

// focus returns the focused node: the root tree's focus, followed into
// grafted trees (a focused web view hands focus to its document).
func (t uiaNav) focus() a11y.NodeRef {
	m := t.hub.Root()
	if m == nil {
		return a11y.NodeRef{}
	}
	ref := a11y.NodeRef{Tree: m.ID(), Node: m.Doc().Focus}
	for i := 0; i < maxFocusHops; i++ {
		_, n, ok := t.node(ref)
		if !ok || n.ChildTree == 0 {
			break
		}
		cm := t.hub.Tree(n.ChildTree)
		if cm == nil {
			break
		}
		f := cm.Doc().Focus
		if f == 0 {
			f = cm.Doc().Root
		}
		if !cm.Has(f) {
			break
		}
		ref = a11y.NodeRef{Tree: cm.ID(), Node: f}
	}
	if fm := t.hub.Tree(ref.Tree); fm == nil || !fm.Has(ref.Node) {
		return a11y.NodeRef{}
	}
	return ref
}

// windowRect returns r's bounds in window device px, clipped to its
// tree's visible area.
func (t uiaNav) windowRect(r a11y.NodeRef) (geom.Rect, bool) {
	m, n, ok := t.node(r)
	if !ok || n.States.Has(a11y.StateInvisible) {
		return geom.Rect{}, false
	}
	wr := m.ToWindow(n.Bounds)
	return wr, wr.W() > 0 && wr.H() > 0
}

// hitTest returns the deepest node whose bounds contain the window
// point, last child first (paint order), bounded by maxHitTestVisits.
func (t uiaNav) hitTest(x, y float64) a11y.NodeRef {
	root := t.root()
	if root.Tree == 0 {
		return root
	}
	visits := 0
	pt := geom.Pt(x, y)
	var walk func(r a11y.NodeRef, depth int) a11y.NodeRef
	walk = func(r a11y.NodeRef, depth int) a11y.NodeRef {
		visits++
		if visits > maxHitTestVisits || depth > maxNavDepth {
			return a11y.NodeRef{}
		}
		kids := t.children(r)
		for i := len(kids) - 1; i >= 0; i-- {
			k := kids[i]
			if k.Tree != r.Tree {
				// a grafted tree is only hit inside its visible area
				km := t.hub.Tree(k.Tree)
				if km == nil {
					continue
				}
				if c := km.Clip(); c.W() > 0 && !c.Contains(pt) {
					continue
				}
			}
			if hit := walk(k, depth+1); hit.Tree != 0 {
				return hit
			}
		}
		if wr, ok := t.windowRect(r); ok && wr.Contains(pt) {
			return r
		}
		return a11y.NodeRef{}
	}
	if hit := walk(root, 0); hit.Tree != 0 {
		return hit
	}
	return root
}
