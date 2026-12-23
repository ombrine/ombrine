package v4l2

import (
	"errors"
	"math"
	"syscall"

	"browser/platform/internal/ptypes"
)

// Enumeration bounds: a hostile or buggy driver that never ends an
// ENUM_* sequence with EINVAL costs at most ioctlBudget calls per node.
const (
	maxFmtDescs  = 64   // ENUM_FMT indexes tried
	maxFrameSize = 128  // ENUM_FRAMESIZES indexes per format
	maxFrameIval = 64   // ENUM_FRAMEINTERVALS indexes per size
	ioctlBudget  = 4096 // enumeration ioctls per node
	maxNodes     = 256  // /dev/video* nodes examined
)

var errBudget = errors.New("v4l2: enumeration budget exhausted")

// Sizes offered for stepwise/continuous frame size ranges (plus the
// range's maximum).
var stdSizes = [][2]int{
	{160, 120}, {176, 144}, {320, 180}, {320, 240}, {352, 288}, {424, 240}, {640, 360}, {640, 480},
	{800, 448}, {800, 600}, {848, 480}, {960, 540}, {1024, 576}, {1024, 768}, {1280, 720}, {1280, 960},
	{1600, 896}, {1600, 1200}, {1920, 1080}, {2560, 1440}, {3840, 2160},
}

// Rates offered for stepwise/continuous interval ranges (plus the
// range's maximum).
var stdRates = []float64{60, 50, 30, 25, 24, 20, 15, 10, 5}

// mode is one listed format with the fourcc that produces it.
type mode struct {
	f      ptypes.VideoFormat // Pix as the camera delivers it (MJPEG for MJPG)
	fourcc uint32
}

type enumerator struct {
	d      device
	l      *layout
	budget int
}

func (e *enumerator) ioctl(req uintptr, arg []byte) error {
	if e.budget <= 0 {
		return errBudget
	}
	e.budget--
	return e.d.ioctl(req, arg)
}

func queryCap(d device, l *layout) (capability, error) {
	b := make([]byte, capabilitySize)
	if err := d.ioctl(l.req.querycap, b); err != nil {
		return capability{}, err
	}
	return l.decodeCapability(b), nil
}

// usable reports whether a node can stream single-planar video capture
// (metadata nodes and multi-planar-only devices are skipped).
func (c capability) usable() bool {
	caps := c.effectiveCaps()
	return caps&capVideoCapture != 0 && caps&capStreaming != 0
}

// fpsOf converts a frame interval to a rate (0 when invalid).
func fpsOf(num, den uint32) float64 {
	if num == 0 || den == 0 {
		return 0
	}
	f := float64(den) / float64(num)
	if f > ptypes.MaxVideoFPS || f < 0.01 {
		return 0
	}
	return math.Round(f*1000) / 1000
}

func validDim(w, h uint32) bool {
	return w > 0 && h > 0 && w <= ptypes.MaxVideoDimension && h <= ptypes.MaxVideoDimension
}

// enumModes lists the supported formats of a node, bounded by
// ptypes.MaxVideoFormats.
func enumModes(d device, l *layout) []mode {
	e := &enumerator{d: d, l: l, budget: ioctlBudget}
	var out []mode
	seen := map[mode]bool{}
	add := func(m mode) bool {
		if len(out) >= ptypes.MaxVideoFormats {
			return false
		}
		if !seen[m] {
			seen[m] = true
			out = append(out, m)
		}
		return true
	}
	var fccs []uint32
	for i := uint32(0); i < maxFmtDescs; i++ {
		b := l.encodeFmtdesc(fmtdesc{Index: i, Type: bufTypeVideoCapture})
		if e.ioctl(l.req.enumFmt, b) != nil {
			break
		}
		fd := l.decodeFmtdesc(b)
		if fd.Flags&fmtFlagEmulated != 0 || fourccPix(fd.PixelFormat) == ptypes.PixUnknown {
			continue
		}
		dup := false
		for _, f := range fccs {
			dup = dup || f == fd.PixelFormat
		}
		if !dup {
			fccs = append(fccs, fd.PixelFormat)
		}
	}
	for _, fcc := range fccs {
		pix := fourccPix(fcc)
		sizes := e.frameSizes(fcc)
		if len(sizes) == 0 {
			// Drivers without ENUM_FRAMESIZES: offer the current size.
			if w, h, ok := e.currentSize(fcc); ok {
				sizes = [][2]uint32{{w, h}}
			}
		}
		for _, sz := range sizes {
			rates := e.frameRates(fcc, sz[0], sz[1])
			if len(rates) == 0 {
				rates = []float64{0}
			}
			for _, r := range rates {
				if !add(mode{f: ptypes.VideoFormat{Width: int(sz[0]), Height: int(sz[1]), FPS: r, Pix: pix}, fourcc: fcc}) {
					return out
				}
			}
		}
	}
	return out
}

