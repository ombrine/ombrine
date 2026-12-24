package engine

import (
	htmltemplate "html/template"
	"runtime"
	"runtime/debug"
	"strings"

	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/netload"
)

// The "Your profile" section (You and your data) and the "About
// Ombrine" section (About) of about:settings.

var aboutSettingsTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-profile"}}<div class="opt" data-keywords="folder directory location disk private"><span class="lab">{{T "settings.profile.folder" "Profile folder"}}<div class="desc">{{if .Private}}{{T "settings.profile.private" "Private window: this profile is kept in memory and nothing is written to disk. It is gone when the window closes."}}{{else}}{{T "settings.profile.folder_desc" "Cookies, history, bookmarks, passwords, settings and the cache are kept here."}}{{end}}</div></span>{{if not .Private}}<code class="sname">{{.Dir}}</code>{{end}}</div>{{end}}

{{define "s-about"}}<div class="opt" data-keywords="version build release"><span class="lab">{{T "settings.about.version" "{name} version" "name" .Name}}</span><span>{{.Version}}</span></div>
<div class="opt" data-keywords="website home page"><span class="lab">{{T "settings.about.website" "Website"}}</span><span>{{.Website}}</span></div>
<div class="opt"><span class="lab">{{T "settings.about.built_with" "Built with"}}</span><span>{{.Go}} · {{.Platform}}</span></div>
<div class="opt" data-keywords="user agent ua identity"><span class="lab">{{T "settings.about.ua" "User agent"}}<div class="desc">{{T "settings.about.ua_desc" "What sites are told about the browser."}}</div><div class="desc sname">{{.UA}}</div></span></div>
<div class="opt" data-keywords="telemetry tracking phone home privacy statistics crash reports"><span class="lab">{{T "settings.about.no_telemetry" "No telemetry"}}<div class="desc">{{.Contacts}}</div></span></div>
<div class="opt" data-keywords="credits licence license open source third party notices copyright"><span class="lab">{{T "settings.about.credits" "Open source credits"}}<div class="desc">{{T "settings.about.credits_desc" "{name} is open source software under the Apache License 2.0 and includes code and data from other projects." "name" .Name}}</div></span><a href="about:credits">{{T "settings.about.licences" "Licences and notices"}}</a></div>{{end}}
`))

func init() {
	RegisterSettingsSection(SettingsSection{ID: "profile", Title: "Your profile", TitleMsg: i18n.M("settings.section.profile", "Your profile"), Group: SettingsGroupYou, Order: 10,
		Keywords: "profile data folder",
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execAbout("s-profile", map[string]any{"Private": c.Profile.InMemory(), "Dir": c.Profile.Dir()})
		}})
	RegisterSettingsSection(SettingsSection{ID: "about", Title: "About " + brand.Name, TitleMsg: i18n.M("settings.section.about", "About {name}"), Group: SettingsGroupAbout, Order: 100,
		Keywords: "version",
		Render: func(c *SettingsContext) htmltemplate.HTML {
			return execAbout("s-about", map[string]any{"Name": brand.Name, "Website": brand.Website, "Version": buildVersion(), "Go": runtime.Version(),
				"Platform": runtime.GOOS + "/" + runtime.GOARCH, "UA": netload.DefaultUserAgent, "Contacts": selfContactsText(c.Prefs)})
		}})
}

func execAbout(name string, data any) htmltemplate.HTML {
	var b strings.Builder
	if err := aboutSettingsTemplates.ExecuteTemplate(&b, name, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(b.String())
}

// buildVersion describes the build from the binary's build information:
// the module version, else the VCS revision and date.
func buildVersion() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return i18n.T("settings.about.dev_build", "development build")
	}
	if v := bi.Main.Version; v != "" && v != "(devel)" {
		return v
	}
	var rev, when string
	dirty := false
	for _, s := range bi.Settings {
		switch s.Key {
		case "vcs.revision":
			rev = s.Value
		case "vcs.time":
			when = s.Value
		case "vcs.modified":
			dirty = s.Value == "true"
		}
	}
	if rev == "" {
		return i18n.T("settings.about.dev_build", "development build")
	}
	if len(rev) > 12 {
		rev = rev[:12]
	}
	out := i18n.T("settings.about.dev_build", "development build") + " " + rev
	if i := strings.IndexByte(when, 'T'); i > 0 {
		out += " (" + when[:i] + ")"
	}
	if dirty {
		out += ", " + i18n.T("settings.about.modified", "modified")
	}
	return out
}
