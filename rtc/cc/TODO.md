# rtc/cc — TODO

## Housekeeping
- zz_dbg_test.go is a stray empty file (only `package cc`) created by mistake; the owner may not
  delete files: whoever can, please delete it.

## Owner (RTP-CC) next steps
- Loss-based v2 (libwebrtc's LossBasedBweV2) is not implemented; v1 (2 %/10 % thresholds) is.
  On 5 % random loss the estimate holds ~70 % of capacity, on 20 % it falls to the minimum, as
  v1 does in Chromium.
- RFC 8888 CCFB as a feedback source (rtcp.CCFB parses/marshals; the controller only reads
  transport-cc). Chromium negotiates CCFB only behind a field trial.
- Compare against a live Chromium sender over a rate-limited link once rtc/pc can run calls on
  the lab host (stats from getStats: availableOutgoingBitrate vs our Target.Bps).

## Requests to other seats
- LEAD-PC (rtc/pc): wiring as described in doc.go. Every sent RTP packet (media, RTX, FEC,
  padding) needs a transport-wide sequence number (rtp.PutTransportSeq) and a
  Controller.OnPacketSent call with the pacer's PaceInfo (probe cluster id); call
  Controller.Poll on its returned deadline; feed Target.PacingBps to Pacer.SetRates, Target.Bps
  to Allocator.Allocate (encoder bitrates), and Probes to Pacer.AddProbe. Gate retransmissions
  with PacketHistory.Get + RetransmitLimiter.Allow. When the peer has no transport-cc but REMB,
  send abs-send-time and rely on OnREMB; as receiver, run FeedbackGenerator (transport-cc) or
  RemoteEstimator (REMB-only peers).
- b.6 contract additions (all additive): Target.PacingBps; Probe.MinProbes/MinBytes; Pacer,
  PacedPacket, PaceInfo, PacerConfig; PacketHistory, RetransmitLimiter; RemoteEstimator;
  FeedbackGenerator.SetBitrate.
