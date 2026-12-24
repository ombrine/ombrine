package engine

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Strict MIME type checks for style sheets and classic scripts
// (mimecheck.go; docs/security-status.md top 4, FETCH-03).

func TestStrictStyleSheetMIME(t *testing.T) {
	const red = "rgb(255, 0, 0)"
	cases := []struct {
		name    string
		quirks  bool
		site    string // "A" (same origin) or "B"
		ct      string
		nosniff bool
		applied bool
	}{
		{"cross-origin text/html standards", false, "B", "text/html", false, false},
		{"cross-origin text/html quirks", true, "B", "text/html", false, false},
		{"cross-origin text/plain quirks", true, "B", "text/plain", false, false},
		{"same-origin text/plain standards", false, "A", "text/plain", false, false},
		{"same-origin text/plain quirks", true, "A", "text/plain", false, true},
		{"same-origin text/plain quirks nosniff", true, "A", "text/plain", true, false},
		{"same-origin text/html quirks nosniff", true, "A", "text/html", true, false},
		{"cross-origin text/css", false, "B", "text/css", false, true},
		{"cross-origin text/css nosniff", false, "B", "text/css", true, true},
		{"text/css with charset", false, "B", "Text/CSS; charset=utf-8", false, true},
		{"application/x-unknown-content-type", false, "B", "application/x-unknown-content-type", false, true},
		{"image/png cross-origin", false, "B", "image/png", false, false},
		{"invalid type", false, "B", "garbage", false, false},
	}
	routes := map[string]reRoute{}
	for i, c := range cases {
		name := fmt.Sprintf("c%d", i)
		hdr := map[string]string{}
		if c.nosniff {
			hdr["X-Content-Type-Options"] = "nosniff"
		}
		routes[c.site+"/"+name+".css"] = reRoute{ct: c.ct, hdr: hdr, body: `#p { color: rgb(255, 0, 0) }`}
		doctype := "<!DOCTYPE html>"
		if c.quirks {
			doctype = ""
		}
		href := "/" + name + ".css"
		if c.site == "B" {
			href = "{B}" + href
		}
		routes["A/"+name] = reRoute{body: doctype + `<head><link rel=stylesheet href="` + href + `" onload="window.ev='load'" onerror="window.ev='error'"></head>
<body><p id=p>x</p><script>
window.addEventListener('load', function(){
  console.log('MIME_CSS:' + document.compatMode + ':' + window.ev + ':' + getComputedStyle(document.getElementById('p')).color);
});
</script>`}
	}
	s := newReSites(t, routes)
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tp := newWebPage(t)
			tp.load(s.A.URL + fmt.Sprintf("/c%d", i))
			reNeed(t, tp, "MIME_CSS:")
			got := reLogs(tp, "MIME_CSS:")
			mode := "CSS1Compat"
			if c.quirks {
				mode = "BackCompat"
			}
			if !strings.HasPrefix(got, mode+":") {
				t.Fatalf("fixture: wrong mode: %s", got)
			}
			applied := strings.HasSuffix(got, ":"+red)
			if applied != c.applied {
				t.Errorf("applied=%v, want %v (%s)", applied, c.applied, got)
			}
			wantEv := ":load:"
			if !c.applied {
				wantEv = ":error:"
			}
			if !strings.Contains(got, wantEv) {
				t.Errorf("event: want %s in %s", wantEv, got)
			}
			refused := len(tp.logs.get("error Refused to apply style")) > 0
			if refused == c.applied {
				t.Errorf("console refusal=%v, applied=%v: %v", refused, c.applied, tp.logs.get("error "))
			}
		})
	}
}

