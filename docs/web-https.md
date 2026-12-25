<!-- DRAFT: linked from docs/ios.md; not yet linked from docs/README.md. -->

# HTTPS for the web version

Anyone who can open the Ombrine web page can read the relay token from
`/config.json` and open network connections through your computer.
Plain HTTP on a shared network lets other devices read that token and
use your relay.

Serving the web version over HTTPS protects the traffic, and access
control decides who may connect in the first place. Pick one of three
setups:

1. **Tailscale** — your tailnet already controls which devices can
   reach the server, so no client certificate is needed.
2. **Caddy with `client_auth`** — Caddy handles HTTPS certificates and
   requires a client certificate on every request, including `/dial`.
3. **Built-in HTTPS** — `wasmdemo` and `wsproxy` serve HTTPS directly
   with your certificates and require a client certificate by default.

Design background: [docs/designs/web-https.md](designs/web-https.md).

In every setup, keep `wsproxy`'s defaults: require a long random
`-token`, set `-origin` to the exact `https://` page origin, and leave
private, loopback, and CGNAT target blocking enabled. Never expose the
page or relay to the public internet.

## Option 1: Tailscale

Tailscale only allows devices on your tailnet to connect, so client
certificates are not needed.

**Never use `tailscale funnel`.** Funnel makes the page public on the
internet, which lets anyone read your relay token and browse through
your computer.

### With `tailscale serve` (recommended)

Both `wasmdemo` and `wsproxy` stay bound to `127.0.0.1`. Replace `NAME`
with your machine's MagicDNS name (for example, `mybox.tail1234.ts.net`)
and `SECRET` with a long random token:

```sh
./wsproxy -token SECRET -origin https://NAME &
./wasmdemo -wasm browser.wasm.gz -host NAME \
    -proxy wss://NAME/dial -token SECRET
```

Then publish both paths on your tailnet over HTTPS:

```sh
tailscale serve --bg --set-path /dial http://127.0.0.1:8090/dial
tailscale serve --bg http://127.0.0.1:8080
```

Check the active routes with `tailscale serve status`, and open
`https://NAME/` on your iPhone or another device on your tailnet. Use
`tailscale serve reset` to stop publishing them.

### With `tailscale cert` and built-in HTTPS

If you prefer not to use `tailscale serve`, you can fetch a certificate
for your MagicDNS name and serve HTTPS directly on your Tailscale IP
(replace `TAILSCALE_IP` with your machine's `100.x.y.z` address from
`tailscale ip -4`):

```sh
tailscale cert NAME
./wsproxy -addr TAILSCALE_IP:8444 -token SECRET \
    -origin https://NAME:8443 \
    -cert NAME.crt -key NAME.key -allow-no-client-cert &
./wasmdemo -addr TAILSCALE_IP:8443 -wasm browser.wasm.gz -host NAME \
    -proxy wss://NAME:8444/dial -token SECRET \
    -cert NAME.crt -key NAME.key -allow-no-client-cert
```

Open `https://NAME:8443/` on a device in your tailnet.

**Warning about `-allow-no-client-cert`:** this flag disables the
required client certificate check. Only use it when the network itself
restricts who can reach `-addr` (such as binding to your Tailscale IP,
never `0.0.0.0` or a shared Wi-Fi address).

When you renew the certificate later by re-running `tailscale cert NAME`,
both programs pick up the new certificate automatically without a
restart.

## Option 2: Caddy with `client_auth`

Both `wasmdemo` and `wsproxy` stay on `127.0.0.1`. Caddy terminates TLS
for one hostname (`NAME`), routes `/dial` to `wsproxy` and everything
else to `wasmdemo`, and requires a client certificate on every request.

