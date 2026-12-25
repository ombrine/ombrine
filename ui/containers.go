package ui

import (
	"net/url"
	"strings"
	"sync"

	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// Container tabs (profile/containers.go): a tab may belong to a container
// (Personal, Work, Shopping, Banking or one the user made), whose pages
// get the container's profile (own cookies, storage, HTTP cache, network
// state and permissions) and a loader of their own; history, bookmarks
// and settings stay the window's. The tab shows a stripe in the
// container's colour at its top and the toolbar shows the container's
// name in the slot of the "Private" label (private.go).
//
// Opening: "Open link in container ▸" in the link context menu, "New
// container tab ▸" in the new-tab button's right-click menu, "Reopen in
// container ▸" in the tab context menu. Tabs a page opens (target=_blank,
// window.open) and "Open link in new tab" stay in the opener's
// container. Sites assigned to a container ("Always open this site in ▸"
// in the tab context menu, or about:settings › Containers) open there
// when typed in the address bar or opened in a new tab from a page.
// Private windows have no containers.

// tabCtr is a tab's container ("" id: none). It never changes for a
// tab: "Reopen in container" makes a new tab.
type tabCtr struct {
	id string
}

// ctrShared is the container state of a run: one loader per opened
// container (keyed by the root profile, like the other per-profile
// registries of the ui).
type ctrShared struct {
	cs      *profile.ContainerSet
	app     *app
	loaders map[string]*netload.Loader
	unsub   func() // the container set subscription
}

// releaseContainers drops the container state of prof when the run of a
// ends: the profile's container set would otherwise keep the run, its
// windows and their pages reachable through the subscription.
func releaseContainers(a *app, prof *profile.Profile) {
	ctrReg.mu.Lock()
	s := ctrReg.m[prof]
	if s != nil && s.app == a {
		delete(ctrReg.m, prof)
	} else {
		s = nil
	}
	ctrReg.mu.Unlock()
	if s != nil && s.unsub != nil {
		s.unsub()
	}
}

var ctrReg struct {
	mu sync.Mutex
	m  map[*profile.Profile]*ctrShared
}

// containers returns b's container set (nil in private windows and
// without a profile).
func (b *Browser) containers() *profile.ContainerSet {
	if b.prof == nil || b.cfg.Private || b.privateWindow() {
		return nil
	}
	return b.prof.Containers()
}

// ctrState returns the run's container state, registering the
// subscription that closes the tabs of removed containers.
func (b *Browser) ctrState() *ctrShared {
	cs := b.containers()
	if cs == nil {
		return nil
	}
	ctrReg.mu.Lock()
	defer ctrReg.mu.Unlock()
	if ctrReg.m == nil {
		ctrReg.m = map[*profile.Profile]*ctrShared{}
	}
	s := ctrReg.m[b.prof]
	if s == nil {
		s = &ctrShared{cs: cs, app: b.app, loaders: map[string]*netload.Loader{}}
		ctrReg.m[b.prof] = s
		s.unsub = cs.Subscribe(func() { s.changed(b) })
	}
	return s
}

// changed runs after a change of the containers (any goroutine): the
// tabs of removed containers close, the chrome repaints.
func (s *ctrShared) changed(first *Browser) {
	gone := func(t *tab) bool {
		if t.ctr.id == "" {
			return false
		}
		_, ok := s.cs.Get(t.ctr.id)
		return !ok
	}
	fix := func(w *Browser) {
		n := 0
		for _, t := range w.tabs {
			if gone(t) {
				n++
			}
		}
		if n > 0 && n == len(w.tabs) {
			w.openNewTab() // the window stays open
		}
		w.closeTabsWhere(gone)
		w.dirtyCh = true
	}
	if s.app != nil {
		s.app.eachWindow(fix)
		return
	}
	first.postUser(func() { fix(first) })
}

// containerPage returns the profile and loader of container id, opening
// it; ok false if it does not exist (or b has no containers).
func (b *Browser) containerPage(id string) (*profile.Profile, *netload.Loader, bool) {
	s := b.ctrState()
	if s == nil || id == "" {
		return nil, nil, false
	}
	cp, err := s.cs.Open(id)
	if err != nil {
		return nil, nil, false
	}
	ctrReg.mu.Lock()
	defer ctrReg.mu.Unlock()
	l := s.loaders[id]
	if l == nil {
		l = newContainerLoader(b.loader, cp)
		s.loaders[id] = l
	}
	return cp, l, true
}

// newContainerLoader returns a loader for container profile cp with the
// configuration of the window's loader base (user agent, languages,
// limits, content blocker, agent network observer) and cp's state.
func newContainerLoader(base *netload.Loader, cp *profile.Profile) *netload.Loader {
	l := &netload.Loader{}
	if base != nil {
		l.Client = base.Client
		l.AllowMixedContent = base.AllowMixedContent
		l.UserAgent, l.AcceptLanguage = base.UserAgent, base.AcceptLanguage
		l.MaxBodySize, l.MaxRedirects, l.Timeout = base.MaxBodySize, base.MaxRedirects, base.Timeout
		l.FilePolicy = base.FilePolicy
		l.ProtectedPaths = append([]string(nil), base.ProtectedPaths...)
		l.AllowPrivateNetwork, l.LookupIP = base.AllowPrivateNetwork, base.LookupIP
		l.Blocker = base.Blocker // the lists and the policy are the root profile's (shared prefs)
	}
	cp.ConfigureLoader(l)
	if base != nil && base.Observer != nil {
		agentWrapLoader(l) // the agent's network inspection sees container tabs too
	}
	return l
}

// tabProfile and tabLoader are the profile and loader of t's pages.
func (b *Browser) tabProfile(t *tab) *profile.Profile {
	if t != nil && t.priv {
		if pp, _, ok := b.privateTabProfile(); ok {
			return pp
		}
	}
	if t != nil && t.ctr.id != "" {
		if cp, _, ok := b.containerPage(t.ctr.id); ok {
			return cp
		}
	}
	return b.prof
}

func (b *Browser) tabLoader(t *tab) *netload.Loader {
	if t != nil && t.priv {
		if _, l, ok := b.privateTabProfile(); ok {
			return l
		}
	}
	if t != nil && t.ctr.id != "" {
		if _, l, ok := b.containerPage(t.ctr.id); ok {
			return l
		}
	}
	return b.loader
}

// tabContainer returns t's container (ok false: none, private, or removed).
func (b *Browser) tabContainer(t *tab) (profile.Container, bool) {
	if t == nil || b.isTabPrivate(t) || t.ctr.id == "" {
		return profile.Container{}, false
	}
	cs := b.containers()
	if cs == nil {
		return profile.Container{}, false
	}
	return cs.Get(t.ctr.id)
}

// validContainer returns id if it names one of b's containers, else "".
func (b *Browser) validContainer(id string) string {
	if id == "" {
		return ""
	}
	if cs := b.containers(); cs != nil {
		if _, ok := cs.Get(id); ok {
			return id
		}
	}
	return ""
}

// withContainer runs fn (which opens tabs) so that the tabs it opens
// belong to container id (newTabWith takes b.ctrNext).
func (b *Browser) withContainer(id string, fn func()) {
	saved := b.ctrNext
	b.ctrNext = b.validContainer(id)
	defer func() { b.ctrNext = saved }()
	fn()
}

// newTabIn opens a tab in container id ("" none) and navigates it to u.
func (b *Browser) newTabIn(u, id string) *tab {
	var t *tab
	b.withContainer(id, func() { t = b.newTab(u) })
	return t
}

// openTabFromPageIn is openTabFromPage for a page of a tab in container
// id: the new tab stays in it, unless the URL's site is assigned to
// another container.
func (b *Browser) openTabFromPageIn(id string, r engine.NewTabRequest) {
	if a := b.assignedContainer(r.URL); a != "" {
		id = a
	}
	b.withContainer(id, func() { b.openTabFromPage(r) })
}

// assignedContainer returns the container the site of u is assigned to.
func (b *Browser) assignedContainer(u string) string {
	cs := b.containers()
	if cs == nil {
		return ""
	}
	pu, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return b.validContainer(cs.AssignedTo(pu))
}

// redirectToContainer handles a navigation of t to u the user typed: if
// u's site is assigned to another container, u opens in a new tab in
// that container instead (t closes if it was a new tab page) and true is
// returned.
func (b *Browser) redirectToContainer(t *tab, u string) bool {
	if b.isTabPrivate(t) {
		return false
	}
	id := b.assignedContainer(u)
	if id == "" || id == t.ctr.id {
		return false
	}
	blank := isNewTabURL(t.url) && !t.loading
	nt := b.newTabIn("", id)
	if nt == nil {
		return false
	}
	b.insertTabAfter(nt, t)
	b.addrFocus = false
	b.setAddrOptimistic(nt, displayURL(u))
	nt.page.Navigate(u)
	if blank {
		if i := b.tabIndex(t); i >= 0 {
			b.closeTab(i)
		}
	}
	if i := b.tabIndex(nt); i >= 0 {
		b.switchTab(i)
	}
	return true
}

// openNewContainerTab opens a new tab page in container id.
func (b *Browser) openNewContainerTab(id string) {
	t := b.newTabIn("", id)
	if t == nil {
		return
	}
	b.loadNewTabPage(t)
	b.focusAddress()
}

// reopenInContainer reopens t's page in a new tab in container id (""
// none), right of t, and closes t (Firefox's "Reopen in Container").
func (b *Browser) reopenInContainer(t *tab, id string) {
	if b.isTabPrivate(t) {
		return
	}
	u := t.url
	if t.x.disc != nil {
		u = t.x.disc.url
	}
	nt := b.newTabIn("", id)
	if nt == nil {
		return
	}
	b.insertTabAfter(nt, t)
	if isNewTabURL(u) || u == "" {
		b.loadNewTabPage(nt)
	} else {
		b.setAddrOptimistic(nt, displayURL(u))
		nt.page.Navigate(u)
	}
	if i := b.tabIndex(t); i >= 0 {
		b.closeTab(i)
	}
	if i := b.tabIndex(nt); i >= 0 {
		b.switchTab(i)
	}
}

// containerEntries lists the containers as menu rows running act(id);
// with none set, a "No container" row comes first. skip is left out.
func (b *Browser) containerEntries(none bool, skip string, act func(id string)) []menuEntry {
	cs := b.containers()
	if cs == nil {
		return nil
	}
	var es []menuEntry
	if none {
		es = append(es, menuEntry{label: i18n.T("containers.none", "No container"), act: func() { act("") }}, menuEntry{sep: true})
	}
	for _, c := range cs.List() {
		if c.ID == skip {
			continue
		}
		id := c.ID
		es = append(es, menuEntry{label: engine.ContainerName(c), swatch: containerColor(c.Color), act: func() { act(id) }})
	}
	es = append(es, menuEntry{sep: true}, menuEntry{label: i18n.T("containers.manage", "Manage containers…"), act: func() { b.openSettings("about:settings#containers") }})
	return es
}

// linkContainerEntry is the link context menu's "Open link in container
// ▸" row (nil: not offered).
func (b *Browser) linkContainerEntry(t *tab, link, initiator string) []menuEntry {
	if b.isTabPrivate(t) || b.containers() == nil {
		return nil
	}
	u, err := url.Parse(link)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return nil
	}
	cur := t.ctr.id
	return []menuEntry{{label: i18n.T("containers.open_link_in", "Open link in container"), disabled: len(b.tabs) >= maxTabs, sub: func() []menuEntry {
		return b.containerEntries(cur != "", cur, func(id string) {
			at := b.active
			// another container: the opener's identity does not go with
			// the link (no initiator, as for a private window)
			r := engine.NewTabRequest{URL: link}
			if id == cur {
				r.Initiator = initiator
			}
			b.withContainer(id, func() { b.jsFromOpener(t, func() { b.openTabFromPage(r) }) }) // jstier.go: same container only
			if at >= 0 && at < len(b.tabs) {
				b.switchTab(at) // background tab, as "Open link in new tab"
			}
		})
	}}}
}

