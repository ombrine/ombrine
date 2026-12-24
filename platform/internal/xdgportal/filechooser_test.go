//go:build unix

package xdgportal

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
	"browser/platform/internal/ptypes"
)

func chooserConn(t *testing.T, bus *dbustest.Bus) *dbus.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := dbus.Dial(ctx, bus.Addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// fakeChooser serves org.freedesktop.portal.FileChooser on bus. answer
// returns the Response code and results of a call; nil answer never
// responds.
type fakeChooser struct {
	mu      sync.Mutex
	version uint32
	calls   []*dbus.Message
	answer  func(m *dbus.Message) (uint32, map[string]dbus.Variant)
	closed  int
}

func (f *fakeChooser) install(bus *dbustest.Bus) {
	bus.Handle("org.freedesktop.DBus.Properties", "Get", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		v := f.version
		f.mu.Unlock()
		if name, _ := m.Body[1].(string); name == "version" && v != 0 {
			p.Reply(m, "v", dbus.MakeVariant(v))
			return
		}
		p.ReplyError(m, "org.freedesktop.DBus.Error.UnknownProperty", "no")
	})
	h := func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		f.calls = append(f.calls, m)
		answer := f.answer
		f.mu.Unlock()
		tok := token(m, 2)
		if answer == nil {
			p.Reply(m, "o", dbus.ObjectPath(requestPath+senderPath(p.Name)+"/"+tok))
			return
		}
		code, res := answer(m)
		respond(p, m, tok, code, res)
	}
	bus.Handle(fileChooserIf, "OpenFile", h)
	bus.Handle(fileChooserIf, "SaveFile", h)
	bus.Handle(requestIf, "Close", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		f.closed++
		f.mu.Unlock()
		p.Reply(m, "")
	})
}

func uris(list ...string) map[string]dbus.Variant {
	return map[string]dbus.Variant{"uris": {Sig: "as", Value: list}}
}

func TestFileChooserOpen(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeChooser{version: 4, answer: func(*dbus.Message) (uint32, map[string]dbus.Variant) {
		return 0, uris("file:///home/me/a%20b.png", "https://evil.example/x", "file:///tmp/c.jpg")
	}}
	f.install(bus)
	c := chooserConn(t, bus)
	paths, err := OpenFile(context.Background(), c, "x11:1a00004", ptypes.OpenFileOptions{
		Multiple: true, Dir: "/home/me",
		Filters: []ptypes.FileFilter{{Name: "Images", Patterns: []string{"*.png", "*.JPG"}, MIME: []string{"image/webp"}}},
	})
	if err != nil || fmt.Sprint(paths) != "[/home/me/a b.png /tmp/c.jpg]" {
		t.Fatalf("paths %q err %v", paths, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	m := f.calls[0]
	if m.Signature != "ssa{sv}" || m.Body[0] != "x11:1a00004" || m.Body[1] != "Open Files" {
		t.Fatalf("call %v %v", m.Signature, m.Body[:2])
	}
	opts := variantMap(m.Body[2])
	if b, _ := unwrap(opts["multiple"]).(bool); !b {
		t.Error("multiple not set")
	}
	if b, _ := unwrap(opts["modal"]).(bool); !b {
		t.Error("modal not set")
	}
	if cf, _ := unwrap(opts["current_folder"]).([]byte); string(cf) != "/home/me\x00" {
		t.Errorf("current_folder %q", cf)
	}
	fs := fmt.Sprint(unwrap(opts["filters"]))
	for _, want := range []string{"Images", "*.[pP][nN][gG]", "*.[jJ][pP][gG]", "image/webp", "All files"} {
		if !strings.Contains(fs, want) {
			t.Errorf("filters %s lack %q", fs, want)
		}
	}
	if cur := fmt.Sprint(unwrap(opts["current_filter"])); !strings.Contains(cur, "Images") {
		t.Errorf("current_filter %s", cur)
	}
}

func TestFileChooserSingleAndSave(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeChooser{answer: func(m *dbus.Message) (uint32, map[string]dbus.Variant) {
		return 0, uris("file:///one", "file:///two")
	}}
	f.install(bus)
	c := chooserConn(t, bus)
	paths, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{})
	if err != nil || fmt.Sprint(paths) != "[/one]" {
		t.Fatalf("single: %q %v", paths, err)
	}
	p, err := SaveFile(context.Background(), c, "", ptypes.SaveFileOptions{Dir: "/home/me/Downloads", Name: "../report.pdf",
		Filters: []ptypes.FileFilter{{Name: "PDF", Patterns: []string{"*.pdf"}}}})
	if err != nil || p != "/one" {
		t.Fatalf("save: %q %v", p, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	opts := variantMap(f.calls[1].Body[2])
	if s, _ := variantString(opts["current_name"]); s != "report.pdf" {
		t.Errorf("current_name %q", s)
	}
	if cf, _ := unwrap(opts["current_folder"]).([]byte); string(cf) != "/home/me/Downloads\x00" {
		t.Errorf("current_folder %q", cf)
	}
	// Version unknown: OpenFile sends no current_folder.
	if _, ok := variantMap(f.calls[0].Body[2])["current_folder"]; ok {
		t.Error("current_folder sent to an unknown version")
	}
}

func TestFileChooserCancelAndErrors(t *testing.T) {
	bus := dbustest.New(t)
	var mu sync.Mutex
	var code uint32 = 1
	var res map[string]dbus.Variant
	set := func(c uint32, r map[string]dbus.Variant) { mu.Lock(); code, res = c, r; mu.Unlock() }
	f := &fakeChooser{answer: func(*dbus.Message) (uint32, map[string]dbus.Variant) {
		mu.Lock()
		defer mu.Unlock()
		return code, res
	}}
	f.install(bus)
	c := chooserConn(t, bus)
	if p, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{}); p != nil || err != nil {
		t.Errorf("cancel: %q %v", p, err)
	}
	set(2, nil)
	if _, err := SaveFile(context.Background(), c, "", ptypes.SaveFileOptions{}); !errors.Is(err, ptypes.ErrNoFileDialog) {
		t.Errorf("response 2: %v", err)
	}
	// Hostile results: wrong types, non-file URIs, a huge list.
	set(0, map[string]dbus.Variant{"uris": dbus.MakeVariant(uint32(7))})
	if p, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{Multiple: true}); p != nil || err != nil {
		t.Errorf("wrong type: %q %v", p, err)
	}
	big := make([]string, 5000)
	for i := range big {
		big[i] = fmt.Sprintf("file:///f%d", i)
	}
	big[0] = "http://x/"
	set(0, uris(big...))
	p, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{Multiple: true})
	if err != nil || len(p) != ptypes.MaxDragFiles || p[0] != "/f1" {
		t.Errorf("big: %d %v", len(p), err)
	}
	// Folder choice needs version 3.
	f.mu.Lock()
	f.version = 2
	f.mu.Unlock()
	if _, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{Directory: true}); !errors.Is(err, ptypes.ErrNoFileDialog) {
		t.Errorf("directory on v2: %v", err)
	}
}

