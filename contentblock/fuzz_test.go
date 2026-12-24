package contentblock

import (
	"hash/crc32"
	"strings"
	"testing"

	"browser/html"
)

var fuzzSeeds = []string{
	"##a[href^=\"https://ads.example.com/\"]\n##div[data-ad-slot]\n##[id^=\"google_ads\"] > img\n##[class^=\"ad-\" i]\n",
	"||ads.example^\n##.ad\n",
	"@@||x.com^$document\n||y.com/a*b^c|$script,third-party,domain=a.com|~b.a.com\n",
	"/ads\\d+/$image,match-case\n/(?=x)/\n|https://a*^\n",
	"example.com,~a.example.com##div[id^=\"ad\"] > .x\nexample.com#@#.y\n~z.com##.q\n",
	"!#if env_x\n||a^\n!#else\n||b^\n!#endif\n!#if !(x)\n",
	"##+js(x)\n##.a:has-text(b)\n#?#.c\n#$#d\nexample.com##^script\n",
	"0.0.0.0 tracker.example\n127.0.0.1 localhost\n",
	"$script,domain=a.com\n*$image\n||*\n|\n||\n^\n**\n",
	"##a[href*=\"x\"\n##.a{}\n##.b;c\n###d)\n##[x='y]'\n",
	"||a.com^$redirect=noop.js\n||b.com^$popup\n||c.com^$1p,3p\n||d.com^$~script,~image\n",
	"||a.com^$script,redirect=noop.js:5\n@@||a.com^$redirect-rule\n*$image,redirect-rule=1x1.gif,domain=x.*\n",
	"$removeparam=utm_source\n$removeparam=/^utm_/i\n@@||a.com^$removeparam\n||b.com^$removeparam,badfilter\n",
	"google.*,~google.fr##.ad\n||x.com^$domain=google.*|~mail.google.*,important\n||y.com^$empty\n",
	"a.com##div:has-text(/ad/i):upward(2)\na.com#?#p:-abp-contains(x)\na.com##.b:style(color:red)\na.com#@#div:has-text(/ad/i):upward(2)\na.com##.ov:remove()\n",
	"a.com,~b.a.com##.x\n~c.com##.y\na.b.c.d.e.f.g.h.i.j.k.l.m.n.o.p.q.r.s##.deep\n*$ping\n||t.com^$ping,beacon\n",
	"www.youtube.com##+js(set, ytInitialPlayerResponse.adPlacements, undefined)\nwww.youtube.com##+js(trusted-rpfr, '\"adPlacements\"', '\"no_ads\"', player?)\nexample.com,~sub.example.com##+js(nostif, /a\\,b/, 100)\ngoogle.*##+js(aopr, x)\nexample.com#@#+js()\n",
}

var fuzzURLs = []string{
	"https://ads.example/x.js", "https://www.x.com/a/b?c=d#e", "http://a.com:8080/", "https://[::1]/x",
	"https://user:pw@b.a.com/ads123", "wss://y.com/sock", "https://ADS.EXAMPLE/X.JS",
}

var fuzzProcDoc = html.ParseString(`<!doctype html><body><div class="ad b"><p>ad text</p><span class=x>y</span></div></body>`, html.ParseOptions{})

