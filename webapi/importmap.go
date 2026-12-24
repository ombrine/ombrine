package webapi

import (
	"encoding/json"
	"fmt"
	"net/url"
	"sort"
	"strings"

	"browser/netload"
)

// Import maps (<script type="importmap">): bare module specifiers such as
// "react" or "lodash/fp" map to URLs. Maps registered later only add
// entries that do not exist yet (the merge rule of the HTML standard), and
// scopes apply to modules whose URL starts with the scope prefix.

const (
	maxImportMapBytes   = 1 << 20
	maxImportMapEntries = 10000
)

type importMap struct {
	imports map[string]string // specifier key -> absolute URL
	scopes  map[string]map[string]string
	// integrity maps module URLs to integrity metadata (the import
	// map's "integrity" section): module graph fetches and
	// modulepreloads without an integrity attribute use it (sri.go)
	integrity map[string]string
	entries   int
}

// AddImportMap registers the JSON text of an inline import map script;
// base is the URL that relative addresses in it resolve against (the
// document's base URL). Invalid maps are reported to the console.
func (w *Window) AddImportMap(src string, base *url.URL) error {
	err := w.addImportMap(src, base)
	if err != nil {
		w.consoleOut("error", "Failed to parse import map: "+err.Error())
	}
	return err
}

func (w *Window) addImportMap(src string, base *url.URL) error {
	if len(src) > maxImportMapBytes {
		return fmt.Errorf("import map too large")
	}
	var raw struct {
		Imports   map[string]any            `json:"imports"`
		Scopes    map[string]map[string]any `json:"scopes"`
		Integrity map[string]any            `json:"integrity"`
	}
	if err := json.Unmarshal([]byte(src), &raw); err != nil {
		return err
	}
	if base == nil {
		base = w.baseURL()
	}
	if w.imports == nil {
		w.imports = &importMap{imports: map[string]string{}, scopes: map[string]map[string]string{}}
	}
	im := w.imports
	add := func(dst map[string]string, specs map[string]any) {
		for k, v := range specs {
			if im.entries >= maxImportMapEntries {
				return
			}
			s, ok := v.(string)
			if !ok || k == "" {
				continue
			}
			key := k
			if u, ok := urlLikeSpecifier(k, base); ok {
				key = u
			}
			u, ok := urlLikeSpecifier(s, base)
			if !ok {
				w.consoleOut("warn", "Ignored an import map value of "+k+": "+s+" is not a valid URL")
				continue
			}
			if strings.HasSuffix(key, "/") && !strings.HasSuffix(u, "/") {
				continue
			}
			if _, exists := dst[key]; exists {
				continue // earlier maps win
			}
			dst[key] = u
			im.entries++
		}
	}
	add(im.imports, raw.Imports)
	w.addImportMapIntegrity(raw.Integrity, base)
	for prefix, specs := range raw.Scopes {
		pu, err := netload.Resolve(base, prefix)
		if err != nil {
			continue
		}
		sc := im.scopes[pu.String()]
		if sc == nil {
			sc = map[string]string{}
			im.scopes[pu.String()] = sc
		}
		add(sc, specs)
	}
	return nil
}

// urlLikeSpecifier parses spec as a URL-like module specifier: an absolute
// URL or a path starting with "/", "./" or "../".
func urlLikeSpecifier(spec string, base *url.URL) (string, bool) {
	if strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "./") || strings.HasPrefix(spec, "../") {
		u, err := netload.Resolve(base, spec)
		if err != nil {
			return "", false
		}
		return u.String(), true
	}
	if u, err := netload.ParseURL(spec); err == nil && u.Scheme != "" && u.IsAbs() {
		return u.String(), true
	}
	return "", false
}

// resolveImport applies the import map to spec (normalized: a URL for
// URL-like specifiers, else the bare specifier). referrer is the URL of
// the importing module.
func (im *importMap) resolve(spec, referrer string) (string, bool) {
	if im == nil {
		return "", false
	}
	if len(im.scopes) > 0 && referrer != "" {
		prefixes := make([]string, 0, len(im.scopes))
		for p := range im.scopes {
			prefixes = append(prefixes, p)
		}
		sort.Slice(prefixes, func(i, j int) bool { return len(prefixes[i]) > len(prefixes[j]) })
		for _, p := range prefixes {
			if referrer == p || strings.HasSuffix(p, "/") && strings.HasPrefix(referrer, p) {
				if u, ok := lookupSpecifier(im.scopes[p], spec); ok {
					return u, true
				}
			}
		}
	}
	return lookupSpecifier(im.imports, spec)
}

// lookupSpecifier finds an exact match, else the longest "prefix/" key.
func lookupSpecifier(m map[string]string, spec string) (string, bool) {
	if u, ok := m[spec]; ok {
		return u, true
	}
	best := ""
	for k := range m {
		if strings.HasSuffix(k, "/") && strings.HasPrefix(spec, k) && len(k) > len(best) {
			best = k
		}
	}
	if best == "" {
		return "", false
	}
	return m[best] + spec[len(best):], true
}