// @import responses get the same check, also in nested imports.
func TestStrictStyleSheetMIMEImport(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"A/ok.css":      {ct: "text/css", body: `@import url("{B}/nested.html"); #a { color: rgb(0, 128, 0) }`},
		"B/nested.html": {ct: "text/html", body: `#n { color: rgb(255, 0, 0) }`},
		"B/x.html":      {ct: "text/html", body: `#x { color: rgb(255, 0, 0) }`},
		"A/plain.css":   {ct: "text/plain", body: `#y { color: rgb(255, 0, 0) }`},
		"A/": {body: `<!DOCTYPE html><head><style>@import url("{B}/x.html"); @import url("/plain.css"); @import url("/ok.css");</style></head>
<body><p id=a>a</p><p id=n>n</p><p id=x>x</p><p id=y>y</p><script>
var c = function(id){ return getComputedStyle(document.getElementById(id)).color }, tries = 0;
function check(){
  // wait for the control import (style @imports load after the load event)
  if (c('a') != 'rgb(0, 128, 0)' && ++tries < 100) { setTimeout(check, 20); return }
  setTimeout(function(){ console.log('MIME_IMP:a=' + c('a') + ' n=' + c('n') + ' x=' + c('x') + ' y=' + c('y')) }, 200);
}
window.addEventListener('load', check);
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "MIME_IMP:")
	got := reLogs(tp, "MIME_IMP:")
	if !strings.Contains(got, "a=rgb(0, 128, 0)") {
		t.Fatalf("control: text/css @import not applied: %s", got)
	}
	if strings.Contains(got, "rgb(255, 0, 0)") {
		t.Errorf("non-CSS @import applied: %s", got)
	}
}

func TestStrictClassicScriptMIME(t *testing.T) {
	cases := []struct {
		name    string
		site    string
		ct      string
		nosniff bool
		runs    bool
	}{
		{"text/javascript", "B", "text/javascript", false, true},
		{"application/javascript charset", "B", "application/javascript; charset=utf-8", false, true},
		{"text/javascript nosniff", "B", "text/javascript", true, true},
		{"text/plain no nosniff", "B", "text/plain", false, true},
		{"text/html no nosniff same-origin", "A", "text/html", false, true},
		{"empty type", "B", "", false, true},
		{"text/plain nosniff", "B", "text/plain", true, false},
		{"text/plain nosniff same-origin", "A", "text/plain", true, false},
		{"application/json nosniff", "B", "application/json", true, false},
		{"image/png", "B", "image/png", false, false},
		{"image/svg+xml same-origin", "A", "image/svg+xml", false, false},
		{"video/mp4", "B", "video/mp4", false, false},
		{"audio/mpeg", "B", "audio/mpeg", false, false},
		{"text/csv", "B", "Text/CSV; charset=utf-8", false, false},
	}
	routes := map[string]reRoute{}
	var tags strings.Builder
	for i, c := range cases {
		name := fmt.Sprintf("s%d", i)
		hdr := map[string]string{}
		if c.nosniff {
			hdr["X-Content-Type-Options"] = "nosniff"
		}
		rt := reRoute{hdr: hdr, body: `console.log('MIME_JS:` + name + `:ran')`}
		if c.ct == "" {
			body := rt.body
			rt.fn = func(w http.ResponseWriter, _ *http.Request) {
				w.Header()["Content-Type"] = nil // no Content-Type, no sniffing
				fmt.Fprint(w, body)
			}
		} else {
			rt.ct = c.ct
		}
		routes[c.site+"/"+name+".js"] = rt
		src := "/" + name + ".js"
		if c.site == "B" {
			src = "{B}" + src
		}
		fmt.Fprintf(&tags, "<script src=\"%s\" onload=\"console.log('MIME_JS:%s:load')\" onerror=\"console.log('MIME_JS:%s:error')\"></script>\n", src, name, name)
	}
	routes["A/"] = reRoute{body: "<!DOCTYPE html><head>" + tags.String() + "</head><body><script>window.addEventListener('load', function(){ console.log('MIME_JS_DONE') })</script>"}
	s := newReSites(t, routes)
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "MIME_JS_DONE")
	for i, c := range cases {
		name := fmt.Sprintf("s%d", i)
		ran := tp.logs.has("log MIME_JS:" + name + ":ran")
		loaded := tp.logs.has("log MIME_JS:" + name + ":load")
		errored := tp.logs.has("log MIME_JS:" + name + ":error")
		if ran != c.runs || loaded != c.runs || errored == c.runs {
			t.Errorf("%s: ran=%v load=%v error=%v, want runs=%v", c.name, ran, loaded, errored, c.runs)
		}
	}
	if n := len(tp.logs.get("error Refused to execute script")); n != 8 {
		t.Errorf("console refusals: %d, want 8: %v", n, tp.logs.get("error "))
	}
}

// A script inserted by script (not parser-inserted, async path) is
// checked too.
func TestStrictClassicScriptMIMEDynamic(t *testing.T) {
	s := newReSites(t, map[string]reRoute{
		"B/evil.png": {ct: "image/png", body: `console.log('MIME_DYN:ran')`},
		"B/good.js":  {ct: "text/javascript", body: `console.log('MIME_DYN:control')`},
		"A/": {body: `<!DOCTYPE html><body><script>
var a = document.createElement('script'); a.src = '{B}/evil.png';
a.onerror = function(){ console.log('MIME_DYN:error') }; document.head.appendChild(a);
var b = document.createElement('script'); b.src = '{B}/good.js'; document.head.appendChild(b);
</script>`},
	})
	tp := newWebPage(t)
	tp.load(s.A.URL + "/")
	reNeed(t, tp, "MIME_DYN:control")
	reNeed(t, tp, "MIME_DYN:error")
	reNoLog(t, tp, "MIME_DYN:ran", "image/png script executed")
}
