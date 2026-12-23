package vnet

import (
	"testing"
	"time"
)

func TestClockOrderAndTies(t *testing.T) {
	c := NewClock(time.Time{})
	start := c.Now()
	if !start.Equal(Epoch) {
		t.Fatalf("start %v", start)
	}
	var got []string
	at := func(ms int, name string) {
		c.AfterFunc(time.Duration(ms)*time.Millisecond, func() {
			if want := start.Add(time.Duration(ms) * time.Millisecond); !c.Now().Equal(want) {
				t.Errorf("%s ran at %v, want %v", name, c.Now(), want)
			}
			got = append(got, name)
		})
	}
	at(3, "c")
	at(1, "a")
	at(5, "d1")
	at(2, "b")
	at(5, "d2")
	at(20, "late")
	if n := c.Pending(); n != 6 {
		t.Fatalf("pending %d", n)
	}
	c.Advance(10 * time.Millisecond)
	want := []string{"a", "b", "c", "d1", "d2"}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if !c.Now().Equal(start.Add(10 * time.Millisecond)) {
		t.Fatalf("now %v", c.Now())
	}
	if nx, ok := c.Next(); !ok || !nx.Equal(start.Add(20*time.Millisecond)) {
		t.Fatalf("next %v %v", nx, ok)
	}
}

func TestClockNestedAndPast(t *testing.T) {
	c := NewClock(time.Time{})
	var order []int
	c.AfterFunc(time.Millisecond, func() {
		order = append(order, 1)
		c.AfterFunc(time.Millisecond, func() { order = append(order, 2) }) // inside the window
		c.AfterFunc(time.Hour, func() { order = append(order, 99) })       // outside
	})
	c.Advance(5 * time.Millisecond)
	if len(order) != 2 || order[0] != 1 || order[1] != 2 {
		t.Fatalf("order %v", order)
	}
	// At in the past runs at the next advance with the clock unchanged.
	ran := false
	c.At(Epoch, func() { ran = true })
	now := c.Now()
	c.Advance(0)
	if !ran || !c.Now().Equal(now) {
		t.Fatalf("past timer ran=%v now=%v", ran, c.Now())
	}
}

func TestClockStop(t *testing.T) {
	c := NewClock(time.Time{})
	ran := false
	tm := c.AfterFunc(time.Second, func() { ran = true })
	if !tm.Stop() {
		t.Fatal("Stop of a pending timer reported false")
	}
	if tm.Stop() {
		t.Fatal("second Stop reported true")
	}
	var nilT *Timer
	nilT.Stop()
	c.Advance(2 * time.Second)
	if ran {
		t.Fatal("stopped timer ran")
	}
	fired := c.AfterFunc(time.Millisecond, func() {})
	c.Advance(time.Millisecond)
	if fired.Stop() {
		t.Fatal("Stop after firing reported true")
	}
}

func TestClockStepAndRunForBound(t *testing.T) {
	c := NewClock(time.Time{})
	if c.Step() {
		t.Fatal("Step on an empty clock")
	}
	c.AfterFunc(time.Second, func() {})
	if !c.Step() || !c.Now().Equal(Epoch.Add(time.Second)) {
		t.Fatalf("Step: now %v", c.Now())
	}
	// A callback that reschedules itself at the same instant forever is a
	// livelock; RunFor's event bound stops it.
	var loop func()
	n := 0
	loop = func() { n++; c.AfterFunc(0, loop) }
	c.AfterFunc(0, loop)
	if c.RunFor(time.Second, 1000) {
		t.Fatal("RunFor did not report the livelock")
	}
	if n != 1000 {
		t.Fatalf("ran %d callbacks", n)
	}
	c2 := NewClock(time.Time{})
	c2.AfterFunc(500*time.Millisecond, func() {})
	if !c2.RunFor(time.Second, 10) || !c2.Now().Equal(Epoch.Add(time.Second)) {
		t.Fatalf("RunFor normal: now %v", c2.Now())
	}
}
