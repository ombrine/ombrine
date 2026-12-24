package pipewire

import (
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"browser/internal/brand"
	"browser/platform/internal/ptypes"
)

// The protocol state machine of one consumer connection: a client-node
// with one video input port, as libpipewire's remote-node.c does it for
// an exported pw_stream (MIT). It is transport-agnostic: the OS side
// (sockets, mmap, eventfds) is behind sysIface so that tests and fuzzers
// can drive it with fakes.

// sysIface is what the state machine needs from the OS.
type sysIface interface {
	send(id, opcode uint32, payload []byte, fds []int) error
	// mmap maps size bytes of fd at offset (any alignment); sealed
	// reports that the file cannot shrink (no SIGBUS possible).
	mmap(fd int, offset int64, size int, write bool) (*mapping, error)
	closeFd(fd int)
	signal(fd int) // write 1 to an eventfd
	now() uint64   // CLOCK_MONOTONIC ns
}

type mapping struct {
	mem     shm
	sealed  bool
	release func()
}

func (m *mapping) free() {
	if m != nil && m.release != nil {
		m.release()
		m.release = nil
	}
}

type memBlock struct {
	fd    int
	typ   uint32
	flags uint32
}

type bufData struct {
	typ     uint32
	mem     shm // the data memory (maxsize bytes), read-only
	sealed  bool
	chunk   int // offset of the spa_chunk in the buffer region
	maxsize int
	m       *mapping // owned mapping (nil for MemPtr data inside the region)
}

type buffer struct {
	region  *mapping
	cropOff int // offset of the VideoCrop meta in the region (-1: none)
	hdrOff  int // offset of the Header meta (-1: none)
	datas   []bufData
}

func (b *buffer) free() {
	for i := range b.datas {
		b.datas[i].m.free()
	}
	b.region.free()
}

type mix struct {
	id      uint32
	io      ioArea
	ioMap   *mapping
	buffers []*buffer
}

func (x *mix) clearBuffers() {
	for _, b := range x.buffers {
		b.free()
	}
	x.buffers = nil
}

type globalInfo struct {
	typ   string
	class string
	name  string
	desc  string
}

const (
	maxGlobals = 4096
	// AnyNode as Consume's node id lets the session manager pick the
	// default video source.
	AnyNode = idInvalid
)

// client is one consumer connection's protocol state.
type client struct {
	sys    sysIface
	nodeID uint32
	want   ptypes.VideoFormat
	props  map[string]string
	list   bool // only list the registry, do not create a node

	seq      uint32
	syncSeq  uint32
	synced   bool
	boundID  uint32
	globals  map[uint32]globalInfo
	mems     map[uint32]*memBlock
	act      activation
	actMap   *mapping
	readFd   int
	writeFd  int
	targets  map[uint32]*target
	tmaps    map[uint32]*mapping
	posMap   *mapping
	mixes    map[uint32]*mix
	format   *videoFormat
	formatO  *Object
	started  bool
	linkSent bool
	linked   bool // a format was negotiated at least once
	gen      int  // bumped when the format changes
	err      error
	errMsg   string
}

func newClient(sys sysIface, nodeID uint32, want ptypes.VideoFormat, props map[string]string) *client {
	return &client{
		sys: sys, nodeID: nodeID, want: want, props: props,
		boundID: idInvalid, readFd: -1, writeFd: -1,
		globals: map[uint32]globalInfo{}, mems: map[uint32]*memBlock{},
		targets: map[uint32]*target{}, tmaps: map[uint32]*mapping{},
		mixes: map[uint32]*mix{},
	}
}

func (c *client) fail(err error, msg string) {
	if c.err == nil {
		c.err = err
		c.errMsg = msg
	}
}

func (c *client) send(id, op uint32, p []byte) {
	if err := c.sys.send(id, op, p, nil); err != nil {
		c.fail(ptypes.ErrDeviceLost, "send: "+err.Error())
	}
}

// nodeProps are the client-node's properties: a video capture stream
// that the session manager links to the target node.
func (c *client) nodeProps() map[string]string {
	p := map[string]string{
		"media.type":          "Video",
		"media.category":      "Capture",
		"media.class":         "Stream/Input/Video",
		"media.name":          "capture",
		"node.name":           brand.ID,
		"node.description":    brand.Name + " capture",
		"application.name":    brand.Name,
		"node.want-driver":    "true",
		"node.autoconnect":    "true",
		"node.dont-reconnect": "true",
		"stream.is-live":      "true",
	}
	if c.nodeID != AnyNode {
		id := strconv.FormatUint(uint64(c.nodeID), 10)
		p["target.object"] = id
		p["node.target"] = id
	}
	for k, v := range c.props {
		p[k] = v
	}
	return p
}

