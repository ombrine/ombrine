package atspi

import "browser/a11y"

// AT-SPI2 enumerations (at-spi2-core atspi-constants.h).

// AtspiRole values.
const (
	roleInvalid          = 0
	roleAlert            = 2
	roleCanvas           = 6
	roleCheckBox         = 7
	roleCheckMenuItem    = 8
	roleColorChooser     = 9
	roleColumnHeader     = 10
	roleComboBox         = 11
	roleDateEditor       = 12
	roleDialog           = 16
	roleFiller           = 20
	roleFrame            = 23
	roleImage            = 27
	roleLabel            = 29
	roleList             = 31
	roleListItem         = 32
	roleMenu             = 33
	roleMenuBar          = 34
	roleMenuItem         = 35
	rolePageTab          = 37
	rolePageTabList      = 38
	rolePanel            = 39
	rolePasswordText     = 40
	rolePopupMenu        = 41
	roleProgressBar      = 42
	rolePushButton       = 43
	roleRadioButton      = 44
	roleRadioMenuItem    = 45
	roleRowHeader        = 47
	roleScrollBar        = 48
	roleScrollPane       = 49
	roleSeparator        = 50
	roleSlider           = 51
	roleSpinButton       = 52
	roleSplitPane        = 53
	roleStatusBar        = 54
	roleTable            = 55
	roleTableCell        = 56
	roleTableColumnHdr   = 57
	roleTableRowHeader   = 58
	roleText             = 61
	roleToggleButton     = 62
	roleToolBar          = 63
	roleToolTip          = 64
	roleTree             = 65
	roleTreeTable        = 66
	roleUnknown          = 67
	roleWindow           = 69
	roleHeader           = 71
	roleFooter           = 72
	roleParagraph        = 73
	roleApplication      = 75
	roleEmbedded         = 78
	roleEntry            = 79
	roleCaption          = 81
	roleDocumentFrame    = 82
	roleHeading          = 83
	roleSection          = 85
	roleRedundantObject  = 86
	roleForm             = 87
	roleLink             = 88
	roleTableRow         = 90
	roleTreeItem         = 91
	roleDocumentWeb      = 95
	roleComment          = 97
	roleListBox          = 98
	roleGrouping         = 99
	roleImageMap         = 100
	roleNotification     = 101
	roleLevelBar         = 103
	roleTitleBar         = 104
	roleBlockQuote       = 105
	roleAudio            = 106
	roleVideo            = 107
	roleDefinition       = 108
	roleArticle          = 109
	roleLandmark         = 110
	roleLog              = 111
	roleMarquee          = 112
	roleMath             = 113
	roleTimer            = 115
	roleStatic           = 116
	roleSubscript        = 119
	roleSuperscript      = 120
	roleDescriptionList  = 121
	roleDescriptionTerm  = 122
	roleDescriptionValue = 123
	roleContentDeletion  = 125
	roleContentInsertion = 126
	roleMark             = 127
	roleSuggestion       = 128
)

