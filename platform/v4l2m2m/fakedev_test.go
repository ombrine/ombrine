//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

// A simulated stateful V4L2 codec device. It reproduces the parts of the
// kernel's behaviour the client depends on (videobuf2 queue ownership,
// v4l2-mem2mem poll semantics, the dev-decoder.rst / dev-encoder.rst state
// machines: source change after the first header, LAST buffer and EPIPE on
// drain and resolution change, DEC/ENC_CMD_START/STOP, ERROR flags) and
// checks that the client follows the protocol (violations are counted).
// A fault function lets tests and the fuzzer corrupt any answer.
//
// Fake bitstream (decoder input), one sample per OUTPUT buffer:
//
//	'H' w16 h16          stream header only (resolution)
//	'K' w16 h16 v        header + key picture with pixel seed v
//	'P' v                inter picture
//	'E'                  undecodable picture (ERROR on CAPTURE and OUTPUT)
//	'M'                  metadata, no picture
//	(empty buffer)       legacy end-of-stream marker

import (
	"encoding/binary"
	"fmt"
	"syscall"
	"time"
	"unsafe"
)

type fakeMode int

const (
	fakeDecoder fakeMode = iota
	fakeEncoder
	fakeWebcam
	fakeStateless
)

type fakeBuf struct {
	planes  [][]byte
	owned   bool // owned by the driver (queued or done, not dequeued)
	done    bool
	used    []int
	flags   uint32
	ts      v4l2Timeval
	hdrDone bool // decoder: header part of a 'K' sample already handled
	hdrSent bool // encoder: separate header already emitted for this frame
}

type fakeQueue struct {
	typ       uint32
	bufs      []*fakeBuf
	pending   []int // queued, not processed (FIFO)
	doneList  []int
	streaming bool
	lastDQ    bool // LAST buffer dequeued: DQBUF returns EPIPE
	planeLen  []int
}

func (q *fakeQueue) ownedCount() int {
	n := 0
	for _, b := range q.bufs {
		if b.owned {
			n++
		}
	}
	return n
}

// popCapture takes the oldest queued CAPTURE buffer (-1 if none).
func (q *fakeQueue) pop() int {
	if len(q.pending) == 0 {
		return -1
	}
	i := q.pending[0]
	q.pending = q.pending[1:]
	return i
}

func (q *fakeQueue) finish(i int) {
	q.bufs[i].done = true
	q.doneList = append(q.doneList, i)
}

type fakeDev struct {
	mode         fakeMode
	mplane       bool
	driver, card string
	outFmts      []v4l2Fmtdesc
	capFmts      []v4l2Fmtdesc
	maxW, maxH   int

	coded        uint32 // coded format (OUTPUT for decoders, CAPTURE for encoders)
	raw          uint32 // raw format (CAPTURE for decoders, OUTPUT for encoders)
	rawW         int    // raw buffer size
	rawH         int
	visW         int // decoder: visible size
	visH         int
	visL         int
	visT         int
	colorspace   uint32
	ycbcrEnc     uint32
	quantization uint32
	xferFunc     uint32
	codedSize    int // coded buffer size
	encW         int // encoder: configured coded size
	encH         int

	q          [2]*fakeQueue // 0 OUTPUT, 1 CAPTURE
	subscribed bool
	events     []v4l2Event
	ctrls      map[uint32]int32
	minCap     int32
	minOut     int32

	// decoder state
	streamW, streamH int
	haveHeader       bool
	awaitCapture     bool // source change signalled, CAPTURE must be set up
	pendingLast      bool // next CAPTURE buffer becomes an empty LAST
	draining         bool
	stopped          bool
	noDecCmd         bool // driver without DECODER_CMD (legacy EOS)
	noCompose        bool

	// encoder state
	forceKey  bool
	frames    int
	separate  bool // emit SPS/PPS in their own buffer before key frames
	latency   int  // encoder holds this many frames before producing output
	noFlags   bool // never set KEYFRAME flags (bitstream detection path)
	encStopOK bool

	fault      func(site string, n int) int
	stuck      bool // every ioctl times out (simulated watchdog)
	stuckAfter int  // become stuck after this many ioctls (0 = never)
	dead       bool
	closed     bool
	ioctls     int
	maxIoctls  int
	maps       int
	unmaps     int
	violations []string
	opened     int
}

func (f *fakeDev) violate(format string, a ...any) {
	if len(f.violations) < 64 {
		f.violations = append(f.violations, fmt.Sprintf(format, a...))
	}
}

func (f *fakeDev) pick(site string, n int) int {
	if f.fault == nil || n <= 1 {
		return 0
	}
	v := f.fault(site, n)
	if v < 0 || v >= n {
		return 0
	}
	return v
}

func fmtd(fourccS string, compressed bool) v4l2Fmtdesc {
	d := v4l2Fmtdesc{Pixelformat: fourcc(fourccS)}
	if compressed {
		d.Flags = fmtFlagCompressed
	}
	copy(d.Description[:], fourccS)
	return d
}

// newFakeDecoder returns a decoder device for the coded format with the
// given CAPTURE raw formats (first = driver default).
func newFakeDecoder(mplane bool, coded string, raws ...string) *fakeDev {
	f := &fakeDev{mode: fakeDecoder, mplane: mplane, driver: "fake-dec", card: "Fake stateful decoder",
		maxW: 4096, maxH: 2304, minCap: 4, minOut: 2, ctrls: map[uint32]int32{}}
	for _, c := range []string{"H264", "VP80", "VP90", "HEVC", "AV01"} {
		f.outFmts = append(f.outFmts, fmtd(c, true))
	}
	if len(raws) == 0 {
		raws = []string{"NV12"}
	}
	for _, r := range raws {
		f.capFmts = append(f.capFmts, fmtd(r, false))
	}
	f.coded = fourcc(coded)
	f.raw = fourcc(raws[0])
	f.initQueues()
	return f
}

