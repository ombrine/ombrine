package swstore

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/profile/idb/kv"
)

func errName(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Name
	}
	if err != nil {
		return err.Error()
	}
	return ""
}

func ver(script string, bodies ...string) *Version {
	v := &Version{ScriptURL: script, Type: "classic", HasFetchHandler: true,
		InstalledAt: time.Date(2026, 12, 24, 10, 0, 0, 123, time.UTC)}
	for i, b := range bodies {
		u := script
		if i > 0 {
			u = script + "?import=" + strconv.Itoa(i)
		}
		v.Resources = append(v.Resources, Resource{URL: u, Body: []byte(b),
			Header: []Header{{"content-type", "text/javascript"}}})
	}
	return v
}

func newDisk(t *testing.T) (string, *Store) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "b", FileName)
	return path, New(Options{Path: path, KV: kv.Options{NoSync: true}})
}

func reopen(t *testing.T, s *Store, path string) *Store {
	t.Helper()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return New(Options{Path: path, KV: kv.Options{NoSync: true}})
}

func mustList(t *testing.T, s *Store) []*Registration {
	t.Helper()
	l, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func scopes(l []*Registration) string {
	var out []string
	for _, r := range l {
		out = append(out, r.Scope)
	}
	return strings.Join(out, ",")
}

func bodiesOf(t *testing.T, s *Store, id int64) string {
	t.Helper()
	rs, err := s.LoadResources(id)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rs {
		out = append(out, string(r.Body))
	}
	return strings.Join(out, ",")
}

func TestPutListLoad(t *testing.T) {
	for _, disk := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "disk"}[disk], func(t *testing.T) {
			path, s := newDisk(t)
			if !disk {
				s = New(Options{})
				if !s.InMemory() {
					t.Fatal("not in memory")
				}
			}
			defer s.Close()
			if l := mustList(t, s); len(l) != 0 {
				t.Fatalf("empty store lists %d", len(l))
			}
			if disk {
				if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatal("List created the file")
				}
			}
			reg := &Registration{Scope: "https://a.test/app/", Active: ver("https://a.test/sw.js", "main", "imp1", "")}
			if err := s.Put(reg); err != nil {
				t.Fatal(err)
			}
			if reg.Active.ID <= 0 {
				t.Fatalf("no ID assigned: %d", reg.Active.ID)
			}
			reg2 := &Registration{Scope: "https://a.test/", UpdateViaCache: "none", NavPreload: true, NavPreloadHeader: "x",
				LastUpdateCheck: time.Unix(1000, 5), Waiting: ver("https://a.test/root.js", "r")}
			if err := s.Put(reg2); err != nil {
				t.Fatal(err)
			}
			l := mustList(t, s)
			if scopes(l) != "https://a.test/,https://a.test/app/" {
				t.Fatalf("scopes %s", scopes(l))
			}
			r := l[1]
			if r.UpdateViaCache != "imports" || r.Active == nil || r.Waiting != nil || r.Active.ID != reg.Active.ID {
				t.Fatalf("listed %+v", r)
			}
			a := r.Active
			if a.ScriptURL != "https://a.test/sw.js" || a.Type != "classic" || !a.HasFetchHandler ||
				!a.InstalledAt.Equal(reg.Active.InstalledAt) || len(a.Resources) != 3 {
				t.Fatalf("version %+v", a)
			}
			if a.Resources[0].Body != nil || a.Resources[0].Size != 4 || a.Resources[2].Size != 0 ||
				len(a.Resources[1].Header) != 1 || a.Resources[1].Header[0].Value != "text/javascript" {
				t.Fatalf("resources %+v", a.Resources)
			}
			r0 := l[0]
			if r0.UpdateViaCache != "none" || !r0.NavPreload || r0.NavPreloadHeader != "x" ||
				!r0.LastUpdateCheck.Equal(time.Unix(1000, 5)) || r0.Waiting == nil || r0.Active != nil {
				t.Fatalf("registration %+v", r0)
			}
			if got := bodiesOf(t, s, a.ID); got != "main,imp1," {
				t.Fatalf("bodies %q", got)
			}
			// List results are copies
			l[1].Active.Resources[0].URL = "mutated"
			if mustList(t, s)[1].Active.Resources[0].URL == "mutated" {
				t.Fatal("List shares the index")
			}
			if _, err := s.LoadResources(999); errName(err) != "NotFoundError" {
				t.Fatalf("unknown version: %v", err)
			}
			if s.Usage() <= 6 {
				t.Fatalf("usage %d", s.Usage())
			}
		})
	}
}

