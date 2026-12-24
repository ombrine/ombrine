package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/i18n"
	"browser/profile"
)

// about:settings: "Notifications" (notifications.go): the sites with a
// remembered notifications decision, each with Ask/Allow/Block and Reset.

const notifSettingsTmpl = `
{{define "s-notifications"}}
{{if not .Sites}}<p class="note">{{T "settings.notifications.none" "No site may show notifications. Sites ask when you use them (for example a “turn on notifications” button); you can allow or block each one."}}</p>{{else}}
{{range .Sites}}<form action="about:settings" method="get" data-apply="change" class="sgrid" id="notif-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="op" value="site"><input type="hidden" name="origin" value="{{.Origin}}">
<span class="sname">{{.Origin}}{{if .Embargo}}<div class="desc">{{T "settings.perm.embargo" "Blocked from asking until {date} (prompts were dismissed)" "date" .Embargo}}</div>{{end}}</span>
<label>{{T "settings.notifications.label" "Notifications"}} <select name="v"><option value=""{{if eq .Value ""}} selected{{end}}>{{T "common.ask" "Ask"}}</option><option value="allow"{{if eq .Value "allow"}} selected{{end}}>{{T "common.allow" "Allow"}}</option><option value="block"{{if eq .Value "block"}} selected{{end}}>{{T "common.block" "Block"}}</option></select></label>
<button name="do2" value="reset" type="submit" aria-label="{{T "settings.notifications.reset_label" "Reset the notifications permission of {site}" "site" .Origin}}">{{T "common.reset" "Reset"}}</button></form>
{{end}}{{end}}
{{end}}`

var notifSettingsT = htmltemplate.Must(htmltemplate.New("notifications").Funcs(i18n.Funcs()).Parse(notifSettingsTmpl))

type notifSiteRow struct {
	ID, Origin, Value, Embargo string
}

func renderNotificationSettings(c *SettingsContext) htmltemplate.HTML {
	var rows []notifSiteRow
	for i, s := range NotificationPermissionSites(c.Prefs) {
		row := notifSiteRow{ID: itoa(i), Origin: s.Origin, Value: string(s.Value)}
		if !s.EmbargoUntil.IsZero() {
			row.Embargo = i18n.Format(i18n.DateTime(s.EmbargoUntil.Local()))
		}
		rows = append(rows, row)
		if len(rows) >= 200 {
			break
		}
	}
	var b strings.Builder
	if err := notifSettingsT.ExecuteTemplate(&b, "s-notifications", map[string]any{"C": c, "Sites": rows}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func notificationSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Prefs == nil || f.Get("op") != "site" {
		return ""
	}
	o := canonPermOrigin(f.Get("origin"))
	if o == "" {
		return invalidSiteMsg()
	}
	if f.Get("do2") == "reset" {
		if err := ClearNotificationPermissions(c.Prefs, o); err != nil {
			return savedMsg(err)
		}
		return i18n.T("settings.notifications.reset", "Reset the notifications permission of {site}.", "site", o)
	}
	return savedMsg(SetNotificationPermission(c.Prefs, o, profile.Toggle(f.Get("v"))))
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "notifications", Title: "Notifications", TitleMsg: i18n.M("settings.section.notifications", "Notifications"), Group: SettingsGroupSites,
		Keywords: "notification permission toast alert", Order: 620,
		Render: renderNotificationSettings, Action: notificationSettingsAction})
}
