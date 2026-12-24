package netload

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedClientHello struct {
	clientVersion     uint16
	ciphers           []uint16
	extensions        []uint16
	sni               string
	supportedGroups   []tls.CurveID
	ecPointFormats    []uint8
	alpn              []string
	supportedVersions []uint16
	keyShareGroups    []tls.CurveID
	keyShareLens      []int
	pskModes          []uint8
	hasSessionTicket  bool
	hasRenegInfo      bool
	hasEMS            bool
	hasSCT            bool
	hasStatusRequest  bool
}

func readAndParseClientHello(c net.Conn) ([]byte, *capturedClientHello, error) {
	_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
	defer c.SetReadDeadline(time.Time{})

	const maxBytes = 64 << 10
	var raw, hs []byte
	for {
		var hdr [5]byte
		if _, err := io.ReadFull(c, hdr[:]); err != nil {
			return raw, nil, err
		}
		raw = append(raw, hdr[:]...)
		if hdr[0] != 22 {
			return raw, nil, fmt.Errorf("unexpected TLS record type %d", hdr[0])
		}
		rlen := int(binary.BigEndian.Uint16(hdr[3:5]))
		if rlen <= 0 || len(raw)+rlen > maxBytes {
			return raw, nil, fmt.Errorf("invalid TLS record length %d", rlen)
		}
		rec := make([]byte, rlen)
		if _, err := io.ReadFull(c, rec); err != nil {
			return raw, nil, err
		}
		raw = append(raw, rec...)
		hs = append(hs, rec...)
		if len(hs) >= 4 {
			if hs[0] != 1 {
				return raw, nil, fmt.Errorf("unexpected handshake type %d", hs[0])
			}
			hsLen := int(hs[1])<<16 | int(hs[2])<<8 | int(hs[3])
			if 4+hsLen > maxBytes {
				return raw, nil, fmt.Errorf("ClientHello too large: %d", hsLen)
			}
			if len(hs) >= 4+hsLen {
				ch, err := parseTestClientHello(hs[:4+hsLen])
				return raw, ch, err
			}
		}
	}
}

func parseTestClientHello(hs []byte) (*capturedClientHello, error) {
	if len(hs) < 4+34 {
		return nil, fmt.Errorf("truncated ClientHello")
	}
	ch := &capturedClientHello{}
	b := hs[4:]
	ch.clientVersion = binary.BigEndian.Uint16(b[0:2])
	b = b[2+32:] // version + random
	if len(b) < 1 {
		return nil, fmt.Errorf("missing session_id length")
	}
	sidLen := int(b[0])
	b = b[1:]
	if len(b) < sidLen+2 {
		return nil, fmt.Errorf("truncated session_id")
	}
	b = b[sidLen:]

	csLen := int(binary.BigEndian.Uint16(b[0:2]))
	b = b[2:]
	if csLen%2 != 0 || len(b) < csLen+1 {
		return nil, fmt.Errorf("bad cipher_suites length %d", csLen)
	}
	for i := 0; i < csLen; i += 2 {
		ch.ciphers = append(ch.ciphers, binary.BigEndian.Uint16(b[i:i+2]))
	}
	b = b[csLen:]

	compLen := int(b[0])
	b = b[1:]
	if len(b) < compLen {
		return nil, fmt.Errorf("truncated compression_methods")
	}
	b = b[compLen:]
	if len(b) < 2 {
		return ch, nil
	}
	extTotal := int(binary.BigEndian.Uint16(b[0:2]))
	b = b[2:]
	if len(b) < extTotal {
		return nil, fmt.Errorf("truncated extensions")
	}
	eb := b[:extTotal]
	for len(eb) >= 4 {
		et := binary.BigEndian.Uint16(eb[0:2])
		el := int(binary.BigEndian.Uint16(eb[2:4]))
		eb = eb[4:]
		if len(eb) < el {
			return nil, fmt.Errorf("truncated extension %d", et)
		}
		d := eb[:el]
		eb = eb[el:]
		ch.extensions = append(ch.extensions, et)
		switch et {
		case 0: // server_name
			if len(d) >= 5 && d[2] == 0 {
				nl := int(binary.BigEndian.Uint16(d[3:5]))
				if 5+nl <= len(d) {
					ch.sni = string(d[5 : 5+nl])
				}
			}
		case 5:
			ch.hasStatusRequest = true
		case 10: // supported_groups
			if len(d) >= 2 {
				n := int(binary.BigEndian.Uint16(d[0:2]))
				for i := 2; i+1 < len(d) && i < 2+n; i += 2 {
					ch.supportedGroups = append(ch.supportedGroups, tls.CurveID(binary.BigEndian.Uint16(d[i:i+2])))
				}
			}
		case 11: // ec_point_formats
			if len(d) >= 1 && 1+int(d[0]) <= len(d) {
				ch.ecPointFormats = append([]uint8(nil), d[1:1+int(d[0])]...)
			}
		case 16: // ALPN
			if len(d) >= 2 {
				n := int(binary.BigEndian.Uint16(d[0:2]))
				p := d[2:]
				if n < len(p) {
					p = p[:n]
				}
				for len(p) >= 1 {
					l := int(p[0])
					p = p[1:]
					if l > len(p) {
						break
					}
					ch.alpn = append(ch.alpn, string(p[:l]))
					p = p[l:]
				}
			}
		case 18:
			ch.hasSCT = true
		case 23:
			ch.hasEMS = true
		case 35:
			ch.hasSessionTicket = true
		case 43: // supported_versions
			if len(d) >= 1 {
				n := int(d[0])
				for i := 1; i+1 < len(d) && i < 1+n; i += 2 {
					ch.supportedVersions = append(ch.supportedVersions, binary.BigEndian.Uint16(d[i:i+2]))
				}
			}
		case 45: // psk_key_exchange_modes
			if len(d) >= 1 && 1+int(d[0]) <= len(d) {
				ch.pskModes = append([]uint8(nil), d[1:1+int(d[0])]...)
			}
		case 51: // key_share
			if len(d) >= 2 {
				n := int(binary.BigEndian.Uint16(d[0:2]))
				p := d[2:]
				if n < len(p) {
					p = p[:n]
				}
				for len(p) >= 4 {
					g := tls.CurveID(binary.BigEndian.Uint16(p[0:2]))
					kl := int(binary.BigEndian.Uint16(p[2:4]))
					p = p[4:]
					if kl > len(p) {
						break
					}
					ch.keyShareGroups = append(ch.keyShareGroups, g)
					ch.keyShareLens = append(ch.keyShareLens, kl)
					p = p[kl:]
				}
			}
		case 65281:
			ch.hasRenegInfo = true
		}
	}
	return ch, nil
}

