package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/brand"
	"browser/internal/i18n"
)

// about:help: the keys of the embedding user interface. Text mode passes
// its key table (Config.HelpKeys, the same table as its ? overlay) and
// shows the page at start and in new tabs; without a table (the
// graphical browser) the page points to the manual's keyboard shortcuts
// chapter. Like the other internal pages it is a fixed html/template
// page without scripts, the same with or without a profile.

func init() {
	channelPages["help"] = (*Page).helpPage
	viewKeys["help"] = map[string]bool{}
}

// HelpGroup is a group of keys on about:help (Config.HelpKeys).
type HelpGroup struct {
	Name string
	Keys []HelpKey
}

// HelpKey is one row of about:help: the keys and what they do.
type HelpKey struct{ Keys, What string }

// maxHelpRows bounds the table an embedder passes.
const maxHelpRows = 500

type helpPageData struct {
	internalData
	Groups  []HelpGroup
	Program string
}

func (p *Page) helpPage(q url.Values, ic *ipCtx) string {
	d := helpPageData{internalData: internalData{Title: i18n.T("abouthelp.title", "Help")}, Program: brand.Program}
	n := 0
	for _, g := range p.cfg.HelpKeys {
		if n += len(g.Keys); n > maxHelpRows {
			break
		}
		d.Groups = append(d.Groups, g)
	}
	var b strings.Builder
	if err := helpTemplate.ExecuteTemplate(&b, "help", d); err != nil {
		return errorPageHTML("about:help", err)
	}
	return b.String()
}

const helpCSS = `
p.start{font-size:16px;margin:16px 0}
h2.grp{font-size:16px;margin:22px 0 4px}
dl.keys{display:grid;grid-template-columns:minmax(0,12em) minmax(0,1fr);gap:4px 18px;margin:8px 0}
dl.keys dt{margin:0;font-family:monospace;font-weight:normal;white-space:pre}
dl.keys dd{margin:0}
ul.quick{padding-left:20px}
`

var helpTemplate = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Parse(`
{{define "help"}}{{template "head" .}}</header>
<style>` + helpCSS + `</style>
<main>
{{if .Groups}}<p class="start">{{T "abouthelp.press_before" "Press"}} <b>g</b> {{T "abouthelp.press_after" "to open an address."}}</p>
{{range .Groups}}<h2 class="grp">{{.Name}}</h2>
<dl class="keys">{{range .Keys}}<dt>{{.Keys}}</dt><dd>{{.What}}</dd>{{end}}</dl>
{{end}}{{else}}<p class="start">{{T "abouthelp.manual" "Keyboard shortcuts are listed in the manual, in the Keyboard shortcuts chapter (docs/shortcuts.md)."}}</p>
{{end}}<h2 class="grp">{{T "abouthelp.your_pages" "Your pages"}}</h2>
<ul class="quick"><li><a href="about:bookmarks">{{T "internalpages.nav_bookmarks" "Bookmarks"}}</a></li><li><a href="about:history">{{T "internalpages.nav_history" "History"}}</a></li><li><a href="about:downloads">{{T "internalpages.nav_downloads" "Downloads"}}</a></li></ul>
<p class="note">{{T "abouthelp.flags" "Command-line flags: run"}} <code>{{.Program}} -help</code>.</p>
</main></body></html>{{end}}
`))
