# rtc/mdns TODO (owner: ICE seat)

Cross-package needs:

- LEAD (rtc/pc netreal.go): the real rtc.Net must also implement
  `mdns.MulticastNet` (done: systemNet embeds `mdns.SystemMulticast()`), else
  `mdns.Open` fails with rtc.ErrUnsupported. Interface names passed to
  `ListenMulticast` come from `Interfaces()` and must be `net.Interface`
  names. Do not hand out multicast in ProxiedOnly mode (no direct UDP).
  vnet may implement MulticastNet for in-world tests (optional).
- go.mod: SystemMulticast uses stdlib net + syscall because x/net/ipv4 and
  ipv6 import golang.org/x/sys, which would add a new go.mod requirement
  (outside the allowed deps list). Switching to x/net/ipv4 is a policy call
  for the user/LEAD.
- rtc/ice (done): charges rtc.ResMDNSNames per PC, releases names on Close, publishes no host
  candidate when Register returns "".
- Design (b'): "TTL/hop-limit 255" is relaxed to "TTL 255 or destination
  is the mDNS group" because Chromium sends mDNS with multicast TTL 1; see
  doc.go.

Gaps:

- No name-conflict handling (Chromium drops the responder); no
  Known-Answer suppression; no legacy unicast (source port != 5353) replies.
- Windows: no received TTL / destination (package syscall lacks the
  options), so only the source-address check applies there.
