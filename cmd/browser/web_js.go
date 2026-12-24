//go:build js && wasm

package main

import (
	"crypto/x509"
	"embed"
	"io/fs"
	"net/http"
	"syscall/js"

	"browser/netload"
	"browser/platform/web"
)

// The browser compiled to WebAssembly (GOOS=js GOARCH=wasm) runs in a web
// page (cmd/wasmdemo): its window is the page's canvas (platform/web)
// and its network the in-page sites below, the hosting page's own http
// origin, and the WebSocket relay of browserGo.proxy (cmd/wsproxy) for
// everything else. TLS and HTTP stay in the module.

//go:embed webdemo
var webDemo embed.FS

// demoHost serves the built-in pages (.test is exempt from HTTPS-Only).
const demoHost = "demo.test"

func init() {
	sub, err := fs.Sub(webDemo, "webdemo")
	if err != nil {
		panic(err)
	}
	n := &web.Network{
		Sites:      map[string]http.Handler{demoHost + ":80": http.FileServer(http.FS(sub))},
		SameOrigin: true,
	}
	if p, ok := web.ProxyFromPage(); ok {
		n.Relay = p
	}
	netload.SetDialOverride(n.DialContext)
	setRoots()
}

// maxRootsPEM bounds the certificate bundle the page hands over.
const maxRootsPEM = 4 << 20

// setRoots installs the trust anchors for https: a module has no system
// certificate store, so the hosting page passes a PEM bundle as
// browserGo.roots (cmd/wasmdemo serves the server's system bundle).
// Without it every https connection fails verification.
func setRoots() {
	r := js.Global().Get("browserGo")
	if !r.Truthy() {
		return
	}
	r = r.Get("roots")
	if r.Type() != js.TypeString {
		return
	}
	pem := r.String()
	if len(pem) > maxRootsPEM {
		return
	}
	pool := x509.NewCertPool()
	if pool.AppendCertsFromPEM([]byte(pem)) {
		x509.SetFallbackRoots(pool)
	}
}
