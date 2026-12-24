package engine

import (
	"net/url"
	"strings"

	"browser/dom"
	"browser/netload"
	"browser/webapi"
)

// Resource hints: <link rel=preconnect> and <link rel=dns-prefetch>, from
// the markup (preload scanner, connected link elements) and from Link
// response headers of the document. netload.Loader.Preconnect opens the
// connection (DNS, TCP, TLS) in the network class and partition of the
// document's own requests and parks it for them; PrefetchDNS only fills
// the DNS cache. Only http(s) origins, at most a few per document, each
// origin once. They fetch nothing, fire no events and do not delay the
// load event.

const (
	maxDocPreconnects  = 6
	maxDocDNSPrefetch  = 16
	maxLinkHeaderBytes = 8 << 10
	maxLinkHeaderLinks = 32
)

// linkHint handles a connected <link> whose rel has preconnect or
// dns-prefetch.
func (ds *docState) linkHint(n *dom.Node, relL string) {
	pre, dns := hasToken(relL, "preconnect"), hasToken(relL, "dns-prefetch")
	if !pre && !dns {
		return
	}
	href := strings.TrimSpace(n.GetAttr("href"))
	if href == "" {
		return
	}
	u, err := netload.ResolveEncoding(ds.baseURL(), href, ds.doc.CharacterSet)
	if err != nil {
		return
	}
	ds.startHint(u, pre, webapi.CrossOriginSetting(n))
}

// startHint starts a preconnect (or DNS prefetch) of u's origin for the
// document's requests; cors is the crossorigin attribute: anonymous
// warms the connection pool of uncredentialed requests (netload keeps
// them apart, as Chromium does), otherwise the credentialed one.
func (ds *docState) startHint(u *url.URL, preconnect bool, cors webapi.CORSSetting) {
	if u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || ds.unloaded || ds.p.loader == nil || ds.archived() {
		return
	}
	key := u.Scheme + "://" + strings.ToLower(u.Host)
	if preconnect && cors == webapi.CORSAnonymous {
		key += " anon"
	}
	if done, ok := ds.hints[key]; ok && (done || !preconnect) {
		return // already preconnected, or prefetched and this is a prefetch
	}
	var n, max int
	for _, pre := range ds.hints {
		if pre == preconnect {
			n++
		}
	}
	if max = maxDocDNSPrefetch; preconnect {
		max = maxDocPreconnects
	}
	if n >= max {
		return
	}
	if ds.hints == nil {
		ds.hints = map[string]bool{}
	}
	ds.hints[key] = preconnect
	req := ds.subRequest(u, netload.DestEmpty)
	if cors == webapi.CORSAnonymous {
		req.Credentials = netload.CredentialsSameOrigin
	}
	ld, ctx := ds.p.loader, ds.ctx
	if preconnect {
		go ld.Preconnect(ctx, req)
	} else {
		go ld.PrefetchDNS(ctx, req)
	}
}

// linkHeaderHints starts the preconnects and DNS prefetches a document
// response's Link headers ask for.
func (ds *docState) linkHeaderHints(resp *netload.Response) {
	if resp == nil || resp.URL == nil {
		return
	}
	total := 0
	for _, v := range resp.Header.Values("Link") {
		total += len(v)
		if total > maxLinkHeaderBytes {
			return
		}
		for _, l := range parseLinkHeader(v, maxLinkHeaderLinks) {
			pre, dns := hasToken(l.rel, "preconnect"), hasToken(l.rel, "dns-prefetch")
			if !pre && !dns {
				continue
			}
			if u, err := netload.Resolve(resp.URL, l.target); err == nil {
				cors := webapi.CORSNone
				if l.crossorigin != nil {
					cors = webapi.CORSAnonymous
					if strings.EqualFold(strings.TrimSpace(*l.crossorigin), "use-credentials") {
						cors = webapi.CORSUseCredentials
					}
				}
				ds.startHint(u, pre, cors)
			}
		}
	}
}

type linkHeaderLink struct {
	target      string
	rel         string  // lower-cased, space-separated tokens
	crossorigin *string // the crossorigin parameter, if present
}

// parseLinkHeader parses an RFC 8288 Link header value (at most max
// links): `<target>; rel=x; other=y, <target2>; rel="a b"`.
func parseLinkHeader(v string, max int) []linkHeaderLink {
	var out []linkHeaderLink
	for len(v) > 0 && len(out) < max {
		v = strings.TrimLeft(v, " \t,")
		if !strings.HasPrefix(v, "<") {
			// skip to the next link
			i := strings.IndexByte(v, ',')
			if i < 0 {
				break
			}
			v = v[i+1:]
			continue
		}
		end := strings.IndexByte(v, '>')
		if end < 0 {
			break
		}
		l := linkHeaderLink{target: strings.TrimSpace(v[1:end])}
		v = v[end+1:]
		// parameters up to the next comma outside quotes
		for {
			v = strings.TrimLeft(v, " \t")
			if !strings.HasPrefix(v, ";") {
				break
			}
			v = strings.TrimLeft(v[1:], " \t")
			i := 0
			for i < len(v) && v[i] != '=' && v[i] != ';' && v[i] != ',' {
				i++
			}
			name := strings.ToLower(strings.TrimSpace(v[:i]))
			v = v[i:]
			val := ""
			if strings.HasPrefix(v, "=") {
				v = strings.TrimLeft(v[1:], " \t")
				if strings.HasPrefix(v, `"`) {
					j := 1
					for j < len(v) && v[j] != '"' {
						if v[j] == '\\' {
							j++
						}
						j++
					}
					val = v[1:min(j, len(v))]
					v = v[min(j+1, len(v)):]
				} else {
					j := 0
					for j < len(v) && v[j] != ';' && v[j] != ',' {
						j++
					}
					val = strings.TrimSpace(v[:j])
					v = v[j:]
				}
			}
			if name == "rel" && l.rel == "" {
				l.rel = strings.ToLower(val)
			}
			if name == "crossorigin" && l.crossorigin == nil {
				v := val
				l.crossorigin = &v
			}
		}
		if l.target != "" {
			out = append(out, l)
		}
		if i := strings.IndexByte(v, ','); i >= 0 {
			v = v[i+1:]
		} else {
			break
		}
	}
	return out
}
