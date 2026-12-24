package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	htmltemplate "html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/download"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// Internal profile pages: about:history, about:bookmarks and
// about:settings (settings_sections.go). Like about:search they are built
// from fixed html/template templates (every value escaped, link targets
// filtered), run without scripts in an opaque origin, and can only be
// opened from the address bar or from another internal page
// (policy.go). Actions that change the profile (delete a history entry,
// remove a bookmark, clear browsing data) are never URLs: they are the
// pages' own forms, handled inside the document by the internal page
// channel (internalchannel.go), so neither web content nor a
// replayed/bookmarked/typed/reloaded URL can trigger them.
//
// The single-use action tokens below remain for about:passwords and
// about:addresses (internalpages_passwords.go), which still act through
// POST navigations.

const maxActionTokens = 64

// actionTokens is the process-wide set of unused action tokens (shared
// by all pages: an internal page in one tab may be reloaded in another).
var actionTokens struct {
	mu    sync.Mutex
	order []string
	set   map[string]bool
}

func newActionToken() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return ""
	}
	t := hex.EncodeToString(b[:])
	actionTokens.mu.Lock()
	defer actionTokens.mu.Unlock()
	if actionTokens.set == nil {
		actionTokens.set = map[string]bool{}
	}
	actionTokens.set[t] = true
	actionTokens.order = append(actionTokens.order, t)
	for len(actionTokens.order) > maxActionTokens {
		delete(actionTokens.set, actionTokens.order[0])
		actionTokens.order = actionTokens.order[1:]
	}
	return t
}

// consumeActionToken reports whether t is a valid unused token and
// invalidates it.
func consumeActionToken(t string) bool {
	if len(t) != 32 {
		return false
	}
	actionTokens.mu.Lock()
	defer actionTokens.mu.Unlock()
	if !actionTokens.set[t] {
		return false
	}
	delete(actionTokens.set, t)
	for i, x := range actionTokens.order {
		if x == t {
			actionTokens.order = append(actionTokens.order[:i], actionTokens.order[i+1:]...)
			break
		}
	}
	return true
}

// aboutQuery returns the query parameters of an about: URL.
func aboutQuery(u *url.URL) url.Values {
	raw := u.RawQuery
	if raw == "" {
		if i := strings.IndexByte(u.Opaque, '?'); i >= 0 {
			raw = u.Opaque[i+1:]
		}
	}
	if len(raw) > 16<<10 {
		raw = raw[:16<<10]
	}
	v, _ := url.ParseQuery(raw)
	return v
}

// safeLink returns s as a link target for internal pages if it is an
// http(s) or file URL without credentials, else "".
func safeLink(s string) htmltemplate.URL {
	u, err := netload.ParseURL(s)
	if err != nil || u == nil || u.User != nil {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "http", "https", "file":
		return htmltemplate.URL(u.String())
	}
	return ""
}

// internalPageHTML builds the page for an internal about: URL; ok is false
// for about: URLs that are not generated here. Action parameters in the
// URL are ignored: actions only come through the in-document channel
// (internalchannel.go), so trusted is not used by these pages.
func (p *Page) internalPageHTML(u *url.URL, trusted bool) (string, bool) {
	build := channelPages[aboutName(u)]
	if build == nil {
		return "", false
	}
	q := aboutQuery(u)
	return build(p, q, &ipCtx{View: cloneValues(q), Frag: u.Fragment}), true
}

const internalCSS = `
body{font-family:sans-serif;margin:0;background:#fff;color:#222}
header{padding:16px 24px;border-bottom:1px solid #ddd;background:#fafafa;display:flex;align-items:center;gap:24px}
header h1{font-size:20px;margin:0}
header nav a{margin-right:14px;color:#1a73e8;text-decoration:none}
header nav a:hover{text-decoration:underline}
header nav a[aria-current=page]{color:inherit;font-weight:bold;text-decoration:none}
header a.btn{flex:none;font-size:14px;padding:6px 14px;border:1px solid #dadce0;border-radius:4px;background:#fff;color:#1a73e8;text-decoration:none;white-space:nowrap}
@media (prefers-color-scheme: dark){:root header a.btn{background:#292a2d;border-color:#5f6368;color:#8ab4f8}}
header.top{flex-wrap:wrap;row-gap:8px}
header.top h1{flex-basis:100%}
header h1.vh{position:absolute;width:1px;height:1px;overflow:hidden;clip:rect(0 0 0 0);white-space:nowrap}
header form{display:flex;gap:8px;flex:1;max-width:420px}
header input[type=text]{flex:1;font-size:15px;padding:5px 8px}
main{max-width:860px;padding:8px 24px 32px}
.row{display:flex;gap:12px;align-items:baseline;padding:6px 0;border-bottom:1px solid #eee}
.row .time{color:#777;font-size:13px;width:120px;flex:none}
.row .main{flex:1;min-width:0}
.row a.t{color:#1a0dab;text-decoration:none;font-size:15px}
.row a.t:hover{text-decoration:underline}
.row .u{color:#006621;font-size:12px;word-break:break-all}
.row a.x{color:#a00;font-size:12px;flex:none}
.day{margin:18px 0 4px;font-weight:bold;color:#444}
.note{color:#555}
.msg{background:#eef6ee;border:1px solid #9c9;padding:8px 12px;margin:12px 0}
.warn{background:#fff4e5;border:1px solid #e0b060;padding:8px 12px;margin:12px 0}
fieldset{border:1px solid #ccc;padding:10px 16px;margin:12px 0}
label{display:block;margin:6px 0}
dt{font-weight:bold;margin-top:8px}
` + channelCSS + internalDarkCSS + internalMobileCSS // internaldark.go, internalmobile.go

// internalHeaderNav opens the header of the browser's own pages: the
// page's h1, then the nav of the pages listed in it (Help, History,
// Bookmarks, Downloads, Settings) with the current one marked
// aria-current="page". On a listed page the h1 is visually hidden (the
// nav's current item stands for it, rather than the title repeated
// beside it); other pages show it on a row of its own above the nav.
// Text mode does not put its initial focus on an aria-current link.
// The caller closes the header, after its own controls.
const internalHeaderNav = `{{$k := pageKey .}}<header class="top"><h1{{if $k}} class="vh"{{end}}>{{.Title}}</h1><nav aria-label="{{T "abouthelp.your_pages" "Your pages"}}">` +
	`<a href="about:help"{{if eq $k "help"}} aria-current="page"{{end}}>{{T "abouthelp.title" "Help"}}</a>` +
	`<a href="about:history"{{if eq $k "history"}} aria-current="page"{{end}}>{{T "internalpages.nav_history" "History"}}</a>` +
	`<a href="about:bookmarks"{{if eq $k "bookmarks"}} aria-current="page"{{end}}>{{T "internalpages.nav_bookmarks" "Bookmarks"}}</a>` +
	`<a href="about:downloads"{{if eq $k "downloads"}} aria-current="page"{{end}}>{{T "internalpages.nav_downloads" "Downloads"}}</a>` +
	`<a href="about:settings"{{if eq $k "settings"}} aria-current="page"{{end}}>{{T "common.settings" "Settings"}}</a></nav>`

