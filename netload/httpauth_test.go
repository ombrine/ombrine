package netload

import (
	"bufio"
	"context"
	"crypto/md5"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestParseAuthChallenges(t *testing.T) {
	tests := []struct {
		in   []string
		want []AuthChallenge
	}{
		{[]string{`Basic realm="Router"`}, []AuthChallenge{{Scheme: "basic", Params: map[string]string{"realm": "Router"}}}},
		{[]string{`Basic realm="a, b", charset="UTF-8"`}, []AuthChallenge{{Scheme: "basic", Params: map[string]string{"realm": "a, b", "charset": "UTF-8"}}}},
		{[]string{`Newauth realm="apps", type=1, title="Login to \"apps\"", Basic realm="simple"`},
			[]AuthChallenge{
				{Scheme: "newauth", Params: map[string]string{"realm": "apps", "type": "1", "title": `Login to "apps"`}},
				{Scheme: "basic", Params: map[string]string{"realm": "simple"}},
			}},
		{[]string{`Negotiate`, `NTLM abc==`, `Bearer`}, []AuthChallenge{{Scheme: "negotiate"}, {Scheme: "ntlm", Token68: "abc=="}, {Scheme: "bearer"}}},
		{[]string{`Digest realm = "r" , nonce="n", qop="auth,auth-int",algorithm=SHA-256`},
			[]AuthChallenge{{Scheme: "digest", Params: map[string]string{"realm": "r", "nonce": "n", "qop": "auth,auth-int", "algorithm": "SHA-256"}}}},
		// malformed challenges are dropped, the next one survives
		{[]string{`Basic realm="unterminated`}, nil},
		{[]string{`Basic realm="x", realm="y", Digest realm="d", nonce="1"`},
			[]AuthChallenge{{Scheme: "digest", Params: map[string]string{"realm": "d", "nonce": "1"}}}},
		{[]string{`Basic realm=`, `Basic realm="ok"`}, []AuthChallenge{{Scheme: "basic", Token68: "realm="}, {Scheme: "basic", Params: map[string]string{"realm": "ok"}}}},
		{[]string{"Basic realm=\"a\x01b\"", `Basic realm="ok"`}, []AuthChallenge{{Scheme: "basic", Params: map[string]string{"realm": "ok"}}}},
		{[]string{`,, ,Basic realm="x",,`}, []AuthChallenge{{Scheme: "basic", Params: map[string]string{"realm": "x"}}}},
		{[]string{`Basic@ realm="x"`, `Basic realm="ok"`}, []AuthChallenge{{Scheme: "basic", Params: map[string]string{"realm": "ok"}}}},
	}
	for _, tc := range tests {
		got := ParseAuthChallenges(tc.in)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("ParseAuthChallenges(%q)\n got %#v\nwant %#v", tc.in, got, tc.want)
		}
	}
}

func TestParseAuthChallengesLimits(t *testing.T) {
	many := strings.Repeat(`Basic realm="x", `, 100)
	if n := len(ParseAuthChallenges([]string{many})); n != maxAuthChallenges {
		t.Errorf("challenges = %d, want %d", n, maxAuthChallenges)
	}
	var params []string
	for i := 0; i < 40; i++ {
		params = append(params, fmt.Sprintf("p%d=v", i))
	}
	if cs := ParseAuthChallenges([]string{"Digest " + strings.Join(params, ", ")}); len(cs) != 0 {
		t.Errorf("challenge with %d params accepted", len(params))
	}
	huge := `Basic realm="` + strings.Repeat("a", maxAuthParamValue+1) + `"`
	if cs := ParseAuthChallenges([]string{huge}); len(cs) != 0 {
		t.Errorf("oversized value accepted")
	}
	big := strings.Repeat("x", 1<<20)
	start := time.Now()
	ParseAuthChallenges([]string{big, big, big})
	if time.Since(start) > time.Second {
		t.Errorf("slow on large input")
	}
}

func TestSelectAuthChallenge(t *testing.T) {
	cs := ParseAuthChallenges([]string{
		`Basic realm="b"`,
		`Digest realm="d", nonce="1", algorithm=MD5, qop="auth"`,
		`Digest realm="d", nonce="2", algorithm=SHA-256, qop="auth"`,
		`Digest realm="d", nonce="3", algorithm=SHA-512-256, qop="auth-int"`,
		`Digest realm="d", nonce="4", algorithm=UNKNOWN`,
		`NTLM`,
	})
	c, ok := selectAuthChallenge(cs)
	if !ok || c.Scheme != "digest" || c.Params["nonce"] != "2" {
		t.Fatalf("selected %+v %v", c, ok)
	}
	if _, ok := selectAuthChallenge(ParseAuthChallenges([]string{`Digest realm="d", nonce="1", qop="auth-int"`, `Negotiate`})); ok {
		t.Fatal("auth-int only / Negotiate selected")
	}
}

