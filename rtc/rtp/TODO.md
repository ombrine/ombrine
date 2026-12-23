# rtc/rtp — TODO

## From RX (rtc/vjb), 2026-12-23
- DONE (RTP-CC): PacketInfo.PictureIDBits (7 or 15, 0 when absent) gives the VP8/VP9 M bit.
- vjb relies on Push being stateless across packets (reordering): Payload must be exactly this
  packet's contribution in sequence order. The VP8/VP9/H.264 depacketizers are. Exceptions, by
  design: the AV1 depacketizer reassembles an OBU fragmented across packets (Z/Y bits) and emits it
  with the packet that ends it, so it needs packets in sequence order and drops the fragment on a
  gap; the H.264 depacketizer reassembles FU-A the same way. Feed them in order (vjb's frame
  assembly already orders by sequence number).

## Owner (RTP-CC) next steps
- ULPFEC conformance against Chromium: the captures in testdata/rtc/pcap carry RED but no ULPFEC
  (Chromium only adds FEC under loss); capture a call over a lossy link (vnet or tc-free
  rate-limited proxy) and add it to TestChromiumCaptures.
- FlexFEC-03 (flexfec-03) is not implemented: Chromium offers it only behind a field trial, and
  Teams/Webex use RTX/ULPFEC. Add if a target service needs it.
- Simulcast/SVC captures (three rids; L1T3 VP9/AV1 with the dependency descriptor) for the corpus.

## Requests to other seats
- LEAD-PC (rtc/pc): demux incoming RTP with rtp.StreamBinder (MID/RID/repaired-RID learning, plus
  AddStatic for SDP a=ssrc-group:SIM / FID bindings, which Webex-style SSRC munging needs);
  build retransmissions with rtp.RTXPacket (it swaps rid for repaired-rid).
- RX (rtc/vjb): PacketInfo gained EndOfPicture (VP9 spatial layers: EndOfFrame ends a layer
  frame, EndOfPicture the superframe), LayerSync, NonReference, InterLayerPredicted, Flexible,
  RefDiffs/NumRefDiffs, H264NALTypes (bit n set for NAL type n) and NewSequence (AV1 N bit).
  H.264 Payload is Annex B (4-byte start codes); AV1 Payload is low-overhead OBUs with size
  fields (temporal delimiters dropped: prepend one per temporal unit if the decoder needs it).
