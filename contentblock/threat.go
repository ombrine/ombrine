package contentblock

import (
	"bytes"
	"net/netip"
	"slices"
	"strings"

	"golang.org/x/net/publicsuffix"

	"browser/internal/whatwgurl"
)

// Phishing and malware protection ("threat lists").
//
// Threat lists are catalog entries with a Threat category (lists.go).
// They are downloaded and updated like the other lists, but they are not
// compiled into the filter Engine: their entries go into a ThreatIndex,
// a compact set of 64-bit hashes of host names (a listed host covers its
// subdomains) and of host+path prefixes (`||host/path^`). Every check is
// local: no address the user visits is sent anywhere.
//
// A match blocks top-level navigations (the engine shows a "Deceptive
// site ahead" / "Dangerous site" warning instead), frames, downloads,
// and, for entries that are not `$doc`-only, every request to the host.
// Threat lists apply whatever the content-blocking switches say
// (globally or per site): they are about safety, not ads. The warning's
// "continue anyway" lets the matched entry through for the rest of the
// session (AllowThreat: a listed host, or only the listed pages of a
// host+path entry), except for downloads.
//
// Parsing is line based and bounded (MaxThreatListBytes, maxThreatLine,
// MaxThreatEntries); it accepts plain host names, hosts-file lines
// ("0.0.0.0 host"), plain "host/path" lines and the simple adblock forms
// `||host^`, `||host/path^` and `|https://host/path` with no options or
// only $doc, $document, $all, $important. Anything else (wildcards,
// regular expressions, type or domain options, exceptions, cosmetic
// rules) is skipped. Entries that would block a whole popular site
// (a popular registrable domain or one of its subdomains, see
// popular.go) or a public suffix are dropped as too broad: lists built
// from user reports sometimes list docs.google.com or sites.google.com
// for a phishing form hosted there.

// ThreatCategory is what a threat list warns about.
type ThreatCategory uint8

const (
	ThreatNone      ThreatCategory = iota
	ThreatDeceptive                // phishing, scams, fake software
	ThreatMalware                  // sites distributing malware
)

func (c ThreatCategory) String() string {
	switch c {
	case ThreatDeceptive:
		return "deceptive"
	case ThreatMalware:
		return "malware"
	}
	return ""
}

// Limits on threat list input.
const (
	MaxThreatListBytes = 32 << 20  // one threat list
	MaxThreatEntries   = 2_000_000 // host plus URL entries of one index
	maxThreatLine      = 2048      // longer lines are skipped
	maxThreatLists     = 64        // threat lists in one index
	maxThreatSuffixes  = 16        // host suffixes checked per request
	maxThreatCuts      = 64        // URL prefixes checked per listed host
	maxThreatURLBytes  = 4096      // URL bytes hashed per listed host
)

// ThreatListStats describes one parsed threat list.
type ThreatListStats struct {
	Hosts, URLs  int // entries kept
	Broad        int // entries dropped as too broad (popular sites, public suffixes)
	Ignored      int // lines skipped (unsupported or invalid)
	Title        string
	ExpiresHours int
	Truncated    bool // larger than MaxThreatListBytes, or MaxThreatEntries reached
}

// Entries returns the number of entries kept.
func (s ThreatListStats) Entries() int { return s.Hosts + s.URLs }

// ThreatMatch is a threat list entry matching a URL.
type ThreatMatch struct {
	Category ThreatCategory
	List     string // list ID
	Host     string // the request host (normalized)
	URL      bool   // a host+path entry matched (not the whole host)
	DocOnly  bool   // the entry blocks navigations only ($doc)
	key      uint64 // the entry's key (AllowThreat)
}

// value bits of an index entry
const (
	tvListMask uint16 = 0xff
	tvDocOnly  uint16 = 1 << 8
	tvHost     uint16 = 1 << 9  // hosts set: a host entry (list and scope bits apply)
	tvHasURLs  uint16 = 1 << 10 // hosts set: the host has host+path entries
)

type threatEntry struct {
	key uint64
	val uint16
}

// ThreatIndex is the compiled set of threat list entries. Immutable;
// goroutine-safe.
type ThreatIndex struct {
	hosts hashSet // host entries, and the hosts that have host+path entries
	urls  hashSet // host+path entries
	lists []threatListRef
}

type threatListRef struct {
	id  string
	cat ThreatCategory
}