// RFC 7616 section 3.9.1.
func TestDigestRFC7616Examples(t *testing.T) {
	d := digestParams{realm: "http-auth@example.org", nonce: "7ypf/xlj9XXwfDPEoM4URrv/xwf94BcCAzFZH4GiTo0v",
		opaque: "FQhe/qaU925kfnzjCev0ciny7QMkPqMAFRtzCUYo5tdS", qop: true}
	cn := "f2/wE4q74E6zIJEtWaHKaf5wv/H5QzzpXusqGemxURZJ"
	for alg, want := range map[string]string{
		"MD5":     "8ca523f5e9506fed4657c9700eebdbec",
		"SHA-256": "753927fa0e85d155564e2e272a28d1802ca10daf4496794697cf8db5856cb6c1",
	} {
		d.alg = alg
		h := digestAuthorization(d, "Mufasa", "Circle of Life", "GET", "/dir/index.html", 1, cn)
		if !strings.Contains(h, `response="`+want+`"`) {
			t.Errorf("%s: %s", alg, h)
		}
		if !strings.Contains(h, "nc=00000001") || !strings.Contains(h, `uri="/dir/index.html"`) || !strings.Contains(h, "algorithm="+alg) {
			t.Errorf("%s: fields: %s", alg, h)
		}
	}
}

func TestBasicAuthorizationUTF8(t *testing.T) {
	if got := basicAuthorization("Aladdin", "open sesame"); got != "Basic QWxhZGRpbjpvcGVuIHNlc2FtZQ==" {
		t.Errorf("got %q", got)
	}
	// RFC 7617 section 2.1 (charset UTF-8)
	if got := basicAuthorization("test", "123\u00a3"); got != "Basic dGVzdDoxMjPCow==" {
		t.Errorf("got %q", got)
	}
}

func TestCleanAuthInput(t *testing.T) {
	if got := cleanAuthInput("a\r\nb\x00c\x7f\xffd"); got != "abcd" {
		t.Errorf("got %q", got)
	}
	if got := cleanAuthInput(strings.Repeat("x", 5000)); len(got) != maxAuthUserBytes {
		t.Errorf("len %d", len(got))
	}
}

// --- local test server: Basic and Digest -------------------------------

type authServer struct {
	scheme   string // "basic" or "digest"
	alg      string // digest algorithm ("" = MD5, not named)
	qop      string // digest qop ("" = RFC 2069)
	realm    string
	user     string
	pass     string
	userhash bool

	mu      sync.Mutex
	nonce   string
	stale   bool // next check: the nonce has expired
	always  bool // a hostile server: 401 whatever is sent
	seenNC  map[string]bool
	hits    atomic.Int32
	denied  atomic.Int32
	lastHdr atomic.Value // last Authorization header
}

func (s *authServer) newNonce() string {
	s.nonce = fmt.Sprintf("n%d", time.Now().UnixNano())
	return s.nonce
}

func (s *authServer) challenge(w http.ResponseWriter, stale bool) {
	s.denied.Add(1)
	switch s.scheme {
	case "basic":
		w.Header().Set("WWW-Authenticate", `Basic realm="`+strings.ReplaceAll(s.realm, `"`, `\"`)+`"`)
	default:
		s.mu.Lock()
		n := s.newNonce()
		s.mu.Unlock()
		v := fmt.Sprintf(`Digest realm="%s", nonce="%s", opaque="op"`, s.realm, n)
		if s.alg != "" {
			v += ", algorithm=" + s.alg
		}
		if s.qop != "" {
			v += `, qop="` + s.qop + `"`
		}
		if stale {
			v += ", stale=true"
		}
		if s.userhash {
			v += ", userhash=true"
		}
		w.Header().Add("WWW-Authenticate", `Newauth realm="x", type=1`)
		w.Header().Add("WWW-Authenticate", v)
	}
	w.WriteHeader(401)
	io.WriteString(w, "<h1>401 page body</h1>")
}

func testHashFor(alg string) func() hash.Hash {
	switch strings.ToUpper(strings.TrimSuffix(strings.ToUpper(alg), "-SESS")) {
	case "SHA-256":
		return sha256.New
	case "SHA-512-256":
		return sha512.New512_256
	}
	return md5.New
}

