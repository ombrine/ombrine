package download

import "time"

// Automatic downloads (Chromium's DownloadRequestLimiter): a page may
// start one download without a user gesture; after that, each download
// needs a new user activation of the page, or the user's permission to
// "download multiple files", asked once per site and remembered for the
// session (allow or block).

type limitDecision int

const (
	limitAllow limitDecision = iota
	limitAsk
	limitBlock
)

const (
	maxLimiterTabs  = 512
	maxLimiterSites = 512
)

type tabLimit struct {
	freeUsed bool      // the one download allowed without a gesture
	lastAct  time.Time // the user activation consumed by the last download
}

type limiter struct {
	tabs    map[any]*tabLimit
	sites   map[string]bool // origin -> the user's answer
	waiters map[string][]func(bool)
}

// check decides for a page-initiated download of tab (whose last user
// activation was at act) started by origin.
func (l *limiter) check(tab any, act time.Time, origin string) limitDecision {
	if allow, ok := l.sites[origin]; ok {
		if allow {
			return limitAllow
		}
		return limitBlock
	}
	if l.tabs == nil {
		l.tabs = map[any]*tabLimit{}
	}
	if tab == nil {
		return limitAsk
	}
	t := l.tabs[tab]
	if t == nil {
		if len(l.tabs) >= maxLimiterTabs {
			for k := range l.tabs {
				delete(l.tabs, k)
				break
			}
		}
		t = &tabLimit{}
		l.tabs[tab] = t
	}
	switch {
	case !act.IsZero() && act.After(t.lastAct):
		t.lastAct = act // one download per gesture
		t.freeUsed = true
		return limitAllow
	case !t.freeUsed:
		t.freeUsed = true
		return limitAllow
	}
	return limitAsk
}

// addWaiter queues reply for origin's permission prompt; it reports
// whether a prompt must be shown (none pending yet).
func (l *limiter) addWaiter(origin string, reply func(bool)) bool {
	if l.waiters == nil {
		l.waiters = map[string][]func(bool){}
	}
	ws := l.waiters[origin]
	if len(ws) >= maxLive {
		go reply(false)
		return false
	}
	l.waiters[origin] = append(ws, reply)
	return len(ws) == 0
}

// answer records the user's answer and returns the waiting replies.
func (l *limiter) answer(origin string, allow bool) []func(bool) {
	if l.sites == nil {
		l.sites = map[string]bool{}
	}
	if _, ok := l.sites[origin]; !ok && len(l.sites) >= maxLimiterSites {
		for k := range l.sites {
			delete(l.sites, k)
			break
		}
	}
	l.sites[origin] = allow
	ws := l.waiters[origin]
	delete(l.waiters, origin)
	return ws
}

func (l *limiter) forget(tab any) { delete(l.tabs, tab) }

// SiteDecision reports the session's automatic-download decision for an
// origin (ok=false: none).
func (m *Manager) SiteDecision(origin string) (allow, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	allow, ok = m.lim.sites[origin]
	return
}