var internalTemplates = htmltemplate.Must(htmltemplate.New("base").Funcs(i18n.Funcs()).Funcs(htmltemplate.FuncMap{"pageKey": internalPageKey}).Parse(`{{define "head"}}<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8">` + internalViewportMeta + `<title>{{.Title}}</title><style>` + internalCSS + `</style></head><body>
` + internalHeaderNav + `{{end}}

{{define "history"}}{{template "head" .}}<form action="about:history" method="get">{{if .Host}}<input type="hidden" name="host" value="{{.Host}}">{{end}}<input type="text" name="q" value="{{.Q}}" maxlength="512" placeholder="{{T "internalpages.history_search_ph" "Search history"}}"><input type="submit" value="{{T "common.search" "Search"}}"></form>{{if not .NoProfile}}<a href="about:settings#clear-data"{{if .ClearKey}} class="btn" title="{{.ClearKey}}" aria-keyshortcuts="{{.ClearAria}}"{{end}}>{{T "internalpages.history_clear_data" "Clear browsing data…"}}</a>{{end}}</header>
<style>` + browseCSS + `</style>
<main>
{{if .NoProfile}}<p class="note">{{T "internalpages.history_off" "History is not recorded in this window."}}</p>{{else}}
{{if .Host}}<div class="filter"><span>{{.FilterText}}</span><form class="inl" action="about:history" method="post"><button type="submit" class="link danger" name="op" value="confirmhost">{{T "internalpages.history_remove_host" "Remove all from {host}…" "host" .Host}}</button></form><a href="about:history">{{T "internalpages.history_show_all" "Show all history"}}</a></div>{{end}}
{{if not .Days}}<p class="note">{{if or .Q .Host}}{{T "internalpages.history_no_match" "No history entries match."}}{{else if .Paged}}{{T "internalpages.history_no_older" "No older history."}}{{else}}{{T "internalpages.history_empty" "No history yet."}}{{end}}</p>{{else}}
<form id="hf" action="about:history" method="post">
<div class="tools"><button type="submit" name="op" value="delsel">{{T "internalpages.history_del_selected" "Delete selected"}}</button><span class="note">{{T "internalpages.history_select_hint" "Select entries with the checkboxes."}}</span></div>
{{range .Days}}<section class="card" id="{{.ID}}"><h2><span>{{.Label}}</span><button type="submit" class="link danger" name="confirmday" value="{{.Day}}">{{$.DayAction}}…</button></h2>
{{range .Rows}}<div class="hrow" id="{{.ID}}"><input type="checkbox" name="sel" value="{{.Key}}" aria-label="{{T "internalpages.history_select_row" "Select {title}" "title" .Title}}"><span class="time">{{.Time}}</span><div class="main">{{if .Link}}<a class="t" href="{{.Link}}">{{.Title}}</a>{{else}}<span class="t">{{.Title}}</span>{{end}}<div class="u">{{.URL}}</div></div><span class="acts">{{if .HostLink}}<a href="{{.HostLink}}">{{T "internalpages.history_more_site" "More from this site"}}</a>{{end}}<button type="submit" class="link danger" name="rm" value="{{.Key}}">{{T "common.remove" "Remove"}}</button></span></div>
{{end}}</section>
{{end}}</form>
<div class="pager">{{if .Newer}}<a href="{{.Newer}}">‹ {{T "internalpages.history_newest" "Newest"}}</a>{{end}}{{if .Older}}<a href="{{.Older}}">{{T "internalpages.history_older" "Older"}} ›</a>{{end}}</div>{{end}}{{end}}
</main>
{{with .ConfirmDay}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">{{.Title}}</h2>
<p>{{.Text}} {{T "internalpages.cannot_undo" "This cannot be undone."}}</p>
<form action="about:history" method="post"><div class="acts2"><button type="submit" name="op" value="cancel" data-cancel autofocus>{{T "common.cancel" "Cancel"}}</button><button type="submit" class="primary" name="delday" value="{{.Day}}" data-guard>{{T "common.delete" "Delete"}}</button></div></form></div></div>{{end}}
{{if .ConfirmHost}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">{{T "internalpages.history_confirm_host_title" "Remove all history from {host}?" "host" .ConfirmHost}}</h2>
<p>{{T "internalpages.history_confirm_host_text" "Every visit to pages on {host} and its subdomains is deleted." "host" .ConfirmHost}} {{T "internalpages.cannot_undo" "This cannot be undone."}}</p>
<form action="about:history" method="post"><input type="hidden" name="host" value="{{.ConfirmHost}}"><div class="acts2"><button type="submit" name="op" value="cancel" data-cancel autofocus>{{T "common.cancel" "Cancel"}}</button><button type="submit" class="primary" name="op" value="delhost" data-guard>{{T "internalpages.history_remove_all" "Remove all"}}</button></div></form></div></div>{{end}}
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>{{end}}

{{define "bookmarks"}}{{template "head" .}}<form action="about:bookmarks" method="get"><input type="text" name="q" value="{{.Q}}" maxlength="512" placeholder="{{T "internalpages.bm_search_ph" "Search bookmarks"}}"><input type="submit" value="{{T "common.search" "Search"}}"></form></header>
<style>` + browseCSS + `</style>
{{if .NoProfile}}<main><p class="note">{{T "internalpages.bm_off" "Bookmarks are not available in this window."}}</p></main>{{else}}
<div class="bmwrap"><nav class="tree" aria-label="{{T "internalpages.nav_bookmarks" "Bookmarks"}}">{{range .Tree}}<a href="{{.Link}}" style="padding-left:{{.Indent}}px"{{if .Cur}} class="cur"{{end}}><span class="ico fold"></span>{{.Title}}</a>{{end}}{{if .TreeTruncated}}<p class="note">{{T "internalpages.bm_tree_truncated" "More folders are not listed."}}</p>{{end}}</nav>
<main class="bmmain">
{{if .Searching}}<div class="crumbs"><span>{{.SearchText}}</span><a class="clear" href="about:bookmarks">{{T "internalpages.bm_clear_search" "Clear search"}}</a></div>
{{else}}<div class="crumbs">{{range $i, $c := .Crumbs}}{{if $i}}<span class="sep">›</span>{{end}}<a href="{{$c.Link}}">{{$c.Title}}</a>{{end}}</div>
<div class="tools"><form action="about:bookmarks" method="post"><input type="hidden" name="op" value="newfolder"><input type="text" name="title" value="{{.NewFolder}}" maxlength="1024" placeholder="{{T "internalpages.bm_new_folder_ph" "New folder name"}}" required><input type="submit" value="{{T "internalpages.bm_new_folder" "New folder"}}"></form>
<form action="about:bookmarks" method="post"><input type="hidden" name="op" value="add"><input type="text" name="url" value="{{.AddURL}}" maxlength="8192" placeholder="https://…" aria-label="{{T "bmedit.url" "URL"}}" required><input type="text" name="title" value="{{.AddTitle}}" maxlength="1024" placeholder="{{T "internalpages.bm_name" "Name"}}"><input type="submit" value="{{T "internalpages.bm_add_page" "Add page"}}"></form></div>{{end}}
<section class="card">
{{if not .Rows}}<p class="note pad">{{if .Searching}}{{T "internalpages.bm_no_match" "No bookmarks match."}}{{else}}{{T "internalpages.bm_folder_empty" "This folder is empty."}}{{end}}</p>{{end}}
{{range .Rows}}<div class="brow" id="b{{.ID}}"><span class="ico {{if .Folder}}fold{{else}}page{{end}}"></span><div class="main">{{if .Link}}<a class="t" href="{{.Link}}">{{.Title}}</a>{{else}}<span class="t">{{.Title}}</span>{{end}}
{{if .URL}}<div class="u">{{.URL}}</div>{{end}}{{if .Path}}<div class="path">{{T "internalpages.bm_in_folder" "in"}} <a href="{{.PathLink}}">{{.Path}}</a></div>{{end}}</div>
<form class="acts" action="about:bookmarks" method="post"><input type="hidden" name="id" value="{{.ID}}">{{if .Up}}<button type="submit" class="link" name="op" value="up" title="{{T "internalpages.bm_move_up" "Move up"}}">{{T "internalpages.bm_up" "Up"}}</button>{{end}}{{if .Down}}<button type="submit" class="link" name="op" value="down" title="{{T "internalpages.bm_move_down" "Move down"}}">{{T "internalpages.bm_down" "Down"}}</button>{{end}}<button type="submit" class="link" name="op" value="edit">{{T "common.edit" "Edit"}}</button><button type="submit" class="link danger" name="op" value="delete">{{T "common.delete" "Delete"}}</button></form></div>
{{end}}
</section>
{{if or .Prev .Next}}<div class="pager">{{if .Prev}}<a href="{{.Prev}}">‹ {{T "internalpages.bm_previous" "Previous"}}</a>{{end}}<span class="note">{{.Range}}</span>{{if .Next}}<a href="{{.Next}}">{{T "common.next" "Next"}} ›</a>{{end}}</div>{{end}}
<section class="card io"><h2><span>{{T "internalpages.bm_import_export" "Import and export"}}</span></h2>
<form action="about:bookmarks" method="post"><input type="hidden" name="op" value="import"><label>{{T "internalpages.bm_import_label" "Import bookmarks from an HTML file (exported by Chrome, Firefox, Safari or Edge)"}}<span class="line"><input type="text" name="path" value="{{.ImportPath}}" maxlength="4096" placeholder="{{T "internalpages.bm_import_ph" "Full path, e.g. ~/bookmarks.html"}}"><input type="submit" value="{{T "internalpages.bm_import" "Import"}}"></span></label></form>
<form action="about:bookmarks" method="post"><input type="hidden" name="op" value="export"><label>{{.ExportText}}<span class="line"><input type="submit" value="{{T "internalpages.bm_export" "Export"}}"></span></label></form>
{{if .Private}}<p class="note">{{T "internalpages.bm_private_note" "This is a private profile: bookmarks are kept in memory only. Export writes a file only when you click Export."}}</p>{{end}}
</section>
</main></div>
{{with .ConfirmDel}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">{{T "internalpages.bm_confirm_del_title" "Delete the folder “{name}”?" "name" .Title}}</h2>
<p>{{T "internalpages.bm_confirm_del_text" "The folder and everything in it ({n, plural, one {# item} other {# items}}) are deleted." "n" $.ConfirmCount}} {{T "internalpages.cannot_undo" "This cannot be undone."}}</p>
<form action="about:bookmarks" method="post"><input type="hidden" name="id" value="{{.ID}}"><input type="hidden" name="confirm" value="1"><div class="acts2"><button type="submit" name="op" value="cancel" data-cancel autofocus>{{T "common.cancel" "Cancel"}}</button><button type="submit" class="primary" name="op" value="delete" data-guard>{{T "internalpages.bm_delete_folder" "Delete folder"}}</button></div></form></div></div>{{end}}
{{with .Edit}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">{{if .Folder}}{{T "internalpages.bm_edit_folder" "Edit folder name"}}{{else}}{{T "internalpages.bm_edit_bookmark" "Edit bookmark"}}{{end}}</h2>
<form action="about:bookmarks" method="post"><input type="hidden" name="id" value="{{.ID}}">
<label class="f">{{T "internalpages.bm_name" "Name"}}<input type="text" name="title" value="{{.Title}}" maxlength="1024" autofocus></label>
{{if not .Folder}}<label class="f">URL<input type="text" name="url" value="{{.URL}}" maxlength="8192"></label>{{end}}
<label class="f">{{T "internalpages.bm_folder" "Folder"}}<select name="parent">{{range .Options}}<option value="{{.ID}}"{{if .Sel}} selected{{end}}>{{.Label}}</option>{{end}}</select></label>
<div class="acts2 rev"><button type="submit" class="primary" name="op" value="save">{{T "common.save" "Save"}}</button><button type="submit" name="op" value="cancel" data-cancel>{{T "common.cancel" "Cancel"}}</button></div></form></div></div>{{end}}
{{if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
{{end}}
</body></html>{{end}}
`))

