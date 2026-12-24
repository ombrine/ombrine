package engine

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"html"
	"net/url"

	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// HTTPS-Only mode (profile.Prefs.HTTPSOnly; netload/httpsonly.go): every
// top-level http navigation, and each http redirect hop of it, is
// upgraded to https unless the host is local (netload.HTTPSOnlyExempt)
// or the user continued to the site over http before
// (profile.SiteSettings.InsecureHTTP). When the secure connection fails
// the page shows an interstitial whose "Continue to HTTP site" link
// (about:httpsonlyproceed?token=...) remembers the choice for the site
// and loads it over http. As for the other interstitials, the link works
// only from the interstitial itself, while it is current, with transient
// activation from input made after its input delay, and once. Frames are
// not upgraded: an http frame in an upgraded page is mixed content.

// httpsOnlyState is the page's current HTTPS-Only interstitial.
type httpsOnlyState struct {
	doc    *docState
	token  string
	target *url.URL   // the http URL
	req    navRequest // the navigation to replay over http (GET)
}

// httpsOnlyHook returns the netload.Request.UpgradeHTTP of a top-level
// navigation, nil when HTTPS-Only mode is off (or without a profile).
func (p *Page) httpsOnlyHook() func(*url.URL) bool {
	prof := p.cfg.Profile
	if prof == nil {
		return nil
	}
	ps := prof.Prefs()
	if !ps.Get().HTTPSOnly {
		return nil
	}
	return ps.HTTPSOnlyFor
}

// httpsOnlyPageHTML is the interstitial for a failed upgrade.
func (p *Page) httpsOnlyPageHTML(ds *docState, req navRequest, err error) string {
	var he *netload.HTTPSOnlyError
	if !errors.As(err, &he) || he.URL == nil {
		return errorPageHTML(req.url, err)
	}
	var b [16]byte
	if _, rerr := rand.Read(b[:]); rerr != nil {
		return errorPageHTML(he.URL.String(), err)
	}
	// replayed like the content blocker's "Proceed": a GET of the http
	// URL keeping the original initiator (a POST is not resubmitted)
	r := navRequest{url: he.URL.String(), replace: true, initiator: req.initiator}
	p.hso = httpsOnlyState{doc: ds, token: hex.EncodeToString(b[:]), target: he.URL, req: r}
	host := he.URL.Hostname()
	title := html.EscapeString(i18n.T("httpsonly.title", "Secure site not available"))
	return `<!DOCTYPE html><html lang="` + i18n.Current().Tag() + `"><head><title>` + title + `</title><style>
body{font-family:sans-serif;background:#f5f5f7;color:#222;margin:0}
.box{max-width:640px;margin:12vh auto;padding:32px;background:#fff;border-radius:8px;box-shadow:0 1px 4px rgba(0,0,0,.15)}
h1{font-size:22px;margin:0 0 12px} p{line-height:1.5} code{word-break:break-all;color:#555}
a.btn{display:inline-block;margin-top:12px;padding:8px 18px;background:#1a73e8;color:#fff;border-radius:4px;text-decoration:none}
.why{color:#666;font-size:13px}
` + internalDarkCSS + `</style></head><body><div class="box"><h1>` + title + `</h1>
<p>` + string(markupHTML(i18n.T("httpsonly.text", "HTTPS-Only mode is on, and {host} could not be reached over a secure connection.", "host", emph(truncateUTF8(host, 253))))) + `</p>
<p>` + html.EscapeString(i18n.T("httpsonly.why", "The site probably does not support HTTPS. It is also possible that someone on your network is blocking the secure connection. Over plain HTTP, others on the network can see and change what you send and receive.")) + `</p>
<p><code>` + html.EscapeString(truncateUTF8(he.URL.Redacted(), 512)) + `</code></p>
<p class="why">` + html.EscapeString(truncateUTF8(he.Err.Error(), 300)) + `</p>
<p><a class="btn" href="about:httpsonlyproceed?token=` + p.hso.token + `">` + html.EscapeString(i18n.T("httpsonly.continue", "Continue to HTTP site")) + `</a></p>
<p class="why">` + html.EscapeString(i18n.T("httpsonly.remembered", "Your choice is remembered for this site. You can change it in Settings, HTTPS-Only mode.")) + `</p></div></body></html>`
}

// httpsOnlyProceed handles the interstitial's "Continue to HTTP site".
func (p *Page) httpsOnlyProceed(req navRequest, u *url.URL) {
	ds := req.source
	st := p.hso
	ok := ds != nil && ds == p.cur && ds == st.doc && st.token != "" && st.target != nil &&
		u.Query().Get("token") == st.token && ds.activationAfterShown()
	if !ok {
		p.console("error", "not allowed to bypass HTTPS-Only mode: "+redactURL(u))
		return
	}
	p.hso = httpsOnlyState{}
	ds.consumeActivation()
	if prof := p.cfg.Profile; prof != nil {
		if site := profile.SiteKey(st.target); site != "" {
			_ = prof.Prefs().AllowInsecureHTTP(site)
		}
	}
	p.navigate(st.req)
	p.notifyURL(false)
}
