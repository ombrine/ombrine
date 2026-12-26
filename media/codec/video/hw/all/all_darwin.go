//go:build darwin && !ios

package all

import (
	_ "browser/media/codec/video/hw/vt" // VideoToolbox
	_ "browser/platform/mediahelper"    // runs it in the sandboxed media helper process
)

// Unlike Linux, the media helper role is not dispatched from this init:
// VideoToolbox calls back into Go from its own threads, which the Go
// runtime holds until package initialisation is over. The program's main
// dispatches it instead (cmd/browser's helper check, which reaches
// platform/helper.RunIfHelper); platform/helper starts no helper for a
// program whose main never checks.