// browseCSS styles about:history and about:bookmarks (after internalCSS).
const browseCSS = `
body{background:#f8f9fa}
main{max-width:960px;margin:0 auto}
.card{background:#fff;border:1px solid #dadce0;border-radius:8px;margin:14px 0;overflow:hidden}
.card h2{font-size:14px;font-weight:bold;color:#202124;margin:0;padding:12px 16px;border-bottom:1px solid #e8eaed;display:flex;justify-content:space-between;align-items:center}
.card h2 a{font-weight:normal;font-size:13px}
a.danger{color:#c5221f}
.card h2 a,.filter a,.pager a,.crumbs a.clear,.brow.editing a{text-decoration:none;color:#1a73e8}
.card h2 a.danger,.filter a.danger{color:#c5221f}
.crumbs a.clear{margin-left:12px;font-size:14px}
.brow.editing input[name=url]{width:360px}
.hrow,.brow{display:flex;gap:12px;align-items:center;padding:6px 16px;border-bottom:1px solid #f1f3f4}
.hrow:hover,.brow:hover{background:#f1f3f4}
.hrow .time{color:#5f6368;font-size:13px;width:44px;flex:none}
.main{flex:1;min-width:0}
a.t{color:#1a0dab;text-decoration:none;font-size:14px}
a.t:hover{text-decoration:underline}
span.t{font-size:14px}
.u{color:#5f6368;font-size:12px;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.path{color:#5f6368;font-size:12px}
.path a{color:#5f6368}
.acts{flex:none;font-size:12px}
.acts a{margin-left:12px;color:#1a73e8;text-decoration:none}
.acts{margin:0}
.acts button.link{margin-left:12px;font-size:12px}
.dlg .acts2.rev{flex-direction:row-reverse;justify-content:flex-start}
.dlg label.f{display:flex;flex-direction:column;align-items:stretch;gap:4px;padding:0;margin:0 0 12px}
.acts a.danger{color:#c5221f}
.tools{display:flex;gap:16px;align-items:center;margin:12px 0;flex-wrap:wrap}
.tools form{display:flex;gap:6px;align-items:center;flex-wrap:wrap;max-width:100%}
.filter{display:flex;gap:18px;align-items:center;background:#e8f0fe;border:1px solid #c6dafc;border-radius:8px;padding:8px 14px;margin:12px 0}
.filter span{flex:1}
.pager{display:flex;gap:18px;justify-content:center;margin:12px 0}
.pad{padding:12px 16px;margin:0}
.bmwrap{display:flex;align-items:flex-start;max-width:1200px}
.tree{flex:none;width:240px;padding:12px 8px;overflow:hidden}
.tree a{display:block;padding:5px 8px;color:#202124;text-decoration:none;font-size:14px;border-radius:0 16px 16px 0;white-space:nowrap;overflow:hidden;text-overflow:ellipsis}
.tree a:hover{background:#e8eaed}
.tree a.cur{background:#d3e3fd;color:#041e49;font-weight:bold}
.bmmain{flex:1;min-width:0;padding:4px 24px 32px}
.crumbs{font-size:16px;margin:14px 0 4px}
.crumbs a{color:#202124;text-decoration:none}
.crumbs .sep{color:#5f6368;margin:0 8px}
.ico{flex:none;display:inline-block;width:16px;height:16px;margin-right:8px;vertical-align:-3px}
.ico.fold{background:#5f6368;border-radius:2px 4px 3px 3px;height:12px;margin-top:2px}
.ico.page{border:2px solid #9aa0a6;border-radius:50%;width:12px;height:12px}
.brow .ico{margin-right:0}
.brow.editing{display:block;background:#f8fbff;padding:10px 16px}
.brow.editing form{display:flex;gap:10px;align-items:center;flex-wrap:wrap}
.brow.editing label{display:flex;gap:6px;align-items:center;margin:0}
.io form{padding:10px 16px}
.io label{display:block;margin:0}
.io .line{display:flex;gap:8px;margin-top:6px;flex-wrap:wrap}
.io .line input[type=text]{flex:1 1 200px;min-width:0;max-width:520px}
.io .note{padding:0 16px 8px}
@media (max-width:760px){
.bmwrap{display:block}
.tree{width:auto;display:flex;flex-wrap:wrap;gap:6px;padding:12px 12px 0}
.tree a{display:inline-block;padding:4px 10px!important;border:1px solid #ddd;border-radius:14px;font-size:13px}
.bmmain{padding:4px 12px 32px;max-width:none}
.tools form input[type=text]{min-width:0;flex:1 1 140px}
}
@media (prefers-color-scheme: dark) and (max-width:760px){
:root .tree a{border-color:#5f6368}
}
`

