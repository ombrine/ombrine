package ui

import (
	"encoding/json"
	htmltemplate "html/template"
	"math"
	"net/url"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/a11y"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/profile"
)

// Toolbar customisation: the optional buttons (bookmark star, shield,
// JavaScript pin, theme, AI assistant, downloads) can be hidden from the
// toolbar's context menu (right click on the toolbar, or the Menu key /
// Shift+F10 on a focused toolbar button) or about:settings → Toolbar.
// Every button is shown by default. The choice is the regular profile's
// "toolbar" prefs section, {"hidden":["theme",…]}, shared by every window
// of the run (private ones too, like the theme). A hidden button's
// feature keeps working: its shortcut, the ☰ menu, the site information
// popup and about:settings still reach it.
//
// The theme button stays visible by default, also after the user picked
// a theme: it is the only one-click way to the forced dark reading mode
// and shows it (the dot), and a button vanishing right after it was used
// reads as a bug. Hiding it is one right click away.

// toolbarPrefsKey is the prefs section of the customisation.
const toolbarPrefsKey = "toolbar"

// toolbarOptional lists the buttons the user may hide, in menu order.
var toolbarOptional = [...]toolbarOption{
	{tbStar, i18n.M("toolbar_custom.star", "Bookmark star"), i18n.M("toolbar_custom.star_desc", "Bookmark this tab ({key})"), func() string { return accelLabel(false, "D") }},
	{tbShield, i18n.M("toolbar_custom.shield", "Content blocking shield"), i18n.M("toolbar_custom.shield_desc", "Blocked count, per-site switch"), nil},
	{tbPin, i18n.M("toolbar_custom.pin", "JavaScript remember pin"), i18n.M("toolbar_custom.pin_desc", "Saves a site's JS choice"), nil},
	{tbTheme, i18n.M("toolbar_custom.theme", "Theme"), i18n.M("toolbar_custom.theme_desc", "Light, dark, Force dark on pages"), nil},
	{tbAssist, i18n.M("toolbar_custom.assistant", "AI assistant"), i18n.M("toolbar_custom.assistant_desc", "Side panel ({key})"), assistShortcut},
	{tbDownloads, i18n.M("toolbar_custom.downloads", "Downloads"), i18n.M("toolbar_custom.downloads_desc", "While downloading"), nil},
}

// toolbarOption is a button the user may hide: its name and description
// (translated when shown) and the shortcut the description names.
type toolbarOption struct {
	item        tbItem
	label, desc i18n.Msg
	key         func() string // fills {key} in desc; nil if it has none
}

func (o toolbarOption) labelText() string { return o.label.String() }

func (o toolbarOption) descText() string {
	if o.key != nil {
		return o.desc.T("key", o.key())
	}
	return o.desc.String()
}

// toolbarState is Browser.tb.
type toolbarState struct {
	hidden   uint16 // user-hidden items (bit per tbItem)
	cancel   func()
	ctxX     float64 // customise popup's left edge (chrome px)
	tipName  string  // hovered button whose tooltip is pending or shown
	tipSince time.Time
}

type toolbarPrefs struct {
	Hidden []string `json:"hidden,omitempty"`
}

// parseToolbarPrefs reads the section: unknown or non-optional names are
// ignored.
func parseToolbarPrefs(raw json.RawMessage) uint16 {
	var tp toolbarPrefs
	if len(raw) == 0 || json.Unmarshal(raw, &tp) != nil {
		return 0
	}
	var m uint16
	for i, n := range tp.Hidden {
		if i >= 32 {
			break
		}
		if it, ok := tbItemByName(n); ok && (1<<it)&tbOptionalMask != 0 {
			m |= 1 << it
		}
	}
	return m
}

func toolbarPrefsJSON(hidden uint16) json.RawMessage {
	tp := toolbarPrefs{}
	for _, o := range toolbarOptional {
		if hidden&(1<<o.item) != 0 {
			tp.Hidden = append(tp.Hidden, tbNames[o.item])
		}
	}
	if len(tp.Hidden) == 0 {
		return nil // the defaults: drop the section
	}
	raw, _ := json.Marshal(tp)
	return raw
}

