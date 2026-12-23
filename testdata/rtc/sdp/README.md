# Golden SDP corpus (WebRTC)

Offers and answers recorded from real browsers, used by `rtc/sdp` (round-trip and parser tests,
fuzz seeds) and `rtc/pc` (JSEP: our answer to every recorded offer must be accepted by Chromium).
Owner: LEAD-PC. Recorded with `internal/rtctest/signal` (`capture.html` served by `signald
-corpus-dir DIR`, which POSTs each SDP to `/corpus`).

## Source

- Chromium 156.0.8078.73 (Debian 13 build), Linux x86_64, `--headless=new
  --use-fake-device-for-media-stream --use-fake-ui-for-media-stream
  --autoplay-policy=no-user-gesture-required`, page served from `http://127.0.0.1`.
- The `candidates-mdns` pair was recorded without `--use-fake-ui-for-media-stream` and with
  `?gum=0` (canvas/oscillator sources, no getUserMedia): with the fake-UI switch Chromium treats
  the page as holding capture permission and publishes real host addresses instead of mDNS names.
- Firefox: not recorded yet (not installed on the recording host).

Each scenario uses two local peer connections, A (offerer) and B (answerer). Files hold the exact
`createOffer()` / `createAnswer()` output (no candidates; Chromium trickles them), except the
`candidates*` pairs, which are `localDescription` after ICE gathering completed. B attaches a
track and sets `direction = "sendrecv"` on every transceiver before answering, so the answer
direction is the JSEP intersection with the offer's. CRLF line endings are kept as produced.

| Files (`chromium-156-<scenario>-{offer,answer}.sdp`) | Scenario |
|---|---|
| `audio` | one audio track (`addTrack`) |
| `audio-video` | audio + video tracks in one stream, BUNDLE |
| `simulcast` | audio + video `sendonly` with `sendEncodings` rids q/h/f (`a=rid ... send`, `a=simulcast:send q;h;f`); Chromium's answer carries no `a=simulcast:recv` (it does not receive rid simulcast as an answerer) |
| `datachannel` | `createDataChannel` only (`m=application ... UDP/DTLS/SCTP webrtc-datachannel`, `a=sctp-port`, `a=max-message-size`) |
| `ice-restart` | re-offer with `{iceRestart: true}` after an initial audio+video exchange (new ufrag/pwd) |
| `direction-sendrecv`, `-sendonly`, `-recvonly`, `-inactive` | audio + video transceivers with that offer direction; answers are sendrecv / recvonly / sendonly / inactive |
| `multi-video` | audio + two video tracks in two streams (three m-sections) |
| `h264` | audio + video with `setCodecPreferences` putting every H264 entry first |
| `renegotiation-add-video` | re-offer after adding a video track to an established audio-only session (o= version 3) |
| `candidates` | audio + video + data channel, gathered: real host UDP and TCP-active candidates (scrubbed, see below) |
| `candidates-mdns` | same, without capture permission: host candidates as `<uuid>.local` names |

## Scrub rule

Every IP address in `c=`, `a=candidate` and `a=rtcp` lines is replaced by a documentation address
(192.0.2.0/24, then 198.51.100.0/24; 2001:db8::/32), consistently within one file (`signal.ScrubSDP`,
applied by `/corpus` before writing). Unspecified addresses (`0.0.0.0`, `::`) and the `o=` line's
`127.0.0.1` are kept; mDNS names are kept. Ports, ufrag/pwd, fingerprints and SSRCs are ephemeral
values Chromium generated for the recording and are kept as is. `TestCorpusScrubbed` in
`internal/rtctest/signal` fails on any other address in this directory.

## Adding recordings

Run `signald -addr 127.0.0.1:PORT -corpus-dir DIR` and open `capture.html` (all scenarios) or
`capture.html?only=a,b` in the browser to record; copy the files here and extend the table. Service
recordings (Jitsi, Whereby, Meet, ...) go to `testdata/rtc/services/<name>/` (design d.2).