// internalData is the common part of the settings page data.
type internalData struct {
	Title     string
	Msg       string
	NoProfile bool
	Private   bool
	Dir       string
}

func renderInternal(name string, d any) string {
	var buf bytes.Buffer
	if err := internalTemplates.ExecuteTemplate(&buf, name, d); err != nil {
		return errorPageHTML("about:"+name, err)
	}
	return buf.String()
}

// internalPageKey names the page of internalHeaderNav a template's data
// belongs to ("": a page not in the nav), for its aria-current (the
// displayed title is translated).
func internalPageKey(d any) string {
	switch d.(type) {
	case historyData, *historyData:
		return "history"
	case bookmarksData, *bookmarksData:
		return "bookmarks"
	case settingsPageData, *settingsPageData:
		return "settings"
	case helpPageData, *helpPageData:
		return "help"
	case dlPage, *dlPage:
		return "downloads"
	}
	return ""
}

// Markers around message arguments shown in bold or as links (see
// markupHTML).
const (
	emB, emE = "\uE000", "\uE001"
	lkB, lkE = "\uE002", "\uE003"
)

var stripMarkers = strings.NewReplacer(emB, "", emE, "", lkB, "", lkE, "")

// emph marks s to be shown in bold by markupHTML.
func emph(s string) string { return emB + stripMarkers.Replace(s) + emE }

// linkArg marks s to be shown as a link by markupHTML.
func linkArg(s string) string { return lkB + stripMarkers.Replace(s) + lkE }

// markupHTML escapes a translated message and turns the emph markers
// of its arguments into <b> elements and the linkArg ones into links to
// hrefs, in order (browser-chosen URLs, never page input).
func markupHTML(s string, hrefs ...string) htmltemplate.HTML {
	s = htmltemplate.HTMLEscapeString(s)
	s = strings.NewReplacer(emB, "<b>", emE, "</b>").Replace(s)
	for _, h := range hrefs {
		i := strings.Index(s, lkB)
		j := strings.Index(s, lkE)
		if i < 0 || j < i {
			break
		}
		s = s[:i] + `<a href="` + htmltemplate.HTMLEscapeString(h) + `">` + s[i+len(lkB):j] + `</a>` + s[j+len(lkE):]
	}
	return htmltemplate.HTML(stripMarkers.Replace(s))
}

// clipUTF8 cuts s to at most n bytes at a UTF-8 boundary.
func clipUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && s[len(s)-1]&0xC0 == 0x80 {
		s = s[:len(s)-1]
	}
	if len(s) > 0 && s[len(s)-1] >= 0xC0 {
		s = s[:len(s)-1]
	}
	return s
}

func displayTitle(title, u string) string {
	title = strings.TrimSpace(title)
	if title == "" {
		title = u
	}
	if len(title) > 300 {
		title = clipUTF8(title, 300) + "…"
	}
	return title
}

// displayURL shortens very long URLs for display.
func displayURL(u string) string {
	if len(u) > 500 {
		return clipUTF8(u, 500) + "…"
	}
	return u
}

func aboutLink(page string, v url.Values) htmltemplate.URL {
	if len(v) == 0 {
		return htmltemplate.URL("about:" + page)
	}
	return htmltemplate.URL("about:" + page + "?" + v.Encode())
}

// ---- about:history ----

// Bounds of the history page.
const (
	historyPageRows = 300   // rows per page
	maxHistoryScan  = 20000 // visits looked at for one page of a site view
	maxQueryLen     = 512
)

// normHost validates a host name of a ?host= filter ("" if invalid).
func normHost(s string) string {
	s = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), ".")
	if s == "" || len(s) > 255 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= ' ' || c == 0x7f || strings.IndexByte("/\\?#@%,;\"'<>", c) >= 0 {
			return ""
		}
	}
	return s
}

func hostMatch(h, host string) bool {
	return h == host || strings.HasSuffix(h, "."+host)
}

// dayBounds parses a "2006-01-02" local day.
func dayBounds(s string) (from, to time.Time, ok bool) {
	t, err := time.ParseInLocation("2006-01-02", s, time.Local)
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return t, t.AddDate(0, 0, 1), true
}

func sameDay(a, b time.Time) bool {
	ay, am, ad := a.Date()
	by, bm, bd := b.Date()
	return ay == by && am == bm && ad == bd
}

// historyDayLabel is a day header: "Today – Wednesday, December 23,
// 2026", "Yesterday – …", else the date.
func historyDayLabel(t, now time.Time) string {
	full := i18n.Format(i18n.DateLong(t))
	switch {
	case sameDay(t, now):
		return i18n.T("internalpages.day_today", "Today – {date}", "date", full)
	case sameDay(t, now.AddDate(0, 0, -1)):
		return i18n.T("internalpages.day_yesterday", "Yesterday – {date}", "date", full)
	}
	return full
}

// historyKey identifies a row of the history page: a URL on a local day.
type historyKey struct {
	url string
	day string
}

// collectHistory returns up to n history rows (one per URL and local day,
// newest first) made before before (zero: no limit) and not before
// notBefore (zero: no limit) that match q and, if host is set, are on host
// or its subdomains. Rows in skip are left out (they were on an earlier
// page). At most maxHistoryScan visits are looked at.
func collectHistory(h *profile.History, q, host string, before, notBefore time.Time, n int, skip map[historyKey]bool) []profile.Visit {
	if host == "" && notBefore.IsZero() && len(skip) == 0 {
		return h.Query(q, before, n)
	}
	qq := q
	if qq == "" {
		qq = host // prefilter: the URL contains the host
	}
	chunk := max(n, 500)
	seen := map[historyKey]bool{}
	var out []profile.Visit
	cursor := before
	for scanned := 0; scanned < maxHistoryScan; {
		vs := h.Query(qq, cursor, chunk)
		for _, v := range vs {
			if !notBefore.IsZero() && v.Time.Before(notBefore) {
				return out
			}
			if host != "" && !hostMatch(profile.URLHost(v.URL), host) {
				continue
			}
			k := historyKey{v.URL, v.Time.Local().Format("2006-01-02")}
			if seen[k] || skip[k] {
				continue
			}
			seen[k] = true
			out = append(out, v)
			if len(out) >= n {
				return out
			}
		}
		scanned += len(vs)
		if len(vs) < chunk {
			break
		}
		cursor = vs[len(vs)-1].Time
	}
	return out
}