// ThreatBuilder collects threat lists into a ThreatIndex.
type ThreatBuilder struct {
	hosts, urls []threatEntry
	lists       []threatListRef
	total       int
	// nonPopular skips the popular-site guard (tests).
	nonPopular bool
}

// NewThreatBuilder returns an empty builder.
func NewThreatBuilder() *ThreatBuilder { return &ThreatBuilder{} }

// AddList parses a threat list of category cat. It never fails: invalid
// and unsupported lines are counted and skipped.
func (b *ThreatBuilder) AddList(id string, cat ThreatCategory, text []byte) ThreatListStats {
	var st ThreatListStats
	if len(b.lists) >= maxThreatLists {
		st.Truncated = true
		return st
	}
	li := uint16(len(b.lists))
	b.lists = append(b.lists, threatListRef{id: id, cat: cat})
	if len(text) > MaxThreatListBytes {
		text, st.Truncated = text[:MaxThreatListBytes], true
	}
	header := true
	for n := 0; len(text) > 0; n++ {
		var line []byte
		if i := bytes.IndexByte(text, '\n'); i >= 0 {
			line, text = text[:i], text[i+1:]
		} else {
			line, text = text, nil
		}
		if len(line) > maxThreatLine {
			st.Ignored++
			continue
		}
		line = bytes.TrimSpace(line)
		if len(line) == 0 {
			continue
		}
		switch line[0] {
		case '!', '#':
			if header && n < 64 && !bytes.Contains(line, []byte("##")) {
				var ls ListStats
				ls.Title, ls.ExpiresHours = st.Title, st.ExpiresHours
				parseHeader("!"+strings.TrimLeft(string(line), "!# "), &ls)
				st.Title, st.ExpiresHours = ls.Title, ls.ExpiresHours
				continue
			}
			if line[0] == '!' || len(line) < 2 || line[1] != '#' {
				continue // comment
			}
		case '[':
			if bytes.IndexByte(line, ':') < 0 {
				continue // [Adblock Plus 2.0] (not an IPv6 address)
			}
		}
		header = false
		if b.total >= MaxThreatEntries {
			st.Truncated = true
			break
		}
		b.addLine(line, li, &st)
	}
	return st
}

// addLine parses one non-comment line.
func (b *ThreatBuilder) addLine(line []byte, li uint16, st *ThreatListStats) {
	s := string(line)
	if strings.HasPrefix(s, "@@") {
		st.Ignored++ // exceptions
		return
	}
	if i := strings.IndexByte(s, '#'); i >= 0 && i+1 < len(s) {
		switch s[i+1] {
		case '#', '@', '?', '$', '%':
			st.Ignored++ // cosmetic rules, scriptlets
			return
		}
	}
	// hosts-file lines: "0.0.0.0 a.example b.example  # comment"
	sp := strings.IndexAny(s, " \t")
	if c := s[0]; (c >= '0' && c <= '9' || c == ':') && sp > 0 {
		if f := strings.Fields(s); len(f) >= 2 && isSinkAddress(f[0]) {
			b.addHostsLine(f[1:], li, st)
			return
		}
	}
	if i := sp; i >= 0 {
		if c := strings.TrimSpace(s[i:]); c != "" && c[0] == '#' {
			s = s[:i] // "host # comment"
		} else {
			st.Ignored++
			return
		}
	}
	var val uint16
	if i := strings.LastIndexByte(s, '$'); i >= 0 {
		var ok bool
		if val, ok = threatOptions(s[i+1:]); !ok {
			st.Ignored++
			return
		}
		s = s[:i]
	}
	switch {
	case strings.HasPrefix(s, "||"):
		s = s[2:]
	case strings.HasPrefix(s, "|"):
		s = s[1:]
		if strings.HasSuffix(s, "|") {
			s = s[:len(s)-1]
		}
		switch {
		case hasPrefixFold(s, "https://"):
			s = s[8:]
		case hasPrefixFold(s, "http://"):
			s = s[7:]
		default:
			st.Ignored++
			return
		}
	default:
		switch {
		case hasPrefixFold(s, "https://"):
			s = s[8:]
		case hasPrefixFold(s, "http://"):
			s = s[7:]
		}
	}
	s = strings.TrimSuffix(s, "^")
	if s == "" || strings.ContainsAny(s, "*^|\\ ") || strings.HasPrefix(s, "/") {
		st.Ignored++ // wildcards, separators inside, regular expressions
		return
	}
	// split host[:port] from the path
	hostPart, rest := s, ""
	if i := strings.IndexAny(s, "/?#"); i >= 0 {
		hostPart, rest = s[:i], s[i:]
	}
	port := ""
	if strings.HasPrefix(hostPart, "[") {
		if j := strings.IndexByte(hostPart, ']'); j > 0 {
			hostPart, port = hostPart[1:j], strings.TrimPrefix(hostPart[j+1:], ":")
		}
	} else if j := strings.LastIndexByte(hostPart, ':'); j >= 0 && strings.Count(hostPart, ":") == 1 {
		hostPart, port = hostPart[:j], hostPart[j+1:]
	}
	if port != "" {
		if len(port) > 5 || strings.Trim(port, "0123456789") != "" {
			st.Ignored++
			return
		}
	}
	rest = canonThreatRest(rest)
	if port != "" && port != "80" && port != "443" { // a default port matches every port
		rest = ":" + port + rest
	}
	b.addEntry(hostPart, rest, val, li, st)
}

