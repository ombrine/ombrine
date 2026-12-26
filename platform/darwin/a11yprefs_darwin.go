//go:build darwin && !ios

package darwin

// DisplayOptions are the macOS accessibility display settings.
type DisplayOptions struct {
	ReduceMotion, IncreaseContrast, ReduceTransparency, DifferentiateWithoutColor bool
}

// AccessibilityDisplayOptions reads the NSWorkspace accessibility display
// settings (on the main thread when the Cocoa loop runs). ok is false when
// the Cocoa runtime is unavailable.
func AccessibilityDisplayOptions() (o DisplayOptions, ok bool) {
	read := func() {
		ws := msg(class("NSWorkspace"), "sharedWorkspace")
		if ws == 0 {
			return
		}
		o.ReduceMotion = msgBool(ws, "accessibilityDisplayShouldReduceMotion")
		o.IncreaseContrast = msgBool(ws, "accessibilityDisplayShouldIncreaseContrast")
		o.ReduceTransparency = msgBool(ws, "accessibilityDisplayShouldReduceTransparency")
		o.DifferentiateWithoutColor = msgBool(ws, "accessibilityDisplayShouldDifferentiateWithoutColor")
		ok = true
	}
	if err := load(); err != nil {
		return o, false
	}
	if err := mainSync(read); err != nil {
		// no main loop (tests, early start-up): the NSWorkspace display
		// options are plain property reads, safe off the main thread
		if guarded("accessibility display options", read) != nil {
			return DisplayOptions{}, false
		}
	}
	return o, ok
}
