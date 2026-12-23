//go:build linux

package wpt

import (
	"bufio"
	"net/http"
	"os"
	"regexp"
	"strings"
)

// metaRe matches "// META: key=value" lines at the top of .js tests.
var metaRe = regexp.MustCompile(`^//\s*META:\s*(\w*)=(.*)$`)

type metaItem struct{ key, value string }

// readScriptMeta returns the leading META lines of a .js test file.
func readScriptMeta(fp string) ([]metaItem, error) {
	f, err := os.Open(fp)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []metaItem
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() && len(out) < 200 {
		m := metaRe.FindStringSubmatch(strings.TrimRight(sc.Text(), "\r"))
		if m == nil {
			break
		}
		out = append(out, metaItem{m[1], m[2]})
	}
	return out, nil
}

// anyVariants returns the globals a META global= value selects (WPT
// manifest parse_variants). Default: window + dedicatedworker.
func anyVariants(value string) map[string]bool {
	out := map[string]bool{}
	if strings.TrimSpace(value) == "" {
		out["window"], out["dedicatedworker"] = true, true
		return out
	}
	for _, it := range strings.Split(value, ",") {
		switch it = strings.TrimSpace(it); it {
		case "worker":
			out["dedicatedworker"], out["sharedworker"], out["serviceworker"] = true, true, true
		case "shadowrealm":
			for _, g := range []string{"shadowrealm-in-window", "shadowrealm-in-shadowrealm", "shadowrealm-in-dedicatedworker",
				"shadowrealm-in-sharedworker", "shadowrealm-in-serviceworker", "shadowrealm-in-audioworklet"} {
				out[g] = true
			}
		case "window", "window-module", "serviceworker", "serviceworker-module", "sharedworker", "sharedworker-module",
			"dedicatedworker", "dedicatedworker-module", "worker-module", "jsshell",
			"shadowrealm-in-window", "shadowrealm-in-shadowrealm", "shadowrealm-in-dedicatedworker",
			"shadowrealm-in-sharedworker", "shadowrealm-in-serviceworker", "shadowrealm-in-audioworklet":
			out[it] = true
		}
	}
	return out
}

func metaGlobal(meta []metaItem) string {
	for _, m := range meta {
		if m.key == "global" {
			return m.value
		}
	}
	return ""
}

type wrapperKind struct {
	suffix  string // requested path suffix
	src     string // source file suffix on disk
	global  string // required global ("" = none)
	res     string // resource path suffix loaded by the wrapper
	isJS    bool
	module  bool
	tmpl    string
	workerJ bool // worker script wrapper
}

const anyHTMLTmpl = `<!doctype html>
<meta charset=utf-8>
%meta%
<script>
self.GLOBAL = {
  isWindow: function() { return true; },
  isWorker: function() { return false; },
  isShadowRealm: function() { return false; },
};
</script>
<script src="/resources/testharness.js"></script>
<script src="/resources/testharnessreport.js"></script>
%script%
<div id=log></div>
<script src="%path%"></script>
`

const windowModuleTmpl = `<!doctype html>
<meta charset=utf-8>
%meta%
<script src="/resources/testharness.js"></script>
<script src="/resources/testharnessreport.js"></script>
%script%
<div id=log></div>
<script type=module src="%path%"></script>
`

const workerHTMLTmpl = `<!doctype html>
<meta charset=utf-8>
%meta%
<script src="/resources/testharness.js"></script>
<script src="/resources/testharnessreport.js"></script>
<div id=log></div>
<script>
fetch_tests_from_worker(new Worker("%path%%query%"));
</script>
`

const workerModuleHTMLTmpl = `<!doctype html>
<meta charset=utf-8>
%meta%
<script src="/resources/testharness.js"></script>
<script src="/resources/testharnessreport.js"></script>
<div id=log></div>
<script>
fetch_tests_from_worker(new Worker("%path%%query%", { type: "module" }));
</script>
`

const windowHTMLTmpl = `<!doctype html>
<meta charset=utf-8>
%meta%
<script src="/resources/testharness.js"></script>
<script src="/resources/testharnessreport.js"></script>
%script%
<div id=log></div>
<script src="%path%"></script>
`

const classicWorkerTmpl = `%meta%
self.GLOBAL = {
  isWindow: function() { return false; },
  isWorker: function() { return true; },
  isShadowRealm: function() { return false; },
};
importScripts("/resources/testharness.js");
%script%
importScripts("%path%");
done();
`

