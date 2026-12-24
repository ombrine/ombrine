//go:build linux

package wayland

import (
	"errors"
	"image"
	"sync"
	"testing"
)

func init() {
	requestSigs["xdg_toplevel_icon_manager_v1"] = []reqSig{{"destroy", "", ""},
		{"create_icon", "n", "xdg_toplevel_icon_v1"}, {"set_icon", "o?o", ""}}
	requestSigs["xdg_toplevel_icon_v1"] = []reqSig{{"destroy", "", ""}, {"set_name", "s", ""}, {"add_buffer", "oi", ""}}
}

type iconLog struct {
	mu      sync.Mutex
	names   []string
	sizes   []int
	formats []uint32
	pixels  map[int][]byte // size -> raw ARGB8888 bytes
	order   []string       // request names, icon-related plus commits
}

func (l *iconLog) hook(s *fakeServer) func(fakeReq) bool {
	return func(r fakeReq) bool {
		l.mu.Lock()
		defer l.mu.Unlock()
		switch r.iface + "." + r.name {
		case "xdg_toplevel_icon_v1.set_name":
			l.names = append(l.names, r.args[0].s)
		case "xdg_toplevel_icon_v1.add_buffer":
			s.mu.Lock()
			b := s.buffers[r.args[0].u]
			if b != nil && b.pool != nil && b.off >= 0 && b.off+b.stride*b.h <= len(b.pool.data) {
				l.sizes = append(l.sizes, b.w)
				l.formats = append(l.formats, b.format)
				l.pixels[b.w] = append([]byte(nil), b.pool.data[b.off:b.off+b.stride*b.h]...)
			}
			s.mu.Unlock()
			if r.args[1].i() != 1 {
				l.names = append(l.names, "bad scale")
			}
		}
		l.order = append(l.order, r.iface+"."+r.name)
		return false
	}
}

func (l *iconLog) reset() {
	l.mu.Lock()
	l.names, l.sizes, l.formats, l.order = nil, nil, nil, nil
	l.pixels = map[int][]byte{}
	l.mu.Unlock()
}

// The window gets the logo through xdg-toplevel-icon-v1 before its first
// commit: the theme name (app id) and one ARGB8888 buffer per size.
func TestToplevelIcon(t *testing.T) {
	s := newFakeServer(t, append(defaultGlobals(), fakeGlobal{20, "xdg_toplevel_icon_manager_v1", 1}))
	log := &iconLog{}
	log.reset()
	s.setOnRequest(log.hook(s))
	win := openFake(t, s, 64, 48)
	r := s.waitReq(t, "xdg_toplevel_icon_manager_v1.set_icon", nil)
	if r.args[0].u != s.tl() || r.args[1].null {
		t.Fatalf("set_icon args %+v", r.args)
	}
	s.waitReq(t, "wl_surface.commit", nil)
	log.mu.Lock()
	if len(log.names) != 1 || log.names[0] != AppID {
		t.Errorf("icon names %q, want [%q]", log.names, AppID)
	}
	if len(log.sizes) != len(defaultIconSizes) {
		t.Fatalf("buffer sizes %v, want %v", log.sizes, defaultIconSizes)
	}
	for i, n := range defaultIconSizes {
		if log.sizes[i] != n || log.formats[i] != shmFormatARGB8888 {
			t.Errorf("buffer %d: %d px format %d", i, log.sizes[i], log.formats[i])
		}
		px := log.pixels[n]
		corner, disc := px[0:4], px[4*((n/8)*n+n/2):]
		if corner[3] != 0 || disc[0] != 0x40 || disc[1] != 0x2b || disc[2] != 0x10 || disc[3] != 0xff {
			t.Errorf("%d px: corner %v, disc BGRA %v (want the Ink disc)", n, corner, disc[:4])
		}
	}
	// set_icon comes before the toplevel's first commit, and the icon
	// object and its buffers are destroyed after it
	setAt, commitAt, destroyAt := -1, -1, -1
	for i, name := range log.order {
		switch {
		case name == "xdg_toplevel_icon_manager_v1.set_icon" && setAt < 0:
			setAt = i
		case name == "wl_surface.commit" && commitAt < 0:
			commitAt = i
		case name == "xdg_toplevel_icon_v1.destroy" && destroyAt < 0:
			destroyAt = i
		}
	}
	if setAt < 0 || commitAt < setAt || destroyAt < setAt {
		t.Errorf("request order: set_icon %d, first commit %d, icon destroy %d", setAt, commitAt, destroyAt)
	}
	log.mu.Unlock()

	// SetIcon (tab favicons): 16, 32 and 48 px, no theme name
	log.reset()
	src := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for i := range src.Pix {
		src.Pix[i] = []byte{0xff, 0, 0, 0x80}[i%4]
	}
	if err := win.SetIcon(src); err != nil {
		t.Fatal(err)
	}
	s.waitReq(t, "xdg_toplevel_icon_manager_v1.set_icon", nil)
	log.mu.Lock()
	if len(log.names) != 0 || len(log.sizes) != 3 || log.sizes[0] != 16 || log.sizes[2] != 48 {
		t.Errorf("SetIcon: names %q sizes %v", log.names, log.sizes)
	}
	if p := log.pixels[32]; len(p) < 4 || p[2] < 0x7e || p[2] > 0x81 || p[3] != 0x80 || p[0] != 0 {
		t.Errorf("SetIcon pixel BGRA %v, want premultiplied half red", p[:4])
	}
	log.mu.Unlock()
	if err := win.SetIcon(image.NewRGBA(image.Rect(0, 0, 5000, 1))); err == nil {
		t.Error("oversized icon accepted")
	}
	if err := win.SetIcon(nil); err == nil {
		t.Error("nil icon accepted")
	}
}

// Without the protocol the window opens as before and SetIcon reports
// that the compositor cannot take an icon.
func TestToplevelIconUnsupported(t *testing.T) {
	s := newFakeServer(t, nil)
	win := openFake(t, s, 32, 32)
	s.waitReq(t, "wl_surface.commit", nil)
	if err := win.SetIcon(image.NewRGBA(image.Rect(0, 0, 16, 16))); !errors.Is(err, errNoIconProtocol) {
		t.Errorf("SetIcon without the protocol: %v", err)
	}
}
