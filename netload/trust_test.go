package netload

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// trustServer is an https server for site.test whose certificate is its
// own root (a home-lab style self-signed CA).
func trustServer(t *testing.T) (*httptest.Server, *x509.Certificate, string) {
	t.Helper()
	cert, _ := echTestCert(t, "site.test")
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "lab") }))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	c, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	return srv, c, port
}

func trustLoader(st *NetworkState) *Loader {
	l := NewLoader()
	l.Net = st
	l.LookupIP = func(ctx context.Context, host string) ([]netip.Addr, error) {
		return []netip.Addr{netip.MustParseAddr("127.0.0.1")}, nil
	}
	return l
}

func TestExtraRootsPerState(t *testing.T) {
	_, ca, port := trustServer(t)
	u, _ := url.Parse("https://site.test:" + port + "/")
	st := NewNetworkState(false)
	if _, err := trustLoader(st).Fetch(context.Background(), Request{URL: u}); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	st.SetExtraRoots([]*x509.Certificate{ca})
	l := trustLoader(st)
	resp, err := l.Fetch(context.Background(), Request{URL: u})
	if err != nil || string(resp.Body) != "lab" {
		t.Fatalf("with the added root: %v", err)
	}
	if !st.VerifiedByAddedRoot("site.test") || st.VerifiedByAddedRoot("other.test") {
		t.Fatal("added-root verification not recorded per host")
	}
	// another state (another profile) does not trust it
	if _, err := trustLoader(NewNetworkState(false)).Fetch(context.Background(), Request{URL: u}); err == nil {
		t.Fatal("added root leaked to another network state")
	}
	// removing it closes the connections and stops trusting it
	st.SetExtraRoots(nil)
	if _, err := l.Fetch(context.Background(), Request{URL: u}); err == nil {
		t.Fatal("removed root still trusted")
	}
}

// Through a proxy, http.Transport does the TLS handshake itself (no
// guard dialer); the added-root note must still be recorded.
func TestExtraRootsViaProxy(t *testing.T) {
	srv, ca, port := trustServer(t)
	target := srv.Listener.Addr().String()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	var tunnels atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				req, err := http.ReadRequest(br)
				if err != nil || req.Method != http.MethodConnect {
					return
				}
				up, err := net.Dial("tcp", target)
				if err != nil {
					return
				}
				defer up.Close()
				tunnels.Add(1)
				io.WriteString(c, "HTTP/1.1 200 Connection Established\r\n\r\n")
				go io.Copy(up, br)
				io.Copy(c, up)
			}(c)
		}
	}()
	st := NewNetworkState(false)
	st.SetExtraRoots([]*x509.Certificate{ca})
	l := NewLoader()
	l.Net = st
	l.AllowPrivateNetwork = true
	l.init()
	pu := mustURL(t, "http://"+ln.Addr().String())
	l.pools.configure = func(p *connPool) {
		p.tr.Proxy = func(r *http.Request) (*url.URL, error) {
			if di := dialInfoFrom(r.Context()); di != nil {
				di.proxied.Store(true)
			}
			return pu, nil
		}
	}
	t.Cleanup(l.CloseIdleConnections)
	resp, err := l.Fetch(context.Background(), Request{URL: mustURL(t, "https://site.test:"+port+"/"), Dest: DestDocument})
	if err != nil || string(resp.Body) != "lab" || tunnels.Load() == 0 {
		t.Fatalf("proxied fetch: %v (tunnels %d)", err, tunnels.Load())
	}
	if !st.VerifiedByAddedRoot("site.test") {
		t.Fatal("proxied connection verified by an added root not recorded")
	}
}

// A full host table drops one entry, not every host's note.
func TestAddedRootHostsBounded(t *testing.T) {
	st := NewNetworkState(false)
	ca := &x509.Certificate{Raw: []byte("root")}
	ta := &trustAnchors{added: map[[32]byte]bool{sha256Of(ca): true}}
	cs := tls.ConnectionState{VerifiedChains: [][]*x509.Certificate{{ca}}}
	for i := range maxUserCAHosts + 10 {
		st.noteVerified("h"+strconv.Itoa(i)+".test", ta, cs)
	}
	if n := len(st.trust.hosts); n != maxUserCAHosts {
		t.Fatalf("%d hosts kept, want %d", n, maxUserCAHosts)
	}
	if !st.VerifiedByAddedRoot("h1033.test") {
		t.Fatal("newest host missing")
	}
}

func TestExtraRootsProcess(t *testing.T) {
	_, ca, port := trustServer(t)
	SetProcessExtraRoots([]*x509.Certificate{ca})
	defer SetProcessExtraRoots(nil)
	u, _ := url.Parse("https://site.test:" + port + "/")
	st := NewNetworkState(false)
	if _, err := trustLoader(st).Fetch(context.Background(), Request{URL: u}); err != nil {
		t.Fatalf("process root: %v", err)
	}
	if a := st.anchors(); a == nil || !a.added[sha256Of(ca)] {
		t.Fatal("process root not in the pool")
	}
}

func TestParsePEMCertificates(t *testing.T) {
	_, ca, _ := trustServer(t)
	p := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.Raw})
	key := []byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")
	cs, err := ParsePEMCertificates(append(append(append([]byte{}, key...), p...), p...))
	if err != nil || len(cs) != 2 {
		t.Fatalf("parsed %d, %v", len(cs), err)
	}
	if fp := CertFingerprint(cs[0]); len(fp) != 95 || strings.ToUpper(fp) != fp {
		t.Fatalf("fingerprint %q", fp)
	}
	for _, bad := range [][]byte{nil, []byte("not pem"), key, []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")} {
		if _, err := ParsePEMCertificates(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	many := []byte{}
	for range MaxExtraRoots + 1 {
		many = append(many, p...)
	}
	if _, err := ParsePEMCertificates(many); err == nil {
		t.Error("more than MaxExtraRoots accepted")
	}
}

// TestExtraRootsLive fetches BROWSERGO_EXTRA_CA_URL trusting
// BROWSERGO_EXTRA_CA_FILE (a lab server with a private CA): first without
// the root (must fail), then with it.
func TestExtraRootsLive(t *testing.T) {
	file, raw := os.Getenv("BROWSERGO_EXTRA_CA_FILE"), os.Getenv("BROWSERGO_EXTRA_CA_URL")
	if file == "" || raw == "" {
		t.Skip("set BROWSERGO_EXTRA_CA_FILE and BROWSERGO_EXTRA_CA_URL")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	certs, err := ParsePEMCertificates(data)
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(raw)
	st := NewNetworkState(true)
	l := NewLoader()
	l.Net = st
	if _, err := l.Fetch(context.Background(), Request{URL: u}); err == nil {
		t.Fatal("the lab server's certificate is trusted without its CA")
	} else {
		t.Logf("without the CA: %v", err)
	}
	st.SetExtraRoots(certs)
	resp, err := l.Fetch(context.Background(), Request{URL: u})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("with the CA: %d %s, %d bytes, verified by added root: %v", resp.Status, resp.ContentType, len(resp.Body), st.VerifiedByAddedRoot(u.Hostname()))
	if !st.VerifiedByAddedRoot(u.Hostname()) {
		t.Fatal("not recorded as verified by an added root")
	}
}