func (s *authServer) ok(r *http.Request) (ok, stale bool) {
	a := r.Header.Get("Authorization")
	s.lastHdr.Store(a)
	if s.always {
		return false, true
	}
	if s.scheme == "basic" {
		return a == "Basic "+base64.StdEncoding.EncodeToString([]byte(s.user+":"+s.pass)), false
	}
	cs := ParseAuthChallenges([]string{a})
	if len(cs) != 1 || cs[0].Scheme != "digest" {
		return false, false
	}
	p := cs[0].Params
	newH := testHashFor(s.alg)
	H := func(x string) string { h := newH(); h.Write([]byte(x)); return hex.EncodeToString(h.Sum(nil)) }
	user := p["username"]
	if s.userhash {
		if user != H(s.user+":"+s.realm) {
			return false, false
		}
	} else if user != s.user {
		return false, false
	}
	if p["realm"] != s.realm || p["uri"] != r.URL.RequestURI() || p["opaque"] != "op" {
		return false, false
	}
	ha1 := H(s.user + ":" + s.realm + ":" + s.pass)
	if strings.HasSuffix(strings.ToUpper(s.alg), "-SESS") {
		ha1 = H(ha1 + ":" + p["nonce"] + ":" + p["cnonce"])
	}
	ha2 := H(r.Method + ":" + p["uri"])
	var want string
	if s.qop != "" {
		if p["qop"] != "auth" {
			return false, false
		}
		want = H(ha1 + ":" + p["nonce"] + ":" + p["nc"] + ":" + p["cnonce"] + ":auth:" + ha2)
	} else {
		want = H(ha1 + ":" + p["nonce"] + ":" + ha2)
	}
	if p["response"] != want {
		return false, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if p["nonce"] != s.nonce || s.stale {
		s.stale = false
		return false, true // right credentials, old nonce
	}
	if s.qop != "" {
		if s.seenNC == nil {
			s.seenNC = map[string]bool{}
		}
		if s.seenNC[p["nonce"]+p["nc"]] {
			return false, false // replayed nonce count
		}
		s.seenNC[p["nonce"]+p["nc"]] = true
	}
	return true, false
}

func (s *authServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.hits.Add(1)
	ok, stale := s.ok(r)
	if !ok {
		s.challenge(w, stale)
		return
	}
	w.Header().Set("Content-Type", "text/plain")
	w.Header().Set("Cache-Control", "max-age=600")
	io.WriteString(w, "secret:"+r.URL.Path)
}

// promptRec is a scripted prompter that records its prompts.
type promptRec struct {
	mu      sync.Mutex
	prompts []AuthPrompt
	answers []AuthAnswer // consumed in order; then cancel
	acc     atomic.Int32
}

func (p *promptRec) prompt(ctx context.Context, ap *AuthPrompt) AuthAnswer {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prompts = append(p.prompts, *ap)
	if len(p.answers) == 0 {
		return AuthAnswer{}
	}
	a := p.answers[0]
	p.answers = p.answers[1:]
	a.Accepted = func() { p.acc.Add(1) }
	return a
}

func (p *promptRec) n() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.prompts)
}

func authLoader(p *promptRec) *Loader {
	l := NewLoader()
	l.AllowPrivateNetwork = true
	if p != nil {
		l.AuthPrompt = p.prompt
	}
	return l
}

func fetchURL(t *testing.T, l *Loader, ctx context.Context, req Request) *Response {
	t.Helper()
	if req.Dest == 0 && req.Initiator == nil {
		req.Dest = DestDocument
	}
	resp, err := l.Fetch(ctx, req)
	if err != nil {
		t.Fatalf("fetch %s: %v", req.URL, err)
	}
	return resp
}

func TestHTTPAuthBasicPrompt(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "NAS \"admin\"", user: "admin", pass: "pä:ss"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{answers: []AuthAnswer{{Username: "admin", Password: "wrong", OK: true}, {Username: "admin", Password: "pä:ss", OK: true}}}
	l := authLoader(p)
	resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/a/b/page.html"), Dest: DestDocument})
	if resp.Status != 200 || string(resp.Body) != "secret:/a/b/page.html" {
		t.Fatalf("status %d body %q", resp.Status, resp.Body)
	}
	if p.n() != 2 {
		t.Fatalf("prompts = %d, want 2", p.n())
	}
	first, second := p.prompts[0], p.prompts[1]
	if first.Origin != srv.URL || first.Realm != `NAS "admin"` || first.Scheme != "Basic" || first.Proxy || first.Failed || first.Dest != DestDocument {
		t.Errorf("first prompt %+v", first)
	}
	if !second.Failed || second.Username != "admin" {
		t.Errorf("second prompt %+v", second)
	}
	if p.acc.Load() != 1 {
		t.Errorf("accepted callbacks = %d", p.acc.Load())
	}
	// below the protection space: sent preemptively, no 401
	denied := as.denied.Load()
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/a/b/c/other"), Dest: DestDocument})
	if resp.Status != 200 || as.denied.Load() != denied {
		t.Fatalf("preemptive: status %d, denied %d -> %d", resp.Status, denied, as.denied.Load())
	}
	// elsewhere on the origin: one 401, answered from the realm's entry
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/top"), Dest: DestDocument})
	if resp.Status != 200 || as.denied.Load() != denied+1 || p.n() != 2 {
		t.Fatalf("realm reuse: status %d, denied %d, prompts %d", resp.Status, as.denied.Load()-denied, p.n())
	}
	// and now "/" is covered too
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/x/y"), Dest: DestDocument})
	if resp.Status != 200 || as.denied.Load() != denied+1 {
		t.Fatalf("widened space: status %d", resp.Status)
	}
}

