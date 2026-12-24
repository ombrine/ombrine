package reader

import (
	"html"
	"net/url"
	"strconv"
	"strings"

	htmlp "browser/html"
)

// PageOptions are the reader page's typography settings.
type PageOptions struct {
	Theme   string `json:"theme"` // ThemeAuto (follows prefers-color-scheme), ThemeLight, ThemeDark, ThemeSepia
	Size    int    `json:"size"`  // font size step, 0..len(FontSizes)-1
	Width   int    `json:"width"` // line length step, 0..len(Widths)-1
	Font    string `json:"font"`  // FontSerif or FontSans
	NoTools bool   `json:"-"`     // no toolbar (text mode)
}

// Theme and font names.
const (
	ThemeAuto  = "auto"
	ThemeLight = "light"
	ThemeDark  = "dark"
	ThemeSepia = "sepia"
	FontSerif  = "serif"
	FontSans   = "sans"
)

// FontSizes (CSS px) and Widths (content max-width, em) of the steps.
var (
	FontSizes = []int{14, 16, 18, 20, 22, 24, 28, 32, 38}
	Widths    = []int{26, 32, 38, 46, 58}
)

// DefaultPageOptions are the settings of a new profile.
func DefaultPageOptions() PageOptions {
	return PageOptions{Theme: ThemeAuto, Size: 3, Width: 2, Font: FontSerif}
}

// Normalize clamps o to valid values.
func (o PageOptions) Normalize() PageOptions {
	switch o.Theme {
	case ThemeAuto, ThemeLight, ThemeDark, ThemeSepia:
	default:
		o.Theme = ThemeAuto
	}
	if o.Font != FontSans {
		o.Font = FontSerif
	}
	o.Size = max(0, min(o.Size, len(FontSizes)-1))
	o.Width = max(0, min(o.Width, len(Widths)-1))
	return o
}

// RootClass is the class attribute of the reader page's <html> element
// for o (the engine rewrites it when a toolbar button changes a setting).
func (o PageOptions) RootClass() string {
	o = o.Normalize()
	return "rd t-" + o.Theme + " fs-" + strconv.Itoa(o.Size) + " w-" + strconv.Itoa(o.Width) + " f-" + o.Font
}

// Toolbar actions (data-rdr attribute values of the page's buttons).
const (
	ActSmaller = "smaller"
	ActLarger  = "larger"
	ActNarrow  = "narrower"
	ActWide    = "wider"
	ActFont    = "font"
	ActClose   = "close"
	ActTheme   = "theme-" // + theme name
)

// Apply returns o changed by a toolbar action; ok is false for unknown
// actions.
func (o PageOptions) Apply(act string) (PageOptions, bool) {
	o = o.Normalize()
	switch {
	case act == ActSmaller:
		o.Size--
	case act == ActLarger:
		o.Size++
	case act == ActNarrow:
		o.Width--
	case act == ActWide:
		o.Width++
	case act == ActFont:
		if o.Font == FontSans {
			o.Font = FontSerif
		} else {
			o.Font = FontSans
		}
	case strings.HasPrefix(act, ActTheme):
		o.Theme = strings.TrimPrefix(act, ActTheme)
	default:
		return o, false
	}
	return o.Normalize(), true
}

