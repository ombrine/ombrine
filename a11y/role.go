package a11y

// Role is the role of an accessibility node. The names (String) are the
// ones Chromium reports over the DevTools protocol
// (Accessibility.getFullAXTree), so our tree can be compared with
// Chromium's directly; platform bridges map roles to AT-SPI roles, UIA
// control types and NSAccessibility roles.
type Role uint16

// Roles. HTML-AAM / ARIA 1.2 / core-AAM roles plus the internal roles
// Chromium uses (StaticText, LineBreak, LabelText, ...).
const (
	RoleUnknown     Role = iota
	RoleNone             // role=none/presentation, ignored nodes
	RoleGeneric          // div, span with something worth exposing
	RoleRootWebArea      // the document
	RoleStaticText       // a text node
	RoleLineBreak        // <br>
	RoleParagraph
	RoleHeading
	RoleLink
	RoleImage
	RoleList
	RoleListItem
	RoleListMarker
	RoleDescriptionList
	RoleTerm
	RoleDefinition
	RoleButton
	RoleToggleButton // not used by Chromium in CDP output (button + pressed), kept for the chrome
	RoleCheckBox
	RoleRadio
	RoleRadioGroup
	RoleTextField     // textbox
	RoleSearchBox     // searchbox
	RoleSpinButton    // spinbutton
	RoleSlider        // slider
	RoleComboBox      // combobox (select, input list=, role=combobox)
	RoleMenuListPopup // the popup of a <select>
	RoleListBox
	RoleOption
	RoleGroup
	RoleForm
	RoleLabelText // <label>
	RoleLegend
	RoleStatus
	RoleAlert
	RoleAlertDialog
	RoleDialog
	RoleLog
	RoleMarquee
	RoleTimer
	RoleProgressBar
	RoleMeter
	RoleSeparator
	RoleTable
	RoleCaption
	RoleRowGroup
	RoleRow
	RoleCell
	RoleGridCell
	RoleColumnHeader
	RoleRowHeader
	RoleGrid
	RoleTreeGrid
	RoleFigure
	RoleFigcaption
	RoleBlockquote
	RoleCode
	RoleEmphasis
	RoleStrong
	RoleMark
	RoleTime
	RoleDeletion
	RoleInsertion
	RoleSubscript
	RoleSuperscript
	RoleAbbr
	RoleBanner
	RoleNavigation
	RoleMain
	RoleContentInfo
	RoleComplementary
	RoleRegion
	RoleSearch
	RoleArticle
	RoleSectionHeader // header scoped to main or sectioning content
	RoleDisclosureTriangle
	RoleDetails
	RoleTabList
	RoleTab
	RoleTabPanel
	RoleMenu
	RoleMenuBar
	RoleMenuItem
	RoleMenuItemCheckBox
	RoleMenuItemRadio
	RoleTree
	RoleTreeItem
	RoleToolbar
	RoleTooltip
	RoleSwitch
	RoleNote
	RoleFeed
	RoleMath
	RoleMathMLMath
	RoleApplication
	RoleDocument
	RoleIframe
	RoleCanvas
	RoleVideo
	RoleAudio
	RoleColorWell
	RoleDate
	RoleDateTime
	RoleInputTime
	RoleEmbeddedObject
	RoleSvgRoot
	RoleGraphicsDocument
	RoleGraphicsObject
	RoleGraphicsSymbol
	RoleScrollBar
	RoleSplitter
	RoleDirectory
	RoleComment
	RoleSuggestion
	RoleRuby
	RoleRubyAnnotation
	RolePre // not exposed by Chromium (generic); kept for platform text attributes
	RoleSection
	RoleParagraphLike
	RoleLayoutTable     // a table used for layout (Chromium's heuristic)
	RoleLayoutTableRow  // its rows
	RoleLayoutTableCell // its cells

	// Browser chrome roles (the ui's own tree; Chromium's views use the
	// same platform roles).
	RoleWindow
	RoleTitleBar
	RolePane
	RoleWebView // container of a tab's document
	RoleStatusBar
	RoleSectionFooter // footer scoped to main or sectioning content

	roleCount
)