func TestHTTPAuthCancelShowsBody(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{}
	l := authLoader(p)
	for _, stream := range []bool{false, true} {
		var resp *Response
		var err error
		req := Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}
		if stream {
			var st *Stream
			resp, st, err = l.FetchStream(context.Background(), req)
			if err == nil && st != nil {
				rest, _ := st.ReadAll()
				resp.Body = append(resp.Body, rest...)
			}
		} else {
			resp, err = l.Fetch(context.Background(), req)
		}
		if err != nil || resp.Status != 401 || !strings.Contains(string(resp.Body), "401 page body") {
			t.Fatalf("stream=%v: %v %+v", stream, err, resp)
		}
	}
	if p.n() != 2 {
		t.Errorf("prompts = %d", p.n())
	}
}

func TestHTTPAuthPromptCap(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{}
	for i := 0; i < 10; i++ {
		p.answers = append(p.answers, AuthAnswer{Username: "u", Password: "bad", OK: true})
	}
	l := authLoader(p)
	resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument})
	if resp.Status != 401 || p.n() != maxAuthPrompts {
		t.Fatalf("status %d prompts %d", resp.Status, p.n())
	}
	if l.Auth.Len() != 0 {
		t.Errorf("rejected credentials kept: %d", l.Auth.Len())
	}
}

func TestHTTPAuthHostileServerBounded(t *testing.T) {
	as := &authServer{scheme: "digest", qop: "auth", realm: "r", user: "u", pass: "p", always: true}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{}
	for i := 0; i < 50; i++ {
		p.answers = append(p.answers, AuthAnswer{Username: "u", Password: "p", OK: true})
	}
	l := authLoader(p)
	resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument})
	if resp.Status != 401 {
		t.Fatalf("status %d", resp.Status)
	}
	if hits := as.hits.Load(); hits > int32((maxAuthPrompts+1)*(maxAuthRetries+1)) || p.n() > maxAuthPrompts {
		t.Fatalf("unbounded: %d requests, %d prompts", hits, p.n())
	}
}

func TestHTTPAuthDigest(t *testing.T) {
	for _, tc := range []struct {
		alg, qop string
		userhash bool
	}{
		{"", "", false}, {"MD5", "auth", false}, {"MD5-sess", "auth", false}, {"SHA-256", "auth,auth-int", false},
		{"SHA-256-sess", "auth", false}, {"SHA-512-256", "auth", true}, {"SHA-512-256", "auth", false},
	} {
		t.Run(tc.alg+"_"+tc.qop, func(t *testing.T) {
			as := &authServer{scheme: "digest", alg: tc.alg, qop: tc.qop, realm: "digest@test", user: "J\u00e4s\u00f8n", pass: "Secret, or not?", userhash: tc.userhash}
			if !tc.userhash {
				as.user = "Mufasa"
			}
			srv := httptest.NewServer(as)
			defer srv.Close()
			p := &promptRec{answers: []AuthAnswer{{Username: as.user, Password: as.pass, OK: true}}}
			l := authLoader(p)
			resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/d/x?q=1"), Dest: DestDocument})
			if resp.Status != 200 || p.n() != 1 || p.prompts[0].Scheme != "Digest" {
				t.Fatalf("status %d prompts %d", resp.Status, p.n())
			}
			// preemptive with the next nonce count
			denied := as.denied.Load()
			resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/d/y"), Dest: DestDocument, Cache: CacheNoStore})
			if resp.Status != 200 || as.denied.Load() != denied {
				t.Fatalf("preemptive: %d", resp.Status)
			}
			// expired nonce: refreshed without asking
			as.mu.Lock()
			as.stale = true
			as.mu.Unlock()
			resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/d/z"), Dest: DestDocument, Cache: CacheNoStore})
			if resp.Status != 200 || p.n() != 1 {
				t.Fatalf("stale: status %d prompts %d", resp.Status, p.n())
			}
		})
	}
}

func TestHTTPAuthUnsupported(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("WWW-Authenticate", `Digest realm="r", nonce="n", qop="auth-int"`)
		w.Header().Add("WWW-Authenticate", `Negotiate`)
		w.WriteHeader(401)
	}))
	defer srv.Close()
	p := &promptRec{answers: []AuthAnswer{{Username: "u", Password: "p", OK: true}}}
	resp := fetchURL(t, authLoader(p), context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument})
	if resp.Status != 401 || p.n() != 0 {
		t.Fatalf("status %d prompts %d", resp.Status, p.n())
	}
}

