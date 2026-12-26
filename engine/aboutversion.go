package engine

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"browser/internal/brand"
	"browser/internal/buildinfo"
	"browser/internal/i18n"
	"browser/netload"
	"browser/profile"
)

// about:version: what this build is (version, commit, toolchain, build
// tags, platform), the profile in use and the main features and their
// state. Ombrine has no updater (owner decision, 2026-12-24): the page
// links to the GitHub Releases page (brand.ReleasesURL) and, for a build
// older than buildinfo.StaleAfter, quietly says a newer version may be
// available. That note is computed from the build date alone: the page
// never fetches anything. Like the other internal pages it is a fixed
// html/template page without scripts.

func init() {
	channelPages["version"] = (*Page).versionPage
	viewKeys["version"] = map[string]bool{}
}

// versionNow is the clock of the old-build note (tests replace it).
var versionNow = time.Now

type versionRow struct{ K, V string }

// Label is the row's label in the UI language (K is the English key).
func (r versionRow) Label() string {
	switch r.K {
	case "Version":
		return i18n.T("aboutversion.version", "Version")
	case "Commit":
		return i18n.T("aboutversion.commit", "Commit")
	case "Built":
		return i18n.T("aboutversion.built", "Built")
	case "Build tags":
		return i18n.T("aboutversion.build_tags", "Build tags")
	case "OS/architecture":
		return i18n.T("aboutversion.os_arch", "OS/architecture")
	case "Go experiments":
		return i18n.T("aboutversion.go_experiments", "Go experiments")
	case "Variant":
		return i18n.T("aboutversion.variant", "Variant")
	case "Race detector":
		return i18n.T("aboutversion.race", "Race detector")
	case "User agent":
		return i18n.T("aboutversion.user_agent", "User agent")
	case "Executable":
		return i18n.T("aboutversion.executable", "Executable")
	case "Profile":
		return i18n.T("aboutversion.profile", "Profile")
	case "Content blocking":
		return i18n.T("aboutversion.content_blocking", "Content blocking")
	case "Third-party cookies":
		return i18n.T("aboutversion.cookies", "Third-party cookies")
	case "Hardware video":
		return i18n.T("aboutversion.hw_video", "Hardware video")
	case "Software video decode":
		return i18n.T("aboutversion.sw_video", "Software video decode")
	case "HSTS preload":
		return i18n.T("aboutversion.hsts", "HSTS preload")
	case "Certificate revocation list":
		return i18n.T("aboutversion.revlist", "Certificate revocation list")
	case "Processors":
		return i18n.T("aboutversion.processors", "Processors")
	}
	return r.K // names (Go, JavaScript, WebRTC, Global Privacy Control)
}

// Mono reports whether the row's value is a machine string (user agent,
// path, commit) shown in a monospace block that may break anywhere,
// rather than prose that wraps between words.
func (r versionRow) Mono() bool {
	switch r.K {
	case "User agent", "Executable", "Commit":
		return true
	}
	return false
}

type versionPageData struct {
	internalData
	Build       []versionRow
	Features    []versionRow
	ReleasesURL htmltemplate.URL
	// Stale is the build date of a build older than
	// buildinfo.StaleAfter, "" otherwise.
	Stale string
}

func fmtBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatInt(n>>10, 10) + " KB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}

func onOff(b bool) string {
	if b {
		return i18n.T("aboutversion.on", "on")
	}
	return i18n.T("aboutversion.off", "off")
}

func (p *Page) versionPage(q url.Values, ic *ipCtx) string {
	b := buildinfo.Build()
	if ic == nil || !ic.Action || q.Get("op") != "copy" {
		return p.versionPageFor(b)
	}
	// the Copy button: the build and feature rows go to the clipboard
	// through the browser's own path (sysClipWrite), never page script
	html, text := p.versionRender(b, true)
	toast := i18n.T("aboutversion.copied", "Copied the version information.")
	if ds := p.cur; ds == nil || ds.sysClipWrite(text) != nil {
		toast = i18n.T("aboutversion.copy_failed", "Could not copy: the clipboard is not available.")
	}
	return strings.Replace(html, "</main>", `</main><div id="toast" class="toast" role="status">`+htmltemplate.HTMLEscapeString(toast)+`</div>`, 1)
}

// versionText is the plain text the Copy button puts on the clipboard:
// one "label: value" line per row.
func versionText(d versionPageData) string {
	var sb strings.Builder
	sb.WriteString(brand.Name + "\n")
	for _, rows := range [][]versionRow{d.Build, d.Features} {
		for _, r := range rows {
			sb.WriteString(r.Label() + ": " + r.V + "\n")
		}
	}
	return sb.String()
}

// versionPageFor renders about:version for build b.
func (p *Page) versionPageFor(b buildinfo.Info) string {
	html, _ := p.versionRender(b, false)
	return html
}

