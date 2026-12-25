package ui

import (
	"io"
	"math"
	"sync"

	"browser/gfx"
	"browser/platform"
	"browser/profile"
)

// Browser chrome themes: light, dark and private (a dark theme with its
// own accent, as Chrome's incognito windows), chosen from Prefs.Theme
// ("system" | "light" | "dark") and the system light/dark setting
// (platform.SystemColorScheme). Pages see the same choice through
// prefers-color-scheme (engine.Page.SetPrefersDark); private windows do
// not change what pages see.
//
// Every colour the chrome paints is a token of Theme. Painting code reads
// the tokens through the col* variables below, which hold the theme of
// the window being painted: Browser.render sets them (useTheme) and paints
// under themeMu, so windows with different themes (a private window next
// to a normal one) never see each other's colours. Do not paint chrome
// outside render, and do not write colour literals in ui: add a token
// (theme_test.go checks both).

// Theme is a set of chrome colours.
type Theme struct {
	Name string
	Dark bool

	Chrome    gfx.Solid // tab strip background (window frame)
	Toolbar   gfx.Solid // toolbar, status bubble
	TabActive gfx.Solid
	TabIdle   gfx.Solid
	Border    gfx.Solid // separators, outlines
	Text      gfx.Solid
	TextDim   gfx.Solid // secondary text, hints
	Icon      gfx.Solid
	IconOff   gfx.Solid // disabled icons
	Field     gfx.Solid // omnibox, text fields, dialogs
	Focus     gfx.Solid // accent: focus rings, primary buttons, checked boxes
	OnAccent  gfx.Solid // text and marks on Focus
	FocusRing gfx.Solid // translucent focus halo
	Sel       gfx.Solid // text selection
	Hover     gfx.Solid // translucent hover/pressed overlay
	SelRow    gfx.Solid // selected row in lists
	Progress  gfx.Solid // loading bar, spinner

	Popup          gfx.Solid // menus, popups, suggestions
	PopupLine      gfx.Solid // popup separators and outline
	PopHover       gfx.Solid // hovered popup row
	Link           gfx.Solid
	Shadow         gfx.Solid // popup shadow layer (painted several times)
	ShadowBase     gfx.Solid // shadow colour, alpha set by the painter
	Scrim          gfx.Solid // page dimming behind modal dialogs
	DialogShadow   gfx.Solid
	ToggleOff      gfx.Solid // switch track (off)
	ToggleDisabled gfx.Solid
	Secure         gfx.Solid // positive status (secure connection)
	UserCA         gfx.Solid // padlock of a site verified by a certificate authority the user added (siteinfo.go)
	Warn           gfx.Solid // warnings, destructive actions
	Error          gfx.Solid
	Toast          gfx.Solid // notices over the page (fullscreen, toasts)
	ToastText      gfx.Solid
	Ghost          gfx.Solid // drag image background
	PreviewBg      gfx.Solid // print preview backdrop
	PrintShadow    gfx.Solid
	PageBg         gfx.Solid // page area before the first frame
	Shield         gfx.Solid // content blocking shield (blocking on)
	Badge          gfx.Solid // count badge background
	OnBadge        gfx.Solid // count badge text
	Surface        gfx.Solid // raised surface on a popup (file icons)
	Track          gfx.Solid // progress bar track
	Folder         gfx.Solid // folder glyph

	// Groups are the tab group colours (grey, blue, red, yellow, green,
	// pink, purple, cyan, orange); GroupText is the title text on them.
	Groups    [9]gfx.Solid
	GroupText [9]gfx.Solid
	// Pick are the element picker's marks over the page (picker.go):
	// hover fill and outline, picked fill and outline, matches outline.
	// Drawn on web content, so the same in every theme.
	Pick [5]gfx.Solid
}

func rgba(r, g, b, a uint8) gfx.Solid { return gfx.SolidRGBA(r, g, b, a) }