func newFakeEncoder(mplane bool, raws ...string) *fakeDev {
	f := &fakeDev{mode: fakeEncoder, mplane: mplane, driver: "fake-enc", card: "Fake stateful encoder",
		maxW: 1920, maxH: 1088, minCap: 1, minOut: 2, ctrls: map[uint32]int32{}, encStopOK: true}
	for _, c := range []string{"H264", "VP80", "HEVC"} {
		f.capFmts = append(f.capFmts, fmtd(c, true))
	}
	if len(raws) == 0 {
		raws = []string{"NV12", "YU12"}
	}
	for _, r := range raws {
		f.outFmts = append(f.outFmts, fmtd(r, false))
	}
	f.coded = pixH264
	f.raw = fourcc(raws[0])
	f.initQueues()
	return f
}

func (f *fakeDev) initQueues() {
	ot, ct := bufTypes(f.mplane)
	f.q[0] = &fakeQueue{typ: ot}
	f.q[1] = &fakeQueue{typ: ct}
}

func (f *fakeDev) backend(path string) backend {
	return backend{
		open: func(p string, _ time.Duration) (device, error) {
			if p != path {
				return nil, syscall.ENOENT
			}
			f.opened++
			f.closed = false
			return f, nil
		},
		list: func() []string { return []string{path} },
	}
}

// ---- device interface ----

func (f *fakeDev) close() error {
	if f.closed {
		f.violate("double close")
	}
	f.closed = true
	return nil
}

func (f *fakeDev) mmap(off uint32, length int) ([]byte, error) {
	qi, idx, p := int(off>>28), int(off>>8&0xfffff), int(off&0xff)
	if qi > 1 || idx >= len(f.q[qi].bufs) || p >= len(f.q[qi].bufs[idx].planes) {
		f.violate("mmap of unknown offset %#x", off)
		return nil, syscall.EINVAL
	}
	m := f.q[qi].bufs[idx].planes[p]
	if length > len(m) {
		return nil, syscall.EINVAL
	}
	switch f.pick("mmap", 6) {
	case 1:
		return nil, syscall.ENOMEM
	case 2:
		f.maps++
		return m[:length/2], nil
	}
	f.maps++
	return m[:length:length], nil
}

func (f *fakeDev) munmap(b []byte) error {
	f.unmaps++
	return nil
}

func (f *fakeDev) poll(events int16, timeout time.Duration) (int16, error) {
	if f.dead {
		return 0, errDead
	}
	f.process()
	switch f.pick("poll", 12) {
	case 1:
		return 0, nil
	case 2:
		return pollErr, nil
	case 3:
		return pollIn | pollOut | pollPri | pollErr, nil
	case 4:
		return pollNvl, nil
	case 5:
		return 0, syscall.EIO
	case 6:
		return pollHup, nil
	}
	var re int16
	if f.subscribed && len(f.events) > 0 {
		re |= pollPri
	}
	o, c := f.q[0], f.q[1]
	if len(o.doneList) > 0 {
		re |= pollOut
	}
	if len(c.doneList) > 0 || (c.streaming && c.lastDQ) {
		re |= pollIn
	}
	if (!o.streaming || o.ownedCount() == 0) && (!c.streaming || (c.ownedCount() == 0 && !c.lastDQ)) {
		re |= pollErr
	}
	return re & (events | pollErr | pollHup | pollNvl), nil
}

func (f *fakeDev) queueFor(typ uint32) (*fakeQueue, int, error) {
	for i, q := range f.q {
		if q.typ == typ {
			return q, i, nil
		}
	}
	return nil, 0, syscall.EINVAL
}

func (f *fakeDev) ioctl(req uintptr, arg unsafe.Pointer) error {
	if f.closed {
		f.violate("ioctl %#x after close", req)
		return syscall.EBADF
	}
	if f.dead {
		return errDead
	}
	f.ioctls++
	if f.stuck || (f.stuckAfter > 0 && f.ioctls > f.stuckAfter) {
		f.dead = true
		return errStuck
	}
	if f.maxIoctls > 0 && f.ioctls > f.maxIoctls {
		return syscall.EIO
	}
	switch f.pick("errno", 40) {
	case 1:
		return syscall.EIO
	case 2:
		return syscall.EINVAL
	case 3:
		return syscall.EBUSY
	case 4:
		f.dead = true
		return errStuck
	case 5:
		return syscall.EAGAIN
	}
	switch req {
	case vidiocQuerycap:
		return f.querycap((*v4l2Capability)(arg))
	case vidiocEnumFmt:
		return f.enumFmt((*v4l2Fmtdesc)(arg))
	case vidiocEnumFramesizes:
		return f.enumFramesizes((*v4l2Frmsizeenum)(arg))
	case vidiocGFmt:
		return f.gFmt((*v4l2Format)(arg))
	case vidiocSFmt:
		return f.sFmt((*v4l2Format)(arg))
	case vidiocReqbufs:
		return f.reqbufs((*v4l2Requestbuffers)(arg))
	case vidiocQuerybuf:
		return f.querybuf((*bufArg)(arg))
	case vidiocQbuf:
		return f.qbuf((*bufArg)(arg))
	case vidiocDqbuf:
		return f.dqbuf((*bufArg)(arg))
	case vidiocStreamon:
		return f.streamon(uint32(*(*int32)(arg)))
	case vidiocStreamoff:
		return f.streamoff(uint32(*(*int32)(arg)))
	case vidiocSubscribeEvent:
		s := (*v4l2EventSubscription)(arg)
		if s.Type != eventSourceChange && s.Type != eventEOS {
			return syscall.EINVAL
		}
		f.subscribed = true
		return nil
	case vidiocDqevent:
		return f.dqevent((*v4l2Event)(arg))
	case vidiocGSelection:
		return f.gSelection((*v4l2Selection)(arg))
	case vidiocSSelection:
		s := (*v4l2Selection)(arg)
		if f.mode != fakeEncoder || s.Type != bufTypeVideoOutput {
			return syscall.EINVAL
		}
		return nil
	case vidiocGCtrl:
		return f.gCtrl((*v4l2Control)(arg))
	case vidiocQueryctrl:
		return f.queryctrl((*v4l2Queryctrl)(arg))
	case vidiocSExtCtrls:
		return f.sExtCtrls((*v4l2ExtControls)(arg))
	case vidiocSParm:
		p := (*v4l2Streamparm)(arg)
		if p.Type != f.q[0].typ {
			f.violate("S_PARM on type %d", p.Type)
			return syscall.EINVAL
		}
		if tpf := p.output().Timeperframe; tpf.Numerator == 0 || tpf.Denominator == 0 {
			f.violate("S_PARM with %d/%d", tpf.Numerator, tpf.Denominator)
		}
		return nil
	case vidiocDecoderCmd, vidiocTryDecoderCmd:
		return f.decCmd((*v4l2DecoderCmd)(arg), req == vidiocTryDecoderCmd)
	case vidiocEncoderCmd:
		return f.encCmd((*v4l2EncoderCmd)(arg))
	}
	return syscall.ENOTTY
}

