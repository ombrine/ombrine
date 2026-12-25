package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"browser/download"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
	"browser/spell"
)

// Spell checking (package spell) and the page context menu.
//
// One spell.Manager per profile is shared by the profile's windows: it
// loads the dictionaries of the configured languages (the profile's
// Dictionaries directory, system Hunspell directories, or a download
// from the pinned LibreOffice catalog, verified by SHA-256) and keeps the
// personal dictionary. Settings are the "spellcheck" section of the
// profile's prefs ({"enabled":bool,"languages":[...]}); without one,
// checking is on for the OS languages (netload.SystemLanguages). A
// private profile keeps downloads in memory and reads the regular
// profile's dictionaries.
//
// Downloads wait for the first text field (spell.ManagerConfig
// FetchOnDemand): nothing is fetched when a tab opens; when someone first
// focuses a checked field (the engine's SpellFieldFocused, spellField)
// and the profile's first-run network gate is open (firstrun.go), the
// missing dictionaries are downloaded and a dismissable bar names the
// server (spellDownloadNote, a note kind of the site bar,
// gpuinfobar.go).
//
// Right clicks the page does not cancel open the context menu
// (engine.Config.OnContextMenu), with Chromium's entries: spelling
// suggestions, Add to dictionary and the edit commands for fields; link
// commands (new tab / window / private window, Save link as, Copy link
// address); image commands (new tab, Save image as, Copy image, Copy
// image address); Copy / Search for / Print for a selection; and
// Back/Forward/Reload, Save as, Print and View page source for the page
// (ctxmenu.go has the helpers).

// spellPrefsKey is the prefs section of the spell checker.
const spellPrefsKey = "spellcheck"

type spellPrefs struct {
	Enabled   *bool    `json:"enabled,omitempty"`
	Languages []string `json:"languages,omitempty"`
}

type spellShared struct {
	m      *spell.Manager
	refs   int
	cancel func() // prefs subscription
}

var spellReg struct {
	mu   sync.Mutex
	prof map[*profile.Profile]*spellShared
}

// newSpellManager creates the manager of a profile (tests replace it).
// A window injected by tests gets one without downloads or system
// dictionaries (no network, no dependence on the machine).
var newSpellManager = func(prof *profile.Profile, injected bool) *spell.Manager {
	if injected {
		return spell.NewManager(spell.ManagerConfig{})
	}
	cfg := spell.ManagerConfig{Fetch: spellFetcher(prof), FetchOnDemand: true, ExtraDirs: systemDictDirs()}
	if prof != nil && prof.Dir() != "" {
		cfg.Dir = prof.Dir()
	} else if d, err := profile.DefaultDir(); err == nil {
		// verified copies only: a profile directory is never a trusted
		// system dictionary directory (PS-6 of security review 3)
		cfg.ProfileDirs = []string{filepath.Join(d, "Dictionaries")}
	}
	cfg.Logf = func(f string, a ...any) { fmt.Fprintf(os.Stderr, "spell: "+f+"\n", a...) }
	return spell.NewManager(cfg)
}

// spellOSLanguages returns the OS languages (tests replace it).
var spellOSLanguages = netload.SystemLanguages

func systemDictDirs() []string {
	switch runtime.GOOS {
	case "windows", "android", "ios":
		return nil
	case "darwin":
		ds := []string{"/Library/Spelling"}
		if h, err := os.UserHomeDir(); err == nil {
			ds = append([]string{filepath.Join(h, "Library", "Spelling")}, ds...)
		}
		return ds
	}
	return []string{"/usr/share/hunspell", "/usr/share/myspell", "/usr/share/myspell/dicts"}
}

// ownLoader is a loader for one of the browser's own downloads for prof:
// its HSTS store and network state (secure DNS resolver, added roots),
// nothing else (no cookies, cache or content blocking).
func ownLoader(prof *profile.Profile, maxBytes int64) *netload.Loader {
	l := &netload.Loader{MaxBodySize: maxBytes}
	if prof != nil {
		l.HSTS = prof.HSTS()
		l.Net = prof.NetworkState()
	}
	return l
}