// start sends the opening sequence.
func (c *client) start() {
	c.send(idCore, coreHello, msgHello())
	c.send(idClient, clientUpdateProperties, msgUpdateProperties(map[string]string{
		"application.name": brand.Name,
	}))
	c.send(idCore, coreGetRegistry, msgGetRegistry(idRegistry))
	if !c.list {
		c.send(idCore, coreCreateObject, msgCreateObject("client-node", typeInterfaceClientNode,
			versionClientNode, c.nodeProps(), idClientNode))
		c.send(idClientNode, cnUpdate, msgNodeUpdate(c.nodeProps()))
		c.sendPortUpdate()
	}
	c.seq++
	c.syncSeq = c.seq
	c.send(idCore, coreSync, msgSync(idCore, c.syncSeq))
}

func (c *client) portParams() []any {
	p := enumFormats(c.want)
	if c.formatO != nil {
		p = append(p, *c.formatO)
	}
	return append(p, bufferParams()...)
}

func (c *client) sendPortUpdate() {
	c.send(idClientNode, cnPortUpdate, msgPortUpdate(c.portParams(), map[string]string{
		"port.name": "input_0", "format.dsp": "", "port.group": "stream.0",
	}))
}

// requestLink creates a link from the target node (or the first video
// source) to our node with the link factory: the fallback when no
// session manager links the stream.
func (c *client) requestLink() bool {
	if c.linkSent || c.boundID == idInvalid || c.list {
		return false
	}
	out := c.nodeID
	if out == AnyNode {
		if src := c.sources(); len(src) > 0 {
			out = src[0].ID
		} else {
			return false
		}
	}
	c.linkSent = true
	c.send(idCore, coreCreateObject, msgCreateObject("link-factory", typeInterfaceLink, versionLink,
		map[string]string{
			"link.output.node": strconv.FormatUint(uint64(out), 10),
			"link.input.node":  strconv.FormatUint(uint64(c.boundID), 10),
			"object.linger":    "false",
		}, idLink))
	return true
}

// Source describes a video source node of the remote.
type Source struct {
	ID          uint32
	Name        string
	Description string
	Class       string
}

