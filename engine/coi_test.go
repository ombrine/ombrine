package engine

import (
	"strings"
	"testing"
)

// Cross-origin isolation end to end (coi.go): the two loopback test
// servers are secure contexts (127.0.0.1), A and B are cross-origin and
// same-site.

var coiIsoHdr = map[string]string{"Cross-Origin-Opener-Policy": "same-origin", "Cross-Origin-Embedder-Policy": "require-corp"}

func coiHdr(kv ...string) map[string]string {
	m := map[string]string{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func coiMerge(a, b map[string]string) map[string]string {
	m := map[string]string{}
	for k, v := range a {
		m[k] = v
	}
	for k, v := range b {
		m[k] = v
	}
	return m
}

const coiLogIso = `<script>console.log('coi ' + crossOriginIsolated)</script>`

func TestCOIIsolatedPage(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/iso":   {hdr: coiIsoHdr, body: coiLogIso},
		"A/cl":    {hdr: coiHdr("Cross-Origin-Opener-Policy", "same-origin", "Cross-Origin-Embedder-Policy", "credentialless"), body: coiLogIso},
		"A/coop":  {hdr: coiHdr("Cross-Origin-Opener-Policy", "same-origin"), body: coiLogIso},
		"A/coep":  {hdr: coiHdr("Cross-Origin-Embedder-Policy", "require-corp"), body: coiLogIso},
		"A/plain": {body: coiLogIso},
		"A/ppoff": {hdr: coiMerge(coiIsoHdr, coiHdr("Permissions-Policy", "cross-origin-isolated=()")), body: coiLogIso},
	})
	for path, want := range map[string]string{"/iso": "coi true", "/cl": "coi true", "/coop": "coi false", "/coep": "coi false",
		"/plain": "coi false", "/ppoff": "coi false"} {
		tp := newWebPage(t)
		tp.load(sites.A.URL + path)
		if !reWait(tp, want) {
			t.Errorf("%s: want %q; logs %q", path, want, tp.logs.get(""))
		}
		iso := false
		tp.do(func(d *Doc) { iso = d.ds.p.coiTopIsolated() })
		if iso != (want == "coi true") {
			t.Errorf("%s: coiTopIsolated %v", path, iso)
		}
	}
}

// CORP is enforced on no-cors subresources also without COEP; COEP
// require-corp needs CORP on cross-origin no-cors responses.
func TestCOIImagesAndScripts(t *testing.T) {
	page := `<img id=a src="{B}/plain.png" onload="console.log('plain load')" onerror="console.log('plain error')">
<img src="{B}/corp.png" onload="console.log('corp load')" onerror="console.log('corp error')">
<img src="{B}/so.png" onload="console.log('so load')" onerror="console.log('so error')">
<img src="{A}/so.png" onload="console.log('own load')" onerror="console.log('own error')">
<script src="{B}/s.js" onload="console.log('script load')" onerror="console.log('script error')"></script>`
	routes := map[string]reRoute{
		"A/plain":     {body: page},
		"A/iso":       {hdr: coiIsoHdr, body: page},
		"B/plain.png": {png: true},
		"B/corp.png":  {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"B/so.png":    {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "same-origin")},
		"A/so.png":    {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "same-origin")},
		"B/s.js":      {ct: "text/javascript", body: `1`},
	}
	sites := newReSites(t, routes)
	check := func(path string, want ...string) {
		t.Helper()
		tp := newWebPage(t)
		tp.load(sites.A.URL + path)
		for _, w := range want {
			if !reWait(tp, w) {
				t.Errorf("%s: missing %q; logs %q", path, w, tp.logs.get(""))
			}
		}
	}
	// without COEP: only CORP same-origin from another origin is blocked
	check("/plain", "plain load", "corp load", "so error", "own load", "script load")
	// require-corp: the cross-origin image and script without CORP fail
	check("/iso", "plain error", "corp load", "so error", "own load", "script error")
}

