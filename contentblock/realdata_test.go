package contentblock

// Measurements with real filter lists and recorded pages. Skipped unless
// CONTENTBLOCK_LISTS names a directory with easylist.txt and
// easyprivacy.txt (the lists are not part of the repository: licences
// and size); CONTENTBLOCK_ARCHIVES may name perfbench archives
// (comma-separated .zip paths) whose recorded requests are checked.

import (
	"archive/zip"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/publicsuffix"

	"browser/netload"
)

func realLists(t testing.TB) map[string][]byte {
	dir := os.Getenv("CONTENTBLOCK_LISTS")
	if dir == "" {
		t.Skip("CONTENTBLOCK_LISTS not set")
	}
	out := map[string][]byte{}
	for _, n := range []string{"easylist", "easyprivacy"} {
		b, err := os.ReadFile(filepath.Join(dir, n+".txt"))
		if err != nil {
			t.Skip(err)
		}
		out[n] = b
	}
	return out
}

func buildReal(t testing.TB) (*Engine, time.Duration) {
	lists := realLists(t)
	start := time.Now()
	b := NewBuilder()
	b.AddList("easylist", lists["easylist"])
	b.AddList("easyprivacy", lists["easyprivacy"])
	e := b.Build()
	return e, time.Since(start)
}

type archReq struct {
	r      Request
	status int
	bytes  int
}

// archiveRequests reads the recorded requests of a perfbench archive
// with a request type guessed from the response Content-Type.
func archiveRequests(t testing.TB, path string) (string, []archReq) {
	z, err := zip.OpenReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	var meta struct {
		URL     string `json:"url"`
		Entries []struct {
			Method string              `json:"method"`
			URL    string              `json:"url"`
			Status int                 `json:"status"`
			Header map[string][]string `json:"header"`
			Body   string              `json:"body"`
			Size   int                 `json:"size"`
		} `json:"entries"`
	}
	for _, f := range z.File {
		if f.Name == "meta.json" {
			rc, _ := f.Open()
			json.NewDecoder(rc).Decode(&meta)
			rc.Close()
		}
	}
	sizes := map[string]int{}
	for _, f := range z.File {
		sizes[f.Name] = int(f.UncompressedSize64)
	}
	pu, _ := url.Parse(meta.URL)
	page := strings.ToLower(pu.Hostname())
	pageSite, _ := publicsuffix.EffectiveTLDPlusOne(page)
	var out []archReq
	for _, en := range meta.Entries {
		u, err := url.Parse(en.URL)
		if err != nil || en.URL == meta.URL {
			continue
		}
		if strings.Contains(u.Host, "google.com") && strings.HasPrefix(u.Path, "/time/") || strings.Contains(u.Host, "update.googleapis") {
			continue // Chromium's own background requests
		}
		ct := ""
		if v := en.Header["Content-Type"]; len(v) > 0 {
			ct = strings.ToLower(v[0])
		}
		typ := TypeOther
		switch {
		case strings.Contains(ct, "javascript") || strings.Contains(ct, "ecmascript"):
			typ = TypeScript
		case strings.Contains(ct, "css"):
			typ = TypeStylesheet
		case strings.HasPrefix(ct, "image/"):
			typ = TypeImage
		case strings.HasPrefix(ct, "font/") || strings.Contains(ct, "font"):
			typ = TypeFont
		case strings.Contains(ct, "html"):
			typ = TypeSubdocument
		case strings.Contains(ct, "json") || strings.Contains(ct, "xml") || strings.HasPrefix(ct, "text/plain"):
			typ = TypeXHR
		case strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/"):
			typ = TypeMedia
		}
		if en.Method == "POST" {
			typ = TypeXHR
		}
		host := strings.ToLower(u.Hostname())
		third := !(host == pageSite || strings.HasSuffix(host, "."+pageSite))
		out = append(out, archReq{r: Request{URL: en.URL, Type: typ, SourceHost: page, ThirdParty: third}, status: en.Status})
	}
	return meta.URL, out
}

func TestRealListsStats(t *testing.T) {
	runtime.GC()
	var m0, m1 runtime.MemStats
	runtime.ReadMemStats(&m0)
	e, dur := buildReal(t)
	runtime.GC()
	runtime.ReadMemStats(&m1)
	st := e.Stats()
	t.Logf("build: %v; %+v", dur, st)
	t.Logf("heap after build (live, incl. builder garbage collected): %.1f MiB", float64(int64(m1.HeapAlloc)-int64(m0.HeapAlloc))/(1<<20))
	data := e.Encode("x")
	t.Logf("encoded: %.2f MiB", float64(len(data))/(1<<20))
	e = nil
	runtime.GC()
	runtime.ReadMemStats(&m0)
	start := time.Now()
	d, _, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	dec := time.Since(start)
	runtime.GC()
	runtime.ReadMemStats(&m1)
	t.Logf("decode: %v; decoded engine heap: %.1f MiB", dec, float64(int64(m1.HeapAlloc)-int64(m0.HeapAlloc))/(1<<20))
	start = time.Now()
	sheet, _ := d.genericSheet()
	t.Logf("generic sheet: %d rules, parsed in %v", len(sheet.Rules), time.Since(start))
	runtime.KeepAlive(d)
}

