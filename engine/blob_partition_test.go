package engine

import (
	"encoding/json"
	"fmt"
	"testing"

	"browser/profile"
)

// Blob URL storage identity (Firefox audit FF-1, FF-2): a blob: URL is
// bound to its creator's origin, profile namespace (private profiles,
// containers) and storage partition (top-level site, cross-site ancestor
// bit), as in Chromium's blob URL partitioning. Every consumer is probed:
// fetch, XHR, a script element (the loader's blob: handler), a dedicated
// worker's script, fetch() inside a worker, and an iframe navigation.

// blobProbeJS runs every consumer on the URLs in o and logs
// "BP_RES:<tag>:<json>". A blocked frame navigation shows no document.
const blobProbeJS = `function bprobe(o, tag) {
  var r = {}, n = 6;
  function done(k, v) { if (k in r) return; r[k] = v; if (Object.keys(r).length == n) console.log('BP_RES:' + tag + ':' + JSON.stringify(r)); }
  fetch(o.T).then(function(x) { return x.text() }).then(function(s) { done('fetch', s) }, function() { done('fetch', 'blocked') });
  var x = new XMLHttpRequest(); x.open('GET', o.T);
  x.onload = function() { done('xhr', x.responseText) }; x.onerror = function() { done('xhr', 'blocked') }; x.send();
  var s = document.createElement('script'); s.src = o.S;
  s.onload = function() { done('script', 'ran') }; s.onerror = function() { done('script', 'blocked') }; document.head.appendChild(s);
  try { var w = new Worker(o.W); w.onmessage = function(e) { done('worker', e.data) }; w.onerror = function() { done('worker', 'blocked') }; }
  catch (e) { done('worker', 'throw') }
  var fw = new Worker('/bp-wk.js'); fw.onmessage = function(e) { done('wfetch', e.data) }; fw.onerror = function() { done('wfetch', 'error') }; fw.postMessage(o.T);
  var f = document.createElement('iframe');
  f.onload = function() { var t = ''; try { t = f.contentDocument.body.textContent } catch (e) {} if (t == 'blobdoc') done('frame', t) };
  setTimeout(function() { done('frame', 'blocked') }, 1500);
  f.src = o.H; document.body.appendChild(f);
}
addEventListener('message', function(e) { if (e.data && e.data.T) bprobe(e.data, e.data.tag) });`

func blobPartitionSites(t *testing.T) *reSites {
	reader := `<!doctype html><head></head><body><script>` + blobProbeJS + `
console.log('BP_READY:' + new URLSearchParams(location.search).get('tag'))</script>`
	wk := reRoute{ct: "text/javascript", body: `onmessage = function(e) { fetch(e.data).then(function(r) { return r.text() }).then(function(s) { postMessage(s) }, function() { postMessage('blocked') }) }`}
	return newReSites(t, map[string]reRoute{
		"A/c":         {body: `<!doctype html><body>creator`},
		"A/r":         {body: reader},
		"B/r":         {body: reader},
		"A/bp-wk.js":  wk,
		"B/bp-wk.js":  wk,
		"A/frame":     {body: `<!doctype html><body><iframe src="{A}/r?tag=same-partition-frame"></iframe>`},
		"B/embed":     {body: `<!doctype html><body><iframe src="{A}/r?tag=cross-site"></iframe>`},
		"A/chain":     {body: `<!doctype html><body><iframe src="{BL}/mid"></iframe>`},
		"B/mid":       {body: `<!doctype html><body><iframe src="{A}/r?tag=ancestor-chain"></iframe>`},
		"A/ms":        {body: `<!doctype html><body>`},
		"B/ms":        {body: `<!doctype html><body>`},
		"A/blobsrc":   {body: `<!doctype html><body>`},
		"A/blobwk.js": {ct: "text/javascript", body: `postMessage(URL.createObjectURL(new Blob(['worker-canary'])))`},
	})
}

func profilePage(t *testing.T, p *profile.Profile) *testPage {
	return newWebPage(t, func(c *Config) { c.Profile = p; c.Loader = p.NewLoader() })
}

// blobCreate makes the probe's blobs in tp and returns them as a JS
// object literal (JSON).
func blobCreate(t *testing.T, tp *testPage) string {
	t.Helper()
	tp.Eval(`console.log('BP_URLS:' + JSON.stringify({
  T: URL.createObjectURL(new Blob(['canary'], {type: 'text/plain'})),
  S: URL.createObjectURL(new Blob(['window.bpScript = 1'], {type: 'text/javascript'})),
  W: URL.createObjectURL(new Blob(['postMessage("ran")'], {type: 'text/javascript'})),
  H: URL.createObjectURL(new Blob(['<body>blobdoc</body>'], {type: 'text/html'}))}))`)
	reNeed(t, tp, "BP_URLS:")
	return tp.logs.get("log BP_URLS:")[0]
}

