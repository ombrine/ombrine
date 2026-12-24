package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/netload"
	"browser/pagesave"
)

// a 1x1 PNG
var savePNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01\x00\x00\x00\x01\x08\x06\x00\x00\x00\x1f\x15\xc4\x89\x00\x00\x00\rIDATx\x9cc\xf8\xcf\xc0\xf0\x1f\x00\x05\x00\x01\xff\x89\x99=\x1d\x00\x00\x00\x00IEND\xaeB`\x82")

const saveIndex = `<!DOCTYPE html><html lang="en"><head><meta charset="windows-1252"><title>Save test</title>
<base href="/">
<meta http-equiv="refresh" content="5; url=https://evil.example/">
<link rel="stylesheet" href="main.css">
<link rel="preload" href="x.js" as="script">
<link rel="icon" href="icon.png">
<style>.bg{background:url(bg.png)}</style>
<style id="empty"></style>
<script>evil()</script>
</head><body onload="evil()">
<h1 id="top">Heading</h1>
<p><a href="#top">top</a> <a href="other.html">other</a> <a href="javascript:evil()">js</a></p>
<form action="post"><input id="t" value="default"><input id="c" type="checkbox"><input id="pw" type="password" value="hunter2">
<textarea id="ta">orig</textarea><select id="sel"><option>a</option><option id="ob">b</option></select></form>
<img id="im" src="small.png" srcset="small.png 1x, big.png 2x" onerror="evil()">
<div id="host"></div>
<iframe src="frame.html"></iframe>
<div style="background-image:url('bg.png')">x</div>
</body></html>`

var saveHits atomic.Int32

func saveServer(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		saveHits.Add(1)
		switch r.URL.Path {
		case "/index.html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(saveIndex))
		case "/frame.html":
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!DOCTYPE html><p>frame text</p><img src="small.png">`))
		case "/main.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(`@import "imp.css"; body{background:url(bg.png)} @font-face{font-family:F;src:url(f.woff2)}`))
		case "/imp.css":
			w.Header().Set("Content-Type", "text/css")
			w.Write([]byte(`p{background:url("imp.png")}`))
		case "/small.png", "/big.png", "/bg.png", "/imp.png", "/icon.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(savePNG)
		case "/f.woff2":
			w.Header().Set("Content-Type", "font/woff2")
			w.Write([]byte("wOF2fake"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func prepareSavePage(t *testing.T) (*testPage, string) {
	srv := saveServer(t)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/index.html")
	tp.do(func(d *Doc) {
		doc := d.ds.doc
		doc.GetElementByID("t").SetValue("typed & \"quoted\"")
		doc.GetElementByID("c").SetChecked(true)
		doc.GetElementByID("pw").SetValue("secret")
		doc.GetElementByID("ta").SetValue("edited <text>")
		doc.GetElementByID("ob").SetSelected(true)
		host := doc.GetElementByID("host")
		sr, err := host.AttachShadow(dom.ShadowRootInit{Mode: dom.ShadowOpen})
		if err != nil {
			t.Fatal(err)
		}
		b := doc.CreateElement("b")
		b.AppendChild(doc.CreateTextNode("in shadow"))
		sr.AppendChild(b)
		d.ds.res.SetAdoptedSheets(sr, []*css.Stylesheet{css.ParseStylesheet("b{color:purple}", srv.URL+"/", css.OriginAuthor)})
		d.ds.res.SetExtraSheets([]*css.Stylesheet{css.ParseStylesheet("h1{color:blue}", srv.URL+"/", css.OriginAuthor)})
		// CSS-in-JS: rules inserted into an empty <style>
		for _, o := range d.ds.res.SheetOwners() {
			if id, _ := o.Node.GetAttribute("id"); id == "empty" {
				o.Sheet.Rules = append(o.Sheet.Rules, css.ParseStylesheet("h2{color:green}", "", css.OriginAuthor).Rules...)
			}
		}
	})
	return tp, srv.URL
}

func TestSavePageMHTML(t *testing.T) {
	tp, base := prepareSavePage(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sp, err := tp.SavePage(ctx, SaveOptions{Format: SaveMHTML})
	if err != nil {
		t.Fatal(err)
	}
	a, err := pagesave.ParseMHTML(sp.Data, pagesave.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	main := a.Main()
	if main == nil || main.Location != base+"/index.html" || a.Subject != "Save test" {
		t.Fatalf("main part %+v subject %q", main, a.Subject)
	}
	html := string(main.Data)
	for _, want := range []string{
		`<meta charset="utf-8">`,
		`value="typed &amp; &quot;quoted&quot;"`,
		`type="checkbox" checked=""`,
		`edited &lt;text&gt;</textarea>`,
		`<option id="ob" selected="">b</option>`,
		`<template shadowrootmode="open"><b>in shadow</b><link rel="stylesheet" data-adopted="" href="cid:sheet-1@ombrine"></template>`,
		`<link rel="stylesheet" data-adopted="" href="cid:sheet-2@ombrine"></body>`,
		`h2 { color: green; }`,
		`href="#top"`,
		`href="` + base + `/other.html"`,
		`src="` + base + `/small.png"`,
		`action="` + base + `/post"`,
		`background-image:url(&quot;` + base + `/bg.png&quot;)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in\n%s", want, html)
		}
	}
	for _, bad := range []string{"<script", "evil()", "onload", "onerror", "srcset", "secret", "hunter2", "refresh",
		"<base", "preload", "windows-1252", "javascript:"} {
		if strings.Contains(html, bad) {
			t.Errorf("saved page contains %q", bad)
		}
	}
	for _, res := range []string{"/main.css", "/imp.css", "/small.png", "/bg.png", "/imp.png", "/icon.png"} {
		if a.Lookup(base+res) == nil {
			t.Errorf("no part for %s", res)
		}
	}
	if a.Lookup(base+"/big.png") != nil {
		t.Error("srcset candidate not shown was saved")
	}
	if p := a.Lookup("cid:sheet-1@ombrine"); p == nil || !strings.Contains(string(p.Data), "purple") {
		t.Errorf("shadow adopted sheet part = %v", p)
	}
	if p := a.Lookup("cid:sheet-2@ombrine"); p == nil || !strings.Contains(string(p.Data), "h1 { color: blue; }") {
		t.Errorf("document adopted sheet part = %v", p)
	}
	if a.Lookup(base+"/f.woff2") != nil {
		t.Error("a web font the page never loaded was saved")
	}
	if p := a.Lookup(base + "/frame.html"); p == nil || !strings.Contains(string(p.Data), "frame text") {
		t.Errorf("frame part = %v", p)
	}
	if sp.Skipped != 0 {
		t.Errorf("skipped %d resources", sp.Skipped)
	}
}

func TestSavePageComplete(t *testing.T) {
	tp, base := prepareSavePage(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sp, err := tp.SavePage(ctx, SaveOptions{Format: SaveComplete, Folder: "Save test_files"})
	if err != nil {
		t.Fatal(err)
	}
	html := string(sp.Data)
	if !strings.HasPrefix(html, "<!-- saved from url=(") {
		t.Errorf("no saved-from comment: %.80q", html)
	}
	files := map[string]string{}
	for _, f := range sp.Files {
		if strings.ContainsAny(f.Name, `/\`) || strings.HasPrefix(f.Name, ".") {
			t.Errorf("unsafe file name %q", f.Name)
		}
		files[f.Name] = string(f.Data)
	}
	for _, want := range []string{`href="Save%20test_files/main.css"`, `src="Save%20test_files/small.png"`, `src="Save%20test_files/frame-1.html"`,
		`href="` + base + `/other.html"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in\n%s", want, html)
		}
	}
	if css := files["main.css"]; !strings.Contains(css, `@import "imp.css"`) || !strings.Contains(css, `url("bg.png")`) || !strings.Contains(css, `url("`+base+`/f.woff2")`) {
		t.Errorf("main.css = %q", css)
	}
	if css := files["imp.css"]; !strings.Contains(css, `url("imp.png")`) {
		t.Errorf("imp.css = %q", css)
	}
	if fr := files["frame-1.html"]; !strings.Contains(fr, `src="small.png"`) {
		t.Errorf("frame = %q", fr)
	}
	if !strings.Contains(files["adopted-1.css"], "purple") || !strings.Contains(html, `href="Save%20test_files/adopted-2.css"`) {
		t.Errorf("adopted sheets: %q", files["adopted-1.css"])
	}
	if files["small.png"] != string(savePNG) {
		t.Error("small.png bytes")
	}
}

func TestSavePageTextAndHTMLOnly(t *testing.T) {
	tp, _ := prepareSavePage(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sp, err := tp.SavePage(ctx, SaveOptions{Format: SaveText})
	if err != nil {
		t.Fatal(err)
	}
	if s := string(sp.Data); !strings.Contains(s, "Heading") || strings.Contains(s, "<h1") {
		t.Errorf("text = %q", s)
	}
	sp, err = tp.SavePage(ctx, SaveOptions{Format: SaveHTMLOnly})
	if err != nil {
		t.Fatal(err)
	}
	if string(sp.Data) != saveIndex {
		t.Errorf("html only is not the original source: %.100q", sp.Data)
	}
}

func TestOpenSavedMHTML(t *testing.T) {
	tp, base := prepareSavePage(t)
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sp, err := tp.SavePage(ctx, SaveOptions{Format: SaveMHTML})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "saved.mhtml")
	if err := os.WriteFile(path, sp.Data, 0o644); err != nil {
		t.Fatal(err)
	}
	// reopen: everything must come from the archive, nothing from the
	// (still running) server
	_ = base
	before := saveHits.Load()
	tp2 := newTestPage(t, true)
	fu := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	tp2.load(fu)
	tp2.do(func(d *Doc) {
		ds := d.ds
		if !ds.archived() || ds.scripting || !ds.org.IsOpaque() || !ds.sandbox.on {
			t.Errorf("archived=%v scripting=%v opaque=%v sandbox=%v", ds.archived(), ds.scripting, ds.org.IsOpaque(), ds.sandbox.on)
		}
		if ds.url.String() != fu {
			t.Errorf("url = %s", ds.url)
		}
		if h := ds.doc.GetElementByID("top"); h == nil || h.TextContent() != "Heading" {
			t.Error("no heading")
		}
		if v := ds.doc.GetElementByID("t").Value(); v != `typed & "quoted"` {
			t.Errorf("input value %q", v)
		}
		im := ds.doc.GetElementByID("im")
		key, _ := ds.imgCurrent(im)
		if e := ds.images[key]; e == nil || e.state != imgOK {
			t.Errorf("image from the archive not loaded (%q)", key)
		}
		if cs := ds.res.Style(ds.doc.GetElementByID("top")); cs == nil || cs.Color.B != 255 || cs.Color.R != 0 {
			t.Errorf("document adopted sheet not applied: %+v", cs)
		}
		if sr := ds.doc.GetElementByID("host").ShadowRoot(); sr == nil {
			t.Error("no declarative shadow root")
		} else if b := sr.FirstChild; b == nil || b.LocalName != "b" {
			t.Errorf("shadow content %v", b)
		} else if cs := ds.res.Style(b); cs == nil || cs.Color.R != 128 || cs.Color.B != 128 {
			t.Errorf("shadow adopted sheet not applied: %+v", cs)
		}
		if len(ds.frames) != 1 {
			t.Errorf("frames = %d", len(ds.frames))
		}
		for _, f := range ds.frames {
			if f.doc.Body() == nil || !strings.Contains(f.doc.Body().TextContent(), "frame text") || f.scripting {
				t.Errorf("frame: %q scripting=%v", f.doc.Body().TextContent(), f.scripting)
			}
		}
	})
	if n := saveHits.Load() - before; n != 0 {
		t.Errorf("%d network requests from an archive", n)
	}
}

func TestOpenChromeMHTML(t *testing.T) {
	const mh = "From: <Saved by Blink>\r\n" +
		"Snapshot-Content-Location: http://127.0.0.1:1/index.html\r\n" +
		"Subject: probe\r\n" +
		"MIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related;\r\n\ttype=\"text/html\";\r\n\tboundary=\"----B----\"\r\n\r\n\r\n" +
		"------B----\r\n" +
		"Content-Type: text/html\r\n" +
		"Content-ID: <frame-1@mhtml.blink>\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"Content-Location: http://127.0.0.1:1/index.html\r\n\r\n" +
		"<!DOCTYPE html><html><head><link rel=3D\"stylesheet\" href=3D\"cid:css-2@mhtml.blink\" /></head>=\r\n" +
		"<body><h1 id=3D\"h\">hi</h1><a id=3D\"a\" href=3D\"http://127.0.0.1:1/index.html#h\">x</a></body></html>\r\n" +
		"------B----\r\n" +
		"Content-Type: text/css\r\n" +
		"Content-Transfer-Encoding: quoted-printable\r\n" +
		"Content-Location: cid:css-2@mhtml.blink\r\n\r\n" +
		"h1 { color: rgb(0, 128, 0); }\r\n" +
		"------B------\r\n"
	dir := t.TempDir()
	path := filepath.Join(dir, "chrome.mht")
	os.WriteFile(path, []byte(mh), 0o644)
	tp := newTestPage(t, false)
	fu := (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
	tp.load(fu)
	tp.do(func(d *Doc) {
		h := d.ds.doc.GetElementByID("h")
		if h == nil {
			t.Fatal("no h1")
		}
		if cs := d.ds.res.Style(h); cs == nil || cs.Color.R != 0 || cs.Color.G != 128 {
			t.Errorf("cid: style sheet not applied: %+v", cs)
		}
	})
	// the absolute link to the archived page itself scrolls in place
	u, _ := url.Parse("http://127.0.0.1:1/index.html#h")
	if got := tp.archiveLocalURL(u).String(); got != fu+"#h" {
		t.Errorf("archiveLocalURL = %s", got)
	}
}

func TestMHTMLFromHTTPDownloads(t *testing.T) {
	hu, _ := url.Parse("https://example.com/x.mhtml")
	fu, _ := url.Parse("file:///tmp/x.mhtml")
	if isMHTMLFile(&netload.Response{URL: hu, ContentType: "multipart/related"}) {
		t.Error("an http archive must not render")
	}
	if !isMHTMLFile(&netload.Response{URL: fu}) {
		t.Error("file archive")
	}
	if !mustDownload(&netload.Response{URL: hu, Status: 200, ContentType: "multipart/related"}) {
		t.Error("an http archive is a download")
	}
}
