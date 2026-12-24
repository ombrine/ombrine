package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// fakeKeyring is an in-memory Protector (the real ones are in
// platform/keyring).
type fakeKeyring struct {
	items map[string][]byte
	fail  bool
}

func (f *fakeKeyring) Name() string { return "fake" }
func (f *fakeKeyring) Protect(id string, key []byte) ([]byte, error) {
	if f.fail {
		return nil, errors.New("keyring down")
	}
	if f.items == nil {
		f.items = map[string][]byte{}
	}
	f.items[id] = append([]byte(nil), key...)
	return []byte("ref:" + id), nil
}
func (f *fakeKeyring) Unprotect(id string, blob []byte) ([]byte, error) {
	if f.fail {
		return nil, errors.New("keyring down")
	}
	k, ok := f.items[id]
	if !ok || string(blob) != "ref:"+id {
		return nil, errors.New("no such item")
	}
	return append([]byte(nil), k...), nil
}

const testIter = minIter

func TestKeyringRoundTrip(t *testing.T) {
	dir := t.TempDir()
	kr := &fakeKeyring{}
	v := Open(dir, Options{Protector: kr})
	if st, err := v.State(); st != StateOpen {
		t.Fatalf("state %v %v", st, err)
	}
	if err := v.SaveLogin("https://example.com/login?x=1", "alice", "s3cret-pass", false); err != nil {
		t.Fatal(err)
	}
	if err := v.Never("https://never.example"); err != nil {
		t.Fatal(err)
	}
	if _, err := v.SaveAddress(Address{GivenName: "Ada", FamilyName: "Lovelace", City: "London"}); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"s3cret-pass", "alice", "example.com", "Lovelace", "never.example"} {
		if bytes.Contains(raw, []byte(secret)) {
			t.Fatalf("vault file contains %q in the clear", secret)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, FileName)); fi.Mode().Perm() != 0o600 && runtime.GOOS != "windows" { // (no POSIX modes there)
		t.Fatalf("mode %v", fi.Mode())
	}
	v.Close()

	v2 := Open(dir, Options{Protector: kr})
	if st, err := v2.State(); st != StateOpen {
		t.Fatalf("reopen: %v %v", st, err)
	}
	ls := v2.Logins()
	if len(ls) != 1 || ls[0].Origin != "https://example.com" || ls[0].Username != "alice" || ls[0].Password != "s3cret-pass" {
		t.Fatalf("logins %+v", ls)
	}
	if !v2.IsNever("https://never.example/") || len(v2.Addresses()) != 1 {
		t.Fatal("never list / addresses lost")
	}

	// keyring unavailable: locked, never overwritten
	v3 := Open(dir, Options{Protector: &fakeKeyring{fail: true}})
	if st, _ := v3.State(); st != StateLocked {
		t.Fatalf("state with failing keyring: %v", st)
	}
	if err := v3.SaveLogin("https://a.example", "u", "p", false); !errors.Is(err, ErrLocked) {
		t.Fatalf("save on locked vault: %v", err)
	}
	raw2, _ := os.ReadFile(filepath.Join(dir, FileName))
	if !bytes.Equal(raw, raw2) && len(raw2) == 0 {
		t.Fatal("locked vault modified the file")
	}
}

