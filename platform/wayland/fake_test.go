//go:build linux

package wayland

// An in-process fake Wayland compositor for tests. It decodes every
// client request with the request signatures below (so it doubles as a
// wire-format conformance check of the client's encoder), keeps a little
// state (objects, shm pools, surfaces) and lets tests send arbitrary
// events.

import (
	"fmt"
	"image"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

type reqSig struct {
	name     string
	sig      string
	newIface string // interface of an 'n' argument ("" = from bind's string arg)
}

var requestSigs = map[string][]reqSig{
	"wl_display":    {{"sync", "n", "wl_callback"}, {"get_registry", "n", "wl_registry"}},
	"wl_registry":   {{"bind", "usun", ""}},
	"wl_compositor": {{"create_surface", "n", "wl_surface"}, {"create_region", "n", "wl_region"}},
	"wl_surface": {{"destroy", "", ""}, {"attach", "?oii", ""}, {"damage", "iiii", ""}, {"frame", "n", "wl_callback"},
		{"set_opaque_region", "?o", ""}, {"set_input_region", "?o", ""}, {"commit", "", ""},
		{"set_buffer_transform", "i", ""}, {"set_buffer_scale", "i", ""}, {"damage_buffer", "iiii", ""}, {"offset", "ii", ""}},
	"wl_region":   {{"destroy", "", ""}, {"add", "iiii", ""}, {"subtract", "iiii", ""}},
	"wl_shm":      {{"create_pool", "nhi", "wl_shm_pool"}, {"release", "", ""}},
	"wl_shm_pool": {{"create_buffer", "niiiiu", "wl_buffer"}, {"destroy", "", ""}, {"resize", "i", ""}},
	"wl_buffer":   {{"destroy", "", ""}},
	"wl_seat":     {{"get_pointer", "n", "wl_pointer"}, {"get_keyboard", "n", "wl_keyboard"}, {"get_touch", "n", "wl_touch"}, {"release", "", ""}},
	"wl_pointer":  {{"set_cursor", "u?oii", ""}, {"release", "", ""}},
	"wl_keyboard": {{"release", "", ""}},
	"wl_output":   {{"release", "", ""}},
	"wl_callback": {},
	"xdg_wm_base": {{"destroy", "", ""}, {"create_positioner", "n", "xdg_positioner"}, {"get_xdg_surface", "no", "xdg_surface"}, {"pong", "u", ""}},
	"xdg_surface": {{"destroy", "", ""}, {"get_toplevel", "n", "xdg_toplevel"}, {"get_popup", "n?oo", "xdg_popup"}, {"set_window_geometry", "iiii", ""}, {"ack_configure", "u", ""}},
	"xdg_toplevel": {{"destroy", "", ""}, {"set_parent", "?o", ""}, {"set_title", "s", ""}, {"set_app_id", "s", ""},
		{"show_window_menu", "ouii", ""}, {"move", "ou", ""}, {"resize", "ouu", ""}, {"set_max_size", "ii", ""},
		{"set_min_size", "ii", ""}, {"set_maximized", "", ""}, {"unset_maximized", "", ""},
		{"set_fullscreen", "?o", ""}, {"unset_fullscreen", "", ""}, {"set_minimized", "", ""}},
	"wl_data_device_manager":         {{"create_data_source", "n", "wl_data_source"}, {"get_data_device", "no", "wl_data_device"}},
	"wl_data_source":                 {{"offer", "s", ""}, {"destroy", "", ""}, {"set_actions", "u", ""}},
	"wl_data_offer":                  {{"accept", "u?s", ""}, {"receive", "sh", ""}, {"destroy", "", ""}, {"finish", "", ""}, {"set_actions", "uu", ""}},
	"wl_data_device":                 {{"start_drag", "?oo?ou", ""}, {"set_selection", "?ou", ""}, {"release", "", ""}},
	"zxdg_decoration_manager_v1":     {{"destroy", "", ""}, {"get_toplevel_decoration", "no", "zxdg_toplevel_decoration_v1"}},
	"zxdg_toplevel_decoration_v1":    {{"destroy", "", ""}, {"set_mode", "u", ""}, {"unset_mode", "", ""}},
	"wp_viewporter":                  {{"destroy", "", ""}, {"get_viewport", "no", "wp_viewport"}},
	"wp_viewport":                    {{"destroy", "", ""}, {"set_source", "ffff", ""}, {"set_destination", "ii", ""}},
	"wp_fractional_scale_manager_v1": {{"destroy", "", ""}, {"get_fractional_scale", "no", "wp_fractional_scale_v1"}},
	"wp_fractional_scale_v1":         {{"destroy", "", ""}},
	"wp_cursor_shape_manager_v1":     {{"destroy", "", ""}, {"get_pointer", "no", "wp_cursor_shape_device_v1"}, {"get_tablet_tool_v2", "no", "wp_cursor_shape_device_v1"}},
	"wp_cursor_shape_device_v1":      {{"destroy", "", ""}, {"set_shape", "uu", ""}},
	"zwp_primary_selection_device_manager_v1": {{"create_source", "n", "zwp_primary_selection_source_v1"},
		{"get_device", "no", "zwp_primary_selection_device_v1"}, {"destroy", "", ""}},
	"zwp_primary_selection_device_v1": {{"set_selection", "?ou", ""}, {"destroy", "", ""}},
	"zwp_primary_selection_offer_v1":  {{"receive", "sh", ""}, {"destroy", "", ""}},
	"zwp_primary_selection_source_v1": {{"offer", "s", ""}, {"destroy", "", ""}},
}

// destructor requests (the server answers with delete_id).
var destructors = map[string]bool{"destroy": true, "release": true}

type fakeGlobal struct {
	name    uint32
	iface   string
	version uint32
}

type fakeReq struct {
	obj   uint32
	iface string
	name  string
	args  []arg
}

type fakePool struct {
	data []byte
}

type fakeBuffer struct {
	pool              *fakePool
	off, w, h, stride int
	format            uint32
}

type fakeServer struct {
	t    testing.TB
	path string
	ln   *net.UnixListener

	mu      sync.Mutex
	uc      *net.UnixConn
	objs    map[uint32]string
	pools   map[uint32]*fakePool
	buffers map[uint32]*fakeBuffer
	globals []fakeGlobal
	serial  uint32

	// Behaviour knobs.
	configW, configH int
	configStates     []uint32
	holdFrames       bool
	keymap           []byte
	onRequest        func(r fakeReq) bool // return true to suppress the default handling

	// Observed state.
	attached    map[uint32]uint32 // surface -> buffer
	committed   map[uint32]uint32 // surface -> buffer at last commit
	frames      map[uint32][]uint32
	snapshots   chan *image.RGBA
	reqs        chan fakeReq
	maxClientID uint32
	nextSrvID   uint32
	clipSrc     uint32
	primSrc     uint32
	toplevel    uint32
	xdgSurf     uint32
	surface     uint32
	configured  bool
	done        chan struct{}
}

func defaultGlobals() []fakeGlobal {
	return []fakeGlobal{
		{1, "wl_compositor", 6}, {2, "wl_shm", 1}, {3, "xdg_wm_base", 6}, {4, "wl_seat", 8},
		{5, "wl_output", 4}, {6, "wl_data_device_manager", 3}, {7, "zxdg_decoration_manager_v1", 1},
		{8, "zwp_primary_selection_device_manager_v1", 1},
	}
}

func newFakeServer(t testing.TB, globals []fakeGlobal) *fakeServer {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "wayland-fake")
	// Linux sun_path is capped at 108 bytes; long test names or TMPDIRs
	// overflow it, so fall back to a short directory name when needed.
	if len(path) >= 100 {
		shortDir, err := os.MkdirTemp("", "wl-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { os.RemoveAll(shortDir) })
		path = filepath.Join(shortDir, "s")
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if globals == nil {
		globals = defaultGlobals()
	}
	s := &fakeServer{t: t, path: path, ln: ln, objs: map[uint32]string{1: "wl_display"},
		pools: map[uint32]*fakePool{}, buffers: map[uint32]*fakeBuffer{}, globals: globals,
		configW: 0, configH: 0, attached: map[uint32]uint32{}, committed: map[uint32]uint32{},
		frames: map[uint32][]uint32{}, snapshots: make(chan *image.RGBA, 64),
		reqs: make(chan fakeReq, 4096), maxClientID: 1, nextSrvID: serverIDBase, done: make(chan struct{})}
	t.Cleanup(s.close)
	go s.serve()
	return s
}

func (s *fakeServer) close() {
	s.ln.Close()
	s.mu.Lock()
	if s.uc != nil {
		s.uc.Close()
	}
	s.mu.Unlock()
	<-s.done
	s.mu.Lock()
	for _, p := range s.pools {
		syscall.Munmap(p.data)
	}
	s.pools = map[uint32]*fakePool{}
	s.mu.Unlock()
}

func (s *fakeServer) serve() {
	defer close(s.done)
	uc, err := s.ln.AcceptUnix()
	if err != nil {
		return
	}
	defer uc.Close()
	s.mu.Lock()
	s.uc = uc
	s.mu.Unlock()
	var fds fdQueue
	defer fds.closeAll()
	buf := make([]byte, 0, 64<<10)
	oob := make([]byte, syscall.CmsgSpace(28*4))
	for {
		for len(buf) >= headerSize {
			h, err := parseHeader(buf)
			if err != nil {
				s.t.Errorf("fake server: %v", err)
				return
			}
			if len(buf) < h.size {
				break
			}
			if err := s.handle(h, buf[headerSize:h.size], &fds); err != nil {
				s.t.Errorf("fake server: %v", err)
				return
			}
			buf = buf[:copy(buf, buf[h.size:])]
		}
		if cap(buf)-len(buf) < maxMessageSize {
			nb := make([]byte, len(buf), 2*cap(buf))
			copy(nb, buf)
			buf = nb
		}
		n, oobn, _, _, err := uc.ReadMsgUnix(buf[len(buf):cap(buf)], oob)
		if oobn > 0 {
			msgs, _ := syscall.ParseSocketControlMessage(oob[:oobn])
			for i := range msgs {
				if f, err := syscall.ParseUnixRights(&msgs[i]); err == nil {
					fds.push(f)
				}
			}
		}
		if err != nil || n == 0 {
			return
		}
		buf = buf[:len(buf)+n]
	}
}

// send writes an event; fds are passed with SCM_RIGHTS.
func (s *fakeServer) send(m *msg) {
	b, err := m.finish()
	if err != nil {
		s.t.Errorf("fake server: %v", err)
		return
	}
	s.mu.Lock()
	uc := s.uc
	s.mu.Unlock()
	if uc == nil {
		return
	}
	var oob []byte
	if len(m.fds) > 0 {
		oob = syscall.UnixRights(m.fds...)
	}
	uc.WriteMsgUnix(b, oob, nil)
}

// sendRaw writes raw bytes (for hostile-input tests).
func (s *fakeServer) sendRaw(b []byte, fds ...int) {
	s.mu.Lock()
	uc := s.uc
	s.mu.Unlock()
	var oob []byte
	if len(fds) > 0 {
		oob = syscall.UnixRights(fds...)
	}
	uc.WriteMsgUnix(b, oob, nil)
}

func (s *fakeServer) nextSerial() uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.serial++
	return s.serial
}

func (s *fakeServer) newServerObject(iface string) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	id := s.nextSrvID
	s.nextSrvID++
	s.objs[id] = iface
	return id
}

