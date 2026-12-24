package engine

import (
	"bytes"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestAboutCredits(t *testing.T) {
	tp := newTestPage(t, false)
	tp.load("about:credits")
	txt := docText(tp)
	for _, want := range []string{"Open source credits", "wazero", "Xiph", "The Go Authors", "libopus",
		"Apache License", "Redistribution and use in source and binary forms", "Test data"} {
		if !strings.Contains(txt, want) {
			t.Errorf("about:credits lacks %q", want)
		}
	}
	if href := findHref(tp, "#"); href == "" {
		t.Error("about:credits has no table of contents")
	}
	// internal pages link to it; web pages may not
	to, _ := url.Parse("about:credits")
	for _, from := range []string{"about:version", "about:settings"} {
		f, _ := url.Parse(from)
		if err := navigationAllowed(f, to, true); err != nil {
			t.Errorf("%s -> about:credits: %v", from, err)
		}
	}
	web, _ := url.Parse("https://example.org/")
	if navigationAllowed(web, to, true) == nil {
		t.Error("a web page may open about:credits")
	}
	tp.load("about:version")
	if findHref(tp, "about:credits") == "" || !strings.Contains(docText(tp), "Open source credits") {
		t.Error("about:version does not link to about:credits")
	}
}

func TestAboutCreditsSettingsLink(t *testing.T) {
	h := execAbout("s-about", map[string]any{"Name": "X"})
	if !strings.Contains(string(h), `href="about:credits"`) {
		t.Fatalf("settings About section lacks the credits link:\n%s", h)
	}
}

func TestCreditsMarkdown(t *testing.T) {
	toc, body := renderCreditsMarkdown("# Title\n\nSome <b>text</b> with `code` and https://example.org/x.\n\n" +
		"## A & B\n\n- one\n  more\n- two\n\n```\n<pre> & stuff\n```\n\n## A & B\n\njavascript:alert(1) http://\"onclick=x\n")
	s := string(body)
	for _, want := range []string{"&lt;b&gt;text&lt;/b&gt;", "<code>code</code>", `<a href="https://example.org/x">https://example.org/x</a>.`,
		`<h2 id="a-b">A &amp; B</h2>`, `<h2 id="a-b-2">`, "<li>one more</li>", "<pre>&lt;pre&gt; &amp; stuff\n</pre>"} {
		if !strings.Contains(s, want) {
			t.Errorf("rendered markdown lacks %q:\n%s", want, s)
		}
	}
	if strings.Contains(s, "Title") || strings.Contains(s, "<b>") || strings.Contains(s, "onclick=") && !strings.Contains(s, "&#34;onclick=") {
		t.Errorf("unsafe or misplaced output:\n%s", s)
	}
	if len(toc) != 2 || toc[0].ID != "a-b" || toc[1].ID != "a-b-2" {
		t.Errorf("toc = %+v", toc)
	}
	// unterminated constructs stay linear and escaped
	_, body = renderCreditsMarkdown("```\n" + strings.Repeat("`x <", 1000))
	if strings.Contains(string(body), "<x") {
		t.Error("unterminated fence not escaped")
	}
}

// repoRoot returns the repository root (the parent of this package), or
// skips when the tests do not run inside the source tree.
func repoRoot(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "go.mod"))
	if err != nil || !bytes.HasPrefix(b, []byte("module browser\n")) {
		t.Skip("not in the source tree")
	}
	return ".."
}

func TestCreditsNoticesInSync(t *testing.T) {
	root := repoRoot(t)
	b, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != creditsNotices {
		t.Fatal("engine/credits_notices.md differs from THIRD_PARTY_NOTICES.md: run `go generate ./engine`")
	}
}

// thirdPartyHeader matches comments that mark third-party code or data
// ("Copyright" with a capital C: glyph and keysym tables name the
// lower-case "copyright" sign).
var thirdPartyHeader = regexp.MustCompile(`(?i:\bported from|\ba port of)|\bCopyright\b|SPDX-License-Identifier`)

// knownThirdParty lists the paths (files, or directories ending in "/")
// of non-test Go files that carry such a marker, with a word that must
// appear in THIRD_PARTY_NOTICES.md for them ("" when the marker is not
// third-party code, with the reason as a comment). A new port or copied
// file fails TestThirdPartyNoticesKnown until it is added here and its
// notice to THIRD_PARTY_NOTICES.md.
var knownThirdParty = map[string]string{
	"media/codec/audio/opus/":                "libopus",
	"wasm/internal/wazero/":                  "wazero",
	"wasm/intrinsics_openssl.go":             "OpenSSL",
	"js/internal/jsmath/fdlibm.go":           "fdlibm",
	"js/internal/jsmath/arm.go":              "Arm Limited",
	"contentblock/confusables_tr39.go":       "confusables",
	"contentblock/gen_confusables.go":        "confusables",
	"platform/vaapi/":                        "libva",
	"media/codec/video/vp8enc/doc.go":        "libvpx",
	"media/codec/video/h264syntax/tables.go": "OpenH264",
	"pdffont/agl_data.go":                    "Adobe Glyph List",
	"pdffont/gen_agl.go":                     "Adobe Glyph List",
	"imagecodec/internal/jpeg/idct.go":       "libjpeg",
	"js/builtins_date.go":                    "V8",
	"js/callprinter.go":                      "V8",
	"media/webaudio/blink_compressor.go":     "Blink Web Audio",
	"media/webaudio/blink_oscillator.go":     "Blink Web Audio",
}

func TestThirdPartyNoticesKnown(t *testing.T) {
	root := repoRoot(t)
	notices, err := os.ReadFile(filepath.Join(root, "THIRD_PARTY_NOTICES.md"))
	if err != nil {
		t.Fatal(err)
	}
	for p, word := range knownThirdParty {
		if word != "" && !bytes.Contains(notices, []byte(word)) {
			t.Errorf("THIRD_PARTY_NOTICES.md does not mention %q (for %s)", word, p)
		}
	}
	known := func(rel string) bool {
		for p := range knownThirdParty {
			if rel == p || strings.HasSuffix(p, "/") && strings.HasPrefix(rel, p) {
				return true
			}
		}
		return false
	}
	var unknown []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // unreadable entries are not ours to judge
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && (name == "testdata" || strings.HasPrefix(name, ".")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		if known(rel) {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		if m := thirdPartyHeader.Find(b); m != nil {
			unknown = append(unknown, rel+" ("+string(m)+")")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range unknown {
		t.Errorf("%s: looks like third-party code; add its notice to THIRD_PARTY_NOTICES.md and the path to knownThirdParty", u)
	}
}