// spellFetcher downloads catalog files over HTTPS only, without cookies
// or referrer.
func spellFetcher(prof *profile.Profile) spell.Fetcher {
	return func(ctx context.Context, raw string, maxBytes int64) ([]byte, error) {
		u, err := url.Parse(raw)
		if err != nil {
			return nil, err
		}
		if u.Scheme != "https" {
			return nil, errors.New("dictionaries are only downloaded over https")
		}
		l := ownLoader(prof, maxBytes)
		ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
		defer cancel()
		resp, err := l.Fetch(ctx, netload.Request{URL: u, Credentials: netload.CredentialsOmit,
			Cache: netload.CacheNoStore, MaxBodySize: maxBytes, NoReferrer: true})
		if err != nil {
			return nil, err
		}
		if resp.Status != 200 {
			return nil, fmt.Errorf("HTTP %d", resp.Status)
		}
		if resp.URL != nil && resp.URL.Scheme != "https" {
			return nil, errors.New("dictionary download redirected away from https")
		}
		return resp.Body, nil
	}
}

// readSpellPrefs returns the effective settings of ps.
func readSpellPrefs(ps *profile.PrefStore) (bool, []string) {
	var sp spellPrefs
	if ps != nil {
		if raw := ps.Extra(spellPrefsKey); len(raw) > 0 {
			_ = json.Unmarshal(raw, &sp)
		}
	}
	on := sp.Enabled == nil || *sp.Enabled
	langs := cleanLangs(sp.Languages)
	if sp.Languages == nil {
		langs = spell.DefaultLanguages(spellOSLanguages())
	}
	return on, langs
}

func cleanLangs(in []string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, l := range in {
		l = strings.TrimSpace(l)
		if l == "" || len(l) > 35 || seen[l] || len(out) >= 8 {
			continue
		}
		seen[l] = true
		out = append(out, l)
	}
	return out
}

func writeSpellPrefs(ps *profile.PrefStore, on bool, langs []string) error {
	if ps == nil {
		return errors.New("no profile")
	}
	sp := spellPrefs{Enabled: &on, Languages: cleanLangs(langs)}
	b, err := json.Marshal(sp)
	if err != nil {
		return err
	}
	return ps.SetExtra(spellPrefsKey, b)
}

// acquireSpell returns the profile's manager, creating it on first use.
func acquireSpell(prof *profile.Profile, injected bool) *spell.Manager {
	spellReg.mu.Lock()
	defer spellReg.mu.Unlock()
	if spellReg.prof == nil {
		spellReg.prof = map[*profile.Profile]*spellShared{}
	}
	if s := spellReg.prof[prof]; s != nil {
		s.refs++
		return s.m
	}
	m := newSpellManager(prof, injected)
	if m == nil {
		return nil
	}
	s := &spellShared{m: m, refs: 1}
	var ps *profile.PrefStore
	if prof != nil {
		ps = prof.Prefs()
	}
	m.Configure(readSpellPrefs(ps))
	if ps != nil {
		s.cancel = ps.Subscribe(func(c profile.PrefsChange) {
			if c.Extra == spellPrefsKey {
				go m.Configure(readSpellPrefs(ps)) // not on the store's goroutine
			}
		})
	}
	spellReg.prof[prof] = s
	return m
}

func releaseSpell(prof *profile.Profile) {
	spellReg.mu.Lock()
	defer spellReg.mu.Unlock()
	s := spellReg.prof[prof]
	if s == nil {
		return
	}
	if s.refs--; s.refs > 0 {
		return
	}
	if s.cancel != nil {
		s.cancel()
	}
	s.m.Close()
	delete(spellReg.prof, prof)
}

func lookupSpell(prof *profile.Profile) *spell.Manager {
	spellReg.mu.Lock()
	defer spellReg.mu.Unlock()
	if s := spellReg.prof[prof]; s != nil {
		return s.m
	}
	return nil
}

type spellUIState struct {
	m      *spell.Manager
	unsub  func()
	inited bool
}

