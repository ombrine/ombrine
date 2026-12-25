# Ombrine in a web page (WebAssembly)

`cmd/browser` builds for `GOOS=js GOARCH=wasm` and runs inside another
browser: the whole GUI (tabs, toolbar, pages) is drawn into one
`<canvas>` by `platform/web`, and keyboard, mouse, wheel, resize,
devicePixelRatio, cursor and paste come from the canvas's DOM events.
The profile is in memory (nothing is saved). Developer tools here:

- `cmd/wasmdemo`: tiny static server for `index.html`, Go's
  `wasm_exec.js`, the module (`browser.wasm` or `browser.wasm.gz` directly,
  decompressing on the fly for clients that do not accept gzip), and
  `/apple-touch-icon.png` + `/manifest.webmanifest` for Safari "Add to
  Home Screen"; hands the page the relay settings (`config.json`) and
  the server's CA bundle (`roots.pem`).
- `cmd/wsproxy`: WebSocket-to-TCP relay. A page cannot open TCP
  connections, so netload dials through it (`netload.SetDialOverride`,
  `platform/web.Proxy`). HTTP, HTTP/2 and TLS all run inside the module,
  end to end: for https the relay only sees ciphertext.

## Build

```sh
cmd/wasmdemo/build.sh /tmp/wasmdemo-out
```

It runs `GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w"
./cmd/browser` into `OUTDIR/browser.wasm` (plus a `.gz` copy, served to
clients that accept gzip) and builds the native `wasmdemo` and `wsproxy`
binaries. `cmd/wasmdemo/wasm_exec.js` is a copy of
`$(go env GOROOT)/lib/wasm/wasm_exec.js` (BSD licence, The Go Authors) and
must match the toolchain that builds the module; the script checks.

## Run

Built-in pages only (no relay):

```sh
/tmp/wasmdemo-out/wasmdemo -wasm /tmp/wasmdemo-out/browser.wasm
# open http://127.0.0.1:8080/
```

The module serves `http://demo.test/` itself (pages embedded from
`cmd/browser/webdemo`), `about:` pages work, and so does the hosting
page's own http origin (fetched with `fetch()`, same-origin only).

With the relay, for real sites:

```sh
/tmp/wasmdemo-out/wsproxy -token SECRET -origin http://127.0.0.1:8080 &
/tmp/wasmdemo-out/wasmdemo -wasm /tmp/wasmdemo-out/browser.wasm \
    -proxy ws://127.0.0.1:8090/dial -token SECRET
# open http://127.0.0.1:8080/?url=https://en.wikipedia.org/wiki/WebAssembly
```

wsproxy only dials ports 80 and 443, refuses loopback, private,
link-local and reserved addresses (checked on the address actually
dialed) unless `-allow-private`, needs the token (sent as the WebSocket
subprotocol `bgo.<token>`; a random one is printed when `-token` is
empty), optionally checks the page origin (`-origin`), caps connections
and closes idle ones. `-dns host:port` resolves through another DNS
server (checked at start; the log names the server actually used).
When the relay cannot connect it tells the page why (a status message,
then a close frame with code and reason: DNS failure, no such host,
address or port not allowed, refused, timeout), and the error page shows
it, e.g. "dial tcp hckrnews.com:443: relay: DNS lookup of hckrnews.com
failed (DNS server 9.9.9.9:53): server misbehaving".

The relay token is a secret: the page fetches the settings from
`/config.json`, which wasmdemo serves as JSON (with `nosniff` and
`Cross-Origin-Resource-Policy: same-origin`) and refuses to cross-origin
requests (`Sec-Fetch-Site`, `Origin`) and to Host names other than IP
addresses and `localhost`, so that other pages, including DNS-rebinding
ones, cannot read it. To serve the demo under a host name, list it with
`-host name[,name...]`. Still start wsproxy with `-origin`: it is what
limits who can use the relay.

These checks only stop other web pages. They don't stop other machines on
the same network: any device that can reach wasmdemo can fetch
`/config.json` with a plain HTTP request and read the token, and plain HTTP
can be observed on the network. Keep both programs on 127.0.0.1 (the
default) unless you serve them over HTTPS with access control; see
[docs/web-https.md](../../docs/web-https.md) for Tailscale, Caddy with
`client_auth`, and built-in HTTPS.

Built-in HTTPS flags on both `wasmdemo` and `wsproxy`:

- `-cert FILE` and `-key FILE`: serve HTTPS/WSS using the given PEM
  certificate and private key (reloaded automatically when renewed,
  checked at most once every 5 seconds during TLS handshakes).
- `-client-ca FILE`: require and verify client certificates signed by
  the given PEM CA bundle on every request, including `/dial`.
- `-allow-no-client-cert`: explicit opt-out when `-cert` is set without
  `-client-ca`. Without it, both programs refuse to start. Only use it
  when the network itself restricts who can connect (such as a Tailscale
  interface).

`wasmdemo -gen-certs DIR -host NAME[,IP...]` generates a private CA, a
server certificate, and a client certificate in `DIR` (without
overwriting existing files) for built-in HTTPS setups.

Page query parameters: `url` (first page), `proxy`, `token` (override
config.json), `wasm` (module URL), `args` (extra command-line flags,
space-separated), `env` (environment variables, comma-separated
`NAME=value`, e.g. `GOGC=50,GOMEMLIMIT=300MiB`).

## Limits

- Single-threaded: the module runs on the page's main thread, so a long
  layout or script blocks the hosting tab while it runs.
- No system fonts: text uses the embedded Go fonts and web fonts; other
  scripts (CJK, Arabic, ...) show missing-glyph boxes.
- No file system, audio output, camera, notifications or downloads to
  disk; the clipboard is read from paste events only (no permission
  prompt) and written with `navigator.clipboard.writeText`.
- https needs the CA bundle (`browserGo.roots`, PEM); without it every
  certificate fails verification.
- Touch input (Pointer Events: tap to click, one-finger drag to scroll
  with momentum, long press for the context menu, two-finger pinch to
  zoom) is translated to mouse and wheel events inside `platform/web`;
  pages do not see raw DOM Touch Events. To open the on-screen keyboard
  on iOS/iPadOS Safari (which cannot open one for a `<canvas>`), taps
  focus a hidden `<textarea>` synchronously and blur it once focus
  leaves editable content (or shortly after a tap that did not land on
  an editable field).
