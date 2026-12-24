package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"strings"

	"browser/dom"
	htmlp "browser/html"
	"browser/internal/i18n"
	"browser/netload"
)

// Internal search page: about:search?q=terms fetches DuckDuckGo's HTML
// endpoint, extracts the results and rebuilds them as a script-free page
// from our own template. Nothing of the fetched markup is copied into the
// page except escaped text and http(s) link targets.

// SearchEndpoint is the DuckDuckGo HTML endpoint used by about:search.
var SearchEndpoint = "https://html.duckduckgo.com/html/"

const maxSearchResults = 50

// SearchResult is one extracted search result.
type SearchResult struct {
	Title   string
	URL     string // absolute http(s) URL
	Display string // displayed host/path
	Snippet string
}

// searchQuery returns the q (and optional s offset) parameters of an
// about:search URL.
func searchQuery(u *url.URL) (q, offset string) {
	raw := u.RawQuery
	if raw == "" {
		if i := strings.IndexByte(u.Opaque, '?'); i >= 0 {
			raw = u.Opaque[i+1:]
		}
	}
	v, _ := url.ParseQuery(raw)
	q = strings.TrimSpace(v.Get("q"))
	if len(q) > 2048 {
		q = q[:2048]
	}
	offset = v.Get("s")
	for _, c := range offset {
		if c < '0' || c > '9' {
			offset = ""
			break
		}
	}
	if len(offset) > 6 {
		offset = ""
	}
	return
}

// SearchURL returns the about:search URL for terms.
func SearchURL(terms string) string {
	return "about:search?q=" + url.QueryEscape(terms)
}

// fetchSearch runs on a worker goroutine: it fetches the results for the
// about:search navigation nav and posts the built page back.
func (p *Page) fetchSearch(nav *pendingNav) {
	var resp *netload.Response
	var err error
	defer func() {
		if r := recover(); r != nil {
			resp, err = nil, fmt.Errorf("internal error: %v", r)
		}
		p.post("networking", func() { p.navDone(nav, resp, err) })
	}()
	q, offset := searchQuery(nav.u)
	var body string
	if q == "" {
		body = searchPageHTML("", nil, "", "")
	} else {
		results, more, ferr := searchDDG(nav.ctx, p.loader, q, offset)
		if errors.Is(ferr, context.Canceled) {
			err = ferr
			return
		}
		msg := ""
		var se searchStatusError
		switch {
		case errors.As(ferr, &se):
			msg = i18n.T("search.http_error", "the search engine returned HTTP {status}", "status", i18n.Raw(strconv.Itoa(int(se))))
		case ferr != nil:
			msg = ferr.Error() // network error detail (English)
		}
		body = searchPageHTML(q, results, more, msg)
	}
	resp = &netload.Response{URL: nav.u, Status: 200, ContentType: "text/html", Charset: "utf-8",
		Header: map[string][]string{"Content-Type": {"text/html; charset=utf-8"}}, Body: []byte(body)} // i18n:ignore (MIME type)
}

// searchDDG fetches and parses one DuckDuckGo result page. more is the
// offset of the next page ("" if none).
func searchDDG(ctx context.Context, loader *netload.Loader, q, offset string) ([]SearchResult, string, error) {
	ep, err := url.Parse(SearchEndpoint)
	if err != nil {
		return nil, "", err
	}
	v := url.Values{"q": {q}}
	if offset != "" {
		v.Set("s", offset)
		v.Set("dc", offset)
	}
	ep.RawQuery = v.Encode()
	resp, err := loader.Fetch(ctx, netload.Request{URL: ep, Dest: netload.DestDocument})
	if err != nil {
		return nil, "", err
	}
	if resp.Status != 200 {
		return nil, "", searchStatusError(resp.Status)
	}
	src, err := netload.DecodeHTML(resp.Body, resp.Header.Get("Content-Type"))
	if err != nil {
		src = netload.DecodeUTF8(resp.Body)
	}
	results, more := ParseDDGResults(src, ep)
	return results, more, nil
}

// searchStatusError is a search endpoint response other than 200.
type searchStatusError int

func (e searchStatusError) Error() string {
	return fmt.Sprintf("search engine returned HTTP %d", int(e)) // i18n:ignore (developer-facing)
}

// ParseDDGResults extracts the organic results of a DuckDuckGo HTML page
// (base resolves relative links) and the offset of the next page.
func ParseDDGResults(src string, base *url.URL) ([]SearchResult, string) {
	doc := htmlp.ParseString(src, htmlp.ParseOptions{})
	var out []SearchResult
	more := ""
	seen := map[string]bool{}
	doc.Walk(func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return true
		}
		if n.LocalName == "form" && more == "" {
			// the "Next" form carries the next offset in a hidden input
			if s := nextOffset(n); s != "" {
				more = s
			}
		}
		if !n.HasClass("result") || n.HasClass("result--ad") || n.HasClass("result--no-result") {
			return true
		}
		if len(out) >= maxSearchResults {
			return false
		}
		var r SearchResult
		if a := findClass(n, "result__a"); a != nil {
			r.Title = cleanText(a.TextContent())
			r.URL = unwrapDDGLink(base, a.GetAttr("href"))
		}
		if s := findClass(n, "result__snippet"); s != nil {
			r.Snippet = cleanText(s.TextContent())
		}
		if d := findClass(n, "result__url"); d != nil {
			r.Display = cleanText(d.TextContent())
		}
		if r.URL == "" || r.Title == "" || seen[r.URL] {
			return false
		}
		if r.Display == "" {
			r.Display = r.URL
		}
		seen[r.URL] = true
		out = append(out, r)
		return false
	})
	return out, more
}