// initToolbar reads the customisation and follows its changes (run).
func (b *Browser) initToolbar() {
	ps := b.mainPrefs() // jsbutton.go: the regular profile's
	if ps == nil {
		return
	}
	b.tb.hidden = parseToolbarPrefs(ps.Extra(toolbarPrefsKey))
	b.tb.cancel = ps.Subscribe(func(c profile.PrefsChange) {
		if c.Extra != toolbarPrefsKey {
			return
		}
		m := parseToolbarPrefs(ps.Extra(toolbarPrefsKey))
		b.postUser(func() {
			if b.tb.hidden != m {
				b.tb.hidden = m
				b.toolbarChanged()
			}
		})
	})
}

// stopToolbar drops the subscription (window closing).
func (b *Browser) stopToolbar() {
	if b.tb.cancel != nil {
		b.tb.cancel()
		b.tb.cancel = nil
	}
}

// toolbarChanged repaints after the toolbar's buttons changed.
func (b *Browser) toolbarChanged() {
	b.pop.dirty, b.dirtyCh = true, true
	if b.acc.kfocus != "" && !b.itemValid(b.acc.kfocus) {
		b.acc.kfocus = "menu" // a hidden button had the keyboard focus
	}
	b.updateTextInputRect() // the address bar may have moved
}

// setToolbarHidden hides or shows an optional button and saves it.
func (b *Browser) setToolbarHidden(it tbItem, hide bool) {
	if it >= tbCount || (1<<it)&tbOptionalMask == 0 {
		return
	}
	m := b.tb.hidden &^ (1 << it)
	if hide {
		m |= 1 << it
	}
	if m == b.tb.hidden {
		return
	}
	b.tb.hidden = m
	b.toolbarChanged()
	if ps := b.mainPrefs(); ps != nil {
		toolbarSave.latest.Store(uint32(m))
		go func() { // a disk write: off the UI goroutine; other windows follow
			toolbarSave.mu.Lock()
			defer toolbarSave.mu.Unlock()
			// the latest choice wins when toggles race
			ps.SetExtra(toolbarPrefsKey, toolbarPrefsJSON(uint16(toolbarSave.latest.Load())))
		}()
	}
}

// toolbarSave serialises the prefs writes of setToolbarHidden.
var toolbarSave struct {
	mu     sync.Mutex
	latest atomic.Uint32
}

// toolbarOptionOffered reports whether the customise menu lists it (the
// shield only with a content blocker, the pin only with the JavaScript
// button).
func (b *Browser) toolbarOptionOffered(it tbItem) bool {
	switch it {
	case tbShield:
		return b.contentBlocker() != nil
	case tbPin:
		return b.jsShown()
	}
	return true
}

// toolbarItems are the rows of the customise popup.
func (b *Browser) toolbarCustomItems() []popItem {
	items := []popItem{{kind: itemHeader, label: i18n.T("toolbar_custom.show_in_toolbar", "Show in toolbar")}}
	for _, o := range toolbarOptional {
		if !b.toolbarOptionOffered(o.item) {
			continue
		}
		it := o.item
		on := b.tb.hidden&(1<<it) == 0
		items = append(items, popItem{kind: itemToggle, id: "tb-" + tbNames[it], label: o.labelText(), hint: o.descText(), on: on,
			act: func() { b.setToolbarHidden(it, on) }})
	}
	items = append(items, popItem{kind: itemSep}, popItem{kind: itemLink, id: "tb-settings", label: i18n.T("toolbar_custom.settings_link", "Toolbar settings"), act: func() {
		b.closePopup()
		b.openSettings("about:settings#toolbar")
	}})
	return items
}

// toolbarContextMenu opens the customise popup for a right click at
// chrome (x, y) on the toolbar outside the address bar; true if it did.
func (b *Browser) toolbarContextMenu(x, y float64) bool {
	if !b.chromeShown() || b.phoneLayout() || y < tabH || y >= chromeH || b.addressRect().Inset(0, 0, 0, -2).Contains(geom.Pt(x, y)) {
		return false
	}
	b.pressBtn = ""
	b.openToolbarCustom(x, false)
	return true
}

