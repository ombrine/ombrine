//go:build linux

package wpt

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Test kinds.
const (
	KindTestharness = "testharness"
	KindReftest     = "reftest"
	KindCrash       = "crashtest"
)

// Ref is one reference of a reftest.
type Ref struct {
	URL      string `json:"url"` // absolute path, e.g. /css/x/ref.html
	Mismatch bool   `json:"mismatch,omitempty"`
}

// Test is one runnable test (one URL; variants are separate tests).
type Test struct {
	ID     string // URL path + query, e.g. /url/url-constructor.any.html?include=file
	Source string // source file relative to the root (slash separated)
	Kind   string
	Secure bool   // load over https
	Host   string // host name ("" = web-platform.test)
	Long   bool   // <meta name=timeout content=long> / META: timeout=long
	Refs   []Ref
	Fuzzy  []Fuzzy
	Skip   string // non-empty: not run, with this reason
	// Testdriver is set when the test loads /resources/testdriver.js
	// (needs automation: input, permissions, ...; see testdriver.go).
	Testdriver bool
}

// Dir returns the directory of the test ("dom/nodes").
func (t *Test) Dir() string {
	p := t.ID
	if i := strings.IndexByte(p, '?'); i >= 0 {
		p = p[:i]
	}
	return strings.TrimPrefix(path.Dir(p), "/")
}

var (
	rootNonTest = map[string]bool{"common": true}
	dirNonTest  = map[string]bool{"resources": true, "support": true, "tools": true}
	refFileRe   = regexp.MustCompile(`(^|[\-_])(not)?ref[0-9]*([\-_]|$)`)
)

func inNonTestDir(parts []string) bool {
	if len(parts) <= 1 {
		return true
	}
	if rootNonTest[parts[0]] {
		return true
	}
	for _, p := range parts[:len(parts)-1] {
		if dirNonTest[p] {
			return true
		}
	}
	dir := strings.Join(parts[:len(parts)-1], "/") + "/"
	for _, pre := range []string{"css21/archive/", "css/CSS2/archive/", "css/common/"} {
		if strings.HasPrefix(dir, pre) {
			return true
		}
	}
	return false
}

// nameFlags splits a file name like WPT's SourceFile: type flag after the
// last '-', meta flags are the dot-separated parts after it.
func nameFlags(filename string) (name, ext, typeFlag string, meta []string) {
	ext = filepath.Ext(filename)
	name = strings.TrimSuffix(filename, ext)
	if i := strings.LastIndexByte(name, '-'); i >= 0 {
		tm := strings.Split(name[i+1:], ".")
		typeFlag = tm[0]
		meta = tm[1:]
	} else {
		meta = strings.Split(name, ".")[1:]
	}
	return
}

func hasFlag(meta []string, f string) bool {
	for _, m := range meta {
		if m == f {
			return true
		}
	}
	return false
}

var (
	reScriptHarness = regexp.MustCompile(`(?is)<script[^>]*\ssrc\s*=\s*["']?[^"'\s>]*resources/testharness\.js`)
	reTestdriver    = regexp.MustCompile(`(?is)<script[^>]*\ssrc\s*=\s*["']?[^"'\s>]*resources/testdriver\.js`)
	reLinkTag       = regexp.MustCompile(`(?is)<(?:[a-z]+:)?link\b[^>]*>`)
	reMetaTag       = regexp.MustCompile(`(?is)<(?:[a-z]+:)?meta\b[^>]*>`)
	reAttr          = regexp.MustCompile(`(?is)([a-z:_-]+)\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>/]+))`)
)

func tagAttrs(tag string) map[string]string {
	m := map[string]string{}
	for _, a := range reAttr.FindAllStringSubmatch(tag, -1) {
		k := strings.ToLower(a[1])
		if i := strings.IndexByte(k, ':'); i >= 0 && k != "xlink:href" {
			k = k[i+1:]
		}
		if _, dup := m[k]; dup {
			continue
		}
		m[k] = a[2] + a[3] + a[4]
	}
	return m
}

func unescapeAttr(s string) string {
	return strings.NewReplacer("&amp;", "&", "&quot;", `"`, "&apos;", "'", "&lt;", "<", "&gt;", ">", "&#39;", "'").Replace(s)
}

// markupInfo is what discovery learns from a markup file.
type markupInfo struct {
	harness  bool
	driver   bool
	refs     []Ref
	long     bool
	variants []string
	fuzzy    []Fuzzy
}

