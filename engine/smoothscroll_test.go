package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"browser/platform"
)

// scrollLog returns the scroll offsets stripesPage's scroll listener saw.
func scrollLog(t *testing.T, tp *testPage) []float64 {
	t.Helper()
	var l []string
	if err := json.Unmarshal([]byte(evalJS(tp, `L`)), &l); err != nil {
		t.Fatal(err)
	}
	var ys []float64
	for _, s := range l {
		var y float64
		if _, err := fmt.Sscanf(s, "scroll:%g", &y); err == nil {
			ys = append(ys, y)
		}
	}
	return ys
}

func smoothOn(c *Config) { c.NoSmoothScroll = false }

// TestSmoothWheelScroll: a wheel notch the compositor scrolls is
// animated over several frames, the loop sees the intermediate offsets
// (scroll events), a notch during the animation adds to its target, and
// the animation is off with NoSmoothScroll and prefers-reduced-motion.
func TestSmoothWheelScroll(t *testing.T) {
	t.Run("animated", func(t *testing.T) {
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage("", ""), fl, smoothOn)
		t0 := time.Now()
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if d := time.Since(t0); d < smoothDuration(100) {
			t.Errorf("idle after %v, before the animation could end", d)
		}
		if got := evalJS(tp, `scrollY`); got != "100" {
			t.Fatalf("scrollY %s, want 100", got)
		}
		st := compStatsOf(tp)
		if st.animated != 1 || st.animFrames < 5 {
			t.Errorf("stats %+v: want one animation of >= 5 frames", st)
		}
		ys := scrollLog(t, tp)
		if len(ys) < 3 || ys[len(ys)-1] != 100 {
			t.Errorf("scroll events at %v: want intermediate offsets ending at 100", ys)
		}
		for i := 1; i < len(ys); i++ {
			if ys[i] < ys[i-1] {
				t.Errorf("scroll events at %v: went back", ys)
				break
			}
		}
		// two notches in quick succession: one retargeted animation
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		time.Sleep(40 * time.Millisecond)
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "300" {
			t.Errorf("scrollY %s after two more notches, want 300", got)
		}
		// a script scroll cancels the animation where it is
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 400, DeltaMode: platform.DeltaPixel})
		time.Sleep(30 * time.Millisecond)
		tp.Eval(`scrollTo(0, 1000)`)
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "1000" {
			t.Errorf("scrollY %s after scrollTo during the animation, want 1000", got)
		}
	})
	t.Run("touchpad", func(t *testing.T) {
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage("", ""), fl, smoothOn)
		for i := 0; i < 5; i++ {
			tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 10, DeltaMode: platform.DeltaPixel})
		}
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "50" {
			t.Errorf("scrollY %s, want 50", got)
		}
		if st := compStatsOf(tp); st.animated != 0 {
			t.Errorf("small deltas animated: %+v", st)
		}
	})
	for _, how := range []string{"config", "reduced-motion"} {
		t.Run(how, func(t *testing.T) {
			fl := &frameLog{}
			tp := newCompPage(t, stripesPage("", ""), fl, func(c *Config) {
				c.NoSmoothScroll = how == "config"
			})
			if how == "reduced-motion" {
				tp.SetMediaPrefs(MediaPrefs{ReducedMotion: true})
				tp.idle()
			}
			tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
			tp.idle()
			if got := evalJS(tp, `scrollY`); got != "100" {
				t.Errorf("scrollY %s, want 100", got)
			}
			if st := compStatsOf(tp); st.animated != 0 || st.fast != 1 {
				t.Errorf("stats %+v: want one compositor scroll, not animated", st)
			}
		})
	}
}

// TestSmoothCurve checks the animation curve: monotonic, starts and ends
// at rest, ends on time, retargeting keeps the speed.
func TestSmoothCurve(t *testing.T) {
	if d := smoothDuration(48); d < 190*time.Millisecond || d > 210*time.Millisecond {
		t.Errorf("duration of a 48 px notch %v, want 200ms", d)
	}
	if d := smoothDuration(1000); d != 100*time.Millisecond {
		t.Errorf("duration of 1000 px %v, want 100ms", d)
	}
	now := time.Now()
	a := scrollAnim{on: true, from: 0, to: 100, start: now, dur: smoothDuration(100)}
	prev := -1.0
	for ms := 0; ms <= 220; ms += 4 {
		y, done := a.at(now.Add(time.Duration(ms) * time.Millisecond))
		if y < prev || y < 0 || y > 100 {
			t.Fatalf("at %d ms: %v after %v", ms, y, prev)
		}
		if done != (ms >= 200) {
			t.Errorf("at %d ms: done %v", ms, done)
		}
		prev = y
	}
	mid := now.Add(100 * time.Millisecond)
	v := a.velocity(mid)
	y, _ := a.at(mid)
	b := scrollAnim{on: true, from: y, to: 200, start: mid, dur: smoothDuration(200 - y)}
	b.slope = v * b.dur.Seconds() / (200 - y)
	if v2 := b.velocity(mid.Add(4 * time.Millisecond)); math.Abs(v2-v)/v > 0.2 {
		t.Errorf("retargeted speed %v, was %v", v2, v)
	}
}
