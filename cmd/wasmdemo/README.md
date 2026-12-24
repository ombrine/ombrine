# Ombrine in a web page (WebAssembly)

`cmd/browser` builds for `GOOS=js GOARCH=wasm` and runs inside another
browser: the whole GUI (tabs, toolbar, pages) is drawn into one
`<canvas>` by `platform/web`, and keyboard, mouse, wheel, resize,
devicePixelRatio, cursor and paste come from the canvas's DOM events.
The profile is in memory (nothing is saved). Developer tools here:

- `cmd/wasmdemo`: tiny static server for `index.html`, Go's
  `wasm_exec.js` and the module; hands the page the relay settings
  (`config.js`) and the server's CA bundle (`roots.pem`).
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

Page query parameters: `url` (first page), `proxy`, `token` (override
config.js), `wasm` (module URL), `args` (extra command-line flags,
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
