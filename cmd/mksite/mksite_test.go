package main

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

const repoRoot = "../.."

// buildTestSite builds the real site once per test binary.
var builtDir string

func buildTestSite(t *testing.T) string {
	t.Helper()
	if builtDir != "" {
		return builtDir
	}
	dir, err := os.MkdirTemp("", "mksite-test-")
	if err != nil {
		t.Fatal(err)
	}
	s, err := build(repoRoot, dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range s.warnings {
		t.Log("warning:", w)
	}
	builtDir = dir
	return dir
}

func sitePages(t *testing.T, dir string) map[string]string {
	t.Helper()
	pages := map[string]string{}
	err := filepath.Walk(dir, func(p string, fi os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(p, ".html") {
			data, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, p)
			pages[filepath.ToSlash(rel)] = string(data)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return pages
}

func TestSiteBuildsAndChecks(t *testing.T) {
	dir := buildTestSite(t)
	problems, err := checkSite(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error(p)
	}
	pages := sitePages(t, dir)
	for _, want := range []string{
		"index.html", "features.html", "download.html", "privacy.html", "security.html",
		"changelog.html", "licence.html", "404.html", "docs/index.html",
		"docs/getting-started.html", "docs/ios-install.html", "docs/updates.html", "docs/faq.html", "docs/privacy.html",
	} {
		if _, ok := pages[want]; !ok {
			t.Errorf("missing page %s", want)
		}
	}
	for _, p := range []string{"docs/js-native-surface-review.html", "docs/building.html", "docs/security-status.html"} {
		if _, ok := pages[p]; ok {
			t.Errorf("%s should not be rendered", p)
		}
	}
	for _, f := range []string{"style.css", "CNAME", "lockup.svg", "lockup-dark.svg", "favicon.svg", "docs/images/browsing.png"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Errorf("missing %s", f)
		}
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "CNAME")); strings.TrimSpace(string(data)) != "ombrine.org" {
		t.Errorf("CNAME = %q", data)
	}
	sec, err := os.ReadFile(filepath.Join(dir, ".well-known", "security.txt"))
	if err != nil {
		t.Fatalf("security.txt: %v", err)
	}
	for _, want := range []string{
		"Contact: https://github.com/ombrine/ombrine/security/advisories/new\n",
		"Canonical: https://ombrine.org/.well-known/security.txt\n",
		"Expires: ",
	} {
		if !strings.Contains(string(sec), want) {
			t.Errorf("security.txt lacks %q:\n%s", want, sec)
		}
	}
}

func TestSecurityTxtExpires(t *testing.T) {
	now := time.Date(2026, 12, 26, 17, 30, 0, 0, time.UTC)
	got := string(securityTxt(now))
	if !strings.Contains(got, "Expires: 2027-12-26T00:00:00Z\n") {
		t.Errorf("security.txt = %q", got)
	}
}

// Raw backstops, independent of the tag scanner.
var (
	reScript  = regexp.MustCompile(`(?i)<\s*script`)
	reHandler = regexp.MustCompile(`(?i)<[a-z][^>]*\son[a-z]+\s*=`)
	reJSURL   = regexp.MustCompile(`(?i)(href|src|action)\s*=\s*["']?\s*(javascript|data|vbscript):`)
	reURL     = regexp.MustCompile(`(?i)(?:href|src|srcset|action|poster)\s*=\s*"([^"]*)"`)
)

func TestNoScriptsOrHandlers(t *testing.T) {
	for name, page := range sitePages(t, buildTestSite(t)) {
		if reScript.MatchString(page) {
			t.Errorf("%s: has a script tag", name)
		}
		if m := reHandler.FindString(page); m != "" {
			t.Errorf("%s: has an event handler: %.80s", name, m)
		}
		if reJSURL.MatchString(page) {
			t.Errorf("%s: has a script URL", name)
		}
	}
}

func TestOnlyAllowedExternalURLs(t *testing.T) {
	for name, page := range sitePages(t, buildTestSite(t)) {
		for _, m := range reURL.FindAllStringSubmatch(page, -1) {
			u := m[1]
			if strings.Contains(u, "://") || strings.HasPrefix(u, "//") {
				if !strings.HasPrefix(u, "https://github.com/ombrine/") {
					t.Errorf("%s: external URL %s", name, u)
				}
			}
		}
	}
}

func TestCheckerFindsProblems(t *testing.T) {
	dir := t.TempDir()
	head := `<!DOCTYPE html><html lang="en"><head><meta http-equiv="Content-Security-Policy" content="` + sitePolicy + `"><title>x</title></head><body><main>`
	write := func(name, body string) {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(head+body+"</main></body></html>"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(dir, "style.css"), []byte("body{}"), 0o644)
	write("a.html", `<h2 id="x">x</h2><a href="b.html#x">ok</a><a href="#x">ok</a><img src="i.png" alt="">`)
	write("b/c.html", `<a href="../a.html#x">ok</a><a href="/a.html">ok</a>`)
	write("bad.html", `<script>1</script><p onclick="x()">x</p><a href="https://example.com/">x</a>`+
		`<a href="missing.html">x</a><a href="a.html#nope">x</a><img src="i.png"><p style="color:red">x</p>`)
	os.WriteFile(filepath.Join(dir, "b.html"), []byte(head+`<p id="x"></p></main></body></html>`), 0o644)
	os.WriteFile(filepath.Join(dir, "i.png"), []byte("png"), 0o644)
	problems, err := checkSite(dir)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(problems, "\n")
	for _, want := range []string{"forbidden <script>", "onclick", "external URL", "no file missing.html", `no id "nope"`, "has no alt", "inline style"} {
		if !strings.Contains(joined, want) {
			t.Errorf("checker missed %q; got:\n%s", want, joined)
		}
	}
	for _, p := range problems {
		if !strings.HasPrefix(p, "bad.html") {
			t.Errorf("false positive: %s", p)
		}
	}
}

func TestRelPath(t *testing.T) {
	for _, c := range [][3]string{
		{"index.html", "docs/a.html", "docs/a.html"},
		{"docs/a.html", "docs/b.html", "b.html"},
		{"docs/a.html", "index.html", "../index.html"},
		{"docs/a.html", "docs/images/x.png", "images/x.png"},
		{"a/b/c.html", "a/d.html", "../d.html"},
	} {
		if got := relPath(c[0], c[1]); got != c[2] {
			t.Errorf("relPath(%q, %q) = %q, want %q", c[0], c[1], got, c[2])
		}
	}
}

// TestContrast checks the colour pairs of style.css against WCAG AA
// (4.5:1 for text) in both themes.
func TestContrast(t *testing.T) {
	css, err := os.ReadFile(filepath.Join(repoRoot, "website", "static", "style.css"))
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	dark := strings.Index(s, "@media (prefers-color-scheme: dark)")
	if dark < 0 {
		t.Fatal("no dark theme")
	}
	themes := map[string]map[string]string{"light": vars(s[:dark]), "dark": vars(s[dark:])}
	pairs := [][2]string{
		{"fg", "bg"}, {"muted", "bg"}, {"link", "bg"}, {"fg", "surface"}, {"link", "surface"},
		{"muted", "surface"}, {"fg", "code-bg"}, {"link", "code-bg"}, {"button-fg", "button-bg"},
		{"fg", "note-bg"}, {"link", "note-bg"},
	}
	for name, v := range themes {
		for _, p := range pairs {
			a, b := v[p[0]], v[p[1]]
			if a == "" || b == "" {
				t.Errorf("%s: --%s or --%s not set", name, p[0], p[1])
				continue
			}
			if c := contrast(a, b); c < 4.5 {
				t.Errorf("%s: --%s %s on --%s %s: contrast %.2f < 4.5", name, p[0], a, p[1], b, c)
			}
		}
		// Focus rings are non-text: 3:1.
		if c := contrast(v["focus"], v["bg"]); c < 3 {
			t.Errorf("%s: focus ring contrast %.2f < 3", name, c)
		}
	}
}

var reVar = regexp.MustCompile(`--([a-z-]+):\s*(#[0-9A-Fa-f]{6})`)

func vars(s string) map[string]string {
	m := map[string]string{}
	end := strings.Index(s, "}")
	if end > 0 {
		s = s[:end]
	}
	for _, x := range reVar.FindAllStringSubmatch(s, -1) {
		m[x[1]] = x[2]
	}
	return m
}

func luminance(hex string) float64 {
	ch := func(i int) float64 {
		v, _ := strconv.ParseUint(hex[i:i+2], 16, 8)
		c := float64(v) / 255
		if c <= 0.04045 {
			return c / 12.92
		}
		return math.Pow((c+0.055)/1.055, 2.4)
	}
	return 0.2126*ch(1) + 0.7152*ch(3) + 0.0722*ch(5)
}

func contrast(a, b string) float64 {
	la, lb := luminance(a), luminance(b)
	if la < lb {
		la, lb = lb, la
	}
	return (la + 0.05) / (lb + 0.05)
}

// TestBranchIsOneSetting checks that every link to a repository file
// follows repoBranch.
func TestBranchIsOneSetting(t *testing.T) {
	old := repoBranch
	repoBranch = "test-branch"
	defer func() { repoBranch = old }()
	dir := t.TempDir()
	if _, err := build(repoRoot, dir); err != nil {
		t.Fatal(err)
	}
	n := 0
	for name, page := range sitePages(t, dir) {
		for _, m := range reURL.FindAllStringSubmatch(page, -1) {
			u := m[1]
			if strings.HasPrefix(u, repoURL+"/blob/") || strings.HasPrefix(u, repoURL+"/tree/") {
				n++
				if !strings.Contains(u, "/test-branch/") {
					t.Errorf("%s: %s ignores the branch setting", name, u)
				}
			}
		}
	}
	if n == 0 {
		t.Error("no links to repository files")
	}
}

// reUKSpelling catches British spellings that should stay US English in
// the website pages and rendered user manual.
var reUKSpelling = regexp.MustCompile(`(?i)\b(notaris\w*|colour\w*|behaviour\w*|honour\w*|minimis\w*|optimis\w*|defenc\w*|grey\w*|serialis\w*|randomis\w*)\b`)

// TestSiteUSEnglishAndReleaseContent checks US English consistency across
// rendered site/manual pages and verifies the 0.2 release highlights on
// the home, features and download pages.
func TestSiteUSEnglishAndReleaseContent(t *testing.T) {
	pages := sitePages(t, buildTestSite(t))

	if lic := pages["licence.html"]; !strings.Contains(lic, "<title>License and credits · Ombrine</title>") {
		t.Error("licence.html: expected US English title \"License and credits · Ombrine\"")
	}

	for name, page := range pages {
		// changelog.html and security.html render CHANGELOG.md and .github/SECURITY.md;
		// licence.html embeds THIRD_PARTY_NOTICES.md which may quote upstream license text.
		if name == "changelog.html" || name == "security.html" {
			continue
		}
		text := page
		if name == "licence.html" {
			if i := strings.Index(text, `<h2 id="third-party">`); i >= 0 {
				text = text[:i]
			}
		}
		if m := reUKSpelling.FindString(text); m != "" {
			t.Errorf("%s: British spelling %q found; use US English", name, m)
		}
	}

	home := strings.Join(strings.Fields(pages["index.html"]), " ")
	for _, want := range []string{
		"early public release (0.2)",
		`"Verify you are human" check doesn't`,
	} {
		if !strings.Contains(home, want) {
			t.Errorf("index.html: missing %q", want)
		}
	}

	feat := strings.Join(strings.Fields(pages["features.html"]), " ")
	for _, want := range []string{
		"Per-site autoplay control",
		"Automatic downloads are off by default",
		"choice of search engine",
		"blue padlock",
		"HSTS preload list",
		"stapled OCSP",
		"scriptlet rules",
		"HTTP/2",
		"smooth scrolling",
		"resizable thumbnails and outline sidebar",
		"private tabs on Android",
		"client-side window controls",
		`"Verify you are human" check doesn't`,
	} {
		if !strings.Contains(feat, want) {
			t.Errorf("features.html: missing %q", want)
		}
	}
}