// atspiRole maps a model role to the AT-SPI role Chromium uses on Linux
// (ui/accessibility/platform/ax_platform_node_auralinux.cc).
func atspiRole(n *a11y.Node) uint32 {
	switch n.Role {
	case a11y.RoleAlert:
		return roleNotification
	case a11y.RoleAlertDialog:
		return roleDialog
	case a11y.RoleApplication:
		return roleEmbedded
	case a11y.RoleArticle:
		return roleArticle
	case a11y.RoleAudio:
		return roleAudio
	case a11y.RoleBanner, a11y.RoleNavigation, a11y.RoleMain, a11y.RoleComplementary, a11y.RoleContentInfo,
		a11y.RoleRegion, a11y.RoleSearch:
		return roleLandmark
	case a11y.RoleBlockquote:
		return roleBlockQuote
	case a11y.RoleButton: // PUSH_BUTTON_MENU (popup buttons) is newer than most Orcas
		return rolePushButton
	case a11y.RoleCanvas:
		return roleCanvas
	case a11y.RoleCaption, a11y.RoleFigcaption:
		return roleCaption
	case a11y.RoleCell, a11y.RoleGridCell:
		return roleTableCell
	case a11y.RoleCheckBox:
		return roleCheckBox
	case a11y.RoleSwitch:
		return roleToggleButton
	case a11y.RoleColorWell:
		return rolePushButton
	case a11y.RoleColumnHeader:
		return roleTableColumnHdr
	case a11y.RoleComboBox:
		return roleComboBox
	case a11y.RoleComment:
		return roleComment
	case a11y.RoleDate, a11y.RoleDateTime, a11y.RoleInputTime:
		return roleDateEditor
	case a11y.RoleDefinition:
		return roleDescriptionValue
	case a11y.RoleDeletion:
		return roleContentDeletion
	case a11y.RoleInsertion:
		return roleContentInsertion
	case a11y.RoleDescriptionList:
		return roleDescriptionList
	case a11y.RoleTerm:
		return roleDescriptionTerm
	case a11y.RoleDetails, a11y.RoleGroup, a11y.RoleRadioGroup, a11y.RoleFigure:
		return rolePanel
	case a11y.RoleDialog:
		return roleDialog
	case a11y.RoleDisclosureTriangle:
		return roleToggleButton
	case a11y.RoleDocument, a11y.RoleGraphicsDocument:
		return roleDocumentFrame
	case a11y.RoleRootWebArea:
		return roleDocumentWeb
	case a11y.RoleEmbeddedObject, a11y.RoleIframe:
		return roleEmbedded
	case a11y.RoleFeed:
		return rolePanel
	case a11y.RoleForm:
		return roleForm
	case a11y.RoleGeneric, a11y.RoleSection, a11y.RoleUnknown, a11y.RoleNone, a11y.RoleRuby, a11y.RolePre,
		a11y.RoleCode, a11y.RoleEmphasis, a11y.RoleStrong, a11y.RoleAbbr, a11y.RoleTime,
		a11y.RoleSvgRoot, a11y.RoleGraphicsObject:
		return roleSection
	case a11y.RoleGrid, a11y.RoleTable:
		return roleTable
	case a11y.RoleTreeGrid:
		return roleTreeTable
	case a11y.RoleHeading:
		return roleHeading
	case a11y.RoleImage, a11y.RoleGraphicsSymbol:
		return roleImage
	case a11y.RoleLabelText, a11y.RoleLegend:
		return roleLabel
	case a11y.RoleLayoutTable, a11y.RoleLayoutTableRow, a11y.RoleLayoutTableCell:
		return roleSection
	case a11y.RoleLink:
		return roleLink
	case a11y.RoleList, a11y.RoleDirectory:
		return roleList
	case a11y.RoleListBox:
		return roleListBox
	case a11y.RoleListItem:
		return roleListItem
	case a11y.RoleListMarker, a11y.RoleStaticText, a11y.RoleRubyAnnotation:
		return roleStatic
	case a11y.RoleLog:
		return roleLog
	case a11y.RoleMark:
		return roleMark
	case a11y.RoleMarquee:
		return roleMarquee
	case a11y.RoleMath, a11y.RoleMathMLMath:
		return roleMath
	case a11y.RoleMenu, a11y.RoleMenuListPopup:
		return roleMenu
	case a11y.RoleMenuBar:
		return roleMenuBar
	case a11y.RoleMenuItem:
		return roleMenuItem
	case a11y.RoleMenuItemCheckBox:
		return roleCheckMenuItem
	case a11y.RoleMenuItemRadio:
		return roleRadioMenuItem
	case a11y.RoleMeter:
		return roleLevelBar
	case a11y.RoleNote:
		return roleComment
	case a11y.RoleOption:
		return roleListItem
	case a11y.RoleParagraph, a11y.RoleParagraphLike:
		return roleParagraph
	case a11y.RoleProgressBar:
		return roleProgressBar
	case a11y.RoleRadio:
		return roleRadioButton
	case a11y.RoleRow:
		return roleTableRow
	case a11y.RoleRowGroup:
		return rolePanel
	case a11y.RoleRowHeader:
		return roleTableRowHeader
	case a11y.RoleScrollBar:
		return roleScrollBar
	case a11y.RoleSearchBox, a11y.RoleTextField:
		if n.States.Has(a11y.StateProtected) {
			return rolePasswordText
		}
		return roleEntry
	case a11y.RoleSectionHeader:
		return roleHeader
	case a11y.RoleSectionFooter:
		return roleFooter
	case a11y.RoleSeparator, a11y.RoleSplitter:
		return roleSeparator
	case a11y.RoleSlider:
		return roleSlider
	case a11y.RoleSpinButton:
		return roleSpinButton
	case a11y.RoleStatus, a11y.RoleStatusBar:
		return roleStatusBar
	case a11y.RoleSubscript:
		return roleSubscript
	case a11y.RoleSuperscript:
		return roleSuperscript
	case a11y.RoleSuggestion:
		return roleSuggestion
	case a11y.RoleTab:
		return rolePageTab
	case a11y.RoleTabList:
		return rolePageTabList
	case a11y.RoleTabPanel:
		return roleScrollPane
	case a11y.RoleTimer:
		return roleTimer
	case a11y.RoleToggleButton:
		return roleToggleButton
	case a11y.RoleToolbar:
		return roleToolBar
	case a11y.RoleTooltip:
		return roleToolTip
	case a11y.RoleTree:
		return roleTree
	case a11y.RoleTreeItem:
		return roleTreeItem
	case a11y.RoleVideo:
		return roleVideo
	case a11y.RoleWindow:
		return roleFrame
	case a11y.RoleTitleBar:
		return roleTitleBar
	case a11y.RolePane:
		return rolePanel
	case a11y.RoleWebView:
		return roleFiller
	case a11y.RoleLineBreak:
		return roleStatic
	}
	return roleSection
}