// shownBefore returns the rows of the local day of before that an earlier
// page showed: their latest visit that day is at or after before.
func shownBefore(h *profile.History, q, host string, before time.Time) map[historyKey]bool {
	if before.IsZero() {
		return nil
	}
	_, end, ok := dayBounds(before.Local().Format("2006-01-02"))
	if !ok {
		return nil
	}
	skip := map[historyKey]bool{}
	for _, v := range collectHistory(h, q, host, end, before, maxHistoryScan, nil) {
		skip[historyKey{v.URL, v.Time.Local().Format("2006-01-02")}] = true
	}
	return skip
}

type histRow struct {
	ID, Key          string // element id; "day url" (the value of the row's actions)
	Time, Title, URL string
	Link, HostLink   htmltemplate.URL
}

type histDay struct {
	ID, Label, Day string
	Rows           []histRow
}

type historyData struct {
	Title, Q, Host, Msg string
	FilterText          htmltemplate.HTML // "Showing history from <b>host</b>…"
	NoProfile, Paged    bool
	Days                []histDay
	DayAction           string
	Older, Newer        htmltemplate.URL
	ConfirmHost         string
	ConfirmDay          *histConfirmDay // "Delete this day" asks first
	// ClearKey and ClearAria: the Clear browsing data shortcut, as a
	// hint and as aria-keyshortcuts, on a button-styled link (graphical
	// browser only: text mode shows a plain link, without a box).
	ClearKey, ClearAria string
}

// histConfirmDay is the confirmation dialog of "Delete this day".
type histConfirmDay struct{ Day, Title, Text string }

// rowKey is the action value of a history row: its local day and URL.
func rowKey(day, u string) string { return day + " " + u }

// rowID is a stable element id for a history row (the in-place update
// matches rows by id).
func rowID(key string) string {
	h := fnv.New64a()
	h.Write([]byte(key))
	return "h" + strconv.FormatUint(h.Sum64(), 36)
}

// historyPage builds about:history. View parameters (the URL):
//
//	q       search terms (URL or title)
//	host    only pages on this host and its subdomains
//	before  paging cursor: rows older than this Unix time in ms
//
// Actions (ic.Action, from the page's own forms through the channel):
//
//	rm=DAY URL       visits of URL on local day DAY (2006-01-02)
//	confirmday=DAY   asks to confirm delday (dialog)
//	delday=DAY       day DAY (only the matching rows in a q/host view)
//	op=delsel&sel=DAY URL…  the selected rows
//	op=confirmhost   asks to confirm delhost (dialog)
//	op=delhost&host=H  every visit to H and its subdomains
func (p *Page) historyPage(q url.Values, ic *ipCtx) string {
	d := historyData{Title: i18n.T("internalpages.history_title", "History"), Q: clipUTF8(strings.TrimSpace(q.Get("q")), maxQueryLen), Host: normHost(q.Get("host"))}
	var before time.Time
	beforeStr := ""
	if ms, err := strconv.ParseInt(q.Get("before"), 10, 64); err == nil && ms > 0 && ms < 1<<50 {
		before = time.UnixMilli(ms)
		beforeStr, d.Paged = strconv.FormatInt(ms, 10), true
	}
	if !p.cfg.TextMode {
		d.ClearKey, d.ClearAria = "Ctrl+Shift+Delete", "Control+Shift+Delete"
		if runtime.GOOS == "darwin" {
			d.ClearKey, d.ClearAria = "⇧⌘Delete", "Shift+Meta+Delete"
		}
	}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("history", d)
	}
	if d.Host != "" {
		if d.Q != "" {
			d.FilterText = markupHTML(i18n.T("internalpages.history_filter_host_q", "Showing history from {host} and its subdomains matching {q}", "host", emph(d.Host), "q", emph(d.Q)))
		} else {
			d.FilterText = markupHTML(i18n.T("internalpages.history_filter_host", "Showing history from {host} and its subdomains", "host", emph(d.Host)))
		}
	}
	h := prof.History()
	if ic.Action {
		if day := q.Get("confirmday"); day != "" {
			d.ConfirmDay = historyConfirmDay(h, day, d.Q, d.Host)
		} else {
			d.Msg, d.ConfirmHost = historyAction(h, q, d.Q, d.Host)
		}
	}

	visits := collectHistory(h, d.Q, d.Host, before, time.Time{}, historyPageRows+1, shownBefore(h, d.Q, d.Host, before))
	more := len(visits) > historyPageRows
	if more {
		visits = visits[:historyPageRows]
	}
	view := url.Values{}
	if d.Q != "" {
		view.Set("q", d.Q)
	}
	if d.Host != "" {
		view.Set("host", d.Host)
	}
	if beforeStr != "" {
		d.Newer = aboutLink("history", view)
	}
	if more {
		v := cloneValues(view)
		v.Set("before", strconv.FormatInt(visits[len(visits)-1].Time.UnixMilli(), 10))
		d.Older = aboutLink("history", v)
	}
	d.DayAction = i18n.T("internalpages.history_del_day", "Delete this day")
	if d.Q != "" || d.Host != "" {
		d.DayAction = i18n.T("internalpages.history_del_day_matching", "Delete these entries of this day")
	}
	now := time.Now()
	for _, v := range visits {
		t := v.Time.Local()
		day := t.Format("2006-01-02")
		if len(d.Days) == 0 || d.Days[len(d.Days)-1].Day != day {
			d.Days = append(d.Days, histDay{ID: "d" + day, Label: historyDayLabel(t, now), Day: day})
		}
		key := rowKey(day, v.URL)
		r := histRow{ID: rowID(key), Key: key, Time: t.Format("15:04"), Title: displayTitle(v.Title, displayURL(v.URL)), URL: displayURL(v.URL),
			Link: safeLink(v.URL)}
		if host := profile.URLHost(v.URL); host != "" && host != d.Host && normHost(host) == host {
			r.HostLink = aboutLink("history", url.Values{"host": {host}})
		}
		dd := &d.Days[len(d.Days)-1]
		dd.Rows = append(dd.Rows, r)
	}
	return renderInternal("history", d)
}

// historyConfirmDay builds the confirmation of deleting day (the rows
// matching query/host in a filtered view); nil if day is invalid.
func historyConfirmDay(h *profile.History, day, query, host string) *histConfirmDay {
	from, to, ok := dayBounds(day)
	if !ok {
		return nil
	}
	n := len(collectHistory(h, query, host, to, from, profile.MaxVisitRanges, nil))
	label := i18n.DateLong(from)
	c := &histConfirmDay{Day: day, Title: i18n.T("internalpages.history_confirm_day_title", "Delete the history of {date}?", "date", label)}
	if query != "" || host != "" {
		c.Title = i18n.T("internalpages.history_confirm_day_title_matching", "Delete the matching entries of {date}?", "date", label)
	}
	if n >= profile.MaxVisitRanges {
		c.Text = i18n.T("internalpages.history_confirm_day_more", "More than {n} entries are deleted.", "n", profile.MaxVisitRanges)
	} else {
		c.Text = i18n.T("internalpages.history_confirm_day_n", "{n, plural, one {# entry is deleted.} other {# entries are deleted.}}", "n", n)
	}
	return c
}

