# rtc — TODO (LEAD-PC)

Shared WebRTC types. Other seats: record needs for rtc/, rtc/sdp, rtc/pc, internal/rtctest/vnet,
internal/rtctest/signal, internal/rtctest/fake and rtc/pc/pctest here.

## M0 (landed 2026-12-23)
- doc.go per package of design b.2; contract b.6 as compilable stubs (`api.go` in each seat's
  package: the owner replaces bodies freely; renames need every caller updated).
- `rtc.Limits` (every cap of the resource budget and security section), `rtc.Budget`
  (process -> page -> peer connection levels, lock-free Charge/Release), pooled `rtc.Buffer`,
  error sentinels, `rtc.Policy`, `rtc.Prefs` (D3/D4/D5; stored in the profile extra section
  "webrtc").
- vnet (virtual clock, impaired links, NAT boxes, firewall, TCP/TLS, DNS), pctest (pipes, Run,
  plaintext pc.Transport), fake codecs and sources, signal server + pages, golden SDP corpus.

## Open
- mstream.SelectSettings (b.6) is not in the skeleton: its `[]platform.DeviceInfo` argument would
  make mstream, and through it rtc/pc and rtc/audiodevice, import platform (b.1). Options for
  WEB-MEDIA/CAPTURE: a leaf `platform/capturetypes` package re-exporting the ptypes capture
  types by alias (no caller changes), or SelectSettings in a subpackage of mstream.
- engine hook types of b.6 (PermissionRequest, PermissionDecision, CaptureState,
  Config.OnPermissionRequest/OnCaptureState, Page.StopCapture) are PERM-UI's (engine files);
  not in the skeleton.

## M1 status (LEAD-PC, 2026-12-23)
Landed in rtc/sdp and rtc/pc:
- rtc/sdp: parser/serializer (byte-exact round trip of the Chromium corpus), typed accessors, limits,
  FuzzSDPParse/FuzzSDPRoundTrip.
- rtc/pc JSEP: createOffer/createAnswer, SLD/SRD (implicit SLD, pranswer, rollback, glare), m-line
  slots with stable mids, transceiver reuse (addTrack and JSEP 5.10), renegotiation, ICE restart,
  negotiation-needed, setCodecPreferences, sendEncodings/rid simulcast in offers, recv simulcast in
  answers, addIceCandidate (bounded; recorded in the remote description). Codecs: only what the
  probe reports (send = encoder registries, receive = decoder registries; no encoder means
  recvonly codecs, or a rejected sendonly section).
- Transport: secure.go (one ICE agent per PC, BUNDLE, DTLS on the selected pair, SRTP from DTLS,
  RFC 7983 demux, trickle both ways, local candidates recorded in localDescription); netreal.go
  (`pc.SystemNet()`: rtc.Net + mdns.MulticastNet); pctest transport via Env.NewTransport.
- Data channels over rtc/sctp + rtc/datachannel (negotiated and in-band, remote-opened Init from
  the channel, NextEvents(256) back-pressure, MTU 1191, MaxRetransmissions -1).
