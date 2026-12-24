package ui

import (
	"net/url"

	"browser/contentblock"
	"browser/engine"
	"browser/internal/i18n"
)

// Site information warnings: a host on one of the enabled phishing and
// malware lists (the user went past the warning page), and an
// internationalized host whose letters imitate a popular site
// (contentblock.Lookalike; the address bar shows such hosts in punycode,
// so the warning names the site they imitate).

// siteWarnings returns the warning rows of the site information popup
// for u (none for most sites).
func (b *Browser) siteWarnings(u *url.URL) []popItem {
	if u == nil || u.Host == "" {
		return nil
	}
	switch u.Scheme {
	case "http", "https":
	default:
		return nil
	}
	var items []popItem
	if svc := b.contentBlocker(); svc != nil {
		if m, ok := svc.ThreatFor(u); ok {
			label := i18n.T("siteinfo_threat.deceptive", "Deceptive site: {list}", "list", engine.ContentListName(m.List))
			if m.Category == contentblock.ThreatMalware {
				label = i18n.T("siteinfo_threat.malware", "Malware site: {list}", "list", engine.ContentListName(m.List))
			}
			items = append(items, popItem{kind: itemSecurity, id: "threat", icon: siteInsecure, label: clipRunes(label, 120)})
		}
	}
	if target, ok := contentblock.Lookalike(u.Hostname()); ok {
		items = append(items, popItem{kind: itemSecurity, id: "lookalike", icon: siteInsecure,
			label: i18n.T("siteinfo_threat.lookalike", "Looks like {site} but is another site", "site", target)})
	}
	return items
}

// siteWarnCache remembers whether a URL has site warnings, for the site
// icon painted with every toolbar frame.
type siteWarnCache struct {
	url    string
	ix     *contentblock.ThreatIndex // the threat index the answer used
	danger bool
}

// siteDanger reports whether the page at raw has a site warning: the
// site icon then shows the warning triangle, never the padlock.
func (b *Browser) siteDanger(raw string) bool {
	var ix *contentblock.ThreatIndex
	svc := b.contentBlocker()
	if svc != nil {
		ix = svc.ThreatIndex()
	}
	c := &b.siteWarn
	if c.url == raw && c.ix == ix && raw != "" {
		return c.danger
	}
	u, err := url.Parse(raw)
	c.url, c.ix, c.danger = raw, ix, err == nil && len(b.siteWarnings(u)) > 0
	return c.danger
}

// demoteSecurity rewrites the connection row of a site with warnings:
// an encrypted connection to a deceptive site is no reassurance.
func demoteSecurity(sec popItem) popItem {
	if sec.icon == siteSecure {
		sec.icon, sec.label = siteNone, i18n.T("siteinfo_threat.demoted", "Encrypted, but flagged as unsafe")
	}
	return sec
}