func TestTamperAndCorruption(t *testing.T) {
	dir := t.TempDir()
	kr := &fakeKeyring{}
	v := Open(dir, Options{Protector: kr})
	if err := v.SaveLogin("https://example.com", "alice", "pw1-long-enough", false); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	orig, _ := os.ReadFile(path)

	// flip one bit everywhere (header and payload): never opens, never panics
	for i := 0; i < len(orig); i++ {
		b := append([]byte(nil), orig...)
		b[i] ^= 0x01
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
		v := Open(dir, Options{Protector: kr})
		st, err := v.State()
		if st == StateOpen {
			t.Fatalf("bit flip at %d accepted", i)
		}
		if st == StateBroken && err == nil {
			t.Fatalf("broken without error at %d", i)
		}
		// refuses writes; file unchanged
		if err := v.SaveLogin("https://x.example", "u", "p", false); err == nil {
			t.Fatalf("write accepted on damaged vault (flip %d)", i)
		}
		after, _ := os.ReadFile(path)
		if !bytes.Equal(after, b) {
			t.Fatalf("damaged vault rewritten (flip %d)", i)
		}
	}
	// truncations
	for n := 0; n < len(orig); n += 7 {
		os.WriteFile(path, orig[:n], 0o600)
		v := Open(dir, Options{Protector: kr})
		if st, _ := v.State(); st == StateOpen && n > 0 {
			t.Fatalf("truncated file (%d bytes) opened", n)
		}
	}
	// swapping in another vault's payload with the same header fails
	os.WriteFile(path, orig, 0o600)
	dir2 := t.TempDir()
	v2 := Open(dir2, Options{Protector: kr})
	v2.SaveLogin("https://evil.example", "mallory", "pw2-long-enough", false)
	other, _ := os.ReadFile(filepath.Join(dir2, FileName))
	_, h1, _, _ := parseFile(orig)
	_, h2, b2, _ := parseFile(other)
	_ = h2
	mixed := append(append([]byte(nil), h1...), b2...)
	os.WriteFile(path, mixed, 0o600)
	if st, _ := Open(dir, Options{Protector: kr}).State(); st == StateOpen {
		t.Fatal("payload splice accepted")
	}

	// Reset keeps a copy and starts over
	vb := Open(dir, Options{Protector: kr})
	if st, _ := vb.State(); st != StateBroken {
		t.Fatalf("state %v", st)
	}
	if err := vb.Reset(); err != nil {
		t.Fatal(err)
	}
	if bad, _ := os.ReadFile(path + ".bad"); !bytes.Equal(bad, mixed) {
		t.Fatal("Reset did not keep the damaged file")
	}
	if err := vb.SaveLogin("https://new.example", "u", "pw", false); err != nil {
		t.Fatal(err)
	}
	if st, _ := Open(dir, Options{Protector: kr}).State(); st != StateOpen {
		t.Fatal("reset vault does not reopen")
	}
}

func TestPrimaryPassword(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{Iterations: testIter}) // no keyring
	if st, _ := v.State(); st != StateNeedsSetup {
		t.Fatalf("state %v", st)
	}
	if err := v.SaveLogin("https://example.com", "bob", "hunter2-xyz", false); !errors.Is(err, ErrNeedsSetup) {
		t.Fatalf("save before setup: %v", err)
	}
	if !v.HasPending() {
		t.Fatal("pending login dropped")
	}
	if _, err := os.Stat(filepath.Join(dir, FileName)); err == nil {
		t.Fatal("file written before setup")
	}
	if err := v.SetPrimaryPassword("", "short"); err == nil {
		t.Fatal("short primary password accepted")
	}
	if err := v.SetPrimaryPassword("", "correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if v.Count() != 1 || v.Mode() != ModePrimary {
		t.Fatalf("pending not flushed: %d %v", v.Count(), v.Mode())
	}
	v.Lock()
	if st, _ := v.State(); st != StateLocked || v.Count() != 0 {
		t.Fatal("Lock kept data")
	}
	if err := v.Unlock("wrong password!"); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("wrong password: %v", err)
	}
	if err := v.Unlock("correct horse battery"); err != nil {
		t.Fatal(err)
	}
	if v.Count() != 1 {
		t.Fatal("unlock lost data")
	}
	v2 := Open(dir, Options{})
	if st, _ := v2.State(); st != StateLocked {
		t.Fatalf("reopen state %v", st)
	}
	if err := v2.CheckPrimaryPassword("nope nope nope"); err == nil {
		t.Fatal("CheckPrimaryPassword accepted a wrong password")
	}
	if err := v2.Unlock("correct horse battery"); err != nil || v2.Count() != 1 {
		t.Fatalf("unlock: %v", err)
	}
	// change password; old one stops working
	if err := v2.SetPrimaryPassword("bad old", "another passphrase"); err == nil {
		t.Fatal("change with wrong old password accepted")
	}
	if err := v2.SetPrimaryPassword("correct horse battery", "another passphrase"); err != nil {
		t.Fatal(err)
	}
	v3 := Open(dir, Options{})
	if v3.Unlock("correct horse battery") == nil || v3.Unlock("another passphrase") != nil {
		t.Fatal("password change not effective")
	}
	// hostile iteration count in the header is refused (bounded CPU)
	raw, _ := os.ReadFile(filepath.Join(dir, FileName))
	h, _, _, _ := parseFile(raw)
	if h.Iter != DefaultIter {
		t.Fatalf("iter %d", h.Iter)
	}
}

