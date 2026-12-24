package ui

import (
	"context"
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/internal/gctune"
	"browser/internal/i18n"
	"browser/profile"
)

// Memory Saver: background tabs not used for Prefs.MemorySaverMinutes
// (or, under memory pressure, the least recently used one per check) are
// discarded: their engine page (DOM, layout, scripts, images, frame) is
// closed and replaced by an empty placeholder page, and the tab keeps its
// title, favicon, URL, zoom, scroll position and changed checkbox, radio
// and select states. Activating the tab loads the URL again and restores
// that state once the document has loaded (silently: no notice each
// time a discarded tab comes back). The page's back/forward cache goes
// with it (the engine evicts a closed page's cached documents), so Back
// in a reloaded tab fetches the previous page again.
//
// Never discarded: the active tab, tabs that play or recently played
// audio, tabs with text typed into a form field (any dirty, non-empty
// text control: it could be lost), tabs showing a form (POST) result,
// tabs showing a dialog, unresponsive or internal (about:) pages, and
// pinned tabs when Prefs.MemorySaverKeepPinned.

// discardState is what a discarded tab remembers of its page.
type discardState struct {
	url, title       string
	at               time.Time
	scrollX, scrollY float64
	controls         []savedControl
	// restored: a tab of a restored session (or reopened window) that
	// has not loaded yet (sessionrestore.go); shown like a loaded tab
	restored bool
}

// savedControl is a changed form control, identified by its index among
// the document's form controls, tag, type and name.
type savedControl struct {
	idx       int
	tag, typ  string
	name      string
	checked   bool
	selected  []int // <select>: indices of the selected options
	isChecked bool  // checkbox/radio (else select)
}

const (
	maxSavedControls = 500
	maxStateNodes    = 200000 // DOM nodes walked to save or restore state
	audibleProtect   = time.Minute
)

// discardCheckEvery is how often the memory saver looks at the tabs
// (tabStrip.checkEvery and discardAfter override it and the pref in tests).
var (
	discardCheckEvery = 15 * time.Second
	memPressure       = processMemoryPressure
)

type memSaverPrefs struct {
	on         bool
	after      time.Duration
	keepPinned bool
}

func (b *Browser) memSaverPrefs() memSaverPrefs {
	p := profile.DefaultPrefs()
	if b.prof != nil {
		p = b.prof.Prefs().Get()
	}
	ms := memSaverPrefs{on: p.MemorySaver, after: time.Duration(p.MemorySaverMinutes) * time.Minute, keepPinned: p.MemorySaverKeepPinned}
	if b.tx.discardAfter > 0 {
		ms.after = b.tx.discardAfter
	}
	return ms
}

// processMemoryPressure reports whether the live Go heap is above 3/4 of
// the soft memory limit (as the engine's back/forward cache does; no
// pressure without a limit).
func processMemoryPressure() bool { return gctune.HeapOver(0.75) }

// discardable reports whether t may be discarded now.
func (b *Browser) discardable(t *tab, ms memSaverPrefs) bool {
	if t == b.cur() || t.x.disc != nil || t.dialog != nil || t.hung {
		return false
	}
	if t.x.audible || time.Since(t.x.audibleAt) < audibleProtect {
		return false
	}
	if t.x.pinned && ms.keepPinned {
		return false
	}
	u, err := url.Parse(t.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file") {
		return false
	}
	if i := t.x.sessIdx; i >= 0 && i < len(t.x.sess) && t.x.sess[i].Post {
		return false // a form result: reloading it would need the form sent again
	}
	return true
}

// tickMemorySaver discards idle background tabs (UI ticker).
func (b *Browser) tickMemorySaver() {
	now := time.Now()
	every := discardCheckEvery
	if b.tx.checkEvery > 0 {
		every = b.tx.checkEvery
	}
	if now.Sub(b.tx.lastCheck) < every {
		return
	}
	b.tx.lastCheck = now
	ms := b.memSaverPrefs()
	if !ms.on {
		return
	}
	pressure := memPressure()
	var cands []*tab
	for _, t := range b.tabs {
		if t.x.checking || !b.discardable(t, ms) {
			continue
		}
		if pressure || now.Sub(t.x.lastActive) >= ms.after {
			cands = append(cands, t)
		}
	}
	if pressure {
		sort.SliceStable(cands, func(i, j int) bool { return cands[i].x.lastActive.Before(cands[j].x.lastActive) })
		var idle []*tab
		for _, t := range cands {
			if now.Sub(t.x.lastActive) >= ms.after {
				idle = append(idle, t)
			}
		}
		if len(idle) == 0 && len(cands) > 0 {
			idle = cands[:1] // the least recently used one
		}
		cands = idle
	}
	for _, t := range cands {
		b.tryDiscard(t)
	}
}

