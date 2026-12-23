package contentblock

import (
	"hash/crc32"
	"strings"
	"testing"
)

var fuzzSeeds = []string{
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
}

var fuzzURLs = []string{
	"https://ads.example/x.js", "https://www.x.com/a/b?c=d#e", "http://a.com:8080/", "https://[::1]/x",
	"https://user:pw@b.a.com/ads123", "wss://y.com/sock", "https://ADS.EXAMPLE/X.JS",
}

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
				e.Check(&Request{URL: u, Type: typ, SourceHost: "a.com", ThirdParty: true})
			}
			e.CheckPage(u, "", false)
		}
		c := e.Cosmetic("www.example.com", PageFlags{})
		c.NoteElement("a b ad x q", "d")
		for _, s := range c.Sheets() {
			_ = s
		}
		c.AttrMatters("class", "a", "b", true, true)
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
		// every injected selector is safe to splice into a sheet
		for _, sel := range c.Selectors() {
			if strings.ContainsAny(sel, "{};") || !balanced(sel) {
				t.Fatalf("unsafe selector %q", sel)
			}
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
