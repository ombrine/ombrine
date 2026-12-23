// Package mdns is the mDNS responder for our own "<uuid>.local" host
// candidate names and the resolver for a peer's (RFC 6762,
// draft-ietf-mmusic-mdns-ice-candidates). One shared Conn per process.
//
// Owner: ICE (videoconferencing design, seat 2).
//
// rtc.Net has no multicast, so Open needs a Net that also implements
// MulticastNet; SystemMulticast is the host implementation (stdlib net plus
// a few syscall socket options, see its doc for per-OS coverage). Tests
// use an in-package fake link.
//
// # Behaviour, following Chromium
//
// Tags: [V] verified in Chromium's source (services/network/mdns_responder.cc,
// net/dns/mdns_client{,_impl}.cc, net/dns/dns_query.cc,
// net/dns/host_resolver_mdns_task.cc, services/network/p2p/socket_manager.cc)
// or libwebrtc (p2p/base/p2p_transport_channel.cc); [I] inferred or our
// own choice; [D] deliberate divergence.
//
// Responder:
//   - [V] Names are a random UUID v4 in lowercase plus ".local".
//   - [V] Address records carry TTL 120 s and the cache-flush bit; header ID
//     0, flags QR|AA, no question section.
//   - [V] Every positive response (and announcement) adds, in the
//     additional section, an NSEC record (TTL 120, cache-flush) whose type
//     bitmap asserts only the record type of the name's family, so a
//     resolver asking for the other family gets a fast negative. Its Next
//     Domain Name is a compression pointer to the NSEC record's own name.
//   - [V] A query for the wrong family gets a negative response: the NSEC
//     record as the answer and the address record as an additional.
//   - [V] Two announcements when a name is created, paced one second apart
//     by the per-response rate limit; a goodbye (the address record with
//     TTL 0, no NSEC) when it is released.
//   - [V] Rate limits per socket: announcements and goodbyes one per second
//     (per response); resolutions and negative responses one per second
//     per name (per record); a response that would wait more than 10 s, or
//     a full queue of 100, is dropped.
//   - [V] Answers only names it created: A for IPv4, AAAA for IPv6, ANY for
//     both; responses are always multicast to the group on the socket the
//     query arrived on, even for QU questions.
//   - [D] Chromium's DnsQuery::Parse accepts only queries with exactly one
//     question of class IN, so it ignores QU questions (class 0x8001) and
//     multi-question queries (Apple's mDNSResponder sends its first query
//     QU and bundles questions). We answer each question about our names
//     (up to 16), still by multicast; one response per name per query.
//   - [D] Chromium does not rate-limit ANY ("probe") queries; we apply the
//     per-record limit to them too (no unlimited multicast amplifier).
//   - [D] Chromium skips a response already queued for the same name only
//     in a TODO; we do it (both response kinds carry the same records).
//   - [I] Close sends goodbyes for every remaining name at once (Chromium
//     sends them when a responder is destroyed, rate-limited).
//   - [D] Chromium closes a responder whose name is claimed by another host
//     with a different address; we ignore such conflicts (a hostile LAN
//     host could otherwise tear down calls).
//
// Resolver:
//   - [V] One query per type, A and AAAA (separate packets, one question
//     each, QM, ID 0, flags 0), sent once on every socket; no
//     retransmission; 3 s timeout; records from the answer and additional
//     sections, class IN (cache-flush bit masked); NSEC ends the wait for
//     the family it denies; a goodbye (TTL 0) removes the cached record.
//   - [V] The lookup completes when both families are known (address or
//     NSEC) or at the timeout with whatever arrived; the IPv6 address is
//     preferred over IPv4 (libwebrtc GetResolvedAddress order).
//   - [V] Cached records answer first; only unknown families are queried.
//   - [I] Concurrent lookups of one name share one query; at most
//     Limits.MaxPendingQueries distinct names are queried at once.
//   - [I] Our own names resolve locally without a packet.
//
// Interop [V] (lab run, Chromium headless on the same host, real
// multicast): Chromium resolved our name (its STUN checks reached the
// registered address) and we resolved Chromium's name.
//
// Security (design "Network policy for ICE, STUN and TURN", mDNS bullet):
// only names we registered are answered; at most Limits.MaxNamesPerProcess
// names (Register then returns "", fail safe); Resolve refuses anything but
// UUID-shaped ".local" names with rtc.ErrPolicy before any packet is sent;
// a received datagram must prove it came from the local link: TTL / hop
// limit 255 (RFC 6762 section 11) or a destination equal to the mDNS group
// (link-local multicast is never forwarded), which is what accepts
// Chromium's packets: [V] Chromium sends mDNS with multicast TTL 1
// (UDPSocketPosix::multicast_time_to_live_ = 1, never raised for mDNS), so
// a 255-only rule cannot resolve a Chromium peer (seen in a lab interop
// run); where the platform reports neither (Windows) only the source check
// applies; the source must be link-local, private or on-link (Chromium
// checks none of this); responses must come from port 5353; loopback, unspecified, multicast, broadcast, IPv6 link-local
// and cloud-metadata answers are refused; the parser
// (x/net/dns/dnsmessage) is capped at 16 questions and 64 records and
// datagrams over 9000 bytes are dropped; the peer cache holds at most
// Limits.MaxCacheEntries names for at most 120 s. Sockets are open (groups
// joined) only while names are registered, lookups are pending or
// responses are queued: then one reader goroutine per address family runs.
// Fuzz: FuzzMDNSMessage.
package mdns