// versionRender renders about:version for build b and, with text, the
// rows as plain text for the Copy button.
func (p *Page) versionRender(b buildinfo.Info, text bool) (string, string) {
	d := versionPageData{internalData: internalData{Title: i18n.T("aboutversion.title", "About {brand}", "brand", brand.Name)}, ReleasesURL: safeLink(brand.ReleasesURL)}
	commit := b.Commit
	if commit == "" {
		commit = i18n.T("aboutversion.unknown", "unknown")
	} else if b.Modified {
		commit = i18n.T("aboutversion.modified", "{commit} (modified)", "commit", commit)
	}
	tags := strings.Join(b.Tags, " ")
	if tags == "" {
		tags = i18n.T("aboutversion.none", "none")
	}
	built := b.BuildDate
	if built == "" {
		built = i18n.T("aboutversion.unknown", "unknown")
	}
	version := b.DisplayVersion()
	if version == "development build" {
		version = i18n.T("aboutversion.dev_build", "development build")
	}
	d.Build = []versionRow{
		{"Version", version},
		{"Commit", commit},
		{"Built", built},
		{"Go", b.GoVersion},
		{"Build tags", tags},
		{"OS/architecture", b.GOOS + "/" + b.GOARCH},
	}
	if b.GOAMD64 != "" && b.GOAMD64 != "v1" {
		d.Build[len(d.Build)-1].V += " (GOAMD64=" + b.GOAMD64 + ")"
	}
	if len(b.Experiments) > 0 {
		d.Build = append(d.Build, versionRow{"Go experiments", strings.Join(b.Experiments, " ")})
	}
	if b.Variant != "" {
		d.Build = append(d.Build, versionRow{"Variant", b.Variant})
	}
	if b.Race {
		d.Build = append(d.Build, versionRow{"Race detector", onOff(true)})
	}
	ua := defaultIdentityUA(p.identityPrefs())
	if p.cfg.UserAgent != "" {
		ua = p.cfg.UserAgent
	} else if l := p.cfg.Loader; l != nil && l.UserAgent != "" {
		ua = l.UserAgent
	}
	d.Build = append(d.Build, versionRow{"User agent", ua})
	if exe, err := os.Executable(); err == nil {
		d.Build = append(d.Build, versionRow{"Executable", exe})
	}
	if prof := p.cfg.Profile; prof == nil {
		d.Build = append(d.Build, versionRow{"Profile", i18n.T("aboutversion.none", "none")})
	} else if prof.InMemory() {
		d.Build = append(d.Build, versionRow{"Profile", i18n.T("aboutversion.in_memory", "in memory (private or temporary: nothing is saved)")})
	} else {
		d.Build = append(d.Build, versionRow{"Profile", prof.Dir()})
	}
	d.Features = p.versionFeatures(b)
	if t, ok := b.Time(); ok && b.Stale(versionNow()) {
		d.Stale = t.UTC().Format("2006-01-02")
	}
	var buf bytes.Buffer
	if err := versionTemplates.ExecuteTemplate(&buf, "version", d); err != nil {
		return errorPageHTML("about:version", err), ""
	}
	if !text {
		return buf.String(), ""
	}
	return buf.String(), versionText(d)
}

