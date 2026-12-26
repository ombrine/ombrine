# rtc/vjb — TODO (RX, seat 6)

Landed 2026-12-23: packet buffer and frame assembly (any depacketizer; raw fallback), decodability
(key / VP8 picture id + TL0PICIDX / sequence continuity with padding), NACK scheduling, key frame
requests (stall, overflow, NACK failure; one per second), timing and render time, playout-delay
extension, freeze stats, A/V sync (sync.go). Fuzz: FuzzVJBInsert (per codec), FuzzSenderReport.

Open:
- M2 VP9 SVC: DONE (2026-12-25, flexible mode): flexible-mode reference finding from `RefDiffs` implemented (`TestVP9FlexibleModeRefDiffs`). Open: merge spatial layers of one picture (`PacketInfo.EndOfPicture`) into one decoder input.
- M2 AV1 receive: reference finding from the dependency descriptor (rtp/dd.go).
- DONE (2026-12-25): VP8 uses `PictureIDBits` (7-bit wrap) and `LayerSync` so TID>0 frames after a lost higher-layer frame stay decodable without waiting for the next TL0 (`TestVP8LayerSyncAnd7BitPictureID`).
- DONE (2026-12-25): H.264 IDR without SPS/PPS seen (nor in `sprop-parameter-sets`) is held back and requests a key frame (`TestH264IDRWithoutSPSPPSRequestsKeyFrame`).
- DONE (2026-12-25): `rtc/pc` sends FIR (RFC 5104) when `ccm fir` is negotiated without `nack pli` (`TestFIRFallbackWhenPLINotNegotiated`).

## From LEAD-PC (2026-12-23)
- DONE (2026-12-25): raw fallback mode supports optional `Config.KeyFrame` and treats the first complete frame arriving after a PLI emitted by `Poll` as a recovery key frame (`TestRawFallbackRecoveryAfterPLI`).