func nextOffset(form *dom.Node) string {
	isNext := false
	s := ""
	form.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode && n.LocalName == "input" {
			name, val := n.GetAttr("name"), n.GetAttr("value")
			switch {
			case name == "s":
				s = val
			case strings.EqualFold(n.GetAttr("type"), "submit") && strings.Contains(strings.ToLower(val), "next"):
				isNext = true
			}
		}
		return true
	})
	if !isNext {
		return ""
	}
	for _, c := range s {
		if c < '0' || c > '9' {
			return ""
		}
	}
	if len(s) > 6 {
		return ""
	}
	return s
}

func findClass(root *dom.Node, class string) *dom.Node {
	var found *dom.Node
	root.Walk(func(n *dom.Node) bool {
		if found != nil {
			return false
		}
		if n.Type == dom.ElementNode && n.HasClass(class) {
			found = n
			return false
		}
		return true
	})
	return found
}

func cleanText(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 1000 {
		s = s[:1000]
		for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
			s = s[:len(s)-1]
		}
		if len(s) > 0 && s[len(s)-1] >= 0xC0 {
			s = s[:len(s)-1]
		}
		s += "…"
	}
	return s
}

// unwrapDDGLink resolves href against base, unwraps DuckDuckGo's
// /l/?uddg= redirect and returns the target if it is an http(s) URL.
func unwrapDDGLink(base *url.URL, href string) string {
	href = strings.TrimSpace(href)
	if href == "" {
		return ""
	}
	u, err := netload.Resolve(base, href)
	if err != nil || u == nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if (host == "duckduckgo.com" || strings.HasSuffix(host, ".duckduckgo.com")) && u.Path == "/l/" {
		t := u.Query().Get("uddg")
		if t == "" {
			return ""
		}
		if u, err = netload.ParseURL(t); err != nil || u == nil {
			return ""
		}
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https":
	default:
		return ""
	}
	if u.Host == "" {
		return ""
	}
	u.User = nil
	return u.String()
}

var searchTemplate = htmltemplate.Must(htmltemplate.New("search").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8">
<title>{{if .Q}}{{T "search.title_q" "{q} - Search" "q" .Q}}{{else}}{{T "common.search" "Search"}}{{end}}</title>
<style>
body{font-family:sans-serif;margin:0;background:#fff;color:#222}
header{padding:16px 24px;border-bottom:1px solid #ddd;background:#fafafa}
header form{display:flex;gap:8px;max-width:680px}
header input[type=text]{flex:1;font-size:16px;padding:6px 8px}
main{max-width:680px;padding:8px 24px 32px}
.r{margin:18px 0}
.r a.t{font-size:18px;color:#1a0dab;text-decoration:none}
.r a.t:hover{text-decoration:underline}
.r .u{color:#006621;font-size:13px;margin:2px 0;word-break:break-all}
.r .s{font-size:14px;line-height:1.45;color:#444}
.err{color:#a00}
.more{font-size:15px}
footer{color:#777;font-size:12px;padding:0 24px 24px}
` + internalDarkCSS + `</style></head><body>
<header><form action="about:search" method="get"><input type="text" name="q" value="{{.Q}}" aria-label="{{T "search.query_label" "Search terms"}}" autofocus><input type="submit" value="{{T "common.search" "Search"}}"></form></header>
<main>
{{if .Err}}<p class="err">{{T "search.failed" "Search failed: {err}" "err" .Err}}</p>{{end}}
{{if and .Q (not .Results) (not .Err)}}<p>{{.NoResults}}</p>{{end}}
{{range .Results}}<div class="r"><a class="t" href="{{.URL}}">{{.Title}}</a><div class="u">{{.Display}}</div><div class="s">{{.Snippet}}</div></div>
{{end}}
{{if .More}}<p class="more"><a id="more" href="{{.More}}">{{T "search.more" "More results"}}</a></p>{{end}}
</main>
<footer>{{T "search.footer" "Results from DuckDuckGo, rebuilt without scripts."}}{{if .Q}} <a href="{{.Direct}}">{{T "search.open_ddg" "Open on duckduckgo.com"}}</a>{{end}}</footer>
</body></html>`))

// searchPageHTML renders the internal result page. Every value is
// escaped by html/template; URLs are http(s) or about:search.
func searchPageHTML(q string, results []SearchResult, more, errMsg string) string {
	type data struct {
		Q         string
		Results   []SearchResult
		More      htmltemplate.URL
		Direct    string
		Err       string
		NoResults htmltemplate.HTML
	}
	d := data{Q: q, Results: results, Err: errMsg}
	if q != "" && len(results) == 0 && errMsg == "" {
		d.NoResults = markupHTML(i18n.T("search.no_results", "No results for {q}.", "q", emph(q)))
	}
	if more != "" && q != "" {
		d.More = htmltemplate.URL("about:search?q=" + url.QueryEscape(q) + "&s=" + more)
	}
	if q != "" {
		d.Direct = "https://html.duckduckgo.com/html/?q=" + url.QueryEscape(q)
	}
	var buf bytes.Buffer
	if err := searchTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:search", err)
	}
	return buf.String()
}