// spellManager returns the window's spell manager (nil without a profile
// in test windows that did not install one).
func (b *Browser) spellManager() *spell.Manager {
	if !b.spell.inited {
		b.spell.inited = true
		if b.cfg.app != nil {
			return nil
		}
		m := acquireSpell(b.prof, b.cfg.Window != nil)
		if m == nil {
			return nil
		}
		b.spell.m = m
		b.spell.unsub = m.Subscribe(func() {
			b.post(func() {
				for _, t := range b.tabs {
					if t.page != nil {
						t.page.RecheckSpelling()
					}
				}
			})
		})
	}
	return b.spell.m
}

// stopSpell releases the window's manager.
func (b *Browser) stopSpell() {
	if b.spell.m == nil {
		return
	}
	if b.spell.unsub != nil {
		b.spell.unsub()
	}
	b.spell.m = nil
	releaseSpell(b.prof)
}

// privateTabSpell returns the in-memory spell manager for in-window
// private tabs, isolated from the regular profile's ignored/personal words
// and on-disk dictionary directory.
func (b *Browser) privateTabSpell() *spell.Manager {
	if b.privTabs.spell != nil {
		return b.privTabs.spell
	}
	if b.cfg.app != nil {
		return nil
	}
	p, _, ok := b.privateTabProfile()
	if !ok {
		return nil
	}
	m := acquireSpell(p, b.cfg.Window != nil)
	if m == nil {
		return nil
	}
	b.privTabs.spell = m
	b.privTabs.spellUnsub = m.Subscribe(func() {
		b.post(func() {
			for _, t := range b.tabs {
				if t.priv && t.page != nil {
					t.page.RecheckSpelling()
				}
			}
		})
	})
	return m
}

// tabSpellManager returns the spell manager for tab t.
func (b *Browser) tabSpellManager(t *tab) *spell.Manager {
	if t != nil && t.priv {
		return b.privateTabSpell()
	}
	return b.spellManager()
}

// spellConfigure gives a tab's page the spell checker and the context
// menu.
func (b *Browser) spellConfigure(t *tab, cfg *engine.Config) {
	if m := b.tabSpellManager(t); m != nil {
		cfg.Spell = spellField{Manager: m, t: t}
	}
	cfg.OnContextMenu = func(m engine.ContextMenu) {
		t.post(func(b *Browser) {
			if b.cur() == t && t.dialog == nil && t.print == nil {
				b.openPageMenu(t, m)
			}
		})
	}
}

// spellField is a tab's page view of the window's spell manager: it
// passes the engine's "a checked field got focus" on.
type spellField struct {
	*spell.Manager
	t *tab
}

// SpellFieldFocused implements engine.SpellFieldNoter (on the page's
// event loop: it only posts).
func (s spellField) SpellFieldFocused() {
	m := s.Manager
	s.t.post(func(b *Browser) { b.spellFieldFocused(s.t, m) })
}

// spellFieldFocused lets the manager download the dictionaries it lacks
// once the network gate is open, and names the server in a bar.
func (b *Browser) spellFieldFocused(t *tab, m *spell.Manager) {
	if m == nil || !b.hasTab(t) || !m.Enabled() || engine.FirstRunHeldNow() {
		return
	}
	go func() {
		if w := m.AllowDownloads(); len(w) > 0 {
			t.post(func(b *Browser) { b.spellDownloadNote(t, w) })
		}
	}()
}

// spellDownloadNote shows the bar about the dictionaries now downloading.
func (b *Browser) spellDownloadNote(t *tab, w []spell.LangStatus) {
	if !b.hasTab(t) || len(w) == 0 {
		return
	}
	b.siteBarAdd(t, gpuBarReq{kind: barSpellDL, site: barNoteKey(t.url), msg: spellNoteMessages(w)})
}

// spellNoteMessages are the forms of the download note, longest first.
func spellNoteMessages(w []spell.LangStatus) []string {
	var names []string
	server := ""
	for _, st := range w {
		n := st.Name
		if n == "" {
			n = st.Lang
		}
		names = append(names, n)
		if e := spell.CatalogFor(st.Lang); e != nil && server == "" {
			if u, err := url.Parse(e.Aff.URL()); err == nil {
				server = u.Hostname()
			}
		}
	}
	if server == "" {
		server = "raw.githubusercontent.com"
	}
	lang := strings.Join(names, ", ")
	return []string{
		i18n.T("spellcheck.dl_note", "Downloading a spelling dictionary for {lang} from {server} (LibreOffice dictionaries)", "lang", lang, "server", server),
		i18n.T("spellcheck.dl_note_short", "Downloading a spelling dictionary from {server}", "server", server),
	}
}

