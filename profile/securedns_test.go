package profile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"browser/doh"
	"browser/netload"
)

func TestSecureDNSFollowsPrefs(t *testing.T) {
	p := OpenInMemory()
	p.NewLoader()
	if p.net.Resolver() != nil {
		t.Fatal("secure DNS on by default")
	}
	ps := p.Prefs()
	set := func(pr doh.Prefs) {
		t.Helper()
		if err := ps.SetExtra(doh.PrefsKey, pr.Marshal()); err != nil {
			t.Fatal(err)
		}
	}
	set(doh.Prefs{Mode: doh.ModeFallback, Provider: "mullvad"})
	r, err := p.SecureDNS()
	if err != nil || r == nil || r.Mode() != doh.ModeFallback || r.Server().Name != "Mullvad" {
		t.Fatalf("fallback: %v %v", r, err)
	}
	if got, ok := p.net.Resolver().(*doh.Resolver); !ok || got != r {
		t.Fatalf("installed resolver %T", p.net.Resolver())
	}
	// strict without a NextDNS ID: lookups fail instead of using the
	// system resolver
	set(doh.Prefs{Mode: doh.ModeStrict, Provider: "nextdns"})
	if r, err := p.SecureDNS(); r != nil || err == nil {
		t.Fatalf("incomplete strict config: %v %v", r, err)
	}
	_, lerr := p.net.Resolver().Resolve(context.Background(), "example.com")
	var se *netload.SecureDNSError
	if !errors.As(lerr, &se) {
		t.Fatalf("incomplete strict config resolved: %v", lerr)
	}
	// an unrelated change keeps the resolver
	set(doh.Prefs{Mode: doh.ModeStrict, Provider: "quad9"})
	r1, _ := p.SecureDNS()
	ps.Update(func(pr *Prefs) { pr.GPC = true })
	if r2, _ := p.SecureDNS(); r2 != r1 || r1 == nil {
		t.Fatal("resolver rebuilt by an unrelated change")
	}
	set(doh.Prefs{Mode: doh.ModeOff})
	if p.net.Resolver() != nil {
		t.Fatal("off did not restore the system resolver")
	}
}

func TestReadExtra(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, prefsFileName), []byte(`{"theme":"dark","secureDNS":{"mode":"strict","provider":"quad9"}}`), 0o600)
	if p := doh.ParsePrefs(ReadExtra(dir, doh.PrefsKey)); p.Mode != doh.ModeStrict {
		t.Fatalf("read %+v", p)
	}
	if ReadExtra(dir, "missing") != nil || ReadExtra(filepath.Join(dir, "nope"), doh.PrefsKey) != nil {
		t.Fatal("missing section or file returned data")
	}
}
