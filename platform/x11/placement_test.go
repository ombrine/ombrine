package x11

import (
	"image"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

func TestNormalHints(t *testing.T) {
	h := normalHints(-100, 50, 640, 480, true)
	const flags = 1<<0 | 1<<2 | 1<<3 | 1<<4 | 1<<9
	if h[0] != flags || int32(h[1]) != -100 || h[2] != 50 || h[3] != 640 || h[17] != 10 {
		t.Errorf("hints with position: %v", h)
	}
	if h := normalHints(0, 0, 640, 480, false); h[0] != 1<<3|1<<4 || h[17] != 0 {
		t.Errorf("hints without position: %v", h)
	}
}

func TestFitOpen(t *testing.T) {
	mons := x11FitMonitors([]capMonitor{{rect: image.Rect(0, 0, 1280, 800), primary: true}}, image.Rect(0, 0, 1280, 800), image.Rect(0, 24, 1280, 800))
	if len(mons) != 1 || mons[0].Work != image.Rect(0, 24, 1280, 800) {
		t.Fatalf("monitors: %+v", mons)
	}
	// inside: kept as it is
	if r := fitOpen(ptypes.OpenOptions{X: 100, Y: 100, HasPos: true}, 640, 480, mons); r != image.Rect(100, 100, 740, 580) {
		t.Errorf("inside: %v", r)
	}
	// on a monitor that is gone: on screen, room for a title bar
	r := fitOpen(ptypes.OpenOptions{X: 3000, Y: 2000, HasPos: true, Display: image.Rect(2560, 1440, 5120, 2880)}, 640, 480, mons)
	if !r.In(image.Rect(0, 24, 1280, 800)) || r.Min.Y < 24+32 || r.Dx() != 640 {
		t.Errorf("gone monitor: %v", r)
	}
	// no monitor info, huge values: 16-bit coordinates
	if r := fitOpen(ptypes.OpenOptions{X: 1 << 30, Y: -1 << 30, HasPos: true}, 640, 480, nil); r.Min.X > 32767 || r.Min.Y < -32768 {
		t.Errorf("16-bit: %v", r)
	}
}

// The normal bounds survive a maximize whose ConfigureNotify arrives
// before the _NET_WM_STATE change, and are not changed while maximized.
func TestPlacementStateRace(t *testing.T) {
	w := &Window{}
	w.atoms.netWMStateMaxVert, w.atoms.netWMStateMaxHorz, w.atoms.netWMStateHidden, w.atoms.netWMStateFullscreen = 11, 12, 13, 14
	w.pl.normal, w.pl.posOK = image.Rect(100, 100, 740, 580), true
	w.pl.at = time.Now().Add(-time.Hour)
	w.noteConfigure(200, 150, 640, 480, true) // moved
	w.noteConfigure(0, 0, 1280, 776, false)   // maximize: configure first
	w.noteStates([]uint32{11, 12})            // then the state
	if w.pl.normal != image.Rect(200, 150, 840, 630) || !w.pl.posOK {
		t.Errorf("normal after maximize: %v", w.pl.normal)
	}
	w.noteConfigure(0, 0, 1280, 800, true) // while maximized: ignored
	if w.pl.normal != image.Rect(200, 150, 840, 630) {
		t.Errorf("normal changed while maximized: %v", w.pl.normal)
	}
	w.noteStates(nil) // restored
	w.noteConfigure(200, 150, 700, 500, true)
	if w.pl.normal != image.Rect(200, 150, 900, 650) || w.pl.special() {
		t.Errorf("normal after restore: %v", w.pl.normal)
	}
}
