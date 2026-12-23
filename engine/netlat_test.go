package engine

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/netload"
)

// connServer counts the TCP connections it accepts.
func connServer(t *testing.T) (*httptest.Server, *atomic.Int64) {
	var n atomic.Int64
	s := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("x"))
	}))
	s.Config.ConnState = func(c net.Conn, st http.ConnState) {
		if st == http.StateNew {
			n.Add(1)
		}
	}
	s.Start()
	t.Cleanup(s.Close)
	return s, &n
}

func waitCount(n *atomic.Int64, want int64) bool {
	for i := 0; i < 100 && n.Load() != want; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	return n.Load() == want
}

// <link rel=preconnect> (markup, Link header) opens a connection to the
// origin without fetching anything; other schemes are ignored.
func TestPreconnectHints(t *testing.T) {
	b, nb := connServer(t)
	c, nc := connServer(t)
	d, nd := connServer(t)
	doc := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Header().Add("Link", "<"+c.URL+">; rel=preconnect, </style.css>; rel=preload; as=style")
		fmt.Fprintf(w, `<!doctype html><head><link rel=preconnect href="%s"><link rel=preconnect href="ftp://%s/">
<link rel=dns-prefetch href="%s"></head><body><p>hi</p></body>`, b.URL, strings.TrimPrefix(b.URL, "http://"), d.URL)
	}))
	t.Cleanup(doc.Close)
	tp := newWebPage(t)
	tp.load(doc.URL + "/")
	if !waitCount(nb, 1) {
		t.Errorf("markup preconnect: %d connections", nb.Load())
	}
	if !waitCount(nc, 1) {
		t.Errorf("Link header preconnect: %d connections", nc.Load())
	}
	time.Sleep(50 * time.Millisecond)
	if nd.Load() != 0 {
		t.Errorf("dns-prefetch connected (%d)", nd.Load())
	}
	// a script-inserted link preconnects too; the same origin only once
	evalJS(tp, `(function(){for(var i=0;i<3;i++){var l=document.createElement('link');l.rel='preconnect';l.href='`+d.URL+`';document.head.appendChild(l)}})()`)
	if !waitCount(nd, 1) {
		t.Errorf("script-inserted preconnect: %d connections", nd.Load())
	}
	time.Sleep(100 * time.Millisecond)
	if nb.Load() != 1 || nd.Load() != 1 {
		t.Errorf("duplicate preconnects: %d %d", nb.Load(), nd.Load())
	}
}

// At most maxDocPreconnects origins per document.
func TestPreconnectLimit(t *testing.T) {
	var counts []*atomic.Int64
	var links strings.Builder
	for i := 0; i < maxDocPreconnects+4; i++ {
		s, n := connServer(t)
		counts = append(counts, n)
		fmt.Fprintf(&links, `<link rel=preconnect href="%s">`, s.URL)
	}
	doc := newServer(t, map[string]string{"/": `<!doctype html><head>` + links.String() + `</head><body>x</body>`})
	tp := newWebPage(t)
	tp.load(doc.URL + "/")
	time.Sleep(300 * time.Millisecond)
	total := int64(0)
	for _, n := range counts {
		total += n.Load()
	}
	if total != maxDocPreconnects {
		t.Errorf("%d preconnects, limit %d", total, maxDocPreconnects)
	}
}