func TestReplaceAndVersionGC(t *testing.T) {
	path, s := newDisk(t)
	v1 := ver("https://a.test/sw.js", "v1")
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: v1}); err != nil {
		t.Fatal(err)
	}
	u1 := s.Usage()
	// install a waiting worker, keep the active one by ID
	v2 := ver("https://a.test/sw.js", strings.Repeat("2", 1000))
	keep := &Version{ID: v1.ID, Resources: []Resource{{URL: "ignored"}}}
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: keep, Waiting: v2}); err != nil {
		t.Fatal(err)
	}
	if v2.ID == 0 || v2.ID == v1.ID || s.Usage() < u1+1000 {
		t.Fatalf("ids %d %d usage %d", v1.ID, v2.ID, s.Usage())
	}
	if got := bodiesOf(t, s, v1.ID); got != "v1" {
		t.Fatalf("kept version bodies %q", got)
	}
	// activate: v2 becomes active, v1 is no longer referenced
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: &Version{ID: v2.ID}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.LoadResources(v1.ID); errName(err) != "NotFoundError" {
		t.Fatalf("v1 not collected: %v", err)
	}
	s = reopen(t, s, path)
	l := mustList(t, s)
	if len(l) != 1 || l[0].Active.ID != v2.ID || l[0].Waiting != nil {
		t.Fatalf("after reopen %+v", l)
	}
	if _, err := s.LoadResources(v1.ID); errName(err) != "NotFoundError" {
		t.Fatalf("v1 back after reopen: %v", err)
	}
	// new IDs are never reused
	v3 := ver("https://a.test/sw.js", "v3")
	if err := s.Put(&Registration{Scope: "https://a.test/", Waiting: v3, Active: &Version{ID: v2.ID}}); err != nil {
		t.Fatal(err)
	}
	if v3.ID <= v2.ID {
		t.Fatalf("id %d reused (v2 %d)", v3.ID, v2.ID)
	}
	// unknown version ID
	if err := s.Put(&Registration{Scope: "https://a.test/x", Active: &Version{ID: 12345}}); errName(err) != "NotFoundError" {
		t.Fatalf("unknown ID: %v", err)
	}
	if err := s.Delete("https://a.test/"); err != nil {
		t.Fatal(err)
	}
	if s.Usage() != 0 {
		t.Fatalf("usage after delete %d", s.Usage())
	}
	if err := s.Delete("https://a.test/"); err != nil {
		t.Fatalf("delete missing: %v", err)
	}
	s = reopen(t, s, path)
	if l := mustList(t, s); len(l) != 0 || s.Usage() != 0 {
		t.Fatalf("after delete+reopen %d regs usage %d", len(l), s.Usage())
	}
	s.Close()
}

