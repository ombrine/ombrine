package engine

import (
	"encoding/binary"
	"hash/fnv"
	"net/url"
	"strings"
	"sync/atomic"
	"time"

	"browser/dom"
	"browser/internal/i18n"
	"browser/profile"
)

// Live behaviour of about:settings on the internal page channel
// (internalchannel.go):
//
//   - The search box (input data-filter in a form data-apply="filter")
//     filters the page as the user types: each trusted input event
//     replaces the URL's ?search= view parameter (about:settings?search=…,
//     so reload and history keep the filter) and rebuilds the page in
//     place. Updates are coalesced (one queued at a time) and the field
//     is never reset by the update (morpher.node skips data-filter
//     controls), so typing is not disturbed. Enter submits the form as an
//     ordinary view navigation. Filtering changes no setting, so it needs
//     no user activation or input protection.
//   - While the page is open it stays current: every second it rebuilds
//     itself in place if something it shows changed elsewhere (the
//     toolbar's theme button or JavaScript pin, another window, a
//     section's Live value such as a connected agent, the content
//     blocker's list downloads, the history count), like the rows of
//     about:downloads (ipageStartSettingsTicker).

// ipageFilterInput handles a trusted input event in an internal page.
func (ds *docState) ipageFilterInput(ev *dom.Event) {
	t, ok := ev.Target.(*dom.Node)
	if !ok || t == nil || !ds.channelOK() || ds.ipage.name != "settings" || !t.HasAttribute("data-filter") {
		return
	}
	form := t.FormOwner()
	if form == nil || form.GetAttr("data-apply") != "filter" || ds.ipage.filterAt {
		return
	}
	ds.ipage.filterAt = true
	ds.post("internal-page", func() {
		if ds.ipage != nil {
			ds.ipage.filterAt = false
		}
		if !ds.channelOK() || !t.IsConnected() || t.OwnerDocument != ds.doc {
			return
		}
		q := strings.TrimSpace(clipUTF8(t.Value(), maxSettingsSearch))
		cur := aboutQuery(ds.url)
		if q == strings.TrimSpace(cur.Get("search")) && ds.url.Fragment == "" {
			return
		}
		v := url.Values{}
		for k, vs := range cur {
			if viewKeys["settings"][k] && k != "search" {
				v[k] = vs
			}
		}
		if q != "" {
			v.Set("search", q)
		}
		ds.ipageReplaceURL(string(aboutLink("settings", v)))
		ds.ipageRender(&ipCtx{}, nil)
	})
}

// settingsRefreshEvery is the period of the live status check.
const settingsRefreshEvery = time.Second

// ipageStartSettingsTicker starts the live refresh of about:settings:
// preference and site-setting changes made elsewhere (the toolbar's theme
// button and JavaScript pin, another window), the sections' Live values,
// the history and bookmark counts and the content blocker's status.
func (ds *docState) ipageStartSettingsTicker() {
	if ds.ipage == nil || ds.ipage.name != "settings" || ds.ipage.ticking || ds.p.cfg.Profile == nil {
		return
	}
	ds.ipage.ticking = true
	rev := new(atomic.Uint64)
	cancel := settingsProfile(ds.p.cfg.Profile).Prefs().Subscribe(func(profile.PrefsChange) { rev.Add(1) }) // settings_private.go
	ds.ipage.liveSig = ds.settingsLiveSignature(rev.Load())
	var tick func()
	tick = func() {
		ds.post("internal-page", func() {
			if ds.unloaded || ds.ipage == nil {
				cancel()
				return
			}
			if ds.channelOK() && !ds.ipageDialogOpen() { // (a rebuild would close the dialog)
				if sig := ds.settingsLiveSignature(rev.Load()); sig != ds.ipage.liveSig {
					ds.ipage.liveSig = sig
					ds.ipageRender(&ipCtx{Tick: true}, nil)
				}
			}
			time.AfterFunc(settingsRefreshEvery, tick)
		})
	}
	time.AfterFunc(settingsRefreshEvery, tick)
}

// ipageDialogOpen reports whether the document shows a modal dialog.
func (ds *docState) ipageDialogOpen() bool {
	open := false
	n := 0
	ds.doc.Node.Walk(func(x *dom.Node) bool {
		n++
		if open || n > 1<<16 {
			return false
		}
		if x.Type == dom.ElementNode && x.HasClass("modal") {
			open = true
		}
		return !open
	})
	return open
}

// settingsLiveSignature hashes what about:settings shows that can change
// elsewhere: rev (preference changes seen), the sections' Live values,
// the history and bookmark counts, the content blocker's status and the
// minute (for "5 minutes ago").
func (ds *docState) settingsLiveSignature(rev uint64) uint64 {
	h := fnv.New64a()
	var b [8]byte
	num := func(v int64) {
		binary.LittleEndian.PutUint64(b[:], uint64(v))
		h.Write(b[:])
	}
	flag := func(v bool) {
		if v {
			num(1)
		} else {
			num(0)
		}
	}
	num(time.Now().Unix() / 60)
	num(int64(rev))
	num(int64(i18n.Generation()))             // the UI language changed
	prof := settingsProfile(ds.p.cfg.Profile) // settings_private.go
	if prof != nil {
		num(int64(prof.History().Len()))
		num(int64(prof.Bookmarks().Len()))
	}
	for _, s := range settingsSections() {
		if s.Live != nil {
			var v uint64
			ds.p.safely("settings live state", func() { v = s.Live(prof) })
			h.Write([]byte(s.ID))
			num(int64(v))
		}
	}
	svc := ds.p.contentBlocker()
	if svc == nil {
		return h.Sum64()
	}
	st := svc.Status()
	flag(st.Enabled)
	flag(st.Building)
	for _, l := range st.Lists {
		h.Write([]byte(l.ID))
		h.Write([]byte(l.Error))
		flag(l.Enabled)
		flag(l.Downloading)
		flag(l.Stored)
		num(l.Updated.Unix())
		num(l.NextUpdate.Unix() / 60)
		num(int64(l.Network))
		num(int64(l.Cosmetic))
	}
	return h.Sum64()
}