// The palettes follow Chrome's (Material) light and dark browser themes;
// text and icons meet WCAG AA against the surfaces they are drawn on
// (theme_test.go).
var (
	themeLight = Theme{
		Name:           "light",
		Chrome:         rgb(222, 225, 230),
		Toolbar:        rgb(247, 248, 250),
		TabActive:      rgb(247, 248, 250),
		TabIdle:        rgb(210, 213, 219),
		Border:         rgb(190, 193, 198),
		Text:           rgb(32, 33, 36),
		TextDim:        rgb(84, 88, 93),
		Icon:           rgb(70, 72, 77),
		IconOff:        rgb(175, 178, 182),
		Field:          rgb(255, 255, 255),
		Focus:          rgb(26, 115, 232),
		OnAccent:       rgb(255, 255, 255),
		FocusRing:      rgba(26, 115, 232, 110),
		Sel:            rgba(26, 115, 232, 70),
		Hover:          rgba(0, 0, 0, 22),
		SelRow:         rgba(26, 115, 232, 30),
		Progress:       rgb(26, 115, 232),
		Popup:          rgb(255, 255, 255),
		PopupLine:      rgb(218, 220, 224),
		PopHover:       rgb(232, 236, 242),
		Link:           rgb(26, 103, 210),
		Shadow:         rgba(0, 0, 0, 14),
		ShadowBase:     rgba(0, 0, 0, 0),
		Scrim:          rgba(0, 0, 0, 70),
		DialogShadow:   rgba(0, 0, 0, 60),
		ToggleOff:      rgb(189, 193, 198),
		ToggleDisabled: rgb(220, 222, 225),
		Secure:         rgb(24, 128, 56),
		UserCA:         rgb(11, 87, 208),
		Warn:           rgb(197, 34, 31),
		Error:          rgb(197, 34, 31),
		Toast:          rgba(32, 33, 36, 235),
		ToastText:      rgb(255, 255, 255),
		Ghost:          rgba(255, 255, 255, 230),
		PreviewBg:      rgb(218, 220, 224),
		PrintShadow:    rgba(0, 0, 0, 40),
		PageBg:         rgb(255, 255, 255),
		Shield:         rgb(214, 84, 32),
		Badge:          rgb(95, 99, 104),
		OnBadge:        rgb(255, 255, 255),
		Surface:        rgb(241, 243, 244),
		Track:          rgb(227, 230, 234),
		Folder:         rgb(130, 160, 210),
		Groups: [9]gfx.Solid{rgb(95, 99, 104), rgb(26, 115, 232), rgb(217, 48, 37), rgb(249, 171, 0),
			rgb(24, 128, 56), rgb(208, 24, 132), rgb(147, 52, 230), rgb(0, 123, 131), rgb(250, 144, 62)},
		Pick: themePick,
	}
	themeDark = Theme{
		Name:           "dark",
		Dark:           true,
		Chrome:         rgb(32, 33, 36),
		Toolbar:        rgb(53, 54, 58),
		TabActive:      rgb(53, 54, 58),
		TabIdle:        rgb(41, 42, 45),
		Border:         rgb(78, 80, 84),
		Text:           rgb(232, 234, 237),
		TextDim:        rgb(168, 173, 179),
		Icon:           rgb(208, 211, 215),
		IconOff:        rgb(95, 99, 104),
		Field:          rgb(32, 33, 36),
		Focus:          rgb(138, 180, 248),
		OnAccent:       rgb(32, 33, 36),
		FocusRing:      rgba(138, 180, 248, 120),
		Sel:            rgba(138, 180, 248, 90),
		Hover:          rgba(255, 255, 255, 26),
		SelRow:         rgba(138, 180, 248, 40),
		Progress:       rgb(138, 180, 248),
		Popup:          rgb(41, 42, 45),
		PopupLine:      rgb(68, 71, 75),
		PopHover:       rgb(60, 64, 67),
		Link:           rgb(138, 180, 248),
		Shadow:         rgba(0, 0, 0, 40),
		ShadowBase:     rgba(0, 0, 0, 0),
		Scrim:          rgba(0, 0, 0, 120),
		DialogShadow:   rgba(0, 0, 0, 140),
		ToggleOff:      rgb(95, 99, 104),
		ToggleDisabled: rgb(60, 64, 67),
		Secure:         rgb(129, 201, 149),
		UserCA:         rgb(124, 172, 248),
		Warn:           rgb(242, 139, 130),
		Error:          rgb(242, 139, 130),
		Toast:          rgba(60, 64, 67, 240),
		ToastText:      rgb(232, 234, 237),
		Ghost:          rgba(41, 42, 45, 230),
		PreviewBg:      rgb(41, 42, 45),
		PrintShadow:    rgba(0, 0, 0, 120),
		PageBg:         rgb(255, 255, 255),
		Shield:         rgb(250, 144, 62),
		Badge:          rgb(189, 193, 198),
		OnBadge:        rgb(32, 33, 36),
		Surface:        rgb(60, 64, 67),
		Track:          rgb(78, 80, 84),
		Folder:         rgb(138, 180, 248),
		Groups:         themeDarkGroups,
		Pick:           themePick,
	}
	// themePrivate is dark with a violet accent and tinted surfaces, so a
	// private window is recognisable at a glance.
	themePrivate = Theme{
		Name:           "private",
		Dark:           true,
		Chrome:         rgb(30, 26, 38),
		Toolbar:        rgb(48, 42, 58),
		TabActive:      rgb(48, 42, 58),
		TabIdle:        rgb(38, 33, 47),
		Border:         rgb(80, 72, 94),
		Text:           rgb(236, 232, 242),
		TextDim:        rgb(176, 168, 190),
		Icon:           rgb(214, 207, 226),
		IconOff:        rgb(98, 90, 112),
		Field:          rgb(28, 24, 35),
		Focus:          rgb(201, 160, 255),
		OnAccent:       rgb(30, 26, 38),
		FocusRing:      rgba(201, 160, 255, 120),
		Sel:            rgba(201, 160, 255, 90),
		Hover:          rgba(255, 255, 255, 26),
		SelRow:         rgba(201, 160, 255, 40),
		Progress:       rgb(201, 160, 255),
		Popup:          rgb(40, 35, 49),
		PopupLine:      rgb(70, 62, 84),
		PopHover:       rgb(62, 55, 76),
		Link:           rgb(201, 160, 255),
		Shadow:         rgba(0, 0, 0, 40),
		ShadowBase:     rgba(0, 0, 0, 0),
		Scrim:          rgba(0, 0, 0, 120),
		DialogShadow:   rgba(0, 0, 0, 140),
		ToggleOff:      rgb(98, 90, 112),
		ToggleDisabled: rgb(62, 55, 76),
		Secure:         rgb(129, 201, 149),
		UserCA:         rgb(124, 172, 248),
		Warn:           rgb(242, 139, 130),
		Error:          rgb(242, 139, 130),
		Toast:          rgba(62, 55, 76, 240),
		ToastText:      rgb(236, 232, 242),
		Ghost:          rgba(40, 35, 49, 230),
		PreviewBg:      rgb(40, 35, 49),
		PrintShadow:    rgba(0, 0, 0, 120),
		PageBg:         rgb(255, 255, 255),
		Shield:         rgb(250, 144, 62),
		Badge:          rgb(190, 180, 206),
		OnBadge:        rgb(30, 26, 38),
		Surface:        rgb(62, 55, 76),
		Track:          rgb(80, 72, 94),
		Folder:         rgb(201, 160, 255),
		Groups:         themeDarkGroups,
		Pick:           themePick,
	}
)