// object returns the id of the first live object of an interface.
func (s *fakeServer) object(iface string) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	var best uint32
	for id, n := range s.objs {
		if n == iface && (best == 0 || id < best) {
			best = id
		}
	}
	return best
}

func (s *fakeServer) postError(obj, code uint32, msg string) {
	s.send(newMsg(1, 0).u32(obj).u32(code).str(msg))
}

func (s *fakeServer) handle(h header, body []byte, fds *fdQueue) error {
	s.mu.Lock()
	iface, ok := s.objs[h.obj]
	s.mu.Unlock()
	if !ok {
		msg := fmt.Sprintf("invalid object %d", h.obj)
		s.postError(1, 0, msg)
		return fmt.Errorf("request on unknown object %d", h.obj)
	}
	sigs := requestSigs[iface]
	if int(h.opcode) >= len(sigs) {
		msg := fmt.Sprintf("invalid method %d on %s@%d", h.opcode, iface, h.obj)
		s.postError(1, 1, msg)
		return fmt.Errorf("unknown request %d on %s", h.opcode, iface)
	}
	rs := sigs[h.opcode]
	args, err := decodeArgs(body, rs.sig, fds)
	if err != nil {
		return fmt.Errorf("%s.%s: %w", iface, rs.name, err)
	}
	r := fakeReq{obj: h.obj, iface: iface, name: rs.name, args: args}
	// Validate object arguments and register new objects, matching
	// libwayland-server's wl_map_insert_at and closure lookup rules.
	for i, ch := range stripNullable(rs.sig) {
		switch ch {
		case 'o':
			if args[i].null {
				continue
			}
			s.mu.Lock()
			_, exists := s.objs[args[i].u]
			s.mu.Unlock()
			if !exists {
				closeArgFDs(args)
				msg := fmt.Sprintf("invalid object %d", args[i].u)
				s.postError(1, 0, msg)
				return fmt.Errorf("%s.%s: unknown object arg %d", iface, rs.name, args[i].u)
			}
		case 'n':
			ni := rs.newIface
			if ni == "" {
				ni = args[1].s // bind
			}
			id := args[i].u
			s.mu.Lock()
			if id == 0 || id >= serverIDBase {
				s.mu.Unlock()
				closeArgFDs(args)
				s.postError(1, 0, fmt.Sprintf("invalid new id %d", id))
				return fmt.Errorf("client created invalid id %d", id)
			}
			if _, dup := s.objs[id]; dup {
				s.mu.Unlock()
				closeArgFDs(args)
				s.postError(1, 0, fmt.Sprintf("invalid new id %d", id))
				return fmt.Errorf("client reused live id %d", id)
			}
			if id > s.maxClientID+1 {
				maxID := s.maxClientID
				s.mu.Unlock()
				closeArgFDs(args)
				s.postError(1, 0, fmt.Sprintf("invalid new id %d (max %d)", id, maxID))
				return fmt.Errorf("client skipped id %d (max %d)", id, maxID)
			}
			if id == s.maxClientID+1 {
				s.maxClientID = id
			}
			s.objs[id] = ni
			s.mu.Unlock()
		}
	}
	select {
	case s.reqs <- r:
	default:
	}
	s.mu.Lock()
	onReq := s.onRequest
	s.mu.Unlock()
	if onReq != nil && onReq(r) {
		closeArgFDs(args)
		return nil
	}
	s.defaultHandle(r)
	closeArgFDs(args)
	return nil
}