// canonThreatRest canonicalizes the path and query of an entry like a
// browser's URL parser and matchURL: no fragment, a "/" before a query,
// repeated slashes collapsed in the path.
func canonThreatRest(rest string) string {
	rest, _, _ = strings.Cut(rest, "#")
	if strings.HasPrefix(rest, "?") {
		rest = "/" + rest
	}
	path, query, hasQuery := strings.Cut(rest, "?")
	if strings.Contains(path, "//") {
		path = collapseSlashes(path)
		if hasQuery {
			return path + "?" + query
		}
		return path
	}
	return rest
}

// collapseSlashes replaces each run of "/" in path by one (web servers
// usually treat "//x" as "/x": an entry must not be bypassed by it).
func collapseSlashes(path string) string {
	b := make([]byte, 0, len(path))
	for i := 0; i < len(path); i++ {
		if path[i] == '/' && len(b) > 0 && b[len(b)-1] == '/' {
			continue
		}
		b = append(b, path[i])
	}
	return string(b)
}

// hasPrefixFold is strings.HasPrefix ignoring ASCII case (prefix is
// lowercase).
func hasPrefixFold(s, prefix string) bool {
	if len(s) < len(prefix) {
		return false
	}
	for i := 0; i < len(prefix); i++ {
		if lowerASCII(s[i]) != prefix[i] {
			return false
		}
	}
	return true
}

// addHostsLine adds the host names of a hosts-file line (after the
// address), up to a "#" comment.
func (b *ThreatBuilder) addHostsLine(hosts []string, li uint16, st *ThreatListStats) {
	for _, h := range hosts {
		if h[0] == '#' {
			break
		}
		if isLocalName(h) {
			continue
		}
		b.addEntry(h, "", 0, li, st)
	}
}

// threatOptions accepts the options of a threat rule: none, or only
// doc/document (navigations only), all, important.
func threatOptions(opts string) (uint16, bool) {
	var val uint16
	doc, all := false, false
	for _, o := range strings.Split(opts, ",") {
		switch strings.ToLower(strings.TrimSpace(o)) {
		case "doc", "document":
			doc = true
		case "all":
			all = true
		case "important", "":
		default:
			return 0, false
		}
	}
	if doc && !all {
		val |= tvDocOnly
	}
	return val, true
}

// isSinkAddress reports the first field of a hosts-file line.
func isSinkAddress(s string) bool {
	switch s {
	case "0.0.0.0", "127.0.0.1", "::", "::1", "0", "::0", "0:0:0:0:0:0:0:0":
		return true
	}
	return false
}

func isLocalName(h string) bool {
	switch strings.ToLower(h) {
	case "localhost", "localhost.localdomain", "local", "broadcasthost", "0.0.0.0", "ip6-localhost",
		"ip6-loopback", "ip6-localnet", "ip6-mcastprefix", "ip6-allnodes", "ip6-allrouters", "ip6-allhosts":
		return true
	}
	return false
}

