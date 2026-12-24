package windows

// Blank-frame detection for monitor capture (portable, unit-tested).
//
// Desktop duplication (and on rare setups Windows.Graphics.Capture)
// can run at full frame rate while every frame is black: indirect
// display drivers, some GPU-PV virtual machines and hybrid-GPU laptops.
// Like Chromium's BlankDetectorDesktopCapturerWrapper, a capture path
// holds back blank frames while it starts; when they stay blank for
// blankProbeTime and a GDI grab of the same monitor is not blank, the
// path gives up and the next one (WGC -> DXGI -> GDI) takes over. A
// screen that really is black (GDI agrees) keeps the faster path.

import (
	"errors"
	"time"
)

const (
	blankGrid        = 48              // samples per axis
	blankThreshold   = 8               // a channel above this is not black
	blankProbeTime   = time.Second     // blank this long before asking GDI
	blankProbeMax    = 3 * time.Second // decide by then whatever the frame count
	blankMinSamples  = 2               // frames looked at before deciding (unless blankProbeMax)
	blankNoiseDivide = 256             // up to 1/256 of the samples may be lit (the pointer)
	blankMaxDim      = 1 << 15         // sanity bound on sizes handed in
)

// errBlankCapture ends a capture path that only delivers black frames.
var errBlankCapture = errors.New("capture: frames stay black")

// blankFrame reports whether a BGRA(X) image is black: it samples a
// blankGrid x blankGrid lattice (never every pixel) and allows a few lit
// samples, so a pointer composited into the frame does not count.
// Malformed geometry counts as not blank (nothing to decide on).
func blankFrame(pix []byte, stride, w, h int) bool {
	if w <= 0 || h <= 0 || w > blankMaxDim || h > blankMaxDim || stride < w*4 {
		return false
	}
	if len(pix) < stride*(h-1)+w*4 {
		return false
	}
	nx, ny := min(w, blankGrid), min(h, blankGrid)
	lit, total := 0, nx*ny
	allowed := total / blankNoiseDivide
	for j := 0; j < ny; j++ {
		y := (2*j + 1) * h / (2 * ny)
		row := pix[y*stride:]
		for i := 0; i < nx; i++ {
			x := (2*i + 1) * w / (2 * nx)
			p := row[x*4 : x*4+3]
			if p[0] > blankThreshold || p[1] > blankThreshold || p[2] > blankThreshold {
				if lit++; lit > allowed {
					return false
				}
			}
		}
	}
	return true
}

// blankVerdict is what a capture path does with a frame during its probe.
type blankVerdict int

const (
	blankDeliver blankVerdict = iota // send the frame
	blankHold                        // still probing: drop the frame
	blankAskGDI                      // blank long enough: compare with a GDI grab
)

// blankProbe follows the first frames of a capture path.
type blankProbe struct {
	start   time.Time
	samples int
	decided bool
}

// observe classifies one frame. A frame that is not blank ends the probe
// at once; blank frames are held until blankProbeTime has passed and
// blankMinSamples frames were seen (or blankProbeMax), then the caller
// asks GDI and calls settle.
func (p *blankProbe) observe(now time.Time, blank bool) blankVerdict {
	if p.decided {
		return blankDeliver
	}
	if !blank {
		p.decided = true
		return blankDeliver
	}
	if p.samples == 0 {
		p.start = now
	}
	p.samples++
	el := now.Sub(p.start)
	if el >= blankProbeMax || (el >= blankProbeTime && p.samples >= blankMinSamples) {
		return blankAskGDI
	}
	return blankHold
}

// settle ends the probe after the GDI comparison: gdiBlank (the screen
// really is black) keeps the path and delivers from now on; otherwise
// the path must give up (true).
func (p *blankProbe) settle(gdiBlank bool) (fallback bool) {
	p.decided = true
	return !gdiBlank
}

// probing reports whether frames are still being held back.
func (p *blankProbe) probing() bool { return !p.decided }