func (s *fakeServer) deleteID(id uint32) {
	s.mu.Lock()
	delete(s.objs, id)
	s.mu.Unlock()
	if id < serverIDBase {
		s.send(newMsg(1, 1).u32(id))
	}
}

func (s *fakeServer) defaultHandle(r fakeReq) {
	a := r.args
	switch r.iface + "." + r.name {
	case "wl_display.sync":
		s.send(newMsg(a[0].u, 0).u32(0))
		s.deleteID(a[0].u)
	case "wl_display.get_registry":
		for _, g := range s.globals {
			s.send(newMsg(a[0].u, 0).u32(g.name).str(g.iface).u32(g.version))
		}
	case "wl_registry.bind":
		id := a[3].u
		switch a[1].s {
		case "wl_seat":
			s.send(newMsg(id, 0).u32(seatCapPointer | seatCapKeyboard))
			s.send(newMsg(id, 1).str("seat0"))
		case "wl_output":
			s.send(newMsg(id, 0).i32(0).i32(0).i32(300).i32(200).i32(0).str("Fake").str("Monitor").i32(0))
			s.send(newMsg(id, 1).u32(3).i32(1920).i32(1080).i32(60000))
			s.send(newMsg(id, 3).i32(1))
			s.send(newMsg(id, 2))
		case "wl_shm":
			s.send(newMsg(id, 0).u32(0))
			s.send(newMsg(id, 0).u32(1))
		}
	case "wl_seat.get_keyboard":
		s.mu.Lock()
		km := s.keymap
		s.mu.Unlock()
		if km != nil {
			fd := memfdWith(s.t, km)
			s.send(newMsg(a[0].u, 0).u32(keymapFormatXKBV1).fd(fd).u32(uint32(len(km))))
			syscall.Close(fd)
		}
		s.send(newMsg(a[0].u, 5).i32(30).i32(200))
	case "wl_shm.create_pool":
		size := int(a[2].i())
		data, err := syscall.Mmap(a[1].fd, 0, size, syscall.PROT_READ, syscall.MAP_SHARED)
		if err != nil {
			s.t.Errorf("fake server mmap: %v", err)
			return
		}
		s.mu.Lock()
		s.pools[a[0].u] = &fakePool{data: data}
		s.mu.Unlock()
	case "wl_shm_pool.create_buffer":
		s.mu.Lock()
		s.buffers[a[0].u] = &fakeBuffer{pool: s.pools[r.obj], off: int(a[1].i()), w: int(a[2].i()), h: int(a[3].i()),
			stride: int(a[4].i()), format: a[5].u}
		s.mu.Unlock()
	case "xdg_wm_base.get_xdg_surface":
		s.mu.Lock()
		s.xdgSurf, s.surface = a[0].u, a[1].u
		s.mu.Unlock()
	case "xdg_surface.get_toplevel":
		s.mu.Lock()
		s.toplevel = a[0].u
		s.mu.Unlock()
	case "wl_surface.attach":
		s.mu.Lock()
		if a[0].null {
			s.attached[r.obj] = 0
		} else {
			s.attached[r.obj] = a[0].u
		}
		s.mu.Unlock()
	case "wl_surface.frame":
		s.mu.Lock()
		s.frames[r.obj] = append(s.frames[r.obj], a[0].u)
		s.mu.Unlock()
	case "wl_surface.commit":
		s.commit(r.obj)
	case "wl_data_device.set_selection":
		var next uint32
		if !a[0].null {
			next = a[0].u
		}
		s.mu.Lock()
		prev := s.clipSrc
		s.clipSrc = next
		_, prevAlive := s.objs[prev]
		s.mu.Unlock()
		if prev != 0 && prev != next && prevAlive {
			s.send(newMsg(prev, 2)) // wl_data_source.cancelled
		}
	case "zwp_primary_selection_device_v1.set_selection":
		var next uint32
		if !a[0].null {
			next = a[0].u
		}
		s.mu.Lock()
		prev := s.primSrc
		s.primSrc = next
		_, prevAlive := s.objs[prev]
		s.mu.Unlock()
		if prev != 0 && prev != next && prevAlive {
			s.send(newMsg(prev, 1)) // zwp_primary_selection_source_v1.cancelled
		}
	}
	if destructors[r.name] {
		s.mu.Lock()
		delete(s.buffers, r.obj)
		if s.clipSrc == r.obj {
			s.clipSrc = 0
		}
		if s.primSrc == r.obj {
			s.primSrc = 0
		}
		if p := s.pools[r.obj]; p != nil {
			// The mapping stays valid for buffers created from the pool.
			_ = p
		}
		s.mu.Unlock()
		s.deleteID(r.obj)
	}
}

