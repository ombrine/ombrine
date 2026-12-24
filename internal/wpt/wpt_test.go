//go:build linux

package wpt

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestWPTSmoke runs the "smoke" suite against testdata/wpt/expectations.
// It needs a WPT checkout: BROWSER_WPT=/path/to/wpt go test ./internal/wpt
// -run WPTSmoke. Regressions (expected-pass subtests now failing) fail the
// test; fixed tests are logged (update with cmd/wpt -suite smoke -update).
func TestWPTSmoke(t *testing.T) {
	root := os.Getenv("BROWSER_WPT")
	if root == "" {
		t.Skip("set BROWSER_WPT to a web-platform-tests checkout")
	}
	tests, err := Discover(root, ExpandPaths(root, []string{"smoke"}))
	if err != nil {
		t.Fatal(err)
	}
	r, err := NewRunner(Options{Root: root, Jobs: 4})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	var results []*Result
	r.Run(ctx, tests, func(res *Result) { results = append(results, res) })
	if len(results) != len(tests) {
		t.Fatalf("got %d results for %d tests", len(results), len(tests))
	}
	t.Log("\n" + FormatSummary(Summarize(results, 1)))
	c, err := Compare(filepath.Join("..", "..", "testdata", "wpt", "expectations"), results)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.NoBaseline) > 0 {
		t.Errorf("no expectations for groups %s", strings.Join(c.NoBaseline, ", "))
	}
	for _, f := range c.Fixed {
		t.Logf("FIXED %s", f)
	}
	for _, reg := range c.Regressions {
		t.Errorf("REGRESSION %s", reg)
	}
}

func TestParseFuzzy(t *testing.T) {
	for _, c := range []struct {
		in      string
		ok      bool
		md, tot [2]int
		ref     string
	}{
		{"maxDifference=0-2;totalPixels=0-300", true, [2]int{0, 2}, [2]int{0, 300}, ""},
		{"5;10", true, [2]int{5, 5}, [2]int{10, 10}, ""},
		{"totalPixels=1-2;maxDifference=3", true, [2]int{3, 3}, [2]int{1, 2}, ""},
		{"ref.html:0-1;0-50", true, [2]int{0, 1}, [2]int{0, 50}, "/a/ref.html"},
		{"bogus", false, [2]int{}, [2]int{}, ""},
	} {
		f, ok := parseFuzzy(c.in, "/a/test.html")
		if ok != c.ok || (ok && (f.MaxDiff != c.md || f.TotalPix != c.tot || f.Ref != c.ref)) {
			t.Errorf("parseFuzzy(%q) = %+v, %v", c.in, f, ok)
		}
	}
	if !fuzzyEqual(2, 100, Fuzzy{MaxDiff: [2]int{0, 2}, TotalPix: [2]int{0, 300}}, true) ||
		fuzzyEqual(3, 100, Fuzzy{MaxDiff: [2]int{0, 2}, TotalPix: [2]int{0, 300}}, true) ||
		fuzzyEqual(1, 1, Fuzzy{}, false) || !fuzzyEqual(0, 0, Fuzzy{}, false) {
		t.Error("fuzzyEqual")
	}
}

func TestSubstitute(t *testing.T) {
	s := &Server{hosts: &hostConfig{ports: Ports{HTTP: []int{8000, 8001}, HTTPS: []int{8443, 8444}}}}
	req := httptestRequest("http://web-platform.test:8000/a/b.sub.html?x=1&y=<2>")
	sc := &subContext{srv: s, req: req, scheme: "http"}
	got := string(sc.substitute([]byte(`{{host}} {{ports[http][1]}} {{domains[www1]}} {{hosts[alt][www]}} {{location[port]}} {{GET[y]}} {{$v:uuid()}}={{$v}} {{nope}}`), "html"))
	parts := strings.Fields(got)
	want := []string{"web-platform.test", "8001", "www1.web-platform.test", "www.not-web-platform.test", "8000", "&lt;2&gt;"}
	for i, w := range want {
		if parts[i] != w {
			t.Errorf("part %d = %q, want %q (all: %s)", i, parts[i], w, got)
		}
	}
	if u := strings.Split(parts[6], "="); len(u) != 2 || u[0] != u[1] || len(u[0]) != 36 {
		t.Errorf("uuid variable: %q", parts[6])
	}
	if parts[7] != "{{nope}}" {
		t.Errorf("unknown kept: %q", parts[7])
	}
	// a missing GET parameter is "" (CSP's logTest.sub.js reads
	// "{{GET[timeout]}}" and falls back to a default when it is empty)
	if got := string(sc.substitute([]byte(`[{{GET[missing]}}]`), "none")); got != "[]" {
		t.Errorf("missing GET parameter: %q", got)
	}
}

