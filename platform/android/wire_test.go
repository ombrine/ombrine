package android

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"browser/platform/internal/ptypes"
)

func TestFramer(t *testing.T) {
	var f framer
	a := encode(sAck, 0, new(enc).u32(3).u32(1).b)
	b := encode(sReply, 2, new(enc).u32(9).u32(0).u32(2).str("x").str("y").b)
	stream := append(append([]byte{}, a...), b...)
	// byte by byte, fds arriving with b's first byte
	var got []msg
	for i := range stream {
		var fds []int
		if i == len(a) {
			fds = []int{100, 101}
		}
		if err := f.feed(stream[i:i+1], fds); err != nil {
			t.Fatal(err)
		}
		for {
			m, ok, err := f.next()
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				break
			}
			got = append(got, m)
		}
	}
	if len(got) != 2 || got[0].typ != sAck || got[1].typ != sReply || len(got[1].fds) != 2 || got[1].fds[1] != 101 {
		t.Fatalf("got %+v", got)
	}
	r, ok := parseReply(got[1].p)
	if !ok || r.req != 9 || len(r.items) != 2 || r.items[1] != "y" {
		t.Fatalf("reply %+v %v", r, ok)
	}
}

func TestFramerErrors(t *testing.T) {
	var f framer
	h := make([]byte, 12)
	binary.BigEndian.PutUint32(h[8:], MaxPayload+1)
	f.feed(h, nil)
	if _, _, err := f.next(); err == nil {
		t.Fatal("oversized payload accepted")
	}
	f = framer{}
	f.feed(encode(sReply, 1, nil), nil) // claims an fd that never came
	if _, _, err := f.next(); err == nil {
		t.Fatal("missing fd accepted")
	}
	f = framer{}
	if err := f.feed(nil, make([]int, maxQueued+1)); err == nil {
		t.Fatal("fd flood accepted")
	}
}

func TestEncStrClip(t *testing.T) {
	big := bytes.Repeat([]byte("é"), MaxPayload)
	e := new(enc).u32(1).str(string(big))
	if len(e.b) > MaxPayload {
		t.Fatalf("payload %d over the limit", len(e.b))
	}
	d := newDec(e.b)
	d.u32()
	s := d.str(maxString)
	if !d.ok || len(s)%2 != 0 {
		t.Fatalf("clipped string broken: ok=%v len=%d", d.ok, len(s))
	}
}

func f32(v float32) uint32 { return math.Float32bits(v) }

func touchMsg(action, index int, tm uint32, ptrs ...[3]float32) []byte {
	e := new(enc).u32(uint32(action)).u32(uint32(index)).u32(tm).u32(1).u32(0).u32(uint32(len(ptrs)))
	for i, p := range ptrs {
		e.i32(int(p[2])).u32(f32(p[0])).u32(f32(p[1])).u32(f32(1)).u32(f32(10)).u32(toolFinger)
		_ = i
	}
	return e.b
}

func TestParseTouch(t *testing.T) {
	tt, ok := parseTouch(touchMsg(actPointerDown, 1, 5, [3]float32{10, 20, 0}, [3]float32{float32(math.NaN()), 1e30, 1}))
	if !ok || len(tt.ptrs) != 2 || tt.index != 1 {
		t.Fatalf("%+v %v", tt, ok)
	}
	if tt.ptrs[1].x != 0 || tt.ptrs[1].y != 2*maxDim {
		t.Fatalf("not clamped: %+v", tt.ptrs[1])
	}
	if _, ok := parseTouch(touchMsg(actPointerDown, 2, 5, [3]float32{1, 1, 0})); ok {
		t.Fatal("pointer index out of range accepted")
	}
	if _, ok := parseTouch(touchMsg(99, 0, 5, [3]float32{1, 1, 0})); ok {
		t.Fatal("unknown action accepted")
	}
}

