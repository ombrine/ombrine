// Command wasmdemo serves Ombrine compiled to WebAssembly: the demo
// page (index.html), Go's wasm_exec.js and the module, so that the
// browser runs inside another browser's <canvas>. Developer tool; see
// README.md for the build.
//
//	wasmdemo [-addr 127.0.0.1:8080] [-wasm browser.wasm] [-proxy ws://host:8090/dial -token T]
//
// -proxy and -token are handed to the page as browserGo.proxy/token
// (config.js): the WebSocket relay (cmd/wsproxy) the module dials
// through. A browser.wasm.gz next to the module is served to clients
// that accept gzip.
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

//go:embed index.html wasm_exec.js
var files embed.FS

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "listen address")
	wasm := flag.String("wasm", "browser.wasm", "the module (GOOS=js GOARCH=wasm build of ./cmd/browser)")
	proxy := flag.String("proxy", "", "relay WebSocket URL for the page (cmd/wsproxy), e.g. ws://127.0.0.1:8090/dial")
	token := flag.String("token", "", "relay token for the page")
	home := flag.String("home", "", "first page (default http://demo.test/, built into the module)")
	roots := flag.String("roots", "", "PEM bundle of trusted CAs handed to the module (default: the system bundle)")
	flag.Parse()
	rootsPEM := loadRoots(*roots)
	if _, err := os.Stat(*wasm); err != nil {
		log.Fatalf("wasmdemo: %v (build it: see cmd/wasmdemo/README.md)", err)
	}
	cfg, _ := json.Marshal(map[string]string{"proxy": *proxy, "token": *token, "home": *home})
	mux := http.NewServeMux()
	mux.HandleFunc("/config.js", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		fmt.Fprintf(w, "globalThis.browserGo = %s;\n", cfg)
	})
	mux.HandleFunc("/browser.wasm", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/wasm")
		w.Header().Set("Cache-Control", "no-cache")
		if strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			if _, err := os.Stat(*wasm + ".gz"); err == nil {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Add("Vary", "Accept-Encoding")
				http.ServeFile(w, r, *wasm+".gz")
				return
			}
		}
		http.ServeFile(w, r, *wasm)
	})
	mux.HandleFunc("/roots.pem", func(w http.ResponseWriter, r *http.Request) {
		if rootsPEM == nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/x-pem-file")
		w.Write(rootsPEM)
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
	srv := &http.Server{Addr: *addr, Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("wasmdemo: serving http://%s/ (module %s)", *addr, *wasm)
	log.Fatal(srv.ListenAndServe())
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
