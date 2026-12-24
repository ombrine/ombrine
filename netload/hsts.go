package netload

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"io"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// HSTS limits.
const (
	// MaxHSTSAge caps a max-age directive (one year, like Chromium).
	MaxHSTSAge = 365 * 24 * time.Hour
	// DefaultMaxHSTSEntries bounds the dynamic HSTS store.
	DefaultMaxHSTSEntries = 10000
	// maxHSTSPerSite bounds the dynamic entries of one registrable domain
	// (an includeSubDomains entry of the domain covers any number of hosts).
	maxHSTSPerSite  = 64
	maxSTSHeaderLen = 1024
)

// The built-in preload list: Chromium's HSTS preload list (the
// force-https entries of net/http/transport_security_state_static.json,
// BSD-3-Clause, the Chromium Authors; see THIRD_PARTY_NOTICES.md) plus
// Ombrine's own additions (hsts_preload.txt). hstsgen merges them into
// hsts_preload.gz: one host per line, sorted by byte order, followed by
// " exact" when the entry does not cover subdomains. It is inflated on
// first use (about 1.5 MB, no pointers for the garbage collector to scan)
// and binary-searched in place, so a lookup allocates nothing.
//
// To refresh it, update the revision below and run `go generate ./netload`.
//
//go:generate go run ./internal/hstsgen -in https://chromium.googlesource.com/chromium/src/+/1fad90b6937e4cdab096e8bb9fc93f425771a590/net/http/transport_security_state_static.json?format=TEXT -curated hsts_preload.txt -out hsts_preload.gz -comment "Chromium HSTS preload list 1fad90b6937e (2026-12-14) and Ombrine additions"

//go:embed hsts_preload.gz
var hstsPreloadGz []byte

// maxHSTSPreloadText bounds the inflated list.
const maxHSTSPreloadText = 16 << 20

// hstsTable is the inflated preload list.
type hstsTable struct {
	data string // sorted lines, each ending in '\n'
	n    int    // lines
}

var hstsPreload = sync.OnceValue(func() *hstsTable { return inflateHSTSPreload(hstsPreloadGz) })

// inflateHSTSPreload inflates and checks a list in hstsgen's format. A
// list that is corrupt, unsorted or too large yields an empty table (the
// tests keep the embedded one valid).
func inflateHSTSPreload(gz []byte) *hstsTable {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return &hstsTable{}
	}
	b, err := io.ReadAll(io.LimitReader(zr, maxHSTSPreloadText+1))
	if err != nil || len(b) > maxHSTSPreloadText || len(b) > 0 && b[len(b)-1] != '\n' {
		return &hstsTable{}
	}
	t := &hstsTable{data: string(b)}
	prev := ""
	for rest := t.data; rest != ""; {
		i := strings.IndexByte(rest, '\n')
		name, _ := splitHSTSLine(rest[:i])
		if name == "" || name <= prev {
			return &hstsTable{}
		}
		prev = name
		rest = rest[i+1:]
		t.n++
	}
	return t
}

// splitHSTSLine splits a list line into its host and include_subdomains
// flag.
func splitHSTSLine(line string) (name string, sub bool) {
	if n, ok := strings.CutSuffix(line, " exact"); ok {
		return n, false
	}
	return line, true
}

// lookup finds host's entry by binary search over the sorted lines
// (byte offsets; no index is kept).
func (t *hstsTable) lookup(host string) (found, sub bool) {
	d := t.data
	lo, hi := 0, len(d) // line starts
	for lo < hi {
		mid := lo + (hi-lo)/2
		start := lo
		if i := strings.LastIndexByte(d[lo:mid], '\n'); i >= 0 {
			start = lo + i + 1
		}
		end := len(d)
		if i := strings.IndexByte(d[start:], '\n'); i >= 0 {
			end = start + i
		}
		name, s := splitHSTSLine(d[start:end])
		switch c := strings.Compare(name, host); {
		case c == 0:
			return true, s
		case c < 0:
			lo = end + 1
		default:
			hi = start
		}
	}
	return false, false
}

// IsHSTSPreloaded reports whether host is covered by the built-in preload
// list, as an exact entry or a superdomain with include_subdomains. The
// list is compiled in and changes with each release: nothing refreshes
// it at run time.
func IsHSTSPreloaded(host string) bool {
	host = normalizeHSTSHost(host)
	if host == "" || isIPHost(host) {
		return false
	}
	t := hstsPreload()
	first := true
	for h := host; h != ""; h = parentDomain(h) {
		if ok, sub := t.lookup(h); ok && (first || sub) {
			return true
		}
		first = false
	}
	return false
}

