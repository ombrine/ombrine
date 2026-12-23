// Package rtcp is the RTCP codec: SR, RR, SDES, BYE, XR (RRTR/DLRR),
// generic NACK, PLI, FIR, REMB, transport-wide congestion control feedback,
// RFC 8888 CCFB (parse); compound packet rules and reduced-size RTCP
// (RFC 5506). Sans-I/O.
//
// Owner: RTP-CC (videoconferencing design, seat 5).
//
// Limits: a compound packet is bounded by the datagram and at most 64
// packets (rtc.Limits.MaxRTCPCompoundPackets); unknown types are skipped;
// report blocks, NACK items and feedback chunks are bounded by the packet
// length (NACK expansion at MaxNackSeqs, transport-cc statuses at
// MaxTCCPackets, CCFB reports by the packet length). Every packet type
// marshals too (Marshal builds compound packets; TransportCC uses the
// run-length/status-vector chunk encoding). Fuzz: FuzzRTCPCompound,
// FuzzTransportCC.
package rtcp