// openPageMenu shows the context menu m at the pointer.
func (b *Browser) openPageMenu(t *tab, m engine.ContextMenu) {
	x, y := float64(b.mouseX)/b.scale, float64(b.mouseY)/b.scale
	es := b.pageMenuEntries(t, m)
	b.openMenu(es, geom.RectXYWH(x, y-2, 0, 0), false, false)
}

func shortLabel(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…"
	}
	return s
}

func (b *Browser) pageMenuEntries(t *tab, m engine.ContextMenu) []menuEntry {
	var es []menuEntry
	sep := func() {
		if len(es) > 0 && !es[len(es)-1].sep {
			es = append(es, menuEntry{sep: true})
		}
	}
	cmd := func(c, arg string) func() { return func() { t.page.ContextCommand(m.ID, c, arg) } }
	sm := b.tabSpellManager(t)
	if m.Misspelled != "" {
		if len(m.Suggestions) == 0 {
			es = append(es, menuEntry{label: i18n.T("spellcheck.no_suggestions", "No spelling suggestions"), disabled: true})
		}
		for _, s := range m.Suggestions {
			es = append(es, menuEntry{label: shortLabel(s, 60), bold: true, act: cmd(engine.CmdReplace, s)})
		}
		if sm != nil {
			w := m.Misspelled
			sep()
			es = append(es,
				menuEntry{label: i18n.T("spellcheck.add_to_dictionary", "Add to dictionary"), disabled: b.isTabPrivate(t) || !spell.ValidUserWord(w), act: func() { sm.AddWord(w) }},
				menuEntry{label: i18n.T("spellcheck.ignore", "Ignore"), act: func() { sm.IgnoreWord(w) }},
			)
		}
		sep()
	}
	if m.LinkURL != "" {
		link := m.LinkURL
		es = append(es,
			menuEntry{label: i18n.T("spellcheck.open_link_new_tab", "Open link in new tab"), disabled: len(b.tabs) >= maxTabs, act: func() {
				cur := b.active
				b.openTabFromTab(t, engine.NewTabRequest{URL: link, Initiator: m.FrameURL}) // jstier.go, containers.go
				if cur >= 0 && cur < len(b.tabs) {
					b.switchTab(cur) // background tab, as in Chromium
				}
			}},
		)
		if b.windowsPossible() { // phone_layout.go: not on single-window platforms
			es = append(es, menuEntry{label: i18n.T("spellcheck.open_link_new_window", "Open link in new window"), disabled: !b.canOpenWindows(), act: func() {
				b.openLinkInNewWindow(engine.NewTabRequest{URL: link, Initiator: m.FrameURL})
			}})
		}
		es = append(es, b.linkContainerEntry(t, link, m.FrameURL)...) // containers.go
		if b.canOpenPrivateLink(link) {
			es = append(es, menuEntry{label: i18n.T("spellcheck.open_link_private_window", "Open link in private window"), act: func() { b.openLinkInPrivateWindow(link) }})
		} else if b.canOpenPrivateTabs() && !b.isTabPrivate(t) && webURL(link) != "" {
			es = append(es, menuEntry{label: i18n.T("spellcheck.open_link_private_tab", "Open link in private tab"), act: func() { b.openLinkInPrivateTab(link) }})
		}
		sep()
		es = append(es,
			menuEntry{label: i18n.T("spellcheck.save_link_as", "Save link as…"), disabled: b.dl.m == nil || !downloadableURL(link), act: func() { b.saveURL(link, m) }},
			menuEntry{label: i18n.T("spellcheck.copy_link_address", "Copy link address"), disabled: b.clip == nil, act: func() { _ = b.clip.WriteClipboard(link) }},
		)
		sep()
	}
	if m.ImageURL != "" {
		img := m.ImageURL
		es = append(es,
			menuEntry{label: i18n.T("spellcheck.open_image_new_tab", "Open image in new tab"), disabled: len(b.tabs) >= maxTabs, act: func() {
				cur := b.active
				b.openTabFromTab(t, engine.NewTabRequest{URL: img, Initiator: m.FrameURL}) // jstier.go, containers.go
				if cur >= 0 && cur < len(b.tabs) {
					b.switchTab(cur)
				}
			}},
			menuEntry{label: i18n.T("spellcheck.save_image_as", "Save image as…"), disabled: b.dl.m == nil || !downloadableURL(img), act: func() { b.saveURL(img, m) }},
		)
		if ic := b.imageClipboard(); ic != nil {
			id, page := m.ID, t.page
			es = append(es, menuEntry{label: i18n.T("spellcheck.copy_image", "Copy image"), disabled: !m.ImageLoaded, act: func() { copyImageToClipboard(page, id, ic) }})
		}
		es = append(es, menuEntry{label: i18n.T("spellcheck.copy_image_address", "Copy image address"), disabled: b.clip == nil, act: func() { _ = b.clip.WriteClipboard(img) }})
		sep()
	}
	es = b.mediaMenuEntries(t, m, es) // mediamenu.go
	switch {
	case m.Editable:
		es = append(es,
			menuEntry{label: i18n.T("common.undo", "Undo"), hint: accelLabel(false, "Z"), disabled: !m.CanUndo, act: cmd(engine.CmdUndo, "")},
			menuEntry{label: i18n.T("common.redo", "Redo"), hint: redoLabel(), disabled: !m.CanRedo, act: cmd(engine.CmdRedo, "")},
			menuEntry{sep: true},
			menuEntry{label: i18n.T("common.cut", "Cut"), hint: accelLabel(false, "X"), disabled: !m.CanCut, act: cmd(engine.CmdCut, "")},
			menuEntry{label: i18n.T("common.copy", "Copy"), hint: accelLabel(false, "C"), disabled: !m.CanCopy, act: cmd(engine.CmdCopy, "")},
			menuEntry{label: i18n.T("common.paste", "Paste"), hint: accelLabel(false, "V"), disabled: !m.CanPaste, act: cmd(engine.CmdPaste, "")},
			menuEntry{label: i18n.T("common.delete", "Delete"), disabled: !m.CanDelete, act: cmd(engine.CmdDelete, "")},
			menuEntry{sep: true},
			menuEntry{label: i18n.T("common.select_all", "Select all"), hint: accelLabel(false, "A"), disabled: !m.CanSelectAll, act: cmd(engine.CmdSelectAll, "")},
		)
		if sm != nil {
			sep()
			es = append(es, menuEntry{label: i18n.T("spellcheck.spell_check", "Spell check"), sub: func() []menuEntry { return b.spellSubmenu(sm) }})
		}
	case m.Selection != "":
		// Chromium: Copy, Search <engine> for "…", Print…
		q := strings.Join(strings.Fields(m.Selection), " ")
		es = append(es, menuEntry{label: i18n.T("common.copy", "Copy"), hint: accelLabel(false, "C"), act: cmd(engine.CmdCopy, "")})
		if q != "" {
			es = append(es, menuEntry{label: b.searchSelectionLabel(q), disabled: len(b.tabs) >= maxTabs, act: func() {
				b.openSearchTab(q)
			}})
		}
		es = append(es, menuEntry{label: i18n.T("spellcheck.print", "Print…"), hint: accelLabel(false, "P"), act: func() { b.openPrint(t, false) }})
	case m.LinkURL == "" && m.ImageURL == "" && m.Media == nil:
		es = append(es,
			menuEntry{label: i18n.T("spellcheck.back", "Back"), hint: altLabel("←"), disabled: !t.back, act: func() { b.userAction(t).Back() }},
			menuEntry{label: i18n.T("spellcheck.forward", "Forward"), hint: altLabel("→"), disabled: !t.fwd, act: func() { b.userAction(t).Forward() }},
			menuEntry{label: i18n.T("spellcheck.reload", "Reload"), hint: accelLabel(false, "R"), act: func() { b.reloadTab(t) }},
			menuEntry{sep: true},
			menuEntry{label: i18n.T("spellcheck.save_as", "Save as…"), hint: accelLabel(false, "S"), disabled: !b.canSavePage(t), act: func() { b.savePage(t) }},
			menuEntry{label: i18n.T("spellcheck.print", "Print…"), hint: accelLabel(false, "P"), act: func() { b.openPrint(t, false) }},
			menuEntry{label: i18n.T("spellcheck.save_as_pdf", "Save as PDF…"), act: func() { b.saveAsPDF(t) }}, // savepage.go
			menuEntry{sep: true},
			menuEntry{label: i18n.T("spellcheck.view_page_source", "View page source"), hint: accelLabel(false, "U"), disabled: !canViewSource(t.url), act: func() { b.viewSource(t) }},
		)
	}
	es = b.epickMenuEntry(t, m, es)  // picker.go
	es = b.assistMenuEntry(t, m, es) // assistant_actions.go
	es = b.xlMenuEntry(t, m, es)     // translate_pop.go: Translate selection
	// inspect.go: "Inspect", last as in Chromium
	es = b.inspectMenuEntry(t, m, es)
	for len(es) > 0 && es[len(es)-1].sep {
		es = es[:len(es)-1]
	}
	return es
}