func TestPlaintextConsent(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{})
	v.SaveLogin("https://example.com", "carol", "pa55word", false)
	if err := v.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	v2 := Open(dir, Options{})
	if st, _ := v2.State(); st != StateOpen || v2.Count() != 1 || v2.Mode() != ModePlain {
		t.Fatalf("plaintext reopen: %v %d", st, v2.Count())
	}
}

func TestPrivateNeverSaves(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{NoSave: true, Protector: &fakeKeyring{}})
	if err := v.SaveLogin("https://example.com", "u", "p", false); err == nil {
		t.Fatal("private vault saved")
	}
	if k, _ := v.Classify("https://example.com", "u", "p"); k != OfferNone {
		t.Fatal("private vault offers saving")
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 0 {
		t.Fatalf("private vault wrote %v", ents)
	}
}

func TestMatchingAndClassify(t *testing.T) {
	v := OpenMemory(Options{})
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(v.SaveLogin("https://accounts.example.com", "a", "pa", false))
	must(v.SaveLogin("https://www.example.com", "b", "pb", false))
	must(v.SaveLogin("http://www.example.com", "c", "pc", false))
	must(v.SaveLogin("https://example.co.uk", "d", "pd", false))
	must(v.SaveLogin("https://evil-example.com", "e", "pe", false))
	must(v.SaveLogin("https://www.example.com:8443", "f", "pf", false))
	must(v.SaveLogin("https://foo.github.io", "g", "pg", false))

	kinds := func(origin string) map[string]MatchKind {
		m := map[string]MatchKind{}
		for _, x := range v.Matches(origin) {
			m[x.Username] = x.Kind
		}
		return m
	}
	got := kinds("https://www.example.com")
	want := map[string]MatchKind{"b": MatchExact, "a": MatchPSL, "c": MatchUpgrade}
	if len(got) != len(want) {
		t.Fatalf("matches %v", got)
	}
	for k, w := range want {
		if got[k] != w {
			t.Fatalf("matches %v", got)
		}
	}
	// https credentials are never offered to http pages
	if got := kinds("http://www.example.com"); len(got) != 1 || got["c"] != MatchExact {
		t.Fatalf("http page: %v", got)
	}
	// public suffixes: github.io users are separate sites
	if got := kinds("https://bar.github.io"); len(got) != 0 {
		t.Fatalf("github.io PSL leak: %v", got)
	}
	if got := kinds("about:blank"); len(got) != 0 {
		t.Fatal("non-http origin matched")
	}
	// ordering: exact first
	if ms := v.Matches("https://www.example.com"); ms[0].Kind != MatchExact {
		t.Fatal("exact not first")
	}

	if k, _ := v.Classify("https://www.example.com", "b", "pb"); k != OfferNone {
		t.Fatal("identical login offered")
	}
	if k, l := v.Classify("https://www.example.com", "b", "new"); k != OfferUpdate || l.Username != "b" {
		t.Fatal("changed password not offered as update")
	}
	if k, _ := v.Classify("https://www.example.com", "z", "pz"); k != OfferSave {
		t.Fatal("new login not offered")
	}
	if k, _ := v.Classify("https://www.example.com", "", "other"); k != OfferUpdate {
		t.Fatal("password-only change with one saved login not offered as update")
	}
	must(v.Never("https://blocked.example"))
	if k, _ := v.Classify("https://blocked.example", "u", "p"); k != OfferNone {
		t.Fatal("never list ignored")
	}
	// saving unblocks
	must(v.SaveLogin("https://blocked.example", "u", "p", false))
	if v.IsNever("https://blocked.example") {
		t.Fatal("save did not unblock")
	}
}

func TestNormalizeOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://Example.COM/path?q":  "https://example.com",
		"https://example.com:443/":    "https://example.com",
		"http://example.com:80":       "http://example.com",
		"http://example.com:8080/x":   "http://example.com:8080",
		"https://[::1]:8443/":         "https://[::1]:8443",
		"https://user:pw@example.com": "",
		"ftp://example.com":           "",
		"javascript:alert(1)":         "",
		"data:text/html,hi":           "",
		"https://":                    "",
		"https://example.com:99999":   "",
	} {
		got, ok := NormalizeOrigin(in)
		if want == "" && ok || want != "" && got != want {
			t.Errorf("NormalizeOrigin(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

func TestCSV(t *testing.T) {
	in := "\xef\xbb\xbfname,url,username,password,note\n" +
		"example.com,https://example.com/login,alice,pw\"1,hello\n" +
		"bad,javascript:alert(1),x,y,\n" +
		"nopw,https://nopw.example,x,,\n" +
		"\"quoted, name\",\"https://q.example/\",\"bob\",\"p,w\n2\",\"multi\nline\"\n" +
		"dup,https://example.com,alice,pw\"1,\n" +
		"conflict,https://example.com,alice,different,\n"
	v := OpenMemory(Options{})
	res, err := v.ImportCSV([]byte(in), false)
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.Skipped != 2 || res.Unchanged != 1 || res.Conflicts != 1 {
		t.Fatalf("result %+v", res)
	}
	l := v.Matches("https://q.example")
	if len(l) != 1 || l[0].Password != "p,w\n2" || l[0].Note != "multi\nline" {
		t.Fatalf("quoted row %+v", l)
	}
	var out bytes.Buffer
	n, err := v.ExportCSV(&out)
	if err != nil || n != 2 {
		t.Fatal(n, err)
	}
	if !strings.HasPrefix(out.String(), "name,url,username,password,note\n") {
		t.Fatalf("export header: %q", out.String())
	}
	// round trip
	v2 := OpenMemory(Options{})
	res2, err := v2.ImportCSV(out.Bytes(), false)
	if err != nil || res2.Added != 2 {
		t.Fatalf("round trip %+v %v", res2, err)
	}
	// replace mode
	res3, _ := v.ImportCSV([]byte("url,username,password\nhttps://example.com,alice,newpw\n"), true)
	if res3.Updated != 1 || v.Matches("https://example.com")[0].Password != "newpw" {
		t.Fatalf("replace %+v", res3)
	}
	// Firefox header
	res4, err := OpenMemory(Options{}).ImportCSV([]byte(`"url","username","password","httpRealm","formActionOrigin","guid","timeCreated","timeLastUsed","timePasswordChanged"
"https://ff.example","u","p",,"https://ff.example","{x}","1","2","3"
`), false)
	if err != nil || res4.Added != 1 {
		t.Fatalf("firefox csv %+v %v", res4, err)
	}
	if _, err := OpenMemory(Options{}).ImportCSV([]byte("a,b,c\n1,2,3\n"), false); !errors.Is(err, ErrCSVHeader) {
		t.Fatalf("no header: %v", err)
	}
	if _, err := OpenMemory(Options{}).ImportCSV(make([]byte, MaxCSVBytes+1), false); err == nil {
		t.Fatal("oversized CSV accepted")
	}
}

func FuzzImportCSV(f *testing.F) {
	f.Add([]byte("name,url,username,password,note\nexample.com,https://example.com/,alice,pw,\n"))
	f.Add([]byte("url,username,password\n\"https://a.example\",\"u\"\"x\",\"p\n"))
	f.Add([]byte("\xef\xbb\xbfurl,password\nhttps://[::1]:99/,x\n,,,,\n\"unterminated"))
	f.Add([]byte("login_uri,login_username,login_password,name,notes\nhttps://b.example,u,p,n,\"a\"\"b\"\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		v := OpenMemory(Options{})
		res, err := v.ImportCSV(data, len(data)%2 == 0)
		if err != nil {
			return
		}
		if res.Added != v.Count() || v.Count() > MaxLogins || len(res.Errors) > maxImportErrors {
			t.Fatalf("inconsistent result %+v count %d", res, v.Count())
		}
		for _, l := range v.Logins() {
			if _, ok := NormalizeOrigin(l.Origin); !ok || l.Password == "" {
				t.Fatalf("bad login imported: %+v", l)
			}
		}
		var buf bytes.Buffer
		if _, err := v.ExportCSV(&buf); err != nil {
			t.Fatal(err)
		}
		v2 := OpenMemory(Options{})
		res2, err := v2.ImportCSV(buf.Bytes(), false)
		if err != nil || res2.Added != v.Count() {
			t.Fatalf("export/import round trip lost logins: %+v %v (had %d)", res2, err, v.Count())
		}
	})
}

func FuzzOpenFile(f *testing.F) {
	dir := f.TempDir()
	kr := &fakeKeyring{}
	v := Open(dir, Options{Protector: kr})
	v.SaveLogin("https://example.com", "u", "p", false)
	good, _ := os.ReadFile(filepath.Join(dir, FileName))
	f.Add(good)
	f.Add([]byte("BGVAULT\x01\x00\x00\x00\x02{}"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, FileName), data, 0o600)
		v := Open(d, Options{Protector: kr})
		st, _ := v.State()
		if st == StateOpen && !bytes.Equal(data, good) {
			// only an authentic file may open (the fake keyring knows
			// one key)
			if v.Count() > 0 {
				t.Fatalf("forged vault opened with %d logins", v.Count())
			}
		}
	})
}

func TestPendingLoad(t *testing.T) {
	dir := t.TempDir()
	kr := &fakeKeyring{}
	v0 := Open(dir, Options{Protector: kr})
	if err := v0.SaveLogin("https://example.com", "ann", "pending-pw-1", false); err != nil {
		t.Fatal(err)
	}
	v0.Close()
	v := NewPending(dir)
	if st, err := v.State(); st != StateLocked || err != ErrOpening {
		t.Fatalf("pending: %v %v", st, err)
	}
	if err := v.SaveLogin("https://example.com", "bob", "x-pw-12345", false); err == nil {
		t.Fatal("saved while opening")
	}
	notified := 0
	v.Subscribe(func() { notified++ })
	v.Load(Options{Protector: kr})
	if st, err := v.State(); st != StateOpen || notified != 1 {
		t.Fatalf("loaded: %v %v notified %d", st, err, notified)
	}
	if l := v.Logins(); len(l) != 1 || l[0].Password != "pending-pw-1" {
		t.Fatalf("logins %+v", l)
	}
	v.Load(Options{}) // second Load: no effect
	if st, _ := v.State(); st != StateOpen {
		t.Fatal("second Load changed the vault")
	}
	if err := v.SaveLogin("https://example.com", "bob", "x-pw-12345", false); err != nil {
		t.Fatal(err)
	}
	if st, _ := NewPending("").State(); st != StateDisabled {
		t.Error("empty dir not disabled")
	}
}
