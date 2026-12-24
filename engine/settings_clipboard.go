package engine

import (
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strings"
	"time"

	"browser/internal/i18n"
	"browser/profile"
)

// The "Clipboard" section of about:settings (Privacy and security): the
// remembered clipboard-read decisions (clipboard_perm.go) per site, each
// changeable or reset to "ask", like camera and microphone.

var clipSettingsT = htmltemplate.Must(htmltemplate.New("clip").Funcs(i18n.Funcs()).Parse(`
{{define "s-clipboard"}}<p class="desc">{{T "settings.clipboard.desc" "Sites can always copy to the clipboard. Reading it (navigator.clipboard.read) asks first; your answers are listed here."}}</p>
{{if not .Sites}}<p class="note">{{T "settings.clipboard.none" "No site has a saved clipboard permission."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="opt" id="clip-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="origin" value="{{.Origin}}">
<span class="lab sname">{{.Origin}}{{if .Embargo}}<div class="desc">{{T "settings.perm.embargo" "Blocked from asking until {date} (prompts were dismissed)" "date" .Embargo}}</div>{{end}}</span>
<label>{{T "settings.clipboard.read" "Read the clipboard"}} <select name="read"><option value=""{{if eq .Read ""}} selected{{end}}>{{T "common.ask" "Ask"}}</option><option value="allow"{{if eq .Read "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Read "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.clipboard.reset_label" "Reset the clipboard permission of {site}" "site" .Origin}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}{{end}}`))

// ClipboardSiteSetting is one site's remembered clipboard-read state.
type ClipboardSiteSetting struct {
	Origin       string
	Read         profile.Toggle // "" = ask
	EmbargoUntil time.Time      // zero unless dismissed prompts embargo it
}

// ClipboardReadSites lists the sites with a clipboard-read decision or
// embargo, sorted by origin.
func ClipboardReadSites(ps *profile.PrefStore) []ClipboardSiteSetting {
	clipPermStore.mu.Lock()
	d := loadClipPermLocked(ps)
	clipPermStore.mu.Unlock()
	now := permNow().Unix()
	out := make([]ClipboardSiteSetting, 0, len(d.Origins))
	for o, r := range d.Origins {
		s := ClipboardSiteSetting{Origin: o, Read: r.Read}
		if r.Until > now {
			s.EmbargoUntil = time.Unix(r.Until, 0)
		}
		if s.Read == "" && s.EmbargoUntil.IsZero() {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Origin < out[j].Origin })
	return out
}

type clipSiteRow struct {
	ID, Origin, Read, Embargo string
}

func renderClipboardSettings(c *SettingsContext) htmltemplate.HTML {
	var rows []clipSiteRow
	for i, s := range ClipboardReadSites(c.Prefs) {
		row := clipSiteRow{ID: itoa(i), Origin: s.Origin, Read: string(s.Read)}
		if !s.EmbargoUntil.IsZero() {
			row.Embargo = i18n.Format(i18n.DateTime(s.EmbargoUntil.Local()))
		}
		rows = append(rows, row)
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	if err := clipSettingsT.ExecuteTemplate(&b, "s-clipboard", map[string]any{"C": c, "Sites": rows}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func clipboardSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil || f.Get("op") != "site" {
		return ""
	}
	o := canonPermOrigin(f.Get("origin"))
	if o == "" {
		return invalidSiteMsg()
	}
	if f.Get("do2") == "reset" {
		SetClipboardReadDecision(c.Prefs, o, profile.ToggleDefault) // also lifts an embargo
		return i18n.T("settings.clipboard.reset", "Reset the clipboard permission of {site}.", "site", o)
	}
	SetClipboardReadDecision(c.Prefs, o, profile.Toggle(f.Get("read")))
	return i18n.T("common.saved", "Saved.")
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "clipboard", Title: "Clipboard", TitleMsg: i18n.M("settings.section.clipboard", "Clipboard"), Group: SettingsGroupSites, Order: 612,
		Keywords: "clipboard paste read permission", Render: renderClipboardSettings, Action: clipboardSettingsAction})
}