// Under COEP credentialless, cross-origin no-cors requests carry no
// cookies (and need no CORP); same-origin ones keep them.
func TestCOICredentialless(t *testing.T) {
	page := `<img src="{B}/x.png" onload="console.log('b load')" onerror="console.log('b error')">
<img src="{A}/x.png" onload="console.log('a load')" onerror="console.log('a error')">`
	sites := newReSites(t, map[string]reRoute{
		"A/set":   {hdr: coiHdr("Set-Cookie", "c=1; Path=/"), body: `set`},
		"A/cl":    {hdr: coiHdr("Cross-Origin-Embedder-Policy", "credentialless"), body: page},
		"A/rc":    {hdr: coiHdr("Cross-Origin-Embedder-Policy", "require-corp"), body: page},
		"B/x.png": {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"A/x.png": {png: true},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/set") // cookies are per host, not per port: B gets it too
	tp.load(sites.A.URL + "/cl")
	if !reWait(tp, "b load") || !reWait(tp, "a load") {
		t.Fatalf("logs %q", tp.logs.get(""))
	}
	if r := sites.seen("B", "GET", "/x.png"); len(r) == 0 || r[0].hdr.Get("Cookie") != "" {
		t.Errorf("credentialless cross-origin request: %v", r)
	}
	if r := sites.seen("A", "GET", "/x.png"); len(r) == 0 || r[0].hdr.Get("Cookie") == "" {
		t.Errorf("credentialless same-origin request lost its cookie: %v", r)
	}
	tp.load(sites.A.URL + "/rc")
	if !reWait(tp, "b load") {
		t.Fatalf("logs %q", tp.logs.get(""))
	}
	if r := sites.seen("B", "GET", "/x.png"); len(r) < 2 || r[len(r)-1].hdr.Get("Cookie") == "" {
		t.Errorf("require-corp cross-origin request lost its cookie: %v", r)
	}
}

// Frames under COEP require-corp need a compatible COEP (and CORP when
// cross-origin); a frame's crossOriginIsolated also needs the
// Permissions-Policy feature cross-origin-isolated (default 'self').
func TestCOIFrames(t *testing.T) {
	frameCOEP := coiHdr("Cross-Origin-Embedder-Policy", "require-corp")
	frameCOEPCORP := coiHdr("Cross-Origin-Embedder-Policy", "require-corp", "Cross-Origin-Resource-Policy", "cross-origin")
	frameBody := func(tag string) string {
		return `<script>console.log('` + tag + ` ran ' + crossOriginIsolated)</script>`
	}
	sites := newReSites(t, map[string]reRoute{
		"A/top": {hdr: coiIsoHdr, body: `<iframe src="{B}/nocoep"></iframe><iframe src="{B}/nocorp"></iframe>
<iframe src="{B}/ok"></iframe><iframe src="{B}/ok2" allow="cross-origin-isolated"></iframe>
<iframe src="{A}/same"></iframe><iframe srcdoc="<script>console.log('srcdoc ran ' + crossOriginIsolated)</script>"></iframe>`},
		"B/nocoep": {hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin"), body: frameBody("nocoep")},
		"B/nocorp": {hdr: frameCOEP, body: frameBody("nocorp")},
		"B/ok":     {hdr: frameCOEPCORP, body: frameBody("ok")},
		"B/ok2":    {hdr: frameCOEPCORP, body: frameBody("ok2")},
		"A/same":   {hdr: frameCOEP, body: frameBody("same")},
		"A/ppoff": {hdr: coiMerge(coiIsoHdr, coiHdr("Permissions-Policy", "cross-origin-isolated=(self)")),
			body: `<iframe src="{A}/same"></iframe><iframe src="{B}/ok2" allow="cross-origin-isolated"></iframe>`},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/top")
	for _, w := range []string{"ok ran false", "ok2 ran true", "same ran true", "srcdoc ran true"} {
		if !reWait(tp, w) {
			t.Errorf("missing %q; logs %q", w, tp.logs.get(""))
		}
	}
	tp.settle()
	for _, l := range tp.logs.get("log ") {
		if strings.HasPrefix(l, "nocoep ran") || strings.HasPrefix(l, "nocorp ran") {
			t.Errorf("blocked frame ran: %q", l)
		}
	}
	if !tp.hasLog("does not set a compatible one") || !tp.hasLog("ERR_BLOCKED_BY_RESPONSE") {
		t.Errorf("console: %q", tp.logs.get(""))
	}
	// the top's header restricts what it may delegate: (self) keeps the
	// same-origin frame, refuses the cross-origin one despite allow=
	tp2 := newWebPage(t)
	tp2.load(sites.A.URL + "/ppoff")
	for _, w := range []string{"same ran true", "ok2 ran false"} {
		if !reWait(tp2, w) {
			t.Errorf("ppoff: missing %q; logs %q", w, tp2.logs.get(""))
		}
	}
}

// Dedicated workers of an isolated page are isolated (data: URL
// workers are not); a worker without COEP fails to load.
func TestCOIWorkers(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/top": {hdr: coiIsoHdr, body: `<script>
function w(u, tag) { var x = new Worker(u); x.onmessage = function(e) { console.log(tag + ' ' + e.data) }; x.onerror = function() { console.log(tag + ' error') } }
w('/w.js', 'http'); w("data:text/javascript,postMessage(String(crossOriginIsolated))", 'data'); w('/plain.js', 'plain');
w(URL.createObjectURL(new Blob(["postMessage(String(crossOriginIsolated))"], {type: "text/javascript"})), 'blob');
</script>`},
		"A/w.js":     {ct: "text/javascript", hdr: coiHdr("Cross-Origin-Embedder-Policy", "require-corp"), body: `postMessage(String(crossOriginIsolated))`},
		"A/plain.js": {ct: "text/javascript", body: `postMessage(String(crossOriginIsolated))`},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/top")
	for _, w := range []string{"http true", "data false", "plain error", "blob true"} {
		if !reWait(tp, w) {
			t.Errorf("missing %q; logs %q", w, tp.logs.get(""))
		}
	}
}

// COOP same-origin with COEP (same-origin-plus-COEP) and COOP
// same-origin without it are different browsing context groups: the
// opener is severed even for a same-origin popup.
func TestCOIPopupSameOriginPlusCOEP(t *testing.T) {
	opener := strings.Replace(popOpener, "{B}/popup", "{A}/iso", 1)
	sites := newReSites(t, map[string]reRoute{
		"A/opener-coop": {hdr: coiHdr("Cross-Origin-Opener-Policy", "same-origin"), body: opener},
		"A/opener-iso":  {hdr: coiIsoHdr, body: opener},
		"A/iso":         {hdr: coiIsoHdr, body: `<script>console.log('popup opener ' + (window.opener !== null) + ' ' + crossOriginIsolated)</script>`},
	})
	h := newPopupHarness(t)
	h.opener.load(sites.A.URL + "/opener-coop")
	popEval(h.opener, `name = '_blank'`)
	h.opener.click("b")
	pp, _ := h.popup()
	popWait(t, pp, "popup opener false true")
	popEval(h.opener, `console.log('closed ' + w.closed)`)
	popWait(t, h.opener, "closed true")

	h2 := newPopupHarness(t)
	h2.opener.load(sites.A.URL + "/opener-iso")
	popEval(h2.opener, `name = '_blank'`)
	h2.opener.click("b")
	pp2, _ := h2.popup()
	popWait(t, pp2, "popup opener true true")
	popEval(h2.opener, `console.log('closed ' + w.closed)`)
	popWait(t, h2.opener, "closed false")
}

// A redirect response whose own Cross-Origin-Resource-Policy refuses the
// requester (explicit CORP: same-origin, or missing CORP under COEP
// require-corp) is blocked before the redirect target is fetched.
func TestCOICORPRedirectBlocked(t *testing.T) {
	page := `<img src="{B}/redir-so" onload="console.log('so load')" onerror="console.log('so error')">
<img src="{B}/redir-nocorp" onload="console.log('nocorp load')" onerror="console.log('nocorp error')">
<img src="{B}/redir-corp" onload="console.log('corp load')" onerror="console.log('corp error')">
<img src="{A}/redir-to-b" onload="console.log('a2b load')" onerror="console.log('a2b error')">`
	sites := newReSites(t, map[string]reRoute{
		"A/plain":      {body: page},
		"A/iso":        {hdr: coiIsoHdr, body: page},
		"A/ok-so.png":  {png: true},
		"A/redir-to-b": {status: 302, hdr: coiHdr("Location", "{B}/corp-a2b.png")},
		"B/redir-so": {
			status: 302,
			hdr:    coiHdr("Location", "{A}/ok-so.png", "Cross-Origin-Resource-Policy", "same-origin"),
		},
		"B/redir-nocorp": {
			status: 302,
			hdr:    coiHdr("Location", "{B}/corp-nocorp.png"),
		},
		"B/redir-corp": {
			status: 302,
			hdr:    coiHdr("Location", "{B}/corp-ok.png", "Cross-Origin-Resource-Policy", "cross-origin"),
		},
		"B/corp-nocorp.png": {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"B/corp-ok.png":     {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"B/corp-a2b.png":    {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
	})
	// Without COEP: explicit CORP: same-origin on the redirect from B blocks
	// before following to A/ok-so.png; missing CORP on B/redir-nocorp is allowed.
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/plain")
	for _, w := range []string{"so error", "nocorp load", "corp load", "a2b load"} {
		if !reWait(tp, w) {
			t.Errorf("plain: missing %q; logs %q", w, tp.logs.get(""))
		}
	}
	if r := sites.seen("A", "GET", "/ok-so.png"); len(r) != 0 {
		t.Errorf("plain: redirected target /ok-so.png fetched %d times despite CORP: same-origin on redirect", len(r))
	}

	// With COEP require-corp: both B/redir-so and B/redir-nocorp fail before
	// contacting their redirect targets; B/redir-corp and A/redir-to-b succeed.
	sites2 := newReSites(t, map[string]reRoute{
		"A/iso":             {hdr: coiIsoHdr, body: page},
		"A/ok-so.png":       {png: true},
		"A/redir-to-b":      {status: 302, hdr: coiHdr("Location", "{B}/corp-a2b.png")},
		"B/redir-so":        {status: 302, hdr: coiHdr("Location", "{A}/ok-so.png", "Cross-Origin-Resource-Policy", "same-origin")},
		"B/redir-nocorp":    {status: 302, hdr: coiHdr("Location", "{B}/corp-nocorp.png")},
		"B/redir-corp":      {status: 302, hdr: coiHdr("Location", "{B}/corp-ok.png", "Cross-Origin-Resource-Policy", "cross-origin")},
		"B/corp-nocorp.png": {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"B/corp-ok.png":     {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
		"B/corp-a2b.png":    {png: true, hdr: coiHdr("Cross-Origin-Resource-Policy", "cross-origin")},
	})
	tp2 := newWebPage(t)
	tp2.load(sites2.A.URL + "/iso")
	for _, w := range []string{"so error", "nocorp error", "corp load", "a2b load"} {
		if !reWait(tp2, w) {
			t.Errorf("iso: missing %q; logs %q", w, tp2.logs.get(""))
		}
	}
	if r := sites2.seen("A", "GET", "/ok-so.png"); len(r) != 0 {
		t.Errorf("iso: /ok-so.png fetched %d times", len(r))
	}
	if r := sites2.seen("B", "GET", "/corp-nocorp.png"); len(r) != 0 {
		t.Errorf("iso: /corp-nocorp.png fetched %d times despite COEP require-corp blocking the redirect", len(r))
	}
}

// Under COEP credentialless, a same-origin request that redirects cross-origin
// and then back to the same origin (A -> B -> A) stays uncredentialed on the
// final hop back to A (Fetch redirect-tainted credentials).
func TestCOICredentiallessRedirectTainted(t *testing.T) {
	sites := newReSites(t, map[string]reRoute{
		"A/set": {hdr: coiHdr("Set-Cookie", "c=1; Path=/"), body: `set`},
		"A/cl": {
			hdr: coiHdr("Cross-Origin-Embedder-Policy", "credentialless"),
			body: `<img src="{A}/bounce" onload="console.log('bounce load')" onerror="console.log('bounce error')">
<img src="{A}/direct.png" onload="console.log('direct load')" onerror="console.log('direct error')">`,
		},
		"A/bounce":     {status: 302, hdr: coiHdr("Location", "{B}/back")},
		"B/back":       {status: 302, hdr: coiHdr("Location", "{A}/final.png")},
		"A/final.png":  {png: true},
		"A/direct.png": {png: true},
	})
	tp := newWebPage(t)
	tp.load(sites.A.URL + "/set")
	tp.load(sites.A.URL + "/cl")
	if !reWait(tp, "bounce load") || !reWait(tp, "direct load") {
		t.Fatalf("logs %q", tp.logs.get(""))
	}
	if r := sites.seen("A", "GET", "/direct.png"); len(r) == 0 || r[0].hdr.Get("Cookie") == "" {
		t.Errorf("direct same-origin request lost its cookie: %v", r)
	}
	if r := sites.seen("A", "GET", "/bounce"); len(r) == 0 || r[0].hdr.Get("Cookie") == "" {
		t.Errorf("first same-origin hop lost its cookie: %v", r)
	}
	if r := sites.seen("B", "GET", "/back"); len(r) == 0 || r[0].hdr.Get("Cookie") != "" {
		t.Errorf("cross-origin hop carried cookie: %v", r)
	}
	if r := sites.seen("A", "GET", "/final.png"); len(r) == 0 || r[0].hdr.Get("Cookie") != "" {
		t.Errorf("redirect-tainted return hop back to A carried cookie: %v", r)
	}
}
