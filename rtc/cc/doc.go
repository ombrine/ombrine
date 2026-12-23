// Package cc is congestion control and send scheduling: transport-wide
// sequence numbering and send history, receive-side feedback generation,
// send-side bandwidth estimation (delay-based trendline + loss-based +
// acknowledged bitrate, AIMD), probing, a pacer with priorities (audio,
// retransmission, video, padding), RTX/NACK send history, bitrate
// allocation across streams and simulcast layers, REMB in both directions.
// Sans-I/O.
//
// Owner: RTP-CC (videoconferencing design, seat 5).
//
// Files: api.go (Controller: Google congestion control, send side),
// delay.go (inter-arrival grouping, trendline overuse detector, AIMD rate
// control, link capacity), estimators.go (acknowledged bitrate, loss-based
// estimate, ALR detector, probe controller and probe result estimation),
// pacer.go (Pacer with probe clusters and padding requests), feedback.go
// (FeedbackGenerator: transport-cc receive side), remb.go
// (RemoteEstimator: abs-send-time based REMB generation), allocator.go
// (Allocator), history.go (PacketHistory for NACK/RTX and
// RetransmitLimiter). Algorithms and constants follow libwebrtc's
// documented GoogCC defaults (draft-ietf-rmcat-gcc-02); see sim_test.go
// for the vnet scenarios that check convergence, back-off, fairness,
// stability and queuing delay.
//
// Wiring (rtc/pc): every sent packet gets a transport-wide sequence number
// and goes through Controller.OnPacketSent; TransportCC/REMB/RR go to the
// controller; Controller.Poll (every 25 ms) gives the Target, which feeds
// Pacer.SetRates(Target.PacingBps, 0), Allocator.Allocate(Target.Bps) and
// the probes to Pacer.AddProbe. The receive side runs FeedbackGenerator
// (or RemoteEstimator for REMB-only peers).
//
// Limits: send target capped at rtc.Limits.MaxSendBitrate (20 Mb/s);
// send history of 16384 packets, feedback window of 8192 arrivals, pacer
// queue of 4096 packets and 2 s, probe clusters and RR state bounded;
// retransmissions at most 10 % of the send rate (RetransmitLimiter).
// Fuzz: FuzzControllerFeedback, FuzzFeedbackGenerator.
package cc
