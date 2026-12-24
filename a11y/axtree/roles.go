package axtree

import (
	"strings"

	"browser/a11y"
	"browser/css"
	"browser/dom"
)

// ariaRoles maps ARIA 1.2 (and graphics/DPUB-lite) role tokens to roles.
var ariaRoles = map[string]a11y.Role{
	"alert": a11y.RoleAlert, "alertdialog": a11y.RoleAlertDialog, "application": a11y.RoleApplication,
	"article": a11y.RoleArticle, "banner": a11y.RoleBanner, "blockquote": a11y.RoleBlockquote,
	"button": a11y.RoleButton, "caption": a11y.RoleCaption, "cell": a11y.RoleCell, "checkbox": a11y.RoleCheckBox,
	"code": a11y.RoleCode, "columnheader": a11y.RoleColumnHeader, "combobox": a11y.RoleComboBox,
	"comment": a11y.RoleComment, "complementary": a11y.RoleComplementary, "contentinfo": a11y.RoleContentInfo,
	"definition": a11y.RoleDefinition, "deletion": a11y.RoleDeletion, "dialog": a11y.RoleDialog,
	"directory": a11y.RoleList, "document": a11y.RoleDocument, "emphasis": a11y.RoleEmphasis, "feed": a11y.RoleFeed,
	"figure": a11y.RoleFigure, "form": a11y.RoleForm, "generic": a11y.RoleGeneric, "grid": a11y.RoleGrid,
	"gridcell": a11y.RoleGridCell, "group": a11y.RoleGroup, "heading": a11y.RoleHeading, "img": a11y.RoleImage,
	"image": a11y.RoleImage, "insertion": a11y.RoleInsertion, "link": a11y.RoleLink, "list": a11y.RoleList,
	"listbox": a11y.RoleListBox, "listitem": a11y.RoleListItem, "log": a11y.RoleLog, "main": a11y.RoleMain,
	"mark": a11y.RoleMark, "marquee": a11y.RoleMarquee, "math": a11y.RoleMath, "menu": a11y.RoleMenu,
	"menubar": a11y.RoleMenuBar, "menuitem": a11y.RoleMenuItem, "menuitemcheckbox": a11y.RoleMenuItemCheckBox,
	"menuitemradio": a11y.RoleMenuItemRadio, "meter": a11y.RoleMeter, "navigation": a11y.RoleNavigation,
	"none": a11y.RoleNone, "note": a11y.RoleNote, "option": a11y.RoleOption, "paragraph": a11y.RoleParagraph,
	"presentation": a11y.RoleNone, "progressbar": a11y.RoleProgressBar, "radio": a11y.RoleRadio,
	"radiogroup": a11y.RoleRadioGroup, "region": a11y.RoleRegion, "row": a11y.RoleRow, "rowgroup": a11y.RoleRowGroup,
	"rowheader": a11y.RoleRowHeader, "scrollbar": a11y.RoleScrollBar, "search": a11y.RoleSearch,
	"searchbox": a11y.RoleSearchBox, "sectionfooter": a11y.RoleSectionFooter,
	"sectionheader": a11y.RoleSectionHeader, "separator": a11y.RoleSeparator, "slider": a11y.RoleSlider,
	"spinbutton": a11y.RoleSpinButton, "status": a11y.RoleStatus, "strong": a11y.RoleStrong,
	"subscript": a11y.RoleSubscript, "suggestion": a11y.RoleSuggestion, "superscript": a11y.RoleSuperscript,
	"switch": a11y.RoleSwitch, "tab": a11y.RoleTab, "table": a11y.RoleTable, "tablist": a11y.RoleTabList,
	"tabpanel": a11y.RoleTabPanel, "term": a11y.RoleTerm, "textbox": a11y.RoleTextField, "time": a11y.RoleTime,
	"timer": a11y.RoleTimer, "toolbar": a11y.RoleToolbar, "tooltip": a11y.RoleTooltip, "tree": a11y.RoleTree,
	"treegrid": a11y.RoleTreeGrid, "treeitem": a11y.RoleTreeItem,
	"graphics-document": a11y.RoleGraphicsDocument, "graphics-object": a11y.RoleGraphicsObject,
	"graphics-symbol": a11y.RoleGraphicsSymbol,
	"doc-abstract":    a11y.RoleSection, "doc-chapter": a11y.RoleRegion, "doc-toc": a11y.RoleNavigation,
	"doc-footnote": a11y.RoleNote, "doc-noteref": a11y.RoleLink, "doc-backlink": a11y.RoleLink,
	"doc-subtitle": a11y.RoleParagraph, "doc-pagebreak": a11y.RoleSeparator,
}