- Media (media.go): audio sender (10 ms chunks -> 20 ms Opus frames inline on the capture
  goroutine), video sender (encode goroutine, newest frame only, PLI/FIR force key), RTP with mid,
  abs-send-time, transport-cc seq, audio-level; NACK history + RTX; receive demux by SSRC, MID
  extension, then unique PT; neteq (pull via the remote Source's GetAudio / Receiver.ReadAudio)
  and vjb + decode worker (only while the track has sinks); RTCP SR/RR/SDES, NACK, PLI, FIR.
- Tests: JSEP suite (answers to every corpus offer), fake-codec media loopback on vnet (clean,
  5 % loss with NACK/RTX, jitter/reorder/duplicates), real ICE+DTLS+SRTP+SCTP on vnet (data channel
  and media), real-socket loopback (goroutine loops), and TestChromiumCall
  (`BROWSER_RTC_CHROMIUM=1`, lab hosts): our PC against Chromium 156's call.html over the signal
  server, both offerer roles (perfect negotiation, we are impolite): VP8 + Opus received and
  decoded, our Opus heard by Chromium at 440 Hz, data channel ping/pong, getStats checked.
  -race -count=5 clean; fuzz targets FuzzSetRemoteDescription, FuzzAddICECandidate.
- getStats: peer-connection, transport (DTLS/SRTP cipher, selected pair), candidate-pair,
  local/remote-candidate, codec, outbound-rtp, remote-inbound-rtp (RTT from RR LSR/DLSR),
  inbound-rtp (with neteq/vjb/decoder counters), remote-outbound-rtp, media-source, data-channel;
  Sender/Receiver selectors. RR round trips also feed vjb.SetRTT.
- TestCreateCloseNoLeak: 1000 connected pairs (data channel, audio, video, real sockets) created and
  closed: goroutines back to baseline, heap +3 MiB. It found PCs pinned by live local tracks through
  mstream's removed-sink slice (reported in media/TODO.md); senders now register an unlinkable shim.

Left for M1 (LEAD-PC):
- getStats gaps: qualityLimitation*, totalEncodeTime, frames per second, audio-playout,
  certificate objects, sctp transport, RTX/FEC counters on outbound.
- cc integration (transport-cc feedback -> rtc/cc estimator -> encoder rates, pacer); senders use
  the encoder's default rate today. REMB is M2.
- PlayoutDelayExtID; lip sync (vjb.Sync, see RX notes below);
  jitterBufferTarget -> neteq.SetMinimumDelay.
- DTLS: ErrVerifyLater/ConfirmPeer path for DTLS arriving before the remote description (today
  early DTLS datagrams are parked, 8 at most, until the fingerprint is known).
- Unbundled descriptions (several transports) get OperationError; max-compat bundle policy.
- Budget enforcement per PC (ResSockets etc. pass through to rtc/ice; media queues are bounded but
  not charged).
- Per-packet allocations in the RTP send/receive paths (pooled rtc.Buffer, SealTo/ProtectRTP dst).
- The M1 gate through our own browser needs the JS binding (API-INTEROP) and engine.SetRTCNet
  (see engine/TODO.md); the Go-side equivalents pass.

## ICE seat (seat 2: rtc/stun, rtc/ice, rtc/turn, rtc/mdns), 2026-12-23
rtc/stun, rtc/turn, rtc/ice and rtc/mdns are implemented; internal/rtctest/turnd (STUN/TURN test
server, own codec, UDP/TCP/TLS, misbehaviour modes, binary turnd/turnd) is written by seat 2
(seat 4: do not start a second one; take it over for the hostile-peer workload if you like).
Chromium interop (rtc/ice chromium_test.go, BROWSERGO_CHROMIUM=<binary>) passes both ICE roles,
with and without mDNS on both sides, and with our side relay-only over turnd UDP, TCP and TLS.

For LEAD (rtc/pc, netreal.go):
- ProxiedOnly (D4: proxy configured, DirectUDPWithProxy off): rtc/ice then opens no UDP socket and
  gathers only TURN over TCP/TLS, but systemNet.DialTCP/DialTLS still connect directly. They must
  tunnel through the configured proxy (HTTP CONNECT / SOCKS, like Chromium's TURN-over-proxy) in
  that mode, else WebRTC goes direct over TCP despite the proxy.
- Process singletons for Env.MDNS: `mdns.Open(SystemNet(), mdns.LimitsFrom(limits))` once per
  process (sockets open lazily, only while names are registered or lookups pending); Close at exit.
  rtc/ice charges rtc.ResMDNSNames on the per-PC Budget and releases names on Close.
- Optional: vnet could implement mdns.MulticastNet (rtc/ice tests use a fake bus for now).
- TURN SendTo now returns nil wire while the permission is pending (the Send indication is queued
  behind CreatePermission; send what Poll returns). rtc/ice already handles it; any other caller
  of turn.Client must too.

For the signal pages owner (internal/rtctest/signal pages): a `turn=`/`relay=1` query parameter
(iceServers with username/credential, iceTransportPolicy "relay") would let the Chromium side be
relay-only too; today only our side is relayed in interop.

## Requests from API-INTEROP (seat 13)
For internal/rtctest/signal pages (cmd/rtcinterop and internal/rtctest/chromium drive them):
- Deterministic offerer: a query parameter (e.g. `offer=1|0`) so one peer of call.html never
  sends offers. Today rtcinterop names the intended offerer so it sorts first (impolite side wins
  the perfect-negotiation collision) and checks `currentLocalDescription.type` afterwards.
- Connect timing in the report itself (ms from Conn creation to `connected`, and to the first
  remote frame): ConnectTime parses the log, which keeps only the last 20 lines.
- Split marker "missing" by cause: about 10 % of counters are never rendered on loopback with
  0 packets lost and 0 frames dropped (encoder skips, 30 fps canvas vs render cadence). Report
  the sender's drawn-frame count (fake source `n`) and the outbound framesEncoded so the receiver
  side can tell encoder drops from network loss.
- Mouth-to-ear latency: report the sender's burst schedule in a shared clock (AudioContext time
  mapped with getOutputTimestamp to performance.timeOrigin + performance.now(), i.e. epoch ms) so
  check.MatchOnsets can pair it with receiver onsets across two browsers on one host.
- A page helper for raw PCM of a remote track, e.g. `window.__rtcPCM(remote, seconds)` returning
  {rate, samples} (MediaStreamTrackProcessor or AudioWorklet), and likewise a frame grab of the
  remote video. rtcinterop currently reaches into call.html internals (`conns.get(id).entry.audio.src`,
  `LOG`, `#r-<id> video`); please keep those names stable or provide the helper.

From the bindings (webapi/rtc_*.go) and the in-process WPT webrtc run (`go test ./webapi -run
TestRTCWPT`, real core over a vnet host; 2026-12-23). Optional capabilities are picked up by type
assertion in webapi/rtc_backend.go, so adding a method is enough:
- Implicit rollback: SRD(offer) in have-local-offer must roll back first (webrtc-pc
  setRemoteDescription step 4). The binding does it today (rollback, then SRD, in one chained
  operation); doing it in the core is fine too. After that rollback the polite peer's own
  transceiver keeps the mid of the rolled-back offer, and its next offer reuses "0", which collides
  ("Duplicate a=mid value '0'", TestRTCPerfectNegotiationRealCore skips on it). Rollback must clear
  mids assigned by the rolled-back offer (also WPT checkRemoteRollback: mid null after remote
  rollback).
- `Transceiver.Stopped() bool` ([[Stopped]], true only once negotiation completed the stop) and
  CurrentDirection must keep the negotiated direction while only stopping (WPT
  RTCRtpTransceiver checkStopAfterCreateOffer etc. expect "sendrecv" until renegotiated).
- `Sender.CanInsertDTMF() bool` and `Sender.InsertDTMF(tone byte, duration, gap time.Duration) error`
  (RFC 4733 telephone-event; true only for a negotiated sendrecv/sendonly audio sender with
  telephone-event): RTCDTMFSender plays the tone buffer on page timers and calls InsertDTMF per tone.
  15 WPT failures wait on canInsertDTMF.
- `Receiver.Parameters() SendParameters` (codecs, headerExtensions, rtcp.reducedSize of the
  negotiated receive side): RTCRtpReceiver.getParameters is empty today (WPT 0/4).
- Sender.Parameters codecs: all negotiated send codecs (Chromium lists every codec of the remote
  description, WPT RTCRtpParameters-codecs "expected 3 but got 1").
- `Encoding.Codec *CodecCapability` (per-encoding codec; WPT RTCRtpParameters-codec). The binding
  validates sendEncodings[].codec against getCapabilities and setParameters codecs against the
  negotiated list already, but cannot pass it on.
- negotiationneeded: restartIce() before the first negotiation and in have-remote-offer must not
  fire it; setStreams with the same set (duplicates, other order) must not fire it (WPT restartIce,
  setStreams).
- Certificates: the offer must carry a=fingerprint for every configured certificate (WPT
  RTCCertificate). rtcpMuxPolicy "require": SRD without a=rtcp-mux must reject InvalidAccessError.
  bundlePolicy balanced/max-compat: gather candidates per transport (WPT bundlePolicy).
- Candidates in descriptions: pendingLocalDescription/currentLocalDescription should include the
  gathered a=candidate lines (WPT description-candidate-replaced); iceGatheringState transitions on
  rollback (explicit-rollback-iceGatheringState 2/6).
- Stats (getStats): the binding exposes only the webrtc-stats members listed in
  webapi/rtc_stats.go (rtcStatsMembers) by type, so internal fields never leak. Mandatory stats are
  41/73: missing are mostly codec, media-source, remote-inbound/outbound-rtp, candidate-pair
  bytes/packets, transport bytesSent/Received. Values may be any Go number, string, bool,
  time.Duration (seconds), time.Time (ms) or map[string]float64.
- Transports: remote certificate DER (RTCDtlsTransport.getRemoteCertificates) and the ICE details
  (role, local/remote parameters, selected candidate pair, gathered candidates) in State; the
  binding's RTCIceTransport/RTCDtlsTransport fill these once State has them.
- Per-page cap: rtc.Limits.MaxPeerConnectionsPerPage is 64; Chromium allows 500 (and GC reclaims
  unclosed ones; we cannot). WPT RTCConfiguration-iceServers opens ~120 without closing them.
- Sender.Parameters: RTCPReducedSize is true before negotiation; Chromium reports false until an
  answer with a=rtcp-rsize was applied (probe sender.*.getParameters).
- Feature probe (`go test ./webapi -run TestRTCProbeVsChromium -v`, page cmd/rtcinterop/probe.html,
  answers testdata/rtc/probes/chromium.json) lists the remaining differences; the core-side ones are
  codec capabilities (audio: red, G722, PCMU/PCMA, CN, telephone-event are offered by Chromium) and
  stats types (certificate stats; transport dtlsRole, localCertificateId, packetsSent/Received,
  selectedCandidatePairChanges).
- rtc/dtls (seat 3): a KeyAlg for RSA modulus 1024 (generateCertificate with
  RSASSA-PKCS1-v1_5 modulusLength 1024 succeeds in Chromium; WPT generateCertificate 10/11). The
  binding maps 2048 to dtls.RSA2048 and ECDSA P-256 to dtls.ECDSAP256 and rejects the rest with
  NotSupportedError.

## From HWCODEC (seat 10, 2026-12-23)
- Video encode/decode for WebRTC: `video.NewEncoder("h264")` (registered by media/codec/video/hw/all) gives a
  hardware-first H.264 encoder with failover; Configure takes the negotiated fmtp (profile-level-id,
  packetization-mode: mode 0 sets MaxNALSize 1200 and needs a backend with slice size control). Output is
  Annex B with SPS/PPS before every IDR, validated (Constrained Baseline when negotiated). Decoders:
  `hw.NewDecoder("h264", hw.DecoderOptions{LowLatency: true})`.
- SDP: `hw.Capabilities()` lists decode/encode profiles per codec for the offer (only add H.264 when an
  encoder or decoder exists). Temporal layers (L1T2/L1T3) are not available from the OS encoders yet
  (MaxTemporalLayers 1 on Windows and macOS).
- VideoCheck.readMarker samples one pixel per block: with AV1 on loopback the receivers report
  misordered counters (up to 24 per 400 frames) and 25-33 % "missing", most likely misreads:
  screenshots of the same remote <video> decode 6/6 with internal/rtctest/check (average of the
  block centre, threshold from the sync row). Averaging the central half of each block should fix it.

## From PERM-UI (engine wiring, 2026-12-23)
- `webHost.RTCEnv` (engine/rtc.go) returns nil until a real network is installed with
  `engine.SetRTCNet(rtc.Net)`: call it from cmd/browser (or the engine owner's start-up) once
  netreal.go lands. Env carries Clock (rtc.SystemClock), Post (document task), a per-page Budget
  level and `rtc.DefaultLimits()`; Audio and MDNS are not set yet (need process singletons from
  rtc/audiodevice and rtc/mdns: tell PERM-UI the constructors).
- `Policy.Block(host, port, kind)` is implemented for kinds "stun", "turn" (servers: bad ports,
  metadata, private servers named by public documents) and anything else as a candidate (loopback
  only for loopback documents); names are not resolved there: rtc/ice must call Block again with the
  resolved address literal.

## From RX (rtc/neteq, rtc/vjb, rtc/audiodevice), 2026-12-23
- Lip sync is not wired: per sync group (one audio + one video receiver with the same msid
  stream) call `vjb.Sync.Update(audioTiming, videoStream.Playout().Timing(), outputLatency)` about
  once per second and apply `neteqStream.SetSyncDelay(a)`, `vjbStream.SetSyncOffset(v)`. The audio
  StreamTiming is `neteq.Playout()` field by field (see rtc/vjb/sync_test.go avSim); outputLatency
  is the render device's latency (audiodevice keeps 20 ms as target). Verified: 200 ms send offset
  -> under 1 ms error after 15 s.
- `vjb.Stream.SetRTT(rtt)` from the RTCP RR/XR round-trip estimate (NACK repeats default to
  100 ms otherwise); `vjb.Config.PlayoutDelayExtID` from the negotiated playout-delay extmap;
  `neteq.Stream.SetMinimumDelay` for RTCRtpReceiver.jitterBufferTarget.
- `Env.Audio` (process singleton for PERM-UI): `audiodevice.New(audiodevice.Config{OpenInput,
  OpenOutput, NewProcessor, Clock})` with adapters over platform.OpenAudioInput /
  platform.OpenAudio (TargetLatency 20 ms) and audioproc.New. One per process; Close at exit.

## From SCTP (seat 4: rtc/sctp, rtc/datachannel), 2026-12-23
LEAD-PC, 2026-12-23: all applied (TakeEvents after Open/Close and in poll; remote Init from the DCEP
getters; NextEvents(256); MTU 1191; MaxRetransmissions -1; late Send errors mapped to
InvalidStateError/TypeError/OperationError). DTLS close_notify or failure now tears down SCTP and
closes every channel (evilpeer TestDTLSCloseNotify passes without its skip; rtc/pc
TestSecurePeerCloseClosesChannels). getStats has inbound-rtp and transport. Open: graceful
`assoc.Shutdown()` on pc.close() (today ABORT, as Chromium).
rtc/sctp and rtc/datachannel are implemented (Chromium 156 interop passes in both DTLS roles, with
and without I-DATA: `go test -tags interop -run Chromium ./rtc/datachannel` on a lab host). For
rtc/pc/controller.go:
- Call `tc.dcm.TakeEvents()` after `dcm.Open` and `Channel.Close` (and in poll): a negotiated
  channel opened on a connected association reports EventOpen there, and a channel closed before
  the association connected reports EventClosed there (Handle only returns them with the next
  association event).
- Remote-opened channels (dataEvent EventOpen with d == nil): build the Init from the channel,
  not `{Label, Ordered: true}`: `ev.Channel.Protocol()`, `.Ordered()`, `.MaxRetransmits()`,
  `.MaxPacketLifeTime()`, `.Negotiated()` (RTCDataChannel attributes of ondatachannel channels).
- Back-pressure (design b' "at most 256 message events per task"): use
  `assoc.NextEvents(256)` instead of `Events()`; undrained messages stay queued and count against
  the receive window, so a flooding peer is throttled by SCTP instead of growing memory.
- MTU: Chromium uses 1191 for SCTP packets (1280 IPv6 minimum - 40 IPv6 - 8 UDP - 13 DTLS
  header - 24 GCM - 4 TURN ChannelData) so packets fit through TURN on IPv6; controller.go passes
  1200. Suggest `MTU: 1191`.
- `sctp.Config.MaxRetransmissions: -1` matches Chromium (dead peers are detected by ICE consent,
  not by SCTP aborting after 10 timeouts on a lossy link); the default 10 aborts after about two
  minutes of total loss. `HeartbeatInterval` can then stay at 30 s (RTT for stats).
- Errors from `Channel.Send` map to: `datachannel.ErrNotOpen` -> InvalidStateError,
  `rtc.ErrTooLarge` -> TypeError (over the peer's max-message-size), `rtc.ErrBudget` ->
  OperationError (bufferedAmount over 16 MiB). `assoc.SetMaxMessageSize` updates the peer's limit
  on renegotiation; `assoc.Streams()` gives RTCSctpTransport.maxChannels (min of both).
- Graceful close: `assoc.Shutdown()` exists (SHUTDOWN handshake); `Close()` sends ABORT.
- Placeholders: a duplicate turnd sub-agent of seat 4 left nine files containing only
  `package turnd` and a comment in internal/rtctest/turnd (auth.go, impair.go, netreal.go,
  stun.go, stun_test.go, testca.go, transport.go, turn.go, vnet.go). Seat 2 owns turnd: delete
  them (needs rm approval) or reuse the names.

## From DTLS-SRTP (seat 3), 2026-12-23: rtc/dtls and rtc/srtp landed
Integration notes for the transport controller (no b.6 signature changed; additions only):
- dtls.Conn: after every HandlePacket call Poll and send its datagrams; re-arm the timer from Poll's
  `next`. HandlePacket decrypts in place and the returned app data aliases the datagram (keep the
  pooled buffer until SCTP consumed it). Feed it only datagrams from the ICE-selected address.
- VerifyPeer: `dtls.VerifyFingerprint(der, hashName, fp)` against a=fingerprint (sha-256/384/512,
  constant time). Before the remote description is applied return dtls.ErrVerifyLater; when it
  arrives call `ConfirmPeer(dtls.VerifyFingerprint(conn.PeerCertificate(), ...))`, then
  `DrainEarlyData()` for SCTP bytes parked meanwhile.
- SRTP: `lk, ls, rk, rs, err := conn.SRTPKeyingMaterial()` then `srtp.NewSession(conn.SRTPProfile(),
  lk, ls, rk, rs, srtp.LimitsFrom(limits))`. Offer order used in interop:
  {AEAD_AES_128_GCM, AEAD_AES_256_GCM, AES128_CM_HMAC_SHA1_80}; Chromium as DTLS server picked
  AES128_CM_HMAC_SHA1_80 from that list, as client it accepts our server preference (GCM-128).
- SCTP: `conn.MaxAppData()` is the largest SCTP packet per record for the MTU; `SealTo(dst, pkt)` is
  the zero-allocation variant of Seal. Chromium drops an SCTP INIT that arrives right behind our
  server Finished (its SCTP transport starts a moment later): SCTP's normal T1-init retransmission
  covers it, so the first INIT must not be the only one.
- Errors: srtp.ErrReplay is normal for retransmissions on the media SSRC (no RTX); count, don't log.
- RTCP mux demux of SRTP vs SRTCP is the caller's (second byte 192..223 = RTCP, RFC 5761).

## WEB-MEDIA (seat 12), 2026-12-23: media/mstream landed
- Layering decision (with CAPTURE): `mstream.SelectSettings(devs []mstream.Device, kind, c)` works
  on mstream's own plain `Device`/`Format` types, so mstream (and rtc/pc, rtc/audiodevice) never
  import platform. The platform side is the subpackage `media/mstream/capturesrc`: it converts
  `platform.DeviceInfo` (`capturesrc.Devices`), opens devices and wraps them as sources
  (`OpenCamera`, `OpenMicrophone`, `NewVideoSource`, `Open` for a whole getUserMedia request,
  `Sources` for the engine's `CaptureSources`). No `platform/capturetypes` package.
- b.6 deviation (for LEAD): the platform-typed form is `capturesrc.SelectSettings(devs
  []platform.DeviceInfo, kind mstream.Kind, c)` (extra `kind` argument, lives in capturesrc);
  `mstream.SelectSettings` takes `[]mstream.Device` and returns `(Selection, *OverconstrainedError)`.
- Other additions: `Stream.AddTrack/RemoveTrack` return bool (existing callers that ignore it
  still compile); `mstream.InitialTrackSource` (a source opened for a selection gives
  `NewTrack` its settings/scaling/constraints); `Settings.Generated` (Web Audio destination,
  canvas capture: not a device); `mstream.LiveTracks(src)`; `Track.StoppedLocally`.
- Constraint selection matches Chromium 156 with fake devices on 235/235 recorded cases
  (media/mstream/testdata/chromium_fake_constraints.json).
- Request (RX / LEAD): remote audio tracks play through `<audio>/<video>` via the element's
  live path (`pipeline.Live`, mixing at 48 kHz stereo to MediaHost.OpenAudio). If rtc/audiodevice
  should own playout instead (one output for all remote audio, AEC reference), give remote audio
  sources an optional `PlayoutSource` interface (e.g. `Playout() (attach func(volume float32)
  (detach func()))`) and webapi will call it instead of mixing itself.
- Found by internal/rtctest/evilpeer (TestDTLSCloseNotify, skipped until fixed): after the peer's
  DTLS close_notify the connection goes "closed" but data channels stay "open"; the SCTP
  association should be closed (`assoc.Close()`/drop it) and every channel fire close, as when
  RTCSctpTransport's DTLS transport closes in Chromium.
- getStats has only "peer-connection": inbound-rtp/outbound-rtp/transport/data-channel stats would
  let the hostile-peer suite assert how far floods get (packets decoded vs dropped).
- Request (internal/wpt owner, via LEAD): mediacapture-streams expectations cannot be generated
  until cmd/wpt runs those suites with the WebRTC pref on, `platform.UseFakeCapture` and
  `engine.AutoAcceptPermissions` (like Chromium's --use-fake-device/--use-fake-ui flags) and the
  webapi hooks above have landed; WEB-MEDIA then regenerates testdata/wpt/expectations/
  mediacapture-streams.json.
