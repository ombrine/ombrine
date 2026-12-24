package x11

import (
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/ptypes"
)

var testXdndAtoms = xdndAtoms{aware: 400, enter: 401, position: 402, status: 403, leave: 404, drop: 405,
	finished: 406, selection: 407, actionCopy: 408, typeList: 409, uriList: 410, textUTF8: 411,
	textPlain: 412, mozURL: 413, netscapeURL: 414}

const xdndSrc = 0x500001

func xdndClientMessage(win, typ uint32, l ...uint32) []byte {
	ev := make([]byte, 32)
	ev[0] = evClientMessage
	ev[1] = 32
	le.PutUint32(ev[4:], win)
	le.PutUint32(ev[8:], typ)
	for i, v := range l {
		le.PutUint32(ev[12+4*i:], v)
	}
	return ev
}

type xdndSent struct{ dest, typ, l1, l2, l3, l4 uint32 }

// xdndServer is a fake X server that plays an XDND source: it sends the
// script's client messages to window 0x200001 once start is closed,
// answers TranslateCoordinates (window at root 10,10), ConvertSelection
// and GetProperty (the drop data, typed text/uri-list) and records the
// XDND messages we send.
func xdndServer(t *testing.T, start chan struct{}, script [][]byte, drop []byte, sent chan<- xdndSent) *conn {
	t.Helper()
	c, err := fakeServer(t, func(srv net.Conn) {
		var wmu sync.Mutex
		write := func(b []byte) { wmu.Lock(); srv.Write(b); wmu.Unlock() }
		go func() {
			<-start
			for _, m := range script {
				if m == nil { // pause: let earlier messages be handled
					time.Sleep(50 * time.Millisecond)
					continue
				}
				write(m)
			}
		}()
		seq := 0
		for {
			b, err := readReq(srv)
			if err != nil {
				return
			}
			seq++
			switch b[0] {
			case opTranslateCoordinates:
				r := make([]byte, 32)
				r[0], r[1] = 1, 1
				le.PutUint16(r[2:], uint16(seq))
				le.PutUint16(r[12:], uint16(int16(le.Uint16(b[12:]))-10))
				le.PutUint16(r[14:], uint16(int16(le.Uint16(b[14:]))-10))
				write(r)
			case opSendEvent:
				ev := b[12:44]
				select {
				case sent <- xdndSent{dest: le.Uint32(b[4:]), typ: le.Uint32(ev[8:]), l1: le.Uint32(ev[16:]),
					l2: le.Uint32(ev[20:]), l3: le.Uint32(ev[24:]), l4: le.Uint32(ev[28:])}:
				default:
				}
			case opConvertSelection:
				ev := make([]byte, 32)
				ev[0] = evSelectionNotify
				copy(ev[8:], b[4:20])
				write(ev)
			case opGetProperty:
				r := make([]byte, 32+len(drop)+pad4(len(drop)))
				r[0], r[1] = 1, 8
				le.PutUint16(r[2:], uint16(seq))
				le.PutUint32(r[4:], uint32((len(r)-32)/4))
				le.PutUint32(r[8:], testXdndAtoms.uriList)
				le.PutUint32(r[16:], uint32(len(drop)))
				copy(r[32:], drop)
				write(r)
			case opGetInputFocus:
				replyFocus(srv, seq)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func xdndWindow(t *testing.T, c *conn) *Window {
	w := reviewWindow(c, reviewPixfmt(t, 24, 32, 32))
	w.dnd.a = testXdndAtoms
	t.Cleanup(func() { c.close(); <-w.done })
	return w
}

func nextDrag(t *testing.T, w *Window) ptypes.DragEvent {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case e, ok := <-w.events:
			if !ok {
				t.Fatal("events closed")
			}
			if d, ok := e.(ptypes.DragEvent); ok {
				return d
			}
		case <-timeout:
			t.Fatal("no drag event")
		}
	}
}

func nextSent(t *testing.T, sent chan xdndSent) xdndSent {
	t.Helper()
	select {
	case s := <-sent:
		return s
	case <-time.After(5 * time.Second):
		t.Fatal("no XDND message sent")
	}
	return xdndSent{}
}

func TestXdndFileDrop(t *testing.T) {
	a := testXdndAtoms
	start := make(chan struct{})
	sent := make(chan xdndSent, 16)
	script := [][]byte{
		// Hostile noise first: a position without an enter, from another window.
		xdndClientMessage(0x200001, a.position, 0x700001, 0, 5<<16|5, 1, a.actionCopy),
		xdndClientMessage(0x200001, a.enter, xdndSrc, 5<<24, a.uriList, a.textPlain, 0),
		xdndClientMessage(0x200001, a.position, xdndSrc, 0, 30<<16|40, 1234, a.actionCopy),
		xdndClientMessage(0x200001, a.drop, 0x700001, 0, 1235), // wrong source: ignored
		nil,
		xdndClientMessage(0x200001, a.position, xdndSrc, 0, 35<<16|45, 1236, a.actionCopy),
		xdndClientMessage(0x200001, a.drop, xdndSrc, 0, 1237),
	}
	drop := []byte("file:///tmp/a%20b.txt\r\nhttps://example.org/\r\n# comment\r\n")
	c := xdndServer(t, start, script, drop, sent)
	w := xdndWindow(t, c)
	close(start)

	e := nextDrag(t, w)
	if e.Kind != ptypes.DragEnter || e.X != 20 || e.Y != 30 || !e.HasFiles {
		t.Fatalf("enter %+v", e)
	}
	if s := nextSent(t, sent); s.dest != xdndSrc || s.typ != a.status || s.l1 != 3 || s.l4 != a.actionCopy {
		t.Errorf("status %+v", s)
	}
	if e = nextDrag(t, w); e.Kind != ptypes.DragOver || e.X != 25 || e.Y != 35 {
		t.Fatalf("over %+v", e)
	}
	nextSent(t, sent) // second status
	e = nextDrag(t, w)
	if e.Kind != ptypes.DragDrop || e.X != 25 || !e.HasFiles || fmt.Sprint(e.Files) != "[/tmp/a b.txt]" ||
		fmt.Sprint(e.URIs) != "[https://example.org/]" {
		t.Fatalf("drop %+v", e)
	}
	if s := nextSent(t, sent); s.dest != xdndSrc || s.typ != a.finished || s.l1 != 1 || s.l2 != a.actionCopy {
		t.Errorf("finished %+v", s)
	}
}

func TestXdndRefusedAndLeave(t *testing.T) {
	a := testXdndAtoms
	start := make(chan struct{})
	sent := make(chan xdndSent, 16)
	script := [][]byte{
		// Only an unknown type: refused, and the drop finishes unsuccessfully.
		xdndClientMessage(0x200001, a.enter, xdndSrc, 5<<24, 999, 0, 0),
		xdndClientMessage(0x200001, a.position, xdndSrc, 0, 30<<16|40, 1, a.actionCopy),
		xdndClientMessage(0x200001, a.drop, xdndSrc, 0, 2),
		nil,
		// A link from a browser: text, not files; then it leaves.
		xdndClientMessage(0x200001, a.enter, xdndSrc, 5<<24, a.mozURL, a.uriList, a.textUTF8),
		xdndClientMessage(0x200001, a.position, xdndSrc, 0, 30<<16|40, 3, a.actionCopy),
		xdndClientMessage(0x200001, a.leave, xdndSrc),
	}
	c := xdndServer(t, start, script, nil, sent)
	w := xdndWindow(t, c)
	close(start)
	if e := nextDrag(t, w); e.Kind != ptypes.DragEnter || e.HasFiles {
		t.Fatalf("enter %+v", e)
	}
	if s := nextSent(t, sent); s.typ != a.status || s.l1 != 2 || s.l4 != 0 {
		t.Errorf("refusing status %+v", s)
	}
	if s := nextSent(t, sent); s.typ != a.finished || s.l1 != 0 {
		t.Errorf("finished %+v", s)
	}
	if e := nextDrag(t, w); e.Kind != ptypes.DragLeave {
		t.Fatalf("refused drop: %+v", e)
	}
	if e := nextDrag(t, w); e.Kind != ptypes.DragEnter || e.HasFiles {
		t.Fatalf("link enter %+v", e)
	}
	if s := nextSent(t, sent); s.l1 != 3 {
		t.Errorf("link status %+v", s)
	}
	if e := nextDrag(t, w); e.Kind != ptypes.DragLeave {
		t.Fatalf("leave %+v", e)
	}
}

func TestChooseTypes(t *testing.T) {
	d := dndState{a: testXdndAtoms}
	d.chooseTypes([]uint32{testXdndAtoms.textPlain, 305, testXdndAtoms.textUTF8}, 305)
	if d.text != testXdndAtoms.textUTF8 || d.uriList != 0 || d.files {
		t.Errorf("%+v", d)
	}
	d = dndState{a: testXdndAtoms}
	d.chooseTypes([]uint32{0, testXdndAtoms.uriList}, 305)
	if !d.files || d.text != 0 {
		t.Errorf("%+v", d)
	}
	if got := clipBytes("aé", 2); got != "a" {
		t.Errorf("clipBytes %q", got)
	}
}