func (f *fakeDev) querycap(c *v4l2Capability) error {
	copy(c.Driver[:], f.driver)
	copy(c.Card[:], f.card)
	copy(c.BusInfo[:], "platform:fake")
	var dc uint32 = capStreaming
	switch f.mode {
	case fakeWebcam:
		dc |= capVideoCapture
	default:
		if f.mplane {
			dc |= capVideoM2MMplane
		} else {
			dc |= capVideoM2M
		}
	}
	c.DeviceCaps = dc
	c.Capabilities = dc | capDeviceCaps
	switch f.pick("querycap", 8) {
	case 1:
		c.DeviceCaps = capVideoCapture | capStreaming
	case 2:
		c.DeviceCaps = 0
	case 3:
		for i := range c.Driver {
			c.Driver[i] = 0xff
		}
		for i := range c.Card {
			c.Card[i] = 0xc3
		}
	case 4:
		c.Capabilities = dc // no DEVICE_CAPS flag
	case 5:
		c.DeviceCaps = capVideoM2MMplane | capVideoM2M | capStreaming
	}
	return nil
}

func (f *fakeDev) enumFmt(d *v4l2Fmtdesc) error {
	q, qi, err := f.queueFor(d.Type)
	if err != nil {
		return err
	}
	_ = q
	l := f.outFmts
	if qi == 1 {
		l = f.capFmts
	}
	switch f.pick("enumfmt", 10) {
	case 1: // endless list
		idx, typ := d.Index, d.Type
		*d = fmtd("H264", true)
		d.Index, d.Type = idx, typ
		return nil
	case 2:
		d.Pixelformat = 0xdeadbeef
		return nil
	}
	if int(d.Index) >= len(l) {
		return syscall.EINVAL
	}
	idx, typ := d.Index, d.Type
	*d = l[idx]
	d.Index, d.Type = idx, typ
	return nil
}

func (f *fakeDev) enumFramesizes(s *v4l2Frmsizeenum) error {
	if s.Index != 0 {
		return syscall.EINVAL
	}
	s.Type = frmsizeStepwise
	s.U = [6]uint32{16, uint32(f.maxW), 16, 16, uint32(f.maxH), 16}
	switch f.pick("framesizes", 6) {
	case 1:
		s.U[1], s.U[4] = 1<<31, 1<<31
	case 2:
		s.Type = frmsizeDiscrete
		s.U[0], s.U[1] = 0xffffffff, 3
	case 3:
		s.Type = 99
	}
	return nil
}

// rawPlanes describes a raw format buffer: luma stride and per memory
// plane sizes.
func rawPlanes(raw uint32, w, h int) (bpl int, sizes []int, chromaBpl []int, ok bool) {
	bpl = (w + 63) &^ 63
	ch := (h + 1) / 2
	switch raw {
	case pixNV12, pixNV21:
		return bpl, []int{bpl*h + bpl*ch}, []int{bpl}, true
	case pixYUV420, pixYVU420:
		return bpl, []int{bpl*h + 2*(bpl/2)*ch}, []int{bpl / 2, bpl / 2}, true
	case pixNV12M, pixNV21M:
		return bpl, []int{bpl * h, bpl * ch}, []int{bpl}, true
	case pixYUV420M, pixYVU420M:
		return bpl, []int{bpl * h, (bpl / 2) * ch, (bpl / 2) * ch}, []int{bpl / 2, bpl / 2}, true
	}
	return 0, nil, nil, false
}

func (f *fakeDev) fillRawFormat(fm *v4l2Format, raw uint32, w, h int) {
	bpl, sizes, cb, _ := rawPlanes(raw, w, h)
	if f.mplane {
		p := fm.pixMp()
		*p = v4l2PixFormatMplane{
			Width: uint32(w), Height: uint32(h), Pixelformat: raw, Field: fieldNone,
			Colorspace: f.colorspace, NumPlanes: uint8(len(sizes)),
			YcbcrEnc: uint8(f.ycbcrEnc), Quantization: uint8(f.quantization), XferFunc: uint8(f.xferFunc),
		}
		for i, s := range sizes {
			p.PlaneFmt[i].Sizeimage = uint32(s)
			p.PlaneFmt[i].Bytesperline = uint32(bpl)
			if i > 0 {
				p.PlaneFmt[i].Bytesperline = uint32(cb[min(i-1, len(cb)-1)])
			}
		}
	} else {
		p := fm.pix()
		*p = v4l2PixFormat{
			Width: uint32(w), Height: uint32(h), Pixelformat: raw, Field: fieldNone,
			Bytesperline: uint32(bpl), Sizeimage: uint32(sizes[0]),
			Colorspace: f.colorspace, YcbcrEnc: f.ycbcrEnc, Quantization: f.quantization, XferFunc: f.xferFunc,
		}
	}
}

func (f *fakeDev) fillCodedFormat(fm *v4l2Format, w, h int) {
	if f.mplane {
		p := fm.pixMp()
		*p = v4l2PixFormatMplane{Width: uint32(w), Height: uint32(h), Pixelformat: f.coded, Field: fieldNone, NumPlanes: 1}
		p.PlaneFmt[0].Sizeimage = uint32(f.codedSize)
	} else {
		p := fm.pix()
		*p = v4l2PixFormat{Width: uint32(w), Height: uint32(h), Pixelformat: f.coded, Field: fieldNone, Sizeimage: uint32(f.codedSize)}
	}
}

