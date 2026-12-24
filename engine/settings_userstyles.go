package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/contentblock"
	"browser/internal/i18n"
)

// "Site styles" in about:settings: the user's own CSS per site
// (contentblock/userstyles.go). The site information popup opens it at
// about:settings?style=SITE#site-styles ("Custom CSS for this site");
// the section lists every site with a style. Saving applies the style to
// the site's open pages at once; the problems the browser finds in the
// CSS are listed under the editor.

func init() {
	RegisterSettingsSection(SettingsSection{ID: "site-styles", Title: "Site styles", TitleMsg: i18n.M("settings.section.site_styles", "Site styles"), Group: SettingsGroupSites, Order: 620,
		Keywords: "custom css user style stylesheet",
		Render:   renderUserStyles, Action: userStylesAction})
	viewKeys["settings"]["style"] = true
}

const maxUserStyleRows = 500

type userStyleRow struct {
	Site, Preview string
}

type userStyleIssue struct {
	Line      int
	Text, Msg string
}

var userStylesTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-userstyles"}}<p class="desc">{{.Intro}}{{if .ReadOnly}} {{T "settings.site_styles.read_only" "Private window: changes apply in this window only."}}{{end}}</p>
{{with .Edit}}<form action="about:settings" method="get" id="style-editor">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}">
<h4 style="margin:12px 0 4px">{{T "settings.site_styles.editor_title" "Custom CSS for {site}" "site" .Site}}</h4>
<textarea name="css" rows="14" spellcheck="false" autofocus style="width:100%;box-sizing:border-box;font-family:monospace;font-size:13px" placeholder="body { font-size: 18px !important; }">{{.CSS}}</textarea>
<div class="btns"><button type="submit" name="op" value="save">{{T "settings.site_styles.apply" "Apply"}}</button> <button type="submit" name="op" value="close">{{T "common.close" "Close"}}</button>{{if .CSS}} <button type="submit" class="link danger" name="op" value="remove">{{T "settings.site_styles.remove" "Remove style"}}</button>{{end}}</div></form>
{{if .Issues}}<style>table.ust td{color:#c5221f}@media (prefers-color-scheme: dark){:root table.ust td{color:#f28b82}}</style>
<table class="sites ust" style="margin-top:8px;font-size:13px"><tr><th>{{T "settings.site_styles.line" "Line"}}</th><th>CSS</th><th>{{T "settings.site_styles.problem" "Problem"}}</th></tr>
{{range .Issues}}<tr><td>{{.Line}}</td><td><code>{{.Text}}</code></td><td>{{.Msg}}</td></tr>{{end}}</table>
<p class="desc">{{T "settings.site_styles.skipped" "The browser skips these parts; the rest of the style applies."}}</p>{{else if .CSS}}<p class="desc">{{T "settings.site_styles.no_problems" "No problems found."}}</p>{{end}}{{end}}
{{if .Rows}}<div style="margin-top:12px">{{range .Rows}}<form action="about:settings" method="get" class="opt">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><span class="lab">{{.Site}}<div class="desc"><code>{{.Preview}}</code></div></span><button type="submit" name="op" value="edit">{{T "common.edit" "Edit"}}</button><button type="submit" class="link danger" name="op" value="remove">{{T "common.remove" "Remove"}}</button></form>
{{end}}</div>{{if .More}}<p class="desc">{{.More}}</p>{{end}}{{end}}
<form action="about:settings" method="get" style="margin-top:8px">{{.C.Hidden}}<input type="hidden" name="op" value="edit">
<div class="opt"><span class="lab">{{T "settings.site_styles.add" "Add a style for a site"}}<input type="text" class="wide" name="site" value="" placeholder="example.com"></span><input type="submit" value="{{T "settings.site_styles.edit" "Edit…"}}"></div></form>{{end}}
`))

func renderUserStyles(c *SettingsContext) htmltemplate.HTML {
	svc := c.ContentBlocker
	if svc == nil {
		return execSettings("s-placeholder", i18n.T("settings.site_styles.unavailable", "Site styles are not available in this window."))
	}
	d := map[string]any{"C": c, "ReadOnly": svc.Status().Storage == "read-only"}
	d["Intro"] = markupMsg(i18n.T("settings.site_styles.intro", "Your own CSS for a site, applied to all its pages (subdomains included) on top of the site's styles, whether content blocking is on or not. Use {important} to win over the site's rules. Open it for the current site from the site information button left of the address.",
		"important", markupArg(0)), markupTag("code", "", "!important"))
	if site := contentblock.UserStyleSite(c.Query.Get("style")); site != "" {
		text := svc.UserStyle(site)
		if t, ok := c.Query["\x01css"]; ok && len(t) == 1 {
			text = t[0] // the text just submitted (kept when it could not be saved)
		}
		var issues []userStyleIssue
		for _, is := range contentblock.CheckUserCSS(text) {
			issues = append(issues, userStyleIssue{Line: is.Line, Text: cbSafeText(is.Text, 200), Msg: is.Message})
		}
		d["Edit"] = map[string]any{"Site": site, "CSS": text, "Issues": issues}
	}
	sites := svc.UserStyleSites()
	var rows []userStyleRow
	for i, s := range sites {
		if i >= maxUserStyleRows {
			d["More"] = i18n.T("settings.site_styles.more", "{n, plural, one {# more site is not listed.} other {# more sites are not listed.}}", "n", len(sites)-maxUserStyleRows)
			break
		}
		text := svc.UserStyle(s)
		rows = append(rows, userStyleRow{Site: s, Preview: cbSafeText(firstCSSLine(text), 80)})
	}
	d["Rows"] = rows
	var buf bytes.Buffer
	if err := userStylesTemplates.ExecuteTemplate(&buf, "s-userstyles", d); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

func firstCSSLine(t string) string {
	for _, l := range strings.Split(t, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			return l
		}
	}
	return ""
}

func userStylesAction(c *SettingsContext, f url.Values) string {
	svc := c.ContentBlocker
	if svc == nil {
		return ""
	}
	site := contentblock.UserStyleSite(f.Get("site"))
	switch f.Get("op") {
	case "edit":
		if site == "" {
			return enterSiteMsg()
		}
		c.Query.Set("style", site)
		return ""
	case "close":
		c.Query.Del("style")
		return ""
	case "save":
		if site == "" {
			return notSavedMsg(userStyleErr(contentblock.ErrUserStyleSite))
		}
		c.Query.Set("style", site)
		text := f.Get("css")
		if err := svc.SetUserStyle(site, text); err != nil {
			c.Query["\x01css"] = []string{text}
			return notSavedMsg(userStyleErr(err))
		}
		if strings.TrimSpace(text) == "" {
			return styleRemovedMsg(site)
		}
		msg := i18n.T("settings.site_styles.saved", "Saved and applied to the open pages of {site}.", "site", site)
		if n := len(contentblock.CheckUserCSS(text)); n > 0 {
			msg += " " + i18n.T("settings.site_styles.saved_skipped", "{n, plural, one {# part of it is skipped} other {# parts of it are skipped}}: see the list under the editor.", "n", n)
		}
		return msg
	case "remove":
		if site == "" {
			return ""
		}
		if err := svc.SetUserStyle(site, ""); err != nil {
			return i18n.T("settings.site_styles.not_removed", "Not removed: {why}", "why", userStyleErr(err))
		}
		if c.Query.Get("style") != "" && contentblock.UserStyleSite(c.Query.Get("style")) == site {
			c.Query.Del("style")
		}
		return styleRemovedMsg(site)
	}
	return ""
}

func styleRemovedMsg(site string) string {
	return i18n.T("settings.site_styles.removed", "Removed the style of {site}.", "site", site)
}

func notSavedMsg(why string) string {
	return i18n.T("settings.site_styles.not_saved", "Not saved: {why}", "why", why)
}

func userStyleErr(err error) string {
	switch err {
	case contentblock.ErrUserStyleTooLarge:
		return i18n.T("settings.site_styles.too_large", "the style is larger than {n} KiB.", "n", contentblock.MaxUserStyleBytes>>10)
	case contentblock.ErrTooManyUserStyles:
		return i18n.T("settings.site_styles.too_many", "too many sites have a style (at most {n}).", "n", contentblock.MaxUserStyleSites)
	case contentblock.ErrUserStyleSite:
		return i18n.T("settings.site_styles.bad_site", "not a valid site.")
	}
	return err.Error()
}