// explicitRole returns the first recognised token of the role attribute.
func explicitRole(n *dom.Node) (a11y.Role, bool) {
	v, ok := n.GetAttribute("role")
	if !ok {
		return 0, false
	}
	if len(v) > 256 {
		v = v[:256]
	}
	for _, tok := range strings.Fields(strings.ToLower(v)) {
		if r, ok := ariaRoles[tok]; ok {
			return r, true
		}
	}
	return 0, false
}

// globalARIA lists ARIA attributes whose presence makes a presentational
// element exposed again (ARIA 1.2 §9.3, presentational role conflict
// resolution) and keeps generic elements in the tree.
var globalARIA = []string{
	"aria-atomic", "aria-busy", "aria-controls", "aria-current", "aria-describedby", "aria-description",
	"aria-details", "aria-dropeffect", "aria-flowto", "aria-grabbed", "aria-keyshortcuts", "aria-label",
	"aria-labelledby", "aria-live", "aria-owns", "aria-relevant", "aria-roledescription",
}

func hasGlobalARIA(n *dom.Node) bool {
	for _, a := range n.Attrs {
		if len(a.Name) > 5 && a.Name[:5] == "aria-" {
			for _, g := range globalARIA {
				if a.Name == g {
					return true
				}
			}
		}
	}
	return false
}

// isSectioning reports whether n is sectioning content (or main), which
// scopes header/footer/aside (HTML-AAM).
func isSectioning(n *dom.Node) bool {
	if !n.IsElement() || n.Namespace != dom.NamespaceHTML {
		return false
	}
	switch n.LocalName {
	case "article", "aside", "main", "nav", "section":
		return true
	}
	if r, ok := explicitRole(n); ok {
		switch r {
		case a11y.RoleArticle, a11y.RoleComplementary, a11y.RoleMain, a11y.RoleNavigation, a11y.RoleRegion:
			return true
		}
	}
	return false
}

// inSectioningContent is inSectioning without main.
func inSectioningContent(n *dom.Node) bool {
	for p, i := n.Parent, 0; p != nil && i < 256; p, i = p.Parent, i+1 {
		if isSectioning(p) && !p.IsHTMLElement("main") {
			if r, ok := explicitRole(p); !ok || r != a11y.RoleMain {
				return true
			}
		}
	}
	return false
}

func inSectioning(n *dom.Node) bool {
	for p, i := n.Parent, 0; p != nil && i < 256; p, i = p.Parent, i+1 {
		if isSectioning(p) {
			return true
		}
	}
	return false
}

// hasAccessibleNameAttr reports whether n has an author-provided name
// (aria-label/aria-labelledby/title), which turns section into region
// and keeps named form/region roles.
func hasAuthorName(n *dom.Node) bool {
	if v, ok := n.GetAttribute("aria-label"); ok && strings.TrimSpace(v) != "" {
		return true
	}
	if v, ok := n.GetAttribute("aria-labelledby"); ok && strings.TrimSpace(v) != "" {
		return true
	}
	if v, ok := n.GetAttribute("title"); ok && strings.TrimSpace(v) != "" {
		return true
	}
	return false
}