func TestSetMeta(t *testing.T) {
	path, s := newDisk(t)
	v := ver("https://a.test/sw.js", "x")
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: v}); err != nil {
		t.Fatal(err)
	}
	when := time.Date(2026, 1, 2, 3, 4, 5, 6, time.UTC)
	err := s.SetMeta("https://a.test/", func(r *Registration) {
		r.LastUpdateCheck = when
		r.NavPreload = true
		r.NavPreloadHeader = "hdr"
		r.UpdateViaCache = "all"
		r.Active = nil // ignored
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetMeta("https://a.test/", func(r *Registration) { r.UpdateViaCache = "bogus" }); errName(err) != "TypeError" {
		t.Fatalf("bad updateViaCache: %v", err)
	}
	if err := s.SetMeta("https://b.test/", func(*Registration) {}); errName(err) != "NotFoundError" {
		t.Fatalf("missing scope: %v", err)
	}
	s = reopen(t, s, path)
	defer s.Close()
	l := mustList(t, s)
	r := l[0]
	if !r.LastUpdateCheck.Equal(when) || !r.NavPreload || r.NavPreloadHeader != "hdr" || r.UpdateViaCache != "all" ||
		r.Active == nil || r.Active.ID != v.ID {
		t.Fatalf("after SetMeta %+v", r)
	}
}

func TestLimitsAndValidation(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	cases := []struct {
		name string
		reg  *Registration
		want string
	}{
		{"nil versions", &Registration{Scope: "https://a.test/"}, "TypeError"},
		{"bad scope", &Registration{Scope: "/relative", Active: ver("https://a.test/sw.js", "x")}, "TypeError"},
		{"ftp scope", &Registration{Scope: "ftp://a.test/", Active: ver("https://a.test/sw.js", "x")}, "TypeError"},
		{"long scope", &Registration{Scope: "https://a.test/" + strings.Repeat("a", MaxURLLen), Active: ver("https://a.test/sw.js", "x")}, "QuotaExceededError"},
		{"bad script", &Registration{Scope: "https://a.test/", Active: ver("data:x", "x")}, "TypeError"},
		{"no resources", &Registration{Scope: "https://a.test/", Active: &Version{ScriptURL: "https://a.test/sw.js"}}, "TypeError"},
		{"bad type", &Registration{Scope: "https://a.test/", Active: &Version{ScriptURL: "https://a.test/sw.js", Type: "wasm",
			Resources: []Resource{{URL: "https://a.test/sw.js"}}}}, "TypeError"},
		{"bad uvc", &Registration{Scope: "https://a.test/", UpdateViaCache: "x", Active: ver("https://a.test/sw.js", "x")}, "TypeError"},
		{"big script", &Registration{Scope: "https://a.test/", Active: ver("https://a.test/sw.js", strings.Repeat("x", MaxScriptSize+1))}, "QuotaExceededError"},
	}
	many := ver("https://a.test/sw.js")
	for i := 0; i <= MaxResources; i++ {
		many.Resources = append(many.Resources, Resource{URL: "https://a.test/" + strconv.Itoa(i)})
	}
	cases = append(cases, struct {
		name string
		reg  *Registration
		want string
	}{"many resources", &Registration{Scope: "https://a.test/", Active: many}, "QuotaExceededError"})
	big := ver("https://a.test/sw.js")
	for i := 0; i < 5; i++ {
		big.Resources = append(big.Resources, Resource{URL: "https://a.test/" + strconv.Itoa(i), Body: make([]byte, MaxScriptSize)})
	}
	cases = append(cases, struct {
		name string
		reg  *Registration
		want string
	}{"version bytes", &Registration{Scope: "https://a.test/", Active: big}, "QuotaExceededError"})
	hdr := ver("https://a.test/sw.js", "x")
	for i := 0; i <= MaxHeaders; i++ {
		hdr.Resources[0].Header = append(hdr.Resources[0].Header, Header{"h", "v"})
	}
	cases = append(cases, struct {
		name string
		reg  *Registration
		want string
	}{"headers", &Registration{Scope: "https://a.test/", Active: hdr}, "QuotaExceededError"})
	same := ver("https://a.test/sw.js", "x")
	cases = append(cases, struct {
		name string
		reg  *Registration
		want string
	}{"same version", &Registration{Scope: "https://a.test/", Active: same, Waiting: same}, "TypeError"})
	for _, c := range cases {
		if err := s.Put(c.reg); errName(err) != c.want {
			t.Errorf("%s: got %v, want %s", c.name, err, c.want)
		}
		for _, v := range []*Version{c.reg.Active, c.reg.Waiting} {
			if v != nil && v.ID != 0 {
				t.Errorf("%s: failed Put assigned an ID", c.name)
			}
		}
	}
	if l := mustList(t, s); len(l) != 0 || s.Usage() != 0 {
		t.Fatalf("failed Puts left %d registrations, usage %d", len(l), s.Usage())
	}
	for i := 0; i < MaxRegistrations; i++ {
		if err := s.Put(&Registration{Scope: "https://a.test/" + strconv.Itoa(i) + "/", Active: ver("https://a.test/sw.js", "x")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(&Registration{Scope: "https://a.test/over/", Active: ver("https://a.test/sw.js", "x")}); errName(err) != "QuotaExceededError" {
		t.Fatalf("registration limit: %v", err)
	}
	// replacing an existing scope is fine at the limit
	if err := s.Put(&Registration{Scope: "https://a.test/0/", Active: ver("https://a.test/sw.js", "y")}); err != nil {
		t.Fatal(err)
	}
}

func TestQuota(t *testing.T) {
	var quota int64 = 10 << 10
	changes := 0
	s := New(Options{Quota: func() int64 { return quota }, OnChange: func() { changes++ }})
	defer s.Close()
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: ver("https://a.test/sw.js", strings.Repeat("x", 4<<10))}); err != nil {
		t.Fatal(err)
	}
	if changes != 1 {
		t.Fatalf("OnChange %d", changes)
	}
	err := s.Put(&Registration{Scope: "https://a.test/b/", Active: ver("https://a.test/sw.js", strings.Repeat("x", 8<<10))})
	if errName(err) != "QuotaExceededError" {
		t.Fatalf("over quota: %v", err)
	}
	if changes != 1 {
		t.Fatalf("failed Put notified")
	}
	// replacing the big version frees its space within the same Put
	err = s.Put(&Registration{Scope: "https://a.test/", Active: ver("https://a.test/sw.js", strings.Repeat("x", 9<<10))})
	if err != nil {
		t.Fatalf("replace within quota: %v", err)
	}
	if u := s.Usage(); u > quota {
		t.Fatalf("usage %d over quota %d", u, quota)
	}
}

func TestPersistenceAndDeleteAll(t *testing.T) {
	path, s := newDisk(t)
	calls := 0
	cancel := s.Subscribe(func() { calls++ })
	for _, sc := range []string{"https://a.test/b/", "https://a.test/a/"} {
		if err := s.Put(&Registration{Scope: sc, Active: ver("https://a.test/sw.js", sc)}); err != nil {
			t.Fatal(err)
		}
	}
	u := s.Usage()
	s2 := reopen(t, s, path)
	if l := mustList(t, s2); scopes(l) != "https://a.test/a/,https://a.test/b/" || s2.Usage() != u {
		t.Fatalf("after reopen %s usage %d (was %d)", scopes(l), s2.Usage(), u)
	}
	if got := bodiesOf(t, s2, mustList(t, s2)[0].Active.ID); got != "https://a.test/a/" {
		t.Fatalf("body %q", got)
	}
	s = s2
	cancel = s.Subscribe(func() { calls++ })
	before := calls
	s.DeleteAll()
	if calls != before+1 {
		t.Fatalf("DeleteAll notified %d times", calls-before)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file left: %v", err)
	}
	if u, ok := s.LoadedUsage(); ok || u != 0 {
		t.Fatalf("LoadedUsage after wipe %d %v", u, ok)
	}
	if l := mustList(t, s); len(l) != 0 {
		t.Fatal("registrations after DeleteAll")
	}
	// usable afterwards
	if err := s.Put(&Registration{Scope: "https://a.test/", Active: ver("https://a.test/sw.js", "z")}); err != nil {
		t.Fatal(err)
	}
	cancel()
	n := calls
	s.Delete("https://a.test/")
	if calls != n {
		t.Fatal("cancelled subscriber called")
	}
	s.Close()
	if _, err := s.List(); errName(err) != "UnknownError" {
		t.Fatalf("closed store: %v", err)
	}
}

// writeRaw writes records straight into a store file.
func writeRaw(t *testing.T, path string, fn func(tx *kv.Txn, st *kv.Store)) {
	t.Helper()
	st, err := kv.Open(path, kv.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := st.Begin()
	fn(tx, st)
	if err := tx.Commit(false); err != nil {
		t.Fatal(err)
	}
	st.Close()
}

func TestCorruptionRepair(t *testing.T) {
	path, s := newDisk(t)
	va := ver("https://a.test/sw.js", "aaa", "imp")
	vb := ver("https://a.test/sw.js", "bbb")
	vc := ver("https://a.test/sw.js", "ccc")
	for sc, v := range map[string]*Version{"https://a.test/a/": va, "https://a.test/b/": vb, "https://a.test/c/": vc} {
		if err := s.Put(&Registration{Scope: sc, Active: v}); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	writeRaw(t, path, func(tx *kv.Txn, st *kv.Store) {
		tx.Put(bodyKey(uint64(vb.ID), 0), []byte("bb")) // b: wrong body length
		tx.Delete(bodyKey(uint64(vc.ID), 0))            // c: missing body
		tx.Put(verKey(999), []byte{1, 2, 3})            // garbage version (unreferenced)
		tx.Put(regKey("https://a.test/d/"), []byte{9})  // undecodable registration
		tx.Put(regKey("not a url"), encodeReg(&regRec{updateViaCache: "all", active: uint64(va.ID)}))
		tx.Put(regKey("https://a.test/e/"), encodeReg(&regRec{updateViaCache: "all", active: 777})) // ID >= nextID
		tx.Put(bodyKey(uint64(va.ID), 7), []byte("extra"))                                          // body of no resource
		tx.Put([]byte{0x07, 1}, []byte("unknown"))                                                  // unknown key
	})
	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	l := mustList(t, s)
	if scopes(l) != "https://a.test/a/" {
		t.Fatalf("after repair %s", scopes(l))
	}
	if got := bodiesOf(t, s, va.ID); got != "aaa,imp" {
		t.Fatalf("bodies %q", got)
	}
	u := s.Usage()
	s.Close()
	// the repair was written: the raw store holds exactly a's records
	st, err := kv.Open(path, kv.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	var keys [][]byte
	st.Ascend(nil, nil, func(k []byte) bool { keys = append(keys, k); return true })
	st.Close()
	want := [][]byte{{keyHeader}, regKey("https://a.test/a/"), verKey(uint64(va.ID)), bodyKey(uint64(va.ID), 0), bodyKey(uint64(va.ID), 1)}
	if len(keys) != len(want) {
		t.Fatalf("keys after repair %q", keys)
	}
	for i := range keys {
		if !bytes.Equal(keys[i], want[i]) {
			t.Fatalf("key %d %q want %q", i, keys[i], want[i])
		}
	}
	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	if s.Usage() != u {
		t.Fatalf("usage %d after second load, was %d", s.Usage(), u)
	}
	s.Close()

	// a corrupt header resets the store
	writeRaw(t, path, func(tx *kv.Txn, st *kv.Store) { tx.Put([]byte{keyHeader}, []byte("XXXX")) })
	s = New(Options{Path: path, KV: kv.Options{NoSync: true}})
	if l := mustList(t, s); len(l) != 0 || s.Usage() != 0 {
		t.Fatalf("corrupt header kept %d registrations", len(l))
	}
	s.Close()
}

func TestSharedVersionAcrossScopes(t *testing.T) {
	s := New(Options{})
	defer s.Close()
	v := ver("https://a.test/sw.js", "x")
	if err := s.Put(&Registration{Scope: "https://a.test/1/", Active: v}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(&Registration{Scope: "https://a.test/2/", Active: &Version{ID: v.ID}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete("https://a.test/1/"); err != nil {
		t.Fatal(err)
	}
	if got := bodiesOf(t, s, v.ID); got != "x" {
		t.Fatalf("shared version lost: %q", got)
	}
	if err := s.Delete("https://a.test/2/"); err != nil {
		t.Fatal(err)
	}
	if s.Usage() != 0 {
		t.Fatalf("usage %d", s.Usage())
	}
}