type chReplayConn struct {
	net.Conn
	r io.Reader
}

func (c *chReplayConn) Read(b []byte) (int, error) { return c.r.Read(b) }

type chCaptureListener struct {
	net.Listener
	tlsCfg *tls.Config
	mu     *sync.Mutex
	hellos *[]*capturedClientHello
}

func (l *chCaptureListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		raw, ch, rerr := readAndParseClientHello(c)
		if rerr != nil {
			c.Close()
			continue
		}
		l.mu.Lock()
		*l.hellos = append(*l.hellos, ch)
		l.mu.Unlock()
		pc := &chReplayConn{Conn: c, r: io.MultiReader(bytes.NewReader(raw), c)}
		return tls.Server(pc, l.tlsCfg), nil
	}
}

func ja4bHash(ciphers []uint16) string {
	sorted := slices.Clone(ciphers)
	slices.Sort(sorted)
	parts := make([]string, len(sorted))
	for i, c := range sorted {
		parts[i] = fmt.Sprintf("%04x", c)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
	return hex.EncodeToString(sum[:])[:12]
}

func assertChromiumStockClientHello(t *testing.T, ch *capturedClientHello, wantSNI string, wantALPN []string) {
	t.Helper()
	if ch.clientVersion != tls.VersionTLS12 {
		t.Errorf("ClientVersion = 0x%04x, want 0x0303", ch.clientVersion)
	}
	wantVers := []uint16{tls.VersionTLS13, tls.VersionTLS12}
	if !slices.Equal(ch.supportedVersions, wantVers) {
		t.Errorf("supported_versions = %x, want %x", ch.supportedVersions, wantVers)
	}
	if ch.sni != wantSNI {
		t.Errorf("SNI = %q, want %q", ch.sni, wantSNI)
	}
	if !slices.Equal(ch.alpn, wantALPN) {
		t.Errorf("ALPN = %q, want %q", ch.alpn, wantALPN)
	}
	// Chromium's 15 non-GREASE cipher suites (JA4_b 8daaf6152771) minus
	// its four static-RSA ones (tlsconfig.go): 8 TLS 1.2 + 3 TLS 1.3.
	if len(ch.ciphers) != 11 {
		t.Errorf("cipher suite count = %d (%x), want 11", len(ch.ciphers), ch.ciphers)
	}
	if got := ja4bHash(ch.ciphers); got != "5e2a75874763" {
		t.Errorf("JA4_b = %s (ciphers=%x), want 5e2a75874763", got, ch.ciphers)
	}
	for _, c := range []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA, tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA, // not in Chromium
		tls.TLS_RSA_WITH_AES_128_GCM_SHA256, tls.TLS_RSA_WITH_AES_256_GCM_SHA384, // no forward secrecy
		tls.TLS_RSA_WITH_AES_128_CBC_SHA, tls.TLS_RSA_WITH_AES_256_CBC_SHA,
	} {
		if slices.Contains(ch.ciphers, c) {
			t.Errorf("unexpected cipher suite %04x in ClientHello: %x", c, ch.ciphers)
		}
	}
	// Chromium 156's exact 4 non-GREASE supported_groups:
	// X25519MLKEM768, X25519, CurveP256, CurveP384 (no SecP256r1MLKEM768,
	// SecP384r1MLKEM1024, or CurveP521).
	if len(ch.supportedGroups) != 4 {
		t.Errorf("supported_groups count = %d (%v), want 4", len(ch.supportedGroups), ch.supportedGroups)
	}
	if len(ch.supportedGroups) == 0 || ch.supportedGroups[0] != tls.X25519MLKEM768 {
		t.Errorf("first supported_group = %v, want X25519MLKEM768", ch.supportedGroups)
	}
	wantGroupSet := []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256, tls.CurveP384}
	for _, g := range wantGroupSet {
		if !slices.Contains(ch.supportedGroups, g) {
			t.Errorf("supported_groups %v missing %v", ch.supportedGroups, g)
		}
	}
	// Key shares must match Chromium's (X25519MLKEM768, X25519) pair, not
	// Go 1.27's default (X25519MLKEM768, CurveP384).
	wantKS := []tls.CurveID{tls.X25519MLKEM768, tls.X25519}
	wantKSLens := []int{1216, 32}
	if !slices.Equal(ch.keyShareGroups, wantKS) || !slices.Equal(ch.keyShareLens, wantKSLens) {
		t.Errorf("key_share = %v (lens=%v), want %v (lens=%v)", ch.keyShareGroups, ch.keyShareLens, wantKS, wantKSLens)
	}
	if !slices.Equal(ch.ecPointFormats, []uint8{0}) {
		t.Errorf("ec_point_formats = %v, want [0]", ch.ecPointFormats)
	}
	if !ch.hasSessionTicket {
		t.Error("missing session_ticket (35) extension")
	}
	if !slices.Equal(ch.pskModes, []uint8{1}) {
		t.Errorf("psk_key_exchange_modes = %v, want [1]", ch.pskModes)
	}
	if !ch.hasRenegInfo || !ch.hasEMS || !ch.hasSCT || !ch.hasStatusRequest {
		t.Errorf("missing baseline extensions: reneg=%v ems=%v sct=%v ocsp=%v",
			ch.hasRenegInfo, ch.hasEMS, ch.hasSCT, ch.hasStatusRequest)
	}
}