// implicitRole is the HTML-AAM role of an HTML element (SVG and MathML
// roots handled too). RoleGeneric is returned for elements without
// semantics; RoleNone for elements never exposed on their own.
func (b *builder) implicitRole(n *dom.Node, cs *css.ComputedStyle) a11y.Role {
	switch n.Namespace {
	case dom.NamespaceSVG:
		if n.LocalName == "svg" {
			if hasAuthorName(n) || svgTitle(n) != "" {
				return a11y.RoleImage
			}
			return a11y.RoleSvgRoot
		}
		if svgTitle(n) != "" || hasAuthorName(n) {
			return a11y.RoleGraphicsSymbol
		}
		return a11y.RoleNone
	case dom.NamespaceMathML:
		if n.LocalName == "math" {
			return a11y.RoleMathMLMath
		}
		return a11y.RoleGeneric
	case dom.NamespaceHTML:
	default:
		return a11y.RoleGeneric
	}
	switch n.LocalName {
	case "a":
		if n.HasAttribute("href") {
			return a11y.RoleLink
		}
		return a11y.RoleGeneric
	case "area":
		if n.HasAttribute("href") {
			return a11y.RoleLink
		}
		return a11y.RoleNone
	case "abbr":
		return a11y.RoleAbbr
	case "address", "hgroup", "details", "optgroup":
		return a11y.RoleGroup
	case "article":
		return a11y.RoleArticle
	case "aside":
		// scoped to body or main: complementary; to sectioning content:
		// complementary only when named (HTML-AAM)
		if inSectioningContent(n) && !hasAuthorName(n) {
			return a11y.RoleGeneric
		}
		return a11y.RoleComplementary
	case "audio":
		return a11y.RoleAudio
	case "video":
		return a11y.RoleVideo
	case "blockquote":
		return a11y.RoleBlockquote
	case "br":
		return a11y.RoleLineBreak
	case "button":
		return a11y.RoleButton
	case "canvas":
		return a11y.RoleCanvas
	case "caption":
		return a11y.RoleCaption
	case "code":
		return a11y.RoleCode
	case "dd":
		return a11y.RoleDefinition
	case "del", "s":
		return a11y.RoleDeletion
	case "ins":
		return a11y.RoleInsertion
	case "dfn", "dt":
		return a11y.RoleTerm
	case "dialog":
		return a11y.RoleDialog
	case "dl":
		return a11y.RoleDescriptionList
	case "em":
		return a11y.RoleEmphasis
	case "strong":
		return a11y.RoleStrong
	case "embed", "object":
		return a11y.RoleEmbeddedObject
	case "fieldset":
		return a11y.RoleGroup
	case "figcaption":
		return a11y.RoleFigcaption
	case "figure":
		return a11y.RoleFigure
	case "footer":
		if inSectioning(n) {
			return a11y.RoleSectionFooter
		}
		return a11y.RoleContentInfo
	case "header":
		if inSectioning(n) {
			return a11y.RoleSectionHeader
		}
		return a11y.RoleBanner
	case "form":
		return a11y.RoleForm
	case "h1", "h2", "h3", "h4", "h5", "h6":
		return a11y.RoleHeading
	case "hr":
		return a11y.RoleSeparator
	case "iframe", "frame":
		return a11y.RoleIframe
	case "img":
		if v, ok := n.GetAttribute("alt"); ok && v == "" && !hasAuthorName(n) {
			return a11y.RoleNone
		}
		return a11y.RoleImage
	case "input":
		return inputRole(n)
	case "label":
		return a11y.RoleLabelText
	case "legend":
		return a11y.RoleLegend
	case "li":
		return a11y.RoleListItem
	case "main":
		return a11y.RoleMain
	case "mark":
		return a11y.RoleMark
	case "math":
		return a11y.RoleMathMLMath
	case "menu", "ol", "ul":
		return a11y.RoleList
	case "meter":
		return a11y.RoleMeter
	case "nav":
		return a11y.RoleNavigation
	case "option":
		return a11y.RoleOption
	case "output":
		return a11y.RoleStatus
	case "p":
		return a11y.RoleParagraph
	case "progress":
		return a11y.RoleProgressBar
	case "search":
		return a11y.RoleSearch
	case "section":
		if hasAuthorName(n) {
			return a11y.RoleRegion
		}
		return a11y.RoleGeneric
	case "select":
		if n.IsMultipleSelect() || selectSize(n) > 1 {
			return a11y.RoleListBox
		}
		return a11y.RoleComboBox
	case "sub":
		return a11y.RoleSubscript
	case "sup":
		return a11y.RoleSuperscript
	case "summary":
		if p := n.Parent; p != nil && p.IsHTMLElement("details") && firstSummary(p) == n {
			return a11y.RoleDisclosureTriangle
		}
		return a11y.RoleGeneric
	case "table":
		if b.isDataTable(n) {
			return a11y.RoleTable
		}
		return a11y.RoleLayoutTable
	case "thead", "tfoot":
		if t := b.tableOf(n); t != nil && b.isDataTable(t) {
			return a11y.RoleRowGroup
		}
		return a11y.RoleNone
	case "tbody":
		return a11y.RoleNone
	case "tr":
		if t := b.tableOf(n); t != nil && b.isDataTable(t) {
			return a11y.RoleRow
		}
		return a11y.RoleLayoutTableRow
	case "td", "th":
		t := b.tableOf(n)
		if t == nil || !b.isDataTable(t) {
			return a11y.RoleLayoutTableCell
		}
		if n.LocalName == "th" {
			return b.headerRole(n)
		}
		if r, ok := explicitRole(t); ok && (r == a11y.RoleGrid || r == a11y.RoleTreeGrid) {
			return a11y.RoleGridCell
		}
		return a11y.RoleCell
	case "textarea":
		return a11y.RoleTextField
	case "time":
		return a11y.RoleTime
	case "body", "picture":
		return a11y.RoleGeneric // exposed only in some cases (keepsGeneric)
	case "html", "slot", "source", "track", "wbr", "col", "colgroup", "template",
		"script", "style", "noscript", "head", "meta", "link", "title", "base", "param", "datalist", "rp":
		return a11y.RoleNone
	case "ruby":
		return a11y.RoleRuby
	case "rt":
		return a11y.RoleRubyAnnotation
	}
	return a11y.RoleGeneric
}