// addEntry adds a host (rest == "") or host+path entry.
func (b *ThreatBuilder) addEntry(host, rest string, val uint16, li uint16, st *ThreatListStats) {
	h, ip, ok := normThreatHost(host)
	if !ok || len(rest) > maxThreatURLBytes {
		st.Ignored++
		return
	}
	val |= li
	if rest == "" || rest == "/" {
		if !ip && !b.nonPopular && tooBroad(h) {
			st.Broad++
			return
		}
		b.hosts = append(b.hosts, threatEntry{threatHash(h), val | tvHost})
		st.Hosts++
	} else {
		b.urls = append(b.urls, threatEntry{threatHashRest(h, rest), val})
		b.hosts = append(b.hosts, threatEntry{threatHash(h), tvHasURLs})
		st.URLs++
	}
	b.total++
}

// normThreatHost lowercases and checks a host name or IP address; ip
// reports an IP address (matched exactly, not by suffix).
func normThreatHost(h string) (string, bool, bool) {
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return "", false, false
	}
	if strings.IndexByte(h, ':') >= 0 {
		h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
		a, err := netip.ParseAddr(h)
		if err != nil || a.Zone() != "" {
			return "", false, false
		}
		return a.Unmap().String(), true, true // ::ffff:a.b.c.d is the IPv4 address
	}
	lower := true
	for i := 0; i < len(h); i++ {
		c := h[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_', c == '.':
		case c >= 'A' && c <= 'Z':
			lower = false
		default:
			return "", false, false // non-ASCII (lists use punycode) or junk
		}
	}
	if !lower {
		h = strings.ToLower(h)
	}
	if strings.HasPrefix(h, ".") || strings.HasSuffix(h, ".") || strings.Contains(h, "..") {
		return "", false, false
	}
	if endsInNumber(h) { // IPv4 (a TLD is never numeric)
		if a, err := netip.ParseAddr(h); err == nil {
			return a.String(), true, true
		}
		// the URL parser's other IPv4 forms (0177.0.0.1, 0x7f.1, 2130706433)
		if v, ok := whatwgurl.ParseIPv4(h); ok {
			return whatwgurl.SerializeIPv4(v), true, true
		}
		return "", false, false // a URL with this host fails to parse
	}
	if strings.IndexByte(h, '.') < 0 {
		return "", false, false // a bare label: a TLD or a local name
	}
	return h, false, true
}

// endsInNumber reports a host whose last label is a decimal or 0x hex
// number (the URL standard's "ends in a number": an IPv4 address).
func endsInNumber(h string) bool {
	last := h[strings.LastIndexByte(h, '.')+1:]
	if strings.HasPrefix(last, "0x") {
		return strings.Trim(last[2:], "0123456789abcdef") == ""
	}
	return last != "" && strings.Trim(last, "0123456789") == ""
}

func isPublicSuffix(h string) bool {
	ps, _ := publicsuffix.PublicSuffix(h)
	return ps == h
}

// tooBroad reports a host entry that would block a whole popular site
// (its registrable domain is popular) or a public suffix.
func tooBroad(h string) bool {
	// cheap pre-check: does any parent domain of h appear in the popular
	// set? (most entries: no)
	cand := false
	for s := h; ; {
		if popularSet[s] {
			cand = true
			break
		}
		i := strings.IndexByte(s, '.')
		if i < 0 {
			break
		}
		s = s[i+1:]
	}
	if cand {
		if site, err := publicsuffix.EffectiveTLDPlusOne(h); err == nil && popularSet[site] {
			return true
		}
	}
	return isPublicSuffix(h)
}

// Build compiles the lists added so far.
func (b *ThreatBuilder) Build() *ThreatIndex {
	ix := &ThreatIndex{lists: slices.Clone(b.lists)}
	ix.hosts = newHashSet(b.hosts)
	ix.urls = newHashSet(b.urls)
	return ix
}

// Stats reports the index size.
type ThreatIndexStats struct {
	Hosts, URLs    int
	ApproxMemBytes int
}

// Stats returns the index size.
func (ix *ThreatIndex) Stats() ThreatIndexStats {
	if ix == nil {
		return ThreatIndexStats{}
	}
	hosts := 0
	for _, v := range ix.hosts.vals {
		if v&tvHost != 0 {
			hosts++
		}
	}
	return ThreatIndexStats{Hosts: hosts, URLs: len(ix.urls.keys), ApproxMemBytes: ix.hosts.mem() + ix.urls.mem()}
}

