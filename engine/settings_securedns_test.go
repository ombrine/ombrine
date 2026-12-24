package engine

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"image/png"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/doh"
	"browser/netload"
	"browser/profile"
)

func TestSecureDNSSettings(t *testing.T) {
	p := profile.OpenInMemory()
	p.NewLoader()
	c := &SettingsContext{Profile: p, Prefs: p.Prefs(), section: "secure-dns"}
	html := string(renderSecureDNSSettings(c))
	for _, want := range []string{`name="mode"`, `value="quad9"`, `value="custom"`, "Off. Your network", `name="ech"`} {
		if !strings.Contains(html, want) {
			t.Errorf("settings HTML lacks %q", want)
		}
	}
	msg := secureDNSSettingsAction(c, url.Values{"op": {"save"}, "mode": {"strict"}, "provider": {"cloudflare"}, "ech": {"on"},
		"domains": {"Corp.Example, bad name"}})
	if msg != "Settings saved." {
		t.Fatalf("save: %q", msg)
	}
	pr := doh.ParsePrefs(p.Prefs().Extra(doh.PrefsKey))
	if pr.Mode != doh.ModeStrict || pr.Provider != "cloudflare" || pr.NoECH || len(pr.SystemDomains) != 1 {
		t.Fatalf("saved %+v", pr)
	}
	if r, _ := p.SecureDNS(); r == nil || r.Mode() != doh.ModeStrict {
		t.Fatal("resolver not installed")
	}
	html = string(renderSecureDNSSettings(c))
	if !strings.Contains(html, "Use network DNS for 5 minutes") || !strings.Contains(html, "no lookup yet") {
		t.Fatalf("strict mode page lacks the sign-in button or status:\n%s", html)
	}
	if msg := secureDNSSettingsAction(c, url.Values{"op": {"bypass"}}); !strings.Contains(msg, "5 minutes") {
		t.Fatalf("bypass: %q", msg)
	}
	if !strings.Contains(string(renderSecureDNSSettings(c)), "Resume secure DNS now") {
		t.Fatal("bypass state not shown")
	}
	// a bad custom address is refused, the rest saved
	msg = secureDNSSettingsAction(c, url.Values{"op": {"save"}, "mode": {"strict"}, "provider": {"custom"}, "template": {"http://insecure.example/"}})
	if !strings.Contains(msg, "https://") {
		t.Fatalf("bad template: %q", msg)
	}
	if pr := doh.ParsePrefs(p.Prefs().Extra(doh.PrefsKey)); pr.Template != "" || pr.Provider != "custom" {
		t.Fatalf("saved %+v", pr)
	}
	if r, err := p.SecureDNS(); r != nil || err == nil {
		t.Fatal("custom provider without an address is in use")
	}
}

func TestSecureDNSErrorPage(t *testing.T) {
	h := errorPageHTML("https://example.com/", &netload.SecureDNSError{Provider: "Quad9", Captive: true, Err: errors.New("x509: certificate signed by unknown authority")})
	if !strings.Contains(h, "sign in") || !strings.Contains(h, "Quad9") || !strings.Contains(h, "Use network DNS for 5 minutes") {
		t.Fatalf("captive page:\n%s", h)
	}
	h = errorPageHTML("https://example.com/", &netload.SecureDNSError{Provider: "Quad<9>", Err: errors.New("timeout")})
	if !strings.Contains(h, "Secure DNS is not available") || strings.Contains(h, "Quad<9>") {
		t.Fatalf("unreachable page (or unescaped provider):\n%s", h)
	}
}

// TestSecureDNSSettingsPage loads the section in about:settings; with
// SDNS_SHOTS set it writes screenshots of the section (off and strict)
// and of the strict-mode error pages there.
func TestSecureDNSSettingsPage(t *testing.T) {
	prof := profile.OpenInMemory()
	tp := newTestPage(t, false, withProfile(prof))
	shot := func(name string) {
		dir := os.Getenv("SDNS_SHOTS")
		if dir == "" {
			return
		}
		tp.idle()
		img, err := tp.Snapshot(false)
		if err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(filepath.Join(dir, name+".png"))
		if err != nil {
			t.Fatal(err)
		}
		png.Encode(f, img)
		f.Close()
	}
	tp.load("about:settings#secure-dns")
	if txt := docText(tp); !strings.Contains(txt, "Secure DNS") || !strings.Contains(txt, "Encrypted Client Hello") {
		t.Fatalf("section missing from about:settings")
	}
	shot("settings-off")
	prof.Prefs().SetExtra(doh.PrefsKey, doh.Prefs{Mode: doh.ModeStrict, Provider: "cloudflare", SystemDomains: []string{"corp.example"}}.Marshal())
	tp.load("about:blank") // the same URL again would only scroll
	tp.load("about:settings#secure-dns")
	if txt := docText(tp); !strings.Contains(txt, "Use network DNS for 5 minutes") {
		t.Fatalf("strict mode without the sign-in button")
	}
	shot("settings-strict")
	// strict mode with a server that cannot be used: the error pages
	portal := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<p>Sign in to the Wi-Fi")
	}))
	defer portal.Close()
	for _, tc := range []struct{ name, tmpl, want string }{
		{"error-captive", portal.URL + "/dns-query", "may need you to sign in"}, // untrusted certificate: an intercepting portal
		{"error-unreachable", "https://127.0.0.1:9/dns-query", "Secure DNS is not available"},
	} {
		prof.Prefs().SetExtra(doh.PrefsKey, doh.Prefs{Mode: doh.ModeStrict, Provider: "custom", Template: tc.tmpl}.Marshal())
		tp.load("http://www.example.test/")
		if txt := docText(tp); !strings.Contains(txt, tc.want) {
			t.Fatalf("%s: page text %q", tc.name, txt)
		}
		shot(tc.name)
	}
	// Advanced > Trusted certificates with one added CA
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "Home Lab CA"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(365 * 24 * time.Hour), IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := prof.AddTrustedCertificates(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})); err != nil {
		t.Fatal(err)
	}
	tp.load("about:settings#trusted-certs")
	if txt := docText(tp); !strings.Contains(txt, "Home Lab CA") || !strings.Contains(txt, "Only add a certificate authority") {
		t.Fatalf("trusted certificates section: %q", txt)
	}
	shot("settings-trusted-certs")
}

func TestTrustedCertsSettings(t *testing.T) {
	p := profile.OpenInMemory()
	p.NewLoader()
	c := &SettingsContext{Profile: p, Prefs: p.Prefs(), section: "trusted-certs"}
	if h := string(renderTrustedCertsSettings(c)); !strings.Contains(h, "Only add a certificate authority") || !strings.Contains(h, "None.") {
		t.Fatalf("empty section:\n%s", h)
	}
	if msg := trustedCertsSettingsAction(c, url.Values{"op": {"add"}, "pem": {"garbage"}}); !strings.HasPrefix(msg, "Not added") {
		t.Fatalf("garbage: %q", msg)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	pemText := string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}))
	if msg := trustedCertsSettingsAction(c, url.Values{"op": {"add"}, "pem": {pemText}}); !strings.Contains(msg, "added") {
		t.Fatalf("add: %q", msg)
	}
	fp := netload.CertFingerprint(srv.Certificate())
	if h := string(renderTrustedCertsSettings(c)); !strings.Contains(h, fp) {
		t.Fatal("fingerprint not listed")
	}
	if msg := trustedCertsSettingsAction(c, url.Values{"op": {"remove"}, "fp": {fp}}); msg != "Certificate removed." || len(p.TrustedCertificates()) != 0 {
		t.Fatalf("remove: %q", msg)
	}
}