func (f *fakeDev) gFmt(fm *v4l2Format) error {
	_, qi, err := f.queueFor(fm.Type)
	if err != nil {
		f.violate("G_FMT on type %d", fm.Type)
		return err
	}
	rawQ := 1
	if f.mode == fakeEncoder {
		rawQ = 0
	}
	if qi != rawQ {
		f.fillCodedFormat(fm, f.streamW, f.streamH)
		return nil
	}
	if f.mode == fakeDecoder && !f.haveHeader {
		f.violate("G_FMT CAPTURE before the stream header")
	}
	f.fillRawFormat(fm, f.raw, f.rawW, f.rawH)
	switch f.pick("gfmt", 12) {
	case 1:
		if f.mplane {
			fm.pixMp().Width = 100000
		} else {
			fm.pix().Width = 100000
		}
	case 2:
		if f.mplane {
			fm.pixMp().PlaneFmt[0].Bytesperline = 2
		} else {
			fm.pix().Bytesperline = 2
		}
	case 3:
		if f.mplane {
			fm.pixMp().NumPlanes = 7
		}
	case 4:
		if f.mplane {
			fm.pixMp().Pixelformat = fourcc("Q08C")
		} else {
			fm.pix().Pixelformat = fourcc("Q08C")
		}
	case 5:
		if f.mplane {
			fm.pixMp().PlaneFmt[0].Sizeimage = 0xffffffff
		} else {
			fm.pix().Sizeimage = 0xffffffff
		}
	case 6:
		if f.mplane {
			fm.pixMp().Height = 0
		} else {
			fm.pix().Height = 0
		}
	case 7:
		if f.mplane {
			fm.pixMp().Width, fm.pixMp().Height = 8192, 8192
		} else {
			fm.pix().Width, fm.pix().Height = 8192, 8192
		}
	}
	return nil
}

func (f *fakeDev) sFmt(fm *v4l2Format) error {
	q, qi, err := f.queueFor(fm.Type)
	if err != nil {
		f.violate("S_FMT on type %d (mplane=%v)", fm.Type, f.mplane)
		return err
	}
	if len(q.bufs) > 0 {
		f.violate("S_FMT with buffers allocated on queue %d", qi)
		return syscall.EBUSY
	}
	var pf, w, h, size uint32
	if f.mplane {
		p := fm.pixMp()
		pf, w, h, size = p.Pixelformat, p.Width, p.Height, p.PlaneFmt[0].Sizeimage
	} else {
		p := fm.pix()
		pf, w, h, size = p.Pixelformat, p.Width, p.Height, p.Sizeimage
	}
	codedQ := 0
	if f.mode == fakeEncoder {
		codedQ = 1
	}
	if qi == codedQ {
		if !hasFmtd(f.fmts(qi), pf) {
			pf = f.fmts(qi)[0].Pixelformat // drivers fall back to a default
		}
		f.coded = pf
		f.codedSize = int(max(64<<10, min(size, 8<<20)))
		if f.mode == fakeEncoder {
			if f.q[0].streaming || len(f.q[0].bufs) > 0 {
				f.violate("encoder CAPTURE format set after OUTPUT buffers")
			}
			f.encW, f.encH = int(min(max(w, 32), uint32(f.maxW))), int(min(max(h, 32), uint32(f.maxH)))
			f.rawW, f.rawH = 0, 0
		} else {
			f.streamW, f.streamH = int(w), int(h)
		}
		f.fillCodedFormat(fm, int(w), int(h))
		return nil
	}
	// raw queue
	if !hasFmtd(f.fmts(qi), pf) {
		pf = f.fmts(qi)[0].Pixelformat
	}
	f.raw = pf
	if f.mode == fakeEncoder {
		if f.encW == 0 {
			f.violate("encoder OUTPUT format set before CAPTURE")
			f.encW, f.encH = 640, 480
		}
		// The encoder aligns the input buffer to 16.
		f.rawW, f.rawH = (int(w)+15)&^15, (int(h)+15)&^15
		if f.rawW > f.maxW || f.rawH > f.maxH {
			f.rawW, f.rawH = f.maxW, f.maxH
		}
	}
	f.fillRawFormat(fm, f.raw, f.rawW, f.rawH)
	return nil
}

func hasFmtd(l []v4l2Fmtdesc, pf uint32) bool {
	for _, d := range l {
		if d.Pixelformat == pf {
			return true
		}
	}
	return false
}

func (f *fakeDev) fmts(qi int) []v4l2Fmtdesc {
	if qi == 0 {
		return f.outFmts
	}
	return f.capFmts
}

// planeSizes returns the buffer plane sizes of queue qi.
func (f *fakeDev) planeSizes(qi int) []int {
	rawQ := 1
	if f.mode == fakeEncoder {
		rawQ = 0
	}
	if qi == rawQ {
		_, sizes, _, ok := rawPlanes(f.raw, f.rawW, f.rawH)
		if !ok {
			return []int{4096}
		}
		if !f.mplane && len(sizes) > 1 {
			return []int{sizes[0] + sizes[1]}
		}
		return sizes
	}
	return []int{max(f.codedSize, 4096)}
}

func (f *fakeDev) reqbufs(r *v4l2Requestbuffers) error {
	q, qi, err := f.queueFor(r.Type)
	if err != nil {
		f.violate("REQBUFS on type %d", r.Type)
		return err
	}
	if r.Memory != memoryMMAP {
		return syscall.EINVAL
	}
	if q.streaming && r.Count > 0 {
		f.violate("REQBUFS on a streaming queue")
		return syscall.EBUSY
	}
	if r.Count == 0 {
		if q.streaming {
			f.violate("REQBUFS(0) on a streaming queue")
			return syscall.EBUSY
		}
		q.bufs, q.pending, q.doneList = nil, nil, nil
		return nil
	}
	if len(q.bufs) > 0 {
		f.violate("REQBUFS(%d) without freeing the queue", r.Count)
	}
	n := int(min(max(r.Count, 2), 16))
	sizes := f.planeSizes(qi)
	q.bufs = make([]*fakeBuf, n)
	for i := range q.bufs {
		b := &fakeBuf{planes: make([][]byte, len(sizes)), used: make([]int, len(sizes))}
		for p, s := range sizes {
			b.planes[p] = make([]byte, s)
		}
		q.bufs[i] = b
	}
	q.pending, q.doneList = nil, nil
	r.Count = uint32(n)
	r.Capabilities = 1
	switch f.pick("reqbufs", 8) {
	case 1:
		r.Count = 0
	case 2:
		r.Count = 1000
	case 3:
		r.Count = 33
	}
	return nil
}

