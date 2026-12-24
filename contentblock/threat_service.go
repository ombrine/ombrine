package contentblock

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"

	"browser/netload"
)

// Service side of the threat lists (threat.go): the compiled
// ThreatIndex of the enabled threat lists, the checks made for every
// request (decide), the hosts the user let through the warning page, and
// the status for the settings page.

// threatState is the Service's threat-list state (Service.threat).
type threatState struct {
	idx atomic.Pointer[ThreatIndex]

	mu       sync.Mutex
	fp       string // fingerprint of the built index
	building bool
	again    bool
	// bypass holds the keys of the entries the user went past the
	// warning page for (AllowThreat); copied on write, read without the
	// lock by every request.
	bypass  atomic.Pointer[map[uint64]bool]
	stats   map[string]ThreatListStats
	builtCh chan struct{} // closed and replaced after every build (tests)
}

// maxThreatBypass bounds AllowThreat's set (cleared when full).
const maxThreatBypass = 1000

// enabledThreatLists returns the enabled threat lists of p.
func enabledThreatLists(p *Policy) []string {
	var out []string
	for _, id := range p.Lists {
		if IsThreatList(id) {
			out = append(out, id)
		}
	}
	return out
}

// haveThreatData reports whether an enabled threat list has data.
func (s *Service) haveThreatData() bool {
	ids := enabledThreatLists(s.pol.Load())
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if m := s.meta[id]; m != nil && m.SHA != "" || s.mem[id] != nil {
			return true
		}
	}
	return false
}

// threatFingerprint identifies the inputs of the threat index.
func (s *Service) threatFingerprint(ids []string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var b strings.Builder
	for _, id := range ids {
		b.WriteString(id)
		b.WriteByte(':')
		if m := s.meta[id]; m != nil {
			b.WriteString(m.SHA)
		}
		if t := s.mem[id]; t != nil {
			sum := sha256.Sum256(t)
			b.WriteString("+" + hex.EncodeToString(sum[:8]))
		}
		b.WriteByte('|')
	}
	return b.String()
}

// rebuildThreats compiles the enabled threat lists into a new index (one
// build at a time; a request during a build runs another after it).
func (s *Service) rebuildThreats() {
	t := &s.threat
	t.mu.Lock()
	if t.building {
		t.again = true
		t.mu.Unlock()
		return
	}
	t.building = true
	t.mu.Unlock()
	for {
		s.buildThreatsOnce()
		t.mu.Lock()
		if !t.again {
			t.building = false
			if t.builtCh != nil {
				close(t.builtCh)
				t.builtCh = nil
			}
			t.mu.Unlock()
			return
		}
		t.again = false
		t.mu.Unlock()
	}
}

func (s *Service) buildThreatsOnce() {
	ids := enabledThreatLists(s.pol.Load())
	fp := s.threatFingerprint(ids)
	t := &s.threat
	t.mu.Lock()
	same := fp == t.fp && (t.idx.Load() != nil || len(ids) == 0)
	t.mu.Unlock()
	if same {
		return
	}
	if len(ids) == 0 {
		t.idx.Store(nil)
		t.mu.Lock()
		t.fp, t.stats = fp, nil
		t.mu.Unlock()
		return
	}
	b := NewThreatBuilder()
	stats := map[string]ThreatListStats{}
	for _, id := range ids {
		info, _ := LookupList(id)
		text := s.readList(id)
		if text == nil {
			continue
		}
		st := b.AddList(id, info.Threat, text)
		stats[id] = st
		s.mu.Lock()
		if m := s.meta[id]; m != nil {
			m.Network, m.Cosmetic, m.Ignored = st.Entries(), 0, st.Ignored+st.Broad
			if st.Title != "" {
				m.Title = truncate(st.Title, 128)
			}
			if st.ExpiresHours > 0 {
				m.Expires = st.ExpiresHours
			}
		}
		s.mu.Unlock()
	}
	ix := b.Build()
	t.idx.Store(ix)
	t.mu.Lock()
	t.fp, t.stats = fp, stats
	t.mu.Unlock()
	s.mu.Lock()
	s.saveMetaLocked()
	s.mu.Unlock()
}

// waitThreats returns a channel closed after the next completed threat
// build (tests).
func (s *Service) waitThreats() <-chan struct{} {
	t := &s.threat
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.builtCh == nil {
		t.builtCh = make(chan struct{})
	}
	return t.builtCh
}

// ThreatIndex returns the current threat index (nil if no threat list
// is enabled and loaded).
func (s *Service) ThreatIndex() *ThreatIndex { return s.threat.idx.Load() }

// ThreatFor returns the threat list entry matching a top-level
// navigation to u, ignoring AllowThreat (downloads, the site
// information popup).
func (s *Service) ThreatFor(u *url.URL) (ThreatMatch, bool) {
	return s.threatMatch(u, nil)
}