First, create a client CA and client certificate (see
[Client certificates and iPhone setup](#client-certificates-and-iphone-setup)
below). Then start both programs:

```sh
./wsproxy -token SECRET -origin https://NAME &
./wasmdemo -wasm browser.wasm.gz -host NAME \
    -proxy wss://NAME/dial -token SECRET
```

Configure Caddy (Caddy 2.8+):

```caddyfile
NAME {
	tls {
		client_auth {
			mode require_and_verify
			trust_pool file {
				pem_file /path/to/ca.crt
			}
		}
	}
	handle /dial {
		reverse_proxy 127.0.0.1:8090
	}
	handle {
		reverse_proxy 127.0.0.1:8080
	}
}
```

Open `https://NAME/` on a device with the client certificate installed.

## Option 3: Built-in HTTPS

Both `wasmdemo` and `wsproxy` support built-in HTTPS directly:

- `-cert FILE` and `-key FILE` — server certificate and private key in
  PEM format. Both programs check the files for updates (at most once
  every 5 seconds during new TLS handshakes) and reload them when
  renewed. If a reload fails mid-renewal, they keep serving the previous
  valid certificate and retry on the next check.
- `-client-ca FILE` — CA certificate(s) in PEM format used to verify
  client certificates (`RequireAndVerifyClientCert`) on every request,
  including `/dial`.
- `-allow-no-client-cert` — opt out of `-client-ca`. Without
  `-client-ca` (or this explicit opt-out), both programs refuse to start
  when `-cert` is set. Only use `-allow-no-client-cert` when the network
  itself limits who can connect (for example, binding `-addr` to a
  Tailscale interface).

Built-in HTTPS requires TLS 1.2 or higher (preferring TLS 1.3), allows
only ECDHE-AEAD cipher suites, enforces handshake and header timeouts,
and bounds concurrent connections and TLS handshakes.

Example on a home network (replace `192.168.1.20` with your computer's
address and `SECRET` with a long random token):

```sh
./wsproxy -addr 192.168.1.20:8444 -token SECRET \
    -origin https://192.168.1.20:8443 \
    -cert certs/server.crt -key certs/server.key \
    -client-ca certs/ca.crt &
./wasmdemo -addr 192.168.1.20:8443 -wasm browser.wasm.gz \
    -proxy wss://192.168.1.20:8444/dial -token SECRET \
    -cert certs/server.crt -key certs/server.key \
    -client-ca certs/ca.crt
```

If you serve under a hostname instead of an IP address, also pass
`-host NAME` to `wasmdemo` and use `NAME` in `-origin` and `-proxy`.

Always use `wss://` for `-proxy` on an `https://` page. If `-proxy`
uses `ws://` on an `https://` page, Ombrine refuses the connection with
a mixed-content error instead of crashing or timing out.

## Client certificates and iPhone setup

### 1. Create the CA and certificates

**Quick option (using `wasmdemo`):** generate a private CA, a server
certificate with Subject Alternative Names (365-day validity, compatible
with iOS), and a client certificate in one command:

```sh
./wasmdemo -gen-certs ./certs -host 192.168.1.20
```

Pass a comma-separated list to `-host` if you need both a hostname and
an IP address (for example, `-host mybox.local,192.168.1.20`). The
command refuses to overwrite existing files and writes `ca.crt`,
`ca.key`, `server.crt`, `server.key`, `client.crt`, and `client.key`
(private keys with mode `0600`).

**With `openssl` (for Caddy or manual setups):** if Caddy already
manages your server certificate and you only need a private client CA
and client certificate:

```sh
mkdir -p certs && chmod 700 certs
openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
    -nodes -days 3650 -subj "/CN=Ombrine Client CA" \
    -addext "basicConstraints=critical,CA:TRUE,pathlen:0" \
    -addext "keyUsage=critical,keyCertSign,cRLSign" \
    -keyout certs/ca.key -out certs/ca.crt
openssl req -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 \
    -nodes -subj "/CN=Ombrine iPhone" \
    -keyout certs/client.key -out certs/client.csr
openssl x509 -req -in certs/client.csr \
    -CA certs/ca.crt -CAkey certs/ca.key -CAcreateserial \
    -days 365 \
    -extfile <(printf "basicConstraints=CA:FALSE\nkeyUsage=digitalSignature\nextendedKeyUsage=clientAuth\n") \
    -out certs/client.crt
chmod 600 certs/ca.key certs/client.key
```

Keep `ca.key` and `client.key` private on your computer.

### 2. Bundle the client certificate for iPhone (`.p12`)

iOS imports client identities as a password-protected PKCS#12 (`.p12`)
file:

```sh
openssl pkcs12 -export \
    -inkey certs/client.key -in certs/client.crt \
    -certfile certs/ca.crt -out certs/client.p12
```

Set a non-empty export password when prompted (iOS rejects an empty
password). On OpenSSL 3, if an older version of iOS rejects the
password during import, add `-legacy`.

### 3. Install on an iPhone or iPad

1. Copy `certs/client.p12` to the iPhone or iPad (for example, via
   AirDrop or Files). If you use built-in HTTPS with a private CA, also
   copy `certs/ca.crt` (skip `ca.crt` if Caddy or Tailscale uses a
   publicly trusted server certificate).
2. Tap `client.p12` to download the configuration profile, then open
   **Settings > General > VPN & Device Management**, tap the profile,
   and install it using your device passcode and the `.p12` password.
3. If you copied `ca.crt`, install its profile the same way, then open
   **Settings > General > About > Certificate Trust Settings** and turn
   on full trust for the Ombrine root CA.
4. Open your `https://` URL in Safari. When Safari asks for a client
   certificate, pick the one you installed. To keep a full-screen icon,
   tap Share, then **Add to Home Screen**.

Delete `certs/client.p12` from the Files app or transfer folder once it
is installed.