// roleNames are the AT-SPI role names (atspi_role_get_name) of the roles
// used above.
var roleNames = map[uint32]string{
	roleInvalid: "invalid", roleAlert: "alert", roleCanvas: "canvas", roleCheckBox: "check box",
	roleCheckMenuItem: "check menu item", roleColorChooser: "color chooser", roleColumnHeader: "column header",
	roleComboBox: "combo box", roleDateEditor: "date editor", roleDialog: "dialog", roleFiller: "filler",
	roleFrame: "frame", roleImage: "image", roleLabel: "label", roleList: "list", roleListItem: "list item",
	roleMenu: "menu", roleMenuBar: "menu bar", roleMenuItem: "menu item", rolePageTab: "page tab",
	rolePageTabList: "page tab list", rolePanel: "panel", rolePasswordText: "password text",
	rolePopupMenu: "popup menu", roleProgressBar: "progress bar", rolePushButton: "push button",
	roleRadioButton: "radio button", roleRadioMenuItem: "radio menu item", roleRowHeader: "row header",
	roleScrollBar: "scroll bar", roleScrollPane: "scroll pane", roleSeparator: "separator", roleSlider: "slider",
	roleSpinButton: "spin button", roleSplitPane: "split pane", roleStatusBar: "status bar", roleTable: "table",
	roleTableCell: "table cell", roleTableColumnHdr: "table column header", roleTableRowHeader: "table row header",
	roleText: "text", roleToggleButton: "toggle button", roleToolBar: "tool bar", roleToolTip: "tool tip",
	roleTree: "tree", roleTreeTable: "tree table", roleUnknown: "unknown", roleWindow: "window",
	roleHeader: "header", roleFooter: "footer", roleParagraph: "paragraph", roleApplication: "application",
	roleEmbedded: "embedded", roleEntry: "entry", roleCaption: "caption", roleDocumentFrame: "document frame",
	roleHeading: "heading", roleSection: "section", roleRedundantObject: "redundant object", roleForm: "form",
	roleLink: "link", roleTableRow: "table row", roleTreeItem: "tree item", roleDocumentWeb: "document web",
	roleComment: "comment", roleListBox: "list box", roleGrouping: "grouping", roleImageMap: "image map",
	roleNotification: "notification", roleLevelBar: "level bar", roleTitleBar: "title bar",
	roleBlockQuote: "block quote", roleAudio: "audio", roleVideo: "video", roleDefinition: "definition",
	roleArticle: "article", roleLandmark: "landmark", roleLog: "log", roleMarquee: "marquee", roleMath: "math",
	roleTimer: "timer", roleStatic: "static", roleSubscript: "subscript", roleSuperscript: "superscript",
	roleDescriptionList: "description list", roleDescriptionTerm: "description term",
	roleDescriptionValue: "description value", roleContentDeletion: "content deletion",
	roleContentInsertion: "content insertion", roleMark: "mark", roleSuggestion: "suggestion",
}