// Empty reports an index with no entries.
func (ix *ThreatIndex) Empty() bool {
	return ix == nil || len(ix.hosts.keys) == 0 && len(ix.urls.keys) == 0
}

// Match returns the entry matching a request to host (a URL's Hostname:
// punycode, any case, IPv6 without brackets) with port (explicit port
// or "") and pathQuery (the escaped path plus "?query" if any). doc is a
// navigation, a frame or a download: $doc-only entries match only those.
func (ix *ThreatIndex) Match(host, port, pathQuery string, doc bool) (ThreatMatch, bool) {
	path, query, _ := strings.Cut(pathQuery, "?")
	return ix.matchParts(host, port, path, query, doc, nil)
}

// matchParts is Match with the path and the query (without "?"; ""
// for none) apart. Entries whose keys are in skip (AllowThreat) do not
// match.
func (ix *ThreatIndex) matchParts(host, port, path, query string, doc bool, skip map[uint64]bool) (ThreatMatch, bool) {
	if ix.Empty() {
		return ThreatMatch{}, false
	}
	h, ip, ok := normThreatHost(host)
	if !ok {
		return ThreatMatch{}, false
	}
	if strings.Contains(path, "//") {
		path = collapseSlashes(path) // as entries are (canonThreatRest)
	}
	// candidate hosts: the parent domains of h from the right (at least
	// two labels, at most maxThreatSuffixes) and h itself, or the address
	// itself (h is at most 253 bytes: the walk is bounded). Host keys
	// hash from the right, so each suffix's state extends the previous
	// one.
	st := uint64(fnvOffset)
	dots, checked := 0, 0
	for i := len(h) - 1; i >= 0; i-- {
		st = fnvAddByte(st, h[i])
		if i > 0 && h[i-1] != '.' {
			continue
		}
		if i > 0 && (ip || dots == 0) {
			dots++ // the TLD alone, or a part of an address
			continue
		}
		dots++
		if checked >= maxThreatSuffixes && i > 0 {
			continue // too many labels: the rightmost suffixes and the host itself
		}
		checked++
		k := fmix(st)
		if v, ok := ix.hosts.get(k); ok {
			if v&tvHost != 0 && (doc || v&tvDocOnly == 0) && !skip[k] {
				return ix.match(v, h, false, k), true
			}
			if v&tvHasURLs != 0 {
				if m, ok := ix.matchURL(st, h, port, path, query, doc, skip); ok {
					return m, true
				}
			}
		}
	}
	return ThreatMatch{}, false
}

func (ix *ThreatIndex) match(v uint16, h string, isURL bool, key uint64) ThreatMatch {
	m := ThreatMatch{Host: h, URL: isURL, DocOnly: v&tvDocOnly != 0, key: key}
	if li := int(v & tvListMask); li < len(ix.lists) {
		m.List, m.Category = ix.lists[li].id, ix.lists[li].cat
	}
	return m
}

// matchURL checks the host+path entries of a listed host suffix (st:
// its hash state): with an explicit port, the entries for that port
// (the suffix + ":port" + path), then the entries without a port, which
// match any port.
func (ix *ThreatIndex) matchURL(st uint64, h, port, path, query string, doc bool, skip map[uint64]bool) (ThreatMatch, bool) {
	if port != "" {
		pst := fnvAddLower(fnvAddByte(st, ':'), port)
		k := fmix(pst) // the port alone (host:port): any path
		if v, ok := ix.urls.get(k); ok && (doc || v&tvDocOnly == 0) && !skip[k] {
			return ix.match(v, h, true, k), true
		}
		if m, ok := ix.matchPath(pst, h, path, query, doc, skip); ok {
			return m, true
		}
	}
	return ix.matchPath(st, h, path, query, doc, skip)
}

// matchPath checks the hashes of st + every prefix of path + "?" +
// query (no "?" for an empty query) that ends before a separator (`^`,
// isSeparator) or at the end.
func (ix *ThreatIndex) matchPath(st uint64, h, path, query string, doc bool, skip map[uint64]bool) (ThreatMatch, bool) {
	n := len(path)
	if query != "" {
		n += 1 + len(query)
	}
	at := func(i int) byte {
		switch {
		case i < len(path):
			return path[i]
		case i == len(path):
			return '?'
		}
		return query[i-len(path)-1]
	}
	n = min(n, maxThreatURLBytes)
	cuts := 0
	for i := 0; i < n; i++ {
		st = fnvAddByte(st, lowerASCII(at(i)))
		if i+1 == n || isSeparator(at(i+1)) {
			k := fmix(st)
			if v, ok := ix.urls.get(k); ok && (doc || v&tvDocOnly == 0) && !skip[k] {
				return ix.match(v, h, true, k), true
			}
			if cuts++; cuts >= maxThreatCuts {
				break
			}
		}
	}
	return ThreatMatch{}, false
}

