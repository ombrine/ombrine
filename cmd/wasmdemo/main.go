// Command wasmdemo serves Ombrine compiled to WebAssembly: the demo
// page (index.html), Go's wasm_exec.js and the module, so that the
// browser runs inside another browser's <canvas>. Developer tool; see
// README.md for the build.
//
//	wasmdemo [-addr 127.0.0.1:8080] [-wasm browser.wasm] [-proxy ws://host:8090/dial -token T] [-host name,...] [-cert server.crt -key server.key -client-ca ca.crt]
//
// -proxy and -token are handed to the page as browserGo.proxy/token: the
// WebSocket relay (cmd/wsproxy) the module dials through. The page
// fetches them from /config.json, which is served to same-origin
// requests only (see configHandler): the token is a secret and must not
// be readable by other origins. A browser.wasm.gz next to the module (or
// passed directly to -wasm) is served to clients that accept gzip, and
// decompressed on the fly when only the .gz file is present.
package main

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	xdraw "golang.org/x/image/draw"
)

//go:embed index.html wasm_exec.js
var files embed.FS

//go:embed manifest.webmanifest
var manifestJSON []byte

const defaultMaxWasmBytes int64 = 256 << 20

var (
	touchIconOnce sync.Once
	touchIconPNG  []byte
)

// appleTouchIcon returns a 180×180 opaque PNG of the Ombrine logo on
// its Ink (#102B40) background, scaled from the embedded brand icon.
// iOS fills transparent areas of apple-touch-icon with black, so
// compositing onto Ink before downscaling matches the disc seamlessly.
func appleTouchIcon() []byte {
	touchIconOnce.Do(func() {
		const size = 180
		src := brand.IconAtLeast(size)
		if src == nil {
			return
		}
		ink := color.RGBA{0x10, 0x2B, 0x40, 0xFF}
		flat := image.NewRGBA(src.Bounds())
		draw.Draw(flat, flat.Bounds(), image.NewUniform(ink), image.Point{}, draw.Src)
		draw.Draw(flat, flat.Bounds(), src, src.Bounds().Min, draw.Over)
		dst := image.NewRGBA(image.Rect(0, 0, size, size))
		xdraw.CatmullRom.Scale(dst, dst.Bounds(), flat, flat.Bounds(), xdraw.Src, nil)
		var buf bytes.Buffer
		if err := png.Encode(&buf, dst); err == nil {
			touchIconPNG = buf.Bytes()
		}
	})
	return touchIconPNG
}

