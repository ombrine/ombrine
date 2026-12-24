package engine

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	htmltemplate "html/template"
	"net/url"
	"strings"

	"browser/internal/brand"
	"browser/internal/i18n"
)

//go:generate go run aboutombrine_gen.go

// about:ombrine: a small easter egg page for the fish the browser is
// named after (Argyrosomus regius, the meagre/ombrine).
//
// Like the other internal pages it is built from a fixed html/template,
// runs without scripts in an opaque origin, makes no network requests,
// and works in private windows. The swimming fish is a pure CSS
// animation over the logo's ink disc (stopped under
// prefers-reduced-motion). Because internal pages cannot serve subresource
// URLs (policy.go blocks about: subresources other than about:blank), the
// synthesized croak WAV is embedded as a data: URL on a plain
// <audio controls preload="none"> element with no autoplay.

//go:embed aboutombrine_croak.wav
var ombrineCroakWAV []byte

var (
	ombrineCroakDataURL = htmltemplate.URL("data:audio/wav;base64," + base64.StdEncoding.EncodeToString(ombrineCroakWAV))
	ombrineFishSVG      = htmltemplate.HTML(inlineOmbrineFish(brand.SVG("icon")))
)

func init() {
	channelPages["ombrine"] = (*Page).ombrinePage
	viewKeys["ombrine"] = map[string]bool{}
}

// inlineOmbrineFish prepares internal/brand/assets/icon.svg for the
// swimming animation: the static ink disc circle is stripped (drawn by
// the HTML .pond container) so only the sea-glass fish, copper tail and
// ink eye move inside the disc.
func inlineOmbrineFish(src []byte) string {
	s := strings.TrimSpace(string(src))
	if !strings.HasPrefix(s, "<svg ") {
		return ""
	}
	s = strings.Replace(s, ` xmlns="http://www.w3.org/2000/svg"`, "", 1)
	s = strings.Replace(s, "<svg ", `<svg class="fish-svg" aria-hidden="true" width="152" height="152" `, 1)
	s = strings.Replace(s, `<circle fill="#102B40" cx="50" cy="50" r="48"/>`, "", 1)
	return s
}

const ombrineASCIIFish = "" + // i18n:ignore (ASCII art)
	"  ~  ~  ~  ~  ~  ~  ~  ~  ~\n" +
	"        ><(((º>   °  o\n" +
	"  ~  ~  ~  ~  ~  ~  ~  ~  ~"

type ombrinePageData struct {
	internalData
	TextMode  bool
	FishSVG   htmltemplate.HTML
	ASCIIFish string
	CroakURL  htmltemplate.URL
}

func (p *Page) ombrinePage(q url.Values, ic *ipCtx) string {
	d := ombrinePageData{
		internalData: internalData{Title: i18n.T("aboutombrine.title", "Ombrine")},
		TextMode:     p.cfg.TextMode,
		FishSVG:      ombrineFishSVG,
		ASCIIFish:    ombrineASCIIFish,
		CroakURL:     ombrineCroakDataURL,
	}
	var buf bytes.Buffer
	if err := ombrineTemplates.ExecuteTemplate(&buf, "ombrine", d); err != nil {
		return errorPageHTML("about:ombrine", err)
	}
	return buf.String()
}

const ombrineCSS = `
main.egg-wrap{max-width:600px;margin:28px auto 48px;padding:0 20px}
.egg{background:#fff;border:1px solid #dadce0;border-radius:14px;padding:32px 28px;text-align:center;box-shadow:0 2px 10px rgba(16,43,64,.08)}
.pond{position:relative;width:192px;height:192px;border-radius:50%;background:#102B40;overflow:hidden;margin:0 auto 24px;box-shadow:0 6px 20px rgba(16,43,64,.22)}
.fish-swim{position:absolute;inset:0;display:flex;align-items:center;justify-content:center;animation:ombrine-swim 9s ease-in-out infinite}
.fish-swim svg.fish-svg{display:block;width:152px;height:152px}
@keyframes ombrine-swim{
0%{transform:translate(0px,0px) rotate(0deg)}
20%{transform:translate(16px,-12px) rotate(-5deg)}
45%{transform:translate(6px,-18px) rotate(4deg)}
70%{transform:translate(-16px,-4px) rotate(6deg)}
88%{transform:translate(-10px,12px) rotate(-4deg)}
100%{transform:translate(0px,0px) rotate(0deg)}
}
@media (prefers-reduced-motion: reduce){
.fish-swim{animation:none;transform:none}
}
.egg p.blurb{font-size:16px;line-height:1.6;margin:0 auto 24px;max-width:44ch;color:#202124}
.croak{margin:0 auto;padding-top:18px;border-top:1px solid #e8eaed;max-width:340px}
.croak-label{font-size:13px;font-weight:bold;letter-spacing:.04em;text-transform:uppercase;color:#248D91;margin:0 0 10px}
.croak audio{display:block;width:100%;max-width:320px;height:54px;margin:0 auto}
.ascii-fish{font-family:monospace;margin:0 auto 16px;display:inline-block;text-align:left}
.egg.text-mode{padding:16px 16px}
.egg.text-mode p.blurb{margin:0 auto}
.egg.text-mode .croak{display:none}
@media (prefers-color-scheme: dark){
:root .egg{background:#292a2d;border-color:#3c4043;box-shadow:0 2px 14px rgba(0,0,0,.4)}
:root .pond{box-shadow:0 0 0 1px rgba(133,230,208,.25),0 6px 20px rgba(0,0,0,.45)}
:root .egg p.blurb{color:#e8eaed}
:root .croak{border-top-color:#3c4043}
:root .croak-label{color:#85E6D0}
}
`

var ombrineTemplates = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Parse(`
{{define "ombrine"}}{{template "head" .}}</header>
<style>` + ombrineCSS + `</style>
<main class="egg-wrap">
<section class="egg{{if .TextMode}} text-mode{{end}}">
{{if .TextMode}}<pre class="ascii-fish" role="img" aria-label="{{T "aboutombrine.art_alt" "Ombrine fish swimming in an ink disc"}}">{{.ASCIIFish}}</pre>
{{else}}<div class="pond" role="img" aria-label="{{T "aboutombrine.art_alt" "Ombrine fish swimming in an ink disc"}}"><div class="fish-swim">{{.FishSVG}}</div></div>
{{end}}<p class="blurb">{{T "aboutombrine.card" "Ombrine (Argyrosomus regius). Up to 2 m long. Drums to find its friends. This browser is smaller, quieter, and sends no drumming to anyone."}}</p>
<div class="croak"><div class="croak-label" id="croak-label">{{T "aboutombrine.croak" "Croak"}}</div><audio id="croak" controls preload="none" aria-labelledby="croak-label" src="{{.CroakURL}}"></audio></div>
</section>
</main></body></html>{{end}}
`))
