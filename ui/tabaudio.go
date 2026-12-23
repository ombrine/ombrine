package ui

import (
	"encoding/json"
	"net/url"
	"reflect"
	"sort"
	"sync"
	"time"

	"browser/engine"
	"browser/profile"
)

// Audio indicators and mute.
//
// The engine reports whether a page is audible through the optional
// engine.Config.OnAudible func(audible bool) callback and mutes a page
// with the optional method Page.SetAudioMuted(bool) (requested in
// engine/TODO.md for the media pipeline). Both are wired by reflection
// and a type assertion so the tab strip works as soon as the engine
// provides them, and compiles before.
//
// A tab is muted from its speaker icon (tab mute, kept until unmuted) or
// with "Mute site" (all tabs of the site, saved in the profile prefs as
// the "mutedSites" extra section; in memory for private profiles).

// audibleLinger keeps the speaker shown this long after the sound stops
// (Chromium waits about 2 s, so short pauses do not flicker).
const audibleLinger = 2 * time.Second

// maxMutedSites bounds the saved muted-site list.
const maxMutedSites = 500

const mutedSitesKey = "mutedSites"

// setOptionalFunc sets the func field name of the struct *ptr to fn when
// the field exists with fn's type (an optional engine callback).
func setOptionalFunc(ptr any, name string, fn any) bool {
	v := reflect.ValueOf(ptr)
	if v.Kind() != reflect.Pointer || v.Elem().Kind() != reflect.Struct {
		return false
	}
	f := v.Elem().FieldByName(name)
	fv := reflect.ValueOf(fn)
	if !f.IsValid() || !f.CanSet() || f.Type() != fv.Type() {
		return false
	}
	f.Set(fv)
	return true
}

// audioHooks adds the audio callbacks of t to its engine config.
func audioHooks(cfg *engine.Config, t *tab) {
	setOptionalFunc(cfg, "OnAudible", func(on bool) {
		t.post(func(b *Browser) { b.setAudible(t, on) })
	})
}

// setAudible records the audible state reported by t's page.
func (b *Browser) setAudible(t *tab, on bool) {
	if on {
		t.x.audibleAt = time.Now()
	}
	if t.x.audible == on {
		return
	}
	t.x.audible = on
	if !on {
		t.x.audibleAt = time.Now()
	}
	b.dirtyCh = true
	b.tx.ovDirty = true
}

// tabAudioShown reports whether t shows the speaker icon: audible (or
// was, within audibleLinger), or muted.
func (b *Browser) tabAudioShown(t *tab) bool {
	if t.x.disc != nil {
		return false
	}
	return t.x.audible || time.Since(t.x.audibleAt) < audibleLinger || b.tabMuted(t)
}

// tabMuted reports whether t is muted (tab or site).
func (b *Browser) tabMuted(t *tab) bool {
	if t.x.muted {
		return true
	}
	site := t.siteKey()
	return site != "" && b.siteMuted(site)
}

// siteKey is muteSiteKey(t.url), cached.
func (t *tab) siteKey() string {
	if t.url != t.x.siteFor {
		t.x.siteFor, t.x.site = t.url, muteSiteKey(t.url)
	}
	return t.x.site
}

// toggleTabMute is the speaker icon's click: unmute a muted tab (and
// its site), else mute the tab.
func (b *Browser) toggleTabMute(t *tab) {
	if b.tabMuted(t) {
		t.x.muted = false
		if site := t.siteKey(); site != "" && b.siteMuted(site) {
			b.setSiteMuted(site, false)
		}
	} else {
		t.x.muted = true
	}
	b.syncMute(t)
	b.dirtyCh = true
	b.tx.ovDirty = true
}

// syncMute sends t's mute state to its page when it changed.
func (b *Browser) syncMute(t *tab) {
	want := int8(1)
	if b.tabMuted(t) {
		want = 2
	}
	if t.x.muteSent == want {
		return
	}
	t.x.muteSent = want
	if m, ok := any(t.page).(interface{ SetAudioMuted(bool) }); ok {
		m.SetAudioMuted(want == 2)
	}
}

// syncAllMute re-applies mute states (site mutes follow navigations;
// UI ticker).
func (b *Browser) syncAllMute() {
	for _, t := range b.tabs {
		b.syncMute(t)
	}
}

// muteSiteKey is the site of u for site muting ("" for none).
func muteSiteKey(u string) string {
	if u == "" {
		return ""
	}
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "http" && pu.Scheme != "https") || pu.Host == "" {
		return ""
	}
	return profile.SiteKey(pu)
}

// mutedSites is the muted-site set of a profile, shared by its windows.
type mutedSites struct {
	mu    sync.Mutex
	sites map[string]bool
}

func (a *app) muted() *mutedSites {
	a.muteOnce.Do(func() {
		a.mute = &mutedSites{sites: map[string]bool{}}
		if a.prof == nil {
			return
		}
		var list []string
		if raw := a.prof.Prefs().Extra(mutedSitesKey); raw != nil && json.Unmarshal(raw, &list) == nil {
			for _, s := range list {
				if len(a.mute.sites) >= maxMutedSites {
					break
				}
				if k := profile.NormalizeSite(s); k != "" {
					a.mute.sites[k] = true
				}
			}
		}
	})
	return a.mute
}

func (b *Browser) siteMuted(site string) bool {
	if b.app == nil {
		return false
	}
	m := b.app.muted()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sites[site]
}

// setSiteMuted mutes or unmutes every tab of site (all windows) and saves
// the list.
func (b *Browser) setSiteMuted(site string, on bool) {
	if b.app == nil || site == "" {
		return
	}
	m := b.app.muted()
	m.mu.Lock()
	if on && len(m.sites) >= maxMutedSites && !m.sites[site] {
		m.mu.Unlock()
		return
	}
	if on {
		m.sites[site] = true
	} else {
		delete(m.sites, site)
	}
	list := make([]string, 0, len(m.sites))
	for s := range m.sites {
		list = append(list, s)
	}
	m.mu.Unlock()
	sort.Strings(list)
	if raw, err := json.Marshal(list); err == nil && b.app.prof != nil && !b.privateWindow() { // a private window writes nothing
		_ = b.app.prof.Prefs().SetExtra(mutedSitesKey, raw)
	}
	if !on {
		for _, t := range b.tabs {
			if t.siteKey() == site {
				t.x.muted = false
			}
		}
	}
	b.app.eachWindow(func(w *Browser) {
		w.syncAllMute()
		w.dirtyCh = true
	})
	b.dirtyCh = true
}
