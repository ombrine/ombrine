//go:build linux

package wpt

import (
	"path/filepath"
	"sort"
	"strings"
)

// Suites are the named test sets of cmd/wpt (-suite). Paths are relative
// to the WPT root and may contain glob patterns; a leading '-' excludes a
// path prefix (see Exclude).
var Suites = map[string][]string{
	"dom": {"dom", "domxpath"},
	// media-elements is excluded: no audio/video decoding, nearly every
	// test there runs into its (long) timeout.
	"html": {"html/semantics/forms", "html/semantics/scripting-1", "html/semantics/embedded-content", "html/dom", "html/syntax",
		"-html/semantics/embedded-content/media-elements"},
	"apis":  {"url", "urlpattern", "encoding", "console", "webidl"},
	"fetch": {"fetch/api/basic", "fetch/api/headers", "fetch/api/request", "fetch/api/response", "cors", "xhr"},
	"misc":  {"FileAPI", "streams", "compression", "WebCryptoAPI", "workers", "webmessaging"},
	"cssom": {"css/cssom", "css/css-syntax", "css/*/parsing"},
	"layout": {"css/CSS2", "css/css-flexbox", "css/css-grid", "css/css-backgrounds", "css/css-box", "css/css-text",
		"css/css-values", "svg"},
	"acid": {"acid"},
	// smoke is the small subset the env-gated Go test runs.
	"smoke": {"dom/nodes/Node-appendChild.html", "dom/nodes/Document-createElement.html", "dom/events/Event-constructors.any.js",
		"url/urlsearchparams-constructor.any.js", "encoding/textdecoder-labels.any.js", "console/console-is-a-namespace.any.js",
		"css/css-backgrounds/parsing/background-color-valid.html", "css/cssom/CSSStyleSheet-constructable.html",
		"fetch/api/headers/headers-basic.any.js", "css/CSS2/floats/float-no-content-beside-001.html",
		"css/css-flexbox/flexbox_direction-column.html"},
}

// SuiteOrder lists the full-run suites in order ("all").
var SuiteOrder = []string{"dom", "html", "apis", "fetch", "misc", "cssom", "layout", "acid"}

// ExpandPaths expands suite names ("all" = SuiteOrder) and glob patterns
// to existing paths. Names that are not suites are paths.
func ExpandPaths(root string, names []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if strings.HasPrefix(p, "-") {
			return
		}
		p = strings.Trim(filepath.ToSlash(p), "/")
		if seen[p] {
			return
		}
		if strings.ContainsAny(p, "*?[") {
			ms, _ := filepath.Glob(filepath.Join(root, filepath.FromSlash(p)))
			sort.Strings(ms)
			for _, m := range ms {
				rel, _ := filepath.Rel(root, m)
				if r := filepath.ToSlash(rel); !seen[r] {
					seen[r] = true
					out = append(out, r)
				}
			}
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, n := range names {
		switch {
		case n == "all":
			for _, s := range SuiteOrder {
				for _, p := range Suites[s] {
					add(p)
				}
			}
		case Suites[n] != nil:
			for _, p := range Suites[n] {
				add(p)
			}
		default:
			add(n)
		}
	}
	return out
}

// Excludes returns the "-prefix" exclusions of the named suites.
func Excludes(names []string) []string {
	var out []string
	for _, n := range names {
		ps := Suites[n]
		if n == "all" {
			for _, s := range SuiteOrder {
				ps = append(ps, Suites[s]...)
			}
		}
		for _, p := range ps {
			if strings.HasPrefix(p, "-") {
				out = append(out, "/"+strings.Trim(p[1:], "/"))
			}
		}
	}
	return out
}

// Excluded reports whether a test ID is under one of the prefixes.
func Excluded(id string, prefixes []string) bool {
	for _, p := range prefixes {
		if id == p || strings.HasPrefix(id, p+"/") {
			return true
		}
	}
	return false
}