func (f *fakeDev) checkPlanesPtr(a *bufArg) bool {
	if !f.mplane {
		return true
	}
	if a.b.M != uintptr(unsafe.Pointer(&a.planes[0])) {
		f.violate("multi-planar buffer without a valid planes pointer")
		return false
	}
	if a.b.Length < 1 || a.b.Length > maxPlanes {
		f.violate("planes length %d", a.b.Length)
		return false
	}
	return true
}

func (f *fakeDev) querybuf(a *bufArg) error {
	q, qi, err := f.queueFor(a.b.Type)
	if err != nil || !f.checkPlanesPtr(a) {
		return syscall.EINVAL
	}
	if int(a.b.Index) >= len(q.bufs) {
		return syscall.EINVAL
	}
	b := q.bufs[a.b.Index]
	if f.mplane && int(a.b.Length) < len(b.planes) {
		return syscall.EINVAL
	}
	a.b.Memory = memoryMMAP
	a.b.Flags = 0
	for p, m := range b.planes {
		off := uint32(qi)<<28 | a.b.Index<<8 | uint32(p)
		if f.mplane {
			a.planes[p].Length = uint32(len(m))
			a.planes[p].M = uintptr(off)
		} else {
			a.b.Length = uint32(len(m))
			a.b.M = uintptr(off)
		}
	}
	if f.mplane {
		a.b.Length = uint32(len(b.planes))
	}
	switch f.pick("querybuf", 12) {
	case 1:
		a.b.Index++
	case 2:
		if f.mplane {
			a.planes[0].Length = 0
		} else {
			a.b.Length = 0
		}
	case 3:
		if f.mplane {
			a.planes[0].Length = 1 << 31
		} else {
			a.b.Length = 1 << 31
		}
	case 4:
		if f.mplane {
			a.b.Length = 9
		}
	case 5:
		a.b.Type ^= 3
	case 6:
		if f.mplane {
			a.b.Length = 0
		}
	case 7:
		if f.mplane {
			a.planes[0].Length = 16 // smaller than the format needs
		} else {
			a.b.Length = 16
		}
	}
	return nil
}

func (f *fakeDev) qbuf(a *bufArg) error {
	q, qi, err := f.queueFor(a.b.Type)
	if err != nil || !f.checkPlanesPtr(a) {
		f.violate("QBUF on type %d", a.b.Type)
		return syscall.EINVAL
	}
	if a.b.Memory != memoryMMAP || int(a.b.Index) >= len(q.bufs) {
		f.violate("QBUF index %d memory %d", a.b.Index, a.b.Memory)
		return syscall.EINVAL
	}
	b := q.bufs[a.b.Index]
	if b.owned {
		f.violate("QBUF of a buffer the driver owns (queue %d index %d)", qi, a.b.Index)
		return syscall.EINVAL
	}
	if f.mplane && int(a.b.Length) < len(b.planes) {
		f.violate("QBUF with %d planes, buffer has %d", a.b.Length, len(b.planes))
		return syscall.EINVAL
	}
	for p := range b.planes {
		u := int(a.b.Bytesused)
		if f.mplane {
			u = int(a.planes[p].Bytesused)
		}
		if qi == 0 && u > len(b.planes[p]) {
			f.violate("QBUF bytesused %d > length %d", u, len(b.planes[p]))
			return syscall.EINVAL
		}
		b.used[p] = u
	}
	b.owned, b.done, b.flags, b.ts, b.hdrDone, b.hdrSent = true, false, 0, a.b.Timestamp, false, false
	q.pending = append(q.pending, int(a.b.Index))
	return nil
}

func (f *fakeDev) dqbuf(a *bufArg) error {
	q, _, err := f.queueFor(a.b.Type)
	if err != nil || !f.checkPlanesPtr(a) {
		f.violate("DQBUF on type %d", a.b.Type)
		return syscall.EINVAL
	}
	if !q.streaming {
		return syscall.EINVAL
	}
	f.process()
	if len(q.doneList) == 0 {
		if q.lastDQ {
			return syscall.EPIPE
		}
		return syscall.EAGAIN
	}
	i := q.doneList[0]
	q.doneList = q.doneList[1:]
	b := q.bufs[i]
	b.owned, b.done = false, false
	a.b.Index = uint32(i)
	a.b.Flags = b.flags | bufFlagTimestampCopy
	a.b.Timestamp = b.ts
	a.b.Field = fieldNone
	if f.mplane {
		a.b.Length = uint32(len(b.planes))
		for p := range b.planes {
			a.planes[p].Bytesused = uint32(b.used[p])
			a.planes[p].Length = uint32(len(b.planes[p]))
			a.planes[p].DataOffset = 0
		}
	} else {
		a.b.Bytesused = uint32(b.used[0])
		a.b.Length = uint32(len(b.planes[0]))
	}
	if b.flags&bufFlagLast != 0 {
		q.lastDQ = true
	}
	switch f.pick("dqbuf", 24) {
	case 1:
		if f.mplane {
			a.planes[0].Bytesused = a.planes[0].Length + 1
		} else {
			a.b.Bytesused = a.b.Length + 1
		}
	case 2:
		a.b.Index = 4000
	case 3:
		a.b.Index = uint32((i + 1) % len(q.bufs)) // a buffer we still own (or not)
	case 4:
		a.b.Flags |= bufFlagError
	case 5:
		a.b.Flags |= bufFlagLast
		q.lastDQ = true
	case 6:
		if f.mplane {
			a.b.Length = uint32(len(b.planes) + 1)
		}
	case 7:
		if f.mplane {
			a.planes[0].DataOffset = a.planes[0].Bytesused + 1
		}
	case 8:
		a.b.Timestamp = v4l2Timeval{Sec: -5, Usec: 2000000}
	case 9:
		a.b.Timestamp = v4l2Timeval{Sec: 1 << 30}
	case 10:
		a.b.Flags = 0xffffffff
	case 11:
		if f.mplane {
			a.planes[0].Bytesused = 3
		} else {
			a.b.Bytesused = 3
		}
	case 12:
		a.b.Type ^= 1
	}
	return nil
}

