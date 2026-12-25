package engine

import (
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"browser/netload"
)

// Error pages are classified by error type, never by message text
// (external TLS fuzzing finding errorpage-url-spoof-and-tls-eof).
func TestNetErrorTitleByType(t *testing.T) {
	for _, c := range []struct {
		err  error
		want string
	}{
		// text that used to match: the URL or a server message
		{errors.New(`Get "http://h/tls:x509:": no such host, connection refused, timeout`), "Unable to load page"},
		{fmt.Errorf("netload: %w", &netload.TLSError{Err: errors.New("tls: handshake failure")}), "Secure connection failed"},
		{fmt.Errorf("wrapped: %w", &netload.RevocationListError{Subject: "revoked.test", IsCA: true}), "Secure connection failed"},
		{fmt.Errorf("wrapped: %w", x509.UnknownAuthorityError{}), "Secure connection failed"},
		{&net.OpError{Op: "dial", Err: &net.DNSError{Err: "no such host", Name: "x.test", IsNotFound: true}}, "Server not found"},
		{fmt.Errorf("netload: %w", netload.ErrTimeout), "The connection timed out"},
		{fmt.Errorf("netload: %w", io.EOF), "The connection was reset"},
		{fmt.Errorf("netload: %w", netload.ErrTooManyRedirects), "The page isn't redirecting properly"},
		{ErrOutOfMemory, "This page used too much memory"},
	} {
		if got := netErrorTitle(c.err); got != c.want {
			t.Errorf("%v: title %q, want %q", c.err, got, c.want)
		}
	}
}

// secRecorder keeps the (URL, security) pairs a page reports.
type secRecorder struct {
	mu   sync.Mutex
	last map[string]PageSecurity
}

func (r *secRecorder) on(u string, s PageSecurity) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last == nil {
		r.last = map[string]PageSecurity{}
	}
	r.last[u] = s
}

func (r *secRecorder) get(u string) (PageSecurity, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.last[u]
	return s, ok
}

func TestErrorPagesByTypeAndSecurityState(t *testing.T) {
	rec := &secRecorder{}
	tp := newTestPage(t, false, func(c *Config) { c.OnSecurity = rec.on })
	title := func() string {
		var s string
		tp.do(func(d *Doc) { s = d.Document().Title() })
		return s
	}

	// a refused plain-http connection whose URL says "tls:" and "x509:"
	dead, _ := net.Listen("tcp", "127.0.0.1:0")
	deadAddr := dead.Addr().String()
	dead.Close()
	tp.load("http://" + deadAddr + "/tls:x509:spoof")
	if got := title(); got != "Unable to connect" {
		t.Errorf("refused connection with tls: in the URL: title %q, want Unable to connect", got)
	}

	// a plain HTTP server on an https URL: a TLS failure
	plain, _ := net.Listen("tcp", "127.0.0.1:0")
	defer plain.Close()
	go func() {
		for {
			c, err := plain.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			c.Read(buf)
			io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 5\r\n\r\nHELLO")
			c.Close()
		}
	}()
	plainURL := "https://" + plain.Addr().String() + "/"
	tp.load(plainURL)
	if got := title(); got != "Secure connection failed" {
		t.Errorf("HTTP on an https port: title %q, want Secure connection failed", got)
	}
	if s, ok := rec.get(plainURL); !ok || !s.ErrorPage || !s.CertError {
		t.Errorf("HTTP on an https port: security %+v (reported %v), want an error page with a TLS error", s, ok)
	}

	// a certificate error: the address bar must not get a padlock
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "ok") }))
	defer ts.Close()
	tp.load(ts.URL)
	if s, ok := rec.get(ts.URL + "/"); !ok || !s.CertError || !s.ErrorPage {
		t.Errorf("certificate error page: security %+v (reported %v), want CertError", s, ok)
	}

	// a server closing the connection during the handshake: not a TLS
	// failure (Chromium: ERR_CONNECTION_CLOSED)
	eof, _ := net.Listen("tcp", "127.0.0.1:0")
	defer eof.Close()
	go func() {
		for {
			c, err := eof.Accept()
			if err != nil {
				return
			}
			buf := make([]byte, 1024)
			c.Read(buf)
			c.Close()
		}
	}()
	eofURL := "https://" + eof.Addr().String() + "/"
	tp.load(eofURL)
	if got := title(); got == "Secure connection failed" {
		t.Errorf("closed connection: title %q", got)
	}
	if s, _ := rec.get(eofURL); !s.ErrorPage || s.CertError {
		t.Errorf("closed connection: security %+v, want an error page without CertError", s)
	}

	// a delivered document: the zero state
	tp.load("data:text/html,<title>ok</title>")
	rec.mu.Lock()
	defer rec.mu.Unlock()
	for u, s := range rec.last {
		if strings.HasPrefix(u, "data:") && s != (PageSecurity{}) {
			t.Errorf("delivered document %q: security %+v, want zero", u, s)
		}
	}
}

func TestNetErrorRevocationListMessage(t *testing.T) {
	err := fmt.Errorf("netload: %w", &netload.RevocationListError{Subject: "revoked.test", IsCA: true})
	if sec := pageSecurityFor(err); !sec.ErrorPage || !sec.CertError {
		t.Fatalf("pageSecurityFor = %+v, want ErrorPage and CertError", sec)
	}
	if title := netErrorTitle(err); title != "Secure connection failed" {
		t.Fatalf("netErrorTitle = %q, want Secure connection failed", title)
	}
	page := netErrorPageHTML("https://revoked.test/", err)
	const want = "The site&#39;s certificate (or its issuer) has been revoked"
	if !strings.Contains(page, want) {
		t.Errorf("error page lacks revocation message %q:\n%s", want, page)
	}
}
