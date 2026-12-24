package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/url"
	"strings"
	"time"

	"browser/doh"
	"browser/internal/i18n"
	"browser/netload"
)

// The error page of a navigation that failed because secure DNS ("DNS
// over HTTPS only") could not reach its server (netload.SecureDNSError).
// It says why, and offers links (keyboard-followable): "Try again" (the
// address itself), "Use network DNS for 5 minutes" (the settings'
// network sign-in bypass, then the navigation again) and "Secure DNS
// settings" (about:settings#secure-dns, to change the provider or the
// mode). The last two are about:securednsaction?token=...&do=... links
// which, as for the other interstitials (httpsonly.go), work only from
// this page itself, while it is current, with transient activation from
// input made after its input delay, and once: a site cannot change how
// names are resolved nor open the settings.

// secureDNSBypassFor is the bypass the error page offers (the settings'
// "Use network DNS for 5 minutes").
const secureDNSBypassFor = 5 * time.Minute

// secureDNSErrState is the page's current secure DNS error page.
type secureDNSErrState struct {
	doc   *docState
	token string
	req   navRequest // the navigation to replay after the bypass (GET)
}

// secureDNSErrorPageHTML is the page without the privileged actions
// (frames, and pages built without a Page).
func secureDNSErrorPageHTML(u string, err error) (string, bool) {
	var se *netload.SecureDNSError
	if !errors.As(err, &se) {
		return "", false
	}
	return secureDNSPage(u, se, "", false), true
}

// secureDNSPageHTML is the top-level error page with its actions.
func (p *Page) secureDNSPageHTML(ds *docState, req navRequest, u *url.URL, err error) (string, bool) {
	var se *netload.SecureDNSError
	if !errors.As(err, &se) || u == nil {
		return "", false
	}
	p.sdnsErr = secureDNSErrState{}
	var b [16]byte
	if _, rerr := rand.Read(b[:]); rerr != nil {
		return secureDNSPage(u.String(), se, "", false), true
	}
	bypass := false
	if prof := p.cfg.Profile; prof != nil {
		if r, _ := prof.SecureDNS(); r != nil && r.Mode() == doh.ModeStrict {
			bypass = true
		}
	}
	target := ""
	if s := strings.ToLower(u.Scheme); s == "http" || s == "https" {
		target = u.String()
	}
	// replayed like HTTPS-Only's "Continue": a GET keeping the original
	// initiator (a POST is not resubmitted)
	p.sdnsErr = secureDNSErrState{doc: ds, token: hex.EncodeToString(b[:]),
		req: navRequest{url: target, replace: true, initiator: req.initiator}}
	return secureDNSPage(u.String(), se, p.sdnsErr.token, bypass && target != ""), true
}