func scanMarkup(src string, urlPath string) markupInfo {
	var mi markupInfo
	mi.harness = reScriptHarness.MatchString(src)
	mi.driver = reTestdriver.MatchString(src)
	for _, tag := range reLinkTag.FindAllString(src, 200) {
		a := tagAttrs(tag)
		rel := strings.ToLower(strings.TrimSpace(a["rel"]))
		if rel != "match" && rel != "mismatch" {
			continue
		}
		href := unescapeAttr(strings.TrimSpace(a["href"]))
		if href == "" {
			continue
		}
		mi.refs = append(mi.refs, Ref{URL: resolveRef(urlPath, href), Mismatch: rel == "mismatch"})
	}
	for _, tag := range reMetaTag.FindAllString(src, 200) {
		a := tagAttrs(tag)
		switch strings.ToLower(a["name"]) {
		case "timeout":
			if strings.TrimSpace(a["content"]) == "long" {
				mi.long = true
			}
		case "variant":
			mi.variants = append(mi.variants, unescapeAttr(a["content"]))
		case "fuzzy":
			if f, ok := parseFuzzy(unescapeAttr(a["content"]), urlPath); ok {
				mi.fuzzy = append(mi.fuzzy, f)
			}
		}
	}
	return mi
}

// resolveRef resolves a reference href against the test's URL path.
func resolveRef(base, href string) string {
	if i := strings.IndexAny(href, "?#"); i >= 0 && href[i] == '#' {
		href = href[:i]
	}
	if strings.HasPrefix(href, "/") {
		return path.Clean(href)
	}
	if strings.Contains(href, "://") {
		// http://{{host}}... style or absolute: keep the path part.
		if i := strings.Index(href[strings.Index(href, "://")+3:], "/"); i >= 0 {
			return path.Clean(href[strings.Index(href, "://")+3+i:])
		}
		return href
	}
	q := ""
	if i := strings.IndexByte(href, '?'); i >= 0 {
		href, q = href[:i], href[i:]
	}
	return path.Join(path.Dir(base), href) + q
}

// anyGlobalURL maps an .any.js test to the wrapper URL of a global.
var anyGlobalSuffix = map[string]string{
	"window":                 ".any.html",
	"dedicatedworker":        ".any.worker.html",
	"window-module":          ".any.window-module.html",
	"dedicatedworker-module": ".any.worker-module.html",
	"sharedworker":           ".any.sharedworker.html",
	"sharedworker-module":    ".any.sharedworker-module.html",
	"serviceworker":          ".any.serviceworker.html",
	"serviceworker-module":   ".any.serviceworker-module.html",
}

var anyGlobalSupported = map[string]bool{
	"window": true, "dedicatedworker": true, "window-module": true, "dedicatedworker-module": true,
}

// maxScan caps how much of a markup file discovery reads.
const maxScan = 2 << 20