func inputRole(n *dom.Node) a11y.Role {
	switch n.InputType() {
	case "hidden":
		return a11y.RoleNone
	case "button", "submit", "reset", "image", "file":
		return a11y.RoleButton
	case "checkbox":
		return a11y.RoleCheckBox
	case "radio":
		return a11y.RoleRadio
	case "range":
		return a11y.RoleSlider
	case "number":
		return a11y.RoleSpinButton
	case "search":
		if n.HasAttribute("list") {
			return a11y.RoleComboBox
		}
		return a11y.RoleSearchBox
	case "color":
		return a11y.RoleColorWell
	case "date":
		return a11y.RoleDate
	case "datetime-local", "month", "week":
		return a11y.RoleDateTime
	case "time":
		return a11y.RoleInputTime
	}
	if n.HasAttribute("list") {
		return a11y.RoleComboBox
	}
	return a11y.RoleTextField
}

func selectSize(n *dom.Node) int {
	v, ok := n.GetAttribute("size")
	if !ok {
		return 0
	}
	x := 0
	for _, c := range strings.TrimSpace(v) {
		if c < '0' || c > '9' || x > 1e6 {
			break
		}
		x = x*10 + int(c-'0')
	}
	return x
}

func firstSummary(details *dom.Node) *dom.Node {
	for c := details.FirstChild; c != nil; c = c.NextSibling {
		if c.IsHTMLElement("summary") {
			return c
		}
	}
	return nil
}

func svgTitle(n *dom.Node) string {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.IsElement() && c.Namespace == dom.NamespaceSVG && c.LocalName == "title" {
			return collapseAll(c.TextContent())
		}
	}
	return ""
}

// nameFromContents reports whether the role takes its name from its
// descendants (accname 1.2 step 2F), as Chromium does.
func nameFromContents(r a11y.Role) bool {
	switch r {
	case a11y.RoleButton, a11y.RoleToggleButton, a11y.RoleCell, a11y.RoleCheckBox, a11y.RoleColumnHeader,
		a11y.RoleGridCell, a11y.RoleHeading, a11y.RoleLink, a11y.RoleMenuItem, a11y.RoleMenuItemCheckBox,
		a11y.RoleMenuItemRadio, a11y.RoleOption, a11y.RoleRadio, a11y.RoleRowHeader, a11y.RoleSwitch, a11y.RoleTab,
		a11y.RoleTooltip, a11y.RoleTreeItem, a11y.RoleTerm, a11y.RoleDisclosureTriangle, a11y.RoleLayoutTableCell,
		a11y.RoleListMarker, a11y.RoleStaticText:
		return true
	}
	return false
}

// excludedFromContents reports whether element n (role r, as computed by
// roleForName) gives no contents to an ancestor's name from content
// (Chromium: landmarks and containers such as nav, header, article,
// dialog, data tables; their author name or native label still counts).
// Measured against Chromium: <footer>, <address> and <details> do
// contribute, an <aside> never does (even when scoped to a section,
// where it is exposed as generic).
func excludedFromContents(n *dom.Node, r a11y.Role) bool {
	if !n.IsElement() {
		return false
	}
	if _, explicit := explicitRole(n); !explicit && n.Namespace == dom.NamespaceHTML {
		switch n.LocalName {
		case "footer", "address", "details":
			return false
		case "aside":
			return true
		}
	}
	switch r {
	case a11y.RoleAlert, a11y.RoleAlertDialog, a11y.RoleApplication, a11y.RoleArticle, a11y.RoleBanner,
		a11y.RoleBlockquote, a11y.RoleComplementary, a11y.RoleContentInfo, a11y.RoleDialog, a11y.RoleDocument,
		a11y.RoleFeed, a11y.RoleFigure, a11y.RoleGrid, a11y.RoleGroup, a11y.RoleImage, a11y.RoleListBox,
		a11y.RoleLog, a11y.RoleMain, a11y.RoleMarquee, a11y.RoleMenu, a11y.RoleMenuBar, a11y.RoleNavigation,
		a11y.RoleNote, a11y.RoleRadioGroup, a11y.RoleRow, a11y.RoleRowGroup, a11y.RoleSearch, a11y.RoleSeparator,
		a11y.RoleStatus, a11y.RoleTable, a11y.RoleTabList, a11y.RoleTabPanel, a11y.RoleTimer, a11y.RoleToolbar,
		a11y.RoleTree, a11y.RoleTreeGrid, a11y.RoleSectionHeader, a11y.RoleSectionFooter:
		return true
	}
	return false
}

