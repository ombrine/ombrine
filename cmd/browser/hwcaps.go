//go:build !js

package main

import (
	"path/filepath"

	"browser/platform/mediahelper"
	"browser/profile"
)

// fixHWVideoCaps fixes the hardware video capability answers (canPlayType,
// MediaCapabilities, WebCodecs) for this session from the snapshot of the
// previous run in the profile directory (dir "": the default profile), so
// they do not change when the media helper's probe completes; save writes
// this run's probe there for the next start (platform/mediahelper,
// capscache.go). Called after the helper-role check at the top of main.
func fixHWVideoCaps(dir string, save bool) {
	if dir == "" {
		d, err := profile.DefaultDir()
		if err != nil {
			mediahelper.UseCapsCache("", false)
			return
		}
		dir = d
	}
	mediahelper.UseCapsCache(filepath.Join(dir, mediahelper.CapsCacheName), save)
}