// server holds what the handlers serve.
type server struct {
	wasm         string   // path of the module (or its .gz copy)
	config       []byte   // /config.json body
	rootsPEM     []byte   // nil: no CA bundle
	hosts        []string // extra host names accepted for /config.json (-host)
	maxWasmBytes int64    // decompression cap for gz-only mode (0 = defaultMaxWasmBytes)

	refusedOnce sync.Once
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	wasm := flag.String("wasm", "browser.wasm", "the module or its .gz copy (GOOS=js GOARCH=wasm build of ./cmd/browser)")
	proxy := flag.String("proxy", "", "relay WebSocket URL for the page (cmd/wsproxy), e.g. ws://127.0.0.1:8090/dial")
	token := flag.String("token", "", "relay token for the page")
	home := flag.String("home", "", "first page (default http://demo.test/, built into the module)")
	roots := flag.String("roots", "", "PEM bundle of trusted CAs handed to the module (default: the system bundle)")
	hosts := flag.String("host", "", "comma-separated host names the page may be served under besides IP addresses and localhost (the relay settings are refused to other Host headers)")
	certFile := flag.String("cert", "", "TLS server certificate PEM file (reloaded automatically when updated)")
	keyFile := flag.String("key", "", "TLS server private key PEM file (reloaded automatically when updated)")
	clientCA := flag.String("client-ca", "", "PEM CA bundle for required client certificates (applied to every request)")
	allowNoClientCert := flag.Bool("allow-no-client-cert", false, "allow HTTPS without -client-ca (unsafe unless the network already restricts who can connect, e.g. Tailscale)")
	genCerts := flag.String("gen-certs", "", "generate a private CA, server cert (for -host), and client cert in DIR, then exit")
	flag.Parse()
	if *genCerts != "" {
		if err := generateCerts(*genCerts, splitList(*hosts)); err != nil {
			log.Fatalf("wasmdemo: %v", err)
		}
		fmt.Printf("wasmdemo: wrote CA, server, and client certificates to %s\n", *genCerts)
		fmt.Printf("To bundle the client certificate for an iPhone:\n  openssl pkcs12 -export -inkey %s -in %s -certfile %s -out %s\n",
			filepath.Join(*genCerts, "client.key"),
			filepath.Join(*genCerts, "client.crt"),
			filepath.Join(*genCerts, "ca.crt"),
			filepath.Join(*genCerts, "client.p12"))
		return
	}
	tlsOpts := tlsOptions{
		CertFile:          *certFile,
		KeyFile:           *keyFile,
		ClientCAFile:      *clientCA,
		AllowNoClientCert: *allowNoClientCert,
	}
	tlsCfg, _, err := buildTLSConfig(tlsOpts, log.Printf)
	if err != nil {
		log.Fatalf("wasmdemo: %v", err)
	}
	found, err := checkWasm(*wasm)
	if err != nil {
		log.Fatalf("wasmdemo: %v (build it: see cmd/wasmdemo/README.md)", err)
	}
	if tlsCfg != nil && strings.HasPrefix(strings.ToLower(*proxy), "ws://") {
		log.Printf("wasmdemo: warning: -proxy uses ws:// while serving HTTPS; browsers block mixed-content WebSockets, use wss://")
	}
	s := &server{wasm: *wasm, rootsPEM: loadRoots(*roots), hosts: splitList(*hosts)}
	s.config, _ = json.Marshal(map[string]string{"proxy": *proxy, "token": *token, "home": *home})
	ln, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatalf("wasmdemo: listen %s: %v", *addr, err)
	}
	limited := newLimitListener(ln, defaultMaxConns)
	srv := newHTTPServer(*addr, s.handler(), tlsCfg)
	if tlsCfg != nil {
		if tlsOpts.AllowNoClientCert {
			log.Printf("wasmdemo: warning: serving HTTPS without -client-ca (-allow-no-client-cert); make sure the network restricts who can connect")
			log.Printf("wasmdemo: serving https://%s/ (module %s, NO client cert check)", *addr, found)
		} else {
			log.Printf("wasmdemo: serving https://%s/ (module %s, client cert required)", *addr, found)
		}
		log.Fatal(srv.ServeTLS(limited, "", ""))
	}
	log.Printf("wasmdemo: serving http://%s/ (module %s)", *addr, found)
	log.Fatal(srv.Serve(limited))
}

// wasmPaths splits a -wasm path into the plain and gzipped module paths.
// An explicit .gz path serves only that file (never a sibling plain file
// or .gz.gz).
func wasmPaths(path string) (plain, gz string) {
	if strings.HasSuffix(path, ".gz") {
		return "", path
	}
	return path, path + ".gz"
}

// checkWasm verifies that either the plain module or its .gz copy exists
// as a regular file, returning the path found for logging.
func checkWasm(path string) (string, error) {
	plain, gz := wasmPaths(path)
	var firstErr error
	for _, p := range []string{plain, gz} {
		if p == "" {
			continue
		}
		fi, err := os.Stat(p)
		if err == nil {
			if !fi.Mode().IsRegular() {
				return "", fmt.Errorf("%s is not a regular file", p)
			}
			return p, nil
		}
		if firstErr == nil {
			firstErr = err
		}
	}
	return "", firstErr
}

func isRegularFile(path string) bool {
	if path == "" {
		return false
	}
	fi, err := os.Stat(path)
	return err == nil && fi.Mode().IsRegular()
}

