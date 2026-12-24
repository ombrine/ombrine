package engine

import (
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"browser/internal/i18n"
)

// Settings sub-pages: about:settings?page=ID shows a long list of one
// section on a page of its own (all site data, the hardware video
// sites), as Chromium's "See all site data and permissions". The section
// keeps its main controls, a one-line summary and a link to the
// sub-page (SettingsSubPageURL).
//
// A sub-page is about:settings itself: the same layout and sidebar, the
// same internal page channel (internalchannel.go). Its forms carry the
// owning section's SettingsContext.Hidden inputs and are handled by that
// section's Action, so a sub-page adds no action path and no new form
// protection is needed. Its view parameters are page, q (a filter), sort
// and n (rows shown): they stay in the URL, so reload and history keep
// the view, and nothing else in the URL reaches an action. A settings
// search (?search=) shows the main page's results, whatever page says.

// SettingsSubPage is a sub-page of about:settings.
type SettingsSubPage struct {
	// ID is the ?page= value ([a-z0-9-], at most 40 bytes).
	ID string
	// Section is the ID of the section that links to the sub-page and
	// whose Action handles its forms.
	Section string
	// TitleMsg is the sub-page's title (tab title and heading).
	TitleMsg i18n.Msg
	// Render returns the sub-page body (html/template; forms contain
	// {{.C.Hidden}}). c.Query holds the view parameters.
	Render func(c *SettingsContext) htmltemplate.HTML
}

var settingsSubReg struct {
	mu    sync.Mutex
	pages map[string]SettingsSubPage
}

// RegisterSettingsSubPage adds (or replaces) a sub-page. Goroutine-safe;
// usually called from init.
func RegisterSettingsSubPage(sp SettingsSubPage) {
	if !validSectionID(sp.ID) || !validSectionID(sp.Section) || sp.Render == nil {
		return
	}
	settingsSubReg.mu.Lock()
	defer settingsSubReg.mu.Unlock()
	if settingsSubReg.pages == nil {
		settingsSubReg.pages = map[string]SettingsSubPage{}
	}
	settingsSubReg.pages[sp.ID] = sp
}

func lookupSettingsSubPage(id string) (SettingsSubPage, bool) {
	if !validSectionID(id) {
		return SettingsSubPage{}, false
	}
	settingsSubReg.mu.Lock()
	defer settingsSubReg.mu.Unlock()
	sp, ok := settingsSubReg.pages[id]
	return sp, ok
}

// settingsSubViewKeys are the sub-pages' view parameters besides page.
var settingsSubViewKeys = []string{"q", "sort", "n"}

func init() {
	viewKeys["settings"]["page"] = true
	for _, k := range settingsSubViewKeys {
		viewKeys["settings"][k] = true
	}
}

// SettingsSubPageURL returns the URL of sub-page id with the view values
// of v (q, sort, n; others are dropped).
func SettingsSubPageURL(id string, v url.Values) htmltemplate.URL {
	w := url.Values{"page": {id}}
	for _, k := range settingsSubViewKeys {
		if s := v.Get(k); s != "" {
			w.Set(k, s)
		}
	}
	return aboutLink("settings", w)
}

// maxSubPageFilter bounds the ?q= filter of a sub-page.
const maxSubPageFilter = 256

// subPageFilter returns a sub-page's ?q= filter: trimmed, lower case,
// at most maxSubPageFilter bytes.
func subPageFilter(c *SettingsContext) string {
	return strings.ToLower(strings.TrimSpace(clipUTF8(c.Query.Get("q"), maxSubPageFilter)))
}

// subPageRows returns how many rows a sub-page shows: ?n= rounded up to
// a multiple of step, between step and max.
func subPageRows(c *SettingsContext, step, max int) int {
	n, err := strconv.Atoi(c.Query.Get("n"))
	if err != nil || n <= step {
		return step
	}
	if n >= max {
		return max
	}
	return (n + step - 1) / step * step
}

// settingsSubView is a sub-page as the settings template shows it.
type settingsSubView struct {
	ID, Title, BackLabel string
	Back                 htmltemplate.URL
	Body                 htmltemplate.HTML
}

// buildSettingsSubPage fills d for sub-page sp of the section owner: its
// body, and the sidebar (links to the main page's groups, the owner's
// group current). Only the sub-page is rendered, not every section.
func buildSettingsSubPage(d *settingsPageData, sections []SettingsSection, owner SettingsSection, sp SettingsSubPage, c *SettingsContext) {
	c.section = owner.ID
	title := sp.TitleMsg.T()
	d.Title = title
	d.SideBase = "about:settings"
	d.Sub = &settingsSubView{ID: sp.ID, Title: title, Back: htmltemplate.URL("about:settings#" + owner.ID),
		BackLabel: i18n.T("settings.subpage.back", "Back to {section}", "section", owner.displayTitle()),
		Body:      safeSubPageRender(sp, c)}
	cur := settingsGroupIndex(owner)
	present := make([]bool, len(settingsGroups))
	for _, s := range sections {
		present[settingsGroupIndex(s)] = true
	}
	for i, g := range settingsGroups {
		if present[i] {
			d.Groups = append(d.Groups, settingsGroupView{ID: g.id, Title: settingsGroupTitle(g.title), Cur: i == cur})
		}
	}
}

func safeSubPageRender(sp SettingsSubPage, c *SettingsContext) (h htmltemplate.HTML) {
	defer func() {
		if r := recover(); r != nil {
			h = htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(i18n.T("settings.section_render_failed", "This section could not be shown.")) + `</p>`)
		}
	}()
	return sp.Render(c)
}

// settingsSubPageCSS styles sub-pages (after settingsLayoutCSS).
const settingsSubPageCSS = `
.subhead{display:flex;align-items:center;gap:6px;margin:4px 0 6px}
.subhead h2{font-size:18px;font-weight:normal;margin:6px 0}
a.back{flex:none;width:32px;height:32px;line-height:32px;text-align:center;border-radius:16px;font-size:20px;text-decoration:none}
a.back:hover{background:#e8eaed}
.sdtools{display:flex;flex-wrap:wrap;align-items:center;gap:6px 10px;margin:6px 0 10px}
.sdtools input[type=search]{flex:1 1 200px;min-width:0;font-size:14px;padding:4px 8px;border:1px solid #dadce0;border-radius:4px;background:#fff;color:#202124}
table.sd{width:100%;border-collapse:collapse;font-size:13px}
table.sd th,table.sd td{text-align:left;padding:6px 4px;border-bottom:1px solid #eee;overflow-wrap:anywhere;vertical-align:baseline}
table.sd thead th{font-weight:normal;color:#5f6368;font-size:12px;border-bottom:1px solid #ddd}
table.sd tbody th{font-weight:normal;font-size:14px}
table.sd td.num{white-space:nowrap}
table.sd td.act{text-align:right;white-space:nowrap}
table.sd form{margin:0}
p.more{margin:10px 0}
@media (max-width:600px){
table.sd thead{display:none}
table.sd,table.sd tbody,table.sd tr,table.sd th,table.sd td{display:block;width:auto}
table.sd tr{border-bottom:1px solid #eee;padding:6px 0}
table.sd th,table.sd td,table.sd td.act{border:0;padding:1px 4px;text-align:left}
}
@media (prefers-color-scheme: dark){
:root a.back:hover{background:#35363a}
:root .sdtools input[type=search]{background:#202124;border-color:#5f6368;color:#e8eaed}
:root table.sd th,:root table.sd td,:root table.sd tr{border-color:#3c4043}
:root table.sd thead th{color:#9aa0a6}
}
`
