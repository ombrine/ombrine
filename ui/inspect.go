package ui

import (
	"crypto/rand"
	"encoding/hex"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"browser/agent"
	"browser/engine"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// The console for people (engine about:inspect, suggestion #18): F12,
// Ctrl+Shift+I (⌘⌥I) or "Inspect" in the page's context menu open
// about:inspect?tab=<id> in a tab next to the inspected one; pressed again
// they switch between the two. The console reads the tab's agent
// recorder (the same one the MCP tools read: one per tab, shared with
// agent_ctl.go), attached from the first time the console opens for the
// tab until the tab closes, so its cost is paid only for inspected tabs.
// Tab ids carry a per-run random part: an about:inspect tab restored
// from an earlier session never inspects an unrelated tab. A console
// inspects only tabs of its own profile (a private window's console sees
// only private tabs).

// inspTab is the console state of a tab.
type inspTab struct {
	id        string
	rec       *agent.Recorder
	prof      *profile.Profile
	on        bool // the console was opened for the tab: rec stays attached
	inspector *tab // the tab showing its console (nil: none)
}

var inspReg struct {
	mu     sync.Mutex
	runID  string
	next   int
	tabs   map[*tab]*inspTab
	byID   map[string]*tab
	recTab map[*agent.Recorder]*inspTab
}

// inspEntry returns t's console state, creating it (inspReg.mu held).
func inspEntryLocked(t *tab) *inspTab {
	if e := inspReg.tabs[t]; e != nil {
		return e
	}
	if inspReg.tabs == nil {
		inspReg.tabs = map[*tab]*inspTab{}
		inspReg.byID = map[string]*tab{}
		inspReg.recTab = map[*agent.Recorder]*inspTab{}
		var b [4]byte
		_, _ = rand.Read(b[:])
		inspReg.runID = hex.EncodeToString(b[:])
	}
	inspReg.next++
	e := &inspTab{id: inspReg.runID + "-" + strconv.Itoa(inspReg.next), rec: agent.NewRecorder()}
	inspReg.tabs[t] = e
	inspReg.byID[e.id] = t
	inspReg.recTab[e.rec] = e
	return e
}

// tabRecorder returns t's recorder: one per tab, shared by the agent
// control (agent_ctl.go) and the console.
func tabRecorder(t *tab) *agent.Recorder {
	inspReg.mu.Lock()
	defer inspReg.mu.Unlock()
	return inspEntryLocked(t).rec
}

// inspectKeeps reports whether rec must stay attached after the agent
// session that attached it ended: the console was opened for its tab.
func inspectKeeps(rec *agent.Recorder) bool {
	inspReg.mu.Lock()
	defer inspReg.mu.Unlock()
	e := inspReg.recTab[rec]
	return e != nil && e.on
}

// inspectProfile returns the profile isolating about:inspect for t:
// in-window private tabs use their private profile so regular
// about:inspect tabs cannot inspect private tabs (container tabs stay on
// b.prof since their inspector opens as a regular tab).
func (b *Browser) inspectProfile(t *tab) *profile.Profile {
	if t != nil && t.priv {
		if pp, _, ok := b.privateTabProfile(); ok {
			return pp
		}
	}
	return b.prof
}

// inspectConfigure lets the tab's pages show about:inspect for the tabs
// of the tab's profile.
func (b *Browser) inspectConfigure(t *tab, cfg *engine.Config) {
	cfg.Inspect = inspectHost{prof: b.inspectProfile(t)}
}

// inspectPageCreated re-attaches an inspected tab's recorder to its new
// page (a discarded tab coming back).
func (b *Browser) inspectPageCreated(t *tab, p *engine.Page) {
	inspReg.mu.Lock()
	e := inspReg.tabs[t]
	on := e != nil && e.on
	inspReg.mu.Unlock()
	if on && e.rec.AttachedPage() != p {
		e.rec.Detach()
		e.rec.Attach(p)
	}
}

// inspectTabClosed forgets a closed tab (its recorder is detached by
// the caller or here).
func (b *Browser) inspectTabClosed(t *tab) {
	inspReg.mu.Lock()
	e := inspReg.tabs[t]
	if e != nil {
		delete(inspReg.tabs, t)
		delete(inspReg.byID, e.id)
		delete(inspReg.recTab, e.rec)
	}
	for _, x := range inspReg.tabs {
		if x.inspector == t {
			x.inspector = nil
		}
	}
	inspReg.mu.Unlock()
	if e != nil && e.on {
		e.rec.Detach()
	}
}

// inspectWindowClosed forgets the console state of a closing window's
// tabs.
func (b *Browser) inspectWindowClosed() {
	for _, t := range b.tabs {
		b.inspectTabClosed(t)
	}
}

// inspectHost is engine.InspectHost for the pages of one profile.
type inspectHost struct{ prof *profile.Profile }

func (h inspectHost) InspectTab(id string) engine.InspectTarget {
	inspReg.mu.Lock()
	defer inspReg.mu.Unlock()
	t := inspReg.byID[id]
	if t == nil {
		return nil
	}
	e := inspReg.tabs[t]
	if e == nil || !e.on || e.prof != h.prof {
		return nil
	}
	return e.rec.Inspect()
}

// inspectorOf returns the inspected tab when t shows a console, else nil.
func inspectedBy(t *tab) *tab {
	inspReg.mu.Lock()
	defer inspReg.mu.Unlock()
	for x, e := range inspReg.tabs {
		if e.inspector == t {
			return x
		}
	}
	return nil
}

// inspectURL is the console URL of a tab id, with an element ref.
func inspectURL(id, ref string) string {
	u := "about:inspect?tab=" + url.QueryEscape(id)
	if ref != "" {
		u += "&view=element&el=" + url.QueryEscape(ref)
	}
	return u
}

// canInspect reports whether t's page may have a console (not the
// console itself or another internal page).
func canInspect(t *tab) bool {
	if t == nil || t.page == nil {
		return false
	}
	s := strings.ToLower(t.url)
	return !strings.HasPrefix(s, "about:") || s == "about:blank" || strings.HasPrefix(s, "about:blank#")
}

// toggleInspector is F12 / Ctrl+Shift+I: from a console, back to its tab;
// otherwise the current tab's console (opened if needed).
func (b *Browser) toggleInspector() {
	t := b.cur()
	if t == nil {
		return
	}
	if x := inspectedBy(t); x != nil {
		if i := b.tabIndex(x); i >= 0 {
			b.switchTab(i)
			return
		}
	}
	b.openInspector(t, "")
}

// openInspector shows t's console (selecting element ref when given): the
// existing console tab of this window, else a new tab right after t.
func (b *Browser) openInspector(t *tab, ref string) {
	if !canInspect(t) {
		return
	}
	prof := b.inspectProfile(t)
	inspReg.mu.Lock()
	e := inspEntryLocked(t)
	attach := !e.on
	e.on = true
	e.prof = prof
	insp := e.inspector
	id := e.id
	inspReg.mu.Unlock()
	if attach && e.rec.AttachedPage() != t.page {
		e.rec.Detach()
		e.rec.Attach(t.page)
	}
	u := inspectURL(id, ref)
	if insp != nil {
		if i := b.tabIndex(insp); i >= 0 && strings.HasPrefix(insp.url, "about:inspect") {
			b.switchTab(i)
			if ref != "" || !strings.Contains(insp.url, "tab="+url.QueryEscape(id)) {
				b.blurAddress()
				b.setAddrOptimistic(insp, u)
				b.userAction(insp).Navigate(u)
			}
			return
		}
	}
	var nt *tab
	if t.priv {
		b.withPrivateTab(func() { nt = b.newTab("") })
	} else {
		nt = b.newTab("")
	}
	if nt == nil {
		return
	}
	b.insertTabAfter(nt, t)
	if i := b.tabIndex(nt); i >= 0 {
		b.switchTab(i)
	}
	inspReg.mu.Lock()
	e.inspector = nt
	inspReg.mu.Unlock()
	b.blurAddress()
	b.setAddrOptimistic(nt, u)
	b.userAction(nt).Navigate(u)
}

// inspectShortcut handles F12 and Ctrl+Shift+I (⌘⌥I on macOS); true if
// consumed.
func (b *Browser) inspectShortcut(e platform.KeyEvent) bool {
	ctrl, alt, shift := accelMods(e.Mods), e.Mods.Alt(), e.Mods.Shift()
	isI := strings.EqualFold(e.Key, "i") || e.Code == "KeyI"
	switch {
	case e.Key == "F12" && !ctrl && !alt && !shift:
	case runtime.GOOS != "darwin" && ctrl && shift && !alt && isI:
	case runtime.GOOS == "darwin" && ctrl && alt && !shift && e.Code == "KeyI":
	default:
		return false
	}
	b.toggleInspector()
	return true
}

// inspectMenuEntry appends "Inspect" to the page's context menu.
func (b *Browser) inspectMenuEntry(t *tab, m engine.ContextMenu, es []menuEntry) []menuEntry {
	if !canInspect(t) {
		return es
	}
	if len(es) > 0 && !es[len(es)-1].sep {
		es = append(es, menuEntry{sep: true})
	}
	page, id := t.page, m.ID
	return append(es, menuEntry{label: i18n.T("inspect.inspect", "Inspect"), hint: inspectHint(), act: func() {
		page.ContextInspect(id, func(ref string) {
			t.post(func(b *Browser) { b.openInspector(t, ref) })
		})
	}})
}

func inspectHint() string {
	if runtime.GOOS == "darwin" {
		return "⌥⌘I"
	}
	return i18n.T("inspect.hint", "Ctrl+Shift+I")
}
