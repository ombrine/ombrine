package engine

import (
	_ "embed"
	htmltemplate "html/template"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"browser/internal/brand"
	"browser/internal/i18n"
)

// about:credits: the third-party notices (licences and copyright lines of
// the code and data compiled into the browser). The canonical file is
// THIRD_PARTY_NOTICES.md at the repository root, where release archives
// and readers expect it; go:embed cannot reach the parent directory, so
// `go generate ./engine` copies it to credits_notices.md here and
// TestCreditsNoticesInSync fails when the two differ. The page renders the
// small Markdown subset the file uses (headings, paragraphs, "- " lists,
// fenced blocks, `code`, bare http(s) links) into a fixed page without
// scripts, like the other internal pages; it has no actions.

//go:generate go run credits_gen.go

//go:embed credits_notices.md
var creditsNotices string

func init() {
	channelPages["credits"] = (*Page).creditsPage
	viewKeys["credits"] = map[string]bool{}
}

type creditsPageData struct {
	internalData
	Name string
	TOC  []creditsHeading
	Body htmltemplate.HTML
}

type creditsHeading struct{ ID, Text string }

var creditsOnce struct {
	sync.Once
	toc  []creditsHeading
	body htmltemplate.HTML
}

func (p *Page) creditsPage(q url.Values, ic *ipCtx) string {
	creditsOnce.Do(func() {
		creditsOnce.toc, creditsOnce.body = renderCreditsMarkdown(creditsNotices)
	})
	d := creditsPageData{internalData: internalData{Title: i18n.T("credits.title", "Open source credits")}, Name: brand.Name,
		TOC: creditsOnce.toc, Body: creditsOnce.body}
	var b strings.Builder
	if err := creditsTemplate.ExecuteTemplate(&b, "credits", d); err != nil {
		return errorPageHTML("about:credits", err)
	}
	return b.String()
}

// maxCreditsBytes bounds what renderCreditsMarkdown reads (the embedded
// file is ours, but the renderer must stay linear and bounded anyway).
const maxCreditsBytes = 4 << 20

// renderCreditsMarkdown turns the notices file into HTML: every text run
// is escaped, links are http(s) only (safeLink). The first "# " heading
// is the page title and is dropped; "## " headings get ids and make up
// the table of contents.
func renderCreditsMarkdown(src string) ([]creditsHeading, htmltemplate.HTML) {
	if len(src) > maxCreditsBytes {
		src = src[:maxCreditsBytes]
	}
	src = strings.ReplaceAll(src, "\r\n", "\n")
	lines := strings.Split(src, "\n")
	var out strings.Builder
	var toc []creditsHeading
	var para []string
	inList, seenTitle := false, false
	ids := map[string]int{}
	flushPara := func() {
		if len(para) > 0 {
			out.WriteString("<p>")
			out.WriteString(creditsInline(strings.Join(para, " ")))
			out.WriteString("</p>\n")
			para = para[:0]
		}
	}
	closeList := func() {
		if inList {
			out.WriteString("</li></ul>\n")
			inList = false
		}
	}
	for i := 0; i < len(lines); i++ {
		line := lines[i]
		trim := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trim, "```"):
			flushPara()
			closeList()
			out.WriteString("<pre>")
			for i++; i < len(lines) && !strings.HasPrefix(strings.TrimSpace(lines[i]), "```"); i++ {
				out.WriteString(htmltemplate.HTMLEscapeString(lines[i]))
				out.WriteByte('\n')
			}
			out.WriteString("</pre>\n")
		case trim == "":
			flushPara()
			closeList()
		case strings.HasPrefix(line, "#"):
			flushPara()
			closeList()
			level := 0
			for level < len(line) && line[level] == '#' {
				level++
			}
			text := strings.TrimSpace(line[level:])
			if level == 1 && !seenTitle {
				seenTitle = true
				continue
			}
			if level < 2 {
				level = 2
			}
			if level > 4 {
				level = 4
			}
			tag := "h" + strconv.Itoa(level)
			id := creditsID(text, ids)
			if level == 2 {
				toc = append(toc, creditsHeading{ID: id, Text: text})
			}
			out.WriteString("<" + tag + ` id="` + id + `">` + creditsInline(text) + "</" + tag + ">\n")
		case strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* "):
			flushPara()
			if inList {
				out.WriteString("</li>\n<li>")
			} else {
				out.WriteString("<ul>\n<li>")
				inList = true
			}
			out.WriteString(creditsInline(strings.TrimSpace(line[2:])))
		case inList && (strings.HasPrefix(line, "  ") || strings.HasPrefix(line, "\t")):
			// continuation of a list item
			out.WriteString(" " + creditsInline(trim))
		default:
			closeList()
			para = append(para, trim)
		}
	}
	flushPara()
	closeList()
	return toc, htmltemplate.HTML(out.String())
}