func altLabel(k string) string {
	if runtime.GOOS == "darwin" {
		return "⌘" + map[string]string{"←": "[", "→": "]"}[k]
	}
	return "Alt+" + k
}

// spellSubmenu: on/off and the languages.
func (b *Browser) spellSubmenu(sm *spell.Manager) []menuEntry {
	on := sm.Enabled()
	check := func(v bool, s string) string {
		if v {
			return "✓  " + s
		}
		return "     " + s
	}
	ps := b.mainPrefs() // jsbutton.go: the regular profile's, private windows follow
	es := []menuEntry{{label: check(on, i18n.T("spellcheck.check_text_fields", "Check spelling of text fields")), disabled: ps == nil, act: func() {
		_, langs := readSpellPrefs(ps)
		_ = writeSpellPrefs(ps, !on, langs)
	}}}
	if st := sm.Status(); len(st) > 0 {
		es = append(es, menuEntry{sep: true})
		for _, s := range st {
			name := s.Name
			if name != "" && s.ID != "" {
				name = spellLangLabel(s.ID, name) // langnames.go
			}
			if name == "" {
				name = s.Lang
			}
			if s.State != spell.LangReady {
				name = i18n.T("spellcheck.lang_state", "{name} ({state})", "name", name, "state", spellStateLabel(s.State))
			}
			es = append(es, menuEntry{label: name, disabled: true})
		}
	}
	es = append(es, menuEntry{sep: true}, menuEntry{label: i18n.T("spellcheck.language_settings", "Language settings"), act: func() { b.openSettings("about:settings#spellcheck") }})
	return es
}