func roleName(r uint32) string {
	if s, ok := roleNames[r]; ok {
		return s
	}
	return "unknown"
}

// AtspiStateType values.
const (
	stActive                 = 1
	stArmed                  = 2
	stBusy                   = 3
	stChecked                = 4
	stCollapsed              = 5
	stDefunct                = 6
	stEditable               = 7
	stEnabled                = 8
	stExpandable             = 9
	stExpanded               = 10
	stFocusable              = 11
	stFocused                = 12
	stHorizontal             = 14
	stModal                  = 16
	stMultiLine              = 17
	stMultiselectable        = 18
	stOpaque                 = 19
	stPressed                = 20
	stSelectable             = 22
	stSelected               = 23
	stSensitive              = 24
	stShowing                = 25
	stSingleLine             = 26
	stVertical               = 29
	stVisible                = 30
	stIndeterminate          = 32
	stRequired               = 33
	stInvalidEntry           = 36
	stSupportsAutocompletion = 37
	stSelectableText         = 38
	stIsDefault              = 39
	stVisited                = 40
	stCheckable              = 41
	stHasPopup               = 42
	stReadOnly               = 43
)

var stateNames = map[int]string{
	stActive: "active", stBusy: "busy", stChecked: "checked", stCollapsed: "collapsed", stDefunct: "defunct",
	stEditable: "editable", stEnabled: "enabled", stExpandable: "expandable", stExpanded: "expanded",
	stFocusable: "focusable", stFocused: "focused", stHorizontal: "horizontal", stModal: "modal",
	stMultiLine: "multi-line", stMultiselectable: "multiselectable", stPressed: "pressed",
	stSelectable: "selectable", stSelected: "selected", stSensitive: "sensitive", stShowing: "showing",
	stSingleLine: "single-line", stVertical: "vertical", stVisible: "visible", stIndeterminate: "indeterminate",
	stRequired: "required", stInvalidEntry: "invalid-entry", stSupportsAutocompletion: "supports-autocompletion",
	stSelectableText: "selectable-text", stIsDefault: "is-default", stVisited: "visited", stCheckable: "checkable",
	stHasPopup: "has-popup", stReadOnly: "read-only",
}