// ---------------------------------------------------------------------------
// Hashing and the sorted hash set

const (
	fnvOffset = 14695981039346656037
	fnvPrime  = 1099511628211
)

func fnvAddByte(h uint64, c byte) uint64 { return (h ^ uint64(c)) * fnvPrime }

func fnvAddLower(h uint64, s string) uint64 {
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(lowerASCII(s[i]))) * fnvPrime
	}
	return h
}

// fmix is murmur3's 64-bit finalizer: FNV's high bits mix poorly, and
// the set's directory indexes by the high bits.
func fmix(h uint64) uint64 {
	h ^= h >> 33
	h *= 0xff51afd7ed558ccd
	h ^= h >> 33
	h *= 0xc4ceb9fe1a85ec53
	h ^= h >> 33
	return h
}

// fnvRev hashes s from its last byte to its first: the states of a
// host's suffixes are steps of its own (Match).
func fnvRev(s string) uint64 {
	h := uint64(fnvOffset)
	for i := len(s) - 1; i >= 0; i-- {
		h = fnvAddByte(h, s[i])
	}
	return h
}

// threatHash is the key of a (normalized) host.
func threatHash(h string) uint64 { return fmix(fnvRev(h)) }

// threatHashRest is the key of a host+path entry (rest lowercased).
func threatHashRest(h, rest string) uint64 { return fmix(fnvAddLower(fnvRev(h), rest)) }

// hashSet is a sorted array of keys with a directory on their high bits:
// about 10 bytes per entry, a lookup is one directory read and a binary
// search over a few keys.
type hashSet struct {
	keys  []uint64
	vals  []uint16
	dir   []uint32
	shift uint
}

func newHashSet(es []threatEntry) hashSet {
	if len(es) == 0 {
		return hashSet{}
	}
	slices.SortFunc(es, func(a, b threatEntry) int {
		switch {
		case a.key < b.key:
			return -1
		case a.key > b.key:
			return 1
		}
		// host entries before the has-URLs markers; the same entry in
		// several lists: one blocking every request wins over a
		// $doc-only one, then the first list
		if (a.val^b.val)&tvHost != 0 {
			return int(b.val&tvHost) - int(a.val&tvHost)
		}
		return int(a.val) - int(b.val)
	})
	n := 0
	for i, e := range es {
		if i > 0 && e.key == es[n-1].key {
			es[n-1].val |= e.val & tvHasURLs
			continue
		}
		es[n] = e
		n++
	}
	es = es[:n]
	hs := hashSet{keys: make([]uint64, n), vals: make([]uint16, n)}
	for i, e := range es {
		hs.keys[i], hs.vals[i] = e.key, e.val
	}
	bits := 0
	for 1<<(bits+2) < n && bits < 20 {
		bits++ // about 4 keys per directory slot
	}
	hs.shift = uint(64 - bits)
	hs.dir = make([]uint32, (1<<bits)+1)
	j := 0
	for b := 0; b <= 1<<bits; b++ {
		for j < n && int(hs.slot(hs.keys[j])) < b {
			j++
		}
		hs.dir[b] = uint32(j)
	}
	return hs
}

func (hs *hashSet) slot(k uint64) uint64 {
	if hs.shift >= 64 {
		return 0
	}
	return k >> hs.shift
}

func (hs *hashSet) get(k uint64) (uint16, bool) {
	if len(hs.keys) == 0 {
		return 0, false
	}
	b := hs.slot(k)
	lo, hi := int(hs.dir[b]), int(hs.dir[b+1])
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		switch kk := hs.keys[m]; {
		case kk == k:
			return hs.vals[m], true
		case kk < k:
			lo = m + 1
		default:
			hi = m
		}
	}
	return 0, false
}

func (hs *hashSet) mem() int { return len(hs.keys)*8 + len(hs.vals)*2 + len(hs.dir)*4 }
