package ui

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"browser/engine"
	"browser/netload"
)

// Address-bar input classification.
//
//   - URLs with a known scheme and local paths are used as is.
//   - Input with whitespace is a search.
//   - IP addresses, localhost, host:port and dotted names with a known
//     top-level domain are hosts.
//   - Anything else is ambiguous: a single word ("router", "golang") or a
//     dotted name with an unknown suffix ("foo.bar", "node.js"). The UI
//     resolves the host name with a short DNS lookup on a goroutine and
//     navigates to the host if it resolves, else searches.

// InputKind classifies address-bar input.
type InputKind int

const (
	InputEmpty     InputKind = iota
	InputURL                 // navigate to URL
	InputSearch              // search for the text
	InputAmbiguous           // host if Host resolves, else search
)

// Classified is the result of ClassifyInput.
type Classified struct {
	Kind InputKind
	URL  string // InputURL: the URL; InputAmbiguous: the URL if the host resolves
	Host string // InputAmbiguous: the host name to resolve
	Text string // trimmed input (search terms)
}

// Search modes for Config.SearchURL.
const (
	SearchInternal = "internal" // about:search (results rebuilt without scripts)
	SearchDDG      = "ddg"      // navigate to DuckDuckGo's HTML page
	ddgPrefix      = "https://html.duckduckgo.com/html/?q="
)

// HostResolver is the DNS lookup used for ambiguous input
// (*net.Resolver implements it).
type HostResolver interface {
	LookupHost(ctx context.Context, host string) ([]string, error)
}

// ambiguousLookupTimeout bounds the DNS check for ambiguous input.
const ambiguousLookupTimeout = 400 * time.Millisecond

var knownSchemes = map[string]bool{
	"http": true, "https": true, "file": true, "data": true, "about": true,
	"javascript": true, "view-source": true, "blob": true,
}

// common generic TLDs; two-letter country codes are in ccTLDs.
var gTLDs = setOf("com net org edu gov mil int info biz name pro aero coop museum mobi asia tel travel jobs cat " + // i18n:ignore: TLD list
	"io dev app ai xyz online site tech store blog cloud page wiki shop top club live news one link me tv co " + // i18n:ignore: TLD list
	"art design email space website digital agency media network systems solutions world today zone guru " + // i18n:ignore: TLD list
	"academy center company group global studio works social codes software services support tools law " + // i18n:ignore: TLD list
	"health finance bank money games game video music film photo photos pics pictures review reviews " + // i18n:ignore: TLD list
	"science university school education family life love fun cool ninja rocks moe win men lol " + // i18n:ignore: TLD list
	"amazon google microsoft apple android youtube gle goog arpa onion local localhost test example invalid internal lan home") // i18n:ignore: TLD list
// i18n:ignore: TLD list
var ccTLDs = setOf("ac ad ae af ag ai al am ao aq ar as at au aw ax az ba bb bd be bf bg bh bi bj bm bn bo br bs bt bw by bz " + // i18n:ignore: TLD list
	"ca cc cd cf cg ch ci ck cl cm cn co cr cu cv cw cx cy cz de dj dk dm do dz ec ee eg er es et eu fi fj fk fm fo fr " + // i18n:ignore: TLD list
	"ga gd ge gf gg gh gi gl gm gn gp gq gr gs gt gu gw gy hk hm hn hr ht hu id ie il im in io iq ir is it je jm jo jp " + // i18n:ignore: TLD list
	"ke kg kh ki km kn kp kr kw ky kz la lb lc li lk lr ls lt lu lv ly ma mc md me mg mh mk ml mm mn mo mp mq mr ms mt mu mv mw mx my mz " + // i18n:ignore: TLD list
	"na nc ne nf ng ni nl no np nr nu nz om pa pe pf pg ph pk pl pm pn pr ps pt pw py qa re ro rs ru rw " + // i18n:ignore: TLD list
	"sa sb sc sd se sg sh si sk sl sm sn so sr ss st su sv sx sy sz tc td tf tg th tj tk tl tm tn to tr tt tv tw tz " + // i18n:ignore: TLD list
	"ua ug uk us uy uz va vc ve vg vi vn vu wf ws ye yt za zm zw") // i18n:ignore: TLD list

func setOf(s string) map[string]bool {
	m := map[string]bool{}
	for _, f := range strings.Fields(s) {
		m[f] = true
	}
	return m
}

// hostGOOS and filePathToURL are variables so tests can exercise the
// Windows path rules on other systems.
var (
	hostGOOS      = runtime.GOOS
	filePathToURL = netload.FilePathToURL
)

