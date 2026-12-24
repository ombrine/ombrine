package ui

import (
	"math"
	"testing"

	"browser/platform"
)

func gp(id int, x, y float64) platform.TouchPoint {
	return platform.TouchPoint{ID: id, X: x, Y: y, Pressure: 1}
}

func gev(ph platform.TouchPhase, ms int64, changed int, pts ...platform.TouchPoint) platform.TouchEvent {
	return platform.TouchEvent{Phase: ph, Time: ms, Changed: changed, Points: pts}
}

func kinds(gs []gesture) []gestureKind {
	var k []gestureKind
	for _, g := range gs {
		k = append(k, g.Kind)
	}
	return k
}

func TestGestureTap(t *testing.T) {
	g := newGestureRec(8)
	if out := g.Feed(gev(platform.TouchStart, 0, 0, gp(0, 100, 100))); len(out) != 0 {
		t.Fatalf("start: %v", kinds(out))
	}
	g.Feed(gev(platform.TouchMove, 30, -1, gp(0, 104, 97))) // inside the slop
	out := g.Feed(gev(platform.TouchEnd, 80, 0, gp(0, 104, 97)))
	if len(out) != 1 || out[0].Kind != gTap || out[0].X != 100 || out[0].Y != 100 {
		t.Fatalf("tap: %+v", out)
	}
	if g.Active() {
		t.Error("still active after the end")
	}
}

func TestGestureLongPress(t *testing.T) {
	g := newGestureRec(8)
	g.Feed(gev(platform.TouchStart, 1000, 0, gp(0, 10, 20)))
	if out := g.Tick(1300); len(out) != 0 {
		t.Fatalf("early long press: %v", kinds(out))
	}
	out := g.Tick(1460)
	if len(out) != 1 || out[0].Kind != gLongPress || out[0].X != 10 || out[0].Y != 20 {
		t.Fatalf("long press: %+v", out)
	}
	if out := g.Tick(1600); len(out) != 0 {
		t.Fatalf("second long press: %v", kinds(out))
	}
	if out := g.Feed(gev(platform.TouchEnd, 1700, 0, gp(0, 10, 20))); len(out) != 0 {
		t.Fatalf("tap after a long press: %v", kinds(out))
	}
	// held past the delay without a tick: a long press at the end
	g.Feed(gev(platform.TouchStart, 2000, 0, gp(0, 10, 20)))
	if out := g.Feed(gev(platform.TouchEnd, 2600, 0, gp(0, 10, 20))); len(out) != 1 || out[0].Kind != gLongPress {
		t.Fatalf("late long press: %v", kinds(out))
	}
}

func TestGesturePanAndFlingVelocity(t *testing.T) {
	g := newGestureRec(8)
	g.Feed(gev(platform.TouchStart, 0, 0, gp(0, 100, 500)))
	var got []gesture
	y := 500.0
	for ms := int64(10); ms <= 100; ms += 10 {
		y -= 20 // 2000 px/s upwards
		got = append(got, g.Feed(gev(platform.TouchMove, ms, -1, gp(0, 100, y)))...)
	}
	if k := kinds(got); len(k) < 2 || k[0] != gPanStart || k[1] != gPan {
		t.Fatalf("pan kinds: %v", k)
	}
	sum := 0.0
	for _, x := range got {
		if x.Kind == gPan {
			sum += x.DY
		}
	}
	if sum != 200 { // the whole movement from the start point, no slop lost
		t.Errorf("pan total %v, want 200", sum)
	}
	out := g.Feed(gev(platform.TouchEnd, 105, 0, gp(0, 100, y-10)))
	if len(out) != 1 || out[0].Kind != gPanEnd {
		t.Fatalf("end: %v", kinds(out))
	}
	if vy := out[0].VY; math.Abs(vy-2000) > 100 || math.Abs(out[0].VX) > 1 {
		t.Errorf("fling velocity %v,%v, want 0,~2000", out[0].VX, vy)
	}
	// a finger that stopped before lifting does not fling
	g.Feed(gev(platform.TouchStart, 1000, 0, gp(0, 100, 500)))
	g.Feed(gev(platform.TouchMove, 1010, -1, gp(0, 100, 400)))
	out = g.Feed(gev(platform.TouchEnd, 1300, 0, gp(0, 100, 400)))
	if len(out) != 1 || out[0].VY != 0 {
		t.Errorf("stopped finger: %+v", out)
	}
}

