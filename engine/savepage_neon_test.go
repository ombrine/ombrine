package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/html"
	"net/url"
)

// Saved "complete" pages are opened as file: documents: no DOM content
// may turn into markup when they are parsed again (raw text and comment
// breakouts: "</STYLE>", "--!>", processing instructions).
func TestSavePageNoMarkupBreakout(t *testing.T) {
	srv := saveServer(t)
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/index.html")
	tp.do(func(d *Doc) {
		doc := d.ds.doc
		body := doc.Body()
		st := doc.CreateElement("style")
		st.AppendChild(doc.CreateTextNode(`body::after { content: "</STYLE><script id=inj1>1</script><style>"; }`))
		doc.Head().AppendChild(st)
		body.AppendChild(doc.CreateComment(`x --!><script id=inj2>2</script>`))
		body.AppendChild(doc.CreateComment(`><script id=inj3>3</script>`))
		if pi, err := doc.CreateProcessingInstruction("x", `a><script id=inj4>4</script>`); err == nil {
			body.AppendChild(pi)
		}
		xmp := doc.CreateElement("xmp")
		xmp.AppendChild(doc.CreateTextNode(`</XmP><script id=inj5>5</script>`))
		body.AppendChild(xmp)
	})
	ctx, cancel := context.WithTimeout(context.Background(), testTimeout)
	defer cancel()
	sp, err := tp.SavePage(ctx, SaveOptions{Format: SaveComplete, Folder: "x_files"})
	if err != nil {
		t.Fatal(err)
	}
	for _, scripting := range []bool{false, true} {
		doc, err := html.Parse(bytes.NewReader(sp.Data), html.ParseOptions{ScriptingEnabled: scripting})
		if err != nil {
			t.Fatal(err)
		}
		if n := len(doc.Root().GetElementsByTagName("script")); n != 0 {
			t.Errorf("scripting=%v: %d <script> elements in the saved page:\n%s", scripting, n, sp.Data)
		}
	}
	if s := string(sp.Data); !strings.Contains(s, `<\/STYLE>`) || !strings.Contains(s, `<\/XmP>`) {
		t.Errorf("raw text not kept: %s", s)
	}
}

func TestEscapeRawText(t *testing.T) {
	for in, want := range map[string]string{
		"a</style>b":    `a<\/style>b`,
		"</StYlE </sty": `<\/StYlE </sty`,
		"<//style":      "<//style",
		"plain":         "plain",
	} {
		if got := escapeRawText(in, "style"); got != want {
			t.Errorf("escapeRawText(%q) = %q, want %q", in, got, want)
		}
	}
}

func writeArchive(t *testing.T, name, html string) string {
	t.Helper()
	mh := "From: <test>\r\nSnapshot-Content-Location: http://127.0.0.1:1/\r\nMIME-Version: 1.0\r\n" +
		"Content-Type: multipart/related; type=\"text/html\"; boundary=\"B\"\r\n\r\n" +
		"--B\r\nContent-Type: text/html\r\nContent-Location: http://127.0.0.1:1/\r\n\r\n" + html + "\r\n--B--\r\n"
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(mh), 0o644); err != nil {
		t.Fatal(err)
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path)}).String()
}

// An opened archive ignores <meta http-equiv=refresh> (as Chromium): it
// would leave the snapshot for the network.
func TestOpenMHTMLIgnoresMetaRefresh(t *testing.T) {
	srv := saveServer(t)
	fu := writeArchive(t, "refresh.mhtml", `<title>A</title><meta http-equiv="refresh" content="0; url=`+srv.URL+`/small.png"><body>archive`)
	before := saveHits.Load()
	tp := newTestPage(t, false)
	tp.load(fu)
	time.Sleep(400 * time.Millisecond)
	tp.do(func(d *Doc) {
		if d.ds.url.String() != fu || !d.ds.archived() {
			t.Errorf("left the archive: %s archived=%v", d.ds.url, d.ds.archived())
		}
	})
	if n := saveHits.Load() - before; n != 0 {
		t.Errorf("%d network requests", n)
	}
}

// An archive in a frame is neither opened nor sniffed as HTML.
func TestMHTMLInFrameNotRendered(t *testing.T) {
	fu := writeArchive(t, "framed.mhtml", `<title>Inner</title><body><p id=inner>archive</p>`)
	top := filepath.Join(t.TempDir(), "top.html")
	os.WriteFile(top, []byte(`<iframe src="`+fu+`"></iframe>`), 0o644)
	tp := newTestPage(t, false)
	tp.load((&url.URL{Scheme: "file", Path: filepath.ToSlash(top)}).String())
	time.Sleep(200 * time.Millisecond)
	tp.do(func(d *Doc) {
		for _, f := range d.ds.frames {
			if f.doc != nil && f.doc.GetElementByID("inner") != nil {
				t.Error("archive rendered in a frame")
			}
		}
	})
}

func TestRewriteCIDs(t *testing.T) {
	ids := map[string]string{"a": "U1", "a b": "U2", "x y": "U3"}
	budget := int64(1 << 20)
	got := string(rewriteCIDs([]byte(`<img src="cid:a b"><img src="CID:a"><img src="xcid:a"><img src="cid:a%20b"><i style="background:url(cid:a)">`), ids, &budget))
	want := `<img src="U2"><img src="U1"><img src="xcid:a"><img src="U2"><i style="background:url(U1)">`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// growth is bounded by the budget
	in := bytes.Repeat([]byte("cid:a "), 200000)
	budget = int64(len(in)) / 4
	ids = map[string]string{"a": "https://mhtml.invalid/cid/a"}
	out := rewriteCIDs(in, ids, &budget)
	if len(out) > len(in)+len(in)/4 {
		t.Errorf("grew from %d to %d bytes", len(in), len(out))
	}
}

func FuzzRewriteCIDs(f *testing.F) {
	f.Add([]byte(`<img src="cid:a b"><img src="CID:a%20b">cid:`), "a b")
	f.Fuzz(func(t *testing.T, data []byte, id string) {
		ids := map[string]string{id: "https://mhtml.invalid/cid/x", "a": "U"}
		budget := int64(len(data)) / 4
		start := budget
		out := rewriteCIDs(data, ids, &budget)
		if budget < 0 || int64(len(out)) > int64(len(data))+start {
			t.Fatalf("grew %d -> %d (budget %d left %d)", len(data), len(out), start, budget)
		}
	})
}