// versionFeatures lists the main features and whether they are on.
func (p *Page) versionFeatures(b buildinfo.Info) []versionRow {
	var f []versionRow
	if prof := p.cfg.Profile; prof != nil {
		pr := prof.Prefs().Get()
		js := i18n.T("aboutversion.js_blocked", "blocked by default (allowed per site)")
		switch pr.JSTier() {
		case profile.JSFirstParty:
			js = i18n.T("aboutversion.js_first_party", "first-party only by default (scripts from other sites blocked)")
		case profile.JSAllowed:
			js = i18n.T("aboutversion.js_allowed", "allowed by default")
		}
		f = append(f, versionRow{"JavaScript", js})
		cb := onOff(pr.ContentBlocking)
		if pr.ContentBlocking && len(pr.BlockLists) > 0 {
			cb = i18n.T("aboutversion.cb_lists", "{state} ({n, plural, one {# list} other {# lists}})", "state", cb, "n", len(pr.BlockLists))
		}
		f = append(f, versionRow{"Content blocking", cb})
		f = append(f, versionRow{"Third-party cookies", strings.ToLower(cookiesLabel(pr.ThirdPartyCookies))}) // welcomepage.go
		f = append(f, versionRow{"Global Privacy Control", onOff(pr.GPC)})
	} else {
		f = append(f, versionRow{"JavaScript", onOff(p.cfg.ScriptingEnabled)})
	}
	f = append(f, versionRow{"WebRTC", onOff(p.rtcPrefs().Enabled)})
	hw := i18n.T("aboutversion.hw_os", "operating system codecs")
	if b.GOOS == "linux" {
		hw = i18n.T("aboutversion.hw_vaapi", "VA-API (system libva)")
		if b.HasTag("novaapi") {
			hw = i18n.T("aboutversion.hw_none", "not in this build (novaapi): no H.264")
		}
	}
	f = append(f, versionRow{"Hardware video", hw})
	simd := i18n.T("aboutversion.plain_go", "plain Go")
	if b.HasExperiment("simd") {
		// GOEXPERIMENT=simd build: AVX2 paths in the VP9 decoder and
		// the YUV->RGBA conversion, used when the CPU has AVX2.
		simd = i18n.T("aboutversion.simd", "AVX2 vector paths (experimental GOEXPERIMENT=simd build)")
	}
	f = append(f, versionRow{"Software video decode", simd})
	f = append(f, versionRow{"HSTS preload", i18n.T("aboutversion.hsts_hosts", "{n} built-in hosts", "n", netload.HSTSPreloadBuiltinLen())})
	rev := netload.RevocationListInfo()
	revVal := i18n.T("aboutversion.none", "none")
	if rev.BuildDate != "" {
		revVal = i18n.T("aboutversion.revlist_info", "{date} ({n} entries)", "date", rev.BuildDate, "n", int(rev.TotalEntries))
	}
	f = append(f, versionRow{"Certificate revocation list", revVal})
	f = append(f, versionRow{"Processors", i18n.Format(runtime.NumCPU())})
	return f
}

const versionCSS = `
dl.kv{display:grid;grid-template-columns:minmax(0,11em) minmax(0,1fr);gap:6px 18px;margin:12px 0}
dl.kv dt{margin:0;color:#5f6368;font-weight:normal}
dl.kv dd{margin:0;min-width:0;overflow-wrap:break-word}
dl.kv dd.mono{font-size:13px;background:#f1f3f4;border-radius:4px;padding:2px 6px;overflow-wrap:anywhere;user-select:all}
h2.sec{font-size:16px;margin:22px 0 4px}
.mono{font-family:monospace}
form.copy{margin:4px 0 8px}
form.copy button{font:inherit;font-size:13px;padding:5px 14px;border:1px solid #dadce0;border-radius:4px;background:#fff;color:#1a73e8;cursor:pointer}
form.copy button:hover{background:#f1f5fd}
form.copy .hint{font-size:13px;color:#5f6368}
@media (prefers-color-scheme: dark){
:root dl.kv dt{color:#9aa0a6}
:root dl.kv dd.mono{background:#35363a}
:root form.copy button{background:#292a2d;border-color:#5f6368;color:#8ab4f8}
:root form.copy button:hover{background:#35363a}
:root form.copy .hint{color:#9aa0a6}
}
`

var versionTemplates = htmltemplate.Must(htmltemplate.Must(internalTemplates.Clone()).Parse(`
{{define "version"}}{{template "head" .}}</header>
<style>` + versionCSS + brandCSS + `</style>
<main>
<div class="brand">` + string(logoLockup) + `</div>
{{if .Msg}}<div class="msg">{{.Msg}}</div>{{end}}
<dl class="kv">{{range .Build}}<dt>{{.Label}}</dt><dd{{if .Mono}} class="mono"{{end}}>{{.V}}</dd>{{end}}</dl>
<form action="about:version" method="post" class="copy"><input type="hidden" name="op" value="copy"><button type="submit" id="copy">{{T "common.copy" "Copy"}}</button> <span class="hint">{{T "aboutversion.copy_hint" "Copies the version, build and feature details as text."}}</span></form>
<h2 class="sec">{{T "aboutversion.features" "Features"}}</h2>
<dl class="kv">{{range .Features}}<dt>{{.Label}}</dt><dd>{{.V}}</dd>{{end}}</dl>
<h2 class="sec" id="new-versions">{{T "aboutversion.new_versions" "New versions"}}</h2>
<p>{{T "aboutversion.no_updates" "{brand} does not update itself or check for updates." "brand" "` + brand.Name + `"}} <a id="releases" href="{{.ReleasesURL}}">{{T "aboutversion.releases" "Get new versions from GitHub Releases"}}</a></p>
{{if .Stale}}<p class="note" id="stale">{{T "aboutversion.stale" "This build is from {date}; a newer version may be available." "date" .Stale}}</p>{{end}}
<h2 class="sec" id="credits">{{T "aboutversion.credits" "Credits"}}</h2>
<p>{{T "aboutversion.license" "{brand} is open source software under the Apache License 2.0." "brand" "` + brand.Name + `"}} <a href="about:credits">{{T "aboutversion.credits_link" "Open source credits"}}</a></p>
</main></body></html>{{end}}
`))
