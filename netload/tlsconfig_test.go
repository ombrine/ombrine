package netload

import (
	"bytes"
	"context"
	"crypto/md5"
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
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

type capturedClientHello struct {
	clientVersion       uint16
	ciphers             []uint16
	extensions          []uint16
	sni                 string
	supportedGroups     []tls.CurveID
	ecPointFormats      []uint8
	signatureAlgorithms []uint16
	alpn                []string
	supportedVersions   []uint16
	keyShareGroups      []tls.CurveID
	keyShareLens        []int
	pskModes            []uint8
	hasSessionTicket    bool
	hasRenegInfo        bool
	hasEMS              bool
	hasSCT              bool
	hasStatusRequest    bool
	hasPSK              bool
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
		case 13: // signature_algorithms
			if len(d) >= 2 {
				n := int(binary.BigEndian.Uint16(d[0:2]))
				for i := 2; i+1 < len(d) && i < 2+n; i += 2 {
					ch.signatureAlgorithms = append(ch.signatureAlgorithms, binary.BigEndian.Uint16(d[i:i+2]))
				}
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
		case 41:
			ch.hasPSK = true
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

// isGREASE reports whether v is an RFC 8701 GREASE codepoint (0x?a?a with
// matching high and low bytes).
func isGREASE(v uint16) bool {
	return v&0x0f0f == 0x0a0a && v>>8 == v&0xff
}

// ja3Fingerprint computes the Salesforce JA3 string and MD5 digest from a
// parsed ClientHello, stripping GREASE codepoints per the JA3 spec.
func ja3Fingerprint(ch *capturedClientHello) (raw, hash string) {
	joinU16 := func(vals []uint16) string {
		var parts []string
		for _, v := range vals {
			if !isGREASE(v) {
				parts = append(parts, strconv.Itoa(int(v)))
			}
		}
		return strings.Join(parts, "-")
	}
	var groupParts []string
	for _, g := range ch.supportedGroups {
		if !isGREASE(uint16(g)) {
			groupParts = append(groupParts, strconv.Itoa(int(g)))
		}
	}
	var ptParts []string
	for _, p := range ch.ecPointFormats {
		ptParts = append(ptParts, strconv.Itoa(int(p)))
	}
	raw = fmt.Sprintf("%d,%s,%s,%s,%s",
		ch.clientVersion,
		joinU16(ch.ciphers),
		joinU16(ch.extensions),
		strings.Join(groupParts, "-"),
		strings.Join(ptParts, "-"),
	)
	sum := md5.Sum([]byte(raw))
	return raw, hex.EncodeToString(sum[:])
}

func isASCIIAlnum(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z')
}

// ja4Parts computes the FoxIO JA4 components (JA4_a, JA4_b, JA4_c) for a
// TCP TLS ClientHello.
func ja4Parts(ch *capturedClientHello) (a, b, c string) {
	// Highest non-GREASE TLS version (from supported_versions if present).
	vers := ch.clientVersion
	var maxSV uint16
	for _, v := range ch.supportedVersions {
		if !isGREASE(v) && v > maxSV {
			maxSV = v
		}
	}
	if maxSV != 0 {
		vers = maxSV
	}
	vStr := "00"
	switch vers {
	case 0x0304:
		vStr = "13"
	case 0x0303:
		vStr = "12"
	case 0x0302:
		vStr = "11"
	case 0x0301:
		vStr = "10"
	case 0x0300:
		vStr = "s3"
	case 0x0002:
		vStr = "s2"
	}

	sniChar := "i"
	if ch.sni != "" && net.ParseIP(ch.sni) == nil {
		sniChar = "d"
	}

	var ciphers []uint16
	for _, id := range ch.ciphers {
		if !isGREASE(id) {
			ciphers = append(ciphers, id)
		}
	}
	var allExts, hashExts []uint16
	for _, et := range ch.extensions {
		if isGREASE(et) {
			continue
		}
		allExts = append(allExts, et)
		if et != 0x0000 && et != 0x0010 {
			hashExts = append(hashExts, et)
		}
	}
	cCount := min(len(ciphers), 99)
	eCount := min(len(allExts), 99)

	alpnStr := "00"
	if len(ch.alpn) > 0 && len(ch.alpn[0]) > 0 {
		p := ch.alpn[0]
		first, last := p[0], p[len(p)-1]
		if isASCIIAlnum(first) && isASCIIAlnum(last) {
			alpnStr = string([]byte{first, last})
		} else {
			fh := fmt.Sprintf("%02x", first)
			lh := fmt.Sprintf("%02x", last)
			alpnStr = string([]byte{fh[0], lh[1]})
		}
	}
	a = fmt.Sprintf("t%s%s%02d%02d%s", vStr, sniChar, cCount, eCount, alpnStr)

	// JA4_b: truncated SHA-256 of sorted non-GREASE cipher suites.
	if len(ciphers) == 0 {
		b = "000000000000"
	} else {
		slices.Sort(ciphers)
		parts := make([]string, len(ciphers))
		for i, id := range ciphers {
			parts[i] = fmt.Sprintf("%04x", id)
		}
		sum := sha256.Sum256([]byte(strings.Join(parts, ",")))
		b = hex.EncodeToString(sum[:])[:12]
	}

	// JA4_c: truncated SHA-256 of sorted non-GREASE extensions (excluding
	// SNI 0000 and ALPN 0010) + "_" + original-order signature_algorithms.
	slices.Sort(hashExts)
	extParts := make([]string, len(hashExts))
	for i, et := range hashExts {
		extParts[i] = fmt.Sprintf("%04x", et)
	}
	var sigParts []string
	for _, s := range ch.signatureAlgorithms {
		if !isGREASE(s) {
			sigParts = append(sigParts, fmt.Sprintf("%04x", s))
		}
	}
	cInput := strings.Join(extParts, ",")
	if len(sigParts) > 0 {
		cInput += "_" + strings.Join(sigParts, ",")
	}
	if cInput == "" {
		c = "000000000000"
	} else {
		sum := sha256.Sum256([]byte(cInput))
		c = hex.EncodeToString(sum[:])[:12]
	}
	return a, b, c
}

func ja4Fingerprint(ch *capturedClientHello) string {
	a, b, c := ja4Parts(ch)
	return a + "_" + b + "_" + c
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

func captureGoDefaultClientHello(t *testing.T, serverName string, alpn []string, cache tls.ClientSessionCache) *capturedClientHello {
	t.Helper()
	clientConn, serverConn := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tc := tls.Client(clientConn, &tls.Config{
			ServerName:         serverName,
			NextProtos:         alpn,
			ClientSessionCache: cache,
		})
		_ = tc.Handshake()
		_ = clientConn.Close()
	}()
	_, ch, err := readAndParseClientHello(serverConn)
	_ = serverConn.Close()
	<-done
	if err != nil {
		t.Fatalf("capture Go default ClientHello: %v", err)
	}
	return ch
}

// Known reference JA4 fingerprints and JA4_b cipher hashes for other clients
// (FoxIO JA4+ specification / public JA4 database for desktop HTTPS h2):
//   - Chrome 120–156 (BoringSSL, 15 non-GREASE suites including 4 static RSA
//     and 2 ECDHE-RSA-CBC-SHA; 16–17 non-GREASE extensions):
//     JA4_b = 8daaf6152771.
//   - Firefox 128–138+ (NSS, 17 non-GREASE suites including 4 static RSA and
//     4 ECDHE-CBC-SHA; 15–17 non-GREASE extensions):
//     JA4_b = 5b57614c22b0.
//   - Ombrine 0.1.x Chromium-like (11 suites: 6 ECDHE-AEAD + 2 ECDHE-RSA-CBC
//   - 3 TLS 1.3): JA4_b = 5e2a75874763.
const (
	chromeJA4b           = "8daaf6152771"
	firefoxJA4b          = "5b57614c22b0"
	legacyOmbrineJA4b    = "5e2a75874763"
	ombrinePinnedJA4b    = "f91f431d341e"
	ombrinePinnedJA4c    = "80e41726e5f1"
	ombrinePinnedJA4H2   = "t13d0914h2_" + ombrinePinnedJA4b + "_" + ombrinePinnedJA4c
	ombrinePinnedJA4H1   = "t13d0914h1_" + ombrinePinnedJA4b + "_" + ombrinePinnedJA4c
	ombrinePinnedJA3AES  = "15d60094b80a926938c23bc69b48e4ad"
	ombrinePinnedJA3NoHW = "47b9efe2f3a54672cbc1486330c435dc"
)

var (
	knownChromeJA4s = []string{
		"t13d1516h2_8daaf6152771_e5627efa2ab1", // Chrome 120–130 (FoxIO JA4+ db)
		"t13d1516h2_8daaf6152771_d8a2da3f94cd", // Chrome 131+ (FoxIO JA4+ db)
		"t13d1517h2_8daaf6152771_b0da82dd1658", // Chrome 131+ with 17 extensions (FoxIO JA4+ db)
	}
	knownFirefoxJA4s = []string{
		"t13d1715h2_5b57614c22b0_3d5424432f57", // Firefox 128–133 (FoxIO JA4+ db)
		"t13d1717h2_5b57614c22b0_3d5424432f57", // Firefox 134+ (FoxIO JA4+ db)
	}
)

// TestJA3JA4Helpers verifies the test JA3/JA4 calculators against known
// reference suite lists and GREASE stripping.
func TestJA3JA4Helpers(t *testing.T) {
	// Chrome's 15 non-GREASE suites + a GREASE sentinel must yield 8daaf6152771.
	chChrome := &capturedClientHello{
		clientVersion:     tls.VersionTLS12,
		supportedVersions: []uint16{0x0a0a, tls.VersionTLS13, tls.VersionTLS12},
		sni:               "example.com",
		alpn:              []string{"h2", "http/1.1"},
		ciphers: []uint16{
			0x2a2a,
			0x1301, 0x1302, 0x1303,
			0xc02b, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8,
			0xc013, 0xc014, 0x009c, 0x009d, 0x002f, 0x0035,
		},
		extensions: []uint16{0x1a1a, 0x0000, 0x0010, 0x002b},
	}
	a, b, _ := ja4Parts(chChrome)
	if a != "t13d1503h2" || b != chromeJA4b {
		t.Errorf("Chrome vector: JA4_a=%s JA4_b=%s, want t13d1503h2 %s", a, b, chromeJA4b)
	}

	// Firefox's 17 non-GREASE suites must yield 5b57614c22b0.
	chFirefox := &capturedClientHello{
		clientVersion:     tls.VersionTLS12,
		supportedVersions: []uint16{tls.VersionTLS13, tls.VersionTLS12},
		sni:               "example.com",
		alpn:              []string{"h2", "http/1.1"},
		ciphers: []uint16{
			0x1301, 0x1303, 0x1302,
			0xc02b, 0xc02f, 0xcca9, 0xcca8, 0xc02c, 0xc030,
			0xc00a, 0xc009, 0xc013, 0xc014,
			0x009c, 0x009d, 0x002f, 0x0035,
		},
	}
	_, fb, _ := ja4Parts(chFirefox)
	if fb != firefoxJA4b {
		t.Errorf("Firefox vector: JA4_b=%s, want %s", fb, firefoxJA4b)
	}

	// JA3 must strip GREASE from ciphers, extensions, and supported_groups.
	chGREASE := &capturedClientHello{
		clientVersion:   tls.VersionTLS12,
		ciphers:         []uint16{0x0a0a, 0x1301},
		extensions:      []uint16{0x1a1a, 0, 43},
		supportedGroups: []tls.CurveID{0x3a3a, tls.X25519},
		ecPointFormats:  []uint8{0},
	}
	raw, _ := ja3Fingerprint(chGREASE)
	if raw != "771,4865,0-43,29,0" {
		t.Errorf("JA3 GREASE stripping: got %q, want %q", raw, "771,4865,0-43,29,0")
	}
}

func assertOmbrineClientHello(t *testing.T, ch, goDefNoCache, goDefWithCache *capturedClientHello, wantSNI string, wantALPN []string, wantJA4 string) {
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

	// Cipher suites: 9 total (6 TLS 1.2 ECDHE-AEAD + 3 TLS 1.3 AEAD).
	if len(ch.ciphers) != 9 {
		t.Errorf("cipher suite count = %d (%x), want 9", len(ch.ciphers), ch.ciphers)
	}
	secureSuites := make(map[uint16]*tls.CipherSuite)
	for _, s := range tls.CipherSuites() {
		secureSuites[s.ID] = s
	}
	for _, id := range ch.ciphers {
		s, ok := secureSuites[id]
		if !ok {
			t.Errorf("advertised insecure or unknown cipher suite %04x in ClientHello: %x", id, ch.ciphers)
			continue
		}
		isTLS13 := len(s.SupportedVersions) == 1 && s.SupportedVersions[0] == tls.VersionTLS13
		if !isTLS13 {
			if !strings.HasPrefix(s.Name, "TLS_ECDHE_") {
				t.Errorf("TLS 1.2 suite %04x (%s) lacks forward secrecy", id, s.Name)
			}
			if !strings.Contains(s.Name, "_GCM_") && !strings.Contains(s.Name, "_CHACHA20_POLY1305_") {
				t.Errorf("TLS 1.2 suite %04x (%s) is not AEAD", id, s.Name)
			}
		}
	}
	for _, forbidden := range []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
		tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
		tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
		tls.TLS_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_RSA_WITH_AES_128_CBC_SHA,
		tls.TLS_RSA_WITH_AES_256_CBC_SHA,
		tls.TLS_ECDHE_RSA_WITH_3DES_EDE_CBC_SHA,
	} {
		if slices.Contains(ch.ciphers, forbidden) {
			t.Errorf("forbidden cipher suite %04x present in ClientHello: %x", forbidden, ch.ciphers)
		}
	}

	// Supported groups: Ombrine's 5-group set (X25519MLKEM768 + P-384, P-521,
	// X25519, P-256 in Go 1.27's wire preference order). Go 1.27's NIST PQ
	// hybrids (SecP256r1MLKEM768, SecP384r1MLKEM1024) are intentionally absent.
	wantGroups := []tls.CurveID{
		tls.X25519MLKEM768,
		tls.CurveP384,
		tls.CurveP521,
		tls.X25519,
		tls.CurveP256,
	}
	if !slices.Equal(ch.supportedGroups, wantGroups) {
		t.Errorf("supported_groups = %v, want %v", ch.supportedGroups, wantGroups)
	}
	for _, excluded := range []tls.CurveID{tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024} {
		if slices.Contains(ch.supportedGroups, excluded) {
			t.Errorf("supported_groups %v unexpectedly contains Go-default hybrid %v", ch.supportedGroups, excluded)
		}
	}

	// Key shares: deliberate hybrid + X25519 pair (not Go 1.27's default
	// hybrid + CurveP384 pair).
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

	// Fingerprint pinning and distinctness assertions.
	_, gotJA4b, _ := ja4Parts(ch)
	if gotJA4b != ombrinePinnedJA4b {
		t.Errorf("JA4_b = %s (ciphers=%x), want %s", gotJA4b, ch.ciphers, ombrinePinnedJA4b)
	}

	// On a non-resumed ClientHello (no pre_shared_key extension 41), pin the
	// full JA4 and JA3 fingerprints and verify distinctness from Go defaults,
	// Chrome, Firefox, and the legacy Chromium-like Ombrine profile.
	if !ch.hasPSK {
		gotJA4 := ja4Fingerprint(ch)
		if gotJA4 != wantJA4 {
			t.Errorf("JA4 = %s, want pinned %s (exts=%v sigalgs=%x)", gotJA4, wantJA4, ch.extensions, ch.signatureAlgorithms)
		}

		ja3Raw, gotJA3 := ja3Fingerprint(ch)
		wantJA3 := ombrinePinnedJA3NoHW
		if len(ch.ciphers) > 0 && ch.ciphers[0] == tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256 {
			wantJA3 = ombrinePinnedJA3AES
		}
		if gotJA3 != wantJA3 {
			t.Errorf("JA3 = %s (raw=%s), want pinned %s", gotJA3, ja3Raw, wantJA3)
		}

		// Must differ from Go's default ClientHello (both without and with a
		// session cache), computed live in-test.
		for _, tc := range []struct {
			name string
			def  *capturedClientHello
		}{
			{"go_default_no_cache", goDefNoCache},
			{"go_default_with_cache", goDefWithCache},
		} {
			defJA4 := ja4Fingerprint(tc.def)
			_, defJA4b, _ := ja4Parts(tc.def)
			_, defJA3 := ja3Fingerprint(tc.def)
			if gotJA4 == defJA4 {
				t.Errorf("Ombrine JA4 %s collides with %s JA4", gotJA4, tc.name)
			}
			if gotJA4b == defJA4b {
				t.Errorf("Ombrine JA4_b %s collides with %s JA4_b", gotJA4b, tc.name)
			}
			if gotJA3 == defJA3 {
				t.Errorf("Ombrine JA3 %s collides with %s JA3", gotJA3, tc.name)
			}
		}

		// Must differ from Chrome, Firefox, and the old Chromium-like profile.
		if gotJA4b == chromeJA4b || gotJA4b == firefoxJA4b || gotJA4b == legacyOmbrineJA4b {
			t.Errorf("Ombrine JA4_b %s collides with Chrome/Firefox/legacy profile", gotJA4b)
		}
		for _, ref := range knownChromeJA4s {
			if gotJA4 == ref {
				t.Errorf("Ombrine JA4 %s matches known Chrome JA4 %s", gotJA4, ref)
			}
		}
		for _, ref := range knownFirefoxJA4s {
			if gotJA4 == ref {
				t.Errorf("Ombrine JA4 %s matches known Firefox JA4 %s", gotJA4, ref)
			}
		}
	}
}

func TestClientHelloOmbrineProfile(t *testing.T) {
	const host = "tlsmatch.test"
	goDefNoCacheH2 := captureGoDefaultClientHello(t, host, []string{"h2", "http/1.1"}, nil)
	goDefWithCacheH2 := captureGoDefaultClientHello(t, host, []string{"h2", "http/1.1"}, noopSessionCache{})
	goDefNoCacheH1 := captureGoDefaultClientHello(t, host, []string{"http/1.1"}, nil)
	goDefWithCacheH1 := captureGoDefaultClientHello(t, host, []string{"http/1.1"}, noopSessionCache{})

	ca, leaf := regressCA(t, host)
	startServer := func(t *testing.T, nextProtos []string) (string, *sync.Mutex, *[]*capturedClientHello, *[]bool) {
		t.Helper()
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		var mu sync.Mutex
		var hellos []*capturedClientHello
		var resumed []bool
		tlsCfg := &tls.Config{
			Certificates: []tls.Certificate{leaf},
			NextProtos:   nextProtos,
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
		return ln.Addr().String(), &mu, &hellos, &resumed
	}

	h2Addr, mu, hellos, resumed := startServer(t, []string{"h2", "http/1.1"})
	_, port, _ := net.SplitHostPort(h2Addr)
	target := mustURL(t, "https://"+host+":"+port+"/")

	var regularFirstJA4, regularFirstJA3 string

	t.Run("regular_profile_http2_resumes", func(t *testing.T) {
		mu.Lock()
		*hellos, *resumed = nil, nil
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
		got := slices.Clone(*hellos)
		res := slices.Clone(*resumed)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("captured %d ClientHellos, want 2", len(got))
		}
		if got[0].hasPSK {
			t.Error("first ClientHello unexpectedly carried pre_shared_key")
		}
		if !got[1].hasPSK {
			t.Error("second ClientHello missing pre_shared_key for TLS 1.3 resumption")
		}
		assertOmbrineClientHello(t, got[0], goDefNoCacheH2, goDefWithCacheH2, host, []string{"h2", "http/1.1"}, ombrinePinnedJA4H2)
		assertOmbrineClientHello(t, got[1], goDefNoCacheH2, goDefWithCacheH2, host, []string{"h2", "http/1.1"}, ombrinePinnedJA4H2)
		if !slices.Equal(res, []bool{false, true}) {
			t.Errorf("resumed = %v, want [false true] (the second connection resumes)", res)
		}
		regularFirstJA4 = ja4Fingerprint(got[0])
		_, regularFirstJA3 = ja3Fingerprint(got[0])
	})

	t.Run("private_profile_no_resumption_identical_hello", func(t *testing.T) {
		mu.Lock()
		*hellos, *resumed = nil, nil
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
		got := slices.Clone(*hellos)
		res := slices.Clone(*resumed)
		mu.Unlock()
		if len(got) != 2 {
			t.Fatalf("captured %d ClientHellos, want 2", len(got))
		}
		for i, ch := range got {
			if ch.hasPSK {
				t.Errorf("private connection %d unexpectedly carried pre_shared_key", i)
			}
			assertOmbrineClientHello(t, ch, goDefNoCacheH2, goDefWithCacheH2, host, []string{"h2", "http/1.1"}, ombrinePinnedJA4H2)
			if regularFirstJA4 != "" && ja4Fingerprint(ch) != regularFirstJA4 {
				t.Errorf("private connection %d JA4 = %s, want regular %s", i, ja4Fingerprint(ch), regularFirstJA4)
			}
			_, j3 := ja3Fingerprint(ch)
			if regularFirstJA3 != "" && j3 != regularFirstJA3 {
				t.Errorf("private connection %d JA3 = %s, want regular %s", i, j3, regularFirstJA3)
			}
		}
		for i, r := range res {
			if r {
				t.Errorf("connection %d unexpectedly resumed in private mode", i)
			}
		}
	})

	t.Run("http1_server", func(t *testing.T) {
		h1Addr, h1Mu, h1Hellos, _ := startServer(t, []string{"http/1.1"})
		_, h1Port, _ := net.SplitHostPort(h1Addr)
		h1Target := mustURL(t, "https://"+host+":"+h1Port+"/")

		st := NewNetworkState(false)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		resp, err := l.Fetch(context.Background(), Request{URL: h1Target, TopLevel: h1Target, Cache: CacheNoStore})
		if err != nil {
			t.Fatalf("http1 fetch: %v", err)
		}
		if resp.Proto != "HTTP/1.1" {
			t.Fatalf("Proto = %q, want HTTP/1.1", resp.Proto)
		}
		h1Mu.Lock()
		got := slices.Clone(*h1Hellos)
		h1Mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("captured %d ClientHellos, want 1", len(got))
		}
		assertOmbrineClientHello(t, got[0], goDefNoCacheH2, goDefWithCacheH2, host, []string{"h2", "http/1.1"}, ombrinePinnedJA4H2)
	})

	t.Run("standalone_NewTransport", func(t *testing.T) {
		mu.Lock()
		*hellos = nil
		mu.Unlock()

		tr := NewTransport()
		tr.Proxy = nil
		pool := x509.NewCertPool()
		pool.AddCert(ca)
		tr.TLSClientConfig.RootCAs = pool
		tr.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, h2Addr)
		}
		t.Cleanup(tr.CloseIdleConnections)
		cl := &http.Client{Transport: tr}
		resp, err := cl.Get(target.String())
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		mu.Lock()
		got := slices.Clone(*hellos)
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("captured %d ClientHellos, want 1", len(got))
		}
		assertOmbrineClientHello(t, got[0], goDefNoCacheH2, goDefWithCacheH2, host, []string{"h2", "http/1.1"}, ombrinePinnedJA4H2)
	})

	t.Run("websocket_wss", func(t *testing.T) {
		mu.Lock()
		*hellos = nil
		mu.Unlock()

		st := NewNetworkState(false)
		st.SetExtraRoots([]*x509.Certificate{ca})
		l := regressLoader(st)
		wsURL := mustURL(t, "wss://"+host+":"+port+"/")
		// HTTP handler returns 200 (not 101), so DialWebSocket fails after
		// completing TLS — which is all we need to capture the ClientHello.
		_, _ = l.DialWebSocket(context.Background(), WebSocketRequest{URL: wsURL, TopLevel: target})
		mu.Lock()
		got := slices.Clone(*hellos)
		mu.Unlock()
		if len(got) != 1 {
			t.Fatalf("captured %d ClientHellos, want 1", len(got))
		}
		assertOmbrineClientHello(t, got[0], goDefNoCacheH1, goDefWithCacheH1, host, []string{"http/1.1"}, ombrinePinnedJA4H1)
	})
}

