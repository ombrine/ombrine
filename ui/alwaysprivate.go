package ui

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/download"
	"browser/engine"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// "Always open private windows" (profile.Prefs.AlwaysPrivate, off by
// default), like Firefox's "Always use private browsing mode". With it
// on, the first window of a run is a private window (startAlwaysPrivate:
// also a run started by a link from another application), and Ctrl+N,
// the menu's new window and "Open link in new window" open private
// windows (openNewWindow). Private windows keep no history, session,
// cookies, site data or download list (windows.go: the run's in-memory
// private profile, dropped with the last private window); bookmarks are
// the regular profile's (profile.LinkRegular: shown and saved, as in
// Firefox and Chromium) and saved passwords fill from the regular
// profile's vault (passwords.go). "New regular window" in the ☰ menu
// still opens the regular profile, so the user reaches this setting and
// their normal windows. The setting is read from the regular profile at
// each start and new window: a change applies from the next window.
// Headed MCP runs (AgentStdio) and -private runs ignore it.

// regularProfileOf returns the regular profile of private profile p's
// run (nil: none, e.g. a -private run): profile.LinkRegular (windows.go
// acquirePrivate) links them.
func regularProfileOf(p *profile.Profile) *profile.Profile { return p.RegularProfile() }

// alwaysPrivate reports whether new windows of the run open private.
func (a *app) alwaysPrivate() bool {
	if a == nil || a.prof == nil || a.base.Private || a.base.AgentStdio != nil || a.prof.Private() {
		return false
	}
	return a.prof.Prefs().Get().AlwaysPrivate
}

func (b *Browser) alwaysPrivate() bool { return b.app.alwaysPrivate() }

// startAlwaysPrivate makes the first window of a regular run a private
// window when the setting is on (run, before the window's theme and
// first tab): it takes the run's private profile and loader, so the
// window behaves exactly like one opened with Ctrl+Shift+N, while the
// run keeps the regular profile for "New regular window".
func (b *Browser) startAlwaysPrivate() {
	a := b.app
	if b.cfg.app != nil || a == nil || a.first != b || b.cfg.Private || !a.alwaysPrivate() {
		return
	}
	p := a.acquirePrivate()
	b.prof, b.cfg.Profile, b.cfg.Private = p, p, true
	b.loader = b.cfg.loaderFor(p) // the private loader (windows.go)
}

// openNewWindow opens the window of Ctrl+N and the menu's "New window":
// a private one while "Always open private windows" is on.
func (b *Browser) openNewWindow() (*Browser, error) {
	return b.openWindowAs(nil, nil, b.alwaysPrivate())
}

// openRegularWindow opens a window with the regular profile ("New
// regular window", shown while the setting is on).
func (b *Browser) openRegularWindow() (*Browser, error) {
	return b.openWindowAs(nil, nil, false)
}

// syncAppMenu shows the menu bar's File › New Regular Window (macOS,
// platform.MenuCommandShower) while the setting is on, like the ☰ menu's
// "New regular window". The menu bar is the application's: every window
// keeps it in step and the platform ignores repeats.
func (b *Browser) syncAppMenu() {
	if s, ok := b.win.(platform.MenuCommandShower); ok {
		s.ShowMenuCommand(platform.CommandNewRegularWindow, b.alwaysPrivate() && b.app.newWin != nil)
	}
}

// watchAppMenu runs syncAppMenu now and whenever the regular profile's
// setting changes (from any window); it returns the unsubscribe.
func (b *Browser) watchAppMenu() func() {
	b.syncAppMenu()
	if _, ok := b.win.(platform.MenuCommandShower); !ok || b.app == nil || b.app.prof == nil {
		return nil
	}
	return b.app.prof.Prefs().Subscribe(func(c profile.PrefsChange) {
		if c.Old.AlwaysPrivate != c.New.AlwaysPrivate {
			b.postUser(b.syncAppMenu)
		}
	})
}

// --- about:settings → Privacy and security → Private browsing ---

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "private-browsing", Title: "Private browsing", TitleMsg: i18n.M("settings.section.private_browsing", "Private browsing"), Group: engine.SettingsGroupPrivacy, Order: 220, // i18n:ignore (Title: English key)
		Keywords: "private browsing incognito always start private window mode",
		Render:   renderAlwaysPrivate, Action: alwaysPrivateAction})
}