// ThreatWarning returns the threat list entry that stops a top-level
// navigation to u: ThreatFor without the entries the user went past the
// warning page for (the warning page itself).
func (s *Service) ThreatWarning(u *url.URL) (ThreatMatch, bool) {
	return s.threatMatch(u, s.threatSkip())
}

func (s *Service) threatMatch(u *url.URL, skip map[uint64]bool) (ThreatMatch, bool) {
	if u == nil {
		return ThreatMatch{}, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "ws", "wss":
	default:
		return ThreatMatch{}, false
	}
	return s.threat.idx.Load().matchURLValue(u, true, skip)
}

// matchURLValue matches a parsed URL.
func (ix *ThreatIndex) matchURLValue(u *url.URL, doc bool, skip map[uint64]bool) (ThreatMatch, bool) {
	if ix.Empty() {
		return ThreatMatch{}, false
	}
	return ix.matchParts(u.Hostname(), u.Port(), u.EscapedPath(), u.RawQuery, doc, skip)
}

// threatSkip returns the keys of the entries let through (nil: none).
func (s *Service) threatSkip() map[uint64]bool {
	if m := s.threat.bypass.Load(); m != nil {
		return *m
	}
	return nil
}

// AllowThreat lets the threat list entry that stops a navigation to u
// through for the rest of the session (the warning page's "continue
// anyway"): a host entry lets the listed host and its subdomains
// through, a host+path entry only the URLs it covers, so other listed
// pages of a shared host still warn. Downloads stay blocked. When
// another entry matches u too, the next navigation warns about that
// one.
func (s *Service) AllowThreat(u *url.URL) {
	m, ok := s.ThreatWarning(u)
	if !ok {
		return
	}
	t := &s.threat
	t.mu.Lock()
	defer t.mu.Unlock()
	old := t.bypass.Load()
	next := map[uint64]bool{}
	if old != nil && len(*old) < maxThreatBypass {
		for k := range *old {
			next[k] = true
		}
	}
	next[m.key] = true
	t.bypass.Store(&next)
}

// threatBlock is decide's threat check of a request to target: it
// reports whether the request must fail, after logging and counting it
// for pg (nil for top-level navigations). typ is the filter request
// type; download marks netload download requests. (The normalized host
// decide passes is not needed: the index normalizes.)
func (s *Service) threatBlock(pg *Page, req *netload.Request, target *url.URL, _ string, typ ReqType, kind netload.BlockKind) bool {
	ix := s.threat.idx.Load()
	if ix.Empty() {
		return false
	}
	// $doc entries cover what shows a page: navigations, frames and
	// downloads; downloads ignore AllowThreat
	doc := typ == TypeDocument || typ == TypeSubdocument || req.Download
	var skip map[uint64]bool
	if !req.Download {
		skip = s.threatSkip()
	}
	m, ok := ix.matchURLValue(target, doc, skip)
	if !ok {
		return false
	}
	if pg != nil && kind != netload.BlockPreconnect {
		pg.blocked.Add(1)
		s.total.Add(1)
		if pg.id != 0 {
			pg.record(LogEntry{URL: target.String(), Type: typ, Action: ActionBlocked,
				Rule: "(" + m.Category.String() + " site)", List: m.List})
		}
		pg.notifyBlocked()
	}
	return true
}

// ThreatStatus is the threat lists' state for the settings page.
type ThreatStatus struct {
	Index ThreatIndexStats
	Lists map[string]ThreatListStats // the last build's per-list figures
}

// ThreatStatus returns the current threat-list state.
func (s *Service) ThreatStatus() ThreatStatus {
	st := ThreatStatus{Index: s.threat.idx.Load().Stats()}
	t := &s.threat
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.stats) > 0 {
		st.Lists = make(map[string]ThreatListStats, len(t.stats))
		for k, v := range t.stats {
			st.Lists[k] = v
		}
	}
	return st
}

// shareThreats makes a private window's blocker s use the regular
// profile's compiled threat index when both enable the same threat
// lists (the same files, or the regular profile's memory-only copies p
// cannot read).
func (s *Service) shareThreats(reg *Service) {
	ids := enabledThreatLists(s.pol.Load())
	ix := reg.threat.idx.Load()
	if ix == nil || len(ids) == 0 || strings.Join(ids, ",") != strings.Join(enabledThreatLists(reg.pol.Load()), ",") {
		return
	}
	fp := s.threatFingerprint(ids)
	s.threat.mu.Lock()
	s.threat.fp = fp
	s.threat.idx.Store(ix)
	s.threat.mu.Unlock()
}

// startThreats builds the threat index in the background when an
// enabled threat list has data (New), tracked for Close.
func (s *Service) startThreats() {
	if s.threat.idx.Load() == nil && s.haveThreatData() {
		s.bg.Add(1)
		go func() {
			defer s.bg.Done()
			s.rebuildThreats()
		}()
	}
}
