package v4l2

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseUevent(t *testing.T) {
	msg := "add@/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/video4linux/video0\x00ACTION=add\x00" +
		"DEVPATH=/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0/video4linux/video0\x00SUBSYSTEM=video4linux\x00" +
		"DEVNAME=video0\x00SEQNUM=4242\x00MAJOR=81\x00MINOR=0\x00"
	u, ok := parseUevent([]byte(msg))
	if !ok || u.action != "add" || u.subsystem != "video4linux" || u.devname != "video0" || !u.relevant() {
		t.Fatalf("%+v %v", u, ok)
	}
	for _, bad := range []string{"", "libudev\x00\xfe\xed", "noat\x00SUBSYSTEM=video4linux", "@x", strings.Repeat("a", maxUevent+1)} {
		if _, ok := parseUevent([]byte(bad)); ok {
			t.Errorf("accepted %q", bad[:min(len(bad), 20)])
		}
	}
	usb, _ := parseUevent([]byte("add@/devices/usb1/1-2\x00ACTION=add\x00SUBSYSTEM=usb\x00"))
	if usb.relevant() {
		t.Error("usb event relevant")
	}
}

// manualAfter records scheduled callbacks; the test runs them.
type manualAfter struct {
	mu  sync.Mutex
	fns []func()
}

func (m *manualAfter) after(_ time.Duration, f func()) {
	m.mu.Lock()
	m.fns = append(m.fns, f)
	m.mu.Unlock()
}

func (m *manualAfter) run() int {
	m.mu.Lock()
	fns := m.fns
	m.fns = nil
	m.mu.Unlock()
	for _, f := range fns {
		f()
	}
	return len(fns)
}

func TestWatchCoalesce(t *testing.T) {
	e := fakeEnv(hostLayout)
	ma := &manualAfter{}
	e.after = ma.after
	triggers := make(chan func(), 1)
	stopped := make(chan struct{})
	e.watchSrc = func(stop <-chan struct{}, trigger func()) {
		triggers <- trigger
		<-stop
		close(stopped)
	}
	var mu sync.Mutex
	calls := map[string]int{}
	c1 := e.watch(func() { mu.Lock(); calls["a"]++; mu.Unlock() })
	c2 := e.watch(func() { mu.Lock(); calls["b"]++; mu.Unlock() })
	trig := <-triggers
	for i := 0; i < 10; i++ {
		trig()
	}
	if n := ma.run(); n != 1 {
		t.Fatalf("%d timers for a burst", n)
	}
	if calls["a"] != 1 || calls["b"] != 1 {
		t.Fatalf("calls %v", calls)
	}
	trig()
	c1()
	c1()
	ma.run()
	if calls["a"] != 1 || calls["b"] != 2 {
		t.Fatalf("after cancel: %v", calls)
	}
	c2()
	select {
	case <-stopped:
	case <-time.After(10 * time.Second):
		t.Fatal("source not stopped after the last cancel")
	}
	// A new watcher restarts the source.
	c3 := e.watch(func() {})
	<-triggers
	c3()
}

func TestPollSource(t *testing.T) {
	lists := make(chan []string, 4)
	lists <- []string{"video0"}
	lists <- []string{"video0"}
	lists <- []string{"video0", "video1"}
	fired := make(chan struct{}, 4)
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		var last []string
		pollSource(func() []string {
			select {
			case last = <-lists:
			case <-stop:
			}
			return last
		}, time.Millisecond, stop, func() { fired <- struct{}{} })
		close(done)
	}()
	select {
	case <-fired:
	case <-time.After(10 * time.Second):
		t.Fatal("no trigger on change")
	}
	close(stop)
	<-done
	if len(fired) != 0 {
		t.Error("triggered without a change")
	}
}