func TestHTTPAuthURLCredentials(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "us er", pass: "p@ss"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{}
	l := authLoader(p)
	u := mustURL(t, srv.URL+"/")
	u.User = url.UserPassword("us er", "p@ss")
	resp := fetchURL(t, l, context.Background(), Request{URL: u, Dest: DestDocument})
	if resp.Status != 200 || p.n() != 0 || resp.URL.User != nil {
		t.Fatalf("status %d prompts %d url %v", resp.Status, p.n(), resp.URL)
	}
	for _, x := range resp.URLList {
		if x.User != nil {
			t.Errorf("URL list keeps credentials: %v", x)
		}
	}
	// subresources with credentials in the URL are refused
	img := mustURL(t, srv.URL+"/i.png")
	img.User = url.UserPassword("a", "b")
	if _, err := l.Fetch(context.Background(), Request{URL: img, Dest: DestImage, Initiator: mustURL(t, srv.URL+"/"), TopLevel: mustURL(t, srv.URL+"/")}); err == nil {
		t.Error("subresource with URL credentials loaded")
	}
	// wrong URL credentials: the user is asked
	as2 := &authServer{scheme: "basic", realm: "r", user: "x", pass: "y"}
	srv2 := httptest.NewServer(as2)
	defer srv2.Close()
	u2 := mustURL(t, srv2.URL+"/")
	u2.User = url.UserPassword("x", "wrong")
	p.answers = []AuthAnswer{{Username: "x", Password: "y", OK: true}}
	resp = fetchURL(t, l, context.Background(), Request{URL: u2, Dest: DestDocument})
	if resp.Status != 200 || p.n() != 1 || !p.prompts[0].Failed || p.prompts[0].Username != "x" {
		t.Fatalf("status %d prompts %+v", resp.Status, p.prompts)
	}
}

