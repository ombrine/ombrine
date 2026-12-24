package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"

	"browser/contentblock"
	"browser/internal/i18n"
	"browser/profile"
)

// The "Phishing and malware protection" section of about:settings: the
// threat lists of the content blocker's catalog (contentblock
// threat_lists.go), off until the user turns one on. They are stored in
// Prefs.BlockLists next to the ad lists (contentblock.WithThreatLists
// keeps the two apart).

var threatSettingsTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-threats"}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="lists">
<p class="desc">{{T "settings.threat_protection.desc" "Shows a warning before you open a site that one of these public lists reports for phishing, scams or malware, and blocks downloads from it. The lists are downloaded from their publishers and checked on this device: the addresses you visit are never sent to anyone. Nothing is downloaded until you turn a list on. The lists apply even where ads are not blocked."}}</p>
<div class="lists" role="group" aria-label="{{T "settings.threat_protection.lists" "Phishing and malware lists"}}">
{{range .Lists}}<div class="opt" id="thr-{{.ID}}" data-keywords="phishing malware safe browsing deceptive dangerous"><input type="checkbox" name="list" value="{{.ID}}" id="thr-in-{{.ID}}"{{if .Enabled}} checked{{end}}><span class="lab"><label for="thr-in-{{.ID}}" style="display:inline;margin:0">{{.Name}}</label>{{if .Recommended}} <span class="desc">{{T "settings.threat_protection.recommended" "(recommended)"}}</span>{{end}}{{if .Home}} · <a href="{{.Home}}" aria-label="{{T "settings.lists.website_label" "{name} website" "name" .Name}}">{{T "settings.lists.website" "website"}}</a>{{end}}<div class="desc">{{T "settings.threat_protection.kind_license" "{kind} · license {license}" "kind" .Kind "license" .License}}{{if .Detail}} · {{.Detail}}{{end}}</div>{{if .Err}}<div class="desc st-err">{{.Err}}</div>{{end}}</span><span class="{{if .Err}}st-err{{else if .OK}}st-ok{{end}}">{{.Status}}</span></div>
{{end}}</div>
<p class="desc">{{.Summary}}</p></form>
{{if .Offer}}<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="recommended"><div class="btns"><button type="submit">{{T "settings.threat_protection.turn_on" "Turn on the recommended lists"}}</button></div></form>{{end}}
<p class="desc">{{T "settings.threat_protection.lookalike" "The site information popup (the icon left of the address) also warns when an internationalized address imitates a popular site with lookalike letters. That check needs no list."}}</p>{{end}}
`))

type threatListView struct {
	ID, Name, Kind, License, Detail, Status, Err string
	Home                                         htmltemplate.URL
	Enabled, Recommended, OK                     bool
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "threat-protection", Title: "Phishing and malware protection", TitleMsg: i18n.M("settings.section.threat_protection", "Phishing and malware protection"),
		Group: SettingsGroupPrivacy, Order: 245, Keywords: "phishing malware safe browsing scam deceptive dangerous lookalike",
		Render: renderThreatSettings, Action: threatSettingsAction})
}

func renderThreatSettings(c *SettingsContext) htmltemplate.HTML {
	svc := c.ContentBlocker
	if svc == nil {
		return execSettings("s-placeholder", i18n.T("settings.threat_protection.unavailable", "Phishing and malware protection is not available in this window."))
	}
	st := svc.Status()
	ts := svc.ThreatStatus()
	now := time.Now()
	var lists []threatListView
	on := 0
	held := FirstRunNetworkHeld(c.Profile) || FirstRunHeldNow()
	for _, l := range st.Lists {
		if l.Threat == contentblock.ThreatNone {
			continue
		}
		v := threatListView{ID: l.ID, Name: ContentListName(l.ID), License: l.License, Enabled: l.Enabled, Recommended: l.Recommended}
		v.Kind = i18n.T("settings.threat_protection.kind_phishing", "phishing and scams")
		if l.Threat == contentblock.ThreatMalware {
			v.Kind = i18n.T("settings.threat_protection.kind_malware", "malware")
		}
		if l.Homepage != "" {
			v.Home = safeLink(l.Homepage)
		}
		v.Detail, v.Status, v.Err, v.OK = threatListStateHeld(st.Storage, l, ts.Lists[l.ID], now, held)
		if l.Enabled {
			on++
		}
		lists = append(lists, v)
	}
	sum := i18n.T("settings.threat_protection.off", "Off: no list is turned on.")
	if on > 0 {
		ix := ts.Index
		sum = i18n.T("settings.threat_protection.summary", "{hosts, plural, one {# site} other {# sites}} and {urls, plural, one {# address} other {# addresses}} listed (about {mem} of memory).",
			"hosts", ix.Hosts, "urls", ix.URLs, "mem", approxMem(ix.ApproxMemBytes))
		if ix.Hosts+ix.URLs == 0 {
			sum = i18n.T("settings.threat_protection.not_loaded", "The lists you turned on are not loaded yet.")
		}
	}
	var buf bytes.Buffer
	if err := threatSettingsTemplates.ExecuteTemplate(&buf, "s-threats", map[string]any{"C": c, "Lists": lists,
		"Summary": sum, "Offer": on == 0}); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// threatListState describes one threat list's state.
func threatListState(storage string, l contentblock.ListStatus, ts contentblock.ThreatListStats, now time.Time) (detail, status, errText string, ok bool) {
	return threatListStateHeld(storage, l, ts, now, false)
}

func threatListStateHeld(storage string, l contentblock.ListStatus, ts contentblock.ThreatListStats, now time.Time, held bool) (detail, status, errText string, ok bool) {
	var parts []string
	if n := ts.Entries(); n > 0 {
		parts = append(parts, i18n.T("settings.threat_protection.entries", "{n, plural, one {# entry} other {# entries}}", "n", n))
		if ts.Broad > 0 {
			parts = append(parts, i18n.T("settings.threat_protection.broad", "{n} skipped (popular sites)", "n", ts.Broad))
		}
	}
	if !l.Updated.IsZero() {
		parts = append(parts, i18n.T("settings.threat_protection.updated", "updated {when}", "when", ago(now, l.Updated)))
	}
	if l.Error != "" && l.Enabled {
		errText = listFailedText(l)
	}
	switch {
	case !l.Enabled:
		status = i18n.T("common.off", "Off")
	case l.Downloading:
		status = listStatusDownloading()
	case l.Error != "":
		status = listStatusFailed()
	case l.Stored:
		status, ok = i18n.T("common.on", "On"), true
	case storage == "read-only":
		status = listStatusNotDownloaded()
		parts = append(parts, listRegularWindows())
	case held:
		status = listStatusNotDownloaded()
	default:
		status = listStatusQueued()
	}
	return strings.Join(parts, " · "), status, errText, ok
}

func threatSettingsAction(c *SettingsContext, f url.Values) string {
	var threats []string
	switch f.Get("op") {
	case "recommended":
		threats = contentblock.RecommendedThreatLists()
	case "lists":
		for _, id := range f["list"] {
			if contentblock.IsThreatList(id) {
				threats = append(threats, id)
			}
			if len(threats) >= 32 {
				break
			}
		}
	default:
		return ""
	}
	err := c.Prefs.Update(func(p *profile.Prefs) {
		p.BlockLists = contentblock.WithThreatLists(p.BlockLists, threats)
	})
	if err == nil && len(threats) > 0 {
		return i18n.T("settings.threat_protection.saved", "Saved. The lists are downloaded now and kept up to date.")
	}
	return savedMsg(err)
}
