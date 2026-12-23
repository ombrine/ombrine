// Package ice is the ICE agent: RFC 8445 full agent, trickle (RFC 8838),
// consent freshness (RFC 7675), ICE restart, both roles, ICE-lite peers;
// host, server-reflexive and relay gathering over rtc.Net, ICE-TCP active
// candidates (RFC 6544), pair prioritisation, check list scheduling,
// nomination, keepalives; candidate filtering per rtc.Policy.
//
// Owner: ICE (videoconferencing design, seat 2).
//
// Threading: an Agent is driven by exactly one goroutine (the peer
// connection's transport loop). Its socket readers (one per local socket)
// only read into pooled rtc.Buffers and call Config.Wake.
//
// Limits (rtc.Limits): 32 server URLs, 256 remote candidates per
// generation (excess dropped), 100 pairs per check list, one check per
// 20 ms across a peer connection, 16 sockets per peer connection. Remote
// candidates: address literals and UUID-shaped .local names only, port 0
// refused, loopback/metadata refused unless the policy allows. Fuzz:
// FuzzICEAgentPackets, FuzzCandidateParse (rtc/pc also fuzzes candidates).
//
// Behaviour (libwebrtc-compatible where the RFCs leave room):
//
//   - Gathering: one UDP socket per usable local address (at most 8, 4 of
//     them IPv6; never loopback unless allowed, link-local, site-local,
//     6to4 or Teredo), each the base of a host candidate, of srflx
//     candidates (STUN, retransmitted at 0.5/1.5/3.5 s, given up at 5.5 s)
//     and of TURN/UDP allocations; an ICE-TCP active candidate (port 9) per
//     address; TURN over TCP/TLS through Net.DialTCP/DialTLS. Gathering ends
//     when every query, resolution and allocation finished (allocations
//     are waited for at most 10 s).
//   - Policy (rtc.Policy, design "Network policy (BG-02)"): ProxiedOnly
//     opens no UDP socket at all and uses TURN over TCP/TLS only (with a
//     console warning when there is none); RelayOnly publishes and pairs
//     relay candidates only; DefaultRouteAndPrivate and
//     DefaultRoutePublicOnly use the default interface only (the latter
//     publishes no private host address); MDNSHost publishes host
//     candidates as "<uuid>.local" names registered with Config.MDNS (no
//     responder: no host candidate at all), and whenever host addresses are
//     hidden the related address of srflx/relay candidates is 0.0.0.0:0.
//     Server URLs: stun, turn, turns only; bad ports, metadata and
//     loopback addresses and Policy.Block (on the name and on every
//     resolved address) refuse a server. Remote candidates: literals and
//     UUID .local names (resolved through Config.MDNS, 8 at a time) only;
//     port 0, unspecified/multicast/metadata/loopback addresses, TCP bad
//     ports and Policy.Block refuse them; 256 per generation, 100 pairs.
//   - Checks: one new check per Ta (20 ms), triggered checks first; check
//     retransmissions at 250 ms doubling to 2 s, failure after 7
//     transmissions; peer-reflexive candidates from authenticated requests;
//     role conflicts resolved by tie-breaker (487); the controlling side
//     uses regular nomination, waiting up to 500 ms after the first success
//     for better pairs; the controlled side selects any nominated pair.
//     Before nomination data goes on the best valid pair, which is also
//     what EventSelectedPair, Stats.Selected and the connected state
//     report (as libwebrtc's controlled side does).
//   - Consent freshness (RFC 7675): a check every 5 s (+-20 %), every 1 s
//     once a response is overdue or the pair has been quiet for 2.5 s (so
//     an idle call never reads as disconnected); disconnected after 5 s
//     without packets, consent lost (failed) after 30 s without a
//     response. Up to two backup valid pairs get a check every 15 s.
//   - Restart: new local credentials regather (interfaces re-enumerated,
//     srflx rediscovered, allocations kept); new remote credentials start a
//     new generation; the selected pair keeps carrying data until the new
//     generation selects one. Stale trickled candidates (other ufrag) are
//     dropped.
//   - ICE-lite peers: we take the controlling role.
package ice