// secureDNSPage builds the page; token "" leaves out the privileged
// links, bypass offers the network sign-in bypass.
func secureDNSPage(u string, se *netload.SecureDNSError, token string, bypass bool) string {
	prov := se.Provider
	if prov == "" {
		prov = i18n.T("securedns_errpage.your_provider", "your secure DNS provider")
	}
	bypassLabel := i18n.T("securedns_errpage.bypass", "Use network DNS for 5 minutes")
	settingsPath := i18n.T("securedns_errpage.settings_path", "Settings → Secure DNS")
	title := i18n.T("securedns_errpage.title", "Secure DNS is not available")
	var body string
	if se.Captive {
		title = i18n.T("securedns_errpage.captive_title", "This network may need you to sign in")
		body = `<p>` + html.EscapeString(i18n.T("securedns_errpage.captive_text", "The browser is set to look up sites only with secure DNS ({provider}), and the network does not let it through.", "provider", prov)) + ` ` +
			html.EscapeString(i18n.T("securedns_errpage.captive_wifi", "Hotel, airport, train and café Wi-Fi often block everything until you sign in on their page, which secure DNS can't find.")) + `</p>`
		if bypass {
			body += `<p>` + string(markupHTML(i18n.T("securedns_errpage.captive_howto_bypass", "To sign in, choose {action} below, then load any http:// page to get the sign-in page.", "action", emph(bypassLabel)))) + ` `
		} else {
			body += `<p>` + string(markupHTML(i18n.T("securedns_errpage.captive_howto", "To sign in: open {settings} and choose {action}, then load any http:// page to get the sign-in page.", "settings", emph(settingsPath), "action", emph(bypassLabel)))) + ` `
		}
		body += html.EscapeString(i18n.T("securedns_errpage.captive_other", "If this network blocks secure DNS for good, choose another provider, or \"On, with your network's DNS when it fails\", in the Secure DNS settings.")) + `</p>`
	} else {
		body = `<p>` + html.EscapeString(i18n.T("securedns_errpage.down_text", "The browser is set to look up sites only with secure DNS ({provider}), and the server could not be reached.", "provider", prov)) + ` ` +
			string(markupHTML(i18n.T("securedns_errpage.down_howto", "Check that you are connected to the internet, then try again. You can choose another provider, or change the mode, in {settings}.", "settings", emph(settingsPath)))) + `</p>`
	}
	detail := ""
	if se.Err != nil {
		detail = `<p class="d">` + html.EscapeString(truncateUTF8(se.Err.Error(), 400)) + `</p>`
	}
	var acts []string
	if pu, err := url.Parse(u); err == nil && (strings.EqualFold(pu.Scheme, "http") || strings.EqualFold(pu.Scheme, "https")) {
		acts = append(acts, `<a class="btn" id="sdns-retry" href="`+html.EscapeString(pu.String())+`">`+html.EscapeString(i18n.T("common.retry", "Try again"))+`</a>`)
	}
	if token != "" {
		if bypass {
			acts = append(acts, `<a class="btn alt" id="sdns-bypass" href="about:securednsaction?do=bypass&amp;token=`+token+`">`+html.EscapeString(bypassLabel)+`</a>`)
		}
		acts = append(acts, `<a class="btn alt" id="sdns-settings" href="about:securednsaction?do=settings&amp;token=`+token+`">`+html.EscapeString(i18n.T("securedns_errpage.settings_link", "Secure DNS settings"))+`</a>`)
	}
	actions := ""
	if len(acts) > 0 {
		actions = `<p class="acts">` + strings.Join(acts, " ") + `</p>`
		if bypass && token != "" {
			actions += `<p class="d">` + html.EscapeString(i18n.T("securedns_errpage.bypass_note", "Network DNS: your network sees the names of the sites you visit for 5 minutes; secure DNS resumes afterwards.")) + `</p>`
		}
	}
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><title>` + html.EscapeString(title) + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555} .d{color:#666;font-size:13px}
a.btn{display:inline-block;margin:4px 8px 4px 0;padding:8px 18px;background:#1a73e8;color:#fff;border-radius:4px;text-decoration:none}
a.btn.alt{background:#e8eaed;color:#1a3e8a}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>` + html.EscapeString(title) + `</h1><p><code>` + html.EscapeString(truncateUTF8(u, 512)) +
		`</code></p>` + body + actions + detail + `</div></body></html>`
}

// secureDNSAction handles the error page's privileged links.
func (p *Page) secureDNSAction(req navRequest, u *url.URL) {
	ds := req.source
	st := p.sdnsErr
	q := u.Query()
	ok := ds != nil && ds == p.cur && ds == st.doc && st.token != "" &&
		q.Get("token") == st.token && ds.activationAfterShown()
	if !ok {
		p.console("error", "not allowed to change secure DNS: "+redactURL(u))
		return
	}
	switch q.Get("do") {
	case "settings":
		p.sdnsErr = secureDNSErrState{}
		ds.consumeActivation()
		p.navigate(navRequest{url: "about:settings#secure-dns"}) // browser-initiated
		p.notifyURL(false)
	case "bypass":
		var r *doh.Resolver
		if prof := p.cfg.Profile; prof != nil {
			r, _ = prof.SecureDNS()
		}
		if r == nil || r.Mode() != doh.ModeStrict || st.req.url == "" {
			p.console("error", "secure DNS is not in strict mode: nothing to bypass")
			return
		}
		p.sdnsErr = secureDNSErrState{}
		ds.consumeActivation()
		r.Bypass(secureDNSBypassFor)
		p.navigate(st.req)
		p.notifyURL(false)
	default:
		p.console("error", "unknown secure DNS action: "+redactURL(u))
	}
}