// newTabContainerEntry is the new-tab button menu's "New container tab ▸".
func (b *Browser) newTabContainerEntry() []menuEntry {
	if b.containers() == nil {
		return nil
	}
	return []menuEntry{{label: i18n.T("containers.new_tab", "New container tab"), disabled: len(b.tabs) >= maxTabs, sub: func() []menuEntry {
		return b.containerEntries(false, "", b.openNewContainerTab)
	}}}
}

// containerTabMenuEntries are the tab context menu's container rows:
// "Reopen in container ▸" and "Always open this site in ▸".
func (b *Browser) containerTabMenuEntries(t *tab) []menuEntry {
	if b.isTabPrivate(t) {
		return nil
	}
	cs := b.containers()
	if cs == nil {
		return nil
	}
	if strings.HasPrefix(t.url, "about:") && !isNewTabURL(t.url) {
		return nil // internal pages have no site identity to separate
	}
	cur := t.ctr.id
	es := []menuEntry{{label: i18n.T("containers.reopen_in", "Reopen in container"), sub: func() []menuEntry {
		return b.containerEntries(cur != "", cur, func(id string) { b.reopenInContainer(t, id) })
	}}}
	pu, err := url.Parse(t.url)
	if err != nil {
		return es
	}
	site := profile.SiteKey(pu)
	if site == "" {
		return es
	}
	es = append(es, menuEntry{label: i18n.T("containers.always_open_site_in", "Always open {site} in", "site", shortLabel(site, 40)), sub: func() []menuEntry {
		assigned := cs.AssignedTo(pu)
		var rows []menuEntry
		for _, c := range cs.List() {
			id := c.ID
			hint := ""
			if id == assigned {
				hint = "✓"
			}
			rows = append(rows, menuEntry{label: engine.ContainerName(c), hint: hint, swatch: containerColor(c.Color), bold: id == assigned, act: func() {
				_ = cs.Assign(site, id)
				if t.ctr.id != id {
					b.reopenInContainer(t, id)
				}
			}})
		}
		rows = append(rows, menuEntry{sep: true}, menuEntry{label: i18n.T("containers.any", "Any container (remove)"), disabled: assigned == "", act: func() { _ = cs.Assign(site, "") }})
		return rows
	}})
	return es
}

// containerColor is the paint of a container colour name.
func containerColor(name string) gfx.Solid { return groupColor(groupColorIndex(name)) }

// paintTabContainer draws t's container stripe across the top of its tab
// rectangle r.
func (b *Browser) paintTabContainer(p *painter, t *tab, r geom.Rect) {
	c, ok := b.tabContainer(t)
	if !ok {
		return
	}
	p.round(geom.RectXYWH(r.Min.X+4, r.Min.Y, r.W()-8, 3), 1.5, containerColor(c.Color))
}

// curContainer returns the container of the active tab.
func (b *Browser) curContainer() (profile.Container, bool) { return b.tabContainer(b.cur()) }

// paintContainerLabel draws the toolbar label of the active tab's
// container in r (the "Private" label's slot): a dot in its colour and
// its name.
func (b *Browser) paintContainerLabel(p *painter, r geom.Rect, c profile.Container) {
	col := containerColor(c.Color)
	p.round(r, r.H()/2, colSurface)
	p.round(geom.RectXYWH(r.Min.X+9, r.Min.Y+r.H()/2-5, 10, 10), 5, col)
	p.text(engine.ContainerName(c), r.Min.X+25, p.baseline(r.Min.Y, r.H()), r.W()-29, colText)
}