func (e *enumerator) frameSizes(fcc uint32) [][2]uint32 {
	l := e.l
	var out [][2]uint32
	for i := uint32(0); i < maxFrameSize; i++ {
		b := l.encodeFrmSize(frmSize{Index: i, PixelFormat: fcc})
		if e.ioctl(l.req.enumFrameSizes, b) != nil {
			break
		}
		fs := l.decodeFrmSize(b)
		switch fs.Type {
		case frmsizeDiscrete:
			if validDim(fs.MinW, fs.MinH) {
				out = append(out, [2]uint32{fs.MinW, fs.MinH})
			}
			continue
		case frmsizeContinuous, frmsizeStepwise:
			out = append(out, stepSizes(fs)...)
		}
		break // a range is the only entry (index 0)
	}
	return out
}

// stepSizes picks the standard sizes inside a stepwise range.
func stepSizes(fs frmSize) [][2]uint32 {
	if fs.MinW == 0 || fs.MinH == 0 || fs.MaxW < fs.MinW || fs.MaxH < fs.MinH {
		return nil
	}
	sw, sh := max(fs.StepW, 1), max(fs.StepH, 1)
	fits := func(w, h uint32) bool {
		return w >= fs.MinW && w <= fs.MaxW && h >= fs.MinH && h <= fs.MaxH &&
			(w-fs.MinW)%sw == 0 && (h-fs.MinH)%sh == 0 && validDim(w, h)
	}
	var out [][2]uint32
	for _, s := range stdSizes {
		if w, h := uint32(s[0]), uint32(s[1]); fits(w, h) {
			out = append(out, [2]uint32{w, h})
		}
	}
	mw, mh := min(fs.MaxW, ptypes.MaxVideoDimension), min(fs.MaxH, ptypes.MaxVideoDimension)
	mw -= (mw - fs.MinW) % sw
	mh -= (mh - fs.MinH) % sh
	if fits(mw, mh) && (len(out) == 0 || out[len(out)-1] != [2]uint32{mw, mh}) {
		out = append(out, [2]uint32{mw, mh})
	}
	return out
}

func (e *enumerator) frameRates(fcc, w, h uint32) []float64 {
	l := e.l
	var out []float64
	for i := uint32(0); i < maxFrameIval; i++ {
		b := l.encodeFrmIval(frmIval{Index: i, PixelFormat: fcc, Width: w, Height: h})
		if e.ioctl(l.req.enumFrameIntervals, b) != nil {
			break
		}
		fi := l.decodeFrmIval(b)
		switch fi.Type {
		case frmivalDiscrete:
			if r := fpsOf(fi.MinNum, fi.MinDen); r > 0 {
				out = append(out, r)
			}
			continue
		case frmivalContinuous, frmivalStepwise:
			// min interval = max rate and the other way round.
			hi, lo := fpsOf(fi.MinNum, fi.MinDen), fpsOf(fi.MaxNum, fi.MaxDen)
			if hi > 0 {
				out = append(out, hi)
				for _, r := range stdRates {
					if r < hi && r >= lo {
						out = append(out, r)
					}
				}
			}
		}
		break
	}
	return out
}

func (e *enumerator) currentSize(fcc uint32) (w, h uint32, ok bool) {
	b := e.l.encodeFormat(bufTypeVideoCapture, pixFormat{})
	if e.ioctl(e.l.req.gFmt, b) != nil {
		return 0, 0, false
	}
	_, p := e.l.decodeFormat(b)
	if p.PixelFormat != fcc || !validDim(p.Width, p.Height) {
		return 0, 0, false
	}
	return p.Width, p.Height, true
}

// probe opens a node and reads what Devices reports about it (no
// streaming, no format change).
func (e *env) probe(n node) (ptypes.DeviceInfo, []mode, error) {
	d, err := e.open(n.path)
	if err != nil {
		return ptypes.DeviceInfo{}, nil, err
	}
	defer d.close()
	c, err := queryCap(d, e.l)
	if err != nil {
		return ptypes.DeviceInfo{}, nil, err
	}
	if !c.usable() {
		return ptypes.DeviceInfo{}, nil, syscall.ENODEV
	}
	modes := enumModes(d, e.l)
	info := ptypes.DeviceInfo{ID: n.id, Kind: ptypes.VideoInput, Label: ptypes.TruncateLabel(c.Card)}
	if info.Label == "" {
		info.Label = "Camera"
	}
	info.GroupID = n.group
	if info.GroupID == "" && c.BusInfo != "" {
		info.GroupID = "v4l2-bus:" + ptypes.TruncateLabel(c.BusInfo)
	}
	for _, m := range modes {
		info.Formats = append(info.Formats, m.f)
	}
	return info, modes, nil
}

func (e *env) devices() ([]ptypes.DeviceInfo, error) {
	nodes, err := e.nodes()
	if err != nil {
		return nil, err
	}
	var out []ptypes.DeviceInfo
	for i, n := range nodes {
		if i >= maxNodes || len(out) >= ptypes.MaxCaptureDevices {
			break
		}
		info, _, err := e.probe(n)
		if err != nil {
			continue // busy, denied, metadata node, gone
		}
		out = append(out, info)
	}
	if len(out) > 0 {
		out[0].Default = true
	}
	return out, nil
}