// isLocalPathInput reports whether address-bar input is a local path:
// "/", "./", "../", "~/" everywhere; on Windows also drive paths ("C:\",
// "C:/"), UNC paths ("\\server\share") and ".\", "..\".
func isLocalPathInput(s, goos string) bool {
	if strings.HasPrefix(s, "/") || strings.HasPrefix(s, "./") || strings.HasPrefix(s, "../") || strings.HasPrefix(s, "~/") {
		return true
	}
	if goos != "windows" {
		return false
	}
	if len(s) >= 3 && (s[0]|0x20 >= 'a' && s[0]|0x20 <= 'z') && s[1] == ':' && (s[2] == '\\' || s[2] == '/') {
		return true
	}
	return strings.HasPrefix(s, `\\`) && len(s) > 2 || strings.HasPrefix(s, `.\`) || strings.HasPrefix(s, `..\`) ||
		strings.HasPrefix(s, `~\`)
}

// expandTilde replaces a leading "~/" (or "~\") with the home directory.
func expandTilde(s string) string {
	if strings.HasPrefix(s, "~/") || strings.HasPrefix(s, `~\`) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, s[2:])
		}
	}
	return s
}

// ClassifyInput classifies address-bar input without network access (it
// may stat local files).
func ClassifyInput(s string) Classified { return classifyInput(s, hostGOOS) }

func classifyInput(s, goos string) Classified {
	s = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\t' || r == '\n' || r == '\r' {
			return ' '
		}
		return r
	}, s))
	c := Classified{Text: s}
	if s == "" {
		c.Kind, c.URL = InputEmpty, "about:blank"
		return c
	}
	// local paths first: Windows paths look like schemes or host:port
	// ("C:") and often contain spaces
	if isLocalPathInput(s, goos) {
		if u := filePathToURL(expandTilde(s)); u != "" {
			c.Kind, c.URL = InputURL, u
			return c
		}
	}
	if i := strings.Index(s, ":"); i > 0 && knownSchemes[strings.ToLower(s[:i])] {
		c.Kind, c.URL = InputURL, s
		return c
	}
	if strings.ContainsAny(s, " ") {
		c.Kind = InputSearch
		return c
	}
	if st, err := os.Stat(s); err == nil && !st.IsDir() && strings.ContainsAny(s, `./\`) {
		if u := filePathToURL(s); u != "" {
			c.Kind, c.URL = InputURL, u
			return c
		}
	}
	// bare IPv6 address
	if ip := net.ParseIP(strings.Trim(s, "[]")); ip != nil && strings.Contains(s, ":") {
		c.Kind, c.URL = InputURL, "http://["+strings.Trim(s, "[]")+"]/"
		return c
	}
	u, err := url.Parse("http://" + s)
	if err != nil || u.Host == "" || u.User != nil {
		c.Kind = InputSearch
		return c
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.HasPrefix(host, ".") || strings.Contains(host, "..") || !validHost(host) {
		c.Kind = InputSearch
		return c
	}
	host = strings.TrimSuffix(host, ".")
	hasPort := u.Port() != ""
	if net.ParseIP(host) != nil || host == "localhost" || strings.HasSuffix(host, ".localhost") || hasPort {
		c.Kind, c.URL = InputURL, "http://"+s
		return c
	}
	if i := strings.LastIndexByte(host, '.'); i > 0 {
		tld := host[i+1:]
		if gTLDs[tld] || ccTLDs[tld] || strings.HasPrefix(tld, "xn--") {
			c.Kind, c.URL = InputURL, "https://"+s
			return c
		}
	} else if strings.HasSuffix(s, "/") || u.Path != "" && u.Path != "/" {
		// "intranet/" or "server/path": clearly an address
		c.Kind, c.URL = InputURL, "http://"+s
		return c
	}
	c.Kind, c.Host = InputAmbiguous, host
	if strings.Contains(host, ".") {
		c.URL = "https://" + s
	} else {
		c.URL = "http://" + s
	}
	return c
}

// validHost reports whether h consists of host-name characters only.
func validHost(h string) bool {
	if len(h) > 253 {
		return false
	}
	for _, r := range h {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
		case r >= 0x80: // IDN
		default:
			return false
		}
	}
	return true
}

// SearchFor returns the URL searching for terms with search mode or URL
// prefix search ("" = internal).
func SearchFor(terms, search string) string {
	switch search {
	case "", SearchInternal:
		return engine.SearchURL(terms)
	case SearchDDG:
		return ddgPrefix + url.QueryEscape(terms)
	}
	return search + url.QueryEscape(terms)
}

// HostResolves reports whether host resolves within timeout. r nil
// resolves with the default network state's policy (secure DNS); a
// resolver that forbids probing host (secure-DNS-only mode and a single
// word, netload.HostProber) makes it a search without any lookup.
func HostResolves(ctx context.Context, r HostResolver, host string, timeout time.Duration) bool {
	if r == nil {
		r = netload.HostLookup{}
	}
	if p, ok := r.(netload.HostProber); ok && !p.MayProbe(host) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	addrs, err := r.LookupHost(ctx, host)
	return err == nil && len(addrs) > 0
}

// ResolveInput turns input into a URL, resolving ambiguous host names
// with r (blocking for at most timeout; never call it on the UI thread).
func ResolveInput(ctx context.Context, s, search string, r HostResolver, timeout time.Duration) string {
	c := ClassifyInput(s)
	switch c.Kind {
	case InputEmpty, InputURL:
		return c.URL
	case InputAmbiguous:
		if HostResolves(ctx, r, c.Host, timeout) {
			return c.URL
		}
	}
	return SearchFor(c.Text, search)
}

// InputToURL converts address-bar input to a URL without network access:
// URLs and local paths are used as is, single words become searches,
// dotted names with an unknown suffix are treated as hosts.
func InputToURL(s, search string) string {
	c := ClassifyInput(s)
	switch c.Kind {
	case InputEmpty, InputURL:
		return c.URL
	case InputAmbiguous:
		if strings.Contains(c.Host, ".") {
			return c.URL
		}
	}
	return SearchFor(c.Text, search)
}
