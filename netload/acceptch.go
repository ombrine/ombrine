package netload

import (
	"net/http"
	"net/url"
	"runtime"
	"strings"
	"sync"

	"browser/internal/androidenv"
	"browser/internal/brand"
)

// High-entropy User-Agent client hints on request (Accept-CH and
// Critical-CH), as Chromium sends them.
//
// A secure origin asks for hints with an Accept-CH header on a top-level
// navigation response; Chromium remembers the list for the origin and
// then adds the requested Sec-CH-UA-* headers to every request whose
// top-level document is that origin and that goes to that origin
// (navigations to it and its same-origin subresources; third parties
// would need a Permissions-Policy delegation, not implemented: they get
// the low-entropy hints only). A Critical-CH header on the same response
// names hints the page depends on: if one of them was not sent, the
// navigation is retried once with it (Chromium's "critical client hints"
// restart). Bot checks in front of sites (Cloudflare's challenge pages
// send both headers) compare these headers with the UA string and with
// navigator.userAgentData.getHighEntropyValues(), so the values here are
// the ones webapi/uadata.go reports.
//
// The per-origin lists live in the Loader (memory only, a bounded number
// of origins): a new session starts without them, as a first visit does.

// chHint is one high-entropy UA client hint.
type chHint uint16

const (
	chArch chHint = 1 << iota
	chBitness
	chFullVersion
	chFullVersionList
	chModel
	chPlatformVersion
	chWoW64
	chFormFactors
)

// chHintNames maps the lower-case header names Accept-CH may list to
// hints. Low-entropy hints (Sec-CH-UA, -Mobile, -Platform) are always
// sent and need no entry.
var chHintNames = map[string]chHint{
	"sec-ch-ua-arch":              chArch,
	"sec-ch-ua-bitness":           chBitness,
	"sec-ch-ua-full-version":      chFullVersion,
	"sec-ch-ua-full-version-list": chFullVersionList,
	"sec-ch-ua-model":             chModel,
	"sec-ch-ua-platform-version":  chPlatformVersion,
	"sec-ch-ua-wow64":             chWoW64,
	"sec-ch-ua-form-factors":      chFormFactors,
}

// chHeaderOrder is the order the headers are added in.
var chHeaderOrder = []struct {
	hint chHint
	name string
}{
	{chFullVersion, "Sec-CH-UA-Full-Version"},
	{chArch, "Sec-CH-UA-Arch"},
	{chPlatformVersion, "Sec-CH-UA-Platform-Version"},
	{chModel, "Sec-CH-UA-Model"},
	{chBitness, "Sec-CH-UA-Bitness"},
	{chWoW64, "Sec-CH-UA-WoW64"},
	{chFullVersionList, "Sec-CH-UA-Full-Version-List"},
	{chFormFactors, "Sec-CH-UA-Form-Factors"},
}

// parseCHList parses an Accept-CH or Critical-CH header (a structured
// field list of tokens; unknown names are ignored).
func parseCHList(vals []string) chHint {
	var set chHint
	for _, v := range vals {
		if len(v) > 4096 {
			v = v[:4096]
		}
		for _, item := range strings.Split(v, ",") {
			item, _, _ = strings.Cut(item, ";") // parameters are ignored
			set |= chHintNames[strings.ToLower(strings.TrimSpace(item))]
		}
	}
	return set
}

// maxAcceptCHOrigins bounds the remembered origins; the oldest entry goes
// first.
const maxAcceptCHOrigins = 1000

// acceptCHStore remembers the Accept-CH list of origins. The zero value is
// ready to use; it is goroutine-safe.
type acceptCHStore struct {
	mu    sync.Mutex
	m     map[string]chHint
	order []string // insertion order, for eviction
}

func (s *acceptCHStore) get(origin string) chHint {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m[origin]
}

// set records the list of origin (an empty list forgets it, as an
// Accept-CH header without known hints does in Chromium).
func (s *acceptCHStore) set(origin string, set chHint) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if set == 0 {
		delete(s.m, origin)
		return
	}
	if s.m == nil {
		s.m = map[string]chHint{}
	}
	if _, ok := s.m[origin]; !ok {
		for len(s.m) >= maxAcceptCHOrigins && len(s.order) > 0 {
			delete(s.m, s.order[0])
			s.order = s.order[1:]
		}
		s.order = append(s.order, origin)
		if len(s.order) > 2*maxAcceptCHOrigins { // drop forgotten origins
			live := s.order[:0]
			for _, o := range s.order {
				if _, ok := s.m[o]; ok || o == origin {
					live = append(live, o)
				}
			}
			s.order = live
		}
	}
	s.m[origin] = set
}