// spellStateLabel is a dictionary state as shown in the menu and settings.
func spellStateLabel(st spell.LangState) string {
	switch st {
	case spell.LangMissing:
		return i18n.T("spellcheck.state_unavailable", "unavailable")
	case spell.LangDownloading:
		return i18n.T("spellcheck.state_downloading", "downloading")
	case spell.LangLoading:
		return i18n.T("spellcheck.state_loading", "loading")
	case spell.LangReady:
		return i18n.T("spellcheck.state_ready", "ready")
	case spell.LangWaiting:
		return i18n.T("spellcheck.state_waiting", "downloaded when you first type in a text field")
	}
	return i18n.T("spellcheck.state_failed", "failed")
}

// spellSourceLabel is where a ready dictionary came from (LangStatus.Source).
func spellSourceLabel(src string) string {
	switch src {
	case "profile":
		return i18n.T("spellcheck.source_profile", "profile")
	case "system":
		return i18n.T("spellcheck.source_system", "system")
	case "download":
		return i18n.T("spellcheck.source_download", "downloaded")
	case "memory":
		return i18n.T("spellcheck.source_memory", "in memory")
	}
	return src
}

func downloadableURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https" || u.Scheme == "data")
}

// saveURL downloads a link or image of the page m was opened on (a
// browser-initiated download: "Save link as…", "Save image as…").
func (b *Browser) saveURL(raw string, m engine.ContextMenu) {
	dm := b.tabDownloads(b.cur())
	u, err := url.Parse(raw)
	if err != nil || dm == nil {
		return
	}
	req := download.Request{URL: u, UserInitiated: true, SaveAs: true, Loader: b.tabLoader(b.cur())} // a container or private tab's cookies
	if fu, err := url.Parse(m.FrameURL); err == nil && (fu.Scheme == "http" || fu.Scheme == "https") {
		req.Initiator = fu
		req.Frame = m.FrameURL != m.PageURL
	}
	if pu, err := url.Parse(m.PageURL); err == nil && (pu.Scheme == "http" || pu.Scheme == "https") {
		req.TopLevel = pu
	}
	_ = dm.Start(req)
}

