package all

import (
	_ "browser/media/codec/video/hw/mf" // Media Foundation
	"browser/platform/mediahelper"      // runs it in the sandboxed media helper process
)

// The media helper role is dispatched here, once every backend package
// has registered: a media helper process serves its browser and never
// returns from this init.
func init() { mediahelper.Dispatch() }