func TestHTTPAuthPromptPolicy(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	host := mustURL(t, srv.URL+"/").Host
	_, port, _ := net.SplitHostPort(host)
	same := mustURL(t, srv.URL+"/page")
	// other origins: by name, resolved to the test server
	sameSite := mustURL(t, "http://www.localtest.example:"+port+"/page")
	otherSite := mustURL(t, "http://evil.example:"+port+"/page")
	l := NewLoader()
	l.AllowPrivateNetwork = true
	l.LookupIP = func(ctx context.Context, h string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	sub := func(host string) *url.URL { return mustURL(t, "http://"+host+":"+port+"/secret") }
	cases := []struct {
		name   string
		req    Request
		prompt bool
	}{
		{"top-level document", Request{URL: sub("app.localtest.example"), Dest: DestDocument, Initiator: otherSite}, true},
		{"same-origin image", Request{URL: mustURL(t, srv.URL+"/i.png"), Dest: DestImage, Initiator: same, TopLevel: same}, true},
		{"same-origin fetch", Request{URL: mustURL(t, srv.URL+"/api"), Dest: DestEmpty, Initiator: same, TopLevel: same}, true},
		{"cross-origin image", Request{URL: mustURL(t, srv.URL+"/i.png"), Dest: DestImage, Initiator: otherSite, TopLevel: otherSite}, false},
		{"same-site cross-origin image", Request{URL: sub("img.localtest.example"), Dest: DestImage, Initiator: sameSite, TopLevel: sameSite}, false},
		{"cross-origin fetch", Request{URL: mustURL(t, srv.URL+"/api"), Dest: DestEmpty, Initiator: otherSite, TopLevel: otherSite}, false},
		{"script in cross-site frame to own origin", Request{URL: mustURL(t, srv.URL+"/api"), Dest: DestEmpty, Initiator: same, TopLevel: otherSite}, false},
		{"same-origin iframe", Request{URL: mustURL(t, srv.URL+"/frame"), Dest: DestIframe, Initiator: same, TopLevel: same}, true},
		{"same-site cross-origin iframe", Request{URL: sub("frame.localtest.example"), Dest: DestIframe, Initiator: sameSite, TopLevel: sameSite}, false},
		{"top-origin iframe created by another origin", Request{URL: mustURL(t, srv.URL+"/frame"), Dest: DestIframe, Initiator: sameSite, TopLevel: same}, false},
		{"cross-site iframe", Request{URL: mustURL(t, srv.URL+"/frame"), Dest: DestIframe, Initiator: otherSite, TopLevel: otherSite}, false},
		{"credentials omit", Request{URL: sub("x.localtest.example"), Dest: DestDocument, Credentials: CredentialsOmit}, false},
		{"download", Request{URL: sub("dl.localtest.example"), Dest: DestDocument, Download: true, MaxBodySize: 1 << 20}, false},
	}
	for _, tc := range cases {
		p := &promptRec{}
		l.AuthPrompt = p.prompt
		l.Auth = NewAuthCache()
		resp, err := l.Fetch(context.Background(), tc.req)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if resp.Status != 401 || (p.n() == 1) != tc.prompt {
			t.Errorf("%s: status %d prompts %d, want prompt %v", tc.name, resp.Status, p.n(), tc.prompt)
		}
	}
}

func TestHTTPAuthStoredCredentialsScope(t *testing.T) {
	var gotAuth atomic.Value
	gotAuth.Store("")
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		io.WriteString(w, "other")
	}))
	defer other.Close()
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	mux := http.NewServeMux()
	mux.Handle("/", as)
	mux.HandleFunc("/s/redirect", func(w http.ResponseWriter, r *http.Request) {
		if ok, _ := as.ok(r); !ok {
			as.challenge(w, false)
			return
		}
		http.Redirect(w, r, other.URL+"/landing", 302)
	})
	mux.HandleFunc("/o/redirect", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/landing", 302)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	p := &promptRec{answers: []AuthAnswer{{Username: "u", Password: "p", OK: true}}}
	l := authLoader(p)
	fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/login"), Dest: DestDocument})
	if !l.Auth.Has(srv.URL) {
		t.Fatal("credentials not stored")
	}
	// redirect to another origin: the stored credentials stay home
	resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/redirect"), Dest: DestDocument})
	if string(resp.Body) != "other" || gotAuth.Load().(string) != "" {
		t.Fatalf("Authorization leaked across origins: %q", gotAuth.Load())
	}
	// a page's own Authorization is dropped on a cross-origin redirect too
	gotAuth.Store("unset")
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/o/redirect"), Dest: DestEmpty,
		Initiator: mustURL(t, srv.URL+"/s/page"), TopLevel: mustURL(t, srv.URL+"/s/page"), Header: http.Header{"Authorization": {"Bearer page"}}})
	if string(resp.Body) != "other" || gotAuth.Load().(string) != "" {
		t.Fatalf("page Authorization leaked: %q", gotAuth.Load())
	}
	// credentials: omit sends nothing
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/x"), Dest: DestEmpty, Credentials: CredentialsOmit,
		Initiator: mustURL(t, srv.URL+"/s/page"), TopLevel: mustURL(t, srv.URL+"/s/page"), Cache: CacheNoStore})
	if resp.Status != 401 {
		t.Fatalf("credentials omit: status %d", resp.Status)
	}
	// a cross-site document's subresource gets no stored credentials
	evil := mustURL(t, "http://evil.example/")
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/img"), Dest: DestImage, Initiator: evil, TopLevel: evil, Cache: CacheNoStore})
	if resp.Status != 401 {
		t.Fatalf("cross-site subresource: status %d", resp.Status)
	}
	// the page's own Authorization header wins and is never prompted for
	n := p.n()
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/x"), Dest: DestEmpty, Header: http.Header{"Authorization": {"Basic bad"}},
		Initiator: mustURL(t, srv.URL+"/s/page"), TopLevel: mustURL(t, srv.URL+"/s/page"), Cache: CacheNoStore})
	if resp.Status != 401 || p.n() != n || as.lastHdr.Load().(string) != "Basic bad" {
		t.Fatalf("page header: status %d prompts %d hdr %q", resp.Status, p.n()-n, as.lastHdr.Load())
	}
	// same-origin fetch with credentials: stored credentials apply
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/s/api"), Dest: DestEmpty,
		Initiator: mustURL(t, srv.URL+"/s/page"), TopLevel: mustURL(t, srv.URL+"/s/page")})
	if resp.Status != 200 {
		t.Fatalf("same-origin fetch: status %d", resp.Status)
	}
}

func TestHTTPAuthCache(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	p := &promptRec{answers: []AuthAnswer{{Username: "u", Password: "p", OK: true}}}
	l := authLoader(p)
	page := mustURL(t, srv.URL+"/c/page")
	fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/c/doc"), Dest: DestDocument})
	hits := as.hits.Load()
	// cacheable authenticated response, fetched with credentials: from
	// the cache the second time
	for i := 0; i < 2; i++ {
		resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/c/data"), Dest: DestEmpty, Initiator: page, TopLevel: page})
		if resp.Status != 200 {
			t.Fatalf("status %d", resp.Status)
		}
	}
	if as.hits.Load() != hits+1 {
		t.Errorf("requests = %d, want 1 (cache)", as.hits.Load()-hits)
	}
	// without credentials the authenticated copy is not served
	resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv.URL+"/c/data"), Dest: DestEmpty, Initiator: page, TopLevel: page, Credentials: CredentialsOmit})
	if resp.Status != 401 {
		t.Errorf("credentials omit got the authenticated copy: %d", resp.Status)
	}
	// the cached entry is never persisted
	var e *cacheEntry
	for _, x := range l.Cache.entries {
		if strings.HasSuffix(x.url, "/c/data") {
			e = x
		}
	}
	if e == nil || !e.authed || e.persistable() {
		t.Errorf("entry %+v", e)
	}
}