func TestRealArchives(t *testing.T) {
	arch := os.Getenv("CONTENTBLOCK_ARCHIVES")
	if arch == "" {
		t.Skip("CONTENTBLOCK_ARCHIVES not set")
	}
	e, _ := buildReal(t)
	for _, p := range strings.Split(arch, ",") {
		page, reqs := archiveRequests(t, p)
		blocked := map[ReqType]int{}
		total := map[ReqType]int{}
		hosts := map[string]int{}
		nb := 0
		for _, r := range reqs {
			total[r.r.Type]++
			if d := e.Check(&r.r); d.Blocked {
				blocked[r.r.Type]++
				nb++
				u, _ := url.Parse(r.r.URL)
				hosts[u.Hostname()]++
			}
		}
		var hs []string
		for h, n := range hosts {
			hs = append(hs, h+"="+itoa(n))
		}
		sort.Strings(hs)
		var types []string
		for typ, n := range total {
			types = append(types, typ.String()+":"+itoa(blocked[typ])+"/"+itoa(n))
		}
		sort.Strings(types)
		t.Logf("%s (%s): %d of %d requests blocked; by type %v", filepath.Base(p), page, nb, len(reqs), types)
		if len(hs) > 40 {
			hs = hs[:40]
		}
		t.Logf("  blocked hosts: %s", strings.Join(hs, " "))
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func BenchmarkRealCheck(b *testing.B) {
	arch := os.Getenv("CONTENTBLOCK_ARCHIVES")
	if arch == "" {
		b.Skip("CONTENTBLOCK_ARCHIVES not set")
	}
	e, _ := buildReal(b)
	var reqs []Request
	for _, p := range strings.Split(arch, ",") {
		_, rs := archiveRequests(b, p)
		for _, r := range rs {
			reqs = append(reqs, r.r)
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Check(&reqs[i%len(reqs)])
	}
}

func BenchmarkRealBuild(b *testing.B) {
	lists := realLists(b)
	for i := 0; i < b.N; i++ {
		bl := NewBuilder()
		bl.AddList("easylist", lists["easylist"])
		bl.AddList("easyprivacy", lists["easyprivacy"])
		bl.Build()
	}
}

func BenchmarkRealDecode(b *testing.B) {
	e, _ := buildReal(b)
	data := e.Encode("x")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		Decode(data)
	}
}

func TestRealBuckets(t *testing.T) {
	e, _ := buildReal(t)
	ix := &e.idx[idxBlock]
	type bk struct {
		n  int
		ex string
	}
	var bs []bk
	for s := range ix.tokKeys {
		n := int(ix.tokOff[s+1] - ix.tokOff[s])
		if n > 0 {
			bs = append(bs, bk{n, e.pattern(&e.filters[ix.tokIDs[ix.tokOff[s]]])})
		}
	}
	sort.Slice(bs, func(i, j int) bool { return bs[i].n > bs[j].n })
	for _, b := range bs[:min(20, len(bs))] {
		t.Logf("%5d %s", b.n, b.ex)
	}
	t.Logf("buckets %d, noTok %d", len(bs), len(ix.noTok))
	for _, id := range ix.noTok {
		t.Logf("notok: %q", e.pattern(&e.filters[id]))
	}
}

// BenchmarkRealDecide measures the whole per-request path of the
// Service (page lookup, Check, removeparam, request log).
func BenchmarkRealDecide(b *testing.B) {
	arch := os.Getenv("CONTENTBLOCK_ARCHIVES")
	if arch == "" {
		b.Skip("CONTENTBLOCK_ARCHIVES not set")
	}
	e, _ := buildReal(b)
	s := New(Options{})
	s.eng.Store(e)
	type rq struct {
		ctx context.Context
		req *netload.Request
	}
	var reqs []rq
	for _, p := range strings.Split(arch, ",") {
		page, rs := archiveRequests(b, p)
		top, _ := url.Parse(page)
		ctx := WithPage(context.Background(), s.NewPage(top, nil))
		for _, r := range rs {
			u, err := url.Parse(r.r.URL)
			if err != nil {
				continue
			}
			dest := netload.DestEmpty
			switch r.r.Type {
			case TypeScript:
				dest = netload.DestScript
			case TypeImage:
				dest = netload.DestImage
			case TypeStylesheet:
				dest = netload.DestStyle
			case TypeFont:
				dest = netload.DestFont
			case TypeSubdocument:
				dest = netload.DestIframe
			}
			reqs = append(reqs, rq{ctx, &netload.Request{URL: u, Dest: dest, Initiator: top, TopLevel: top}})
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := reqs[i%len(reqs)]
		s.Decide(r.ctx, r.req, r.req.URL)
	}
}

// BenchmarkRealBlock measures Service.Block (the pre-Decide path).
func BenchmarkRealBlock(b *testing.B) {
	arch := os.Getenv("CONTENTBLOCK_ARCHIVES")
	if arch == "" {
		b.Skip("CONTENTBLOCK_ARCHIVES not set")
	}
	e, _ := buildReal(b)
	s := New(Options{})
	s.eng.Store(e)
	type rq struct {
		ctx context.Context
		req *netload.Request
	}
	var reqs []rq
	for _, p := range strings.Split(arch, ",") {
		page, rs := archiveRequests(b, p)
		top, _ := url.Parse(page)
		ctx := WithPage(context.Background(), s.NewPage(top, nil))
		for _, r := range rs {
			u, err := url.Parse(r.r.URL)
			if err != nil {
				continue
			}
			dest := netload.DestEmpty
			switch r.r.Type {
			case TypeScript:
				dest = netload.DestScript
			case TypeImage:
				dest = netload.DestImage
			case TypeStylesheet:
				dest = netload.DestStyle
			case TypeFont:
				dest = netload.DestFont
			case TypeSubdocument:
				dest = netload.DestIframe
			}
			reqs = append(reqs, rq{ctx, &netload.Request{URL: u, Dest: dest, Initiator: top, TopLevel: top}})
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		r := reqs[i%len(reqs)]
		s.Block(r.ctx, r.req, r.req.URL, netload.BlockFetch)
	}
}

// TestRealListsGoogleConsent reports which real list rule blocks Google's
// consent page's logging request (the consent choice loops when it
// fails) and checks that the starter list answers it with the empty
// stand-in there and nowhere else.
func TestRealListsGoogleConsent(t *testing.T) {
	lists := realLists(t)
	b := NewBuilder()
	b.AddList(BuiltinID, []byte(starterList))
	b.AddList("easylist", lists["easylist"])
	b.AddList("easyprivacy", lists["easyprivacy"])
	e := b.Build()
	for _, c := range []struct {
		src      string
		typ      ReqType
		redirect string
	}{
		{"consent.google.com", TypeXHR, "noop.txt"},
		{"consent.google.com", TypePing, "noop.txt"},
		{"consent.youtube.com", TypeXHR, "noop.txt"},
		{"translate.google.com", TypeXHR, ""},
	} {
		d := e.Check(&Request{URL: consentLogURL, Type: c.typ, SourceHost: c.src})
		t.Logf("%s from %s (%v): blocked=%v rule=%q list=%s redirect=%q", consentLogURL, c.src, c.typ, d.Blocked, e.RuleText(d), e.RuleList(d), d.Redirect)
		if d.Blocked && d.Redirect != c.redirect {
			t.Errorf("%s %v: redirect %q, want %q", c.src, c.typ, d.Redirect, c.redirect)
		}
	}
}

// TestRealListsScriptlets exercises all downloaded catalog lists when
// CONTENTBLOCK_LISTS points to a directory holding them.
func TestRealListsScriptlets(t *testing.T) {
	dir := os.Getenv("CONTENTBLOCK_LISTS")
	if dir == "" {
		t.Skip("CONTENTBLOCK_LISTS not set")
	}
	b := NewBuilder()
	loaded := 0
	for _, info := range Catalog {
		if info.Threat != ThreatNone {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, info.ID+".txt"))
		if err != nil {
			continue
		}
		ls := b.AddList(info.ID, data)
		t.Logf("%-16s: net=%6d cos=%6d scr=%5d ign=%5d", info.ID, ls.Network, ls.Cosmetic, ls.Scriptlets, ls.Ignored)
		loaded++
	}
	if loaded == 0 {
		t.Skip("no catalog list files in CONTENTBLOCK_LISTS")
	}
	e := b.Build()
	st := e.Stats()
	t.Logf("engine: net=%d cos=%d scr=%d ign=%d mem=%.2f MiB", st.Network, st.Cosmetic, st.Scriptlets, st.Ignored, float64(st.ApproxMemBytes)/(1<<20))
	for _, h := range []string{"www.youtube.com", "m.youtube.com", "youtube-nocookie.com", "youtube.com"} {
		sc := e.ScriptletsFor(h)
		t.Logf("%-22s -> %d scriptlets", h, len(sc))
	}
	allocs := testing.AllocsPerRun(200, func() {
		if s := e.ScriptletsFor("no-scriptlets-here.example.org"); s != nil {
			t.Fatal("unexpected scriptlets")
		}
	})
	if allocs != 0 {
		t.Errorf("zero-alloc check failed on full real lists: %.1f allocs/run", allocs)
	}
	enc := e.Encode("real")
	e2, _, err := Decode(enc)
	if err != nil {
		t.Fatalf("Decode full real lists: %v", err)
	}
	if len(e.ScriptletsFor("www.youtube.com")) != len(e2.ScriptletsFor("www.youtube.com")) {
		t.Errorf("round-trip mismatch on www.youtube.com")
	}
}
