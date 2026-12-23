// Package dtls is DTLS 1.2 (RFC 6347) client and server for WebRTC:
// record layer with epochs and replay window, handshake flights with
// retransmission timers, fragmentation and bounded reassembly; ECDHE
// (P-256, X25519, P-384) with ECDSA and RSA authentication, AES-128/256-GCM;
// use_srtp (RFC 5764), extended master secret (RFC 7627), keying-material
// exporter (RFC 5705); self-signed certificates and fingerprints (RFC 8122).
// All primitives come from the Go standard library. Sans-I/O.
//
// Owner: DTLS-SRTP (videoconferencing design, seat 3).
//
// Security (design b', "DTLS, certificates and fingerprints"): the peer
// certificate is not chain-validated; VerifyPeer compares its fingerprint
// with the remote description in constant time (sha-256/384/512; sha-1 and
// md5 refused). No key is exported and no application data is delivered
// before that. DTLS 1.3-capable ClientHellos are answered with 1.2. No CBC,
// static RSA, renegotiation, resumption or compression.
//
// Limits: 32 KiB per handshake message, 64 KiB reassembly, 16 KiB
// certificate chain, RSA 1024..8192 bits, retransmission 1 s..60 s, 30 s
// handshake deadline, replay window 64, 64 KiB of early data parked for at
// most 30 s while AwaitingFingerprint. Fuzz: FuzzDTLSRecord,
// FuzzDTLSHandshakeClient, FuzzDTLSHandshakeServer, FuzzDTLSReassembly.
//
// Driving a Conn (one goroutine, the transport loop): Start, then feed
// every datagram from the ICE-validated peer to HandlePacket and call Poll
// after each HandlePacket and whenever the deadline Poll returned passes;
// send what Poll returns. HandlePacket decrypts in place: the returned
// application data aliases the datagram. Malformed, replayed or forged
// records are dropped silently (Stats); a non-nil error from HandlePacket
// means the connection failed or closed.
//
// Peer verification: VerifyPeer runs once the peer proved possession of
// its key (ServerKeyExchange or CertificateVerify signature); use
// VerifyFingerprint there. Returning ErrVerifyLater (or a nil VerifyPeer)
// parks the finished handshake in AwaitingFingerprint until ConfirmPeer;
// application data received meanwhile is parked (MaxEarlyData) and
// returned by DrainEarlyData or the next HandlePacket. Seal,
// ExportKeyingMaterial and SRTPKeyingMaterial work only when Connected.
//
// Negotiation: suites ECDHE_ECDSA and ECDHE_RSA with AES-128-GCM-SHA256
// and AES-256-GCM-SHA384; groups x25519, P-256, P-384; signatures ECDSA,
// RSA-PSS, RSA PKCS#1 v1.5 (SHA-256/384/512) and Ed25519; the server
// always requests a client certificate. A client answers a
// HelloVerifyRequest (at most 3); a server never sends one. Renegotiation
// attempts after the handshake get a no_renegotiation warning.
// Plaintext alerts are ignored once the peer's protected epoch is live.
//
// Conformance: TLS 1.2 PRF vector; interop with OpenSSL 3.5 (both roles,
// ECDSA/RSA, all suites, with and without EMS, exporter output compared)
// and with Chromium through the signal pages (both roles, SRTP both ways,
// SCTP INIT/INIT-ACK through Seal) in interop_*_test.go (build tag
// interop, lab only); recorded Chromium 156 ClientHellos (DTLS 1.3
// capable, fragmented) in testdata.
package dtls