func TestHTTPAuthPromptOutlivesTimeout(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	l := authLoader(nil)
	l.Timeout = 300 * time.Millisecond
	l.AuthPrompt = func(ctx context.Context, p *AuthPrompt) AuthAnswer {
		time.Sleep(600 * time.Millisecond) // the user types slowly
		return AuthAnswer{Username: "u", Password: "p", OK: true}
	}
	resp, st, err := l.FetchStream(context.Background(), Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument})
	if err != nil {
		t.Fatal(err)
	}
	if st != nil {
		rest, _ := st.ReadAll()
		resp.Body = append(resp.Body, rest...)
	}
	if resp.Status != 200 {
		t.Fatalf("status %d", resp.Status)
	}
	// cancelling the caller's context ends the prompt
	l2 := authLoader(nil)
	ctx, cancel := context.WithCancel(context.Background())
	l2.AuthPrompt = func(ctx context.Context, p *AuthPrompt) AuthAnswer {
		cancel()
		<-ctx.Done()
		return AuthAnswer{}
	}
	if resp, err := l2.Fetch(ctx, Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument}); err == nil && resp.Status == 200 {
		t.Fatal("cancelled prompt succeeded")
	}
}

func TestHTTPAuthContextPrompter(t *testing.T) {
	as := &authServer{scheme: "basic", realm: "r", user: "u", pass: "p"}
	srv := httptest.NewServer(as)
	defer srv.Close()
	l := authLoader(nil)
	p := &promptRec{answers: []AuthAnswer{{Username: "u", Password: "p", OK: true}}}
	ctx := WithAuthPrompter(context.Background(), p.prompt)
	resp := fetchURL(t, l, ctx, Request{URL: mustURL(t, srv.URL+"/"), Dest: DestDocument})
	if resp.Status != 200 || p.n() != 1 {
		t.Fatalf("status %d prompts %d", resp.Status, p.n())
	}
	// Provide answers the next challenge of another server without a prompt
	as2 := &authServer{scheme: "digest", qop: "auth", alg: "SHA-256", realm: "r2", user: "agent", pass: "pw"}
	srv2 := httptest.NewServer(as2)
	defer srv2.Close()
	if !l.Auth.Provide(srv2.URL, "agent", "pw") {
		t.Fatal("Provide refused")
	}
	resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, srv2.URL+"/"), Dest: DestDocument})
	if resp.Status != 200 || p.n() != 1 {
		t.Fatalf("provided: status %d prompts %d", resp.Status, p.n())
	}
	l.ClearAuth()
	if l.Auth.Len() != 0 || l.Auth.Has(srv2.URL) {
		t.Fatal("ClearAuth kept credentials")
	}
}

func TestHTTPAuthCacheBounds(t *testing.T) {
	c := NewAuthCache()
	ch := AuthChallenge{Scheme: "basic", Params: map[string]string{"realm": "r"}}
	for i := 0; i < maxAuthEntries*2; i++ {
		e := c.put(fmt.Sprintf("http://h%d", i), ch, "u", "p", "/")
		c.accepted(e, fmt.Sprintf("/p%d/", i))
		for j := 0; j < maxAuthPaths*2; j++ {
			c.accepted(e, fmt.Sprintf("/q%d/%d/", i, j))
		}
		if len(e.paths) > maxAuthPaths {
			t.Fatalf("paths %d", len(e.paths))
		}
	}
	if c.Len() != maxAuthEntries {
		t.Fatalf("entries %d", c.Len())
	}
	for i := 0; i < 100; i++ {
		c.Provide(fmt.Sprintf("http://p%d.example", i), "u", "p")
	}
	if len(c.provided) > maxAuthProvided {
		t.Fatalf("provided %d", len(c.provided))
	}
	if c.Provide("javascript:alert(1)", "u", "p") || c.Provide("http://", "u", "p") {
		t.Fatal("bad origin accepted")
	}
}

// --- proxy (407) ------------------------------------------------------

// authProxy is a minimal HTTP proxy that wants Basic credentials:
// absolute-form requests are forwarded, CONNECT is tunnelled.
type authProxy struct {
	want     string
	seen407  atomic.Int32
	forwards atomic.Int32
}

