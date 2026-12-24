package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func md(src string) string { return renderMarkdown(src, mdOptions{}).Body }

func TestMarkdownBlocks(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"Hello *world* and **bold** and `x<y`.", "<p>Hello <em>world</em> and <strong>bold</strong> and <code>x&lt;y</code>.</p>\n"},
		{"## A heading", `<h2 id="a-heading">A heading</h2>` + "\n"},
		{"- a\n- b\n", "<ul>\n<li>a</li>\n<li>b</li>\n</ul>\n"},
		{"3. a\n4. b\n", "<ol start=\"3\">\n<li>a</li>\n<li>b</li>\n</ol>\n"},
		{"- a\n  - b\n", "<ul>\n<li>a<ul>\n<li>b</li>\n</ul>\n</li>\n</ul>\n"},
		{"- a\ncontinued\n", "<ul>\n<li>a\ncontinued</li>\n</ul>\n"},
		{"```sh\n<b>&\n```\n", "<pre><code>&lt;b&gt;&amp;\n</code></pre>\n"},
		{"1. Run:\n\n   ```sh\n   ls\n   ```\n\n2. Done\n", "<ol>\n<li><p>Run:</p>\n<pre><code>ls\n</code></pre>\n</li>\n<li><p>Done</p>\n</li>\n</ol>\n"},
		{"> quoted\n", "<blockquote>\n<p>quoted</p>\n</blockquote>\n"},
		{"a\n\n---\n\nb", "<p>a</p>\n<hr>\n<p>b</p>\n"},
		{"<!--\nsecret\n-->\nafter", "<p>after</p>\n"},
		{"<b>raw</b>", "<p>&lt;b&gt;raw&lt;/b&gt;</p>\n"},
		{`a \*b\*`, "<p>a *b*</p>\n"},
		{"snake_case_word", "<p>snake_case_word</p>\n"},
		{"2 * 3 * 4", "<p>2 * 3 * 4</p>\n"},
		{"*a **b** c*", "<p><em>a <strong>b</strong> c</em></p>\n"},
	} {
		if got := md(c.in); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMarkdownTable(t *testing.T) {
	got := md("| A | B |\n|---|--:|\n| `a\\|b` | [x](y.md) |\n| only |\n")
	for _, want := range []string{
		`<th scope="col">A</th><th scope="col" class="right">B</th>`,
		`<td><code>a|b</code></td><td class="right"><a href="y.md">x</a></td>`,
		`<td>only</td><td class="right"></td>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("table: missing %q in\n%s", want, got)
		}
	}
}

func TestMarkdownLinks(t *testing.T) {
	for _, c := range []struct{ in, want string }{
		{"[a](https://x.test/?q=1&r=2)", `<p><a href="https://x.test/?q=1&amp;r=2">a</a></p>` + "\n"},
		{"[a](javascript:alert(1))", "<p>a</p>\n"},
		{"[a](JaVaScRiPt:alert(1))", "<p>a</p>\n"},
		{"[a](data:text/html,x)", "<p>a</p>\n"},
		{`[a](x" onmouseover="y)`, "<p>[a](x&#34; onmouseover=&#34;y)</p>\n"},
		{"![alt *text*](i.png)", `<p><img src="i.png" alt="alt text" loading="lazy"></p>` + "\n"},
		{"[v]: https://r.test/\n\n## [v] - now", `<h2 id="v---now"><a href="https://r.test/">v</a> - now</h2>` + "\n"},
		{"[not a ref]", "<p>[not a ref]</p>\n"},
		{"<https://a.test/x>", `<p><a href="https://a.test/x">https://a.test/x</a></p>` + "\n"},
		{"[outer [inner](b)](a)", `<p><a href="a">outer inner</a></p>` + "\n"},
	} {
		if got := md(c.in); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestMarkdownLinkHook(t *testing.T) {
	r := renderMarkdown("[a](a.md#x) [b](https://elsewhere.test/)", mdOptions{
		Link: func(dest string, img bool) (string, string) {
			if strings.HasPrefix(dest, "https://") {
				return "", dest
			}
			return "A.html#x", ""
		},
	})
	want := `<p><a href="A.html#x">a</a> b (https://elsewhere.test/)</p>` + "\n"
	if r.Body != want {
		t.Errorf("got %q, want %q", r.Body, want)
	}
}

func TestMarkdownHeadings(t *testing.T) {
	r := renderMarkdown("# Title *here*\n\n## No updater, by design\n## Files & printing\n## Dup\n## Dup\n### `-text` mode\n", mdOptions{})
	if r.Title != "Title here" || r.TitleHTML != "Title <em>here</em>" {
		t.Errorf("title = %q / %q", r.Title, r.TitleHTML)
	}
	var ids []string
	for _, h := range r.Headings {
		ids = append(ids, h.ID)
	}
	want := "no-updater-by-design files--printing dup dup-1 -text-mode"
	if got := strings.Join(ids, " "); got != want {
		t.Errorf("ids = %q, want %q", got, want)
	}
	if strings.Contains(r.Body, "<h1") {
		t.Error("title heading left in the body")
	}
}

// TestMarkdownHostileIsFast feeds inputs that would be quadratic in a
// naive renderer.
func TestMarkdownHostileIsFast(t *testing.T) {
	inputs := []string{
		strings.Repeat("[", 60000),
		strings.Repeat("[a](", 15000),
		strings.Repeat("*a ", 20000),
		strings.Repeat("**a ", 15000),
		strings.Repeat("_a ", 20000),
		strings.Repeat("`` ` ", 15000),
		strings.Repeat("> ", 50000) + "x",
		strings.Repeat("- ", 50000) + "x",
		strings.Repeat("  - a\n", 20000),
		strings.Repeat("| a |\n|---|\n", 20000),
		strings.Repeat("<!--\n", 20000),
		strings.Repeat("```\n", 20000),
		strings.Repeat("(", 60000),
		strings.Repeat("![x](", 15000),
		strings.Repeat("a\n", 500000),
	}
	for i, in := range inputs {
		start := time.Now()
		out := md(in)
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("input %d (%d bytes) took %v", i, len(in), d)
		}
		if len(out) > 24*len(in)+1024 {
			t.Errorf("input %d: output %d bytes for %d", i, len(out), len(in))
		}
	}
}

var allowedTags = map[string]map[string]bool{
	"p": {}, "em": {}, "strong": {}, "code": {}, "pre": {}, "ul": {}, "li": {}, "blockquote": {}, "hr": {},
	"ol":  {"start": true},
	"a":   {"href": true},
	"img": {"src": true, "alt": true, "loading": true, "width": true, "height": true},
	"h1":  {"id": true}, "h2": {"id": true}, "h3": {"id": true}, "h4": {"id": true}, "h5": {"id": true}, "h6": {"id": true},
	"div":   {"class": true, "tabindex": true},
	"table": {}, "thead": {}, "tbody": {}, "tr": {},
	"th": {"scope": true, "class": true}, "td": {"class": true},
}

// checkSafe verifies that rendered output only has the tags and
// attributes the renderer writes, with safe URLs.
func checkSafe(t *testing.T, in, out string) {
	t.Helper()
	for _, tag := range scanTags(out) {
		attrs, ok := allowedTags[tag.name]
		if !ok {
			t.Fatalf("input %q: unexpected tag <%s> in %q", in, tag.name, out)
		}
		for a, v := range tag.attrs {
			if !attrs[a] {
				t.Fatalf("input %q: unexpected attribute %s on <%s>", in, a, tag.name)
			}
			if a == "href" || a == "src" {
				if !safeDest(v) {
					t.Fatalf("input %q: unsafe URL %q", in, v)
				}
			}
		}
	}
	if reScript.MatchString(out) || reHandler.MatchString(out) {
		t.Fatalf("input %q: script in output", in)
	}
}

func TestMarkdownRealDocsAreSafe(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	files = append(files, filepath.Join(repoRoot, "CHANGELOG.md"), filepath.Join(repoRoot, ".github", "SECURITY.md"))
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		checkSafe(t, f, md(string(data)))
	}
}

func FuzzMarkdown(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join(repoRoot, "docs", "*.md"))
	for i, p := range files {
		if i >= 6 {
			break
		}
		if data, err := os.ReadFile(p); err == nil {
			f.Add(string(data))
		}
	}
	for _, s := range []string{
		"", "[a](b)", "![a](b \"t\")", "| a | b |\n|:-:|--|\n| c |", "- a\n  1. b\n     ```\n     c\n", "*a **b***",
		"<script>alert(1)</script>", "[x](javascript:alert(1))", "[x]: javascript:1\n[x]", "`a``b`", "<!-- a", "> - > -",
		"\x00\r\n\t# h", "[a](<b c>)", "_a_b_", "***", "[[[]]]((()))",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		if len(in) > 1<<16 {
			return
		}
		start := time.Now()
		r := renderMarkdown(in, mdOptions{})
		if d := time.Since(start); d > 2*time.Second {
			t.Fatalf("took %v for %d bytes", d, len(in))
		}
		if len(r.Body) > 24*len(in)+1024 {
			t.Fatalf("output %d bytes for %d", len(r.Body), len(in))
		}
		checkSafe(t, in, r.Body)
		checkSafe(t, in, r.TitleHTML)
	})
}