var themePick = [5]gfx.Solid{rgba(26, 115, 232, 60), rgba(26, 115, 232, 230), rgba(217, 48, 37, 70),
	rgba(217, 48, 37, 240), rgba(242, 153, 0, 220)}

var themeDarkGroups = [9]gfx.Solid{rgb(218, 220, 224), rgb(138, 180, 248), rgb(242, 139, 130), rgb(253, 214, 99),
	rgb(129, 201, 149), rgb(255, 139, 203), rgb(197, 138, 249), rgb(120, 217, 236), rgb(252, 173, 112)}

func init() {
	// group title text: whichever of white and the dark text contrasts
	// more with the group colour
	for _, th := range []*Theme{&themeLight, &themeDark, &themePrivate} {
		for i, g := range th.Groups {
			th.GroupText[i] = rgb(255, 255, 255)
			if contrast(g, rgb(32, 33, 36)) > contrast(g, rgb(255, 255, 255)) {
				th.GroupText[i] = rgb(32, 33, 36)
			}
		}
	}
	// the slot of the initial (light) theme was copied before this ran:
	// without this, group titles of light windows were transparent
	colGroupText = themeLight.GroupText
}

// Active theme slots: the theme of the window being painted (useTheme,
// under themeMu, in Browser.render). The initial values are the light
// theme's.
var (
	colChrome         = themeLight.Chrome
	colToolbar        = themeLight.Toolbar
	colTabActive      = themeLight.TabActive
	colTabIdle        = themeLight.TabIdle
	colBorder         = themeLight.Border
	colText           = themeLight.Text
	colTextDim        = themeLight.TextDim
	colIcon           = themeLight.Icon
	colIconOff        = themeLight.IconOff
	colField          = themeLight.Field
	colFocus          = themeLight.Focus
	colOnAccent       = themeLight.OnAccent
	colFocusRing      = themeLight.FocusRing
	colSel            = themeLight.Sel
	colHover          = themeLight.Hover
	colSelRow         = themeLight.SelRow
	colProgress       = themeLight.Progress
	colPopup          = themeLight.Popup
	colPopupLine      = themeLight.PopupLine
	colPopHover       = themeLight.PopHover
	colLink           = themeLight.Link
	colShadow         = themeLight.Shadow
	colShadowBase     = themeLight.ShadowBase
	colScrim          = themeLight.Scrim
	colDialogShadow   = themeLight.DialogShadow
	colToggleOff      = themeLight.ToggleOff
	colToggleDisabled = themeLight.ToggleDisabled
	colSecure         = themeLight.Secure
	colUserCA         = themeLight.UserCA
	colWarn           = themeLight.Warn
	colError          = themeLight.Error
	colToast          = themeLight.Toast
	colToastText      = themeLight.ToastText
	colGhost          = themeLight.Ghost
	colPreviewBg      = themeLight.PreviewBg
	colPrintShadow    = themeLight.PrintShadow
	colPageBg         = themeLight.PageBg
	colShield         = themeLight.Shield
	colBadge          = themeLight.Badge
	colOnBadge        = themeLight.OnBadge
	colSurface        = themeLight.Surface
	colTrack          = themeLight.Track
	colFolder         = themeLight.Folder
	colGroups         = themeLight.Groups
	colGroupText      = themeLight.GroupText
	colPickHover      = themeLight.Pick[0]
	colPickLine       = themeLight.Pick[1]
	colPickSel        = themeLight.Pick[2]
	colPickSelLn      = themeLight.Pick[3]
	colPickMatch      = themeLight.Pick[4]

	themeMu  sync.Mutex // held while painting with the slots
	curTheme = &themeLight
)