func (f *fakeDev) streamon(typ uint32) error {
	q, qi, err := f.queueFor(typ)
	if err != nil {
		f.violate("STREAMON type %d", typ)
		return err
	}
	if len(q.bufs) == 0 {
		f.violate("STREAMON without buffers")
		return syscall.EINVAL
	}
	q.streaming = true
	if qi == 1 {
		q.lastDQ = false
		if f.mode == fakeDecoder {
			f.stopped = false
			if f.haveHeader && f.awaitCapture {
				_, sizes, _, _ := rawPlanes(f.raw, f.rawW, f.rawH)
				if len(q.bufs[0].planes[0]) >= sizes[0] {
					f.awaitCapture = false
				}
			}
		} else {
			f.stopped = false
		}
	}
	return nil
}

func (f *fakeDev) streamoff(typ uint32) error {
	q, qi, err := f.queueFor(typ)
	if err != nil {
		f.violate("STREAMOFF type %d", typ)
		return err
	}
	q.streaming = false
	q.pending, q.doneList = nil, nil
	for _, b := range q.bufs {
		b.owned, b.done = false, false
	}
	q.lastDQ = false
	if qi == 0 {
		f.draining = false
		f.pendingLast = false
		if f.mode == fakeDecoder {
			f.stopped = false
		}
	} else {
		f.pendingLast = false
		if f.mode == fakeDecoder && !f.awaitCapture {
			f.stopped = false
		}
		f.draining = false
	}
	return nil
}

func (f *fakeDev) queueEvent(typ uint32, changes uint32) {
	ev := v4l2Event{Type: typ}
	binary.LittleEndian.PutUint32(ev.U[:4], changes)
	f.events = append(f.events, ev)
}

func (f *fakeDev) dqevent(ev *v4l2Event) error {
	switch f.pick("dqevent", 10) {
	case 1:
		*ev = v4l2Event{Type: eventSourceChange, Pending: 1}
		binary.LittleEndian.PutUint32(ev.U[:4], eventSrcChResolution)
		return nil
	case 2:
		*ev = v4l2Event{Type: 0x8000001, Pending: 0xffffffff}
		return nil
	case 3:
		if len(f.events) > 0 {
			f.events = f.events[1:] // lost event
		}
		return syscall.ENOENT
	}
	if len(f.events) == 0 {
		return syscall.ENOENT
	}
	*ev = f.events[0]
	f.events = f.events[1:]
	ev.Pending = uint32(len(f.events))
	return nil
}

func (f *fakeDev) gSelection(s *v4l2Selection) error {
	if s.Type != bufTypeVideoCapture || f.mode != fakeDecoder {
		return syscall.EINVAL
	}
	if f.noCompose && s.Target == selTgtCompose {
		return syscall.EINVAL
	}
	if s.Target != selTgtCompose && s.Target != selTgtCrop {
		return syscall.EINVAL
	}
	s.R = v4l2Rect{Left: int32(f.visL), Top: int32(f.visT), Width: uint32(f.visW), Height: uint32(f.visH)}
	switch f.pick("gselection", 8) {
	case 1:
		s.R.Width = 1 << 20
	case 2:
		return syscall.EINVAL
	case 3:
		s.R.Left = -4
	case 4:
		s.R.Left, s.R.Top = int32(f.rawW-1), int32(f.rawH-1)
		s.R.Width, s.R.Height = 1, 1
	}
	return nil
}

func (f *fakeDev) gCtrl(c *v4l2Control) error {
	switch c.ID {
	case cidMinBuffersForCapture:
		c.Value = f.minCap
	case cidMinBuffersForOutput:
		c.Value = f.minOut
	default:
		return syscall.EINVAL
	}
	switch f.pick("gctrl", 8) {
	case 1:
		c.Value = 1000
	case 2:
		c.Value = -5
	case 3:
		return syscall.EINVAL
	}
	return nil
}

var fakeCtrls = map[uint32][2]int32{
	cidGOPSize: {0, 32767}, cidBitrateMode: {0, 1}, cidBitrate: {10000, 100000000}, cidBitratePeak: {10000, 200000000},
	cidFrameRCEnable: {0, 1}, cidHeaderMode: {0, 1}, cidRepeatSeqHeader: {0, 1}, cidForceKeyFrame: {0, 0},
	cidH264MinQP: {0, 51}, cidH264MaxQP: {0, 51}, cidH264IPeriod: {0, 32767}, cidH264Level: {0, 15},
	cidH264Profile: {0, 4}, cidVPXMinQP: {0, 127}, cidVPXMaxQP: {0, 127},
}

func (f *fakeDev) queryctrl(q *v4l2Queryctrl) error {
	r, ok := fakeCtrls[q.ID]
	if !ok || f.mode != fakeEncoder {
		return syscall.EINVAL
	}
	q.Minimum, q.Maximum, q.Step = r[0], r[1], 1
	switch f.pick("queryctrl", 8) {
	case 1:
		q.Minimum, q.Maximum = 10, -10
	case 2:
		q.Flags = ctrlFlagDisabled
	case 3:
		q.ID++
	}
	return nil
}

func (f *fakeDev) sExtCtrls(cs *v4l2ExtControls) error {
	if cs.Count == 0 || cs.Count > 64 || cs.Controls == nil {
		f.violate("S_EXT_CTRLS count %d", cs.Count)
		return syscall.EINVAL
	}
	for i, c := range unsafe.Slice(cs.Controls, cs.Count) {
		r, ok := fakeCtrls[c.ID]
		if !ok || f.mode != fakeEncoder {
			cs.ErrorIdx = uint32(i)
			return syscall.EINVAL
		}
		if cs.Which != c.ID&0xffff0000 {
			f.violate("control %#x set with class %#x", c.ID, cs.Which)
		}
		if c.ID == cidForceKeyFrame {
			f.forceKey = true
			continue
		}
		if c.Value < r[0] || c.Value > r[1] {
			cs.ErrorIdx = uint32(i)
			return syscall.ERANGE
		}
		f.ctrls[c.ID] = c.Value
	}
	return nil
}

