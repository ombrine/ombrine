package main

import (
	"bytes"
	"compress/gzip"
	"crypto/tls"
	"encoding/json"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testToken = "relay-token-canary"

func testServer(t *testing.T, hosts ...string) *server {
	t.Helper()
	wasm := filepath.Join(t.TempDir(), "browser.wasm")
	if err := os.WriteFile(wasm, []byte("\x00asm\x01\x00\x00\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &server{wasm: wasm, rootsPEM: []byte("-----BEGIN CERTIFICATE-----\n"), hosts: hosts}
	s.config, _ = json.Marshal(map[string]string{"proxy": "ws://127.0.0.1:8090/dial", "token": testToken, "home": ""})
	return s
}

func get(t *testing.T, h http.Handler, method, path, host string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://"+host+path, nil)
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// The demo page's own fetch gets the settings as non-executable JSON with
// the headers that keep browsers from exposing it to other origins.
func TestConfigSameOrigin(t *testing.T) {
	h := testServer(t).handler()
	for _, hdr := range []map[string]string{
		nil, // a browser without Fetch Metadata
		{"Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"},
		{"Sec-Fetch-Site": "same-origin", "Origin": "http://127.0.0.1:8080"},
		{"Sec-Fetch-Site": "none"}, // the user opened the URL
	} {
		w := get(t, h, "GET", "/config.json", "127.0.0.1:8080", hdr)
		if w.Code != 200 {
			t.Fatalf("%v: status %d", hdr, w.Code)
		}
		var cfg map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &cfg); err != nil || cfg["token"] != testToken || cfg["proxy"] == "" {
			t.Errorf("%v: config %q (%v)", hdr, w.Body.String(), err)
		}
		for k, want := range map[string]string{
			"Content-Type":                 "application/json",
			"X-Content-Type-Options":       "nosniff",
			"Cross-Origin-Resource-Policy": "same-origin",
			"Cache-Control":                "no-store",
		} {
			if got := w.Header().Get(k); got != want {
				t.Errorf("%v: %s = %q, want %q", hdr, k, got, want)
			}
		}
		if got := w.Header().Get("Access-Control-Allow-Origin"); got != "" {
			t.Errorf("%v: Access-Control-Allow-Origin = %q", hdr, got)
		}
	}
}

// Cross-origin and cross-site requests (a <script src>, an <img>, a
// no-cors or CORS fetch from another port or site) never get the token.
func TestConfigCrossOriginRefused(t *testing.T) {
	h := testServer(t).handler()
	for _, hdr := range []map[string]string{
		{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"}, // other port, same host
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"},
		{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "cors", "Origin": "http://evil.example"},
		{"Origin": "http://127.0.0.1:9999"}, // no Fetch Metadata, other origin
		{"Origin": "null"},
		{"Sec-Fetch-Site": "bogus"},
	} {
		w := get(t, h, "GET", "/config.json", "127.0.0.1:8080", hdr)
		if w.Code != http.StatusForbidden {
			t.Errorf("%v: status %d, want 403", hdr, w.Code)
		}
		if strings.Contains(w.Body.String(), testToken) {
			t.Errorf("%v: token in refused response", hdr)
		}
		if got := w.Header().Get("Cross-Origin-Resource-Policy"); got != "same-origin" {
			t.Errorf("%v: Cross-Origin-Resource-Policy = %q", hdr, got)
		}
	}
	if w := get(t, h, "POST", "/config.json", "127.0.0.1:8080", nil); w.Code != http.StatusMethodNotAllowed || strings.Contains(w.Body.String(), testToken) {
		t.Errorf("POST: status %d body %q", w.Code, w.Body.String())
	}
}

// Over direct HTTPS (r.TLS != nil), an http:// Origin header for the same host
// is cross-origin and must be refused.
func TestConfigHTTPSOriginDowngradeRefused(t *testing.T) {
	h := testServer(t).handler()
	r := httptest.NewRequest("GET", "https://127.0.0.1:8443/config.json", nil)
	r.Host = "127.0.0.1:8443"
	r.TLS = &tls.ConnectionState{}
	r.Header.Set("Origin", "http://127.0.0.1:8443")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("http Origin over TLS: status %d, want 403", w.Code)
	}
	if strings.Contains(w.Body.String(), testToken) {
		t.Errorf("http Origin over TLS leaked token")
	}
}

// A DNS-rebinding page is same-origin with itself but sends its own host
// name: only IP addresses, localhost and -host names get the config.
func TestConfigHostCheck(t *testing.T) {
	h := testServer(t, "demo.example").handler()
	for host, ok := range map[string]bool{
		"127.0.0.1:8080":                     true,
		"[::1]:8080":                         true,
		"192.168.1.20:8080":                  true,
		"localhost:8080":                     true,
		"LOCALHOST.:8080":                    true,
		"app.localhost:8080":                 true,
		"demo.example":                       true,
		"demo.example:8080":                  true,
		"rebind.attacker.example":            false,
		"rebind.attacker.example:8080":       false,
		"localhost.attacker.example:8080":    false,
		"demo.example.attacker.example:8080": false,
		"":                                   false,
	} {
		w := get(t, h, "GET", "/config.json", host, map[string]string{"Sec-Fetch-Site": "same-origin"})
		if got := w.Code == 200; got != ok {
			t.Errorf("Host %q: status %d, want allowed=%v", host, w.Code, ok)
		}
		if !ok && strings.Contains(w.Body.String(), testToken) {
			t.Errorf("Host %q: token in refused response", host)
		}
	}
}

// No other endpoint carries the token; the old executable /config.js is
// gone, and the page loads the settings with fetch(), not a script.
func TestNoTokenElsewhere(t *testing.T) {
	h := testServer(t).handler()
	for _, p := range []string{"/", "/index.html", "/wasm_exec.js", "/apple-touch-icon.png", "/manifest.webmanifest", "/config.js", "/roots.pem", "/browser.wasm", "/config.json/x"} {
		w := get(t, h, "GET", p, "127.0.0.1:8080", map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Dest": "script"})
		body, _ := io.ReadAll(w.Body)
		if strings.Contains(string(body), testToken) {
			t.Errorf("%s: response contains the token", p)
		}
		if got := w.Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", p, got)
		}
	}
	if w := get(t, h, "GET", "/config.js", "127.0.0.1:8080", nil); w.Code != http.StatusNotFound {
		t.Errorf("/config.js: status %d, want 404", w.Code)
	}
	page := get(t, h, "GET", "/", "127.0.0.1:8080", nil).Body.String()
	if !strings.Contains(page, `fetch("config.json"`) || strings.Contains(page, "config.js\"") || strings.Contains(page, "<script src=\"config") {
		t.Errorf("index.html must fetch config.json and not load a config script")
	}
}

func TestIOSHomeScreenMeta(t *testing.T) {
	h := testServer(t).handler()
	w := get(t, h, "GET", "/", "127.0.0.1:8080", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /: status %d", w.Code)
	}
	page := w.Body.String()
	for _, want := range []string{
		`<meta name="apple-mobile-web-app-capable" content="yes">`,
		`<meta name="apple-mobile-web-app-title" content="Ombrine">`,
		`<meta name="theme-color" content="#102B40">`,
		`viewport-fit=cover`,
		`user-scalable=no`,
		`rel="apple-touch-icon"`,
		`/apple-touch-icon.png`,
		`rel="manifest"`,
		`/manifest.webmanifest`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("index.html missing %q", want)
		}
	}
}

func TestAppleTouchIcon(t *testing.T) {
	h := testServer(t).handler()
	w := get(t, h, "GET", "/apple-touch-icon.png", "127.0.0.1:8080", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /apple-touch-icon.png: status %d", w.Code)
	}
	for k, want := range map[string]string{
		"Content-Type":                 "image/png",
		"X-Content-Type-Options":       "nosniff",
		"Cross-Origin-Resource-Policy": "same-origin",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if strings.Contains(w.Body.String(), testToken) {
		t.Error("apple-touch-icon response contains token")
	}
	img, err := png.Decode(bytes.NewReader(w.Body.Bytes()))
	if err != nil {
		t.Fatalf("png.Decode: %v", err)
	}
	if b := img.Bounds(); b.Dx() != 180 || b.Dy() != 180 {
		t.Fatalf("icon dimensions %dx%d, want 180x180", b.Dx(), b.Dy())
	}
	// Corners must be opaque Ink (#102B40) so iOS does not fill transparency with black.
	got := color.RGBAModel.Convert(img.At(0, 0)).(color.RGBA)
	wantInk := color.RGBA{0x10, 0x2B, 0x40, 0xFF}
	if got != wantInk {
		t.Errorf("corner pixel = %+v, want %+v", got, wantInk)
	}
	if hw := get(t, h, "HEAD", "/apple-touch-icon.png", "127.0.0.1:8080", nil); hw.Code != http.StatusOK || hw.Body.Len() != 0 {
		t.Errorf("HEAD /apple-touch-icon.png: status %d len %d", hw.Code, hw.Body.Len())
	}
	if pw := get(t, h, "POST", "/apple-touch-icon.png", "127.0.0.1:8080", nil); pw.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /apple-touch-icon.png: status %d, want 405", pw.Code)
	}
}

func TestManifest(t *testing.T) {
	h := testServer(t).handler()
	w := get(t, h, "GET", "/manifest.webmanifest", "127.0.0.1:8080", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /manifest.webmanifest: status %d", w.Code)
	}
	for k, want := range map[string]string{
		"Content-Type":                 "application/manifest+json",
		"X-Content-Type-Options":       "nosniff",
		"Cross-Origin-Resource-Policy": "same-origin",
	} {
		if got := w.Header().Get(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if strings.Contains(w.Body.String(), testToken) {
		t.Error("manifest response contains token")
	}
	var m struct {
		Name            string `json:"name"`
		ShortName       string `json:"short_name"`
		StartURL        string `json:"start_url"`
		Display         string `json:"display"`
		ThemeColor      string `json:"theme_color"`
		BackgroundColor string `json:"background_color"`
		Icons           []struct {
			Src   string `json:"src"`
			Sizes string `json:"sizes"`
			Type  string `json:"type"`
		} `json:"icons"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatalf("json.Unmarshal: %v", err)
	}
	if m.Name != "Ombrine" || m.ShortName != "Ombrine" || m.Display != "standalone" || m.ThemeColor != "#102B40" {
		t.Errorf("unexpected manifest fields: %+v", m)
	}
	if !strings.HasPrefix(m.StartURL, "/") {
		t.Errorf("start_url %q is not same-origin root-relative", m.StartURL)
	}
	if len(m.Icons) == 0 || m.Icons[0].Src != "/apple-touch-icon.png" || m.Icons[0].Sizes != "180x180" || m.Icons[0].Type != "image/png" {
		t.Errorf("unexpected manifest icons: %+v", m.Icons)
	}
	if hw := get(t, h, "HEAD", "/manifest.webmanifest", "127.0.0.1:8080", nil); hw.Code != http.StatusOK || hw.Body.Len() != 0 {
		t.Errorf("HEAD /manifest.webmanifest: status %d len %d", hw.Code, hw.Body.Len())
	}
	if pw := get(t, h, "POST", "/manifest.webmanifest", "127.0.0.1:8080", nil); pw.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /manifest.webmanifest: status %d, want 405", pw.Code)
	}
}

func writeGzipFile(t *testing.T, path string, data []byte) {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	if _, err := gw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestWasmGzOnly(t *testing.T) {
	raw := append([]byte("\x00asm\x01\x00\x00\x00"), bytes.Repeat([]byte("ombrine-wasm-payload"), 64)...)
	dir := t.TempDir()
	gzPath := filepath.Join(dir, "browser.wasm.gz")
	writeGzipFile(t, gzPath, raw)
	plainPath := filepath.Join(dir, "browser.wasm") // does not exist

	for _, tc := range []struct {
		name     string
		wasmFlag string
	}{
		{"plain_path_fallback_to_gz", plainPath},
		{"explicit_gz_path", gzPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &server{wasm: tc.wasmFlag}
			h := s.handler()

			// Client accepting gzip gets the compressed file directly.
			w := get(t, h, "GET", "/browser.wasm", "127.0.0.1:8080", map[string]string{"Accept-Encoding": "br, gzip"})
			if w.Code != http.StatusOK {
				t.Fatalf("gzip GET: status %d", w.Code)
			}
			if got := w.Header().Get("Content-Type"); got != "application/wasm" {
				t.Errorf("gzip Content-Type = %q", got)
			}
			if got := w.Header().Get("Content-Encoding"); got != "gzip" {
				t.Errorf("gzip Content-Encoding = %q", got)
			}
			if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
				t.Errorf("gzip Vary = %q", w.Header().Get("Vary"))
			}
			gr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
			if err != nil {
				t.Fatalf("gzip.NewReader: %v", err)
			}
			got, err := io.ReadAll(gr)
			gr.Close()
			if err != nil || !bytes.Equal(got, raw) {
				t.Fatalf("gzip body mismatch: err=%v len=%d want=%d", err, len(got), len(raw))
			}

			// Client not accepting gzip gets decompressed wasm bytes.
			for _, ae := range []string{"", "identity", "gzip;q=0"} {
				var hdr map[string]string
				if ae != "" {
					hdr = map[string]string{"Accept-Encoding": ae}
				}
				w2 := get(t, h, "GET", "/browser.wasm", "127.0.0.1:8080", hdr)
				if w2.Code != http.StatusOK {
					t.Fatalf("plain GET (Accept-Encoding=%q): status %d", ae, w2.Code)
				}
				if got := w2.Header().Get("Content-Type"); got != "application/wasm" {
					t.Errorf("plain Content-Type = %q", got)
				}
				if got := w2.Header().Get("Content-Encoding"); got != "" {
					t.Errorf("plain Content-Encoding = %q, want empty", got)
				}
				if !bytes.Equal(w2.Body.Bytes(), raw) {
					t.Fatalf("plain body mismatch (Accept-Encoding=%q): got %d bytes, want %d", ae, w2.Body.Len(), len(raw))
				}
			}

			// HEAD without gzip succeeds with empty body.
			hw := get(t, h, "HEAD", "/browser.wasm", "127.0.0.1:8080", nil)
			if hw.Code != http.StatusOK || hw.Body.Len() != 0 {
				t.Errorf("HEAD: status %d len %d", hw.Code, hw.Body.Len())
			}
		})
	}

	// Corrupt gzip returns 500 when decompressing, never panics.
	badGz := filepath.Join(dir, "bad.wasm.gz")
	if err := os.WriteFile(badGz, []byte("not-gzip"), 0o600); err != nil {
		t.Fatal(err)
	}
	wBad := get(t, (&server{wasm: badGz}).handler(), "GET", "/browser.wasm", "127.0.0.1:8080", nil)
	if wBad.Code != http.StatusInternalServerError {
		t.Errorf("corrupt gz status = %d, want 500", wBad.Code)
	}

	// Missing both plain and .gz returns 404.
	wMiss := get(t, (&server{wasm: filepath.Join(dir, "missing.wasm")}).handler(), "GET", "/browser.wasm", "127.0.0.1:8080", nil)
	if wMiss.Code != http.StatusNotFound {
		t.Errorf("missing wasm status = %d, want 404", wMiss.Code)
	}
}

func TestWasmGunzipBounded(t *testing.T) {
	dir := t.TempDir()

	// Small limit (< 32 KiB): rejected cleanly with 500 before committing status 200.
	smallGz := filepath.Join(dir, "small.wasm.gz")
	writeGzipFile(t, smallGz, bytes.Repeat([]byte("A"), 2048))
	sSmall := &server{wasm: smallGz, maxWasmBytes: 512}
	wSmall := get(t, sSmall.handler(), "GET", "/browser.wasm", "127.0.0.1:8080", nil)
	if wSmall.Code != http.StatusInternalServerError {
		t.Errorf("small-limit overflow status = %d, want 500", wSmall.Code)
	}

	// Larger limit (> 32 KiB): streaming copy never writes more than maxWasmBytes.
	bigGz := filepath.Join(dir, "big.wasm.gz")
	writeGzipFile(t, bigGz, bytes.Repeat([]byte("B"), 128<<10))
	const capBytes = 40 << 10
	sBig := &server{wasm: bigGz, maxWasmBytes: capBytes}
	wBig := get(t, sBig.handler(), "GET", "/browser.wasm", "127.0.0.1:8080", nil)
	if int64(wBig.Body.Len()) > capBytes {
		t.Errorf("streaming overflow wrote %d bytes, cap is %d", wBig.Body.Len(), capBytes)
	}
}

func TestCheckWasm(t *testing.T) {
	dir := t.TempDir()
	gz := filepath.Join(dir, "browser.wasm.gz")
	writeGzipFile(t, gz, []byte("\x00asm"))
	plain := filepath.Join(dir, "browser.wasm")

	// Plain path falls back to .gz when plain is missing.
	if got, err := checkWasm(plain); err != nil || got != gz {
		t.Errorf("checkWasm(plain) = %q, %v; want %q, nil", got, err, gz)
	}
	// Explicit .gz path succeeds.
	if got, err := checkWasm(gz); err != nil || got != gz {
		t.Errorf("checkWasm(gz) = %q, %v; want %q, nil", got, err, gz)
	}
	// Missing explicit .gz fails (does not look for .gz.gz).
	if _, err := checkWasm(filepath.Join(dir, "nope.wasm.gz")); err == nil {
		t.Error("checkWasm(missing .gz) unexpectedly succeeded")
	}
	// Directory is rejected.
	if _, err := checkWasm(dir); err == nil {
		t.Error("checkWasm(dir) unexpectedly succeeded")
	}
}