// .sub. substitutions are HTML-escaped only in markup files, as wptserve
// does: a .sub.js script gets the values as they are (CSP tests put
// quotes and '<' in GET values that scripts compare with), while
// ?pipe=sub keeps its html default.
func TestSubFileEscaping(t *testing.T) {
	root := t.TempDir()
	tpl := []byte(`{{GET[v]}}`)
	for _, f := range []string{"a.sub.html", "a.sub.svg", "a.sub.js", "a.sub.css", "a.sub.txt", "plain.js"} {
		if err := os.WriteFile(filepath.Join(root, f), tpl, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{Root: root, hosts: &hostConfig{ports: Ports{HTTP: []int{8000, 8001}, HTTPS: []int{8443, 8444}}}}
	for _, c := range []struct{ file, want string }{
		{"a.sub.html", "&#39;x&#39;&lt;y&gt;&amp;"},
		{"a.sub.svg", "&#39;x&#39;&lt;y&gt;&amp;"},
		{"a.sub.js", "'x'<y>&"},
		{"a.sub.css", "'x'<y>&"},
		{"a.sub.txt", "'x'<y>&"},
		{"plain.js", "{{GET[v]}}"},
	} {
		req := httptestRequest("http://web-platform.test:8000/" + c.file + "?v=%27x%27%3Cy%3E%26")
		resp := s.static("/"+c.file, req, &subContext{srv: s, req: req, scheme: "http"})
		if resp == nil {
			t.Fatalf("%s: not served", c.file)
		}
		if got := string(resp.body); got != c.want {
			t.Errorf("%s: body %q, want %q", c.file, got, c.want)
		}
	}
	if subFileEscape("x.sub.XHTML") != "html" || subFileEscape("x.sub.any.js") != "none" {
		t.Error("subFileEscape")
	}
}

func TestSplitPipes(t *testing.T) {
	got := splitPipes(`status(404)|header(Content-Type,text/plain;charset=a\,b)|sub|trickle(d1:10:r2)`)
	if len(got) != 4 || got[0][1] != "404" || got[1][2] != "text/plain;charset=a,b" || got[2][0] != "sub" || got[3][1] != "d1:10:r2" {
		t.Errorf("splitPipes = %q", got)
	}
}

func TestClassifyNames(t *testing.T) {
	_, _, tf, meta := nameFlags("foo-manual.https.html")
	if tf != "manual" || !hasFlag(meta, "https") {
		t.Errorf("nameFlags: %q %q", tf, meta)
	}
	if !inNonTestDir([]string{"dom", "resources", "x.html"}) || inNonTestDir([]string{"dom", "x.html"}) {
		t.Error("inNonTestDir")
	}
	if !refFileRe.MatchString("float-001-ref") || refFileRe.MatchString("prefix-test") {
		t.Error("refFileRe")
	}
	mi := scanMarkup(`<link rel="match" href="a-ref.html"><meta name=fuzzy content="0-1;0-2"><meta name="timeout" content="long"><script src="/resources/testharness.js"></script>`, "/x/y.html")
	if !mi.harness || len(mi.refs) != 1 || mi.refs[0].URL != "/x/a-ref.html" || !mi.long || len(mi.fuzzy) != 1 {
		t.Errorf("scanMarkup = %+v", mi)
	}
}

func httptestRequest(u string) *http.Request {
	return httptest.NewRequest("GET", u, nil)
}

func TestExpectedInversion(t *testing.T) {
	r := &Result{ID: "/x.html", Kind: KindTestharness, Status: "OK"}
	for i := 0; i < 20; i++ {
		st := "FAIL"
		if i == 3 {
			st = "PASS"
		}
		r.Subtests = append(r.Subtests, Subtest{Name: fmt.Sprint("t", i), Status: st})
	}
	e := expectedFor(r)
	if e == nil || !e.FailOthers || len(e.Pass) != 1 || e.Pass[0] != "t3" || len(e.Fail) != 0 {
		t.Fatalf("inverted entry = %+v", e)
	}
	f := e.expectFail()
	if f("t3") || !f("t0") || !f("new") {
		t.Fatal("expectFail wrong for inverted entry")
	}
	r.Subtests = r.Subtests[:2]
	e = expectedFor(r)
	if e == nil || e.FailOthers || len(e.Fail) != 2 {
		t.Fatalf("plain entry = %+v", e)
	}
	if f := e.expectFail(); !f("t0") || f("t5") {
		t.Fatal("expectFail wrong for plain entry")
	}
	var nilExp *Expected
	if nilExp.expectFail()("a") {
		t.Fatal("nil expectation expects failure")
	}
}