func (f *fakeDev) decCmd(c *v4l2DecoderCmd, try bool) error {
	if f.mode != fakeDecoder || f.noDecCmd {
		return syscall.ENOTTY
	}
	switch c.Cmd {
	case decCmdStop:
		if try {
			return nil
		}
		if f.draining {
			return syscall.EBUSY
		}
		if f.q[0].streaming && f.q[1].streaming {
			f.draining = true
		}
		return nil
	case decCmdStart:
		if try {
			return nil
		}
		if f.draining {
			return syscall.EBUSY
		}
		f.stopped = false
		f.q[1].lastDQ = false
		return nil
	}
	return syscall.EINVAL
}

func (f *fakeDev) encCmd(c *v4l2EncoderCmd) error {
	if f.mode != fakeEncoder || !f.encStopOK {
		return syscall.ENOTTY
	}
	switch c.Cmd {
	case encCmdStop:
		if f.draining {
			return syscall.EBUSY
		}
		if f.q[0].streaming && f.q[1].streaming {
			f.draining = true
		}
		return nil
	case encCmdStart:
		if f.draining {
			return syscall.EBUSY
		}
		f.stopped = false
		f.q[1].lastDQ = false
		return nil
	}
	return syscall.EINVAL
}

// ---- the "hardware" ----

func (f *fakeDev) process() {
	for i := 0; i < 64; i++ {
		var progressed bool
		if f.mode == fakeDecoder {
			progressed = f.decodeStep()
		} else if f.mode == fakeEncoder {
			progressed = f.encodeStep()
		}
		if !progressed {
			return
		}
	}
}

// emitLast turns the next CAPTURE buffer into an empty LAST buffer.
func (f *fakeDev) emitLast() bool {
	c := f.q[1]
	if !c.streaming {
		return false
	}
	ci := c.pop()
	if ci < 0 {
		return false
	}
	b := c.bufs[ci]
	for p := range b.used {
		b.used[p] = 0
	}
	b.flags = bufFlagLast
	c.finish(ci)
	return true
}

func (f *fakeDev) decodeStep() bool {
	o, c := f.q[0], f.q[1]
	if f.pendingLast {
		if f.emitLast() {
			f.pendingLast = false
			f.stopped = true
			return true
		}
		return false
	}
	if f.stopped || !o.streaming {
		return false
	}
	if f.pick("process", 10) == 1 {
		return false // stall this round
	}
	if n := len(o.pending); n > 0 && n <= f.latency && !f.draining {
		eos := false
		for _, i := range o.pending {
			eos = eos || o.bufs[i].used[0] == 0
		}
		if !eos {
			return false // the decoder holds a few samples (reordering)
		}
	}
	if len(o.pending) == 0 {
		if f.draining && c.streaming && !f.awaitCapture {
			if f.emitLast() {
				f.draining = false
				f.stopped = true
				return true
			}
		}
		return false
	}
	oi := o.pending[0]
	ob := o.bufs[oi]
	data := ob.planes[0][:ob.used[0]]
	doneOut := func(flags uint32) {
		o.pending = o.pending[1:]
		ob.flags = flags
		o.finish(oi)
	}
	if len(data) == 0 { // legacy EOS marker
		doneOut(0)
		if c.streaming {
			f.draining = true
		}
		return true
	}
	switch data[0] {
	case 'H', 'K':
		if !ob.hdrDone {
			if len(data) < 5 {
				doneOut(bufFlagError)
				return true
			}
			w, h := int(binary.LittleEndian.Uint16(data[1:])), int(binary.LittleEndian.Uint16(data[3:]))
			ob.hdrDone = true
			if !f.haveHeader || w != f.streamW || h != f.streamH {
				f.streamW, f.streamH = w, h
				f.rawW, f.rawH = (w+15)&^15, (h+15)&^15
				f.visW, f.visH = w, h
				f.haveHeader = true
				f.awaitCapture = true
				f.queueEvent(eventSourceChange, eventSrcChResolution)
				if c.streaming {
					f.pendingLast = true
				}
			}
			if data[0] == 'H' {
				doneOut(0)
			}
			return true
		}
		if len(data) < 6 {
			doneOut(bufFlagError)
			return true
		}
		return f.decodePicture(oi, data[5], doneOut)
	case 'P':
		if !f.haveHeader {
			doneOut(bufFlagError) // nothing to predict from
			return true
		}
		if len(data) < 2 {
			doneOut(bufFlagError)
			return true
		}
		return f.decodePicture(oi, data[1], doneOut)
	case 'E':
		if f.awaitCapture || !c.streaming {
			return false
		}
		ci := c.pop()
		if ci < 0 {
			return false
		}
		cb := c.bufs[ci]
		for p := range cb.used {
			cb.used[p] = 0
		}
		cb.flags, cb.ts = bufFlagError, ob.ts
		c.finish(ci)
		doneOut(bufFlagError)
		return true
	default: // 'M' and anything else: consumed without output
		doneOut(0)
		return true
	}
}

func (f *fakeDev) decodePicture(oi int, seed byte, doneOut func(uint32)) bool {
	o, c := f.q[0], f.q[1]
	if f.awaitCapture || !c.streaming {
		return false
	}
	ci := c.pop()
	if ci < 0 {
		return false
	}
	cb := c.bufs[ci]
	f.paint(cb, seed)
	cb.flags, cb.ts = 0, o.bufs[oi].ts
	c.finish(ci)
	doneOut(0)
	return true
}

