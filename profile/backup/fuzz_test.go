package backup

import (
	"testing"

	"browser/profile"
	"browser/profile/vault"
)

// FuzzContents feeds arbitrary decrypted documents through the strict
// parser, the summary and Apply (both modes) into in-memory stores: no
// panic, no hang, bounded results.
func FuzzContents(f *testing.F) {
	f.Add([]byte(`{"format":"browser-go-profile","version":1}`))
	f.Add([]byte(`{"format":"ombrine-profile","version":1}`))
	f.Add([]byte(`{"format":"browser-go-profile","version":1,"bookmarks":[{"id":3,"title":"F","parent":1,"folder":true},{"id":4,"url":"https://a/","title":"A","parent":3},{"id":5,"url":"https://b/","parent":5}],` +
		`"history":[{"url":"https://a/","title":"A","time":"2026-01-01T00:00:00Z"},{"url":"","time":"0001-01-01T00:00:00Z"}],` +
		`"passwords":{"logins":[{"id":"x","origin":"https://a","username":"u","password":"p","created":"2026-01-01T00:00:00Z","changed":"2026-01-01T00:00:00Z"}],"never":["https://n"],"addresses":[{"id":"y","city":"Paris","created":"2026-01-01T00:00:00Z"}]},` +
		`"settings":{"theme":"dark","sites":{"a.example":{"javaScript":"allow"},"bad host":{"zoom":99}},"x":{"y":[1,2]}},` +
		`"filters":{"myFilters":"||a^\nexample.com##.ad","userStyles":{"a.example":"body{}"}}}`))
	f.Add([]byte(`{"format":"browser-go-profile","version":1,"bookmarks":[{"id":3,"parent":4,"folder":true},{"id":4,"parent":3,"folder":true}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		c, err := parseContents(data)
		if err != nil {
			return
		}
		b := &Backup{c: c}
		_ = b.Summary()
		for _, mode := range []Mode{Merge, Replace} {
			p := profile.OpenInMemory()
			v := vault.OpenMemory(vault.Options{})
			fs := &memFilters{}
			b.Apply(Sources{Profile: p, Vault: v, Filters: fs}, All(), mode)
			if p.Bookmarks().Len() > profile.MaxBookmarks || p.History().Len() > profile.MaxHistoryVisits || v.Count() > vault.MaxLogins {
				t.Fatal("limits exceeded")
			}
			p.Close()
		}
	})
}

// FuzzHeader checks the fixed header parser and the rejection path of
// OpenBytes before key derivation.
func FuzzHeader(f *testing.F) {
	c := &Contents{Format: contentsFormat, Version: FormatVersion}
	sealed, err := Seal(c, pass, MinIterations)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(sealed)
	f.Add([]byte(Magic))
	f.Fuzz(func(t *testing.T, data []byte) {
		h, err := parseHeader(data)
		if err != nil {
			return
		}
		if h.iter < MinIterations || h.iter > MaxIterations || len(h.salt) != 16 || len(h.nonce) != 12 {
			t.Fatalf("bad header accepted: %+v", h)
		}
	})
}