// Page renders the article as a complete reader page. The page has no
// script; its toolbar buttons carry data-rdr actions that the browser
// handles itself.
func (a *Article) Page(o PageOptions) string {
	o = o.Normalize()
	var b strings.Builder
	esc := html.EscapeString
	b.WriteString("<!DOCTYPE html>\n<html class=\"" + esc(o.RootClass()) + "\"")
	if a.Lang != "" {
		b.WriteString(` lang="` + esc(a.Lang) + `"`)
	}
	if a.Dir != "" {
		b.WriteString(` dir="` + esc(a.Dir) + `"`)
	}
	b.WriteString("><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width\">")
	b.WriteString("<title>" + esc(a.Title) + "</title><style>" + pageCSS + "</style></head><body>")
	if !o.NoTools {
		b.WriteString(toolbarHTML(o))
	}
	b.WriteString(`<main class="rd-main"><header class="rd-head">`)
	if site := a.siteLabel(); site != "" {
		b.WriteString(`<div class="rd-site">` + esc(site) + `</div>`)
	}
	if a.Title != "" {
		b.WriteString(`<h1 class="rd-title" dir="auto">` + esc(a.Title) + `</h1>`)
	}
	var meta []string
	if a.Byline != "" {
		meta = append(meta, `<span class="rd-byline">`+esc(a.Byline)+`</span>`)
	}
	if a.Date != "" {
		if a.DateISO != "" {
			meta = append(meta, `<time datetime="`+esc(a.DateISO)+`">`+esc(a.Date)+`</time>`)
		} else {
			meta = append(meta, `<span>`+esc(a.Date)+`</span>`)
		}
	}
	meta = append(meta, `<span class="rd-time">`+esc(ReadingTime(a.Minutes))+`</span>`)
	b.WriteString(`<div class="rd-meta">` + strings.Join(meta, ` <span class="rd-sep">·</span> `) + `</div></header>`)
	if a.LeadImage != "" {
		b.WriteString(`<figure class="rd-lead"><img alt="" src="` + esc(a.LeadImage) + `"></figure>`)
	}
	b.WriteString(`<article class="rd-content" dir="auto">`)
	if a.Content != nil {
		b.WriteString(htmlp.SerializeChildren(a.Content))
	}
	b.WriteString(`</article>`)
	if a.URL != "" {
		b.WriteString(`<footer class="rd-foot"><a href="` + esc(a.URL) + `">` + esc(displayURL(a.URL)) + `</a></footer>`)
	}
	b.WriteString("</main></body></html>\n")
	return b.String()
}

func (a *Article) siteLabel() string {
	if a.SiteName != "" {
		return a.SiteName
	}
	if u, err := url.Parse(a.URL); err == nil {
		return strings.TrimPrefix(u.Hostname(), "www.")
	}
	return ""
}

func displayURL(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return clip(s, 120)
	}
	d := strings.TrimPrefix(u.Hostname(), "www.") + u.EscapedPath()
	if un, err := url.PathUnescape(d); err == nil {
		d = un
	}
	return clip(d, 120)
}

// ButtonState is the state of a toolbar button for the current settings.
type ButtonState struct {
	Pressed, Disabled bool
	Label, Title      string // the font button's label changes ("" otherwise)
}

// ButtonState returns the state of the toolbar button with action act.
func (o PageOptions) ButtonState(act string) ButtonState {
	o = o.Normalize()
	switch {
	case act == ActSmaller:
		return ButtonState{Disabled: o.Size == 0}
	case act == ActLarger:
		return ButtonState{Disabled: o.Size == len(FontSizes)-1}
	case act == ActNarrow:
		return ButtonState{Disabled: o.Width == 0}
	case act == ActWide:
		return ButtonState{Disabled: o.Width == len(Widths)-1}
	case act == ActFont:
		if o.Font == FontSans {
			return ButtonState{Label: "Serif", Title: "Switch to serif font"}
		}
		return ButtonState{Label: "Sans", Title: "Switch to sans-serif font"}
	case strings.HasPrefix(act, ActTheme):
		return ButtonState{Pressed: o.Theme == strings.TrimPrefix(act, ActTheme)}
	}
	return ButtonState{}
}

func toolbarHTML(o PageOptions) string {
	btn := func(act, label, title string) string {
		st := o.ButtonState(act)
		if st.Label != "" {
			label, title = html.EscapeString(st.Label), st.Title
		}
		s := `<button type="button" data-rdr="` + act + `" title="` + title + `" aria-label="` + title + `"`
		if st.Pressed {
			s += ` aria-pressed="true" class="on"`
		}
		if st.Disabled {
			s += ` disabled`
		}
		return s + `>` + label + `</button>`
	}
	var b strings.Builder
	b.WriteString(`<div class="rd-bar" role="toolbar" aria-label="Reader view settings">`)
	b.WriteString(`<span class="rd-grp">`)
	b.WriteString(btn(ActSmaller, `<span class="sm">A</span>−`, "Smaller text"))
	b.WriteString(btn(ActLarger, `A+`, "Larger text"))
	b.WriteString(`</span><span class="rd-grp">`)
	b.WriteString(btn(ActNarrow, `→←`, "Narrower lines"))
	b.WriteString(btn(ActWide, `←→`, "Wider lines"))
	b.WriteString(`</span><span class="rd-grp">`)
	b.WriteString(btn(ActFont, "", ""))
	b.WriteString(`</span><span class="rd-grp rd-themes">`)
	for _, t := range []struct{ id, label string }{{ThemeAuto, "Auto"}, {ThemeLight, "Light"}, {ThemeDark, "Dark"}, {ThemeSepia, "Sepia"}} {
		b.WriteString(btn(ActTheme+t.id, t.label, t.label+" theme"))
	}
	b.WriteString(`</span><span class="rd-grp rd-end">`)
	b.WriteString(btn(ActClose, `✕`, "Close reader view"))
	b.WriteString(`</span></div>`)
	return b.String()
}