func (p *authProxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Proxy-Authorization") != "Basic "+base64.StdEncoding.EncodeToString([]byte(p.want)) {
		p.seen407.Add(1)
		w.Header().Set("Proxy-Authenticate", `Basic realm="corp proxy"`)
		w.WriteHeader(407)
		return
	}
	if r.Method == "CONNECT" {
		dst, err := net.Dial("tcp", r.Host)
		if err != nil {
			w.WriteHeader(502)
			return
		}
		hj, _ := w.(http.Hijacker)
		c, brw, err := hj.Hijack()
		if err != nil {
			dst.Close()
			return
		}
		io.WriteString(c, "HTTP/1.1 200 Connection established\r\n\r\n")
		go func() { io.Copy(dst, brw); dst.Close() }()
		go func() { io.Copy(c, dst); c.Close() }()
		return
	}
	p.forwards.Add(1)
	out, err := http.NewRequest(r.Method, r.URL.String(), r.Body)
	if err != nil {
		w.WriteHeader(400)
		return
	}
	resp, err := http.DefaultTransport.RoundTrip(out)
	if err != nil {
		w.WriteHeader(502)
		return
	}
	defer resp.Body.Close()
	for k, vs := range resp.Header {
		w.Header()[k] = vs
	}
	w.WriteHeader(resp.StatusCode)
	io.Copy(w, bufio.NewReader(resp.Body))
}

func proxiedLoader(t *testing.T, proxyURL string, roots *httptest.Server) *Loader {
	pu := mustURL(t, proxyURL)
	l := NewLoader()
	l.AllowPrivateNetwork = true
	l.init()
	l.pools.configure = func(p *connPool) {
		p.tr.Proxy = func(r *http.Request) (*url.URL, error) {
			if di := dialInfoFrom(r.Context()); di != nil {
				di.proxied.Store(true)
			}
			return proxyWithAuth(r.Context(), pu), nil
		}
		if roots != nil {
			p.tr.TLSClientConfig.RootCAs = roots.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
		}
	}
	t.Cleanup(l.CloseIdleConnections)
	return l
}

func TestHTTPAuthProxy(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Proxy-Authorization") != "" {
			t.Errorf("Proxy-Authorization reached the origin server")
		}
		io.WriteString(w, "via proxy")
	}))
	defer origin.Close()
	tlsOrigin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "tunnelled")
	}))
	defer tlsOrigin.Close()
	px := &authProxy{want: "pu:pp"}
	proxySrv := httptest.NewServer(px)
	defer proxySrv.Close()

	for _, target := range []string{origin.URL + "/", tlsOrigin.URL + "/"} {
		p := &promptRec{answers: []AuthAnswer{{Username: "pu", Password: "pp", OK: true}}}
		l := proxiedLoader(t, proxySrv.URL, tlsOrigin)
		l.AuthPrompt = p.prompt
		resp := fetchURL(t, l, context.Background(), Request{URL: mustURL(t, target), Dest: DestDocument})
		if resp.Status != 200 || p.n() != 1 {
			t.Fatalf("%s: status %d prompts %d", target, resp.Status, p.n())
		}
		pr := p.prompts[0]
		if !pr.Proxy || pr.Origin != proxySrv.URL || pr.Realm != "corp proxy" || !pr.Insecure {
			t.Errorf("%s: prompt %+v", target, pr)
		}
		// subresources then go through with the stored credentials
		page := mustURL(t, target)
		resp = fetchURL(t, l, context.Background(), Request{URL: mustURL(t, target+"img"), Dest: DestImage, Initiator: page, TopLevel: page, Cache: CacheNoStore})
		if resp.Status != 200 || p.n() != 1 {
			t.Fatalf("%s: subresource status %d", target, resp.Status)
		}
		// without credentials, a subresource does not prompt
		l2 := proxiedLoader(t, proxySrv.URL, tlsOrigin)
		p2 := &promptRec{answers: []AuthAnswer{{Username: "pu", Password: "pp", OK: true}}}
		l2.AuthPrompt = p2.prompt
		r2, err := l2.Fetch(context.Background(), Request{URL: mustURL(t, target+"img"), Dest: DestImage, Initiator: page, TopLevel: page})
		if p2.n() != 0 || err == nil && r2.Status == 200 {
			t.Fatalf("%s: subresource prompted (%d) or passed", target, p2.n())
		}
	}
	// cancelled CONNECT challenge: an error, not an empty page
	l := proxiedLoader(t, proxySrv.URL, tlsOrigin)
	l.AuthPrompt = (&promptRec{}).prompt
	if _, err := l.Fetch(context.Background(), Request{URL: mustURL(t, tlsOrigin.URL+"/"), Dest: DestDocument}); err == nil || !strings.Contains(err.Error(), "proxy authentication") {
		t.Fatalf("err = %v", err)
	}
}