// openToolbarCustom opens the customise popup with its left edge near x.
func (b *Browser) openToolbarCustom(x float64, keyboard bool) {
	b.openPopup(popupToolbar, keyboard)
	b.tb.ctxX = x
}

// toolbarCustomX is the popup's left edge (popupRect).
func (b *Browser) toolbarCustomX(w float64) float64 {
	return math.Max(4, math.Min(b.tb.ctxX-12, b.uiW()-w-4))
}

// toolbarCtxKey opens the customise popup from the keyboard (the Menu
// key or Shift+F10 on a focused toolbar button); true if it did.
func (b *Browser) toolbarCtxKey(focus string) bool {
	if !tbIsIcon(focus) && focus != "siteinfo" {
		return false
	}
	r, ok := b.chromeItemRect(focus)
	if !ok {
		return false
	}
	b.openToolbarCustom(r.Min.X, true)
	return true
}

// --- overflow: buttons that do not fit are reached from the ☰ menu ---

// withToolbarOverflow puts the collapsed buttons at the top of the ☰
// menu's rows.
func (b *Browser) withToolbarOverflow(items []popItem) []popItem {
	over := b.toolbarLayout().over
	if over == 0 {
		return items
	}
	var top []popItem
	t := b.cur()
	if over&(1<<tbStar) != 0 && t != nil && bookmarkable(t.url) {
		label := i18n.T("toolbar_custom.bookmark_tab", "Bookmark this tab")
		if b.isBookmarked(t) {
			label = i18n.T("toolbar_custom.edit_bookmark", "Edit bookmark")
		}
		top = append(top, popItem{kind: itemAction, id: "tb-star", label: label, hint: accelLabel(false, "D"), act: func() {
			b.closePopup()
			b.starClicked(false) // bmedit.go: the bubble opens under the menu button
		}})
	}
	if over&(1<<tbShield) != 0 {
		// a menu label, not the button's tooltip; the state goes right
		hint := ""
		if t != nil && t.page != nil {
			if n, en, act := t.page.ContentBlocking(); act && en {
				hint = i18n.T("toolbar_custom.n_blocked", "{n} blocked", "n", n)
			} else if act {
				hint = i18n.T("toolbar_custom.off_for_site", "Off for this site")
			}
		}
		top = append(top, popItem{kind: itemAction, id: "tb-shield", label: i18n.T("toolbar_custom.content_blocking", "Content blocking…"), hint: hint, act: func() {
			b.openPopup(popupShield, false)
		}})
	}
	if over&(1<<tbAssist) != 0 {
		top = append(top, popItem{kind: itemAction, id: "tb-assistant", label: i18n.T("toolbar_custom.assistant", "AI assistant"), hint: assistShortcut(), act: func() {
			b.closePopup()
			b.toggleAssistant() // assistant_panel.go
		}})
	}
	if over&(1<<tbTheme) != 0 {
		top = append(top, popItem{kind: itemAction, id: "tb-theme", label: i18n.T("toolbar_custom.theme_menu", "Theme…"), hint: b.themeValue(), act: func() {
			b.openPopup(popupTheme, false)
		}})
	}
	if len(top) == 0 {
		return items
	}
	return append(append(top, popItem{kind: itemSep}), items...)
}

// --- about:settings → Toolbar ---

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "toolbar", Title: "Toolbar", TitleMsg: i18n.M("settings.section.toolbar", "Toolbar"), Group: engine.SettingsGroupAppearance, Order: 110, // i18n:ignore: English title (TitleMsg is shown)
		Keywords:    "toolbar buttons customise customize hide show star bookmark shield pin theme assistant downloads",
		KeywordsMsg: i18n.M("settings.toolbar.keywords", "toolbar buttons hide show star bookmark shield pin theme assistant downloads"),
		Render:      renderToolbarSettings, Action: toolbarSettingsAction})
}

