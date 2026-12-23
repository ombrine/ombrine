// Package stun is the STUN (RFC 8489) message codec: attributes,
// MESSAGE-INTEGRITY (HMAC-SHA1) and MESSAGE-INTEGRITY-SHA256, FINGERPRINT,
// short- and long-term credentials, transaction ids. Sans-I/O.
//
// Owner: ICE (videoconferencing design, seat 2).
//
// Limits: a message is at most one datagram (Limits of the caller's
// buffer, 1500 bytes in practice); at most MaxAttrs attributes are kept;
// unknown comprehension-optional attributes are skipped. Parse never
// retains its input and never panics. Fuzz: FuzzSTUNParse; RFC 5769 test
// vectors.
//
// Files: api.go (message codec, integrity, fingerprint), stub.go (typed
// attribute helpers).
package stun