// paint writes the test pattern Y(x,y)=seed+x+2y, U=seed+100+x+y,
// V=seed+50+x+y (chroma coordinates) into a CAPTURE buffer.
func (f *fakeDev) paint(b *fakeBuf, seed byte) {
	bpl, sizes, cb, ok := rawPlanes(f.raw, f.rawW, f.rawH)
	if !ok {
		return
	}
	w, h := f.rawW, f.rawH
	cw, ch := (w+1)/2, (h+1)/2
	contig := len(b.planes) == 1
	plane := func(i int) []byte {
		if contig {
			off := 0
			for j := 0; j < i; j++ {
				off += planeBytes(f.raw, j, bpl, cb, w, h)
			}
			return b.planes[0][off:]
		}
		return b.planes[i]
	}
	if !contig && len(b.planes) < len(sizes) {
		return
	}
	y := plane(0)
	for r := 0; r < h; r++ {
		for x := 0; x < w; x++ {
			y[r*bpl+x] = seed + byte(x) + byte(2*r)
		}
	}
	u, v := func(x, r int) byte { return seed + 100 + byte(x) + byte(r) }, func(x, r int) byte { return seed + 50 + byte(x) + byte(r) }
	switch f.raw {
	case pixNV12, pixNV21, pixNV12M, pixNV21M:
		if f.raw == pixNV21 || f.raw == pixNV21M {
			u, v = v, u
		}
		uv := plane(1)
		for r := 0; r < ch; r++ {
			for x := 0; x < cw; x++ {
				uv[r*cb[0]+2*x], uv[r*cb[0]+2*x+1] = u(x, r), v(x, r)
			}
		}
	default:
		if f.raw == pixYVU420 || f.raw == pixYVU420M {
			u, v = v, u
		}
		p1, p2 := plane(1), plane(2)
		for r := 0; r < ch; r++ {
			for x := 0; x < cw; x++ {
				p1[r*cb[0]+x], p2[r*cb[1]+x] = u(x, r), v(x, r)
			}
		}
	}
	if contig {
		b.used[0] = len(b.planes[0])
		if s := sizes[0]; s < len(b.planes[0]) {
			b.used[0] = s
		}
	} else {
		for p := range b.planes {
			b.used[p] = len(b.planes[p])
		}
	}
}

func planeBytes(raw uint32, i, bpl int, cb []int, w, h int) int {
	ch := (h + 1) / 2
	if i == 0 {
		return bpl * h
	}
	return cb[min(i-1, len(cb)-1)] * ch
}

// readInput reads the encoder input picture back: Y(0,0), U(0,0),
// V(0,0) and the last visible luma sample.
func (f *fakeDev) readInput(b *fakeBuf) (y0, u0, v0, yLast byte) {
	bpl, _, cb, ok := rawPlanes(f.raw, f.rawW, f.rawH)
	if !ok {
		return
	}
	w, h := f.rawW, f.rawH
	contig := len(b.planes) == 1
	plane := func(i int) []byte {
		if contig {
			off := 0
			for j := 0; j < i; j++ {
				off += planeBytes(f.raw, j, bpl, cb, w, h)
			}
			return b.planes[0][off:]
		}
		return b.planes[i]
	}
	y := plane(0)
	y0 = y[0]
	yLast = y[(f.encH-1)*bpl+f.encW-1]
	switch f.raw {
	case pixNV12, pixNV12M:
		u0, v0 = plane(1)[0], plane(1)[1]
	case pixNV21, pixNV21M:
		v0, u0 = plane(1)[0], plane(1)[1]
	case pixYVU420, pixYVU420M:
		v0, u0 = plane(1)[0], plane(2)[0]
	default:
		u0, v0 = plane(1)[0], plane(2)[0]
	}
	return
}

func (f *fakeDev) encodeStep() bool {
	o, c := f.q[0], f.q[1]
	if f.stopped || !o.streaming || !c.streaming {
		return false
	}
	if f.pick("process", 10) == 1 {
		return false
	}
	if len(o.pending) == 0 || (len(o.pending) <= f.latency && !f.draining) {
		if f.draining && len(o.pending) == 0 {
			if f.emitLast() {
				f.draining = false
				f.stopped = true
				return true
			}
		}
		return false
	}
	oi := o.pending[0]
	ob := o.bufs[oi]
	key := f.frames == 0 || f.forceKey || (f.ctrls[cidGOPSize] > 0 && f.frames%int(f.ctrls[cidGOPSize]) == 0)
	ci := c.pop()
	if ci < 0 {
		return false
	}
	cb := c.bufs[ci]
	out := cb.planes[0]
	if key && f.separate && !ob.hdrSent && f.coded == pixH264 {
		hdr := []byte{0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0, 0, 0, 1, 0x68, 0xce}
		cb.used[0] = copy(out, hdr)
		cb.flags, cb.ts = 0, ob.ts
		ob.hdrSent = true
		c.finish(ci)
		return true
	}
	y0, u0, v0, yl := f.readInput(ob)
	var payload []byte
	switch f.coded {
	case pixVP8:
		tag := byte(1)
		if key {
			tag = 0
		}
		payload = []byte{tag, 0, 0, 0x9d, 0x01, 0x2a, y0, u0, v0, yl, byte(f.frames)}
	default:
		nal := byte(0x41)
		if key {
			nal = 0x65
		}
		payload = []byte{0, 0, 0, 1, nal, y0, u0, v0, yl, byte(f.frames)}
	}
	cb.used[0] = copy(out, payload)
	cb.flags, cb.ts = 0, ob.ts
	if !f.noFlags {
		if key {
			cb.flags = bufFlagKeyframe
		} else {
			cb.flags = bufFlagPframe
		}
	}
	c.finish(ci)
	o.pending = o.pending[1:]
	ob.flags = 0
	o.finish(oi)
	f.frames++
	f.forceKey = false
	return true
}

// ---- fuzz-driven faults ----

// byteFaults answers fault decisions from a byte string: bytes < 160
// mean "behave", others select a fault.
type byteFaults struct {
	data []byte
	pos  int
}

func (b *byteFaults) pick(site string, n int) int {
	if b.pos >= len(b.data) {
		return 0
	}
	v := b.data[b.pos]
	b.pos++
	if v < 160 {
		return 0
	}
	return 1 + int(v-160)%(n-1)
}
