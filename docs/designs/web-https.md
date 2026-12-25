# HTTPS for the web version

Status: proposed, for
[issue 4](https://github.com/ombrine/ombrine/issues/4).

`wasmdemo` and `wsproxy` only serve plain HTTP. On a home network, other
devices can read the relay token as it passes. The
[iPhone and iPad guide](../ios.md) is held back until that is fixed. Safari
also hides `navigator.clipboard` from pages served over plain HTTP, so text
copied in Ombrine can't leave it.

We will build two parts. Part 1 comes first because it works with today's
flags. Neither part adds a dependency or a self-made certificate.

## Part 1: the user's own HTTPS server

Tailscale or Caddy holds the certificate and passes requests on. Both
programs stay on 127.0.0.1. One name serves both: `/dial` goes to
`wsproxy`, everything else to `wasmdemo`.

```sh
wsproxy -token SECRET -origin https://NAME
wasmdemo -wasm browser.wasm.gz -host NAME \
    -proxy wss://NAME/dial -token SECRET
```

Behind a small Go HTTPS proxy, this loaded `https://example.com/` in
Chromium and in Safari in the iOS 27.0 Simulator. We have not tried a real
iPhone, Tailscale or Caddy.

Part 1 needs two changes:

- `docs/ios.md` gets a Tailscale setup and a Caddy example. It also covers
  `-roots`: our Mac's system bundle lacked the root certificate for
  `example.com`, so we passed a newer bundle.
- `platform/web` names the problem when the browser refuses a `ws://` relay
  address on an HTTPS page. Today the whole module exits in Chromium. In
  Safari, the tab stays blank and then reports a timeout: Safari sent an
  `error` event but not the `close` event that `wsconn.go` waits for.

## Part 2: HTTPS in both programs

Both programs get `-cert FILE` and `-key FILE`, served with `crypto/tls`.
Without them, nothing changes.

- The user supplies a certificate that Safari already trusts. It needs a
  domain name, because public authorities don't issue certificates for home
  network addresses.
- Certificates expire, often after 90 days. The programs load the files
  again when they change. If the new pair is broken, they log it and keep
  the old one.

A prototype loaded the same page in Chromium and in the simulator's
Safari. It picked up a replaced certificate without a restart.

## What HTTPS does not solve

HTTPS hides the token from listeners. It doesn't decide who may connect:
any device that can open the page can read the token from `/config.json`
and use the relay. `-origin` only stops other web pages. Tailscale limits
access to devices the user has allowed. On an open home network, that is
the job of pairing, which is a separate design.

## Tests

- Go tests run each program's handler over HTTPS: right and wrong host
  names, right and wrong origins, a `wss://` connection, and a certificate
  replaced while running.
- Before the guide is published, we follow it on a real iPhone or iPad.

## Order of work

1. Part 1, with the Tailscale guide. It doesn't wait for pairing, because
   Tailscale already limits who can connect.
2. Part 2, for people who don't want to run a separate HTTPS server. Its
   guide for home networks waits for pairing.