func blobResult(t *testing.T, tp *testPage, tag string) map[string]string {
	t.Helper()
	reNeed(t, tp, "BP_RES:"+tag+":")
	var r map[string]string
	if err := json.Unmarshal([]byte(tp.logs.get("log BP_RES:" + tag + ":")[0]), &r); err != nil {
		t.Fatal(err)
	}
	return r
}

func checkBlobResult(t *testing.T, tag string, r map[string]string, allowed bool) {
	t.Helper()
	want := map[string]string{"fetch": "canary", "xhr": "canary", "script": "ran", "worker": "ran", "wfetch": "canary", "frame": "blobdoc"}
	for k, v := range want {
		if !allowed {
			v = "blocked"
		}
		if !allowed && k == "worker" && r[k] == "throw" {
			continue // SecurityError from the constructor
		}
		if r[k] != v {
			t.Errorf("%s: %s = %q, want %q", tag, k, r[k], v)
		}
	}
}

func TestBlobURLStorageIdentity(t *testing.T) {
	root := profile.OpenInMemory()
	t.Cleanup(func() { root.Close() })
	other := profile.OpenInMemory()
	t.Cleanup(func() { other.Close() })
	work, err := root.Containers().Open("work")
	if err != nil {
		t.Fatal(err)
	}
	srv := blobPartitionSites(t)
	creator := profilePage(t, root)
	creator.load(srv.A.URL + "/c")
	urls := blobCreate(t, creator)
	withTag := func(tag string) string { return urls[:len(urls)-1] + fmt.Sprintf(`,"tag":%q}`, tag) }

	// top-level readers
	for _, tc := range []struct {
		tag     string
		prof    *profile.Profile
		page    string
		allowed bool
	}{
		{"same-context", nil, "", true},
		{"same-profile", root, srv.A.URL + "/r?tag=x", true},
		{"other-origin", root, srv.B.URL + "/r?tag=x", false},
		{"private-profile", other, srv.A.URL + "/r?tag=x", false},
		{"container", work, srv.A.URL + "/r?tag=x", false},
	} {
		t.Run(tc.tag, func(t *testing.T) {
			tp := creator
			if tc.prof != nil {
				tp = profilePage(t, tc.prof)
				tp.load(tc.page)
			} else {
				tp.Eval(blobProbeJS)
			}
			tp.Eval(fmt.Sprintf(`bprobe(%s, %q)`, urls, tc.tag))
			checkBlobResult(t, tc.tag, blobResult(t, tp, tc.tag), tc.allowed)
		})
	}

	// framed readers of the creator's origin and profile
	for _, tc := range []struct {
		tag, page, frames string
		allowed           bool
	}{
		{"same-partition-frame", srv.A.URL + "/frame", "frames[0]", true},
		{"cross-site", srv.BL + "/embed", "frames[0]", false},                  // localhost top, 127.0.0.1 frame
		{"ancestor-chain", srv.A.URL + "/chain", "frames[0].frames[0]", false}, // A > B > A
	} {
		t.Run(tc.tag, func(t *testing.T) {
			tp := profilePage(t, root)
			tp.load(tc.page)
			reNeed(t, tp, "BP_READY:"+tc.tag)
			tp.Eval(fmt.Sprintf(`%s.postMessage(%s, '*')`, tc.frames, withTag(tc.tag)))
			checkBlobResult(t, tc.tag, blobResult(t, tp, tc.tag), tc.allowed)
		})
	}

	// revocation: other profiles and containers are ignored, the same
	// profile and origin revokes
	var u struct{ T string }
	if err := json.Unmarshal([]byte(urls), &u); err != nil {
		t.Fatal(err)
	}
	stillThere := func(step string) bool {
		creator.Eval(fmt.Sprintf(`fetch(%q).then(function(r) { return r.text() }).then(function(s) { console.log('BP_AFTER_%s:' + s) }, function() { console.log('BP_AFTER_%s:blocked') })`, u.T, step, step))
		reNeed(t, creator, "BP_AFTER_"+step+":")
		return creator.logs.get("log BP_AFTER_" + step + ":")[0] == "canary"
	}
	for i, p := range []*profile.Profile{other, work} {
		rv := profilePage(t, p)
		rv.load(srv.A.URL + "/r?tag=x")
		rv.Eval(fmt.Sprintf(`URL.revokeObjectURL(%q); console.log('BP_REVOKED')`, u.T))
		reNeed(t, rv, "BP_REVOKED")
		if !stillThere(fmt.Sprint(i)) {
			t.Errorf("revocation from another profile (%d) removed the creator's blob URL", i)
		}
	}
	rv := profilePage(t, root)
	rv.load(srv.A.URL + "/r?tag=x")
	rv.Eval(fmt.Sprintf(`URL.revokeObjectURL(%q); console.log('BP_REVOKED')`, u.T))
	reNeed(t, rv, "BP_REVOKED")
	if stillThere("same") {
		t.Errorf("same-profile same-origin revocation had no effect")
	}
}

