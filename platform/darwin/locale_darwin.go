//go:build darwin && !ios

package darwin

// maxPreferredLanguages bounds the list copied out of NSLocale.
const maxPreferredLanguages = 16

// PreferredLanguages returns the user's preferred UI languages, most
// preferred first ([NSLocale preferredLanguages], e.g. ["fr-FR", "en-US"]),
// or nil if Foundation cannot be loaded. macOS apps launched from Finder get
// no LANG, and Chromium follows this list rather than LANG on macOS. It
// needs no GUI session and may be called from any goroutine.
func PreferredLanguages() (out []string) {
	if load() != nil {
		return nil
	}
	c := class("NSLocale")
	if c == 0 {
		return nil
	}
	withPool(func() {
		arr := msg(c, "preferredLanguages")
		if arr == 0 {
			return
		}
		n := msg(arr, "count")
		if n > maxPreferredLanguages {
			n = maxPreferredLanguages
		}
		for i := uintptr(0); i < n; i++ {
			if s := goString(msg(arr, "objectAtIndex:", uint64(i))); s != "" && len(s) <= 64 {
				out = append(out, s)
			}
		}
	})
	return out
}