func (s *fakeServer) commit(surf uint32) {
	s.mu.Lock()
	first := surf == s.surface && !s.configured
	if first {
		s.configured = true
	}
	buf, hasBuf := s.attached[surf]
	delete(s.attached, surf)
	prev := s.committed[surf]
	var snap *image.RGBA
	if hasBuf {
		s.committed[surf] = buf
		if b := s.buffers[buf]; b != nil && b.pool != nil && surf == s.surface {
			snap = b.snapshot()
		}
	}
	frames := s.frames[surf]
	if !s.holdFrames {
		delete(s.frames, surf)
	} else {
		frames = nil
	}
	tl, xs := s.toplevel, s.xdgSurf
	cw, ch, st := s.configW, s.configH, s.configStates
	s.mu.Unlock()
	if first {
		s.configure(tl, xs, cw, ch, st)
	}
	if hasBuf && prev != 0 && prev != buf {
		s.send(newMsg(prev, 0)) // wl_buffer.release
	}
	if snap != nil {
		select {
		case s.snapshots <- snap:
		default:
		}
	}
	for _, cb := range frames {
		s.send(newMsg(cb, 0).u32(uint32(time.Now().UnixMilli())))
		s.deleteID(cb)
	}
}

func (s *fakeServer) releaseFrames() {
	s.mu.Lock()
	var cbs []uint32
	for surf, f := range s.frames {
		cbs = append(cbs, f...)
		delete(s.frames, surf)
	}
	s.mu.Unlock()
	for _, cb := range cbs {
		s.send(newMsg(cb, 0).u32(0))
		s.deleteID(cb)
	}
}