func TestFileChooserNoPortal(t *testing.T) {
	bus := dbustest.New(t) // nothing handles FileChooser
	c := chooserConn(t, bus)
	if _, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{}); !errors.Is(err, ptypes.ErrNoFileDialog) {
		t.Errorf("no portal: %v", err)
	}
}

func TestFileChooserMalformedResponse(t *testing.T) {
	bus := dbustest.New(t)
	bus.Handle(fileChooserIf, "OpenFile", func(p *dbustest.Peer, m *dbus.Message) {
		h := dbus.ObjectPath(requestPath + senderPath(p.Name) + "/" + token(m, 2))
		p.Reply(m, "o", h)
		p.Signal("", h, requestIf, "Response", "s", "nope")
	})
	c := chooserConn(t, bus)
	if _, err := OpenFile(context.Background(), c, "", ptypes.OpenFileOptions{}); !errors.Is(err, ptypes.ErrNoFileDialog) {
		t.Errorf("malformed: %v", err)
	}
}

// The wait for the user is unbounded, but ends with ctx (closing the
// request) or with the connection.
func TestFileChooserWaitEnds(t *testing.T) {
	bus := dbustest.New(t)
	f := &fakeChooser{}
	f.install(bus)
	c := chooserConn(t, bus)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if _, err := OpenFile(ctx, c, "", ptypes.OpenFileOptions{}); !errors.Is(err, ptypes.ErrNoFileDialog) {
		t.Errorf("ctx: %v", err)
	}
	f.mu.Lock()
	if f.closed != 1 {
		t.Errorf("request closed %d times", f.closed)
	}
	f.mu.Unlock()

	c2 := chooserConn(t, bus)
	done := make(chan error, 1)
	go func() {
		_, err := SaveFile(context.Background(), c2, "", ptypes.SaveFileOptions{})
		done <- err
	}()
	time.Sleep(100 * time.Millisecond)
	c2.Close()
	select {
	case err := <-done:
		if !errors.Is(err, ptypes.ErrNoFileDialog) {
			t.Errorf("closed conn: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("SaveFile did not end with the connection")
	}
}

func TestCaseFold(t *testing.T) {
	for in, want := range map[string]string{"*.png": "*.[pP][nN][gG]", "*": "*", "*.[ch]": "*.[ch]", "*.tar.gz": "*.[tT][aA][rR].[gG][zZ]"} {
		if got := caseFold(in); got != want {
			t.Errorf("%q: %q want %q", in, got, want)
		}
	}
}
