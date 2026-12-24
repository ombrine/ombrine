package engine

import "time"

// The compositor's buffer of an idle page on a phone.
//
// The compositor goroutine composes the frames of a scroll into its own
// viewport-sized buffer (compositor.buf, 8 to 9 MB on a phone), which
// swaps with the presented frame. A page that was scrolled once kept it
// for as long as it was visible. On phones it is freed with the paint
// scratch once the page painted no tiled frame for scratchQuiet
// (tiletrim.go) and the compositor showed none: the next compositor
// frame takes a new one (framePool), as the first one did. Measured on
// an emulated phone (20 scroll starts after 4 s of idle each): touch-down
// to first presented frame 58.9 ms median with and without the drop.

// idleCompDrop turns the drop off (tests, measurements).
var idleCompDrop = true

// dropIdleBuf frees the compositor's frame buffer if the compositor
// showed no frame for scratchQuiet and is not composing one
// (trimScratch; loop goroutine).
func (cp *compositor) dropIdleBuf() {
	cp.mu.Lock()
	defer cp.mu.Unlock()
	if !idleCompDrop || cp.buf == nil || cp.using != nil || cp.want || time.Since(cp.stats.shownAt) < scratchQuiet {
		return
	}
	cp.buf = nil
}
