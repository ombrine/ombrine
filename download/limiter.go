package download

import (
	"strconv"
	"time"
)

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
	sites   map[string]bool // origin (or a tab's own key) -> the user's answer
	waiters map[string][]func(bool)
	tabIDs  map[any]int64 // tab -> its own permission key (tabKey)
	nextTab int64
}

// noTabKey is the key of page-initiated downloads with neither a web
// origin nor a tab: always asked, the answer is never kept.
const noTabKey = "\x00tab:none"

// tabKey returns the permission key private to tab, for downloads whose
// initiator and top level have no web origin (limiterKey): the answer
// lasts as long as the tab (ForgetTab) and covers nothing else.
func (l *limiter) tabKey(tab any) string {
	if tab == nil {
		return noTabKey
	}
	if l.tabIDs == nil {
		l.tabIDs = map[any]int64{}
	}
	id, ok := l.tabIDs[tab]
	if !ok {
		if len(l.tabIDs) >= maxLimiterTabs {
			for k, old := range l.tabIDs {
				delete(l.tabIDs, k)
				delete(l.sites, tabKeyString(old))
				break
			}
		}
		l.nextTab++
		id = l.nextTab
		l.tabIDs[tab] = id
	}
	return tabKeyString(id)
}

func tabKeyString(id int64) string {
	return "\x00tab:" + strconv.FormatInt(id, 10)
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
	if origin != noTabKey {
		l.sites[origin] = allow
	}
	ws := l.waiters[origin]
	delete(l.waiters, origin)
	return ws
}

func (l *limiter) forget(tab any) {
	delete(l.tabs, tab)
	if id, ok := l.tabIDs[tab]; ok {
		delete(l.sites, tabKeyString(id))
		delete(l.tabIDs, tab)
	}
}

// SiteDecision reports the session's automatic-download decision for an
// origin (ok=false: none).
func (m *Manager) SiteDecision(origin string) (allow, ok bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	allow, ok = m.lim.sites[origin]
	return
}