// TestNewTLSConfig checks that NewTLSConfig returns Ombrine's explicit
// forward-secret AEAD-only TLS 1.2+ profile with its own cloned slices,
// non-storing session cache, and revocation checks.
func TestNewTLSConfig(t *testing.T) {
	c := NewTLSConfig()
	if c.MinVersion != tls.VersionTLS12 || c.ClientSessionCache == nil || c.VerifyConnection == nil {
		t.Fatalf("MinVersion %x, ClientSessionCache %v, VerifyConnection %v",
			c.MinVersion, c.ClientSessionCache, c.VerifyConnection != nil)
	}
	if len(c.CipherSuites) != 6 {
		t.Fatalf("CipherSuites = %x (len %d), want 6 ECDHE-AEAD suites", c.CipherSuites, len(c.CipherSuites))
	}
	names := map[uint16]string{}
	for _, s := range tls.CipherSuites() {
		names[s.ID] = s.Name
	}
	for _, id := range c.CipherSuites {
		n, ok := names[id]
		if !ok || !strings.HasPrefix(n, "TLS_ECDHE_") || (!strings.Contains(n, "_GCM_") && !strings.Contains(n, "_CHACHA20_POLY1305_")) {
			t.Errorf("suite %04x (%q) is not a secure ECDHE-AEAD suite", id, n)
		}
	}
	wantCurves := []tls.CurveID{
		tls.X25519MLKEM768,
		tls.X25519,
		tls.CurveP256,
		tls.CurveP384,
		tls.CurveP521,
	}
	if !slices.Equal(c.CurvePreferences, wantCurves) {
		t.Errorf("CurvePreferences = %v, want %v", c.CurvePreferences, wantCurves)
	}
	c.CipherSuites[0], c.CurvePreferences[0], c.MinVersion = 0, 0, 0
	d := NewTLSConfig()
	if d == c || d.MinVersion != tls.VersionTLS12 || d.CipherSuites[0] == 0 || d.CurvePreferences[0] == 0 {
		t.Fatal("NewTLSConfig shares its config or slices")
	}
}
