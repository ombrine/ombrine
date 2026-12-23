// Package vnet is a virtual network for WebRTC tests: a virtual Clock,
// impaired links (delay, jitter, loss, duplication, reordering, bandwidth
// cap with a drop-tail queue, MTU), NAT boxes (full cone, address
// restricted, port restricted, symmetric; mapping timeouts, hairpinning),
// UDP-blocking firewalls, and hosts whose Net implements rtc.Net (UDP
// sockets, TCP and TLS connections, a DNS table).
//
// Owner: LEAD-PC. Test-only: never linked into the browser.
//
// Topology. A World has one root Router, "the internet". NAT boxes are
// Routers created with NewNAT under the root (or nested under another NAT
// for carrier-grade NAT). Hosts attach interfaces to a Router through a
// link (AB = host to router, BA = router to host); a NAT box reaches its
// parent through its uplink (AB = up, BA = down). Datagrams travel
// host -> link -> router(s) -> link -> host with translation and filtering
// at each box. Everything happens on the virtual clock: a datagram written
// at T arrives at T plus the sum of the link delays (plus impairments),
// when the test advances the clock that far.
//
// Concurrency. All topology and routing state is guarded by one World
// mutex. Clock callbacks run on the goroutine that advances the clock.
// UDPConn.ReadFrom blocks (for socket-reader goroutines, as in rtc/ice);
// TryReadFrom and SetNotify let single-goroutine tests drain sockets
// without goroutines. TCP connections are reliable ordered byte streams
// with one RTT of virtual time for setup; reads, writes and deadlines
// follow the virtual clock. Clock.StepUntil drives tests that mix blocking
// goroutines (TCP, TLS) with virtual time.
//
// Determinism. Given the same seed and the same sequence of calls (from a
// single goroutine, or with blocking goroutines driven by StepUntil), the
// deliveries and statistics are identical.
//
// Bounds. Socket receive queues, NAT mapping tables, permissions per
// mapping, listener backlogs, TCP buffers and ports are bounded; misuse
// (closed sockets, unroutable destinations, interfaces that are down)
// drops traffic or returns an error, never panics.
package vnet
