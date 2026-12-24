//go:build linux

package wayland

import (
	"fmt"
	"syscall"
	"testing"

	"browser/platform/internal/ptypes"
)

func dragEvent(kind ptypes.DragKind) func(ptypes.Event) bool {
	return func(e ptypes.Event) bool { d, ok := e.(ptypes.DragEvent); return ok && d.Kind == kind }
}

func TestFakeDragDrop(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 50, 50)
	s.waitReq(t, "wl_data_device_manager.get_data_device", nil)
	dev := s.object("wl_data_device")

	// A drag from a file manager: data_offer, its types, enter.
	offer := s.newServerObject("wl_data_offer")
	s.send(newMsg(dev, 0).u32(offer))
	s.send(newMsg(offer, 0).str("text/uri-list"))
	s.send(newMsg(offer, 0).str("text/plain;charset=utf-8"))
	s.send(newMsg(dev, 1).u32(s.nextSerial()).u32(s.surf()).fixed(10).fixed(20).u32(offer))
	e := waitEvent(t, win, "enter", dragEvent(ptypes.DragEnter)).(ptypes.DragEvent)
	if e.X != 10 || e.Y != 20 || !e.HasFiles {
		t.Fatalf("enter %+v", e)
	}
	s.waitReq(t, "wl_data_offer.accept", func(r fakeReq) bool { return r.obj == offer && r.args[1].s == "text/uri-list" })
	s.waitReq(t, "wl_data_offer.set_actions", func(r fakeReq) bool { return r.args[0].u == 1 && r.args[1].u == 1 })
	s.send(newMsg(offer, 2).u32(1)) // action: copy
	s.send(newMsg(dev, 3).u32(0).fixed(15).fixed(25))
	if e := waitEvent(t, win, "over", dragEvent(ptypes.DragOver)).(ptypes.DragEvent); e.X != 15 || e.Y != 25 {
		t.Fatalf("over %+v", e)
	}
	s.setOnRequest(func(r fakeReq) bool {
		if r.iface == "wl_data_offer" && r.name == "receive" {
			fd := r.args[1].fd
			r.args[1].fd = -1
			go func() {
				syscall.Write(fd, []byte("file:///home/me/notes%20v2.txt\r\nhttps://example.org/\r\n"))
				syscall.Close(fd)
			}()
			return true
		}
		return false
	})
	s.send(newMsg(dev, 4)) // drop
	s.send(newMsg(dev, 2)) // leave, as compositors send after a drop
	e = waitEvent(t, win, "drop", dragEvent(ptypes.DragDrop)).(ptypes.DragEvent)
	if !e.HasFiles || fmt.Sprint(e.Files) != "[/home/me/notes v2.txt]" || fmt.Sprint(e.URIs) != "[https://example.org/]" || e.X != 15 {
		t.Fatalf("drop %+v", e)
	}
	s.waitReq(t, "wl_data_offer.finish", func(r fakeReq) bool { return r.obj == offer })
	s.waitReq(t, "wl_data_offer.destroy", func(r fakeReq) bool { return r.obj == offer })

	// A drag with nothing usable is refused and leaves without a drop.
	offer2 := s.newServerObject("wl_data_offer")
	s.send(newMsg(dev, 0).u32(offer2))
	s.send(newMsg(offer2, 0).str("application/x-secret"))
	s.send(newMsg(dev, 1).u32(s.nextSerial()).u32(s.surf()).fixed(1).fixed(1).u32(offer2))
	if e := waitEvent(t, win, "enter2", dragEvent(ptypes.DragEnter)).(ptypes.DragEvent); e.HasFiles {
		t.Fatalf("enter2 %+v", e)
	}
	s.waitReq(t, "wl_data_offer.accept", func(r fakeReq) bool { return r.obj == offer2 && r.args[1].null })
	s.send(newMsg(dev, 4))
	waitEvent(t, win, "leave2", dragEvent(ptypes.DragLeave))
	s.waitReq(t, "wl_data_offer.destroy", func(r fakeReq) bool { return r.obj == offer2 })

	// An enter on another surface is declined.
	offer3 := s.newServerObject("wl_data_offer")
	s.send(newMsg(dev, 0).u32(offer3))
	s.send(newMsg(offer3, 0).str("text/uri-list"))
	s.send(newMsg(dev, 1).u32(s.nextSerial()).u32(dev).fixed(1).fixed(1).u32(offer3))
	s.waitReq(t, "wl_data_offer.destroy", func(r fakeReq) bool { return r.obj == offer3 })
}
