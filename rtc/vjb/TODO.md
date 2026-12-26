# rtc/vjb — TODO (RX, seat 6)

Landed 2026-12-23: packet buffer and frame assembly (any depacketizer; raw fallback), decodability
(key / VP8 picture id + TL0PICIDX / sequence continuity with padding), NACK scheduling, key frame
requests (stall, overflow, NACK failure; one per second), timing and render time, playout-delay
extension, freeze stats, A/V sync (sync.go). Fuzz: FuzzVJBInsert (per codec), FuzzSenderReport.

Open:
- M2 VP9 SVC: merge the spatial layers of one picture (PacketInfo.EndOfPicture) into one
  decoder input, and a flexible-mode reference finder from RefDiffs; today each layer frame is
  assembled and handed out separately under sequence continuity.
- M2 AV1 receive: reference finding from the dependency descriptor (rtp/dd.go).
- DONE (2026-12-25): VP8 uses `PictureIDBits` (7-bit wrap) and `LayerSync` so TID>0 frames after a lost higher-layer frame stay decodable without waiting for the next TL0 (`TestVP8LayerSyncAnd7BitPictureID`).
- DONE (2026-12-25): H.264 IDR without SPS/PPS seen (nor in `sprop-parameter-sets`) is held back and requests a key frame (`TestH264IDRWithoutSPSPPSRequestsKeyFrame`).
- FIR when negotiated instead of PLI (Feedback.KeyFrameRequest is codec-neutral; rtc/pc picks).

## From LEAD-PC (2026-12-23)
- Raw fallback (no depacketizer): once a frame is lost for good (NACK expired) or RequestKeyFrame
  is called, no later frame is decodable because raw mode cannot recognise key frames; delivery
  stops for the rest of the stream. rtc/pc avoids it (test codecs now travel as VP8 payloads), but
  a hint would help: e.g. Config.KeyFrame func(payload []byte) bool, or treat a frame whose
  timestamp follows a PLI sent by Poll as a key frame in raw mode.