func (s *fakeServer) configure(tl, xs uint32, w, h int, states []uint32) {
	var st []byte
	for _, v := range states {
		st = ne.AppendUint32(st, v)
	}
	s.send(newMsg(tl, 0).i32(int32(w)).i32(int32(h)).array(st))
	s.send(newMsg(xs, 0).u32(s.nextSerial()))
}

func (b *fakeBuffer) snapshot() *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, b.w, b.h))
	if b.off < 0 || b.stride < b.w*4 || b.off+b.stride*b.h > len(b.pool.data) {
		return img
	}
	for y := 0; y < b.h; y++ {
		for x := 0; x < b.w; x++ {
			p := b.pool.data[b.off+y*b.stride+x*4:]
			o := img.PixOffset(x, y)
			img.Pix[o], img.Pix[o+1], img.Pix[o+2], img.Pix[o+3] = p[2], p[1], p[0], 0xff
		}
	}
	return img
}

// waitReq waits for a request matching iface.name.
func (s *fakeServer) waitReq(t *testing.T, what string, pred func(fakeReq) bool) fakeReq {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case r := <-s.reqs:
			if r.iface+"."+r.name == what && (pred == nil || pred(r)) {
				return r
			}
		case <-deadline:
			t.Fatalf("timeout waiting for request %s", what)
			return fakeReq{}
		}
	}
}