// pageCSS styles the reader page. Light, dark and sepia themes; "auto"
// follows prefers-color-scheme (the browser's light/dark theme).
var pageCSS = func() string {
	var b strings.Builder
	b.WriteString(`
:root{color-scheme:light dark}
html{background:#fff;color:#1b1b1f}
body{margin:0;line-height:1.6;-webkit-text-size-adjust:100%}
.f-serif body{font-family:Charter,"Bitstream Charter","Sitka Text",Cambria,Georgia,"Noto Serif","DejaVu Serif",serif}
.f-sans body{font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Noto Sans","DejaVu Sans",Helvetica,Arial,sans-serif}
.rd-main{margin:0 auto;padding:24px 24px 64px}
.rd-bar{display:flex;flex-wrap:wrap;gap:6px 14px;align-items:center;justify-content:center;padding:8px 12px;border-bottom:1px solid #d7d7db;font:14px system-ui,-apple-system,"Segoe UI",Roboto,"Noto Sans","DejaVu Sans",sans-serif;background:#f9f9fb}
.rd-grp{display:inline-flex;gap:4px}
.rd-bar button{font:inherit;min-width:36px;height:30px;padding:0 9px;border:1px solid #cfcfd8;border-radius:6px;background:#fff;color:#15141a;cursor:pointer}
.rd-bar button:hover{background:#e0e0e6}
.rd-bar button:disabled{opacity:.45;cursor:default}
.rd-bar button.on{border-color:#0061e0;box-shadow:inset 0 0 0 1px #0061e0}
.rd-bar .sm{font-size:.8em}
.rd-head{margin:8px 0 28px}
.rd-site{font-size:.8em;opacity:.75;margin-bottom:.4em;font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Noto Sans","DejaVu Sans",sans-serif}
.rd-title{font-size:1.75em;line-height:1.2;margin:0 0 .45em;font-weight:700}
.rd-meta{font-size:.82em;opacity:.8;font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Noto Sans","DejaVu Sans",sans-serif}
.rd-sep{margin:0 .3em}
.rd-lead{margin:0 0 1.5em}
.rd-content{overflow-wrap:break-word}
.rd-content h2,.rd-content h3,.rd-content h4,.rd-content h5,.rd-content h6{line-height:1.25;margin:1.6em 0 .5em}
.rd-content h2{font-size:1.35em}.rd-content h3{font-size:1.18em}.rd-content h4,.rd-content h5,.rd-content h6{font-size:1em}
.rd-content p,.rd-content ul,.rd-content ol,.rd-content dl,.rd-content blockquote,.rd-content pre,.rd-content table,.rd-content figure{margin:0 0 1em}
.rd-content li{margin:.25em 0}
.rd-content img,.rd-lead img{max-width:100%;height:auto;display:block;margin:0 auto}
.rd-content li img,.rd-content p img{display:inline;vertical-align:middle}
.rd-content figure{margin:1.5em 0}
.rd-content figcaption{font-size:.82em;opacity:.8;margin-top:.5em;text-align:center}
.rd-content blockquote{border-left:3px solid #c8c8d0;padding:0 0 0 1em;margin-left:0;font-style:italic}
.rd-content pre{font-size:.8em;line-height:1.45;padding:.8em 1em;overflow:auto;white-space:pre;border-radius:6px;background:#f0f0f4}
.rd-content code,.rd-content kbd,.rd-content samp{font-family:ui-monospace,"DejaVu Sans Mono","Noto Sans Mono",Menlo,Consolas,monospace;font-size:.88em}
.rd-content :not(pre)>code{padding:.1em .3em;border-radius:4px;background:#f0f0f4}
.rd-content table{border-collapse:collapse;font-size:.85em;display:block;overflow-x:auto;max-width:100%}
.rd-content th,.rd-content td{border:1px solid #d7d7db;padding:.35em .6em;vertical-align:top;text-align:start}
.rd-content th{background:#f0f0f4}
.rd-content hr{border:0;border-top:1px solid #d7d7db;margin:2em 0}
.rd-content a{text-decoration:underline}
a{color:#0060df}
.rd-foot{margin-top:3em;padding-top:1em;border-top:1px solid #d7d7db;font-size:.8em;font-family:system-ui,-apple-system,"Segoe UI",Roboto,"Noto Sans","DejaVu Sans",sans-serif;opacity:.8}
`)
	for i, px := range FontSizes {
		b.WriteString(".fs-" + strconv.Itoa(i) + " body{font-size:" + strconv.Itoa(px) + "px}\n")
	}
	for i, em := range Widths {
		b.WriteString(".w-" + strconv.Itoa(i) + " .rd-main{max-width:" + strconv.Itoa(em) + "em}\n")
	}
	// themes: dark and sepia rules, "auto" takes the dark rules in a
	// dark browser theme
	dark := `html{background:#1c1b22;color:#e9e8ec}
.rd-bar{background:#2b2a33;border-color:#4a4950}
.rd-bar button{background:#42414d;border-color:#5b5a66;color:#fbfbfe}
.rd-bar button:hover{background:#52525e}
.rd-bar button.on{border-color:#00ddff;box-shadow:inset 0 0 0 1px #00ddff}
.rd-content pre,.rd-content :not(pre)>code,.rd-content th{background:#2b2a33}
.rd-content th,.rd-content td,.rd-content hr,.rd-foot{border-color:#4a4950}
.rd-content blockquote{border-color:#5b5a66}
a{color:#8cc4ff}
`
	sepia := `html{background:#f4ecd8;color:#5b4636}
.rd-bar{background:#ede3cb;border-color:#d8c8a6}
.rd-bar button{background:#f8f1e1;border-color:#d8c8a6;color:#5b4636}
.rd-bar button:hover{background:#e6d9bb}
.rd-content pre,.rd-content :not(pre)>code,.rd-content th{background:#ebe0c6}
.rd-content th,.rd-content td,.rd-content hr,.rd-foot{border-color:#d8c8a6}
.rd-content blockquote{border-color:#c8b48e}
a{color:#8a4b14}
`
	scope := func(rules, prefix string) string {
		var out strings.Builder
		for _, line := range strings.Split(strings.TrimSpace(rules), "\n") {
			i := strings.IndexByte(line, '{')
			sels := strings.Split(line[:i], ",")
			for k, s := range sels {
				s = strings.TrimSpace(s)
				if strings.HasPrefix(s, "html") {
					sels[k] = "html" + prefix + s[4:]
				} else {
					sels[k] = "html" + prefix + " " + s
				}
			}
			out.WriteString(strings.Join(sels, ",") + line[i:] + "\n")
		}
		return out.String()
	}
	b.WriteString(".t-light{color-scheme:light}.t-dark{color-scheme:dark}.t-sepia{color-scheme:light}\n")
	b.WriteString(scope(dark, ".t-dark"))
	b.WriteString(scope(sepia, ".t-sepia"))
	b.WriteString("@media (prefers-color-scheme: dark){\n" + scope(dark, ".t-auto") + "}\n")
	b.WriteString(`@media print{
html.rd.rd .rd-bar{display:none}
html.rd.rd{background:#fff;color:#000}
html.rd.rd body{font-size:12pt}
html.rd.rd .rd-main{max-width:none;padding:0}
html.rd.rd a{color:inherit}
html.rd.rd .rd-content pre,html.rd.rd .rd-content :not(pre)>code,html.rd.rd .rd-content th{background:#f3f3f3}
html.rd.rd .rd-content pre{white-space:pre-wrap}
html.rd.rd .rd-content table{display:table}
html.rd.rd .rd-content th,html.rd.rd .rd-content td,html.rd.rd .rd-foot{border-color:#bbb}
}
`)
	return b.String()
}()
