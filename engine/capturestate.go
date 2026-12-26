package engine

import (
	"sync"

	"browser/profile"
)

// Capture permission state as pages and the browser UI see it (owner:
// PERM-UI, with capture.go and permissions.go):
//
//   - PermissionStatus change events: webapi.PermissionWatcher; the
//     watchers of a page run after a prompt is decided, a stored decision
//     changes (any page of the same profile), or an "Allow this time"
//     grant goes away with its document.
//   - Revocation: a stored camera or microphone decision changed away
//     from "allow" (about:settings, the site-info popup) ends the running
//     captures of that kind for the top-level origin, as Chromium does,
//     and forgets the origin's "Allow this time" grants.
//   - Blocked state: CaptureState.CameraBlocked / MicrophoneBlocked say
//     that this page's request was refused by a block (stored or chosen),
//     for the address bar's "blocked" icon, until the top-level document
//     changes or the block is lifted.
//   - Autoplay: a document whose page captures the camera or microphone
//     for its top-level origin may start audio without a gesture
//     (webapi.CaptureActiveHost; Chromium's exception for capturing
//     pages).

// permPages are the pages to tell about stored decision changes: those
// with permission watchers or capture sessions.
var permPages struct {
	mu sync.Mutex
	m  map[*Page]struct{}
}

func trackPermPage(p *Page) {
	permPages.mu.Lock()
	if permPages.m == nil {
		permPages.m = map[*Page]struct{}{}
	}
	permPages.m[p] = struct{}{}
	permPages.mu.Unlock()
}

func untrackPermPage(p *Page) {
	permPages.mu.Lock()
	delete(permPages.m, p)
	permPages.mu.Unlock()
}

// mediaPermChanged tells the pages of store ps that topOrigin's decision
// for kinds changed; revoke ends their captures of those kinds.
func mediaPermChanged(ps *profile.PrefStore, topOrigin string, kinds [numPermFeatures]bool, revoke bool) {
	permPages.mu.Lock()
	pages := make([]*Page, 0, len(permPages.m))
	for p := range permPages.m {
		pages = append(pages, p)
	}
	permPages.mu.Unlock()
	for _, p := range pages {
		if p.prefStore() != ps {
			continue
		}
		p.post("permission", func() { p.capt.permChangedFor(p, topOrigin, kinds, revoke) })
	}
}

// permChangedFor applies a stored decision change on p's loop.
func (c *pageCapture) permChangedFor(p *Page, top string, kinds [numPermFeatures]bool, revoke bool) {
	if revoke {
		for d, dp := range c.docs {
			if d.topOrigin() != top {
				continue
			}
			for f := range kinds {
				if kinds[f] {
					dp.granted[f] = false
				}
			}
		}
		c.syncGrantDocs()
		c.stopKinds(p, func(s *captureSession) bool { return s.top == top }, kinds)
	}
	c.mu.Lock()
	ps := p.prefStore()
	for _, f := range []permFeature{featCamera, featMicrophone} {
		if kinds[f] && c.blocked[f] && c.blockedTop == top && MediaPermission(ps, top, f.String()) != profile.ToggleBlock {
			c.blocked[f] = false
		}
	}
	c.mu.Unlock()
	c.notify(p)
	c.permNotify(p)
}

// stopKinds ends the sources of the given kinds of the sessions matching
// match (the other sources of a session keep running).
func (c *pageCapture) stopKinds(p *Page, match func(s *captureSession) bool, kinds [numPermFeatures]bool) {
	type victim struct {
		s *captureSession
		i int
	}
	var stop []victim
	c.mu.Lock()
	for _, s := range c.sessions {
		if !match(s) || s.stopping {
			continue
		}
		for i, e := range s.ended {
			if !e && kinds[s.kinds[i]] {
				stop = append(stop, victim{s, i})
			}
		}
	}
	c.mu.Unlock()
	for _, v := range stop {
		safeStop(v.s.sources[v.i])
		c.sourceEnded(p, v.s, v.i)
	}
}

// permSub is a webapi.PermissionWatcher subscription.
type permSub struct {
	ds *docState
	fn func()
}

// maxPermSubs bounds the permission watchers of a page.
const maxPermSubs = 256

// WatchPermissions implements webapi.PermissionWatcher (loop goroutine).
func (h webHost) WatchPermissions(fn func()) (cancel func()) {
	ds := h.ds
	if ds == nil || fn == nil {
		return func() {}
	}
	p := ds.p
	c := &p.capt
	if len(c.permSubs) >= maxPermSubs {
		return func() {}
	}
	if c.permSubs == nil {
		c.permSubs = map[uint64]permSub{}
	}
	c.nextSub++
	id := c.nextSub
	c.permSubs[id] = permSub{ds: ds, fn: fn}
	trackPermPage(p)
	return func() { p.post("permission", func() { delete(c.permSubs, id) }) }
}

// permNotify runs the page's permission watchers (loop goroutine).
func (c *pageCapture) permNotify(p *Page) {
	for id, s := range c.permSubs {
		if !s.ds.current() {
			delete(c.permSubs, id)
			continue
		}
		p.safely("permission change", s.fn)
	}
}

// dropPermSubs forgets ds's watchers (document gone).
func (c *pageCapture) dropPermSubs(ds *docState) {
	for id, s := range c.permSubs {
		if s.ds == ds {
			delete(c.permSubs, id)
		}
	}
}

// noteBlocked records that a request of ds was refused by a block of
// kinds (loop goroutine).
func (c *pageCapture) noteBlocked(p *Page, ds *docState, kinds [numPermFeatures]bool) {
	top := ds.topOrigin()
	if top == "" {
		return
	}
	trackPermPage(p) // lifting the block reaches the page
	c.mu.Lock()
	if c.blockedTop != top {
		c.blocked = [numPermFeatures]bool{}
		c.blockedTop = top
	}
	for _, f := range []permFeature{featCamera, featMicrophone} {
		if kinds[f] {
			c.blocked[f] = true
		}
	}
	c.mu.Unlock()
	c.notify(p)
}

// clearBlocked drops the blocked state (the top-level document changed).
func (c *pageCapture) clearBlocked(p *Page) {
	c.mu.Lock()
	had := c.blockedTop != ""
	c.blocked, c.blockedTop = [numPermFeatures]bool{}, ""
	c.mu.Unlock()
	if had {
		c.notify(p)
	}
}

// CapturingMedia implements webapi.CaptureActiveHost: the page captures
// the camera or microphone for this document's top-level origin.
func (h webHost) CapturingMedia() bool {
	ds := h.ds
	if ds == nil {
		return false
	}
	top := ds.topOrigin()
	if top == "" {
		return false
	}
	c := &ds.p.capt
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range c.sessions {
		if s.top != top {
			continue
		}
		for i, e := range s.ended {
			if !e && (s.kinds[i] == featCamera || s.kinds[i] == featMicrophone) {
				return true
			}
		}
	}
	return false
}
