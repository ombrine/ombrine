# HTTPS for the web version

Status: proposed, for
[issue 4](https://github.com/ombrine/ombrine/issues/4).

`wasmdemo` and `wsproxy` don't serve HTTPS. First, the docs will explain how
to serve them with Tailscale or Caddy. Built-in HTTPS follows.

## Tailscale or Caddy

Both programs stay on 127.0.0.1. One name serves both: `/dial` goes to
`wsproxy`, and everything else goes to `wasmdemo`.

```sh
wsproxy -token SECRET -origin https://NAME
wasmdemo -wasm browser.wasm.gz -host NAME \
    -proxy wss://NAME/dial -token SECRET
```

If the relay address is `ws://` on an HTTPS page, Ombrine exits in Chromium
and times out in Safari, so `platform/web` will show an error that names the
problem.

## Who may connect

Anyone who can open the page can read the relay token and open connections
through your computer. The server must decide who gets that far:

- **Tailscale.** It admits only devices you allow, so client certificates
  add nothing. Don't use Funnel, which makes the page public.
- **Caddy or built-in HTTPS.** Every request needs a client certificate,
  including `/dial`. In Caddy, `client_auth` does this. The guide will show
  how to make the certificate and install it on an iPhone.

Home network setups therefore don't wait for pairing, which can make setup
easier later.

## Built-in HTTPS

Both programs get three flags:

- `-cert FILE` and `-key FILE` name the server certificate, which you
  supply. The programs reload it when it is renewed.
- `-client-ca FILE` names the authority that signs your client certificates.
  With `-cert` but without `-client-ca`, the programs refuse to start.

## Tests

In the iOS 27.0 Simulator, Safari and a Home Screen web app sent the client
certificate for the page and for `/dial`. We have not tested a real iPhone,
Tailscale, Caddy, or `-client-ca`, which isn't written yet.