func TestParseLinkHeader(t *testing.T) {
	got := parseLinkHeader(`<https://a.test/>; rel=preconnect; crossorigin, <https://b.test>;rel="dns-prefetch preconnect",bad, <x>; title="a,b"; rel=Preload, <>; rel=preconnect, <https://c.test`, 10)
	want := []linkHeaderLink{{"https://a.test/", "preconnect", nil}, {"https://b.test", "dns-prefetch preconnect", nil}, {"x", "preload", nil}}
	if len(got) != len(want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
	for i := range got {
		if got[i].target != want[i].target || got[i].rel != want[i].rel {
			t.Errorf("link %d: got %v want %v", i, got[i], want[i])
		}
	}
	if got[0].crossorigin == nil || *got[0].crossorigin != "" || got[1].crossorigin != nil {
		t.Errorf("crossorigin params: %v %v", got[0].crossorigin, got[1].crossorigin)
	}
	if n := len(parseLinkHeader(strings.Repeat("<a>; rel=preconnect,", 100), 5)); n != 5 {
		t.Errorf("%d links, max 5", n)
	}
	for _, in := range []string{"", "<", `<a>; rel="unterminated`, ";;;,,,", "<a>;=;=,"} {
		parseLinkHeader(in, 10) // must not panic
	}
}

// A style sheet whose media does not match is fetched at the lowest
// priority and does not count as a pending (render-blocking) sheet.
func TestPrintSheetLowestPriority(t *testing.T) {
	s := newServer(t, map[string]string{
		"/":      `<!doctype html><head><link id=p rel=stylesheet media=print href="/p.css"><link id=a rel=stylesheet href="/a.css"></head><body>x</body>`,
		"/p.css": "p{color:red}",
		"/a.css": "p{color:blue}",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	var pp, pa int
	tp.Do(t.Context(), func(d *Doc) {
		pp = sheetPrio(d.ds, d.ds.doc.GetElementByID("p"))
		pa = sheetPrio(d.ds, d.ds.doc.GetElementByID("a"))
	})
	if pp != prioLowest || pa != prioVeryHigh {
		t.Errorf("priorities: print %d, all %d", pp, pa)
	}
	f := newFetcher(nil)
	j := &fetchJob{ctx: t.Context(), req: netload.Request{URL: mustURLT(t, s.URL+"/p.css"), Dest: netload.DestStyle}, fut: newFuture("x"), prio: prioLowest}
	f.queue(j)
	<-j.fut.done
	f.mu.Lock()
	styles := f.styles
	f.mu.Unlock()
	if j.style || styles != 0 {
		t.Errorf("a lowest-priority sheet counted as pending (style %v, styles %d)", j.style, styles)
	}
}

func mustURLT(t *testing.T, s string) *url.URL {
	u, err := netload.ParseURL(s)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

// A preloaded classic script starts compiling when its preload
// completes; the <script> that uses it later runs that compile.
func TestPreloadStartsCompile(t *testing.T) {
	var mu sync.Mutex
	var used []string
	earlyCompileUsed = func(u string) {
		mu.Lock()
		used = append(used, u)
		mu.Unlock()
	}
	t.Cleanup(func() { earlyCompileUsed = nil })
	s := newServer(t, map[string]string{
		"/": `<!doctype html><head><link rel=preload as=script href="/s.js"></head><body>
<script>var t0=Date.now();while(Date.now()-t0<150){}</script>
<script src="/s.js"></script><script>console.log("after:"+window.sv)</script>
<script type=module src="/m.js"></script></body>`,
		"/s.js": "window.sv = 42; console.log('s ran')",
		"/m.js": "console.log('module ran')",
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	tp.waitFor("module", func(d *Doc) bool { return tp.logs.has("log module ran") })
	if !tp.logs.has("log s ran") || !tp.logs.has("log after:42") {
		t.Fatalf("logs %v", tp.logs.get("log "))
	}
	mu.Lock()
	defer mu.Unlock()
	if len(used) != 1 || !strings.HasSuffix(used[0], "/s.js") {
		t.Errorf("early compiles used: %v", used)
	}
}

// Closing a page that made its own loader closes its connections (idle
// ones of every partition and preconnected ones).
func TestPageCloseClosesConnections(t *testing.T) {
	var opened, closed atomic.Int64
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("x")) }))
	other.Config.ConnState = func(c net.Conn, st http.ConnState) {
		switch st {
		case http.StateNew:
			opened.Add(1)
		case http.StateClosed, http.StateHijacked:
			closed.Add(1)
		}
	}
	other.Start()
	t.Cleanup(other.Close)
	s := newServer(t, map[string]string{
		"/": `<!doctype html><head><link rel=preconnect href="` + other.URL + `/pre"></head><body><img src="` + other.URL + `/i.png">` +
			`<iframe src="` + strings.Replace(other.URL, "127.0.0.1", "localhost", 1) + `/f"></iframe></body>`,
	})
	tp := newWebPage(t)
	tp.load(s.URL + "/")
	if !waitCount(&opened, opened.Load()) || opened.Load() == 0 {
		t.Fatal("no connection to the other server")
	}
	tp.Close()
	for i := 0; i < 100 && closed.Load() < opened.Load(); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if c, o := closed.Load(), opened.Load(); c < o {
		t.Fatalf("%d of %d connections still open after Page.Close", o-c, o)
	}
}