// AI agent control chrome (agent_ui.go): one saturated violet in every
// theme, so the "controlled by an AI agent" bar always looks the same.
var (
	colAgent       = gfx.SolidRGBA(106, 27, 154, 255)
	colAgentStripe = gfx.SolidRGBA(142, 68, 190, 255)
	colAgentText   = gfx.SolidRGBA(255, 255, 255, 255)
	colAgentHover  = gfx.SolidRGBA(255, 255, 255, 46)
	// colYoloBar: the agent bar while the assistant runs in YOLO mode
	// (assistant_mode.go), white text like colAgent, every theme
	colYoloBar = gfx.SolidRGBA(183, 28, 28, 255)
)

// useTheme loads th into the slots (themeMu held).
func useTheme(th *Theme) {
	if th == nil || th == curTheme {
		return
	}
	curTheme = th
	colChrome, colToolbar, colTabActive, colTabIdle = th.Chrome, th.Toolbar, th.TabActive, th.TabIdle
	colBorder, colText, colTextDim, colIcon, colIconOff = th.Border, th.Text, th.TextDim, th.Icon, th.IconOff
	colField, colFocus, colOnAccent, colFocusRing = th.Field, th.Focus, th.OnAccent, th.FocusRing
	colSel, colHover, colSelRow, colProgress = th.Sel, th.Hover, th.SelRow, th.Progress
	colPopup, colPopupLine, colPopHover, colLink = th.Popup, th.PopupLine, th.PopHover, th.Link
	colShadow, colShadowBase, colScrim, colDialogShadow = th.Shadow, th.ShadowBase, th.Scrim, th.DialogShadow
	colToggleOff, colToggleDisabled = th.ToggleOff, th.ToggleDisabled
	colSecure, colWarn, colError, colUserCA = th.Secure, th.Warn, th.Error, th.UserCA
	colToast, colToastText, colGhost = th.Toast, th.ToastText, th.Ghost
	colPreviewBg, colPrintShadow, colPageBg = th.PreviewBg, th.PrintShadow, th.PageBg
	colShield, colBadge, colOnBadge = th.Shield, th.Badge, th.OnBadge
	colSurface, colTrack, colFolder = th.Surface, th.Track, th.Folder
	colGroups, colGroupText = th.Groups, th.GroupText
	colPickHover, colPickLine, colPickSel, colPickSelLn, colPickMatch = th.Pick[0], th.Pick[1], th.Pick[2], th.Pick[3], th.Pick[4]
}