var roleNames = [...]string{
	RoleUnknown:            "Unknown",
	RoleNone:               "none",
	RoleGeneric:            "generic",
	RoleRootWebArea:        "RootWebArea",
	RoleStaticText:         "StaticText",
	RoleLineBreak:          "LineBreak",
	RoleParagraph:          "paragraph",
	RoleHeading:            "heading",
	RoleLink:               "link",
	RoleImage:              "image",
	RoleList:               "list",
	RoleListItem:           "listitem",
	RoleListMarker:         "ListMarker",
	RoleDescriptionList:    "DescriptionList",
	RoleTerm:               "term",
	RoleDefinition:         "definition",
	RoleButton:             "button",
	RoleToggleButton:       "ToggleButton",
	RoleCheckBox:           "checkbox",
	RoleRadio:              "radio",
	RoleRadioGroup:         "radiogroup",
	RoleTextField:          "textbox",
	RoleSearchBox:          "searchbox",
	RoleSpinButton:         "spinbutton",
	RoleSlider:             "slider",
	RoleComboBox:           "combobox",
	RoleMenuListPopup:      "MenuListPopup",
	RoleListBox:            "listbox",
	RoleOption:             "option",
	RoleGroup:              "group",
	RoleForm:               "form",
	RoleLabelText:          "LabelText",
	RoleLegend:             "Legend",
	RoleStatus:             "status",
	RoleAlert:              "alert",
	RoleAlertDialog:        "alertdialog",
	RoleDialog:             "dialog",
	RoleLog:                "log",
	RoleMarquee:            "marquee",
	RoleTimer:              "timer",
	RoleProgressBar:        "progressbar",
	RoleMeter:              "meter",
	RoleSeparator:          "separator",
	RoleTable:              "table",
	RoleCaption:            "caption",
	RoleRowGroup:           "rowgroup",
	RoleRow:                "row",
	RoleCell:               "cell",
	RoleGridCell:           "gridcell",
	RoleColumnHeader:       "columnheader",
	RoleRowHeader:          "rowheader",
	RoleGrid:               "grid",
	RoleTreeGrid:           "treegrid",
	RoleFigure:             "figure",
	RoleFigcaption:         "Figcaption",
	RoleBlockquote:         "blockquote",
	RoleCode:               "code",
	RoleEmphasis:           "emphasis",
	RoleStrong:             "strong",
	RoleMark:               "mark",
	RoleTime:               "time",
	RoleDeletion:           "deletion",
	RoleInsertion:          "insertion",
	RoleSubscript:          "subscript",
	RoleSuperscript:        "superscript",
	RoleAbbr:               "Abbr",
	RoleBanner:             "banner",
	RoleNavigation:         "navigation",
	RoleMain:               "main",
	RoleContentInfo:        "contentinfo",
	RoleComplementary:      "complementary",
	RoleRegion:             "region",
	RoleSearch:             "search",
	RoleArticle:            "article",
	RoleSectionHeader:      "sectionheader",
	RoleDisclosureTriangle: "DisclosureTriangle",
	RoleDetails:            "Details",
	RoleTabList:            "tablist",
	RoleTab:                "tab",
	RoleTabPanel:           "tabpanel",
	RoleMenu:               "menu",
	RoleMenuBar:            "menubar",
	RoleMenuItem:           "menuitem",
	RoleMenuItemCheckBox:   "menuitemcheckbox",
	RoleMenuItemRadio:      "menuitemradio",
	RoleTree:               "tree",
	RoleTreeItem:           "treeitem",
	RoleToolbar:            "toolbar",
	RoleTooltip:            "tooltip",
	RoleSwitch:             "switch",
	RoleNote:               "note",
	RoleFeed:               "feed",
	RoleMath:               "math",
	RoleMathMLMath:         "MathMLMath",
	RoleApplication:        "application",
	RoleDocument:           "document",
	RoleIframe:             "Iframe",
	RoleCanvas:             "Canvas",
	RoleVideo:              "Video",
	RoleAudio:              "Audio",
	RoleColorWell:          "ColorWell",
	RoleDate:               "Date",
	RoleDateTime:           "DateTime",
	RoleInputTime:          "InputTime",
	RoleEmbeddedObject:     "EmbeddedObject",
	RoleSvgRoot:            "SvgRoot",
	RoleGraphicsDocument:   "graphics-document",
	RoleGraphicsObject:     "graphics-object",
	RoleGraphicsSymbol:     "graphics-symbol",
	RoleScrollBar:          "scrollbar",
	RoleSplitter:           "separator",
	RoleDirectory:          "directory",
	RoleComment:            "comment",
	RoleSuggestion:         "suggestion",
	RoleRuby:               "Ruby",
	RoleRubyAnnotation:     "RubyAnnotation",
	RolePre:                "Pre",
	RoleSection:            "Section",
	RoleParagraphLike:      "paragraph",
	RoleLayoutTable:        "LayoutTable",
	RoleLayoutTableRow:     "LayoutTableRow",
	RoleLayoutTableCell:    "LayoutTableCell",
	RoleWindow:             "window",
	RoleTitleBar:           "TitleBar",
	RolePane:               "pane",
	RoleWebView:            "WebView",
	RoleStatusBar:          "StatusBar",
	RoleSectionFooter:      "sectionfooter",
}

// String returns the Chromium (DevTools) name of the role.
func (r Role) String() string {
	if int(r) < len(roleNames) && roleNames[r] != "" {
		return roleNames[r]
	}
	return "Unknown"
}

// IsText reports whether nodes of the role are text leaves whose
// content (Node.Name) is the text itself: platform bridges fold them into
// their parent's hypertext instead of exposing them as objects.
func (r Role) IsText() bool { return r == RoleStaticText || r == RoleLineBreak }

// IsTextField reports whether the role is an editable text control whose
// Node.Value is its text.
func (r Role) IsTextField() bool {
	return r == RoleTextField || r == RoleSearchBox
}

// IsLandmark reports whether r is an ARIA landmark role.
func (r Role) IsLandmark() bool {
	switch r {
	case RoleBanner, RoleNavigation, RoleMain, RoleContentInfo, RoleComplementary, RoleRegion, RoleSearch, RoleForm:
		return true
	}
	return false
}

// IsControl reports whether r is an interactive widget role.
func (r Role) IsControl() bool {
	switch r {
	case RoleButton, RoleToggleButton, RoleCheckBox, RoleRadio, RoleTextField, RoleSearchBox, RoleSpinButton,
		RoleSlider, RoleComboBox, RoleListBox, RoleOption, RoleLink, RoleMenuItem, RoleMenuItemCheckBox,
		RoleMenuItemRadio, RoleTab, RoleTreeItem, RoleSwitch, RoleColorWell, RoleDate, RoleDateTime,
		RoleInputTime, RoleScrollBar, RoleDisclosureTriangle:
		return true
	}
	return false
}

// RoleByName returns the role whose String is name (RoleUnknown if none).
func RoleByName(name string) Role {
	for i, n := range roleNames {
		if n == name {
			return Role(i)
		}
	}
	return RoleUnknown
}
