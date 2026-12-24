package oracle

import "browser/media/support"

// Chromium offers VP9/AV1 to MediaSource whatever the GPU decodes; our
// engine hides them when a hardware H.264 decoder exists (media/support
// prefer.go). Compare like for like on hosts with VA-API.
func init() { support.SetPreferHardwareCodecs(false) }
