package engine

import (
	htmltemplate "html/template"
	"sort"
	"strings"
)

// The about:settings page layout: a sidebar of groups (settings_groups.go)
// and the sections of each group as cards, a search box in the header
// (settings_search.go), responsive down to 600 px (the sidebar becomes a
// wrapping row of links under 760 px) and phones (under 600 px: wrapping
// container rows, full-width text fields, stacked table.stack rows),
// light and dark.

// settingsLayoutCSS is the page's style sheet (internalDarkCSS and the
// dark block below recolour it).
const settingsLayoutCSS = `
[hidden]{display:none!important}
.vh{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap}
header{flex-wrap:wrap;row-gap:10px}
header form.ssearch{flex:1 1 220px;max-width:420px;min-width:0}
header form.ssearch{position:relative;align-items:center}
header input[type=search]{flex:1;min-width:0;font-size:15px;line-height:22px;height:auto;padding:6px 34px 7px 14px;border:1px solid #bbb;border-radius:18px;background:#fff;color:#222}
header a.sclear{position:absolute;right:6px;top:50%;margin-top:-13px;width:26px;height:26px;line-height:26px;text-align:center;border-radius:13px;color:#5f6368;text-decoration:none;font-size:18px}
header a.sclear:hover{background:#e8eaed}
.layout{display:flex;align-items:flex-start;max-width:1100px;margin:0 auto}
.side{flex:none;width:200px;box-sizing:border-box;padding:16px 0 16px 12px;position:sticky;top:0;max-height:100vh;overflow:auto}
.side a,.side span.dim{display:block;padding:7px 12px;color:#333;text-decoration:none;border-radius:0 16px 16px 0}
.side a:hover{background:#e8eefb}
.side span.dim{color:#757575;cursor:default}
.content{flex:1 1 auto;min-width:0;max-width:780px;padding:8px 24px 48px;box-sizing:border-box}
section.group{margin:0 0 8px}
h2.group{font-size:15px;color:#555;margin:22px 0 6px;font-weight:normal}
section.card{border:1px solid #ddd;border-radius:8px;padding:6px 18px 14px;margin:10px 0;background:#fff;overflow-wrap:anywhere}
section.card h3{font-size:16px;margin:10px 0 8px}
h3.sub{font-size:14px;margin:14px 0 4px}
.opt{display:flex;flex-wrap:wrap;align-items:center;gap:6px 12px;padding:8px 0;border-top:1px solid #f0f0f0}
.opt:first-of-type{border-top:0}
.opt .lab{flex:1 1 260px;min-width:0}
.desc{color:#5f6368;font-size:13px}
p.desc,section.card p.note{margin:4px 0 10px;line-height:1.45}
section.card p.note{font-size:13px;color:#5f6368}
.opt .desc{color:#5f6368;font-size:12px;margin-top:1px}
.content a{color:#1a73e8}
section.card h4{font-size:14px;margin:16px 0 4px}
section.card button:not(.link):not(.primary),section.card input[type=submit],section.card input[type=button]{font:inherit;font-size:13px;padding:5px 14px;border-radius:4px;border:1px solid #dadce0;background:#fff;color:#1a73e8;cursor:pointer}
section.card button:not(.link):not(.primary):hover,section.card input[type=submit]:hover{background:#f6f9fe;border-color:#d2e3fc}
section.card button:not(.link):not(.primary).danger{color:#c5221f}
section.card button:disabled{color:#80868b;cursor:default}
section.card select{font:inherit;font-size:13px;padding:4px 6px;border-radius:4px;border:1px solid #dadce0;background:#fff;color:#202124}
section.card input:not([type]),section.card input[type=text],section.card input[type=password],section.card textarea{border:1px solid #dadce0;border-radius:4px;background:#fff;color:#202124}
.addctl{display:flex;flex-wrap:wrap;align-items:center;gap:6px 12px}
.ctrrow{border-top:1px solid #f0f0f0}
.ctrnew{width:14px;height:14px;border-radius:7px;flex:none;box-sizing:border-box;border:1px dashed #80868b}
.opt select{max-width:100%}
.radio{display:flex;flex-wrap:wrap;gap:2px 14px}
.radio label{display:inline;margin:0}
input[type=text]{font-size:14px;padding:4px 6px;max-width:100%}
.wide{width:100%;box-sizing:border-box}
.opt .lab input.wide{margin-top:4px}
.btns{margin-top:10px}
table.sites{width:100%;border-collapse:collapse}
table.sites th{text-align:left;font-weight:normal;color:#5f6368;font-size:12px;padding:4px;border-bottom:1px solid #ddd}
table.sites td{padding:4px;border-bottom:1px solid #eee;overflow-wrap:anywhere}
.sgrid{display:grid;grid-template-columns:minmax(0,1fr) repeat(5,minmax(70px,84px)) 72px;gap:6px;align-items:center;font-size:13px;padding:4px;margin:0;border-bottom:1px solid #eee}
.sgrid select{width:100%;min-width:0}
.sgrid label{margin:0;min-width:0}
.shead{color:#5f6368;font-size:12px;border-bottom:1px solid #ddd}
.sgrid.hl{background:#fff8d8}
.sname{word-break:break-all}
.sgrid .cl{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap}
#sites{display:grid;grid-template-columns:minmax(min-content,.75fr) minmax(min-content,.75fr) minmax(min-content,1.1fr) minmax(min-content,1.4fr) minmax(min-content,.6fr) auto;column-gap:10px;align-items:center;align-content:start}
#sites>*{grid-column:1/-1}
#sites>.sgrid{display:contents}
#sites>.shead>span{grid-column:auto;align-self:stretch;padding:4px 0;border-bottom:1px solid #ddd;white-space:nowrap;min-width:80px}
#sites>.shead>span:first-child{display:none}
#sites>.sgrid>.sname{grid-column:1/-1;padding:8px 0 2px}
#sites>.sgrid>label,#sites>.sgrid>button{grid-column:auto;padding-bottom:8px}
#sites>.sgrid>button{grid-column:6;justify-self:end;white-space:nowrap}
#sites>.sgrid select{width:100%;min-width:0}
#sites>.sgrid.hl>*{background:#fff8d8}
#sites[hidden],#sites>.sgrid[hidden]{display:none}
#sites>.shead>span:empty{border-bottom:0}
.placeholder{color:#5f6368;font-style:italic}
.sstat{margin:12px 0 4px;color:#444}
mark.hit{background:#fde293;color:inherit;border-radius:2px}
.bar{height:4px;background:#e0e0e0;border-radius:2px;overflow:hidden;margin:4px 0 2px;max-width:320px}
.bar div{height:100%;background:#1a73e8}
.st-err{color:#c5221f}
.st-ok{color:#188038}
.lists .opt{align-items:flex-start}
.lists .opt input[type=checkbox]{margin-top:3px}
a:focus-visible,button:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible{outline:2px solid #1a73e8;outline-offset:2px}
@media (max-width:760px){
.layout{display:block}
.side{position:static;width:auto;max-height:none;display:flex;flex-wrap:wrap;gap:6px;padding:12px 12px 0}
.side a,.side span.dim{display:inline-block;padding:4px 10px;border:1px solid #ddd;border-radius:14px;font-size:13px}
.content{padding:4px 12px 40px}
section.card{padding:4px 12px 12px}
.shead{display:none}
.sgrid{grid-template-columns:repeat(2,minmax(0,1fr));padding:8px 4px}
.sgrid .sname{grid-column:1/-1;font-weight:bold}
.sgrid .cl{position:static;width:auto;height:auto;overflow:visible;clip:auto;white-space:normal;display:block;font-size:11px;color:#5f6368}
#sites{display:block}
#sites>.sgrid{display:grid}
#sites>.shead{display:none}
#sites>.sgrid>.sname{padding:0}
#sites>.sgrid>label,#sites>.sgrid>button{padding:0}
#sites>.sgrid>button{grid-column:auto;justify-self:start}
}
@media (prefers-color-scheme: dark){
:root header input[type=search]{background:#202124;color:#e8eaed;border-color:#5f6368}
:root .side span.dim{color:#9aa0a6}
:root header a.sclear{color:#9aa0a6}
:root header a.sclear:hover{background:#35363a}
:root .desc{color:#9aa0a6}
:root .content a{color:#8ab4f8}
:root section.card button:not(.link):not(.primary),:root section.card input[type=submit],:root section.card input[type=button]{background:#292a2d;border-color:#5f6368;color:#8ab4f8}
:root section.card button:not(.link):not(.primary):hover,:root section.card input[type=submit]:hover{background:#35363a}
:root section.card button:not(.link):not(.primary).danger{color:#f28b82}
:root section.card button:disabled{color:#80868b}
:root section.card select,:root section.card input:not([type]),:root section.card input[type=text],:root section.card input[type=password],:root section.card textarea{background:#202124;border-color:#5f6368;color:#e8eaed}
:root .shead,:root table.sites th,:root .sgrid .cl,:root .opt .desc,:root .sstat{color:#9aa0a6}
:root .sgrid,:root .opt,:root .ctrrow{border-color:#3c4043}
:root .sgrid.hl{background:#3d3a1f}
:root #sites>.sgrid.hl>*{background:#3d3a1f}
:root #sites>.shead>span{border-color:#3c4043}
:root mark.hit{background:#8a6d2b;color:#fff}
:root .bar{background:#3c4043}
:root .bar div{background:#8ab4f8}
:root .st-err{color:#f28b82}
:root .st-ok{color:#81c995}
:root a:focus-visible,:root button:focus-visible,:root input:focus-visible,:root select:focus-visible,:root textarea:focus-visible{outline-color:#8ab4f8}
}
@media (prefers-color-scheme: dark) and (max-width:760px){
:root .side a,:root .side span.dim{border-color:#5f6368}
}
@media (max-width:600px){
.ctrrow{flex-wrap:wrap!important}
.ctrrow input[name=name]{flex:1 1 100%!important}
.opt input[type=text],.opt input[type=password],.opt input:not([type]){flex:1 1 100%;width:100%;box-sizing:border-box;font-size:14px;padding:4px 6px}
table.stack,table.stack tbody,table.stack tr,table.stack td{display:block;width:auto}
table.stack tr:first-child{display:none}
table.stack tr{border-bottom:1px solid #eee;padding:6px 0}
table.stack td{border:0;padding:2px 4px}
#agent-token{font-size:11px}
}
@media (prefers-color-scheme: dark) and (max-width:600px){
:root table.stack tr{border-color:#3c4043}
}
`