// chOrigin is the serialized origin a hint list is kept for ("" when u
// may not receive high-entropy hints: not potentially trustworthy, or not
// http(s)).
func chOrigin(u *url.URL) string {
	if u == nil || !IsPotentiallyTrustworthy(u) {
		return ""
	}
	s := strings.ToLower(u.Scheme)
	if s != "https" && s != "http" {
		return ""
	}
	return s + "://" + strings.ToLower(u.Hostname()) + ":" + effectivePort(u)
}

// chTopLevel is the top-level document URL a request is made for: the
// URL itself for a top-level navigation.
func chTopLevel(req *Request, u *url.URL) *url.URL {
	if req.Dest == DestDocument {
		return u
	}
	if req.TopLevel != nil {
		return req.TopLevel
	}
	return req.Initiator
}

// hintsFor returns the high-entropy hints a request to u carries: the
// Accept-CH list of u's origin when the request's top-level document is
// that same origin.
func (s *acceptCHStore) hintsFor(req *Request, u *url.URL) chHint {
	o := chOrigin(u)
	if o == "" || chOrigin(chTopLevel(req, u)) != o {
		return 0
	}
	return s.get(o)
}

// noteResponse records the Accept-CH list of a top-level navigation
// response from a secure origin and reports the Critical-CH hints the
// request did not carry (sent is what it carried): the navigation should
// then be retried once.
func (s *acceptCHStore) noteResponse(req *Request, u *url.URL, h http.Header, sent chHint) (missing chHint) {
	if req.Dest != DestDocument {
		return 0
	}
	o := chOrigin(u)
	vals := h.Values("Accept-Ch")
	if o == "" || len(vals) == 0 {
		return 0
	}
	accepted := parseCHList(vals)
	s.set(o, accepted)
	return parseCHList(h.Values("Critical-Ch")) & accepted &^ sent
}

// setHighEntropyHints adds the headers of set for the UA string ua
// (headers already present are kept). The values match
// navigator.userAgentData.getHighEntropyValues() (webapi/uadata.go).
func setHighEntropyHints(h http.Header, set chHint, ua string) {
	if set == 0 {
		return
	}
	major := ChromeMajorOf(ua)
	arch, bitness := UAArchBitness(ua, runtime.GOARCH)
	formFactor := "Desktop"
	if UAMobile(ua) {
		formFactor = "Mobile"
	}
	for _, e := range chHeaderOrder {
		if set&e.hint == 0 || h.Get(e.name) != "" {
			continue
		}
		var v string
		switch e.hint {
		case chArch:
			v = `"` + arch + `"`
		case chBitness:
			v = `"` + bitness + `"`
		case chFullVersion:
			v = `"` + major + `.0.0.0"`
		case chFullVersionList:
			v = fullVersionList(major)
		case chModel, chPlatformVersion:
			v = `""`
		case chWoW64:
			v = "?0"
		case chFormFactors:
			v = `"` + formFactor + `"`
		}
		h.Set(e.name, v)
	}
}

// UAArchBitness is the CPU architecture and bitness a UA string reports
// (Sec-CH-UA-Arch, Sec-CH-UA-Bitness, userAgentData's architecture and
// bitness) on a goarch build: "x86" or "arm", "64" or "32". Chrome on
// Android phones and tablets, and on iOS, reports both empty (Chromium's
// GetCpuArchitecture/GetCpuBitness), whatever the page's UA, so an
// Android or iOS UA string, and every page under the Android shell
// ("Desktop site" included), report "" too: an Android UA with
// architecture "x86" (an x86_64 emulator) contradicted both Chrome and
// navigator.platform ("Linux armv81").
func UAArchBitness(ua, goarch string) (arch, bitness string) {
	switch p := UAPlatformOf(ua); {
	case p == "Android", p == "iOS", androidenv.Active():
		return "", ""
	}
	arch, bitness = "x86", "64"
	switch goarch {
	case "arm64":
		arch = "arm"
	case "arm":
		arch, bitness = "arm", "32"
	case "386":
		bitness = "32"
	}
	return arch, bitness
}

// fullVersionList is Sec-CH-UA-Full-Version-List: the brand list with
// full versions (the product's stays coarse, major.minor.0.0).
func fullVersionList(major string) string {
	var b strings.Builder
	for i, br := range UABrands {
		if i > 0 {
			b.WriteString(", ")
		}
		v := br.Version + ".0.0.0"
		switch br.Brand {
		case "Chromium":
			v = major + ".0.0.0"
		case brand.Name:
			v = ProductVersion + ".0.0"
		}
		b.WriteString(`"` + br.Brand + `";v="` + v + `"`)
	}
	return b.String()
}
