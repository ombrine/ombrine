// Package signal is the WebRTC test signaling server: a tiny HTTP +
// WebSocket room relay and the test pages that drive calls in our browser
// and in Chromium (design d.0 item 4, d.2).
//
// Owner: LEAD-PC. Test-only: never linked into the browser.
//
// Pages (embedded, served at the root):
//
//   - loopback.html: two RTCPeerConnections in one page (data channel ping,
//     fake or real audio+video), with the same report as call.html.
//   - call.html: joins a room over /ws, perfect negotiation with trickle
//     ICE, publishes fake or real devices, renders remotes and exposes
//     window.__rtcReport() (states, selected pair, getStats deltas, data
//     channel RTT, remote frame-rate/marker and audio-frequency checks).
//   - capture.html: records the golden SDP corpus (testdata/rtc/sdp) by
//     POSTing offers and answers to /corpus.
//
// Query parameters common to the pages: room, peer, audio=0|1, video=0|1,
// dc=0|1, fake=0|1 (canvas + oscillator sources with a frame-counter block
// code and a 440 Hz tone with a 1 kHz burst every second instead of
// getUserMedia), codec=VP8|VP9|H264|AV1 (send preference), report=0|1
// (POST the report to /report every second), stun=URL.
//
// Endpoints:
//
//	GET  /ws?room=R&peer=P   WebSocket; JSON messages {to?, type, data}
//	POST /report?room=R&peer=P   store the latest report (JSON) of a peer
//	GET  /report?room=R      {peer: report} of a room
//	POST /corpus?name=N      write N.sdp into Config.CorpusDir (scrubbed)
//
// Relay protocol: on join the server sends {"type":"peers","self":P,
// "data":[ids]} to the newcomer and {"type":"join","from":P} to the others;
// on disconnect {"type":"leave","from":P}. A client message with "to" goes
// to that peer only, else to every other peer of the room; the server sets
// "from". Everything is bounded (Limits); malformed input closes the
// offending connection, never the server.
package signal
