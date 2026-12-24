package engine

import (
	"encoding/json"
	"fmt"
	"math"
	"testing"
	"time"

	"browser/platform"
	"browser/profile"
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

// TestSmoothScrollDefaultOff checks that a page attached to a default
// profile does not animate mouse-wheel notches (owner decision: off by
// default).
func TestSmoothScrollDefaultOff(t *testing.T) {
	prof := profile.OpenInMemory()
	fl := &frameLog{}
	tp := newCompPage(t, stripesPage("", ""), fl, smoothOn, withProfile(prof))
	tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
	tp.idle()
	if got := evalJS(tp, `scrollY`); got != "100" {
		t.Fatalf("scrollY %s, want 100", got)
	}
	if st := compStatsOf(tp); st.animated != 0 || st.fast != 1 {
		t.Errorf("stats %+v: want one compositor scroll, not animated with default profile", st)
	}
}

// TestSmoothScrollPrefAndToggle checks the profile preference, live
// toggling, OR semantics with prefers-reduced-motion and
// Config.NoSmoothScroll, touchpad non-animation, and preservation of
// CSS scroll-behavior: smooth and programmatic smooth scroll options.
func TestSmoothScrollPrefAndToggle(t *testing.T) {
	t.Run("toggle-and-media-prefs", func(t *testing.T) {
		prof := profile.OpenInMemory()
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage("", ""), fl, smoothOn, withProfile(prof))

		active := func() bool {
			var on bool
			tp.do(func(d *Doc) { on = d.SmoothScroll() })
			return on
		}
		if active() {
			t.Fatal("SmoothScroll active with default profile, want false")
		}
		// Off by default: wheel notch jumps.
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 0 || st.fast != 1 {
			t.Fatalf("default off: stats %+v", st)
		}

		// Live toggle ON: wheel notch animates.
		tp.SetSmoothScroll(true)
		if !active() {
			t.Fatal("SmoothScroll inactive after SetSmoothScroll(true)")
		}
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "200" {
			t.Fatalf("scrollY %s, want 200", got)
		}
		st := compStatsOf(tp)
		if st.animated != 1 || st.animFrames < 5 {
			t.Fatalf("after toggle on: stats %+v, want 1 animation with >=5 frames", st)
		}

		// Touchpad small deltas still do not animate while smooth scrolling is on.
		for i := 0; i < 4; i++ {
			tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 10, DeltaMode: platform.DeltaPixel})
		}
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "240" {
			t.Fatalf("scrollY after touchpad %s, want 240", got)
		}
		if st := compStatsOf(tp); st.animated != 1 {
			t.Fatalf("touchpad animated while smooth scroll on: %+v", st)
		}

		// prefers-reduced-motion overrides SmoothScroll ON.
		tp.SetMediaPrefs(MediaPrefs{ReducedMotion: true})
		tp.idle()
		if active() {
			t.Fatal("SmoothScroll still active with ReducedMotion=true")
		}
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 1 {
			t.Fatalf("animated while ReducedMotion=true: %+v", st)
		}

		// Clearing ReducedMotion restores smooth scrolling because pref is ON.
		tp.SetMediaPrefs(MediaPrefs{ReducedMotion: false})
		tp.idle()
		if !active() {
			t.Fatal("SmoothScroll not restored after clearing ReducedMotion")
		}
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 2 {
			t.Fatalf("did not animate after clearing ReducedMotion: %+v", st)
		}

		// Live toggle OFF: wheel notch jumps, and clearing ReducedMotion does
		// not accidentally turn smooth scrolling back on.
		tp.SetSmoothScroll(false)
		tp.SetMediaPrefs(MediaPrefs{ReducedMotion: false})
		tp.idle()
		if active() {
			t.Fatal("SmoothScroll active after SetSmoothScroll(false)")
		}
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 2 {
			t.Fatalf("animated after toggle off: %+v", st)
		}
	})

	t.Run("config-no-smooth-wins", func(t *testing.T) {
		prof := profile.OpenInMemory()
		_ = prof.Prefs().Update(func(p *profile.Prefs) { p.SmoothScroll = true })
		fl := &frameLog{}
		// newCompPage sets Config.NoSmoothScroll = true.
		tp := newCompPage(t, stripesPage("", ""), fl, withProfile(prof))
		tp.SetSmoothScroll(true)
		var on bool
		tp.do(func(d *Doc) { on = d.SmoothScroll() })
		if on {
			t.Fatal("Config.NoSmoothScroll overridden by pref/SetSmoothScroll")
		}
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 0 || st.fast != 1 {
			t.Fatalf("Config.NoSmoothScroll animated: %+v", st)
		}
	})

	t.Run("profile-starts-on", func(t *testing.T) {
		prof := profile.OpenInMemory()
		_ = prof.Prefs().Update(func(p *profile.Prefs) { p.SmoothScroll = true })
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage("", ""), fl, smoothOn, withProfile(prof))
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if st := compStatsOf(tp); st.animated != 1 || st.animFrames < 5 {
			t.Fatalf("profile with SmoothScroll=true did not animate: %+v", st)
		}
	})

	t.Run("css-and-programmatic-smooth-unaffected", func(t *testing.T) {
		prof := profile.OpenInMemory() // SmoothScroll == false
		fl := &frameLog{}
		tp := newCompPage(t, stripesPage(
			`<style>html{scroll-behavior:smooth}#target{position:absolute;top:1200px;height:40px}</style>`,
			`<div id=target></div>`,
		), fl, smoothOn, withProfile(prof))
		// The Smooth scrolling preference does not spoof prefers-reduced-motion
		// and keeps CSS scroll-behavior: smooth intact.
		if got := evalJS(tp, `[matchMedia('(prefers-reduced-motion: reduce)').matches, getComputedStyle(document.documentElement).scrollBehavior]`); got != `[false,"smooth"]` {
			t.Fatalf("got %s, want [false,\"smooth\"]", got)
		}
		// Programmatic smooth scrollTo and scrollIntoView still work cleanly.
		tp.Eval(`window.scrollTo({top: 400, behavior: 'smooth'})`)
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "400" {
			t.Fatalf("scrollY after scrollTo(smooth) = %s, want 400", got)
		}
		tp.Eval(`document.getElementById('target').scrollIntoView({behavior: 'smooth', block: 'start'})`)
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "1200" {
			t.Fatalf("scrollY after scrollIntoView(smooth) = %s, want 1200", got)
		}
		// Wheel scroll still jumps because Smooth scrolling pref is off.
		tp.SendInput(platform.WheelEvent{X: 400, Y: 300, DY: 100, DeltaMode: platform.DeltaPixel})
		tp.idle()
		if got := evalJS(tp, `scrollY`); got != "1300" {
			t.Fatalf("scrollY after wheel = %s, want 1300", got)
		}
		if st := compStatsOf(tp); st.animated != 0 {
			t.Fatalf("wheel animated with pref off on scroll-behavior:smooth page: %+v", st)
		}
	})
}