func TestParseConfig(t *testing.T) {
	p := new(enc).i32(1080).i32(2200).i32(420000).i32(1000).u32(1).i32(1080).i32(2400).
		i32(0).i32(100).i32(0).i32(100).i32(0).i32(1).b
	c, ok := parseConfig(p)
	if !ok || c.w != 1080 || c.dpi != 420 || !c.dark || c.insets[1] != 100 {
		t.Fatalf("%+v %v", c, ok)
	}
	bad := new(enc).i32(100000).i32(10).i32(420000).i32(1000).u32(0).i32(0).i32(0).
		i32(0).i32(0).i32(0).i32(0).i32(0).i32(1).b
	if _, ok := parseConfig(bad); ok {
		t.Fatal("huge surface accepted")
	}
}

func TestKeyEvent(t *testing.T) {
	ev, ok := keyEvent(key{down: true, code: 29, unicode: 'a'})
	if !ok || ev.Key != "a" || ev.Code != "KeyA" || ev.Text != "a" {
		t.Fatalf("%+v", ev)
	}
	ev, _ = keyEvent(key{down: true, code: 29, unicode: 'a', meta: metaCtrl})
	if ev.Text != "" || !ev.Mods.Ctrl() || ev.Key != "a" {
		t.Fatalf("ctrl: %+v", ev)
	}
	ev, ok = keyEvent(key{down: true, code: 67})
	if !ok || ev.Key != "Backspace" {
		t.Fatalf("%+v", ev)
	}
	ev, _ = keyEvent(key{down: true, code: 142})
	if ev.Key != "F12" {
		t.Fatalf("%+v", ev)
	}
	if _, ok := keyEvent(key{down: true, code: 24}); ok { // volume up
		t.Fatal("volume key delivered")
	}
}

func TestIME(t *testing.T) {
	var s imeState
	ev := s.compose(imeText{text: "hel"})
	if len(ev) != 2 || ev[0].(ptypes.CompositionEvent).Kind != ptypes.CompositionStart {
		t.Fatalf("%+v", ev)
	}
	ev = s.commit(imeText{text: "hello "})
	if len(ev) != 3 || ev[0].(ptypes.CompositionEvent).Kind != ptypes.CompositionEnd || ev[1].(ptypes.KeyEvent).Text != "hello " {
		t.Fatalf("%+v", ev)
	}
	s.compose(imeText{text: "wor"})
	ev = s.finish()
	if len(ev) != 3 || ev[1].(ptypes.KeyEvent).Text != "wor" {
		t.Fatalf("finish %+v", ev)
	}
	ev = s.commit(imeText{text: "a\nb"})
	if len(ev) != 6 || ev[2].(ptypes.KeyEvent).Key != "Enter" {
		t.Fatalf("newline %+v", ev)
	}
	if ev := s.del(1<<30, -5); len(ev) != 1 || ev[0].(ptypes.TextEditEvent) != (ptypes.TextEditEvent{Kind: ptypes.TextEditDelete, Before: maxDeleteUnits}) {
		t.Fatalf("delete not bounded: %+v", ev)
	}
	// setComposingRegion: the region is the composition; finishing it
	// commits its text, a new compose replaces it
	ev = s.region(4, 1, "abc", true)
	if len(ev) != 1 || ev[0].(ptypes.TextEditEvent) != (ptypes.TextEditEvent{Kind: ptypes.TextEditComposeRegion, Start: 1, End: 4}) {
		t.Fatalf("region %+v", ev)
	}
	if ev = s.compose(imeText{text: "abcd"}); len(ev) != 1 || ev[0].(ptypes.CompositionEvent).Kind != ptypes.CompositionUpdate {
		t.Fatalf("compose after region %+v", ev)
	}
	s.region(0, 2, "zz", true)
	if ev = s.finish(); len(ev) != 3 || ev[0].(ptypes.CompositionEvent).Kind != ptypes.CompositionEnd || ev[1].(ptypes.KeyEvent).Text != "zz" {
		t.Fatalf("finish after region %+v", ev)
	}
	if ev = s.region(2, 2, "", true); len(ev) != 0 {
		t.Fatalf("empty region %+v", ev)
	}
	if ev = s.sel(-1, 3); len(ev) != 1 || ev[0].(ptypes.TextEditEvent) != (ptypes.TextEditEvent{Kind: ptypes.TextEditSelect, End: 3}) {
		t.Fatalf("select %+v", ev)
	}
	if ev = s.action(5); len(ev) != 1 || ev[0].(ptypes.TextEditEvent).Kind != ptypes.TextEditFocusNext {
		t.Fatalf("next %+v", ev)
	}
}