// sources lists the video source nodes seen in the registry, by id.
func (c *client) sources() []Source {
	var out []Source
	for id, g := range c.globals {
		if g.typ == typeInterfaceNode && strings.HasPrefix(g.class, "Video/Source") {
			out = append(out, Source{ID: id, Name: ptypes.TruncateLabel(g.name),
				Description: ptypes.TruncateLabel(g.desc), Class: ptypes.TruncateLabel(g.class)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

// handle processes one message. Unused fds of the message are closed.
func (c *client) handle(m *message) {
	defer func() {
		for i, fd := range m.Fds {
			if fd >= 0 {
				c.sys.closeFd(fd)
				m.Fds[i] = -1
			}
		}
	}()
	if c.err != nil {
		return
	}
	a, err := parseArgs(m)
	if err != nil {
		c.fail(ptypes.ErrDeviceLost, fmt.Sprintf("message %d.%d: %v", m.ID, m.Opcode, err))
		return
	}
	switch m.ID {
	case idCore:
		err = c.coreEvent(m, a)
	case idRegistry:
		err = c.registryEvent(m, a)
	case idClientNode:
		err = c.nodeEvent(m, a)
	}
	if err != nil {
		c.fail(ptypes.ErrDeviceLost, fmt.Sprintf("message %d.%d: %v", m.ID, m.Opcode, err))
	}
}

func (c *client) coreEvent(m *message, a *args) error {
	switch m.Opcode {
	case evCorePing:
		id, err := a.uint()
		if err != nil {
			return err
		}
		seq, err := a.uint()
		if err != nil {
			return err
		}
		c.send(idCore, corePong, msgPong(id, seq))
	case evCoreDone:
		id, err := a.uint()
		if err != nil {
			return err
		}
		seq, err := a.uint()
		if err != nil {
			return err
		}
		if id == idCore && seq == c.syncSeq {
			c.synced = true
			if !c.list && c.nodeID != AnyNode {
				if _, ok := c.globals[c.nodeID]; !ok {
					c.fail(ptypes.ErrDeviceNotFound, "node not in the registry")
				}
			}
		}
	case evCoreError:
		id, err := a.uint()
		if err != nil {
			return err
		}
		a.int() // seq
		res, _ := a.int()
		msg, _ := a.str()
		msg = ptypes.TruncateLabel(msg)
		switch id {
		case idLink:
			// The fallback link failed; keep waiting for a session manager.
		case idClientNode, idCore, idClient, idRegistry:
			e := ptypes.ErrNoCapture
			if res == -1 || res == -13 { // EPERM, EACCES
				e = ptypes.ErrCaptureDenied
			}
			if c.linked {
				e = ptypes.ErrDeviceLost
			}
			c.fail(e, fmt.Sprintf("server error on object %d: %d %s", id, res, msg))
		}
	case evCoreRemoveID:
		id, err := a.uint()
		if err != nil {
			return err
		}
		if id == idClientNode {
			c.fail(ptypes.ErrDeviceLost, "node destroyed by the server")
		}
	case evCoreBoundID, evCoreBoundProps:
		id, err := a.uint()
		if err != nil {
			return err
		}
		g, err := a.uint()
		if err != nil {
			return err
		}
		if id == idClientNode {
			c.boundID = g
		}
	case evCoreAddMem:
		id, err := a.uint()
		if err != nil {
			return err
		}
		typ, err := a.id()
		if err != nil {
			return err
		}
		fd, err := a.fd()
		if err != nil {
			return err
		}
		flags, _ := a.uint()
		if old := c.mems[id]; old != nil {
			c.sys.closeFd(old.fd)
			delete(c.mems, id)
		}
		if fd < 0 {
			return nil
		}
		if len(c.mems) >= maxMemBlock {
			c.sys.closeFd(fd)
			return protoErr("too many memory blocks")
		}
		c.mems[id] = &memBlock{fd: fd, typ: typ, flags: flags}
	case evCoreRemoveMem:
		id, err := a.uint()
		if err != nil {
			return err
		}
		if old := c.mems[id]; old != nil {
			c.sys.closeFd(old.fd)
			delete(c.mems, id)
		}
	}
	return nil
}

func (c *client) registryEvent(m *message, a *args) error {
	switch m.Opcode {
	case evRegistryGlobal:
		id, err := a.uint()
		if err != nil {
			return err
		}
		a.int() // permissions
		typ, err := a.str()
		if err != nil {
			return err
		}
		a.int() // version
		props, err := a.dictStruct()
		if err != nil {
			return err
		}
		if _, ok := c.globals[id]; !ok && len(c.globals) >= maxGlobals {
			return nil
		}
		c.globals[id] = globalInfo{typ: clip(typ, 128), class: clip(props["media.class"], 128),
			name: clip(props["node.name"], 512), desc: clip(props["node.description"], 512)}
	case evRegistryGlobalRemove:
		id, err := a.uint()
		if err != nil {
			return err
		}
		delete(c.globals, id)
		if !c.list && (id == c.nodeID || (id == c.boundID && c.boundID != idInvalid)) {
			c.fail(ptypes.ErrDeviceLost, "node removed")
		}
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (c *client) nodeEvent(m *message, a *args) error {
	switch m.Opcode {
	case evCNTransport:
		rfd, err := a.fd()
		if err != nil {
			return err
		}
		wfd, err := a.fd()
		if err != nil {
			c.closeFds(rfd)
			return err
		}
		memid, err1 := a.uint()
		off, err2 := a.uint()
		size, err3 := a.uint()
		if err := errors.Join(err1, err2, err3); err != nil || rfd < 0 || wfd < 0 {
			c.closeFds(rfd, wfd)
			return protoErr("bad transport")
		}
		if !validActivationSize(int(size)) {
			c.closeFds(rfd, wfd)
			c.fail(ptypes.ErrNoCapture, fmt.Sprintf("activation record of %d bytes (layout mismatch)", size))
			return nil
		}
		mp, err := c.mapMem(memid, off, size, true)
		if err != nil {
			c.closeFds(rfd, wfd)
			return err
		}
		c.dropTransport()
		c.actMap, c.act = mp, activation{mp.mem}
		c.readFd, c.writeFd = rfd, wfd
		if c.act.serverVersion() >= activationVersion1 {
			c.act.m.store32(actClientVersion, activationVersion1)
		}
		c.send(idClientNode, cnSetActive, msgSetActive(true))
	case evCNSetParam, evCNEvent, evCNAddPort, evCNRemovePort:
		// Node params and events are not used by a capture stream.
	case evCNCommand:
		o, err := a.object()
		if err != nil {
			return err
		}
		if o == nil || o.Type != commandNode {
			return nil
		}
		c.command(o.ID)
	case evCNPortSetParam:
		dir, err := a.uint()
		if err != nil {
			return err
		}
		port, _ := a.uint()
		id, err := a.id()
		if err != nil {
			return err
		}
		a.int() // flags
		o, err := a.object()
		if err != nil {
			return err
		}
		if dir != 0 || port != 0 || id != paramFormat {
			return nil
		}
		for _, x := range c.mixes {
			x.clearBuffers()
		}
		if o == nil {
			c.format, c.formatO = nil, nil
			c.gen++
			c.sendPortUpdate()
			return nil
		}
		f, ok := parseFormat(o)
		if !ok {
			c.fail(ptypes.ErrCaptureFormat, "unsupported format from the server")
			return nil
		}
		c.format, c.formatO = &f, o
		c.formatO.ID = paramFormat
		c.linked = true
		c.gen++
		c.sendPortUpdate()
	case evCNPortUseBuffers:
		return c.useBuffers(a)
	case evCNPortSetIO:
		dir, err := a.uint()
		if err != nil {
			return err
		}
		port, _ := a.uint()
		mixID, err := a.uint()
		if err != nil {
			return err
		}
		id, err := a.id()
		if err != nil {
			return err
		}
		memid, err1 := a.uint()
		off, err2 := a.uint()
		size, err3 := a.uint()
		if err := errors.Join(err1, err2, err3); err != nil {
			return err
		}
		if dir != 0 || port != 0 || id != ioBuffers {
			return nil
		}
		x := c.mix(mixID)
		if x == nil {
			return protoErr("too many port mixes")
		}
		x.ioMap.free()
		x.ioMap, x.io = nil, ioArea{}
		if memid == idInvalid {
			return nil
		}
		if size < ioBuffersSize {
			return protoErr("io area of %d bytes", size)
		}
		mp, err := c.mapMem(memid, off, ioBuffersSize, true)
		if err != nil {
			return err
		}
		x.ioMap, x.io = mp, ioArea{mp.mem}
	case evCNSetIO:
		id, err := a.id()
		if err != nil {
			return err
		}
		memid, err1 := a.uint()
		off, err2 := a.uint()
		size, err3 := a.uint()
		if err := errors.Join(err1, err2, err3); err != nil {
			return err
		}
		if id != ioPosition {
			return nil
		}
		c.posMap.free()
		c.posMap = nil
		if memid == idInvalid {
			return nil
		}
		if size < positionMinSize {
			return protoErr("position area of %d bytes", size)
		}
		mp, err := c.mapMem(memid, off, positionMinSize, false)
		if err != nil {
			return err
		}
		c.posMap = mp
		if c.act.m != nil && c.act.serverVersion() >= activationVersion1 {
			c.act.m.store32(actActiveDriverID, mp.mem.load32(positionClockID))
		}
	case evCNSetActivation:
		node, err := a.uint()
		if err != nil {
			return err
		}
		fd, err := a.fd()
		if err != nil {
			return err
		}
		memid, err1 := a.uint()
		off, err2 := a.uint()
		size, err3 := a.uint()
		if err := errors.Join(err1, err2, err3); err != nil {
			c.closeFds(fd)
			return err
		}
		c.removeTarget(node)
		if memid == idInvalid {
			c.closeFds(fd)
			return nil
		}
		if fd < 0 || !validActivationSize(int(size)) || len(c.targets) >= maxTargets {
			c.closeFds(fd)
			return protoErr("bad activation for node %d", node)
		}
		mp, err := c.mapMem(memid, off, size, true)
		if err != nil {
			c.closeFds(fd)
			return err
		}
		c.targets[node] = &target{id: node, act: activation{mp.mem}, fd: fd}
		c.tmaps[node] = mp
	case evCNPortSetMixInfo:
		dir, err := a.uint()
		if err != nil {
			return err
		}
		port, _ := a.uint()
		mixID, err := a.uint()
		if err != nil {
			return err
		}
		peer, err := a.uint()
		if err != nil {
			return err
		}
		if dir != 0 || port != 0 {
			return nil
		}
		if peer == idInvalid {
			if x := c.mixes[mixID]; x != nil {
				x.clearBuffers()
				x.ioMap.free()
				delete(c.mixes, mixID)
			}
			return nil
		}
		if c.mix(mixID) == nil {
			return protoErr("too many port mixes")
		}
	}
	return nil
}

func (c *client) closeFds(fds ...int) {
	for _, fd := range fds {
		if fd >= 0 {
			c.sys.closeFd(fd)
		}
	}
}

// mix returns (creating) the port mix id; nil beyond maxMixes.
func (c *client) mix(id uint32) *mix {
	if x := c.mixes[id]; x != nil {
		return x
	}
	if len(c.mixes) >= maxMixes {
		return nil
	}
	x := &mix{id: id}
	c.mixes[id] = x
	return x
}

func (c *client) removeTarget(node uint32) {
	if t := c.targets[node]; t != nil {
		c.sys.closeFd(t.fd)
		delete(c.targets, node)
	}
	if mp := c.tmaps[node]; mp != nil {
		mp.free()
		delete(c.tmaps, node)
	}
}

func (c *client) dropTransport() {
	c.actMap.free()
	c.actMap, c.act = nil, activation{}
	c.closeFds(c.readFd, c.writeFd)
	c.readFd, c.writeFd = -1, -1
}

// mapMem maps size bytes at off of memory block memid.
func (c *client) mapMem(memid, off, size uint32, write bool) (*mapping, error) {
	b := c.mems[memid]
	if b == nil {
		return nil, protoErr("unknown memory block %d", memid)
	}
	if b.typ != dataMemFd {
		return nil, protoErr("memory block %d has type %d", memid, b.typ)
	}
	if size == 0 || size > maxMapping {
		return nil, protoErr("mapping of %d bytes", size)
	}
	return c.sys.mmap(b.fd, int64(off), int(size), write)
}

// maxMapping bounds one mapping (a 8192x8192 32-bit frame is 256 MiB).
const maxMapping = 288 << 20

func (c *client) command(id uint32) {
	switch id {
	case commandStart:
		c.started = true
		if c.act.m != nil {
			c.act.m.store32(actStatus, statusFinished)
		}
	case commandPause, commandSuspend:
		c.started = false
		c.deactivate()
	}
}

// deactivate marks the node inactive; when it was scheduled but had not
// finished, the targets are triggered so that the graph goes on.
func (c *client) deactivate() {
	if c.act.m == nil {
		return
	}
	old := c.act.m.swap32(actStatus, statusInactive)
	if old == statusTriggered || old == statusAwake {
		c.triggerTargets(c.sys.now())
	}
}

func (c *client) triggerTargets(nsec uint64) {
	ids := make([]uint32, 0, len(c.targets))
	for id := range c.targets {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		t := c.targets[id]
		if t.trigger(nsec) {
			c.sys.signal(t.fd)
		}
	}
}

// useBuffers handles PortUseBuffers: map each buffer's meta/chunk region
// and its data planes.
func (c *client) useBuffers(a *args) error {
	dir, err := a.uint()
	if err != nil {
		return err
	}
	port, _ := a.uint()
	mixID, err := a.uint()
	if err != nil {
		return err
	}
	a.int() // flags
	n, err := a.int()
	if err != nil {
		return err
	}
	if dir != 0 || port != 0 {
		return nil
	}
	if n < 0 || n > maxBuffers {
		return protoErr("%d buffers", n)
	}
	x := c.mix(mixID)
	if x == nil {
		return protoErr("too many port mixes")
	}
	x.clearBuffers()
	bufs := make([]*buffer, 0, n)
	fail := func(err error) error {
		for _, b := range bufs {
			b.free()
		}
		return err
	}
	for i := int32(0); i < n; i++ {
		b, err := c.parseBuffer(a)
		if err != nil {
			return fail(err)
		}
		bufs = append(bufs, b)
	}
	x.buffers = bufs
	return nil
}

func (c *client) parseBuffer(a *args) (*buffer, error) {
	memid, err1 := a.uint()
	off, err2 := a.uint()
	size, err3 := a.uint()
	nmetas, err4 := a.int()
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return nil, err
	}
	if nmetas < 0 || nmetas > maxMetas {
		return nil, protoErr("%d metas", nmetas)
	}
	b := &buffer{cropOff: -1, hdrOff: -1}
	pos := 0
	for j := int32(0); j < nmetas; j++ {
		typ, err1 := a.id()
		msize, err2 := a.uint()
		if err := errors.Join(err1, err2); err != nil {
			return nil, err
		}
		if msize > 1<<20 {
			return nil, protoErr("meta of %d bytes", msize)
		}
		switch {
		case typ == metaVideoCrop && msize >= metaRegionSize:
			b.cropOff = pos
		case typ == metaHeader && msize >= metaHeaderSize:
			b.hdrOff = pos
		}
		pos += pad8(int(msize))
	}
	ndatas, err := a.int()
	if err != nil {
		return nil, err
	}
	if ndatas < 0 || ndatas > maxDatas {
		return nil, protoErr("%d datas", ndatas)
	}
	chunks := pos
	if uint64(chunks)+uint64(ndatas)*chunkSize > uint64(size) {
		return nil, protoErr("buffer region of %d bytes too small", size)
	}
	type rawData struct{ typ, id, flags, mapoff, maxsize uint32 }
	raws := make([]rawData, 0, ndatas)
	for j := int32(0); j < ndatas; j++ {
		var r rawData
		var e [5]error
		r.typ, e[0] = a.id()
		r.id, e[1] = a.uint()
		r.flags, e[2] = a.uint()
		r.mapoff, e[3] = a.uint()
		r.maxsize, e[4] = a.uint()
		if err := errors.Join(e[:]...); err != nil {
			return nil, err
		}
		raws = append(raws, r)
	}
	region, err := c.mapMem(memid, off, size, false)
	if err != nil {
		return nil, err
	}
	b.region = region
	for j, r := range raws {
		d := bufData{typ: r.typ, chunk: chunks + j*chunkSize, maxsize: int(r.maxsize)}
		switch r.typ {
		case dataMemPtr:
			// The data lives in the region, r.id bytes in.
			if !region.mem.ok(int(r.id), int(r.maxsize)) || r.maxsize == 0 {
				b.free()
				return nil, protoErr("MemPtr data outside its region")
			}
			d.mem = region.mem[r.id : r.id+r.maxsize]
			d.sealed = region.sealed
		case dataMemID:
			blk := c.mems[r.id]
			if blk == nil {
				b.free()
				return nil, protoErr("unknown data memory %d", r.id)
			}
			d.typ = blk.typ
			if blk.typ != dataMemFd {
				// DMA-BUF (or anything else): not mapped; frames from
				// this buffer are skipped.
				break
			}
			if r.maxsize == 0 || r.maxsize > maxMapping {
				b.free()
				return nil, protoErr("data of %d bytes", r.maxsize)
			}
			mp, err := c.sys.mmap(blk.fd, int64(r.mapoff), int(r.maxsize), false)
			if err != nil {
				b.free()
				return nil, err
			}
			d.m, d.mem, d.sealed = mp, mp.mem, mp.sealed
		default:
			// Unknown or unmappable data type: leave unmapped.
		}
		b.datas = append(b.datas, d)
	}
	return b, nil
}

// process runs one graph cycle after our eventfd fired: consume the
// buffer the producer queued on each mix, hand it to sink, recycle it
// and trigger the nodes that wait for us. sink may be nil (frames are
// then dropped but the graph keeps running).
func (c *client) process(sink func(*buffer)) {
	if c.act.m == nil {
		return
	}
	if !c.act.m.cas32(actStatus, statusTriggered, statusAwake) {
		return
	}
	nsec := c.sys.now()
	c.act.m.store64(actAwakeTime, nsec)
	ids := make([]uint32, 0, len(c.mixes))
	for id := range c.mixes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	delivered := false
	for _, id := range ids {
		x := c.mixes[id]
		if x.io.m == nil {
			continue
		}
		st, bid := x.io.status(), x.io.bufferID()
		switch {
		case st == statusHaveData && bid < uint32(len(x.buffers)):
			if !delivered && sink != nil && c.format != nil {
				delivered = true
				sink(x.buffers[bid])
			}
			x.io.set(statusNeedData, bid)
		case st != statusNeedData:
			x.io.set(statusNeedData, idInvalid)
		}
	}
	c.act.m.store32(actState0Status, statusNeedData)
	nsec = c.sys.now()
	awake := c.act.m.cas32(actStatus, statusAwake, statusFinished)
	c.act.m.store64(actFinishTime, nsec)
	if awake {
		c.triggerTargets(nsec)
	}
}

// close releases every mapping and fd.
func (c *client) close() {
	for _, x := range c.mixes {
		x.clearBuffers()
		x.ioMap.free()
	}
	c.mixes = map[uint32]*mix{}
	for id := range c.targets {
		c.removeTarget(id)
	}
	c.posMap.free()
	c.posMap = nil
	c.dropTransport()
	for id, b := range c.mems {
		c.sys.closeFd(b.fd)
		delete(c.mems, id)
	}
}