// HSTSPreloadBuiltinLen is the number of hosts of the built-in list.
func HSTSPreloadBuiltinLen() int { return hstsPreload().n }

// HSTSEntry is a dynamic (header-learned) HSTS policy (RFC 6797).
type HSTSEntry struct {
	Host              string    `json:"host"`
	IncludeSubdomains bool      `json:"includeSubdomains,omitempty"`
	Expires           time.Time `json:"expires"`
}

// HSTS is an HTTP Strict Transport Security store: the built-in preload
// list plus entries learned from Strict-Transport-Security headers
// received over verified https connections. The zero value is usable.
// It is goroutine-safe.
type HSTS struct {
	// DisablePreload ignores the built-in preload list.
	DisablePreload bool
	// MaxEntries bounds the dynamic entries (default 10000).
	MaxEntries int
	// OnChange, if set, is called (outside internal locks, possibly from
	// several goroutines) after the dynamic entries changed, e.g. to
	// persist them.
	OnChange func()

	mu   sync.Mutex
	dyn  map[string]HSTSEntry
	site map[string]map[string]struct{} // registrable domain -> hosts in dyn
	// bySize groups the registrable domains of site by their entry count
	// (index: count, at most maxHSTSPerSite+1), for eviction.
	bySize    []map[string]struct{}
	lastSweep time.Time // last purge of expired entries (enforceLimitLocked)
	now       func() time.Time
}

// resizeLocked moves reg from the size group from to to.
func (h *HSTS) resizeLocked(reg string, from, to int) {
	if from > 0 && from < len(h.bySize) {
		delete(h.bySize[from], reg)
	}
	if to > 0 {
		for len(h.bySize) <= to {
			h.bySize = append(h.bySize, map[string]struct{}{})
		}
		h.bySize[to][reg] = struct{}{}
	}
}

// putLocked adds or replaces the entry of e.Host.
func (h *HSTS) putLocked(e HSTSEntry) {
	if h.dyn == nil {
		h.dyn = map[string]HSTSEntry{}
	}
	if h.site == nil {
		h.site = map[string]map[string]struct{}{}
	}
	h.dyn[e.Host] = e
	reg := registrableDomain(e.Host)
	hosts := h.site[reg]
	if hosts == nil {
		hosts = map[string]struct{}{}
		h.site[reg] = hosts
	}
	if _, ok := hosts[e.Host]; !ok {
		hosts[e.Host] = struct{}{}
		h.resizeLocked(reg, len(hosts)-1, len(hosts))
	}
}

// delLocked removes the entry of host, if any.
func (h *HSTS) delLocked(host string) bool {
	if _, ok := h.dyn[host]; !ok {
		return false
	}
	delete(h.dyn, host)
	reg := registrableDomain(host)
	if hosts := h.site[reg]; hosts != nil {
		if _, ok := hosts[host]; ok {
			delete(hosts, host)
			h.resizeLocked(reg, len(hosts)+1, len(hosts))
		}
		if len(hosts) == 0 {
			delete(h.site, reg)
		}
	}
	return true
}

// NewHSTS returns an empty store using the built-in preload list.
func NewHSTS() *HSTS { return &HSTS{} }

func (h *HSTS) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func normalizeHSTSHost(host string) string {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	if strings.HasPrefix(host, "[") || strings.IndexByte(host, ':') >= 0 {
		return "" // IPv6 literal
	}
	return host
}

func parentDomain(h string) string {
	if i := strings.IndexByte(h, '.'); i >= 0 {
		return h[i+1:]
	}
	return ""
}

