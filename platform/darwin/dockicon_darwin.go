//go:build darwin && !ios

package darwin

import (
	"os"

	"browser/internal/brand"
)

// setDefaultDockIcon shows the logo's macOS tile as the Dock icon when
// the binary runs outside an app bundle (go run, a bare build); a
// bundle's icon comes from its AppIcon.icns. Main thread.
func setDefaultDockIcon() {
	if exe, err := os.Executable(); err != nil || isBundledExecutable(exe) {
		return
	}
	pix, iw, ih := PremultipliedBGRA(brand.MacIcon(512))
	if pix == nil || app.nsApp == 0 {
		return
	}
	cgimg := newCGImage(pix, iw, ih, 4*iw, false)
	if cgimg == 0 {
		return
	}
	defer cgImageRelease(cgimg)
	withPool(func() {
		nsimg := msg(msg(class("NSImage"), "alloc"), "initWithCGImage:size:", cgimg, nsSize{})
		if nsimg != 0 {
			msg(app.nsApp, "setApplicationIconImage:", nsimg)
			release(nsimg)
		}
	})
}