// memfdWith returns an fd holding data.
func memfdWith(t testing.TB, data []byte) int {
	fd, err := createAnonFile(max(len(data), 1))
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(fd), "memfd")
	if _, err := f.WriteAt(data, 0); err != nil {
		t.Fatal(err)
	}
	nfd, err := syscall.Dup(fd)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	return nfd
}

// readAllFD reads an fd to EOF with a timeout.
func readAllFD(t testing.TB, fd int) []byte {
	b, err := readFD(fd, 64<<20, 5*time.Second)
	if err != nil {
		t.Errorf("readAllFD: %v", err)
	}
	return b
}

var _ = io.EOF

func (s *fakeServer) locked(p *uint32) uint32 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return *p
}
func (s *fakeServer) tl() uint32   { return s.locked(&s.toplevel) }
func (s *fakeServer) xs() uint32   { return s.locked(&s.xdgSurf) }
func (s *fakeServer) surf() uint32 { return s.locked(&s.surface) }

func (s *fakeServer) setOnRequest(f func(fakeReq) bool) {
	s.mu.Lock()
	s.onRequest = f
	s.mu.Unlock()
}

func (s *fakeServer) setKeymap(b []byte) {
	s.mu.Lock()
	s.keymap = b
	s.mu.Unlock()
}

func (s *fakeServer) keymapBytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.keymap
}
