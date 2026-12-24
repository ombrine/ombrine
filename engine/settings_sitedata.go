package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"browser/internal/i18n"
	"browser/profile"
)

// about:settings?page=sitedata: every site that keeps cookies or storage
// in the profile, with its size and a Delete button, a filter (?q=, also
// what the site information popup opens with a site), sorting by name or
// size (?sort=size) and "Delete all". A sub-page of the "Cookies and site
// data" section (settings_subpage.go), whose Action (siteDataAction:
// dataclear, dataclearall) handles its forms. At most ?n= rows are
// rendered (siteDataPageStep more per "Show more", up to
// maxSiteDataPageRows) so profiles with thousands of sites stay fast.

const (
	siteDataPageStep    = 100
	maxSiteDataPageRows = 1000
)

var siteDataPageTmpl = htmltemplate.Must(htmltemplate.New("sitedata").Funcs(i18n.Funcs()).Parse(`
<form action="about:settings" method="get" role="search" class="sdtools" id="sd-search"><input type="hidden" name="page" value="sitedata">
<label for="sd-q">{{T "settings.site_data.search" "Search sites"}}</label><input type="search" id="sd-q" name="q" value="{{.Q}}" maxlength="256" placeholder="example.com" autocomplete="off">
<label for="sd-sort">{{T "settings.site_data.sort" "Sort by"}}</label><select id="sd-sort" name="sort"><option value="name"{{if ne .Sort "size"}} selected{{end}}>{{T "settings.site_data.sort_name" "Site name"}}</option><option value="size"{{if eq .Sort "size"}} selected{{end}}>{{T "settings.site_data.sort_size" "Size (largest first)"}}</option></select>
<input type="submit" value="{{T "common.search" "Search"}}"></form>
{{if not .Any}}<p class="note" id="sd-status">{{T "settings.site_data.data_none" "No site keeps cookies or data."}}</p>{{else}}
<p class="note" id="sd-status">{{.Total}}{{if .Q}} {{if .Matches}}{{T "settings.site_data.matches" "{n, plural, one {# site matches} other {# sites match}} “{q}”." "n" .Matches "q" .Q}}{{else}}{{T "settings.site_data.no_match" "No site matches “{q}”." "q" .Q}}{{end}}{{end}}</p>
{{if .Rows}}<table class="sd" id="sd-list"><thead><tr><th scope="col">{{T "settings.sites.site" "Site"}}</th><th scope="col">{{T "settings.site_data.col_data" "Cookies and storage"}}</th><th scope="col">{{T "settings.site_data.col_size" "Size"}}</th><th scope="col"><span class="vh">{{T "settings.site_data.col_actions" "Actions"}}</span></th></tr></thead>
<tbody>{{range .Rows}}<tr id="r{{.N}}"><th scope="row">{{.Site}}</th><td>{{.Desc}}</td><td class="num">{{.Size}}</td><td class="act"><form action="about:settings" method="get" id="data-{{.Site}}">{{$.C.Hidden}}<input type="hidden" name="site" value="{{.Site}}"><button type="submit" class="link danger" name="op" value="dataclear" aria-label="{{T "settings.site_data.delete_label" "Delete the cookies and data of {site}" "site" .Site}}">{{T "common.delete" "Delete"}}</button></form></td></tr>
{{end}}</tbody></table>{{end}}
{{if .More}}<p class="more" id="sd-more">{{T "settings.site_data.more" "{n, plural, one {# more site not shown.} other {# more sites not shown.}}" "n" .More}} {{if .MoreLink}}<a href="{{.MoreLink}}">{{T "settings.site_data.show_more" "Show more"}}</a>{{else}}{{T "settings.site_data.refine" "Search to find a site."}}{{end}}</p>{{end}}
<form action="about:settings" method="get" id="sd-clearall">{{.C.Hidden}}<div class="opt"><span class="lab">{{T "settings.site_data.delete_all_label" "Delete all cookies and site data"}}</span><button type="submit" class="danger" name="op" value="dataclearall" data-guard>{{T "settings.site_data.delete_all" "Delete all"}}</button></div></form>{{end}}
`))

type siteDataPageRow struct {
	N                int
	Site, Desc, Size string
}

func renderSiteDataPage(c *SettingsContext) htmltemplate.HTML {
	q := subPageFilter(c)
	sortBy := c.Query.Get("sort")
	if sortBy != "size" {
		sortBy = "name"
	}
	d := map[string]any{"C": c, "Q": q, "Sort": sortBy}
	prof := c.Profile
	if prof == nil {
		return execSiteDataPage(d)
	}
	all := prof.SiteData() // sorted by site
	var cookies int
	var total int64
	norm := ""
	if q != "" {
		norm = profile.NormalizeSite(q) // "https://www.example.com/x" finds example.com
	}
	match := all[:0:0]
	for _, e := range all {
		cookies += e.Cookies
		total += int64(e.CookieBytes) + e.StorageBytes
		if q == "" || strings.Contains(e.Site, q) || norm != "" && e.Site == norm {
			match = append(match, e)
		}
	}
	d["Any"] = len(all) > 0
	d["Total"] = i18n.T("settings.site_data.total", "{sites, plural, one {# site} other {# sites}}, {n, plural, one {# cookie} other {# cookies}}, {size} in all.",
		"sites", len(all), "n", cookies, "size", i18n.Bytes(total))
	d["Matches"] = len(match)
	size := func(e profile.SiteDataEntry) int64 { return int64(e.CookieBytes) + e.StorageBytes }
	if sortBy == "size" {
		sort.SliceStable(match, func(i, j int) bool { return size(match[i]) > size(match[j]) })
	}
	limit := subPageRows(c, siteDataPageStep, maxSiteDataPageRows)
	shown := min(len(match), limit)
	rows := make([]siteDataPageRow, 0, shown)
	for i, e := range match[:shown] {
		rows = append(rows, siteDataPageRow{N: i, Site: e.Site, Desc: siteDataDesc(e), Size: i18n.Format(i18n.Bytes(size(e)))})
	}
	d["Rows"] = rows
	if more := len(match) - shown; more > 0 {
		d["More"] = more
		if limit < maxSiteDataPageRows {
			v := url.Values{"q": {q}, "n": {strconv.Itoa(limit + siteDataPageStep)}}
			if sortBy == "size" {
				v.Set("sort", sortBy)
			}
			// to the first new row
			d["MoreLink"] = SettingsSubPageURL("sitedata", v) + htmltemplate.URL("#r"+strconv.Itoa(shown))
		}
	}
	return execSiteDataPage(d)
}

func execSiteDataPage(d map[string]any) htmltemplate.HTML {
	var buf bytes.Buffer
	if err := siteDataPageTmpl.Execute(&buf, d); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

func init() {
	RegisterSettingsSubPage(SettingsSubPage{ID: "sitedata", Section: "site-data",
		TitleMsg: i18n.M("settings.site_data.page_title", "All site data"), Render: renderSiteDataPage})
}