var alwaysPrivateTmpl = htmltemplate.Must(htmltemplate.New("private-browsing").Funcs(i18n.Funcs()).Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="always">
<div class="opt" data-keywords="incognito private mode"><span class="lab">{{T "settings.private_browsing.always" "Always open private windows"}}<div class="desc">{{T "settings.private_browsing.desc" "{brand} starts in a private window, and new windows ({key}) and links from other apps open private too. History, cookies, open tabs and the download list are not kept; bookmarks, saved passwords and downloaded files are. Takes effect at the next new window or start. ☰ › New regular window still opens your regular profile." "brand" .Brand "key" .NewWin}}</div></span><input type="checkbox" name="alwaysprivate" aria-label="{{T "settings.private_browsing.always" "Always open private windows"}}"{{if .On}} checked{{end}}{{if .Disabled}} disabled{{end}}></div></form>
{{if .Note}}<p class="desc">{{.Note}}</p>{{end}}`))

// alwaysPrivatePrefs returns the prefs that hold the setting for the
// settings page of profile c.Profile: the regular profile's, also in a
// private window (nil in a -private run, which has none).
func alwaysPrivatePrefs(prof *profile.Profile, ps *profile.PrefStore) *profile.PrefStore {
	if prof != nil && prof.Private() {
		if reg := regularProfileOf(prof); reg != nil {
			return reg.Prefs()
		}
		return nil
	}
	return ps
}

func renderAlwaysPrivate(c *engine.SettingsContext) htmltemplate.HTML {
	ps := alwaysPrivatePrefs(c.Profile, c.Prefs)
	d := map[string]any{"C": c, "Brand": brand.Name, "NewWin": accelLabel(false, "N")}
	switch {
	case ps == nil:
		d["Disabled"] = true
		d["Note"] = i18n.T("settings.private_browsing.cli_private", "This window was started with -private: every window of this run is private and there is no regular profile to change.")
	default:
		d["On"] = ps.Get().AlwaysPrivate
		if c.Profile != nil && c.Profile.InMemory() && !c.Profile.Private() {
			d["Note"] = i18n.T("settings.private_browsing.in_memory", "This profile is in memory: the choice is forgotten when the browser closes.")
		}
	}
	var sb strings.Builder
	if err := alwaysPrivateTmpl.Execute(&sb, d); err != nil {
		return ""
	}
	return htmltemplate.HTML(sb.String())
}

func alwaysPrivateAction(c *engine.SettingsContext, f url.Values) string {
	if f.Get("op") != "always" {
		return ""
	}
	ps := alwaysPrivatePrefs(c.Profile, c.Prefs)
	if ps == nil {
		return i18n.T("settings.private_browsing.not_available", "Not available in a -private run.")
	}
	on := f.Get("alwaysprivate") == "on"
	if err := ps.Update(func(p *profile.Prefs) { p.AlwaysPrivate = on }); err != nil {
		return i18n.T("settings.private_browsing.save_failed", "Settings could not be saved: {err}", "err", err.Error())
	}
	if on {
		return i18n.T("settings.private_browsing.now_private", "New windows will be private, from the next window or start.")
	}
	return i18n.T("settings.private_browsing.now_regular", "New windows will be regular windows, from the next window or start.")
}

// newWindowItems are the ☰ menu's window rows: "New window" (Ctrl+N) and
// "New private window" (Ctrl+Shift+N); while "Always open private
// windows" is on, "New private window" and "New regular window" (Ctrl+N
// then opens a private window too).
func (b *Browser) newWindowItems() []popItem {
	if !b.canOpenWindows() {
		if b.canOpenPrivateTabs() {
			return []popItem{{kind: itemAction, id: "newprivate", label: i18n.T("phone_layout.new_private_tab", "New private tab"), hint: accelLabel(true, "N"), act: func() {
				b.closePopup()
				b.openNewPrivateTab()
			}}}
		}
		return nil
	}
	private := popItem{kind: itemAction, id: "newprivate", label: i18n.T("alwaysprivate.new_private", "New private window"), hint: accelLabel(true, "N"), act: func() {
		b.closePopup()
		b.openPrivateWindow() // windows.go: the run's in-memory profile
	}}
	if b.alwaysPrivate() {
		return []popItem{private, {kind: itemAction, id: "newregular", label: i18n.T("alwaysprivate.new_regular", "New regular window"), act: func() {
			b.closePopup()
			b.openRegularWindow()
		}}}
	}
	return []popItem{{kind: itemAction, id: "newwindow", label: i18n.T("alwaysprivate.new_window", "New window"), hint: accelLabel(false, "N"), act: func() {
		b.closePopup()
		b.openWindow(nil, nil)
	}}, private}
}

// lendDownloads lends about:settings of a private window the download
// manager of the regular profile reg (engine.Config.RegularDownloads:
// Clear browsing data acts on the regular profile): the manager of its
// open regular windows, or, when none is open, a temporary manager over
// the regular profile's stored download list, closed by release.
func lendDownloads(reg *profile.Profile) (m *download.Manager, release func()) {
	if reg == nil {
		return nil, nil
	}
	dlReg.mu.Lock()
	s := dlReg.byProf[reg]
	dlReg.mu.Unlock()
	if s != nil && s.m != nil {
		return s.m, func() {}
	}
	tm := newDownloadManager(download.Config{Store: reg.DownloadHistory(), Private: reg.InMemory()})
	return tm, tm.Close
}