// creditsID returns a unique fragment id for a heading.
func creditsID(text string, seen map[string]int) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(text) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
		if b.Len() >= 48 {
			break
		}
	}
	id := strings.TrimRight(b.String(), "-")
	if id == "" {
		id = "s"
	}
	seen[id]++
	if n := seen[id]; n > 1 {
		id += "-" + strconv.Itoa(n)
	}
	return id
}

// creditsInline escapes s, renders `code` spans and links bare http(s)
// URLs (also in <angle brackets>).
func creditsInline(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		// next special: a backquote or a URL start
		i := strings.IndexByte(s, '`')
		j := indexURL(s)
		if i < 0 && j < 0 {
			b.WriteString(htmltemplate.HTMLEscapeString(s))
			break
		}
		if i >= 0 && (j < 0 || i < j) {
			k := strings.IndexByte(s[i+1:], '`')
			if k < 0 {
				b.WriteString(htmltemplate.HTMLEscapeString(s))
				break
			}
			b.WriteString(htmltemplate.HTMLEscapeString(s[:i]))
			b.WriteString("<code>" + htmltemplate.HTMLEscapeString(s[i+1:i+1+k]) + "</code>")
			s = s[i+2+k:]
			continue
		}
		end := j
		for end < len(s) && s[end] > ' ' && s[end] != '<' && s[end] != '>' && s[end] != '"' {
			end++
		}
		u := strings.TrimRight(s[j:end], ".,;:)")
		end = j + len(u)
		b.WriteString(htmltemplate.HTMLEscapeString(s[:j]))
		if link := safeLink(u); link != "" && !strings.HasSuffix(u, "//") {
			b.WriteString(`<a href="` + htmltemplate.HTMLEscapeString(string(link)) + `">` + htmltemplate.HTMLEscapeString(u) + "</a>")
		} else {
			b.WriteString(htmltemplate.HTMLEscapeString(u))
		}
		s = s[end:]
	}
	return b.String()
}

// indexURL returns the index of the first "https://" or "http://" in s,
// or -1.
func indexURL(s string) int {
	i := strings.Index(s, "https://")
	if j := strings.Index(s, "http://"); j >= 0 && (i < 0 || j < i) {
		i = j
	}
	return i
}

const creditsCSS = `
main{max-width:900px}
.intro{margin:14px 0}
nav.toc{border:1px solid #ddd;border-radius:8px;padding:8px 16px;margin:12px 0}
nav.toc h2{font-size:15px;margin:6px 0}
nav.toc ul{margin:4px 0;padding-left:20px;columns:2 260px}
nav.toc li{margin:2px 0}
nav.toc a,.intro a{color:#1a73e8}
.credits h2{font-size:18px;margin:28px 0 6px;padding-top:10px;border-top:1px solid #ddd}
.credits h3{font-size:15px;margin:18px 0 4px}
.credits h4{font-size:14px;margin:14px 0 4px}
.credits pre{font-size:12px;background:#f6f8fa;border:1px solid #e1e4e8;border-radius:6px;padding:10px 12px;white-space:pre-wrap;overflow-wrap:anywhere}
.credits code{font-size:13px}
.credits a{color:#1a73e8}
.credits li{margin:3px 0}
@media (prefers-color-scheme: dark){
:root nav.toc,:root .credits h2{border-color:#3c4043}
:root nav.toc a,:root .intro a{color:#8ab4f8}
:root .credits pre{background:#292a2d;border-color:#3c4043;color:#e8eaed}
:root .credits a{color:#8ab4f8}
}
`

var creditsTemplate = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Parse(`
{{define "credits"}}{{template "head" .}}</header>
<style>` + creditsCSS + `</style>
<main>
<p class="intro">{{T "credits.intro" "Licenses and notices of the open source code and data included in {brand}." "brand" .Name}} <a href="about:version">{{T "credits.about_build" "About this build"}}</a></p>
{{if .TOC}}<nav class="toc" aria-label="{{T "credits.contents" "Contents"}}"><h2>{{T "credits.contents" "Contents"}}</h2><ul>{{range .TOC}}<li><a href="#{{.ID}}">{{.Text}}</a></li>{{end}}</ul></nav>{{end}}
<div class="credits">{{.Body}}</div>
</main></body></html>{{end}}
`))