// Discover lists the tests under the given paths (directories or files,
// relative to root, slash separated). Results are sorted by ID.
func Discover(root string, paths []string) ([]*Test, error) {
	var tests []*Test
	seen := map[string]bool{}
	add := func(t *Test) {
		if !seen[t.ID] {
			seen[t.ID] = true
			tests = append(tests, t)
		}
	}
	for _, p := range paths {
		p = strings.Trim(path.Clean("/"+filepath.ToSlash(p)), "/")
		base := filepath.Join(root, filepath.FromSlash(p))
		st, err := os.Stat(base)
		if err != nil {
			return nil, fmt.Errorf("wpt: %v", err)
		}
		if !st.IsDir() {
			for _, t := range classify(root, p) {
				add(t)
			}
			continue
		}
		err = filepath.WalkDir(base, func(fp string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			rel, _ := filepath.Rel(root, fp)
			rel = filepath.ToSlash(rel)
			if d.IsDir() {
				name := d.Name()
				if strings.HasPrefix(name, ".") || (rel != p && dirNonTest[name]) {
					return filepath.SkipDir
				}
				return nil
			}
			for _, t := range classify(root, rel) {
				add(t)
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(tests, func(i, j int) bool { return tests[i].ID < tests[j].ID })
	return tests, nil
}

// classify returns the tests a source file defines (none for support files).
func classify(root, rel string) []*Test {
	parts := strings.Split(rel, "/")
	filename := parts[len(parts)-1]
	if strings.HasPrefix(filename, ".") || strings.HasPrefix(filename, "MANIFEST") || filename == "META.yml" ||
		filename == "WEB_FEATURES.yml" || strings.HasSuffix(filename, ".headers") || strings.HasSuffix(filename, ".ini") ||
		inNonTestDir(parts) {
		return nil
	}
	name, ext, typeFlag, meta := nameFlags(filename)
	if typeFlag == "manual" || typeFlag == "visual" || typeFlag == "print" {
		return nil
	}
	urlPath := "/" + rel
	secure := hasFlag(meta, "https") || hasFlag(meta, "h2")
	host := ""
	if hasFlag(meta, "www") {
		host = "www." + BrowserHost
	}
	fp := filepath.Join(root, filepath.FromSlash(rel))
	dirParts := parts[:len(parts)-1]
	isCrashDir := false
	for _, d := range dirParts {
		if d == "crashtests" {
			isCrashDir = true
		}
		if d == "print" {
			return nil
		}
	}

	if ext == ".js" {
		switch {
		case hasFlag(meta, "any"):
			md, err := readScriptMeta(fp)
			if err != nil {
				return nil
			}
			globals := anyVariants(metaGlobal(md))
			variants := metaVariants(md)
			long := metaLong(md)
			driver := metaDriver(md)
			var out []*Test
			stem := strings.Replace(urlPath, ".any.", ".", 1) // foo.any.js -> foo.js
			names := make([]string, 0, len(globals))
			for g := range globals {
				names = append(names, g)
			}
			sort.Strings(names)
			for _, g := range names {
				suf, ok := anyGlobalSuffix[g]
				if !ok {
					continue // jsshell, shadowrealm: not browser globals we run
				}
				u := strings.TrimSuffix(stem, ".js") + suf
				gsecure := secure || strings.HasPrefix(g, "serviceworker")
				for _, v := range variants {
					t := &Test{ID: u + v, Source: rel, Kind: KindTestharness, Secure: gsecure, Host: host, Long: long, Testdriver: driver}
					if !anyGlobalSupported[g] {
						t.Skip = "global " + g + " not supported by the runner"
					}
					out = append(out, t)
				}
			}
			return out
		case hasFlag(meta, "window") || hasFlag(meta, "worker"):
			md, err := readScriptMeta(fp)
			if err != nil {
				return nil
			}
			suf := ".window.html"
			if hasFlag(meta, "worker") {
				suf = ".worker.html"
			}
			if hasFlag(meta, "worker") && hasFlag(meta, "window") {
				return nil
			}
			u := strings.TrimSuffix(urlPath, ".js")
			u = strings.TrimSuffix(strings.TrimSuffix(u, ".window"), ".worker") + suf
			var out []*Test
			for _, v := range metaVariants(md) {
				out = append(out, &Test{ID: u + v, Source: rel, Kind: KindTestharness, Secure: secure, Host: host, Long: metaLong(md), Testdriver: metaDriver(md)})
			}
			return out
		}
		return nil
	}

	switch strings.ToLower(ext) {
	case ".html", ".htm", ".xhtml", ".xht", ".xml", ".svg":
	default:
		return nil
	}
	if strings.Contains(urlPath, "/reference/") || refFileRe.MatchString(name) {
		return nil
	}
	f, err := os.Open(fp)
	if err != nil {
		return nil
	}
	b, _ := io.ReadAll(io.LimitReader(f, maxScan))
	f.Close()
	mi := scanMarkup(string(b), urlPath)
	variants := mi.variants
	if len(variants) == 0 {
		variants = []string{""}
	}
	var out []*Test
	for _, v := range variants {
		t := &Test{ID: urlPath + v, Source: rel, Secure: secure, Host: host, Long: mi.long, Testdriver: mi.driver}
		switch {
		case typeFlag == "crash" || isCrashDir:
			t.Kind = KindCrash
		case mi.harness:
			t.Kind = KindTestharness
		case len(mi.refs) > 0:
			t.Kind = KindReftest
			t.Refs = mi.refs
			t.Fuzzy = mi.fuzzy
		default:
			return nil
		}
		out = append(out, t)
	}
	return out
}

func metaVariants(md []metaItem) []string {
	var v []string
	for _, m := range md {
		if m.key == "variant" {
			v = append(v, strings.TrimSpace(m.value))
		}
	}
	if len(v) == 0 {
		v = []string{""}
	}
	return v
}

func metaLong(md []metaItem) bool {
	for _, m := range md {
		if m.key == "timeout" && strings.TrimSpace(m.value) == "long" {
			return true
		}
	}
	return false
}

func metaDriver(md []metaItem) bool {
	for _, m := range md {
		if m.key == "script" && strings.Contains(m.value, "resources/testdriver.js") {
			return true
		}
	}
	return false
}
