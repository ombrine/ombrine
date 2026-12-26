//go:build ios

package android

// On iOS the Go browser runs in-process inside the Swift app, so there
// is no /proc/self/oom_score_adj and disconnect must never call os.Exit.
func (w *Window) applyOOMAdj(int) {}
func (w *Window) onDisconnected() {}