// settingsPageTemplate is the "settings" page template (parsed with
// settingsTemplates).
const settingsPageTemplate = `{{define "settings"}}{{template "head" .}}<form action="about:settings" method="get" role="search" class="ssearch" data-apply="filter" id="ssearch-form"><input type="search" id="ssearch" name="search" value="{{.Search}}" maxlength="100" placeholder="{{T "settings.page.search" "Search settings"}}" aria-label="{{T "settings.page.search" "Search settings"}}" autocomplete="off" data-filter>{{if .Search}}<a class="sclear" href="about:settings" aria-label="{{T "settings.page.clear_search" "Clear search"}}" title="{{T "settings.page.clear_search" "Clear search"}}">×</a>{{end}}</form></header>
<style>` + settingsLayoutCSS + settingsSubPageCSS + `</style>
<style>{{range .Groups}}.layout:has(#grp-{{.ID}} :target) .side a[href="#g-{{.ID}}"],{{end}}.side a.cur{background:#e8f0fe;color:#1967d2;font-weight:bold}
@media (prefers-color-scheme: dark){ {{range .Groups}}:root .layout:has(#grp-{{.ID}} :target) .side a[href="#g-{{.ID}}"],{{end}}:root .side a.cur{background:#394457;color:#8ab4f8} }</style>
<div class="layout"><nav class="side" aria-label="{{T "settings.page.groups" "Settings groups"}}">{{range .Groups}}{{if .Dim}}<span class="dim" aria-disabled="true">{{.Title}}</span>{{else}}<a href="{{$.SideBase}}#g-{{.ID}}"{{if .Cur}} class="cur"{{end}}>{{.Title}}</a>{{end}}{{end}}</nav>
<main class="content" id="main">
{{if .Search}}<p class="sstat" id="search-status" role="status">{{if .Count}}{{T "settings.page.results" "{n, plural, one {# result} other {# results}} for “{q}”." "n" .Count "q" .Search}}{{else}}{{T "settings.page.no_results" "No settings match “{q}”." "q" .Search}}{{end}} <a href="about:settings">{{T "settings.page.clear_search" "Clear search"}}</a></p>{{end}}
{{if .PrivateWin}}<p class="note" id="private-settings" role="note">{{T "settings.page.private_note" "You're in a private window. These are your regular settings: changes are saved and apply to every window. This private session's history, cookies and site data are not listed here; they are deleted when you close all private windows."}}</p>{{end}}
{{if .NoProfile}}<p class="note">{{T "settings.page.no_profile" "No profile is attached to this window."}}</p>{{else if .Sub}}{{with .Sub}}
<section class="card" id="page-{{.ID}}" aria-labelledby="sub-title"><div class="subhead"><a class="back" href="{{.Back}}" aria-label="{{.BackLabel}}" title="{{.BackLabel}}">←</a><h2 id="sub-title">{{.Title}}</h2></div>
{{.Body}}</section>{{end}}{{else}}
{{range .Groups}}{{if .Sections}}<section class="group" id="grp-{{.ID}}" aria-labelledby="g-{{.ID}}"><h2 class="group" id="g-{{.ID}}">{{.Title}}</h2>
{{range .Sections}}<section class="card" id="{{.ID}}" aria-labelledby="h-{{.ID}}"><h3 id="h-{{.ID}}"{{if .SameAsGroup}} class="vh"{{end}}>{{.TitleHTML}}</h3>{{.Body}}</section>
{{end}}</section>
{{end}}{{end}}{{end}}
</main></div>
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>{{end}}`