// historyAction runs a verified about:history action; it returns the
// toast text and the host whose removal needs confirming.
func historyAction(h *profile.History, q url.Values, query, host string) (msg, confirmHost string) {
	switch {
	case q.Get("rm") != "":
		day, u, _ := strings.Cut(q.Get("rm"), " ")
		from, to, ok := dayBounds(day)
		switch {
		case !ok || u == "":
			return i18n.T("internalpages.history_nothing_removed", "Nothing was removed."), ""
		case h.DeleteVisits(u, from, to):
			return i18n.T("internalpages.history_removed_url", "Removed {url} ({date}) from history.", "url", displayURL(u), "date", i18n.Date(from)), ""
		}
		return i18n.T("internalpages.history_already_removed", "That entry was already removed."), ""
	case q.Get("delday") != "":
		from, to, ok := dayBounds(q.Get("delday"))
		switch {
		case !ok:
			return i18n.T("internalpages.history_nothing_removed", "Nothing was removed."), ""
		case query == "" && host == "":
			if h.DeleteVisits("", from, to) {
				return i18n.T("internalpages.history_removed_day", "Removed the history of {date}.", "date", i18n.DateLong(from)), ""
			}
			return i18n.T("internalpages.history_nothing_removed", "Nothing was removed."), ""
		}
		rows := collectHistory(h, query, host, to, from, profile.MaxVisitRanges, nil)
		rs := make([]profile.VisitRange, 0, len(rows))
		for _, v := range rows {
			rs = append(rs, profile.VisitRange{URL: v.URL, From: from, To: to})
		}
		if h.DeleteVisitRanges(rs) == 0 {
			return i18n.T("internalpages.history_nothing_removed", "Nothing was removed."), ""
		}
		return i18n.T("internalpages.history_removed_matching", "{n, plural, one {Removed # matching entry of {date}.} other {Removed # matching entries of {date}.}}", "n", len(rows), "date", i18n.DateLong(from)), ""
	}
	switch q.Get("op") {
	case "delsel":
		var rs []profile.VisitRange
		for _, s := range q["sel"] {
			day, u, _ := strings.Cut(s, " ")
			if from, to, ok := dayBounds(day); ok && u != "" && len(rs) < profile.MaxVisitRanges {
				rs = append(rs, profile.VisitRange{URL: u, From: from, To: to})
			}
		}
		if len(rs) == 0 {
			return i18n.T("internalpages.history_nothing_selected", "Nothing was selected."), ""
		}
		h.DeleteVisitRanges(rs)
		return i18n.T("internalpages.history_removed_selected", "{n, plural, one {Removed # entry from history.} other {Removed # selected entries from history.}}", "n", len(rs)), ""
	case "confirmhost":
		if host != "" {
			return "", host
		}
	case "delhost":
		if hh := normHost(q.Get("host")); hh != "" {
			n := h.DeleteHost(hh)
			return i18n.T("internalpages.history_removed_host", "{n, plural, one {Removed # visit to {host} from history.} other {Removed # visits to {host} from history.}}", "n", n, "host", hh), ""
		}
	}
	return "", ""
}

// ---- about:bookmarks ----

// Bounds of the bookmarks page.
const (
	bookmarkPageRows   = 500  // rows of a folder per page
	maxBookmarkResults = 500  // search results
	maxFolderList      = 2000 // folders in the tree and the folder picker
	maxBookmarkInput   = 8 << 10
)

type bmTreeItem struct {
	Title  string
	Indent int
	Link   htmltemplate.URL
	Cur    bool
}

type bmCrumb struct {
	Title string
	Link  htmltemplate.URL
}

type bmOption struct {
	ID    int64
	Label string
	Sel   bool
}

type bmRow struct {
	ID               int64
	Folder           bool
	Title, URL, Path string
	Link, PathLink   htmltemplate.URL
	Up, Down         bool
}

// bmEdit is the edit dialog of a bookmark or folder.
type bmEdit struct {
	ID         int64
	Folder     bool
	Title, URL string
	Options    []bmOption
}

type bookmarksData struct {
	Title, Q, Msg      string
	NoProfile, Private bool
	Searching          bool
	Tree               []bmTreeItem
	TreeTruncated      bool
	Crumbs             []bmCrumb
	Folder             int64
	Start              int
	Rows               []bmRow
	Prev, Next         htmltemplate.URL
	Range              string
	ConfirmDel         *bmRow
	ConfirmCount       int
	Edit               *bmEdit
	ImportPath         string
	NewFolder          string
	AddURL, AddTitle   string
	ExportDir          string
	SearchText         htmltemplate.HTML // "Search results for <b>q</b>"
	ExportText         htmltemplate.HTML // the export label
}