// TestBlobURLWorkerCreated: a blob URL made inside a dedicated worker has
// the worker's (its creator's) identity: the creating document reads it,
// another profile does not.
func TestBlobURLWorkerCreated(t *testing.T) {
	root := profile.OpenInMemory()
	t.Cleanup(func() { root.Close() })
	other := profile.OpenInMemory()
	t.Cleanup(func() { other.Close() })
	srv := blobPartitionSites(t)
	creator := profilePage(t, root)
	creator.load(srv.A.URL + "/blobsrc")
	creator.Eval(`var w = new Worker('/blobwk.js'); w.onmessage = function(e) { console.log('BP_WURL:' + e.data) }`)
	reNeed(t, creator, "BP_WURL:")
	u := creator.logs.get("log BP_WURL:")[0]
	read := `fetch(%q).then(function(r) { return r.text() }).then(function(s) { console.log('BP_W:' + s) }, function() { console.log('BP_W:blocked') })`
	creator.Eval(fmt.Sprintf(read, u))
	reNeed(t, creator, "BP_W:")
	if got := creator.logs.get("log BP_W:")[0]; got != "worker-canary" {
		t.Errorf("creating document: %q, want worker-canary", got)
	}
	tp := profilePage(t, other)
	tp.load(srv.A.URL + "/blobsrc")
	tp.Eval(fmt.Sprintf(read, u))
	reNeed(t, tp, "BP_W:")
	if got := tp.logs.get("log BP_W:")[0]; got != "blocked" {
		t.Errorf("other profile read a worker's blob URL: %q", got)
	}
}

// TestMediaSourceURLRevocationIdentity: URL.revokeObjectURL of a
// MediaSource URL from another origin or another profile is ignored (as
// in Chromium); the creator's own revocation works.
func TestMediaSourceURLRevocationIdentity(t *testing.T) {
	root := profile.OpenInMemory()
	t.Cleanup(func() { root.Close() })
	other := profile.OpenInMemory()
	t.Cleanup(func() { other.Close() })
	srv := blobPartitionSites(t)
	creator := profilePage(t, root)
	creator.load(srv.A.URL + "/ms")
	creator.Eval(`var ms = [], urls = [];
for (var i = 0; i < 3; i++) { ms.push(new MediaSource()); urls.push(URL.createObjectURL(ms[i])) }
function attach(i) {
  ms[i].addEventListener('sourceopen', function() { console.log('BP_MS' + i + ':open') });
  var v = document.createElement('video'); v.preload = 'auto';
  v.addEventListener('error', function() { console.log('BP_MS' + i + ':error') });
  v.src = urls[i]; document.body.appendChild(v);
}
console.log('BP_MSURLS:' + JSON.stringify(urls))`)
	reNeed(t, creator, "BP_MSURLS:")
	var urls []string
	if err := json.Unmarshal([]byte(creator.logs.get("log BP_MSURLS:")[0]), &urls); err != nil {
		t.Fatal(err)
	}
	revoke := func(tp *testPage, u string) {
		tp.Eval(fmt.Sprintf(`URL.revokeObjectURL(%q); console.log('BP_MSREV')`, u))
		reNeed(t, tp, "BP_MSREV")
	}
	cross := profilePage(t, root)
	cross.load(srv.B.URL + "/ms")
	revoke(cross, urls[0]) // another origin
	priv := profilePage(t, other)
	priv.load(srv.A.URL + "/ms")
	revoke(priv, urls[1]) // same origin, another profile
	creator.Eval(fmt.Sprintf(`URL.revokeObjectURL(%q)`, urls[2]))
	for i, want := range []string{"open", "open", "error"} {
		creator.Eval(fmt.Sprintf(`attach(%d)`, i))
		reNeed(t, creator, fmt.Sprintf("BP_MS%d:", i))
		if got := creator.logs.get(fmt.Sprintf("log BP_MS%d:", i))[0]; got != want {
			t.Errorf("MediaSource URL %d: %s, want %s", i, got, want)
		}
	}
}
