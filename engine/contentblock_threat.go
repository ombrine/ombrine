package engine

import (
	"html"
	"net/url"
	"strings"

	"browser/contentblock"
	"browser/internal/i18n"
	"browser/netload"
)

// Phishing and malware warnings (contentblock threat lists). A top-level
// navigation to a host on an enabled threat list fails in netload like a
// $document block (net::ERR_BLOCKED_BY_CLIENT); the block page then
// becomes a full-page red warning, "Deceptive site ahead" or "Dangerous
// site", naming the list. "Go back" leaves (history back, or the new tab
// page in a fresh tab); "Continue to the site (unsafe)" sits behind a
// Details expander and, with the block page's single-use token and a
// user activation after the input delay (cbProceed), lets the matched
// list entry through for the session (Service.AllowThreat: the listed
// host, or only the listed pages of a shared host). Downloads from listed
// hosts are refused even then: netload refuses download requests, and
// navigations that turn into downloads are checked here
// (threatDownloadRefused).

// cbThreatPage returns the warning page when the navigation to u was
// stopped by a threat list (blocked is the URL that matched: a redirect
// hop's). The block page state (token, URL, host) is already set.
func (p *Page) cbThreatPage(u, blocked *url.URL) (string, bool) {
	svc := p.contentBlocker()
	if svc == nil {
		return "", false
	}
	// entries the user went past already do not warn again: a $document
	// rule matching the site too shows the ordinary block page next
	m, ok := svc.ThreatWarning(blocked)
	if !ok {
		return "", false
	}
	p.cb.blockThreat, p.cb.threatURL = true, blocked
	return threatPageHTML(u, blocked, m, p.cb.blockToken), true
}