// bookmarksPage builds about:bookmarks. View parameters (the URL):
//
//	folder  folder ID to show (default: the bookmarks bar)
//	start   first row of the folder (paging)
//	q       search all bookmarks (results show their folder)
//
// Actions (ic.Action, from the page's own forms through the channel):
//
//	op=edit&id=                    shows the edit dialog
//	op=save&id=&title=&url=&parent=  edit a bookmark or folder
//	op=delete&id=[&confirm=1]      a non-empty folder asks first (dialog)
//	op=up&id= / op=down&id=        move within its folder
//	op=newfolder&title=            create a folder in the shown folder
//	op=add&url=&title=             bookmark a page in the shown folder
//	op=import&path=                import a Netscape bookmark file
//	op=export                      write bookmarks_YYYY_MM_DD.html to
//	                               the download folder
//	op=cancel                      closes a dialog
func (p *Page) bookmarksPage(q url.Values, ic *ipCtx) string {
	d := bookmarksData{Title: i18n.T("internalpages.bm_title", "Bookmarks"), Q: clipUTF8(strings.TrimSpace(q.Get("q")), maxQueryLen)}
	prof := p.cfg.Profile
	if prof == nil {
		d.NoProfile = true
		return renderInternal("bookmarks", d)
	}
	bm := prof.Bookmarks()
	d.Private = prof.InMemory()
	d.Searching = d.Q != ""
	d.Folder = profile.BarFolderID
	if id, err := strconv.ParseInt(q.Get("folder"), 10, 64); err == nil {
		if f, ok := bm.Get(id); ok && f.Folder {
			d.Folder = id
		}
	}
	if s, err := strconv.Atoi(q.Get("start")); err == nil && s > 0 && s <= profile.MaxBookmarks {
		d.Start = s
	}
	formID := func() (profile.Bookmark, bool) {
		id, err := strconv.ParseInt(q.Get("id"), 10, 64)
		if err != nil {
			return profile.Bookmark{}, false
		}
		return bm.Get(id)
	}
	op := ""
	if ic.Action {
		op = q.Get("op")
	}
	folders := bm.Folders()
	switch op {
	case "edit":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			d.Msg = i18n.T("internalpages.bm_gone", "That bookmark no longer exists.")
			break
		}
		e := &bmEdit{ID: b.ID, Folder: b.Folder, Title: clipUTF8(b.Title, maxBookmarkInput), Options: folderOptions(folders, b)}
		if !b.Folder {
			e.URL = b.URL
		}
		d.Edit = e
	case "save":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			d.Msg = i18n.T("internalpages.bm_gone", "That bookmark no longer exists.")
			break
		}
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		u := strings.TrimSpace(q.Get("url"))
		if !b.Folder && u != b.URL && (len(u) > maxBookmarkInput || safeLink(u) == "") {
			d.Msg = i18n.T("internalpages.bm_bad_url", "Enter an http, https or file URL.")
			d.Edit = &bmEdit{ID: b.ID, Title: title, URL: clipUTF8(u, maxBookmarkInput), Options: folderOptions(folders, b)}
			break
		}
		if err := bm.Update(b.ID, u, title); err != nil {
			d.Msg = i18n.T("internalpages.bm_save_failed", "Could not save: {err}", "err", bookmarkErr(err))
			break
		}
		if par, err := strconv.ParseInt(q.Get("parent"), 10, 64); err == nil && par != b.Parent {
			if err := bm.Move(b.ID, par, -1); err != nil {
				d.Msg = i18n.T("internalpages.bm_move_failed", "Saved, but could not move: {err}", "err", bookmarkErr(err))
				break
			}
			d.Msg = i18n.T("internalpages.bm_saved_moved", "Saved and moved to {folder}.", "folder", bm.Path(par))
			break
		}
		d.Msg = i18n.T("common.saved", "Saved.")
	case "delete":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			d.Msg = i18n.T("internalpages.bm_gone", "That bookmark no longer exists.")
			break
		}
		if b.Folder && q.Get("confirm") != "1" {
			if n := countBookmarkTree(bm, b.ID); n > 0 {
				d.ConfirmDel = &bmRow{ID: b.ID, Title: displayTitle(b.Title, "")}
				d.ConfirmCount = n
				break
			}
		}
		if bm.Remove(b.ID) {
			if b.Folder {
				d.Msg = i18n.T("internalpages.bm_deleted_folder", "Deleted the folder “{name}”.", "name", displayTitle(b.Title, ""))
			} else {
				d.Msg = i18n.T("internalpages.bm_deleted", "Deleted “{name}”.", "name", displayTitle(b.Title, displayURL(b.URL)))
			}
			if _, ok := bm.Get(d.Folder); !ok {
				d.Folder = b.Parent
			}
		}
	case "up", "down":
		b, ok := formID()
		if !ok || b.Parent == 0 {
			break
		}
		kids := bm.Children(b.Parent)
		i := 0
		for i < len(kids) && kids[i].ID != b.ID {
			i++
		}
		if op == "up" && i > 0 {
			_ = bm.Move(b.ID, b.Parent, i-1)
		} else if op == "down" && i+1 < len(kids) {
			_ = bm.Move(b.ID, b.Parent, i+1)
		}
	case "newfolder":
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		if title == "" {
			d.Msg = i18n.T("internalpages.bm_need_folder_name", "Enter a folder name.")
		} else if _, err := bm.AddFolder(d.Folder, -1, title); err != nil {
			d.Msg = i18n.T("internalpages.bm_folder_failed", "Could not create the folder: {err}", "err", bookmarkErr(err))
			d.NewFolder = title
		} else {
			d.Msg = i18n.T("internalpages.bm_created_folder", "Created the folder “{name}”.", "name", displayTitle(title, ""))
		}
	case "add":
		u := strings.TrimSpace(q.Get("url"))
		title := clipUTF8(strings.TrimSpace(q.Get("title")), maxBookmarkInput)
		if len(u) > maxBookmarkInput || safeLink(u) == "" {
			d.Msg = i18n.T("internalpages.bm_bad_url", "Enter an http, https or file URL.")
			d.AddURL, d.AddTitle = clipUTF8(u, maxBookmarkInput), title
		} else if _, err := bm.AddIn(d.Folder, -1, u, title); err != nil {
			d.Msg = i18n.T("internalpages.bm_add_failed", "Could not add the bookmark: {err}", "err", bookmarkErr(err))
			d.AddURL, d.AddTitle = u, title
		} else {
			d.Msg = i18n.T("internalpages.bm_added", "Bookmarked {name}.", "name", displayTitle(title, displayURL(u)))
		}
	case "import":
		path := strings.TrimSpace(q.Get("path"))
		st, err := importBookmarksFile(bm, path)
		if err != nil {
			d.Msg = i18n.T("internalpages.bm_import_failed", "Could not import: {err}", "err", err.Error())
			d.ImportPath = clipUTF8(path, 4096)
			break
		}
		d.Msg = i18n.T("internalpages.bm_imported", "Imported {b, plural, one {# bookmark} other {# bookmarks}} and {f, plural, one {# folder} other {# folders}}.", "b", st.Bookmarks, "f", st.Folders)
		if st.Skipped > 0 {
			d.Msg = i18n.T("internalpages.bm_imported_skipped", "Imported {b, plural, one {# bookmark} other {# bookmarks}} and {f, plural, one {# folder} other {# folders}} ({s} entries skipped).", "b", st.Bookmarks, "f", st.Folders, "s", st.Skipped)
		}
		if st.Folder != 0 {
			d.Folder, d.Start, d.Q, d.Searching = st.Folder, 0, "", false
		}
	case "export":
		path, err := exportBookmarksFile(prof, time.Now())
		if err != nil {
			d.Msg = i18n.T("internalpages.bm_export_failed", "Could not export: {err}", "err", err.Error())
		} else {
			d.Msg = i18n.T("internalpages.bm_exported", "Exported all bookmarks to {path}.", "path", path)
		}
	}
	d.ExportDir, _ = bookmarkExportDir(prof, false)
	if d.ExportDir != "" {
		d.ExportText = markupHTML(i18n.T("internalpages.bm_export_label", "Export all bookmarks to an HTML file in {folder}", "folder", emph(d.ExportDir)))
	} else {
		d.ExportText = markupHTML(i18n.T("internalpages.bm_export_label_default", "Export all bookmarks to an HTML file in your Downloads folder"))
	}
	if d.Searching {
		d.SearchText = markupHTML(i18n.T("internalpages.bm_search_results", "Search results for {q}", "q", emph(d.Q)))
	}

	view := url.Values{}
	if d.Searching {
		view.Set("q", d.Q)
	} else {
		view.Set("folder", strconv.FormatInt(d.Folder, 10))
		if d.Start > 0 {
			view.Set("start", strconv.Itoa(d.Start))
		}
	}
	if ic.Action && (ic.View.Get("q") != view.Get("q") || ic.View.Get("folder") != view.Get("folder") && !(ic.View.Get("folder") == "" && d.Folder == profile.BarFolderID)) {
		ic.NewURL = string(aboutLink("bookmarks", view)) // the action showed another folder
	}
	folderLink := func(id int64) htmltemplate.URL {
		return aboutLink("bookmarks", url.Values{"folder": {strconv.FormatInt(id, 10)}})
	}
	if op != "" && op != "edit" {
		folders = bm.Folders() // the action may have changed them
	}
	for _, f := range folders {
		if len(d.Tree) >= maxFolderList {
			d.TreeTruncated = true
			break
		}
		d.Tree = append(d.Tree, bmTreeItem{Title: folderTitle(f.ID, f.Title), Indent: 8 + 14*min(f.Depth, profile.MaxBookmarkDepth),
			Link: folderLink(f.ID), Cur: !d.Searching && f.ID == d.Folder})
	}

	var items []profile.Bookmark
	total := 0 // rows of the folder
	if d.Searching {
		items = bm.Search(d.Q, maxBookmarkResults+1)
		if len(items) > maxBookmarkResults {
			items = items[:maxBookmarkResults]
			d.Range = i18n.T("internalpages.bm_first_results", "Showing the first {n} results.", "n", maxBookmarkResults)
		}
	} else {
		for id, n := d.Folder, 0; id != 0 && n <= profile.MaxBookmarkDepth+1; n++ {
			f, ok := bm.Get(id)
			if !ok {
				break
			}
			d.Crumbs = append([]bmCrumb{{Title: folderTitle(f.ID, f.Title), Link: folderLink(f.ID)}}, d.Crumbs...)
			id = f.Parent
		}
		all := bm.Children(d.Folder)
		if d.Start >= len(all) {
			d.Start = 0
		}
		end := min(len(all), d.Start+bookmarkPageRows)
		items = all[d.Start:end]
		if d.Start > 0 || end < len(all) {
			d.Range = i18n.T("internalpages.bm_range", "{from}–{to} of {total}", "from", d.Start+1, "to", end, "total", len(all))
			fl := strconv.FormatInt(d.Folder, 10)
			if d.Start > 0 {
				d.Prev = aboutLink("bookmarks", url.Values{"folder": {fl}, "start": {strconv.Itoa(max(0, d.Start-bookmarkPageRows))}})
			}
			if end < len(all) {
				d.Next = aboutLink("bookmarks", url.Values{"folder": {fl}, "start": {strconv.Itoa(end)}})
			}
		}
		total = len(all)
	}
	for i, b := range items {
		r := bmRow{ID: b.ID, Folder: b.Folder}
		if b.Folder {
			r.Title = folderTitle(b.ID, b.Title)
			r.Link = folderLink(b.ID)
		} else {
			r.Title = displayTitle(b.Title, displayURL(b.URL))
			r.URL = displayURL(b.URL)
			r.Link = safeLink(b.URL)
		}
		if d.Searching {
			r.Path = bm.Path(b.Parent)
			r.PathLink = folderLink(b.Parent)
		} else {
			idx := d.Start + i
			r.Up = idx > 0
			r.Down = idx+1 < total
		}
		d.Rows = append(d.Rows, r)
	}
	return renderInternal("bookmarks", d)
}

