package x11

import (
	"math"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

const (
	xiTestMajor    = 131
	xiTestTouchpad = 11
)

func appendFP3232(b []byte, v float64) []byte {
	i := math.Floor(v)
	b = le.AppendUint32(b, uint32(int32(i)))
	return le.AppendUint32(b, uint32((v-i)*(1<<32)))
}

// xiDevicesReply is an XIQueryDevice reply with a mouse without scroll
// axes and a touchpad: axis 2 horizontal, axis 3 vertical.
func xiDevicesReply(increment float64) []byte {
	device := func(b []byte, id, classes uint16, name string) []byte {
		b = le.AppendUint16(b, id)
		b = le.AppendUint16(b, 3) // slave pointer
		b = le.AppendUint16(b, 2) // attached to the master pointer
		b = le.AppendUint16(b, classes)
		b = le.AppendUint16(b, uint16(len(name)))
		b = append(b, 1, 0)
		b = append(b, name...)
		return append(b, make([]byte, pad4(len(name)))...)
	}
	b := make([]byte, 32)
	b[0] = 1
	le.PutUint16(b[8:], 2)
	b = device(b, 10, 0, "mouse")
	b = device(b, xiTestTouchpad, 3, "touchpad")
	b = append(b, 1, 0, 2, 0, 0, 0, 0, 0) // a class of another type
	for _, a := range []struct{ number, typ uint16 }{{2, 2}, {3, 1}} {
		b = le.AppendUint16(b, xiClassScroll)
		b = le.AppendUint16(b, 6)
		b = le.AppendUint16(b, xiTestTouchpad)
		b = le.AppendUint16(b, a.number)
		b = le.AppendUint16(b, a.typ)
		b = append(b, 0, 0, 0, 0, 0, 0)
		b = appendFP3232(b, increment)
	}
	le.PutUint32(b[4:], uint32(len(b)-32)/4)
	return b
}

// xiEvent is a generic event of the extension without a variable part.
func xiEvent(evtype uint16, time uint32) []byte {
	b := make([]byte, 32)
	b[0], b[1] = evGenericEvent, xiTestMajor
	le.PutUint16(b[8:], evtype)
	le.PutUint16(b[10:], 2)
	le.PutUint32(b[12:], time)
	return b
}

// xiRaw is a raw motion event of the touchpad moving one axis.
func xiRaw(time uint32, axis int, v float64) []byte {
	b := xiEvent(xiEvRawMotion, time)
	le.PutUint16(b[20:], xiTestTouchpad)
	le.PutUint16(b[22:], 1)
	b = le.AppendUint32(b, 1<<axis)
	b = appendFP3232(b, v)
	b = appendFP3232(b, v) // the unaccelerated value
	le.PutUint32(b[4:], uint32(len(b)-32)/4)
	return b
}

func TestXInput2ParseAxes(t *testing.T) {
	m := xiDevicesReply(15)
	axes := parseScrollAxes(m)
	if mouse, ok := axes[10]; !ok || len(mouse) != 0 {
		t.Errorf("mouse axes: %v %v", mouse, ok)
	}
	pad := axes[xiTestTouchpad]
	if len(pad) != 2 || pad[0] != (xiAxis{2, true, 15}) || pad[1] != (xiAxis{3, false, 15}) {
		t.Errorf("touchpad axes: %+v", pad)
	}
	for i := range m {
		parseScrollAxes(m[:i]) // must not panic
	}
	if a := parseScrollAxes(xiDevicesReply(0)); len(a[xiTestTouchpad]) != 0 {
		t.Errorf("zero increment accepted: %+v", a)
	}
}

func TestXInput2RawScroll(t *testing.T) {
	st := &xiState{major: xiTestMajor, axes: parseScrollAxes(xiDevicesReply(15))}
	decode := func(b []byte) (dx, dy float64, ok bool) {
		var hdr [32]byte
		copy(hdr[:], b)
		return st.rawScroll(&hdr, b[32:])
	}
	for _, tc := range []struct {
		axis   int
		v      float64
		dx, dy float64
		ok     bool
	}{
		{3, 15, 0, 48, true},
		{3, -7.5, 0, -24, true},
		{2, 30, 96, 0, true},
		{0, 15, 0, 0, false},     // pointer movement
		{3, 0, 0, 0, false},      // no movement
		{3, 100000, 0, 0, false}, // bogus
	} {
		dx, dy, ok := decode(xiRaw(1, tc.axis, tc.v))
		if dx != tc.dx || dy != tc.dy || ok != tc.ok {
			t.Errorf("axis %d %v: got %v %v %v", tc.axis, tc.v, dx, dy, ok)
		}
	}
	b := xiRaw(1, 3, 15)
	for i := 32; i < len(b); i++ {
		decode(b[:i]) // must not panic
	}
}

func TestXInput2Merge(t *testing.T) {
	scroll := func(time uint32, dx, dy float64) (ev [32]byte) {
		ev[0], ev[1] = evGenericEvent, xiEntryScroll
		le.PutUint32(ev[4:], time)
		putScroll(&ev, dx, dy)
		return ev
	}
	a, b := scroll(1, 1, 2), scroll(2, 3, -5)
	if !mergeXI(&a, &b) || a != scroll(2, 4, -3) {
		t.Errorf("merged: %v", a)
	}
	devices := [32]byte{evGenericEvent, xiEntryDevices}
	motion := [32]byte{evMotionNotify, xiEntryScroll}
	if mergeXI(&a, &devices) || mergeXI(&motion, &a) || mergeXI(&a, &motion) {
		t.Error("merged different events")
	}
}

func TestXInput2OffByDefault(t *testing.T) {
	for v, want := range map[string]bool{"": false, "0": false, "1": true} {
		t.Setenv("BROWSER_USE_XINPUT2", v)
		if xinput2Wanted() != want {
			t.Errorf("%q: %v", v, !want)
		}
	}
}

// xiServer answers the requests of enableXInput2 and sends evs.
func xiServer(minor uint16, queries *atomic.Int32, evs <-chan []byte) func(net.Conn) {
	return func(srv net.Conn) {
		var mu sync.Mutex
		write := func(b []byte) {
			mu.Lock()
			defer mu.Unlock()
			srv.Write(b)
		}
		go func() {
			for b := range evs {
				write(b)
			}
		}()
		for seq := uint16(1); ; seq++ {
			req, err := readReq(srv)
			if err != nil {
				return
			}
			r := make([]byte, 32)
			r[0] = 1
			switch {
			case req[0] == opQueryExtension:
				r[8], r[9], r[10], r[11] = 1, xiTestMajor, 66, 129
			case req[0] == opGetInputFocus:
			case req[0] == xiTestMajor && req[1] == xiOpQueryVersion:
				le.PutUint16(r[8:], 2)
				le.PutUint16(r[10:], minor)
			case req[0] == xiTestMajor && req[1] == xiOpQueryDevice:
				r = xiDevicesReply(15 * float64(queries.Add(1)))
			default:
				continue
			}
			le.PutUint16(r[2:], seq)
			write(r)
		}
	}
}

func TestXInput2TooOld(t *testing.T) {
	c, err := fakeServer(t, xiServer(0, new(atomic.Int32), nil))
	if err != nil {
		t.Fatal(err)
	}
	defer c.close()
	if err := c.enableXInput2(); err == nil || c.xi.Load() != nil {
		t.Errorf("XInput 2.0 accepted: %v", err)
	}
}

func TestXInput2Scrolling(t *testing.T) {
	evs := make(chan []byte)
	defer close(evs)
	c, err := fakeServer(t, xiServer(2, new(atomic.Int32), evs))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.enableXInput2(); err != nil {
		t.Fatal(err)
	}
	w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
	defer w.Close()

	next := func() ptypes.Event {
		t.Helper()
		select {
		case e := <-w.Events():
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return nil
		}
	}
	wheel := func(what string, dx, dy float64, precise bool) {
		t.Helper()
		e, ok := next().(ptypes.WheelEvent)
		if !ok || e.X != 10 || e.Y != 20 || e.DX != dx || e.DY != dy || e.Precise != precise || e.DeltaMode != ptypes.DeltaPixel {
			t.Fatalf("%s: %+v", what, e)
		}
	}
	mouse := func(what string, kind ptypes.MouseKind) {
		t.Helper()
		if e, ok := next().(ptypes.MouseEvent); !ok || e.Kind != kind {
			t.Fatalf("%s: %+v", what, e)
		}
	}
	core := func(code, detail byte, time, state uint32) []byte {
		return fuzzEvent(code, detail, time, 0x100, w.id, 0, 0, 20<<16|10, state)
	}

	// Scrolling elsewhere on the screen is not ours.
	evs <- xiRaw(1000, 3, 15)
	evs <- core(evMotionNotify, 0, 1001, 0)
	mouse("before entering", ptypes.MouseMove)

	evs <- xiRaw(1010, 3, 5)
	wheel("third of a notch", 0, 16, true)
	evs <- core(evButtonPress, 5, 1010, 0) // emulated: dropped
	evs <- xiRaw(1020, 2, -15)
	wheel("horizontal notch", -48, 0, false)
	evs <- core(evButtonPress, 5, 5000, 0) // a real click
	wheel("click", 0, 48, false)

	evs <- core(evMotionNotify, 0, 6000, stShift)
	mouse("shift", ptypes.MouseMove)
	evs <- xiRaw(6010, 3, 15)
	wheel("shift", 48, 0, false)
	evs <- core(evMotionNotify, 0, 6020, 0)
	mouse("no shift", ptypes.MouseMove)

	// A device change reads the axes again (here: twice the increment).
	evs <- xiEvent(xiEvHierarchyChanged, 7000)
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		if a := c.xi.Load().axes[xiTestTouchpad]; len(a) > 0 && a[0].increment == 30 {
			break
		}
		if time.Now().After(end) {
			t.Fatal("the axes were not read again")
		}
	}
	evs <- xiRaw(7010, 3, 15)
	wheel("after the device change", 0, 24, true)

	// Another client grabs the pointer: no MouseLeave, no scrolling.
	evs <- core(evLeaveNotify, 0, 8000, 1<<16)
	evs <- xiRaw(8010, 3, 30)
	evs <- core(evMotionNotify, 0, 8020, 0)
	mouse("after the grab", ptypes.MouseMove)
}