// threatPageHTML builds the warning. Everything shown comes from the
// browser (catalog names and links) or is escaped (the URL).
func threatPageHTML(u, blocked *url.URL, m contentblock.ThreatMatch, token string) string {
	host := emph(cbSafeText(blocked.Hostname(), 256))
	title := i18n.T("contentblock_threat.phishing_title", "Deceptive site ahead")
	head := title
	body := string(markupHTML(i18n.T("contentblock_threat.phishing_text", "Attackers on {host} may trick you into doing something dangerous, like installing software or revealing personal information such as passwords, phone numbers or card numbers.", "host", host)))
	if m.Category == contentblock.ThreatMalware {
		title, head = i18n.T("contentblock_threat.malware_title", "Dangerous site"), i18n.T("contentblock_threat.malware_head", "The site ahead contains malware")
		body = string(markupHTML(i18n.T("contentblock_threat.malware_text", "Attackers currently on {host} might try to install dangerous programs on your computer that steal or delete your information (for example photos, passwords, messages and card numbers).", "host", host)))
	}
	if m.URL {
		body += " " + html.EscapeString(i18n.T("contentblock_threat.url_listed", "The listed address is this page, not necessarily the whole site."))
	}
	title, head = html.EscapeString(title), html.EscapeString(head)
	list, home := ContentListName(m.List), ""
	if l, ok := contentblock.LookupList(m.List); ok && l.Homepage != "" {
		home = string(safeLink(l.Homepage))
	}
	listHTML := html.EscapeString(list)
	if home != "" {
		listHTML = `<a href="` + html.EscapeString(home) + `">` + listHTML + `</a>`
	}
	redirect := ""
	if blocked.String() != u.String() { // (BlockedError carries its own copy)
		redirect = `<p>` + strings.Replace(html.EscapeString(i18n.T("contentblock_threat.redirected", "The page you opened redirected to {url}.", "url", "\uE002")), "\uE002", `<code>`+html.EscapeString(truncateUTF8(blocked.Redacted(), 512))+`</code>`, 1) + `</p>`
	}
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><meta charset="utf-8"><title>` + title + `</title><style>
:root{color-scheme:light}
body{font-family:sans-serif;background:#b3261e;color:#fff;margin:0}
.box{max-width:640px;margin:14vh auto 6vh;padding:0 28px}
.icon{width:56px;height:56px;border-radius:50%;background:#fff;color:#b3261e;font:bold 40px/56px sans-serif;text-align:center;margin-bottom:24px}
h1{font-size:28px;font-weight:normal;margin:0 0 16px} p{line-height:1.55;font-size:15px}
code{word-break:break-all;color:#fde7e4}
a{color:#fff}
.btns{margin:28px 0 20px}
a.btn{display:inline-block;padding:9px 22px;background:#fff;color:#b3261e;border-radius:4px;text-decoration:none;font-weight:bold}
details{margin-top:8px;font-size:14px} summary{cursor:pointer;text-decoration:underline}
details p{font-size:14px;color:#fde7e4}
a.unsafe{color:#fff}
</style></head><body><div class="box"><div class="icon">!</div><h1>` + head + `</h1>
<p>` + body + `</p>
<p><code>` + html.EscapeString(truncateUTF8(u.Redacted(), 512)) + `</code></p>` + redirect + `
<div class="btns"><a class="btn" href="about:cbproceed?action=back&amp;token=` + token + `">` + html.EscapeString(i18n.T("contentblock_threat.go_back", "Go back")) + `</a></div>
<details><summary>` + html.EscapeString(i18n.T("contentblock_threat.details", "Details")) + `</summary>
<p>` + strings.Replace(html.EscapeString(i18n.T("contentblock_threat.on_list", "This site is on the list {list}, which you turned on in Settings, Phishing and malware protection. The list is downloaded from its publisher and checked on this device: the addresses you visit are not sent to anyone.", "list", "\uE002")), "\uE002", listHTML, 1) + `</p>
<p>` + html.EscapeString(i18n.T("contentblock_threat.mistake", "If you think the site is listed by mistake, tell the list's maintainers. Downloads from it stay blocked.")) + `</p>
<p><a class="unsafe" href="about:cbproceed?token=` + token + `">` + html.EscapeString(i18n.T("contentblock_threat.continue_unsafe", "Continue to the site anyway (unsafe)")) + `</a></p>
</details></div></body></html>`
}

// cbThreatBack handles the warning page's "Go back": the block page
// itself, while current, with its unused token. It goes back in the
// session history, or to the new tab page when there is nothing to go
// back to.
func (p *Page) cbThreatBack(req navRequest, u *url.URL) bool {
	q := u.Query()
	if q.Get("action") != "back" {
		return false
	}
	ds := req.source
	if ds == nil || ds != p.cur || ds != p.cb.blockDoc || p.cb.blockToken == "" || q.Get("token") != p.cb.blockToken {
		p.console("error", "not allowed: "+redactURL(u))
		return true
	}
	p.cb.blockToken = ""
	if p.histIdx > 0 {
		p.historyGo(-1)
		return true
	}
	p.navigate(navRequest{url: "about:newtab", replace: true})
	p.notifyURL(false)
	return true
}

// threatDownloadURLs collects the URLs a download is checked against:
// urls, every URL of resp (redirect hops), and the document that started
// it and its top-level document (a listed page the user went past the
// warning for may not hand out data: or blob: files, or send the browser
// to an unlisted host for them). Nil values are skipped later.
func threatDownloadURLs(src *docState, resp *netload.Response, urls ...*url.URL) []*url.URL {
	if resp != nil {
		urls = append(urls, resp.URL)
		urls = append(urls, resp.URLList...)
	}
	if src != nil {
		urls = append(urls, src.url)
		if top := src.top(); top != nil {
			urls = append(urls, top.url)
		}
	}
	return urls
}

// threatDownloadRefused reports (and logs) a navigation response that
// would become a download from a host on a threat list.
func (p *Page) threatDownloadRefused(urls ...*url.URL) bool {
	svc := p.contentBlocker()
	if svc == nil {
		return false
	}
	for _, u := range urls {
		if u == nil {
			continue
		}
		if m, ok := svc.ThreatFor(u); ok {
			p.console("error", "Download of "+redactURL(u)+" blocked: the site is on the "+m.Category.String()+
				" list "+contentblock.ListName(m.List)+" ("+netload.ErrBlockedByClient.Error()+")")
			return true
		}
	}
	return false
}