// acceptsGzip reports whether an Accept-Encoding header accepts gzip
// with a non-zero quality value.
func acceptsGzip(header string) bool {
	for _, item := range strings.Split(header, ",") {
		enc, params, _ := strings.Cut(item, ";")
		if !strings.EqualFold(strings.TrimSpace(enc), "gzip") {
			continue
		}
		q := 1.0
		for _, p := range strings.Split(params, ";") {
			k, v, ok := strings.Cut(p, "=")
			if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
				if parsed, err := strconv.ParseFloat(strings.TrimSpace(v), 64); err == nil {
					q = parsed
				}
			}
		}
		if q > 0 {
			return true
		}
	}
	return false
}

func splitList(s string) []string {
	var out []string
	for _, h := range strings.Split(s, ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			out = append(out, h)
		}
	}
	return out
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/config.json", s.configHandler)
	mux.HandleFunc("/browser.wasm", s.wasmHandler)
	mux.HandleFunc("/apple-touch-icon.png", s.touchIconHandler)
	mux.HandleFunc("/manifest.webmanifest", s.manifestHandler)
	mux.HandleFunc("/roots.pem", func(w http.ResponseWriter, r *http.Request) {
		if s.rootsPEM == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(s.rootsPEM)
	})
	static := http.FileServer(http.FS(files))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" && r.URL.Path != "/index.html" && r.URL.Path != "/wasm_exec.js" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		static.ServeHTTP(w, r)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

func (s *server) wasmHandler(w http.ResponseWriter, r *http.Request) {
	plain, gz := wasmPaths(s.wasm)
	hasPlain := isRegularFile(plain)
	hasGz := isRegularFile(gz)
	if !hasPlain && !hasGz {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/wasm")
	w.Header().Set("Cache-Control", "no-cache")
	if hasGz {
		w.Header().Add("Vary", "Accept-Encoding")
	}
	if hasGz && acceptsGzip(r.Header.Get("Accept-Encoding")) {
		w.Header().Set("Content-Encoding", "gzip")
		http.ServeFile(w, r, gz)
		return
	}
	if hasPlain {
		http.ServeFile(w, r, plain)
		return
	}
	s.serveGunzip(w, r, gz)
}

// serveGunzip decompresses gzPath on the fly for clients that do not
// accept gzip, bounded to s.maxWasmBytes (default 256 MiB) in O(1) RAM.
func (s *server) serveGunzip(w http.ResponseWriter, r *http.Request, gzPath string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	f, err := os.Open(gzPath)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	gr, err := gzip.NewReader(f)
	if err != nil {
		http.Error(w, "invalid gzip wasm module", http.StatusInternalServerError)
		return
	}
	defer gr.Close()
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	limit := s.maxWasmBytes
	if limit <= 0 {
		limit = defaultMaxWasmBytes
	}
	// Read the first chunk (at most min(32 KiB, limit+1)) before sending
	// status 200 so corrupt streams or small-limit overflows return a clean
	// HTTP 500 without buffering the whole module.
	firstCap := int64(32 << 10)
	if limit+1 < firstCap {
		firstCap = limit + 1
	}
	buf := make([]byte, firstCap)
	n, readErr := io.ReadFull(gr, buf)
	if readErr != nil && readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
		http.Error(w, "corrupt gzip wasm module", http.StatusInternalServerError)
		return
	}
	if int64(n) > limit {
		http.Error(w, "decompressed wasm module exceeds size limit", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	if n > 0 {
		if _, err := w.Write(buf[:n]); err != nil {
			return
		}
	}
	if readErr == io.EOF || readErr == io.ErrUnexpectedEOF {
		return
	}
	rem := limit - int64(n)
	if rem > 0 {
		written, err := io.CopyBuffer(w, io.LimitReader(gr, rem), buf)
		if err != nil {
			log.Printf("wasmdemo: decompressing %s: %v", gzPath, err)
			return
		}
		rem -= written
	}
	if rem == 0 {
		var extra [1]byte
		if m, _ := gr.Read(extra[:]); m > 0 {
			log.Printf("wasmdemo: decompressed %s exceeds %d-byte limit; truncating", gzPath, limit)
		}
	}
}

func (s *server) touchIconHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	icon := appleTouchIcon()
	if len(icon) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	http.ServeContent(w, r, "apple-touch-icon.png", time.Time{}, bytes.NewReader(icon))
}

func (s *server) manifestHandler(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/manifest+json")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
	http.ServeContent(w, r, "manifest.webmanifest", time.Time{}, bytes.NewReader(manifestJSON))
}

// configHandler serves the relay settings (including the relay token)
// as JSON to the demo page's own fetch() only. JSON is not executable
// as a classic script, nosniff and Cross-Origin-Resource-Policy keep
// browsers from handing it to another origin's <script> or no-cors
// fetch, and the request checks below refuse cross-origin requests
// outright (Sec-Fetch-Site, Origin) as well as Host names that are not
// this server's (a DNS-rebinding page is same-origin with itself but
// sends its own host name).
func (s *server) configHandler(w http.ResponseWriter, r *http.Request) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Vary", "Origin, Sec-Fetch-Site")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		h.Set("Allow", "GET, HEAD")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if reason := s.refuseConfig(r); reason != "" {
		s.refusedOnce.Do(func() {
			log.Printf("wasmdemo: refused /config.json to a request from another origin or host (%s); this is logged once. Under a host name, list it with -host", reason)
		})
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	h.Set("Content-Type", "application/json")
	w.Write(s.config)
}

