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
  negotiation-needed, setCodecPreferences, sendEncodings/rid simulcast in offers (answers decline
  it, as Chromium's), addIceCandidate (bounded; recorded in the remote description). Codecs: only what the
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
- DONE (2026-12-25, partial): certificate objects (`localCertificateId`/`remoteCertificateId`), `transport` `packetsSent`/`packetsReceived`/`selectedCandidatePairChanges`, `candidate-pair` `packetsSent`/`packetsReceived`, `outbound-rtp` `totalEncodeTime` and `qualityLimitationReason`, `inbound-rtp` `totalDecodeTime` (Tests: `TestStatsCertificatesAndEncodeDecodeTime`). Open getStats gaps: `qualityLimitationDurations`/`ResolutionChanges`, `framesPerSecond`, `audio-playout`, `sctp` transport, FEC counters on outbound.
- DONE (cc.go): transport-cc both ways. Send: every packet with a transport-wide seq goes to
  cc.Controller; TransportCC/REMB/RR feed it; every 25 ms the target is split by cc.Allocator
  (audio 16-32 kb/s via Opus SetBitrate + SetExpectedLoss; video min 30 kb/s, max by size or
  encodings maxBitrate, via encoder SetRates; below the minimum the stream pauses and resumes
  with a key frame). Receive: cc.FeedbackGenerator on the negotiated extension (Chromium's
  availableOutgoingBitrate towards us reaches ~3.9 Mb/s in 30 s). NACK for a packet no longer in
  the history -> RequestRecovery (VP8 golden frame; key frame for other encoders).
  getStats candidate-pair availableOutgoingBitrate. Test: TestMediaCongestionControl (400 kb/s
  bottleneck: target 329k, no queue drops; open link: 300k -> 1.05M in 30 s).
  Open: no pacer and no probes yet (ramp-up by AIMD only; app-limited senders stay near the
  start rate); RTX packets reuse the original transport seq. -> both DONE, see pace.go below.
- DONE (pace.go): pacer with probe clusters. With transport-cc, packets leave via cc.Pacer at
  Target.PacingBps (audio at once, then retransmissions, then video). The start probes and later
  probes come from Controller.Poll and go to Pacer.AddProbe. When the queue is empty, probe padding
  is sent on the RTX SSRC: the newest packet again (payload padding), else padding-only packets of
  up to 255 bytes (also before the first media packet). Every packet that leaves (media, RTX,
  padding) gets its own transport-wide sequence number and abs-send-time when sent, and goes to
  OnPacketSent with its probe id. Streams without transport-cc send at once, unpaced.
  Tests: TestPacerProbesAndTransportSeq (no reused transport seqs, with and without loss; padding
  on an application-limited stream; target ~1 Mb/s after 2 s) and TestMediaCongestionControl/open
  (1.25 Mb/s, the allocation cap, after 2 s; it was ~350k with AIMD only).
  Open: RetransmitLimiter/PacketHistory from rtc/cc are not used (our own history ring); no
  padding to keep the estimate up for paused simulcast layers (padding rate 0).
- DONE: SSRC simulcast (legacy SIM), both directions.
  - Send: a=ssrc-group:SIM (2..MaxSimulcastLayers SSRCs, low to high) in the applied local
    description, from munging as lib-jitsi-meet does, gives one stream per SSRC. RTX goes on each
    layer's FID partner. Frames are scaled by encodings 4/2/1, and the encodings grow to one per
    layer, as Chromium does (setParameters per layer; getStats encodingIndex). Later offers and
    answers keep emitting the SIM and FID groups. Removing SIM returns to one encoding. rid
    simulcast takes precedence.
  - Receive: a remote SIM group binds every layer's SSRC and RTX SSRC to the one receiver. We
    decode the highest layer seen in the last 500 ms, switching at most once a second (at once when
    the current layer stops). A switch restarts the jitter buffer, which asks the new layer for a
    key frame; packet counters continue across switches (rxStats.rebase). RTX packets with an
    unknown SSRC are dropped while SIM is in use.
  - Test: TestSSRCSimulcast (munged offer -> three SSRCs at 80/160/320; the next offer keeps the
    groups; the receiver decodes 320, and after the link narrows to 200 kb/s it moves to 160 and
    keeps going).
  - Not tested against a real JVB/Jicofo (no server yet). A Jitsi-like SFU in internal/rtctest
    would need Jingle/colibri signaling, which is not cheap; the vnet loopback with a munged
    description covers the same rtc/pc paths.
- DONE (media.go): simulcast send. When we offered rids and the answer's a=simulcast recv accepts
  them (not "~"), each accepted rid becomes its own send stream: own SSRC/RTX SSRC (stable per
  sender and rid), rid header extension (repaired-rid on RTX), frames box-scaled by
  scaleResolutionDownBy (default 4/2/1). cc.Allocator gets one stream with the layers bottom-up and
  pauses the top layers first; setParameters active/maxBitrate/scaleResolutionDownBy apply live
  (active also without transport-cc). Without simulcast in the answer only encodings[0] is sent,
  unscaled (Chromium's answers never accept it, so a P2P call with Chromium sends one stream).
  getStats: one outbound-rtp per layer with rid, frameWidth/Height, targetBitrate.
  Test: TestSimulcastSend (open link: 80/160/320 wide, all flowing; 250 kb/s: top paused; active
  false stops a layer), TestSimulcastNotAccepted. Our answers no longer accept simulcast (as
  Chromium 156's; testdata/rtc/sdp README): they used to answer the rids as recv, which brought
  every layer onto one receiver and reset it on each SSRC switch. Open: SSRC-group SIM munging (older Jitsi) is not done; one encoder per layer (no shared
  analysis); temporal layers / scalabilityMode L1T2/L1T3 not wired to the encoders.
- DONE (2026-12-25): PlayoutDelayExtID wired from negotiated extmap to `vjb.Config`; lip sync (`vjb.Sync`) wired in `sendReports()` per remote msid stream; `Receiver.SetJitterBufferTarget` forwarded to `neteq.SetMinimumDelay` (on creation and live). Tests: `TestPlayoutDelayAndJitterBufferTargetWiring`, `TestLipSyncWiring`.
- DTLS: ErrVerifyLater/ConfirmPeer path for DTLS arriving before the remote description (today
  early DTLS datagrams are parked, 8 at most, until the fingerprint is known).
- Unbundled descriptions (several transports) get OperationError; max-compat bundle policy.
- Budget enforcement per PC (ResSockets etc. pass through to rtc/ice; media queues are bounded but
  not charged).
- Per-packet allocations in the RTP send/receive paths (pooled rtc.Buffer, SealTo/ProtectRTP dst).
- The M1 gate through our own browser needs the JS binding (API-INTEROP) and engine.SetRTCNet
  (see engine/TODO.md); the Go-side equivalents pass.

## M2 boot surveys (LEAD-PC, 2026-12-23)
These runs used our binary (-webrtc, fake devices, headless, and -mcp to click). No accounts; a few
joins, each left at once. Page-facing gaps are in webapi/TODO.md ("M2 boot surveys").
- Jitsi:
  - meet.jit.si: the prejoin page works. Its rooms are members-only (lobby) until a host logs in,
    so a join without an account stops at "conference.connectionError.membersOnly".
  - Public instance without auth: two of our browsers joined one room. Jicofo's session-initiate
    (JSON sources translated to Jingle) went through SRD, createAnswer and SLD, then
    session-accept. ICE connected over TURN/TCP: the lab has no outbound UDP, so no srflx
    candidates. The SCTP bridge channel opened, with ReceiverVideoConstraints and endpoint
    messages flowing. That instance then answered 403 "access restricted" (its abuse filter),
    so we stopped using it.
  - Not verified yet: sending media through the JVB. The URL override that skips prejoin also
    forces "start without media", and the prejoin click via -mcp ran only on that instance after
    the 403. Next: a host-provided or self-run Jitsi.
  - Quirks to expect:
    - Jitsi is the answerer in the JVB session.
    - Simulcast to the JVB is SSRC-based: a=ssrc-group:SIM with three SSRCs in the answer, from
      lib-jitsi-meet's SDP munging. Now supported (see "SSRC simulcast" above); check the exact
      SDP once we can capture it.
    - It adds and removes sources by re-applying the remote offer (source-add/source-remove).
    - Jitsi asks for p2p codec order vp9, av1, vp8 through setCodecPreferences. We offer only what
      the probe reports, so it falls back to VP8.
- Whereby: a room needs a host account; without one the page is "room not found". The bundle also
  throws at boot on the missing AudioWorkletNode (webapi/TODO.md), so nothing deeper can run until
  AudioWorklet exists.
- BigBlueButton: no public demo is reachable. demo.bigbluebutton.org (where test.bigbluebutton.org
  redirects) is NXDOMAIN, and the other bigbluebutton.org hosts refuse connections. The M2 gate
  needs a server: a provider trial or a self-run BBB, a coordinator/user decision.
  - Expected from BBB's public docs (not checked in our browser):
    - webcams, screen share and listen-only go through bbb-webrtc-sfu (mediasoup); the server
      offers the subscribe sessions;
    - full audio is SIP.js to FreeSWITCH over WSS (or the SFU audio bridge on 2.6+), Opus;
    - it uses getStats for its connection meter, setSinkId for the speaker choice, and Wasm
      (TFLite) only for virtual backgrounds;
    - its browser check is a user-agent allow list (bowser).
  - First things to check once a server exists: the SIP.js offer/answer to FreeSWITCH (no BUNDLE,
    or a=group:BUNDLE with one m-line; rtcp-mux), and mediasoup's sendonly/recvonly sections with
    ssrc lines and no msid.

## Dogfood round 4 and rtc review fixes (LEAD-PC, 2026-12-23)
- DONE: RTCDataChannel.send vs getStats deadlock (lock order p.mu before d.mu; Send reads the max
  message size first). TestDataChannelSendWhileGetStats (real sockets, -race).
- DONE: createAnswer honours the answerer's setCodecPreferences (TestAnswererCodecPreferences).
- DONE (rtc/ice, no ICE seat active): Stats reads the inbox drop counter under its lock (race);
  an answerer whose remote candidates arrived in the offer, before gathering, pairs them with its
  new host bases (TestRemoteCandidatesBeforeGather). This blocked every JVB session: the JVB
  puts its candidates in the offer.
- DONE: SSRCs signalled in the remote description (a=ssrc, SIM groups; the JVB sends msid lines
  without cname) bind to their m-section and override a binding learned from the payload type
  (TestSignalledSSRCOverridesLearned).
- DONE: track events fire after signalingstatechange (webrtc-pc 4.4.1.6; lib-jitsi-meet looks the
  m-line up in remoteDescription from ontrack). TestTrackEventsAfterSignalingChange.
- DONE (review): video OnFrame/stop wake race; replaceTrack restarts the send stream (it was a
  no-op) and keeps the SSRC's sequence numbers and timestamps; loop.close runs the final close
  after the queued work even when the queue is full; the remote-mute SetMuted runs as an event
  (a callback calling back into the PC deadlocked); the feedback generator skips loss runs longer
  than one feedback (it crawled one status per packet); one transport-cc status budget per
  compound RTCP packet; bufferedAmount counts bytes still queued for the loop (no early
  bufferedamountlow; a refused queue fails send() with OperationError); an answer pausing every
  rid sends nothing (no padding either) and a single accepted rid keeps its scale and stats;
  receiver reports only about our own SSRCs reach the controller; trendline dt clamped at 0;
  DataChannel.id and p.tc races. rtc/audiodevice: the last Stop closes a stalled input from the
  stopping goroutine; OnEnded after a device loss fires at once.
- DONE (engine/rtcaudio.go, VPIO): a switch carries the audio written but not yet played over to
  the new output (300 ms kept, darwin only), else counts it as played, so the media clock no
  longer drifts per switch; streams track the capture they render through (two captures: stay,
  then move to the other one); only a closed or lost output triggers a switch (not
  ErrAudioFormat); captures unregister before closing.
- DONE (2026-12-24, engine/rtcaudio.go + platform/darwin): while a VPIO capture is open, all of
  the process's playback goes through its voice outputs, which platform/darwin mixes in the render
  callback (up to 64): opening the capture moves every page stream there at once (paused and idle
  ones too, closing their normal outputs), new streams open there, and a Write blocked on a moved
  output continues on the new one; before the capture closes, playing streams move back to normal
  outputs with their unplayed audio, paused ones when they resume (no output opened for a stream
  that plays nothing; no probe opens anywhere in the page audio path). Reason: on the macOS VM any
  other AudioQueue output in the process stopped VPIO's cancellation. VM results and the pending
  real-hardware rerun: platform/darwin/TODO.md "VoiceProcessingIO". Tests:
  TestCallStreamsMoveAtOnce, TestCallStreamBlockedWriteFollows, TestVPIOMixVoices.
- Not reproduced: Chromium's estimate toward us at 84 kb/s (now 3-4 Mb/s on loopback and across
  hosts with the feedback generator); Jitsi load event at 20 s (about 1.1 s on meet.jit.si and a
  self-run Jitsi).
- DONE: M2 gate, Jitsi via JVB (self-run, our binary <-> Chromium 156): Chromium receives our
  640x360 layer at a steady 30 fps (JVB estimate toward it ~19 Mb/s, no loss); we decode its
  1280x720 VP8 at ~20 fps (CPU-bound pure-Go decode on the lab host). Fixes: the simulcast ladder
  (libwebrtc's table, ~150/500/1700 kb/s at 180p/360p/720p, each layer's minimum at least the
  target below: TestSimulcastLadder); layers share one RTP timestamp clock
  (TestSimulcastLayersShareTimestamps); simulcast VP8 carries TL0PICIDX/TID 0
  (vp8LayerPayloader, TestVP8LayerPayloader), without which the JVB used its generic projection,
  so Chromium saw picture-ID jumps at each layer switch and stalled. Open: our estimate toward the
  JVB stayed ~600 kb/s because the fake camera pattern underfills the 360p layer (~120 kb/s of
  430), so the 720p layer never started. Fixed by periodic ALR probing (rtc/cc periodicALR, as
  libwebrtc): while the allocation is Limited (an active layer left off) and the sender is
  application-limited, Poll probes at twice the estimate every 5 s (TestPeriodicALRProbe). On
  the JVB our estimate went 480 kb/s -> 2.7 Mb/s and Chromium receives our 1280x720 at ~25 fps.
  Receive side: Chromium's own 720p layer arrives at 20 fps (JVB stats), which is the rate we
  render; the VP8 decoder (up to 8 threads) is not the limit there.
- Chromium data channel interop (`go test -tags interop -run Chromium ./rtc/datachannel`):
  passes on an idle lab host (all three DTLS/I-DATA variants, ~1 Gb/s each way); fails on a
  host at load ~27 with leftover Chromium processes, also with HEAD code (rtc/sctp, dtls and
  datachannel unchanged): Chromium stops answering the association mid-test (our side: 10 T3
  expiries without a SACK, RTO 60 s; another run: Chromium stops mid-message with no loss and
  our window above 300 KB). Test bug for the datachannel owner: the bulk loop calls t.Fatalf
  inside g.do, that is on the goPeer loop goroutine, which exits it and turns the real error
  into "goPeer loop stuck" (report with t.Errorf and stop the loop instead).
- cmd/rtcinterop call: the rows with our browser run with `-browser BIN` (one process per page,
  MCP on stdio; cmd/rtcinterop/ours.go). VP8 with a data channel: ours->Chromium and
  Chromium->ours both pass (tone, frames, screenshot markers, data channel RTT).
- DONE: M2 gate, BigBlueButton 3.0 (our binary <-> Chromium): microphone audio both ways,
  webcam video both ways (Chromium shows ours at 640x480, 30 fps; we decode its 480x360).
  BBB checks navigator.permissions.query("microphone") before getUserMedia: the HEAD tree
  answered "denied" (fixed in the live webapi by its seat).
- DONE (owner decision 2026-12-24): WebRTC on by default. rtc.Prefs stores the switch only once it
  is used (EnabledChosen); legacy "enabled":false counts as a choice only when nothing else was
  changed. -no-webrtc and -webrtc override Enabled only (engine.SetRTCEnabledOverride).

## ICE seat (seat 2: rtc/stun, rtc/ice, rtc/turn, rtc/mdns), 2026-12-23
rtc/stun, rtc/turn, rtc/ice and rtc/mdns are implemented; internal/rtctest/turnd (STUN/TURN test
server, own codec, UDP/TCP/TLS, misbehaviour modes, binary turnd/turnd) is written by seat 2
(seat 4: do not start a second one; take it over for the hostile-peer workload if you like).
Chromium interop (rtc/ice chromium_test.go, BROWSERGO_CHROMIUM=<binary>) passes both ICE roles,
with and without mDNS on both sides, and with our side relay-only over turnd UDP, TCP and TLS.

For LEAD (rtc/pc, netreal.go):
- DONE (vcgate, 2026-12-24, re-audit MR-1): ProxiedOnly no longer connects directly over TCP.
  systemNet (rtc/pc/netreal.go) dials every stream through netload.DialContext (the profile's DNS
  policy; Resolve uses netload.LookupNetIP too) and, when the environment's HTTPS proxy applies to
  the TURN server (as engine's proxied() asks for the page), opens an HTTP CONNECT tunnel through
  it (http or https proxy, Basic auth from the proxy URL), TLS for TURN/TLS on top. It never falls
  back to a direct connection: a refused CONNECT, an unsupported scheme (SOCKS) or a proxy lookup
  error fails the dial, and rtc/ice marks ProxiedOnly dials rtc.WithProxyRequired so they fail
  (pc.ErrProxyRequired) when no proxy applies (NO_PROXY). Only the route lookup (netroute.go, a
  UDP connect that sends nothing) uses the net package directly. Tests: TestTURNThroughProxy,
  TestTURNProxyFailsClosed, TestTURNDirectWithoutProxy, TestProxiedOnlyTURNThroughProxy (real
  sockets: turnd TCP through a recording CONNECT proxy, no direct dial, no UDP socket, ICE up over
  the relay), TestRelayProxiedOnly (dials marked), TestRTCNoDirectDial, and netload's
  TestNoResolverBypass (netreal.go no longer allowed; net.DialTCP/UDP/IP/Unix added).
- DONE (vcgate, 2026-12-24): relayed calls. Two bugs, neither in DTLS nor in TURN framing:
  - ICE answered checks on pairs it refuses to form (a loopback relay reaching a LAN host base). The
    controlling side took the success as a valid pair and nominated it, the controlled side dropped
    the nomination, each selected a different pair, and DTLS never got through. rtc/ice now drops
    such checks unanswered (TestNoAnswerOutOfScope). This one only hit tests that put the relay on
    127.0.0.1 next to a peer with LAN host candidates (TestProxiedOnlyTURNThroughProxy now requires
    the data channel to open).
  - After a rolled-back local offer (perfect-negotiation glare), our answer carried none of the
    candidates already gathered and nothing was trickled again, so a remote that had ignored our
    offer's trickle never learned our address. Without a relay it learns it as peer-reflexive from our
    checks; over a TURN relay its server needs a permission first, so ICE failed whenever Chromium
    offered. rtc/pc now puts gathered candidates into every later local description and, after a
    rollback, trickles them again once setLocalDescription resolves, as Chromium re-gathers
    (TestRelayAnswerAfterRollback).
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
- DONE (2026-12-25): `undoPendingMids()` now clears `t.pendingMid` on rollback so glare/renegotiation offers allocate a fresh mid instead of colliding on "0" (`TestRollbackClearsPendingMid`, `TestRTCPerfectNegotiationRealCore` unskipped). Implicit rollback stays in the binding (still fine in core later).
- DONE (2026-12-25): `Transceiver.Stopped() bool` added (`[[Stopped]]`, false while only stopping, true once negotiation completes); `CurrentDirection` keeps the negotiated direction while only stopping (`TestTransceiverStoppedReceiverParamsAndReducedSize`).
- `Sender.CanInsertDTMF() bool` and `Sender.InsertDTMF(tone byte, duration, gap time.Duration) error`
  (RFC 4733 telephone-event; true only for a negotiated sendrecv/sendonly audio sender with
  telephone-event): RTCDTMFSender plays the tone buffer on page timers and calls InsertDTMF per tone.
  15 WPT failures wait on canInsertDTMF.
- DONE (2026-12-25): `Receiver.Parameters() SendParameters` implemented (negotiated codecs, headerExtensions, `rtcp.reducedSize`; `TestTransceiverStoppedReceiverParamsAndReducedSize`).
- Sender.Parameters codecs: all negotiated send codecs (Chromium lists every codec of the remote
  description, WPT RTCRtpParameters-codecs "expected 3 but got 1").
- `Encoding.Codec *CodecCapability` (per-encoding codec; WPT RTCRtpParameters-codec). The binding
  validates sendEncodings[].codec against getCapabilities and setParameters codecs against the
  negotiated list already, but cannot pass it on.
- DONE (2026-12-25): `PeerConnection.NegotiationNeeded() bool` added; `RestartICE()` ignored before initial local description / in initial `have-remote-offer` and cleared on remote ICE restart; `SetStreams` / `sameStreams` compares as a deduplicated set (`TestNegotiationNeededRestartIceAndSetStreams`).
- DONE (2026-12-25, partial): offers emit `a=fingerprint` for every configured certificate (up to 8); `rtcpMuxPolicy: "require"` rejects remote RTP m-sections lacking `a=rtcp-mux` with `InvalidAccessError` (`TestRTCPMuxPolicyRequireAndMultipleCertificates`). Open: `bundlePolicy` balanced/max-compat multi-transport gathering.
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
- DONE (2026-12-25): `Sender.Parameters().RTCPReducedSize` is now `false` before negotiation and reflects negotiated `a=rtcp-rsize` (`TestTransceiverStoppedReceiverParamsAndReducedSize`, `TestRTCProbeVsChromium`).
- Feature probe (`go test ./webapi -run TestRTCProbeVsChromium -v`, page cmd/rtcinterop/probe.html,
  answers testdata/rtc/probes/chromium.json) lists the remaining differences; the core-side ones are
  codec capabilities (audio: red, G722, PCMU/PCMA, CN, telephone-event are offered by Chromium) and
  stats types (certificate stats; transport dtlsRole, localCertificateId, packetsSent/Received,
  selectedCandidatePairChanges).
- DONE (2026-12-25): `dtls.RSA1024` added to `rtc/dtls` and wired in `webapi/rtc_transport.go` for `generateCertificate` with `modulusLength: 1024` (`TestGenerateCertificateRSA1024`).

## From HWCODEC (seat 10, 2026-12-23)
- Video encode/decode for WebRTC: `video.NewEncoder("h264")` (registered by media/codec/video/hw/all) gives a
  hardware-first H.264 encoder with failover; Configure takes the negotiated fmtp (profile-level-id,
  packetization-mode: mode 0 sets MaxNALSize 1200 and needs a backend with slice size control). Output is
  Annex B with SPS/PPS before every IDR, validated (Constrained Baseline when negotiated). Decoders:
  `hw.NewDecoder("h264", hw.DecoderOptions{LowLatency: true})`. DONE (2026-12-23): rtc/pc decodeWorker uses
  `video.NewWithOptions(name, video.Options{LowLatency: true})` (MF_LOW_LATENCY, VideoToolbox real-time, V4L2
  display delay 0, no reorder hold for Baseline/Constrained Baseline/POC type 2/max_num_reorder_frames 0).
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

## Encoded transforms (callsx, 2026-12-24)
- DONE: rtc/pc/transform.go. `Sender.SetTransform(sink)` / `Receiver.SetTransform(sink)` return a
  `*TransformPort`; the sink gets `*EncodedFrame` (copy of the data plus RTCEncoded*FrameMetadata) on
  media goroutines, `Write` sends it on: sender between encoder and packetizer (video: the original
  rtp.Unit with new Data; audio: one RTP packet, at most rtpPayloadMax), receiver video between vjb
  and the decoder (decode worker queue, 64 frames, overflow -> wait for a key frame), receiver audio
  between depacketizer and neteq. The port lives on the Sender/Receiver, so it survives replaceTrack,
  direction changes and renegotiation (Discord sets it on recvonly transceivers before sending).
  Installing a port asks for a key frame; frames of another sender/receiver are dropped.
  Tests: TestEncodedTransformRoundTrip/ReceiverLate/Removed. JS side: webapi/rtc_transform.go.
- Open: the SR NTP/RTP mapping uses the time a transformed frame is written (lip sync off by the
  transform delay); receive-side transforms see frames only while the track has video sinks (no
  sinks: dropped before the transform, as before); RTCEncodedVideoFrame metadata has no
  decodeTargetIndications/dependency descriptor fields. DAVE keeps what the receive path reads
  before the transform in the clear (VP8 key frame header, H.264/H.265 NAL headers, SPS/PPS whole,
  start codes rewritten, no start codes in ciphertext; Opus fully encrypted), so packetizer, vjb and
  key frame detection work on encrypted frames. Metadata matches Chromium 156's member for member
  (loopback page with the same worker in both browsers).

## Zoom and Discord surveys (callsx, 2026-12-24)
- Zoom: wrapped up without a real meeting (the owner does not use Zoom). Its WebRTC mode needs
  video/H264 packetization-mode=1 in RTCRtpReceiver.getCapabilities and video/H264 in the sender's;
  webapi now answers getCapabilities from the page's `pc.Env.Codecs` (`Env.Capabilities`), which the
  engine's per-site hardware video policy narrows (engine/hwvpolicy.go; zoom.us allowed by default).
  `Env.NoPlatformVideo` keeps a page's codecs off hardware backends (use sites in media.go land with
  video.Options.NoPlatform). Test: webapi TestRTCZoomH264Capability (Zoom's own check). Open: we list
  one H.264 profile (42e01f, mode 1); Chromium lists 42001f/42e01f/4d001f/640c1f in modes 0 and 1.
  Zoom's Wasm mode is not real time (wasm/TODO.md).
- Discord: DAVE and encoded transforms work in offline tests (production Wasm and libdave, MLS on the
  page, frames in a worker through RTCRtpScriptTransform, loopback audio+video; without the receiver
  transform nothing decodes). The real voice test is pending (the owner will do it later). Expected
  costs in our interpreter: MLS setup ~2 s per join or roster change (0.2 s in Chromium); video frame
  crypto ~10 % of a core per 720p30 stream and direction (~3.5 ms per 10 KB frame, 25-30x Chromium);
  audio ~0.2 ms per frame. Speed-up work belongs to the wasm owner (wasm/TODO.md).
  Client facts: one shared classic "encryption-worker", transforms set right after addTransceiver
  (recvonly first, replaceTrack + sendrecv later), only getMetadata().synchronizationSource and
  frame.data are used; codecs offered opus, H264, VP8; voice gateway v9 with binary MLS opcodes.

## From MEDIAHELPER (2026-12-24): retry encoder set-up instead of failing for the call
Linux hardware/OS codecs now run in the sandboxed media helper process (platform/mediahelper). The video sender
in rtc/pc/media.go sets `v.failed = true` for the rest of the call when `video.NewEncoder` or `Configure`
fails once. With an out-of-process codec, transient failures are more likely than in-process: the helper is
restarting (backoff up to 10 s after a crash), or, under heavy load, the H.264 encoder registers a little late
after start-up. Request: retry the encoder set-up with a backoff (e.g. after 1 s, then 2 s, ...) instead of a
permanent failure, as decodeWorker already does for decoders (it returns `time.Second` and tries again). In
rtcinterop H.264 calls on a loaded lab host, 3 of 16 helper-mode rounds had row 3 (Chromium offers, ours answers)
miss its 30-frame readiness, against 0 of 6 rounds in-process; quiet rounds pass 6/6.
- DONE (2026-12-24, rtc/pc/media.go encRetry): a failed video.NewEncoder or Configure no longer ends
  the stream. The set-up is retried after 1 s, 2 s, 4 s, then every 8 s (capped), 6 retries (about
  31 s); then once with hardware/OS encoders excluded (EncoderConfig.NoPlatform: the Go VP8 encoder,
  as libwebrtc falls back to software; H.264 has none); after that the stream sends no video for the
  call. Frames before the next attempt are dropped; time comes from Env.Clock (virtual in tests).
  Under the per-site policy (NoPlatform already) a failure stays final. Tests: TestEncRetry*,
  TestVideoEncoderSetupRetry, TestVideoEncoderSoftwareFallback, TestVideoEncoderGivesUp.
  The row 3 failures themselves were on the receive side: ours rendered 0 frames while Chromium got
  ours. Cause: a reused receive buffer in the media helper's server (fixed, media/codec/video/hw/TODO.md),
  which failed decoder opens with a silent ErrUnsupported.
- DONE (vcgate, 2026-12-24, rtc/pc/media.go decodeWorker): decoder set-up uses the same encRetry
  backoff (1 s, 2 s, 4 s, 8 s x3, then once with NoPlatform, then no video for the stream) instead
  of trying again at every frame. A decoder that rejects 4 key frames in a row as ErrUnsupported (no
  backend opened; more than hw's own 3 retries of ErrTransient opens) is closed and set up afresh on
  the same schedule. A decoded key frame resets the backoff. Tests: TestVideoDecoder*.
- DONE (vcgate, 2026-12-24): self-run Jitsi (JVB), our browser on a VA-API host, Chromium 156 peer.
  - H.264: Chromium stopped decoding ours after ~5.5 s. The earlier lead was backwards: Chromium
    sends the AV1 dependency descriptor on H.264 (libwebrtc's L1T1/L1T3 structure; the JVB indexes
    its layers "E2DT2") and we sent none ("E2S0T2"). The JVB has no H.264 parser, so without it
    our stream went through its generic projection, which cannot tell key frames; most likely a
    layer switch when its estimate ramped up landed mid-GOP. Fix: the DD extension is accepted when offered (answer-only, as Chromium:
    not offered, not in getCapabilities; kept in re-offers) and H.264 streams send libwebrtc's L1T1
    structure (with the resolution) on the first packet of each key frame, frame numbers and
    start/end flags on every packet (media.go ddCodec/payload). VP8 is unchanged. The JVB now uses
    its DD projection for ours; Chromium decodes ours at 30 fps for the whole call (1441 frames,
    helper and in-process). Tests: TestDependencyDescriptor*.
  - Inbound audio: it was routed to the right receiver and played (the audio element pulls ~48 kHz
    from it; the fix only touches the stale receiver). getStats hid it: the JVB sends a new source before its source-add, so its first packets bound by payload
    type to the sendrecv audio m-line; the source-add moved the SSRC, but that receiver kept the
    SSRC and stats, and its inbound-rtp had the same id as the live one (webapi keeps the first).
    Fix: bindSignalled resets a receiver that loses its SSRC to another (rxState.lose: stats, SR,
    neteq/decoder; it can take a new SSRC by payload type again). Our inbound audio now reads
    23-32 kb/s. Test: TestSignalledSSRCOverridesLearned (stats part).
