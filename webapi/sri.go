package webapi

import (
	"net/url"

	"browser/internal/csp"
)

// Subresource Integrity in webapi: fetch()'s integrity option, the
// import map's "integrity" section and the script fetches webapi makes
// itself (module graphs, script elements run by webapi). The parser and
// the check are csp.CheckIntegrity; the engine checks the elements it
// fetches (engine/sri.go).

// addImportMapIntegrity merges an import map's "integrity" section
// (HTML "sort and normalize integrity"): keys are URL-like specifiers
// resolved against base, values strings; an entry already present from
// an earlier map wins.
func (w *Window) addImportMapIntegrity(raw map[string]any, base *url.URL) {
	if len(raw) == 0 || w.imports == nil {
		return
	}
	im := w.imports
	for k, v := range raw {
		if im.entries >= maxImportMapEntries {
			return
		}
		u, ok := urlLikeSpecifier(k, base)
		if !ok {
			w.consoleOut("warn", "Ignored an import map integrity key "+k+": it is not a valid URL-like module specifier")
			continue
		}
		s, ok := v.(string)
		if !ok {
			w.consoleOut("warn", "Ignored an import map integrity value of "+k+": it is not a string")
			continue
		}
		if im.integrity == nil {
			im.integrity = map[string]string{}
		}
		if _, exists := im.integrity[u]; exists {
			continue
		}
		im.integrity[u] = s
		im.entries++
	}
}

// ModuleIntegrity returns the integrity metadata the window's import
// maps give module URL u (HTML "resolve a module integrity metadata"),
// "" if none.
func (w *Window) ModuleIntegrity(u string) string {
	if w.imports == nil {
		return ""
	}
	return w.imports.integrity[u]
}

// errIntegrity is the error of a resource an SRI check blocked (the
// console message is logged separately).
type errIntegrity struct{ msg string }

func (e *errIntegrity) Error() string { return e.msg }

// checkIntegrity runs the SRI check of a fetched body for webapi's own
// fetches; it may run on any goroutine. log receives the console errors
// (parse errors and the failure); a non-nil error means blocked.
func checkIntegrity(integrity string, body []byte, eligible bool, u *url.URL, log func(string)) error {
	if integrity == "" {
		return nil
	}
	r := csp.CheckIntegrity(integrity, body, eligible, redactForConsole(u))
	if log != nil {
		for _, m := range r.Warnings {
			log(m)
		}
	}
	if r.OK {
		return nil
	}
	return &errIntegrity{msg: r.Error}
}