func FuzzParse(f *testing.F) {
	for _, s := range fuzzSeeds {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, list string) {
		if len(list) > 1<<16 {
			return
		}
		b := NewBuilder()
		b.AddList("f", []byte(list))
		e := b.Build()
		for _, u := range fuzzURLs {
			for _, typ := range []ReqType{TypeScript, TypeImage, TypeDocument, TypeSubdocument} {
				r := &Request{URL: u, Type: typ, SourceHost: "www.google.co.uk", ThirdParty: true}
				d := e.Check(r)
				e.RuleText(d)
				e.RuleList(d)
				if d.Redirect != "" {
					if res, ok := LookupResource(d.Redirect); !ok || res.Types&typ == 0 {
						t.Fatalf("redirect to %q for %v", d.Redirect, typ)
					}
				}
				if nu, d2, ok := e.RemoveParams(r); ok && (len(nu) > len(u) || e.RuleText(d2) == "") {
					t.Fatalf("removeparam %q -> %q", u, nu)
				}
			}
			e.CheckPage(u, "", false)
		}
		for _, is := range CheckRules(list) {
			if is.Status == RuleOK {
				if k, _, _ := parseLine(strings.TrimSpace(is.Text)); k == lineSkip {
					t.Fatalf("CheckRules: %q ok but skipped", is.Text)
				}
			}
		}
		c := e.Cosmetic("www.example.com", PageFlags{})
		c.NoteElement("a b ad x q", "d")
		c.NoteElement("ad-box x", "google_ads_1")
		c.NoteAttr("href", "https://ads.example.com/x")
		c.NoteAttr("data-ad-slot", "1")
		for _, s := range c.Sheets() {
			_ = s
		}
		c.AttrMatters("class", "a", "b", true, true)
		c.Relational()
		for _, h := range []string{"a.com", "a.b.c.d.e.f.g.h.i.j.k.l.m.n.o.p.q.r.s"} {
			ca := e.Cosmetic(h, PageFlags{})
			for _, p := range ca.Procedurals() {
				p.Select(&fuzzProcDoc.Node, &ProcEnv{Budget: &ProcBudget{Visits: 5000, Text: 1 << 14}})
			}
			ca.Sheets()
		}
		data := e.Encode("m")
		d, _, err := Decode(data)
		if err != nil {
			t.Fatalf("round trip: %v", err)
		}
		for _, u := range fuzzURLs {
			r := &Request{URL: u, Type: TypeScript, SourceHost: "a.com", ThirdParty: true}
			if e.Check(r).Blocked != d.Check(r).Blocked {
				t.Fatalf("decoded engine differs on %s", u)
			}
		}
		for _, h := range []string{"www.youtube.com", "www.example.com", "sub.example.com", "www.google.co.uk"} {
			s1, s2 := e.ScriptletsFor(h), d.ScriptletsFor(h)
			if len(s1) != len(s2) {
				t.Fatalf("decoded scriptlets differ on %s: %d vs %d", h, len(s1), len(s2))
			}
		}
		// every injected selector is safe to splice into a sheet
		for _, sel := range c.Selectors() {
			if strings.ContainsAny(sel, "{};") || !balanced(sel) {
				t.Fatalf("unsafe selector %q", sel)
			}
		}
	})
}

// FuzzRemoveParams checks URL rewriting on arbitrary URLs: never
// longer, never a panic, idempotent.
func FuzzRemoveParams(f *testing.F) {
	b := NewBuilder()
	b.AddList("f", []byte("$removeparam=utm_source\n$removeparam=/^(fbclid|gclid)=/\n||all.com^$removeparam\n"))
	e := b.Build()
	for _, u := range []string{"https://a.com/?utm_source=1&b=2#f", "https://all.com/?a&b&&c=", "https://x.com/?fbclid=1", "https://x.com/??&#?", "https://a.com/x?utm_source=1#?utm_source=2"} {
		f.Add(u)
	}
	f.Fuzz(func(t *testing.T, u string) {
		r := &Request{URL: u, Type: TypeScript, SourceHost: "a.com"}
		nu, _, ok := e.RemoveParams(r)
		if !ok {
			return
		}
		if len(nu) >= len(u) {
			t.Fatalf("%q -> %q", u, nu)
		}
		if nu2, _, ok := e.RemoveParams(&Request{URL: nu, Type: TypeScript, SourceHost: "a.com"}); ok {
			t.Fatalf("not idempotent: %q -> %q -> %q", u, nu, nu2)
		}
	})
}

func FuzzDecode(f *testing.F) {
	b := NewBuilder()
	b.AddList("f", []byte(strings.Join(fuzzSeeds, "\n")))
	good := b.Build().Encode("m")
	f.Add(good)
	f.Add([]byte("CBLKENG\x04"))
	f.Fuzz(func(t *testing.T, data []byte) {
		// the checksum rejects most mutations; fix it up so the
		// structural validation is exercised too
		for _, in := range [][]byte{data, withCRC(data)} {
			e, _, err := Decode(in)
			if err != nil {
				continue
			}
			for _, u := range fuzzURLs {
				e.Check(&Request{URL: u, Type: TypeScript, SourceHost: "a.com"})
				e.CheckPage(u, "", false)
			}
			c := e.Cosmetic("www.example.com", PageFlags{})
			c.NoteElement("a b ad x q", "d")
			c.Sheets()
			_ = e.ScriptletsFor("www.youtube.com")
			_ = e.ScriptletsFor("www.google.co.uk")
		}
	})
}

func withCRC(data []byte) []byte {
	if len(data) < 4 {
		return data
	}
	out := append([]byte(nil), data...)
	body := out[:len(out)-4]
	sum := crc32IEEE(body)
	out[len(out)-4], out[len(out)-3], out[len(out)-2], out[len(out)-1] = byte(sum), byte(sum>>8), byte(sum>>16), byte(sum>>24)
	return out
}

func crc32IEEE(b []byte) uint32 { return crc32.ChecksumIEEE(b) }