func TestWebURL(t *testing.T) {
	for in, want := range map[string]bool{
		"https://example.com/a?b": true,
		"http://x.org":            true,
		"javascript:alert(1)":     false,
		"file:///etc/passwd":      false,
		"https://u:p@x.org/":      false,
		"https:///nohost":         false,
		"https://a b.org":         false,
	} {
		if _, ok := webURL(in); ok != want {
			t.Errorf("webURL(%q) = %v", in, ok)
		}
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{"../../x": "_.._x", "": "file", "a/b\x00c.txt": "a_b_c.txt", "...": "file"} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, want %q", in, got, want)
		}
	}
}

// FuzzFramer feeds arbitrary streams (and fd counts) to the framer and
// every shell message parser: nothing may panic or allocate without
// bound.
func FuzzFramer(f *testing.F) {
	f.Add(encode(sConfig, 0, new(enc).i32(10).i32(10).b), uint8(0))
	f.Add(encode(sTouch, 0, touchMsg(actDown, 0, 1, [3]float32{1, 2, 0})), uint8(0))
	f.Add(encode(sReply, 1, new(enc).u32(1).u32(0).u32(1).str("n").b), uint8(1))
	f.Add(encode(sKey, 0, new(enc).u32(1).u32(29).u32(0).u32('a').u32(0).u32(0).u32(1).b), uint8(0))
	f.Fuzz(func(t *testing.T, b []byte, nfd uint8) {
		var fr framer
		fds := make([]int, int(nfd)%(maxQueued+2))
		for i := range fds {
			fds[i] = -1
		}
		if err := fr.feed(b, fds); err != nil {
			return
		}
		for i := 0; i < 1000; i++ {
			m, ok, err := fr.next()
			if err != nil || !ok {
				return
			}
			if len(m.p) > MaxPayload || len(m.fds) > MaxFDs {
				t.Fatal("bounds")
			}
			parseAll(m.p)
		}
	})
}

// FuzzParse runs every parser on one payload.
func FuzzParse(f *testing.F) {
	f.Add(touchMsg(actMove, 0, 1, [3]float32{1, 2, 0}, [3]float32{3, 4, 1}))
	f.Add(new(enc).u32(1).u32(2).str("tok").b)
	f.Fuzz(func(t *testing.T, p []byte) { parseAll(p) })
}

func parseAll(p []byte) {
	parseHello(p)
	if c, ok := parseConfig(p); ok && (c.w <= 0 || c.w*c.h > maxPixels) {
		panic("config bounds")
	}
	if tt, ok := parseTouch(p); ok {
		touchEvent(tt)
		g := newGestures(func(ptypes.Event) {}, nil)
		g.handle(tt)
		g.stop()
	}
	if k, ok := parseKey(p); ok {
		keyEvent(k)
	}
	if it, ok := parseIMEText(p); ok {
		var s imeState
		s.compose(it)
		s.commit(it)
	}
	if a, b, ok := parsePair(p); ok {
		var s imeState
		s.del(a, b)
		s.sel(a, b)
		s.region(a, b, "x", true)
	}
	if it, ok := parseIntent(p); ok {
		webURL(it.text)
	}
	if r, ok := parseReply(p); ok && len(r.items) > maxReplyItems {
		panic("reply bounds")
	}
	parseNetwork(p)
	parseString(p, 4096)
}