// withAlpha returns c with alpha a (shadow layers).
func withAlpha(c gfx.Solid, a uint8) gfx.Solid {
	c.A = a
	return c
}

// themeState is the window's theme selection (Browser.theme).
type themeState struct {
	pref    string               // Prefs.Theme: "system", "light" or "dark"
	sys     platform.ColorScheme // the system setting
	src     platform.ColorSchemer
	cancel  func() // prefs subscription
	private bool   // a private window (Config.Private)
	cur     *Theme
	dark    bool // what pages see (prefers-color-scheme)
}

// effectiveDark resolves the theme preference against the system.
func effectiveDark(pref string, sys platform.ColorScheme) bool {
	switch pref {
	case profile.ThemeDark:
		return true
	case profile.ThemeLight:
		return false
	}
	return sys == platform.ColorSchemeDark
}

// pickTheme returns the chrome theme for a window.
func pickTheme(private, dark bool) *Theme {
	switch {
	case private:
		return &themePrivate
	case dark:
		return &themeDark
	}
	return &themeLight
}

// initTheme reads the theme preference and the system setting and
// follows both (UI goroutine, before the first tab opens).
func (b *Browser) initTheme() {
	ts := &b.theme
	ts.private = b.cfg.Private
	ts.pref = profile.ThemeSystem
	if ps := b.themePrefs(); ps != nil { // themebutton.go: the regular profile's, private windows too
		ts.pref = ps.Get().Theme
		ts.cancel = ps.Subscribe(func(c profile.PrefsChange) {
			if c.Old.Theme != c.New.Theme {
				pref := c.New.Theme
				b.postUser(func() { b.theme.pref = pref; b.applyTheme() })
			}
		})
	}
	ts.src = platform.SystemColorScheme(b.win)
	ts.sys = ts.src.ColorScheme()
	ts.src.SetColorSchemeHandler(func(cs platform.ColorScheme) {
		b.postUser(func() { b.theme.sys = cs; b.applyTheme() })
	})
	b.applyTheme()
}

// stopTheme drops the subscriptions (window closing).
func (b *Browser) stopTheme() {
	ts := &b.theme
	if ts.cancel != nil {
		ts.cancel()
		ts.cancel = nil
	}
	if ts.src != nil {
		ts.src.SetColorSchemeHandler(nil)
		// the portal watcher is ours to close; a window is closed by Run
		if _, isWin := ts.src.(platform.Window); !isWin {
			if c, ok := ts.src.(io.Closer); ok {
				c.Close()
			}
		}
		ts.src = nil
	}
}

// applyTheme recomputes the theme and, when it changed, repaints the
// chrome, updates the title bar and tells every page.
func (b *Browser) applyTheme() {
	ts := &b.theme
	dark := effectiveDark(ts.pref, ts.sys)
	th := pickTheme(ts.private, dark)
	if th == ts.cur && dark == ts.dark {
		return
	}
	pagesChanged := dark != ts.dark || ts.cur == nil
	ts.cur, ts.dark = th, dark
	if tb, ok := b.win.(platform.TitleBarThemer); ok {
		tb.SetTitleBarDark(th.Dark)
	}
	if pagesChanged {
		for _, t := range b.tabs {
			if t.page != nil {
				t.page.SetPrefersDark(dark)
			}
		}
	}
	b.dirtyCh, b.dirtyPg = true, true
	b.pop.dirty = true
}

// pagesPreferDark is what new pages get as prefers-color-scheme.
func (b *Browser) pagesPreferDark() bool { return b.theme.dark }

// chromeTheme returns the window's chrome theme.
func (b *Browser) chromeTheme() *Theme {
	if b.curPrivate() {
		return &themePrivate
	}
	if b.theme.cur == nil {
		return &themeLight
	}
	return b.theme.cur
}

// groupTextColor returns the title colour on tab group colour i.
func groupTextColor(i int) gfx.Solid {
	if i < 0 || i >= len(colGroupText) {
		i = 0
	}
	return colGroupText[i]
}

// luminance is the WCAG relative luminance of an opaque colour.
func luminance(c gfx.Solid) float64 {
	ch := func(v uint8) float64 {
		f := float64(v) / 255
		if f <= 0.04045 {
			return f / 12.92
		}
		return math.Pow((f+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(c.R) + 0.7152*ch(c.G) + 0.0722*ch(c.B)
}

// contrast is the WCAG contrast ratio of two opaque colours (1..21).
func contrast(a, b gfx.Solid) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}