type settingsGroupView struct {
	ID, Title string
	Dim       bool // searching: nothing in the group matches
	Cur       bool // a sub-page of one of the group's sections (settings_subpage.go)
	Sections  []settingsSectionView
}

// buildSettingsGroups renders every section into its group, filtered by
// search; it returns the groups (only those with sections) and the
// number of matches.
func buildSettingsGroups(sections []SettingsSection, c *SettingsContext, search string) ([]settingsGroupView, int) {
	sorted := append([]SettingsSection(nil), sections...)
	idx := make(map[string]int, len(sorted))
	for _, s := range sorted {
		idx[s.ID] = settingsGroupIndex(s)
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		a, b := sorted[i], sorted[j]
		if idx[a.ID] != idx[b.ID] {
			return idx[a.ID] < idx[b.ID]
		}
		if a.Order != b.Order {
			return a.Order < b.Order
		}
		return a.ID < b.ID
	})
	terms := settingsSearchTerms(search)
	groups := make([]settingsGroupView, len(settingsGroups))
	present := make([]bool, len(settingsGroups))
	for i, g := range settingsGroups {
		groups[i] = settingsGroupView{ID: g.id, Title: settingsGroupTitle(g.title)}
	}
	total := 0
	for _, s := range sorted {
		gi := idx[s.ID]
		present[gi] = true
		c.section = s.ID
		body := safeSectionRender(s, c)
		sp := &settingsPass{section: s.ID, terms: terms, context: s.searchContext()}
		out, n := safePass(sp, string(body))
		if n == 0 {
			continue
		}
		total += n
		title := s.displayTitle()
		groups[gi].Sections = append(groups[gi].Sections, settingsSectionView{ID: s.ID, Title: title,
			Body: htmltemplate.HTML(out), TitleHTML: markedTitle(title, terms),
			SameAsGroup: strings.EqualFold(s.Title, settingsGroups[gi].title)})
	}
	var out []settingsGroupView
	for i, g := range groups {
		if !present[i] {
			continue
		}
		g.Dim = len(terms) > 0 && len(g.Sections) == 0
		out = append(out, g)
	}
	return out, total
}

// safePass runs the post-processing of one section; on a panic the body
// is shown unprocessed.
func safePass(sp *settingsPass, body string) (out string, n int) {
	defer func() {
		if r := recover(); r != nil {
			out, n = body, 1
		}
	}()
	return sp.run(body)
}