// stateSet is the AT-SPI state set of a node (two 32-bit words).
func stateSet(n *a11y.Node, focused bool) [2]uint32 {
	var w [2]uint32
	set := func(b int) { w[b/32] |= 1 << (b % 32) }
	s := n.States
	if !s.Has(a11y.StateDisabled) {
		set(stEnabled)
		set(stSensitive)
	}
	if !s.Has(a11y.StateInvisible) {
		set(stVisible)
		if !s.Has(a11y.StateOffscreen) {
			set(stShowing)
		}
	}
	if s.Has(a11y.StateFocusable) {
		set(stFocusable)
	}
	if focused || s.Has(a11y.StateFocused) {
		set(stFocused)
	}
	if s.Has(a11y.StateCheckable) {
		set(stCheckable)
	}
	if s.Has(a11y.StateChecked) {
		set(stChecked)
	}
	if s.Has(a11y.StateMixed) || s.Has(a11y.StateIndeterminate) {
		set(stIndeterminate)
	}
	if s.Has(a11y.StatePressed) {
		set(stPressed)
	}
	if s.Has(a11y.StateExpanded) {
		set(stExpandable)
		set(stExpanded)
	}
	if s.Has(a11y.StateCollapsed) {
		set(stExpandable)
		set(stCollapsed)
	}
	if s.Has(a11y.StateSelectable) {
		set(stSelectable)
	}
	if s.Has(a11y.StateSelected) {
		set(stSelected)
	}
	if s.Has(a11y.StateReadOnly) {
		set(stReadOnly)
	}
	if s.Has(a11y.StateRequired) {
		set(stRequired)
	}
	if s.Has(a11y.StateInvalid) {
		set(stInvalidEntry)
	}
	if s.Has(a11y.StateEditable) {
		set(stEditable)
		set(stSelectableText)
	}
	if s.Has(a11y.StateMultiline) {
		set(stMultiLine)
	} else if n.Role.IsTextField() || s.Has(a11y.StateSingleLine) {
		set(stSingleLine)
	}
	if s.Has(a11y.StateMultiselectable) {
		set(stMultiselectable)
	}
	if s.Has(a11y.StateVisited) {
		set(stVisited)
	}
	if s.Has(a11y.StateBusy) {
		set(stBusy)
	}
	if s.Has(a11y.StateModal) {
		set(stModal)
	}
	if s.Has(a11y.StateHasPopup) {
		set(stHasPopup)
	}
	if s.Has(a11y.StateDefault) {
		set(stIsDefault)
	}
	if s.Has(a11y.StateHorizontal) {
		set(stHorizontal)
	}
	if s.Has(a11y.StateVertical) {
		set(stVertical)
	}
	if s.Has(a11y.StateActive) {
		set(stActive)
	}
	if s.Has(a11y.StateSupportsAutocompletion) || s.Has(a11y.StateAutocomplete) {
		set(stSupportsAutocompletion)
	}
	if n.Role.IsText() || n.Role == a11y.RoleRootWebArea || n.Role == a11y.RoleParagraph || n.Role == a11y.RoleHeading {
		set(stSelectableText)
	}
	return w
}

// stateOf maps a model state bit to an AT-SPI state for change events
// (-1: none).
func stateOf(s a11y.State) int {
	switch s {
	case a11y.StateFocused:
		return stFocused
	case a11y.StateChecked:
		return stChecked
	case a11y.StateMixed, a11y.StateIndeterminate:
		return stIndeterminate
	case a11y.StatePressed:
		return stPressed
	case a11y.StateExpanded:
		return stExpanded
	case a11y.StateCollapsed:
		return stCollapsed
	case a11y.StateSelected:
		return stSelected
	case a11y.StateDisabled:
		return stEnabled // inverted by the caller
	case a11y.StateReadOnly:
		return stReadOnly
	case a11y.StateRequired:
		return stRequired
	case a11y.StateInvalid:
		return stInvalidEntry
	case a11y.StateBusy:
		return stBusy
	case a11y.StateVisited:
		return stVisited
	case a11y.StateOffscreen:
		return stShowing // inverted by the caller
	case a11y.StateActive:
		return stActive
	}
	return -1
}

// AtspiRelationType values.
const (
	relLabelFor      = 1
	relLabelledBy    = 2
	relControllerFor = 3
	relFlowsTo       = 10
	relEmbeds        = 13
	relEmbeddedBy    = 14
	relDescribedBy   = 18
	relDetails       = 19
	relErrorMessage  = 21
)