// parseSTS parses a Strict-Transport-Security header value (RFC 6797
// section 6.1). ok is false if the header is invalid and must be ignored.
func parseSTS(v string) (maxAge time.Duration, includeSub, ok bool) {
	if len(v) > maxSTSHeaderLen {
		return 0, false, false
	}
	seen := map[string]bool{}
	haveMaxAge := false
	for _, d := range splitSTSDirectives(v) {
		d = trimHTTPWhitespace(d)
		if d == "" {
			continue
		}
		name, val, hasVal := strings.Cut(d, "=")
		name = strings.ToLower(trimHTTPWhitespace(name))
		if !isToken(name) {
			return 0, false, false
		}
		if seen[name] {
			return 0, false, false // a directive may appear only once
		}
		seen[name] = true
		val = trimHTTPWhitespace(val)
		if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
			val = strings.ReplaceAll(val[1:len(val)-1], `\`, "")
		}
		switch name {
		case "max-age":
			if !hasVal || val == "" || strings.Trim(val, "0123456789") != "" {
				return 0, false, false
			}
			n, err := strconv.ParseUint(val, 10, 64)
			if err != nil || n > uint64(MaxHSTSAge/time.Second) {
				n = uint64(MaxHSTSAge / time.Second)
			}
			maxAge = time.Duration(n) * time.Second
			haveMaxAge = true
		case "includesubdomains":
			if hasVal {
				return 0, false, false
			}
			includeSub = true
		}
	}
	if !haveMaxAge {
		return 0, false, false
	}
	return maxAge, includeSub, true
}

// splitSTSDirectives splits on ';' outside quoted strings.
func splitSTSDirectives(v string) []string {
	var out []string
	start, inQuote := 0, false
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '"':
			inQuote = !inQuote
		case c == '\\' && inQuote:
			i++
		case c == ';' && !inQuote:
			out = append(out, v[start:i])
			start = i + 1
		}
	}
	return append(out, v[start:])
}

// ProcessHeader applies Strict-Transport-Security header values received
// in a response from u. Callers must only pass headers of responses that
// arrived over https without certificate errors; values for http URLs and
// IP-address hosts are ignored. Only the first header is considered.
// It reports whether the store changed.
func (h *HSTS) ProcessHeader(u *url.URL, values []string) bool {
	if u == nil || len(values) == 0 || !strings.EqualFold(u.Scheme, "https") {
		return false
	}
	host := normalizeHSTSHost(u.Hostname())
	if host == "" || isIPHost(host) {
		return false
	}
	maxAge, sub, ok := parseSTS(values[0])
	if !ok {
		return false
	}
	now := h.clock()
	h.mu.Lock()
	changed := false
	if maxAge == 0 {
		changed = h.delLocked(host)
	} else {
		old, had := h.dyn[host]
		e := HSTSEntry{Host: host, IncludeSubdomains: sub, Expires: now.Add(maxAge)}
		h.putLocked(e)
		// Refreshing an unchanged policy by less than a minute is not
		// worth a store write.
		changed = !had || old.IncludeSubdomains != sub || e.Expires.Sub(old.Expires) > time.Minute
		h.enforceSiteLimitLocked(registrableDomain(host), host)
		h.enforceLimitLocked(now)
	}
	h.mu.Unlock()
	if changed && h.OnChange != nil {
		h.OnChange()
	}
	return changed
}

// enforceSiteLimitLocked keeps at most maxHSTSPerSite entries of
// registrable domain reg, evicting the soonest expiring other than keep
// (the entry just learned).
func (h *HSTS) enforceSiteLimitLocked(reg, keep string) {
	for len(h.site[reg]) > maxHSTSPerSite {
		victim := h.soonestLocked(h.site[reg], keep)
		if victim == "" {
			return
		}
		h.delLocked(victim)
	}
}

// soonestLocked returns the host of hosts whose entry expires first,
// skipping keep.
func (h *HSTS) soonestLocked(hosts map[string]struct{}, keep string) string {
	var victim string
	var soonest time.Time
	for k := range hosts {
		if k == keep {
			continue
		}
		if e := h.dyn[k]; victim == "" || e.Expires.Before(soonest) {
			victim, soonest = k, e.Expires
		}
	}
	return victim
}

// enforceLimitLocked bounds the store: expired entries go first (swept at
// most once a minute), then the soonest expiring entry of a registrable
// domain holding the most entries. Plain "soonest expiry" order let one
// attacker domain with many long-lived entries (one wildcard certificate)
// flush the policies of every other site.
func (h *HSTS) enforceLimitLocked(now time.Time) {
	limit := h.MaxEntries
	if limit <= 0 {
		limit = DefaultMaxHSTSEntries
	}
	if len(h.dyn) <= limit {
		return
	}
	if now.Sub(h.lastSweep) >= time.Minute || now.Before(h.lastSweep) {
		h.lastSweep = now
		for k, e := range h.dyn {
			if !e.Expires.After(now) {
				h.delLocked(k)
			}
		}
	}
	for len(h.dyn) > limit {
		var big map[string]struct{}
		for n := len(h.bySize) - 1; n > 0 && big == nil; n-- {
			for reg := range h.bySize[n] {
				big = h.site[reg]
				break
			}
		}
		victim := h.soonestLocked(big, "")
		if victim == "" {
			return
		}
		h.delLocked(victim)
	}
}

// ShouldUpgrade reports whether requests to host must use https (RFC 6797
// section 8.2 "Known HSTS Host" matching against the dynamic entries and
// the preload list).
func (h *HSTS) ShouldUpgrade(host string) bool {
	host = normalizeHSTSHost(host)
	if host == "" || isIPHost(host) {
		return false
	}
	if !h.DisablePreload && IsHSTSPreloaded(host) {
		return true
	}
	now := h.clock()
	h.mu.Lock()
	defer h.mu.Unlock()
	first := true
	for d := host; d != ""; d = parentDomain(d) {
		if e, ok := h.dyn[d]; ok {
			if !e.Expires.After(now) {
				h.delLocked(d)
			} else if first || e.IncludeSubdomains {
				return true
			}
		}
		first = false
	}
	return false
}

// Upgrade returns the https (or wss) form of u if u is an http (ws) URL
// of a known HSTS host.
func (h *HSTS) Upgrade(u *url.URL) (*url.URL, bool) {
	if u == nil {
		return u, false
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
	default:
		return u, false
	}
	if !h.ShouldUpgrade(u.Hostname()) {
		return u, false
	}
	return upgradeToSecure(u), true
}

// upgradeToSecure rewrites http→https and ws→wss; an explicit port 80
// becomes the default port, other ports are kept (RFC 6797 section 8.3).
func upgradeToSecure(u *url.URL) *url.URL {
	c := *u
	switch strings.ToLower(c.Scheme) {
	case "http":
		c.Scheme = "https"
	case "ws":
		c.Scheme = "wss"
	default:
		return &c
	}
	if c.Port() == "80" {
		c.Host = strings.TrimSuffix(c.Host, ":80")
	}
	return &c
}

// Entries returns the unexpired dynamic entries, sorted by host.
func (h *HSTS) Entries() []HSTSEntry {
	now := h.clock()
	h.mu.Lock()
	out := make([]HSTSEntry, 0, len(h.dyn))
	for _, e := range h.dyn {
		if e.Expires.After(now) {
			out = append(out, e)
		}
	}
	h.mu.Unlock()
	sort.Slice(out, func(a, b int) bool { return out[a].Host < out[b].Host })
	return out
}

// Import adds previously saved entries (e.g. from a profile) without
// calling OnChange. Expired, IP-address and malformed entries are
// dropped; expiry is capped at MaxHSTSAge from now.
func (h *HSTS) Import(entries []HSTSEntry) {
	now := h.clock()
	h.mu.Lock()
	defer h.mu.Unlock()
	touched := map[string]bool{}
	for _, e := range entries {
		host := normalizeHSTSHost(e.Host)
		if host == "" || isIPHost(host) || len(host) > 253 || strings.ContainsAny(host, "/ \t\r\n:@") || !e.Expires.After(now) {
			continue
		}
		if e.Expires.After(now.Add(MaxHSTSAge)) {
			e.Expires = now.Add(MaxHSTSAge)
		}
		e.Host = host
		h.putLocked(e)
		touched[registrableDomain(host)] = true
	}
	for reg := range touched {
		h.enforceSiteLimitLocked(reg, "")
	}
	h.enforceLimitLocked(now)
}

// Delete removes the dynamic entry for host (preloaded hosts stay).
func (h *HSTS) Delete(host string) {
	host = normalizeHSTSHost(host)
	h.mu.Lock()
	had := h.delLocked(host)
	h.mu.Unlock()
	if had && h.OnChange != nil {
		h.OnChange()
	}
}

// Clear removes all dynamic entries.
func (h *HSTS) Clear() {
	h.mu.Lock()
	had := len(h.dyn) > 0
	h.dyn, h.site, h.bySize = nil, nil, nil
	h.mu.Unlock()
	if had && h.OnChange != nil {
		h.OnChange()
	}
}