// prohibitsName: roles whose name Chromium does not take from title (but
// still from aria-label/labelledby).
func titleNotName(r a11y.Role) bool {
	switch r {
	case a11y.RoleGeneric, a11y.RoleNone, a11y.RoleStaticText, a11y.RoleLineBreak, a11y.RoleParagraph,
		a11y.RoleCaption, a11y.RoleLegend, a11y.RoleLabelText, a11y.RoleCode, a11y.RoleEmphasis,
		a11y.RoleStrong, a11y.RoleDeletion, a11y.RoleInsertion, a11y.RoleSubscript, a11y.RoleSuperscript,
		a11y.RoleMark, a11y.RoleTime:
		return true
	}
	return false
}

// childrenPresentational: roles whose descendants are not exposed.
func childrenPresentational(r a11y.Role) bool {
	switch r {
	case a11y.RoleImage, a11y.RoleSlider, a11y.RoleProgressBar, a11y.RoleScrollBar, a11y.RoleSeparator:
		return true
	}
	return false
}

// keepsGeneric decides whether an element without semantics is exposed
// (as Chromium: elements that may be relation targets or look clickable,
// elements with a paint layer, and block containers holding lines of
// text; spans and other inline elements only for the first two reasons).
func keepsGeneric(n *dom.Node, cs *css.ComputedStyle, parentCS *css.ComputedStyle, style func(*dom.Node) *css.ComputedStyle) bool {
	if n.GetAttr("id") != "" || n.HasAttribute("onclick") {
		return true
	}
	if hasGlobalARIA(n) || n.HasAttribute("tabindex") || n.HasAttribute("title") || n.IsContentEditable() &&
		(n.Parent == nil || !n.Parent.IsContentEditable()) {
		return true
	}
	if r, ok := explicitRole(n); ok && r == a11y.RoleGeneric {
		return true
	}
	if cs == nil {
		return false
	}
	if n.FirstChild != nil && hasLayer(cs) {
		return true
	}
	if n.IsHTMLElement("span") || n.IsHTMLElement("font") {
		return false
	}
	switch cs.Display.Outer {
	case css.DisplayOuterBlock:
		return childrenInline(n, style)
	case css.DisplayOuterInternal:
		return cs.Display.Inner == css.DisplayTableCell && childrenInline(n, style)
	}
	return false
}

// hasLayer approximates whether an element gets its own paint layer
// (positioned, clipped, transformed, translucent or filtered).
func hasLayer(cs *css.ComputedStyle) bool {
	return cs.Position != css.PositionStatic || cs.OverflowX != css.OverflowVisible || cs.OverflowY != css.OverflowVisible ||
		cs.Opacity < 1 || len(cs.Transform) > 0 || len(cs.Filter) > 0 || len(cs.BackdropFilter) > 0
}

// childrenInline reports whether a block container lays out lines: no
// in-flow block-level children, and some inline content (text, inline
// or out-of-flow boxes) making a line box. Bounded.
func childrenInline(n *dom.Node, style func(*dom.Node) *css.ComputedStyle) bool {
	if cs := style(n); cs != nil && (cs.Display.Inner == css.DisplayInnerFlex || cs.Display.Inner == css.DisplayInnerGrid ||
		cs.Display.Inner == css.DisplayInnerTable) {
		return false
	}
	lines := false
	i := 0
	for c := n.FirstChild; c != nil && i < 512; c, i = c.NextSibling, i+1 {
		if c.Type == dom.TextNode {
			if strings.TrimLeft(c.Data, " \t\n\r\f") != "" {
				lines = true
			}
			continue
		}
		if c.Type != dom.ElementNode {
			continue
		}
		ccs := style(c)
		if ccs == nil || ccs.Display.IsNone() || ccs.Display.IsContents() {
			continue
		}
		lines = true
		if ccs.Position == css.PositionAbsolute || ccs.Position == css.PositionFixed || ccs.Float != css.FloatNone {
			continue
		}
		if ccs.Display.Outer != css.DisplayOuterInline {
			return false
		}
	}
	return lines
}

func isInlineTag(n *dom.Node) bool {
	switch n.LocalName {
	case "span", "a", "b", "i", "u", "em", "strong", "small", "font", "label":
		return true
	}
	return false
}
