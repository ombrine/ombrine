package ui

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/engine"
	"browser/profile"
)

func TestSecSiteKind(t *testing.T) {
	const u = "https://bank.example/"
	for _, c := range []struct {
		sec  tabSec
		want siteKind
	}{
		{tabSec{}, siteSecure},
		{tabSec{url: u}, siteSecure},
		{tabSec{url: u, state: engine.PageSecurity{ErrorPage: true}}, siteError},
		{tabSec{url: u, state: engine.PageSecurity{ErrorPage: true, CertError: true}}, siteInsecure},
		// a state reported for another URL does not apply
		{tabSec{url: "https://other.example/", state: engine.PageSecurity{ErrorPage: true, CertError: true}}, siteSecure},
	} {
		tb := &tab{url: u, sec: c.sec}
		if got := tabSiteKind(tb); got != c.want {
			t.Errorf("%+v: kind %v, want %v", c.sec, got, c.want)
		}
	}
	// http stays as it is, error page or not
	tb := &tab{url: "http://site.example/", sec: tabSec{url: "http://site.example/", state: engine.PageSecurity{ErrorPage: true}}}
	if got := tabSiteKind(tb); got != siteInsecure {
		t.Errorf("http error page: kind %v", got)
	}
}

// A certificate error page must not show the padlock or "Connection is
// secure" (external TLS fuzzing finding ui-lock-on-tls-error); Chromium
// shows "Not secure".
func TestSiteInfoOnCertificateErrorPage(t *testing.T) {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "SECRET")
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	prof := profile.OpenInMemory()
	defer prof.Close()
	h := startBrowse(t, Config{Profile: prof, Home: srv.URL})

	deadline := time.Now().Add(10 * time.Second)
	var title string
	var kind siteKind
	for time.Now().Before(deadline) {
		h.call(func() {
			if tb := h.b.cur(); tb != nil {
				title, kind = tb.title, tabSiteKind(tb)
			}
		})
		if title == "Secure connection failed" && kind != siteSecure {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if title != "Secure connection failed" {
		t.Fatalf("title %q, want the certificate error page", title)
	}
	if kind != siteInsecure {
		t.Fatalf("site icon kind %v on a certificate error page, want siteInsecure (Not secure)", kind)
	}
	var labels []string
	h.call(func() {
		h.b.pop.tab, h.b.pop.url = h.b.cur(), h.b.cur().url
		for _, it := range h.b.siteInfoItems() {
			labels = append(labels, it.label)
		}
		h.b.pop.tab, h.b.pop.url = nil, ""
	})
	all := strings.Join(labels, "|")
	if strings.Contains(all, "Connection is secure") || strings.Contains(all, "certificate you added") {
		t.Fatalf("site information on a certificate error page: %q", all)
	}
	if !strings.Contains(all, "Your connection to this site is not secure") {
		t.Fatalf("site information on a certificate error page lacks the warning: %q", all)
	}
}