// refuseConfig returns why r may not read the config ("" if it may).
func (s *server) refuseConfig(r *http.Request) string {
	if !s.allowedHost(r.Host) {
		return "Host " + quoteShort(r.Host) + " is not this server's"
	}
	switch site := r.Header.Get("Sec-Fetch-Site"); site {
	case "", "same-origin", "none": // none: the user opened the URL
	default:
		return "Sec-Fetch-Site " + quoteShort(site)
	}
	if o := r.Header.Get("Origin"); o != "" {
		wantHTTPS := "https://" + r.Host
		if r.TLS != nil {
			if o != wantHTTPS {
				return "Origin " + quoteShort(o)
			}
		} else if o != "http://"+r.Host && o != wantHTTPS {
			return "Origin " + quoteShort(o)
		}
	}
	return ""
}

// allowedHost reports whether host (a Host header) names this server: an
// IP address, localhost (or a name under .localhost) or a -host name, on
// any port. DNS rebinding needs a host name the attacker controls, which
// is none of these.
func (s *server) allowedHost(host string) bool {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.ToLower(strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "["), "]"), "."))
	if name == "" {
		return false
	}
	if net.ParseIP(name) != nil || name == "localhost" || strings.HasSuffix(name, ".localhost") {
		return true
	}
	for _, h := range s.hosts {
		if name == h {
			return true
		}
	}
	return false
}

func quoteShort(s string) string {
	if len(s) > 64 {
		s = s[:64] + "..."
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// systemBundles are the usual locations of the system CA bundle.
var systemBundles = []string{
	"/etc/ssl/certs/ca-certificates.crt", // Debian, Ubuntu, Arch
	"/etc/pki/tls/certs/ca-bundle.crt",   // Fedora, RHEL
	"/etc/ssl/cert.pem",                  // macOS, Alpine, BSDs
	"/etc/ssl/ca-bundle.pem",             // openSUSE
}

// loadRoots reads the CA bundle for the module (nil if none is found:
// https then fails in the page).
func loadRoots(path string) []byte {
	paths := systemBundles
	if path != "" {
		paths = []string{path}
	}
	for _, p := range paths {
		if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
			return b
		}
	}
	log.Printf("wasmdemo: no CA bundle found (-roots): https will fail in the page")
	return nil
}