func TestGesturePinch(t *testing.T) {
	g := newGestureRec(8)
	g.Feed(gev(platform.TouchStart, 0, 0, gp(0, 100, 100)))
	out := g.Feed(gev(platform.TouchStart, 10, 1, gp(0, 100, 100), gp(1, 200, 100)))
	if len(out) != 1 || out[0].Kind != gPinchStart || out[0].X != 150 {
		t.Fatalf("pinch start: %+v", out)
	}
	out = g.Feed(gev(platform.TouchMove, 20, -1, gp(0, 50, 100), gp(1, 250, 100)))
	if len(out) != 1 || out[0].Kind != gPinch || math.Abs(out[0].Scale-2) > 1e-9 {
		t.Fatalf("pinch: %+v", out)
	}
	out = g.Feed(gev(platform.TouchMove, 30, -1, gp(0, 100, 100), gp(1, 200, 100)))
	if len(out) != 1 || math.Abs(out[0].Scale-0.5) > 1e-9 {
		t.Fatalf("pinch back: %+v", out)
	}
	// one finger lifts: the other pans on, no tap
	out = g.Feed(gev(platform.TouchEnd, 40, 1, gp(0, 100, 100), gp(1, 200, 100)))
	if k := kinds(out); len(k) != 2 || k[0] != gPinchEnd || k[1] != gPanStart {
		t.Fatalf("pinch end: %v", k)
	}
	out = g.Feed(gev(platform.TouchMove, 50, -1, gp(0, 100, 90)))
	if len(out) != 1 || out[0].Kind != gPan || out[0].DY != 10 {
		t.Fatalf("pan after pinch: %+v", out)
	}
	out = g.Feed(gev(platform.TouchEnd, 60, 0, gp(0, 100, 90)))
	if k := kinds(out); len(k) != 1 || k[0] != gPanEnd {
		t.Fatalf("end after pinch: %v", k)
	}
}

func TestGestureCancel(t *testing.T) {
	g := newGestureRec(8)
	g.Feed(gev(platform.TouchStart, 0, 0, gp(0, 100, 100)))
	out := g.Feed(gev(platform.TouchCancel, 10, -1))
	if k := kinds(out); len(k) != 1 || k[0] != gCancel || g.Active() {
		t.Fatalf("cancel: %v", k)
	}
	if out := g.Feed(gev(platform.TouchEnd, 20, 0, gp(0, 100, 100))); len(out) != 0 {
		t.Fatalf("end after cancel: %v", kinds(out))
	}
}

func TestFlingStepDecays(t *testing.T) {
	v, total := 3000.0, 0.0
	for i := 0; i < 1000 && v > 1; i++ {
		var d float64
		d, v = flingStep(v, 0.016)
		total += d
	}
	// the integral of v0*exp(-t/tau): v0*tau
	if math.Abs(total-3000*flingTau) > 5 {
		t.Errorf("fling distance %v, want ~%v", total, 3000*flingTau)
	}
}

// FuzzGestureRec: arbitrary touch event streams never panic, keep the
// sample buffer bounded and produce finite gestures.
func FuzzGestureRec(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9})
	f.Add([]byte{0, 0, 100, 100, 2, 0, 100, 50, 1, 1, 50, 50, 3, 0})
	f.Fuzz(func(t *testing.T, data []byte) {
		g := newGestureRec(8)
		var ms int64
		for i := 0; i+3 < len(data) && i < 4000; i += 4 {
			n := int(data[i]>>4) % 12
			pts := make([]platform.TouchPoint, n)
			for j := range pts {
				pts[j] = gp(int(data[i+1]>>uint(j%8))%4+j, float64(data[i+2])*4-float64(j*7), float64(data[i+3])*4+float64(j))
			}
			ms += int64(data[i+1] & 63)
			ev := gev(platform.TouchPhase(data[i]&3), ms, int(data[i]>>2&3)-1, pts...)
			for _, x := range append(g.Feed(ev), g.Tick(ms)...) {
				for _, v := range []float64{x.X, x.Y, x.DX, x.DY, x.VX, x.VY, x.Scale} {
					if math.IsNaN(v) || math.IsInf(v, 0) {
						t.Fatalf("non-finite gesture %+v", x)
					}
				}
			}
			if len(g.samples) > maxGestureSample {
				t.Fatalf("%d samples", len(g.samples))
			}
		}
	})
}