// tryDiscard checks t's page for unsaved form input and saves its state
// on a goroutine, then discards it on the UI goroutine if it still
// qualifies.
func (b *Browser) tryDiscard(t *tab) {
	p := t.page
	t.x.checking = true
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var st discardState
		unsaved := true
		ok := p.Do(ctx, func(d *engine.Doc) { st, unsaved = captureDocState(d) })
		t.postUser(func(b *Browser) {
			t.x.checking = false
			if !ok || unsaved || t.page != p || b.tabIndex(t) < 0 || !b.discardable(t, b.memSaverPrefs()) {
				return
			}
			b.discard(t, st)
		})
	}()
}

// discard replaces t's page by a placeholder (UI goroutine).
func (b *Browser) discard(t *tab, st discardState) {
	st.url, st.title, st.at = t.url, t.title, time.Now()
	old := t.page
	t.x.pageGen.Add(1) // late frames of the old page are ignored
	t.page = b.placeholderPage(t)
	b.closePage(old)
	t.loading, t.status, t.hung = false, "", false
	t.x.audible = false
	t.x.disc = &st
	b.dirtyCh = true
	b.tx.ovDirty = true
}

// discardTab discards t at once if it qualifies, without the idle time
// (tests, tooling); it reports whether a discard was started.
func (b *Browser) discardTab(t *tab) bool {
	if t.x.checking || !b.discardable(t, b.memSaverPrefs()) {
		return false
	}
	b.tryDiscard(t)
	return true
}

// placeholderPage is the engine page of a discarded tab: an empty,
// hidden document with no callbacks, so code that addresses every tab's
// page keeps working.
func (b *Browser) placeholderPage(t *tab) *engine.Page {
	p := engine.NewPage(engine.Config{Width: 16, Height: 16, DPR: t.zoom, DisplayScale: b.cfg.DPR, Loader: b.tabLoader(t), Profile: b.tabProfile(t), Fonts: b.fonts})
	p.SetVisible(false)
	return p
}