func TestClientHelloMatchesChromiumStockGo(t *testing.T) {
	const host = "tlsmatch.test"
	ca, leaf := regressCA(t, host)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var hellos []*capturedClientHello
	var resumed []bool
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{leaf},
		NextProtos:   []string{"h2", "http/1.1"},
	}
	cl := &chCaptureListener{Listener: ln, tlsCfg: tlsCfg, mu: &mu, hellos: &hellos}
	srv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS != nil {
				mu.Lock()
				resumed = append(resumed, r.TLS.DidResume)
				mu.Unlock()
			}
			_, _ = io.WriteString(w, "ok")
		}),
		ErrorLog: log.New(io.Discard, "", 0),
	}
	go func() { _ = srv.Serve(cl) }()
	t.Cleanup(func() {
		_ = srv.Close()
		_ = ln.Close()
	})
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	target := mustURL(t, "https://"+host+":"+port+"/")

	t.Run("regular_profile_resumes", func(t *testing.T) {
		mu.Lock()
		hellos, resumed = nil, nil
		mu.Unlock()

		st := NewNetworkState(true)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		for i := 0; i < 2; i++ {
			l.CloseIdleConnections()
			resp, err := l.Fetch(context.Background(), Request{URL: target, TopLevel: target, Cache: CacheNoStore})
			if err != nil {
				t.Fatalf("fetch %d: %v", i, err)
			}
			if resp.Proto != "HTTP/2.0" {
				t.Fatalf("fetch %d: Proto = %q, want HTTP/2.0", i, resp.Proto)
			}
		}
		mu.Lock()
		got := slices.Clone(hellos)
		res := slices.Clone(resumed)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("captured %d ClientHellos, want 2", len(got))
		}
		assertChromiumStockClientHello(t, got[0], host, []string{"h2", "http/1.1"})
		assertChromiumStockClientHello(t, got[1], host, []string{"h2", "http/1.1"})
		if !slices.Equal(res, []bool{false, true}) {
			t.Errorf("resumed = %v, want [false true] (the second connection resumes)", res)
		}
	})

	t.Run("private_profile_no_resumption_but_same_extensions", func(t *testing.T) {
		mu.Lock()
		hellos, resumed = nil, nil
		mu.Unlock()

		st := NewNetworkState(false)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		for i := 0; i < 2; i++ {
			l.CloseIdleConnections()
			resp, err := l.Fetch(context.Background(), Request{URL: target, TopLevel: target, Cache: CacheNoStore})
			if err != nil {
				t.Fatalf("fetch %d: %v", i, err)
			}
			if resp.Proto != "HTTP/2.0" {
				t.Fatalf("fetch %d: Proto = %q, want HTTP/2.0", i, resp.Proto)
			}
		}
		mu.Lock()
		got := slices.Clone(hellos)
		res := slices.Clone(resumed)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("captured %d ClientHellos, want 2", len(got))
		}
		assertChromiumStockClientHello(t, got[0], host, []string{"h2", "http/1.1"})
		assertChromiumStockClientHello(t, got[1], host, []string{"h2", "http/1.1"})
		for i, r := range res {
			if r {
				t.Errorf("connection %d unexpectedly resumed in private mode", i)
			}
		}
	})

	t.Run("standalone_NewTransport", func(t *testing.T) {
		mu.Lock()
		hellos = nil
		mu.Unlock()

		tr := NewTransport()
		tr.Proxy = nil
		pool := x509.NewCertPool()
		pool.AddCert(ca)
		tr.TLSClientConfig.RootCAs = pool
		addr := ln.Addr().String()
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		}
		t.Cleanup(tr.CloseIdleConnections)
		cl := &http.Client{Transport: tr}
		resp, err := cl.Get(target.String())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		mu.Lock()
		got := slices.Clone(hellos)
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("captured %d ClientHellos, want 1", len(got))
		}
		assertChromiumStockClientHello(t, got[0], host, []string{"h2", "http/1.1"})
	})

	t.Run("websocket_wss", func(t *testing.T) {
		mu.Lock()
		hellos = nil
		mu.Unlock()

		st := NewNetworkState(false)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		wsURL := mustURL(t, "wss://"+host+":"+port+"/")
		// HTTP handler returns 200 (not 101), so DialWebSocket fails after
		// completing TLS — which is all we need to capture the ClientHello.
		_, _ = l.DialWebSocket(context.Background(), WebSocketRequest{URL: wsURL, TopLevel: target})
		mu.Lock()
		got := slices.Clone(hellos)
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("captured %d ClientHellos, want 1", len(got))
		}
		assertChromiumStockClientHello(t, got[0], host, []string{"http/1.1"})
	})
}

// TestNewTLSConfig checks that every suite NewTLSConfig offers has forward
// secrecy and that callers get their own slices.
func TestNewTLSConfig(t *testing.T) {
	c := NewTLSConfig()
	if c.MinVersion != tls.VersionTLS12 || c.ClientSessionCache == nil {
		t.Fatalf("MinVersion %x, ClientSessionCache %v", c.MinVersion, c.ClientSessionCache)
	}
	names := map[uint16]string{}
	for _, s := range tls.CipherSuites() {
		names[s.ID] = s.Name
	}
	for _, id := range c.CipherSuites {
		n, ok := names[id]
		if !ok || !strings.HasPrefix(n, "TLS_ECDHE_") {
			t.Errorf("suite %04x (%q) is not a secure ECDHE suite", id, n)
		}
	}
	c.CipherSuites[0], c.CurvePreferences[0] = 0, 0
	if d := NewTLSConfig(); d.CipherSuites[0] == 0 || d.CurvePreferences[0] == 0 {
		t.Fatal("NewTLSConfig shares its slices")
	}
}