var toolbarSettingsTmpl = htmltemplate.Must(htmltemplate.New("toolbar").Funcs(i18n.Funcs()).Parse(`<p class="desc">{{T "settings.toolbar.desc" "Buttons shown right of the address bar. Right-click the toolbar for the same choices. When the window is too narrow, buttons that don't fit move to the ☰ menu. A hidden button's feature keeps working through its shortcut and the menus."}}</p>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="buttons">
{{range .Opts}}<div class="opt"><span class="lab">{{.Label}}<div class="desc">{{.Desc}}</div></span><input type="checkbox" name="show" value="{{.Name}}" aria-label="{{T "settings.toolbar.show_aria" "Show {label}" "label" .Label}}"{{if .On}} checked{{end}}></div>
{{end}}</form>
{{if .Private}}<p class="desc">{{T "settings.toolbar.private" "These choices are made in a regular window; private windows follow them."}}</p>{{end}}`))

type toolbarOptView struct {
	Name, Label, Desc string
	On                bool
}

func renderToolbarSettings(c *engine.SettingsContext) htmltemplate.HTML {
	if c.Prefs == nil {
		return ""
	}
	hidden := parseToolbarPrefs(c.Prefs.Extra(toolbarPrefsKey))
	var opts []toolbarOptView
	for _, o := range toolbarOptional {
		opts = append(opts, toolbarOptView{Name: tbNames[o.item], Label: o.labelText(), Desc: o.descText(), On: hidden&(1<<o.item) == 0})
	}
	data := map[string]any{"C": c, "Opts": opts, "Private": c.Profile != nil && c.Profile.Private()}
	var buf strings.Builder
	if err := toolbarSettingsTmpl.Execute(&buf, data); err != nil {
		return ""
	}
	return htmltemplate.HTML(buf.String())
}

func toolbarSettingsAction(c *engine.SettingsContext, f url.Values) string {
	if c.Prefs == nil || f.Get("op") != "buttons" {
		return ""
	}
	if c.Profile != nil && c.Profile.Private() {
		return i18n.T("settings.toolbar.private_action", "Change the toolbar in a regular window.")
	}
	hidden := uint16(tbOptionalMask)
	for i, n := range f["show"] {
		if i >= 32 {
			break
		}
		if it, ok := tbItemByName(n); ok {
			hidden &^= 1 << it
		}
	}
	if err := c.Prefs.SetExtra(toolbarPrefsKey, toolbarPrefsJSON(hidden)); err != nil {
		return i18n.T("settings.toolbar.save_failed", "Settings could not be saved: {err}", "err", err.Error())
	}
	return engine.SettingsSavedMessage()
}

// --- accessibility ---

// axAssistBtn is the AI assistant button's node (a11y.go's fixed ids).
const axAssistBtn a11y.NodeID = 33

// assistButtonAX is the AI assistant button's node: a toggle, pressed
// while the side panel is open.
func (b *Browser) assistButtonAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) a11y.Node {
	n := btn(axAssistBtn, "assistant", i18n.T("toolbar_custom.assistant", "AI assistant"), true, b.assistButtonRect())
	n.Role = a11y.RoleToggleButton
	n.States |= a11y.StatePressable
	if b.as != nil && b.as.open {
		n.States |= a11y.StatePressed
	}
	n.KeyShortcuts = assistShortcut()
	return n
}

// toolbarAXShortcuts adds the keyboard shortcuts of the toolbar buttons
// that have one to their nodes (a11y.go).
func (b *Browser) toolbarAXShortcuts(kids []a11y.Node) {
	mac := runtime.GOOS == "darwin"
	for i := range kids {
		n := &kids[i]
		if n.KeyShortcuts != "" {
			continue
		}
		switch n.ID {
		case axBack:
			n.KeyShortcuts = "Alt+ArrowLeft"
			if mac {
				n.KeyShortcuts = "Meta+["
			}
		case axForward:
			n.KeyShortcuts = "Alt+ArrowRight"
			if mac {
				n.KeyShortcuts = "Meta+]"
			}
		case axReload:
			n.KeyShortcuts = accelLabel(false, "R")
			if t := b.cur(); t != nil && (t.loading || t.hung) {
				n.KeyShortcuts = "Escape"
			}
		case axMenuBtn:
			if !mac {
				n.KeyShortcuts = "Alt+F"
			}
		}
	}
}