// restoreDiscarded gives a discarded tab a new page, loads its URL and
// restores the saved state when the document has loaded (UI goroutine,
// from tabActivated before the page is shown).
func (b *Browser) restoreDiscarded(t *tab) {
	d := t.x.disc
	t.x.disc = nil
	old := t.page
	t.page = b.newEnginePage(t)
	b.closePage(old)
	t.x.muteSent = 0
	b.syncMute(t)
	t.loading, t.loadStart = true, time.Now()
	if !b.restoreSavedHistory(t, t.x.sess, t.x.sessIdx, d.url) { // tabsession.go: back/forward list, no new visit
		t.page.Navigate(d.url)
	}
	if d.scrollX == 0 && d.scrollY == 0 && len(d.controls) == 0 {
		return
	}
	p := t.page
	scripting := b.cfg.Scripting
	go func() {
		deadline := time.Now().Add(30 * time.Second)
		for time.Now().Before(deadline) {
			loaded, gone := false, false
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			ok := p.Do(ctx, func(doc *engine.Doc) {
				if u := doc.URL(); u != d.url && u != "about:blank" && doc.Loaded() {
					gone = true // redirected or navigated elsewhere
					return
				}
				if doc.Loaded() {
					loaded = true
					applyDocState(doc, d)
				}
			})
			expired := ctx.Err() != nil
			cancel()
			if gone || (!ok && !expired) {
				return // page closed
			}
			if loaded {
				if scripting && (d.scrollX != 0 || d.scrollY != 0) {
					p.Eval(fmt.Sprintf("window.scrollTo(%s,%s)", strconv.FormatFloat(d.scrollX, 'f', 1, 64), strconv.FormatFloat(d.scrollY, 'f', 1, 64)))
				}
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
}

// formControls calls fn for every form control of the document in tree
// order (bounded walk).
func formControls(doc *dom.Document, fn func(idx int, n *dom.Node) bool) {
	if doc == nil {
		return
	}
	idx, seen := 0, 0
	root := doc.Root()
	for n := root.FirstChild; n != nil && seen < maxStateNodes; {
		seen++
		if n.IsElement() && n.IsHTML() {
			switch n.LocalName {
			case "input", "textarea", "select":
				if !fn(idx, n) {
					return
				}
				idx++
			}
		}
		// pre-order successor
		if n.FirstChild != nil {
			n = n.FirstChild
			continue
		}
		for n != nil && n != root && n.NextSibling == nil {
			n = n.Parent
		}
		if n == nil || n == root {
			return
		}
		n = n.NextSibling
	}
}

// textLike reports whether an <input> type holds typed text.
func textLike(typ string) bool {
	switch typ {
	case "checkbox", "radio", "file", "submit", "image", "reset", "button", "hidden", "range", "color":
		return false
	}
	return true
}

// captureDocState records the scroll offset and changed form controls of
// the document; unsaved reports typed text that a discard would lose.
func captureDocState(d *engine.Doc) (st discardState, unsaved bool) {
	st.scrollX, st.scrollY = d.Scroll()
	formControls(d.Document(), func(idx int, n *dom.Node) bool {
		switch n.LocalName {
		case "textarea":
			if n.ValueDirty() && n.Value() != "" && n.Value() != n.DefaultValue() {
				unsaved = true
			}
		case "input":
			typ := n.InputType()
			switch {
			case textLike(typ):
				if n.ValueDirty() && n.Value() != "" && n.Value() != n.DefaultValue() {
					unsaved = true
				}
			case typ == "checkbox" || typ == "radio":
				if n.Checked() != n.DefaultChecked() && len(st.controls) < maxSavedControls {
					st.controls = append(st.controls, savedControl{idx: idx, tag: "input", typ: typ, name: n.GetAttr("name"), checked: n.Checked(), isChecked: true})
				}
			}
		case "select":
			changed := false
			var sel []int
			for i, o := range n.Options() {
				if i >= 1000 {
					break
				}
				if o.Selected() {
					sel = append(sel, i)
				}
				if o.Selected() != o.HasAttribute("selected") {
					changed = true
				}
			}
			if changed && len(st.controls) < maxSavedControls {
				st.controls = append(st.controls, savedControl{idx: idx, tag: "select", name: n.GetAttr("name"), selected: sel})
			}
		}
		return !unsaved
	})
	return st, unsaved
}

// applyDocState puts saved form control states back (matched by index,
// tag, type and name).
func applyDocState(d *engine.Doc, st *discardState) {
	if len(st.controls) == 0 {
		return
	}
	k := 0
	formControls(d.Document(), func(idx int, n *dom.Node) bool {
		for k < len(st.controls) && st.controls[k].idx < idx {
			k++
		}
		if k >= len(st.controls) {
			return false
		}
		c := st.controls[k]
		if c.idx != idx || c.tag != n.LocalName || c.name != n.GetAttr("name") {
			return true
		}
		if c.isChecked {
			if n.InputType() == c.typ {
				n.SetChecked(c.checked)
			}
			return true
		}
		opts := n.Options()
		want := map[int]bool{}
		for _, i := range c.selected {
			want[i] = true
		}
		for i, o := range opts {
			if i >= 1000 {
				break
			}
			o.SetSelected(want[i])
		}
		return true
	})
}

// ---------------------------------------------------------------------------
// about:settings section

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{
		ID: "performance", Title: "Performance", TitleMsg: i18n.M("settings.section.performance", "Performance"), Order: 450, // i18n:ignore: Title (TitleMsg is shown)
		Render: func(c *engine.SettingsContext) htmltemplate.HTML {
			var sb strings.Builder
			_ = perfTemplate.Execute(&sb, map[string]any{"C": c, "P": c.Prefs.Get(), "Mins": memSaverChoices(c.Prefs.Get().MemorySaverMinutes),
				"BF": engine.BFCacheSettingsRow(c)}) // engine/settings_bfcache.go
			return htmltemplate.HTML(sb.String())
		},
		Action: func(c *engine.SettingsContext, f url.Values) string {
			err := c.Prefs.Update(func(p *profile.Prefs) {
				p.MemorySaver = f.Get("memsaver") != ""
				p.MemorySaverKeepPinned = f.Get("keeppinned") != ""
				if m, err := strconv.Atoi(f.Get("minutes")); err == nil && m >= profile.MinMemorySaverMinutes && m <= profile.MaxMemorySaverMinutes {
					p.MemorySaverMinutes = m
				}
			})
			if err == nil {
				err = engine.BFCacheSettingsSave(c, f)
			}
			if err != nil {
				return i18n.T("settings.performance.save_failed", "Settings could not be saved: {error}", "error", err.Error())
			}
			return i18n.T("settings.performance.saved", "Settings saved.")
		},
	})
}

type minuteChoice struct {
	V   int
	L   string
	Sel bool
}

func memSaverChoices(cur int) []minuteChoice {
	var out []minuteChoice
	found := false
	for _, m := range []int{5, 15, 30, 60, 120, 240, 480} {
		l := i18n.T("settings.performance.minutes", "{n, plural, one {# minute} other {# minutes}}", "n", m)
		if m >= 60 {
			l = i18n.T("settings.performance.hours", "{n, plural, one {# hour} other {# hours}}", "n", m/60)
		}
		out = append(out, minuteChoice{V: m, L: l, Sel: m == cur})
		found = found || m == cur
	}
	if !found {
		out = append(out, minuteChoice{V: cur, L: i18n.T("settings.performance.minutes", "{n, plural, one {# minute} other {# minutes}}", "n", cur), Sel: true})
	}
	return out
}

var perfTemplate = htmltemplate.Must(htmltemplate.New("perf").Funcs(i18n.Funcs()).Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.performance.memsaver" "Memory Saver"}}<div class="desc">{{T "settings.performance.memsaver_desc" "Frees memory from tabs you have not used for a while. They reload when you go back to them; tabs playing audio or with text typed into a form are kept."}}</div></span><input type="checkbox" name="memsaver"{{if .P.MemorySaver}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "settings.performance.discard_after" "Discard tabs not used for"}}</span><select name="minutes">{{range .Mins}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.performance.keep_pinned" "Keep pinned tabs active"}}</span><input type="checkbox" name="keeppinned"{{if .P.MemorySaverKeepPinned}} checked{{end}}></div>
{{.BF}}
</form>`))