// folderOptions lists the folders b can be moved to (not b itself or a
// folder inside it), its current folder selected.
func folderOptions(folders []profile.FolderInfo, b profile.Bookmark) []bmOption {
	var out []bmOption
	skipDepth := -1
	for _, f := range folders {
		if skipDepth >= 0 {
			if f.Depth > skipDepth {
				continue
			}
			skipDepth = -1
		}
		if b.Folder && f.ID == b.ID {
			skipDepth = f.Depth
			continue
		}
		if len(out) >= maxFolderList && f.ID != b.Parent {
			continue
		}
		label := strings.Repeat("\u00a0\u00a0\u00a0", min(f.Depth, profile.MaxBookmarkDepth)) + folderTitle(f.ID, f.Title)
		out = append(out, bmOption{ID: f.ID, Label: label, Sel: f.ID == b.Parent})
	}
	return out
}

// folderTitle is the displayed title of folder id: the built-in folders
// keep their English stored titles and are shown translated.
func folderTitle(id int64, title string) string {
	switch {
	case id == profile.BarFolderID && title == "Bookmarks bar":
		return i18n.T("internalpages.bm_bar", "Bookmarks bar")
	case id == profile.OtherFolderID && title == "Other bookmarks":
		return i18n.T("internalpages.bm_other", "Other bookmarks")
	}
	return displayTitle(title, i18n.T("internalpages.bm_folder", "Folder"))
}

// countBookmarkTree counts the bookmarks and folders inside folder id.
func countBookmarkTree(bm *profile.Bookmarks, id int64) int {
	in := map[int64]bool{id: true}
	n := 0
	// the list is in tree order only within siblings: repeat until stable
	// (bounded by the depth limit)
	all := bm.All()
	for changed, pass := true, 0; changed && pass <= profile.MaxBookmarkDepth+2; pass++ {
		changed = false
		for _, x := range all {
			if !in[x.ID] && in[x.Parent] {
				in[x.ID] = true
				n++
				changed = true
			}
		}
	}
	return n
}

func bookmarkErr(err error) string {
	return strings.TrimPrefix(err.Error(), "profile: ")
}

// expandUserPath expands a leading ~ to the home directory.
func expandUserPath(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// importBookmarksFile imports the Netscape bookmark file at path (a
// regular file, at most profile.MaxImportBytes).
func importBookmarksFile(bm *profile.Bookmarks, path string) (profile.ImportStats, error) {
	path = expandUserPath(path)
	if path == "" || len(path) > 4096 || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return profile.ImportStats{}, errors.New(i18n.T("internalpages.bm_import_need_path", "enter the full path of the bookmarks file, e.g. ~/bookmarks.html"))
	}
	// check before opening: opening a FIFO or device could block or have
	// side effects
	st, err := os.Stat(path)
	if err != nil {
		return profile.ImportStats{}, err
	}
	if !st.Mode().IsRegular() {
		return profile.ImportStats{}, errors.New(i18n.T("internalpages.bm_import_not_file", "{path} is not a regular file", "path", path))
	}
	if st.Size() > profile.MaxImportBytes {
		return profile.ImportStats{}, errors.New(i18n.T("internalpages.bm_import_too_large", "the file is too large"))
	}
	f, err := os.Open(path)
	if err != nil {
		return profile.ImportStats{}, err
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return profile.ImportStats{}, errors.New(i18n.T("internalpages.bm_import_not_file", "{path} is not a regular file", "path", path))
	}
	stats, err := bm.ImportHTML(io.LimitReader(f, profile.MaxImportBytes+1))
	if errors.Is(err, profile.ErrImportTooLarge) {
		return stats, errors.New(i18n.T("internalpages.bm_import_too_large", "the file is too large"))
	}
	if err != nil {
		return stats, errors.New(bookmarkErr(err))
	}
	return stats, nil
}

// bookmarkExportDir is the download folder (the DownloadDir setting, else
// the OS Downloads folder); create makes it if it does not exist.
func bookmarkExportDir(prof *profile.Profile, create bool) (string, error) {
	dir := ""
	if ps := prof.Prefs(); ps != nil {
		dir = ps.Get().DownloadDir
	}
	if dir == "" {
		dir = download.DefaultDir()
	}
	if dir == "" || !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
		return "", errors.New(i18n.T("internalpages.bm_no_download_dir", "no download folder is set (Settings › Downloads)"))
	}
	dir = filepath.Clean(dir)
	if create {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return "", err
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return "", errors.New(i18n.T("internalpages.bm_not_folder", "{path} is not a folder", "path", dir))
		}
	}
	return dir, nil
}

// exportBookmarksFile writes all bookmarks to bookmarks_YYYY_MM_DD.html in
// the download folder, never replacing an existing file (" (1)", " (2)"…
// are added), and returns its path.
func exportBookmarksFile(prof *profile.Profile, now time.Time) (string, error) {
	dir, err := bookmarkExportDir(prof, true)
	if err != nil {
		return "", err
	}
	base := "bookmarks_" + now.Format("2006_01_02")
	for i := 0; i < 1000; i++ {
		name := base + ".html"
		if i > 0 {
			name = fmt.Sprintf("%s (%d).html", base, i)
		}
		path := filepath.Join(dir, name)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		werr := prof.Bookmarks().ExportHTML(f)
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		if werr != nil {
			os.Remove(path) // our own partial file
			return "", werr
		}
		return path, nil
	}
	return "", errors.New(i18n.T("internalpages.bm_too_many_exports", "too many exported files in {path}", "path", dir))
}

// settingsPage, the about:settings sections and clearKinds are in
// settings_sections.go.