// ---------------------------------------------------------------------------
// about:settings section

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "spellcheck", Title: "Spell check", TitleMsg: i18n.M("settings.section.spellcheck", "Spell check"), Group: "Languages", Order: 450, // i18n:ignore (English Title: TitleMsg is shown)
		Render: renderSpellSettings, Action: spellSettingsAction})
}

var spellSettingsTmpl = htmltemplate.Must(htmltemplate.New("spell").Funcs(i18n.Funcs()).Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="toggle">
<div class="opt"><span class="lab">{{T "settings.spellcheck.check_label" "Check spelling when you type text on web pages"}}<div class="desc">{{T "settings.spellcheck.check_desc" "Misspelled words in text fields are underlined in red; right-click one for suggestions. Dictionaries are downloaded once from the LibreOffice dictionaries project and verified; your text never leaves this computer."}}</div></span><input type="checkbox" name="on"{{if .On}} checked{{end}} aria-label="{{T "settings.spellcheck.check_label" "Check spelling when you type text on web pages"}}"></div>
</form>
<table class="sites stack" style="margin-top:8px"><tr><th>{{T "settings.spellcheck.col_language" "Language"}}</th><th>{{T "settings.spellcheck.col_dictionary" "Dictionary"}}</th><th>{{T "settings.spellcheck.col_licence" "Licence"}}</th><th>{{T "settings.spellcheck.col_status" "Status"}}</th><th></th></tr>
{{range .Langs}}<tr><td>{{.Name}} <span class="desc">({{.Lang}})</span></td><td>{{.ID}}</td><td>{{.License}}</td><td>{{.Status}}</td>
<td><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="op" value="remove-lang"><input type="hidden" name="lang" value="{{.Lang}}"><input type="submit" value="{{T "common.remove" "Remove"}}"></form></td></tr>
{{else}}<tr><td colspan="5" class="note">{{T "settings.spellcheck.no_language" "No language selected."}}</td></tr>{{end}}</table>
<form action="about:settings" method="get" style="margin-top:8px">{{.C.Hidden}}<input type="hidden" name="op" value="add-lang">
<div class="opt"><span class="lab">{{T "settings.spellcheck.add_language" "Add a language"}}</span><select name="lang" aria-label="{{T "settings.spellcheck.add_language" "Add a language"}}">{{range .Avail}}<option value="{{.V}}">{{.L}}</option>{{end}}</select><input type="submit" value="{{T "common.add" "Add"}}"></div></form>
<h4>{{T "settings.spellcheck.personal_dictionary" "Personal dictionary"}}</h4>
{{if .Words}}<table class="sites">{{range .Words}}<tr><td style="word-break:break-all">{{.}}</td><td style="width:1%"><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="op" value="remove-word"><input type="hidden" name="word" value="{{.}}"><input type="submit" value="{{T "common.remove" "Remove"}}"></form></td></tr>{{end}}</table>
{{else}}<p class="note">{{T "settings.spellcheck.no_words" "No words added. Use “Add to dictionary” in the menu of a misspelled word, or add one here."}}</p>{{end}}
<form action="about:settings" method="get" style="margin-top:8px">{{.C.Hidden}}<input type="hidden" name="op" value="add-word">
<div class="opt"><span class="lab">{{T "settings.spellcheck.add_word" "Add a word"}}<input type="text" aria-label="{{T "settings.spellcheck.add_word" "Add a word"}}" class="wide" name="word" maxlength="99"></span><input type="submit" value="{{T "common.add" "Add"}}"></div></form>
{{if .Private}}<p class="desc">{{T "settings.spellcheck.private_note" "Private window: dictionaries downloaded here are kept in memory; your regular profile’s dictionaries are used when present. Words added here are forgotten when the window closes."}}</p>{{end}}`))

type spellLangView struct {
	Lang, Name, ID, License, Status string
}

type spellOpt struct{ V, L string }

func renderSpellSettings(c *engine.SettingsContext) htmltemplate.HTML {
	m := lookupSpell(c.Profile)
	if m == nil {
		return htmltemplate.HTML(`<p class="placeholder">` + htmltemplate.HTMLEscapeString(i18n.T("settings.spellcheck.unavailable", "Spell checking is not available in this window.")) + `</p>`)
	}
	on, langs := readSpellPrefs(c.Prefs)
	st := map[string]spell.LangStatus{}
	for _, s := range m.Status() {
		st[s.Lang] = s
	}
	var lv []spellLangView
	have := map[string]bool{}
	for _, l := range langs {
		v := spellLangView{Lang: l, Name: l, Status: i18n.T("common.off", "Off")}
		if e := spell.CatalogFor(l); e != nil {
			v.Name, v.ID, v.License = spellLangLabel(e.ID, e.Name), e.ID, e.License
			have[e.ID] = true
		}
		if s, ok := st[l]; ok && on {
			v.Status = spellStateLabel(s.State)
			if s.State == spell.LangReady && s.Source != "" {
				v.Status = i18n.T("settings.spellcheck.ready_source", "Ready ({source})", "source", spellSourceLabel(s.Source))
			}
			if s.Err != "" && s.State != spell.LangReady {
				v.Status += ": " + s.Err
			}
			if v.ID == "" {
				v.ID = s.ID
			}
		}
		lv = append(lv, v)
	}
	var avail []spellOpt
	for _, e := range spell.Available() {
		if !have[e.ID] {
			avail = append(avail, spellOpt{V: e.Lang(), L: spellLangLabel(e.ID, e.Name) + " (" + e.Lang() + ")"})
		}
	}
	data := map[string]any{"C": c, "On": on, "Langs": lv, "Avail": avail, "Words": m.Words(),
		"Private": c.Profile == nil || c.Profile.InMemory()}
	var buf bytes.Buffer
	if err := spellSettingsTmpl.Execute(&buf, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

func spellSettingsAction(c *engine.SettingsContext, f url.Values) string {
	m := lookupSpell(c.Profile)
	if m == nil {
		return i18n.T("settings.spellcheck.unavailable", "Spell checking is not available in this window.")
	}
	on, langs := readSpellPrefs(c.Prefs)
	saved := func(err error) string {
		if err != nil {
			return i18n.T("settings.spellcheck.save_failed", "Could not save: {error}", "error", err.Error())
		}
		return i18n.T("common.saved", "Saved.")
	}
	switch f.Get("op") {
	case "toggle":
		return saved(writeSpellPrefs(c.Prefs, f.Get("on") == "on", langs))
	case "add-lang":
		l := f.Get("lang")
		if spell.CatalogFor(l) == nil {
			return i18n.T("settings.spellcheck.unknown_language", "Unknown language.")
		}
		for _, x := range langs {
			if x == l {
				return ""
			}
		}
		if len(langs) >= 8 {
			return i18n.T("settings.spellcheck.too_many", "At most {n} languages can be checked.", "n", 8)
		}
		return saved(writeSpellPrefs(c.Prefs, on, append(langs, l)))
	case "remove-lang":
		l := f.Get("lang")
		out := []string{}
		for _, x := range langs {
			if x != l {
				out = append(out, x)
			}
		}
		return saved(writeSpellPrefs(c.Prefs, on, out))
	case "add-word":
		w := strings.TrimSpace(f.Get("word"))
		if !spell.ValidUserWord(w) {
			return i18n.T("settings.spellcheck.bad_word", "Not a valid word (one word, at most 99 bytes, no spaces).")
		}
		m.AddWord(w)
		return i18n.T("settings.spellcheck.word_added", "Added “{word}” to the personal dictionary.", "word", w)
	case "remove-word":
		if m.RemoveWord(f.Get("word")) {
			return i18n.T("settings.spellcheck.removed", "Removed.")
		}
	}
	return ""
}