const moduleWorkerTmpl = `%meta%
self.GLOBAL = {
  isWindow: function() { return false; },
  isWorker: function() { return true; },
  isShadowRealm: function() { return false; },
};
import "/resources/testharness.js";
%script%
import "%path%";
done();
`

var wrapperKinds = []wrapperKind{
	{suffix: ".any.html", src: ".any.js", global: "window", res: ".any.js", tmpl: anyHTMLTmpl},
	{suffix: ".any.window-module.html", src: ".any.js", global: "window-module", res: ".any.js", tmpl: windowModuleTmpl},
	{suffix: ".any.worker.html", src: ".any.js", global: "dedicatedworker", res: ".any.worker.js", tmpl: workerHTMLTmpl},
	{suffix: ".any.worker-module.html", src: ".any.js", global: "dedicatedworker-module", res: ".any.worker-module.js", tmpl: workerModuleHTMLTmpl},
	{suffix: ".any.worker.js", src: ".any.js", res: ".any.js", isJS: true, tmpl: classicWorkerTmpl, workerJ: true},
	{suffix: ".any.worker-module.js", src: ".any.js", res: ".any.js", isJS: true, module: true, tmpl: moduleWorkerTmpl, workerJ: true},
	{suffix: ".window.html", src: ".window.js", res: ".window.js", tmpl: windowHTMLTmpl},
	{suffix: ".worker.html", src: ".worker.js", res: ".worker.js", tmpl: workerHTMLTmpl},
}

// wrapper generates a test wrapper document or worker script for a
// path that does not exist on disk.
func (s *Server) wrapper(clean string, r *http.Request) (*response, bool) {
	for _, k := range wrapperKinds {
		if !strings.HasSuffix(clean, k.suffix) {
			continue
		}
		if fp, ok := s.resolve(clean); ok {
			if _, err := os.Stat(fp); err == nil {
				return nil, false // a real file wins
			}
		}
		base := strings.TrimSuffix(clean, k.suffix)
		srcPath, ok := s.resolve(base + k.src)
		if !ok {
			return nil, false
		}
		meta, err := readScriptMeta(srcPath)
		if err != nil {
			return nil, false
		}
		if k.global != "" && !anyVariants(metaGlobal(meta))[k.global] {
			return &response{status: 404, body: []byte("This test cannot be loaded in " + k.global + " mode")}, true
		}
		var metaS, scriptS []string
		for _, m := range meta {
			if k.workerJ {
				switch m.key {
				case "script":
					a := strings.ReplaceAll(strings.ReplaceAll(m.value, `\`, `\\`), `"`, `\"`)
					if k.module {
						scriptS = append(scriptS, `import "`+a+`";`)
					} else {
						scriptS = append(scriptS, `importScripts("`+a+`")`)
					}
				case "title":
					a := strings.ReplaceAll(strings.ReplaceAll(m.value, `\`, `\\`), `"`, `\"`)
					scriptS = append(scriptS, `self.META_TITLE = "`+a+`";`)
				}
				continue
			}
			switch m.key {
			case "timeout":
				if m.value == "long" {
					metaS = append(metaS, `<meta name="timeout" content="long">`)
				}
			case "title":
				metaS = append(metaS, "<title>"+strings.ReplaceAll(strings.ReplaceAll(m.value, "&", "&amp;"), "<", "&lt;")+"</title>")
			case "script":
				scriptS = append(scriptS, `<script src="`+strings.ReplaceAll(strings.ReplaceAll(m.value, "&", "&amp;"), `"`, "&quot;")+`"></script>`)
			}
		}
		q := ""
		if r.URL.RawQuery != "" {
			q = "?" + r.URL.RawQuery
		}
		body := strings.NewReplacer("%meta%", strings.Join(metaS, "\n"), "%script%", strings.Join(scriptS, "\n"),
			"%path%", base+k.res, "%query%", q).Replace(k.tmpl)
		resp := &response{status: 200, body: []byte(body)}
		if k.isJS {
			resp.set("Content-Type", "text/javascript")
		} else {
			resp.set("Content-Type", "text/html")
		}
		for _, hd := range s.loadHeaders(srcPath, &subContext{srv: s, req: r}) {
			resp.set(hd[0], hd[1]) // WrapperHandler: response.headers.set
		}
		return resp, true
	}
	return nil, false
}
