//go:build linux

package wayland

import (
	"image"

	"browser/platform/internal/ptypes"
)

// Screen geometry (platform.ScreenInfoer). Wayland has no global
// coordinates, no window position and no work area: the monitor is the
// current mode of the output the surface is on (hardware pixels, the
// output transform applied), at 0,0, and the work area is the whole
// output.

// outputEvent records wl_output geometry (transform) and mode events and
// emits a ScreenEvent at done.
func (w *Window) outputEvent(o *output, op uint16, args []arg) {
	switch op {
	case 0: // geometry: x, y, physical w/h, subpixel, make, model, transform
		if len(args) >= 8 {
			w.mu.Lock()
			o.transform = int(args[7].i())
			w.mu.Unlock()
		}
	case 1: // mode: flags, width, height, refresh
		const modeCurrent = 1
		if len(args) >= 3 && args[0].u&modeCurrent != 0 {
			mw, mh := int(args[1].i()), int(args[2].i())
			if mw > 0 && mh > 0 && mw <= 1<<16 && mh <= 1<<16 {
				w.mu.Lock()
				o.modeW, o.modeH = mw, mh
				w.mu.Unlock()
			}
		}
	case 2: // done
		w.evq.push(ptypes.ScreenEvent{})
	}
}

// ScreenInfo implements platform.ScreenInfoer: the largest entered output
// (else the only, or largest, known output).
func (w *Window) ScreenInfo() (ptypes.ScreenInfo, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	pick := func(entered bool) image.Rectangle {
		var best image.Rectangle
		for id, o := range w.outputs {
			if entered && !w.entered[id] {
				continue
			}
			if r := outputRect(o.modeW, o.modeH, o.transform); r.Dx()*r.Dy() > best.Dx()*best.Dy() {
				best = r
			}
		}
		return best
	}
	r := pick(true)
	if r.Empty() {
		r = pick(false)
	}
	if r.Empty() {
		return ptypes.ScreenInfo{}, false
	}
	return ptypes.ScreenInfo{Monitor: r, Work: r}, true
}

// outputRect is an output's size in its current orientation: transforms
// 1, 3, 5 and 7 (90 and 270 degrees, flipped or not) swap the axes.
func outputRect(mw, mh, transform int) image.Rectangle {
	if mw <= 0 || mh <= 0 {
		return image.Rectangle{}
	}
	if transform&1 == 1 {
		mw, mh = mh, mw
	}
	return image.Rect(0, 0, mw, mh)
}
