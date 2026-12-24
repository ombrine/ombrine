//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package vaapi

import (
	"fmt"
	"os"
	"sort"
	"sync"
	"syscall"
	"unsafe"

	"browser/media"
)

// Device is an initialised VA display on one render node, shared by
// every session on that node (libva and the drivers lock internally).
// Sessions run their calls on their own executors.
type Device struct {
	l    *lib
	f    *os.File
	dpy  uintptr
	info DeviceInfo

	mu   sync.Mutex
	refs int
	dead bool
}

var (
	devMu   sync.Mutex
	devices = map[string]*Device{}

	probeOnce sync.Once
	probed    []DeviceInfo
)

const maxRenderNodes = 16

// renderNodes lists /dev/dri/renderD128.. (bounded).
func renderNodes() []string {
	if p := os.Getenv("BROWSER_VAAPI_DEVICE"); p != "" {
		return []string{p}
	}
	var out []string
	for i := 0; i < maxRenderNodes; i++ {
		p := fmt.Sprintf("/dev/dri/renderD%d", 128+i)
		if _, err := os.Stat(p); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// Probe opens every render node once and reports what each can do. The
// result is cached for the process. It returns nil when VA-API is not
// usable (no library, no node, no permission, or BROWSER_VAAPI=0).
func Probe() []DeviceInfo {
	probeOnce.Do(func() {
		if os.Getenv("BROWSER_VAAPI") == "0" {
			return
		}
		for _, p := range renderNodes() {
			d, err := openDevice(p)
			if err != nil {
				continue
			}
			if len(d.info.Caps) > 0 {
				probed = append(probed, d.info)
			}
			d.Release()
		}
	})
	return probed
}

// OpenDevice returns the shared device for a render node path ("" = the
// first node with the capability). Release it when done.
func OpenDevice(path string) (*Device, error) {
	if path == "" {
		infos := Probe()
		if len(infos) == 0 {
			return nil, ErrUnavailable
		}
		path = infos[0].Path
	}
	return openDevice(path)
}

// FindDevice returns a device that can decode (or encode) codec, and the
// capability.
func FindDevice(codec string, encode bool) (*Device, Capability, error) {
	for _, info := range Probe() {
		if c, ok := info.Find(codec, encode); ok {
			d, err := openDevice(info.Path)
			if err != nil {
				continue
			}
			return d, c, nil
		}
	}
	return nil, Capability{}, ErrUnavailable
}

func openDevice(path string) (*Device, error) {
	devMu.Lock()
	defer devMu.Unlock()
	if d := devices[path]; d != nil {
		d.mu.Lock()
		if !d.dead {
			d.refs++
			d.mu.Unlock()
			return d, nil
		}
		d.mu.Unlock()
	}
	l, err := loadLib()
	if err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	d := &Device{l: l, f: f, refs: 1}
	ex := newExecutor()
	defer ex.stop()
	var initErr error
	err = ex.call(initTimeout, func() {
		d.dpy = l.getDisplayDRM(int32(f.Fd()))
		if d.dpy == 0 {
			initErr = fmt.Errorf("%w: vaGetDisplayDRM failed", ErrUnavailable)
			return
		}
		// Silence libva's stderr chatter; failures come back as statuses.
		if l.setInfoCallback != nil {
			l.setInfoCallback(d.dpy, 0, 0)
		}
		if l.setErrorCallback != nil {
			l.setErrorCallback(d.dpy, 0, 0)
		}
		var maj, min int32
		if err := l.check("vaInitialize", l.initialize(d.dpy, &maj, &min)); err != nil {
			initErr = fmt.Errorf("%w: %v", ErrUnavailable, err)
			d.dpy = 0
			return
		}
		d.info = DeviceInfo{Path: path, Major: int(maj), Minor: int(min),
			Vendor: bounded(l.queryVendor(d.dpy), 512)}
		d.probe()
	})
	if err == nil {
		err = initErr
	}
	if err != nil {
		if d.dpy == 0 {
			f.Close()
		}
		// On a timeout the display may still be in use by the stuck call:
		// leak it rather than terminate under it.
		return nil, err
	}
	devices[path] = d
	return d, nil
}

// probe fills d.info.Caps and ImageFormats (executor goroutine).
func (d *Device) probe() {
	l, dpy := d.l, d.dpy
	n := int(l.maxNumProfiles(dpy))
	if n <= 0 || n > maxProfilesQueried {
		n = maxProfilesQueried
	}
	profiles := make([]int32, n)
	var got int32
	if l.queryProfiles(dpy, &profiles[0], &got) != statusSuccess || got < 0 || int(got) > n {
		return
	}
	ne := int(l.maxNumEntrypoints(dpy))
	if ne <= 0 || ne > maxEntrypointsQueried {
		ne = maxEntrypointsQueried
	}
	eps := make([]int32, ne)
	for _, p := range profiles[:got] {
		codec, name, ok := profileInfo(p)
		if !ok {
			continue
		}
		var nep int32
		if l.queryEntrypoints(dpy, p, &eps[0], &nep) != statusSuccess || nep < 0 || int(nep) > ne {
			continue
		}
		c := Capability{Codec: codec, Profile: p, Name: name}
		for _, ep := range eps[:nep] {
			switch ep {
			case EntrypointVLD:
				a := d.attribs(p, ep, attribRTFormat, attribMaxPictureWidth, attribMaxPictureHeight)
				if a[0]&rtFormatYUV420 == 0 && a[0]&rtFormatYUV420_10 == 0 {
					continue
				}
				c.Decode = true
				c.DecodeRTFormats = a[0]
				c.MaxWidth = clampDim(a[1], media.MaxVideoWidth)
				c.MaxHeight = clampDim(a[2], media.MaxVideoHeight)
			case EntrypointEncSlice, EntrypointEncSliceLP:
				a := d.attribs(p, ep, attribRTFormat, attribRateControl, attribEncPackedHeaders,
					attribEncMaxRefFrames, attribEncMaxSlices, attribMaxPictureWidth, attribMaxPictureHeight)
				if a[0] == attribNotSupported || a[0]&rtFormatYUV420 == 0 {
					continue
				}
				if ep == EntrypointEncSlice {
					c.Encode = true
				} else {
					c.EncodeLP = true
				}
				if c.EncodeEntrypoint == 0 || ep == EntrypointEncSlice {
					c.EncodeEntrypoint = ep
				}
				c.EncodeRTFormats = a[0]
				c.RateControl = notSupportedZero(a[1])
				c.PackedHeaders = notSupportedZero(a[2])
				c.MaxRefFrames = notSupportedZero(a[3])
				c.MaxSlices = notSupportedZero(a[4])
				if !c.Decode {
					c.MaxWidth = clampDim(a[5], media.MaxVideoWidth)
					c.MaxHeight = clampDim(a[6], media.MaxVideoHeight)
				}
			}
		}
		if c.Decode || c.Encode || c.EncodeLP {
			d.info.Caps = append(d.info.Caps, c)
		}
	}
	sort.SliceStable(d.info.Caps, func(i, j int) bool { return d.info.Caps[i].Profile < d.info.Caps[j].Profile })
	nf := int(l.maxNumImageFormats(dpy))
	if nf <= 0 || nf > maxImageFormats {
		nf = maxImageFormats
	}
	fmts := make([]vaImageFormat, nf)
	var nfg int32
	if l.queryImageFormats(dpy, unsafe.Pointer(&fmts[0]), &nfg) == statusSuccess && nfg > 0 && int(nfg) <= nf {
		for _, f := range fmts[:nfg] {
			d.info.ImageFormats = append(d.info.ImageFormats, f.Fourcc)
		}
	}
}

func notSupportedZero(v uint32) uint32 {
	if v == attribNotSupported {
		return 0
	}
	return v
}

// attribs queries config attributes (executor goroutine).
func (d *Device) attribs(profile, ep int32, types ...int32) []uint32 {
	a := make([]vaConfigAttrib, len(types))
	for i, t := range types {
		a[i].Type = t
	}
	out := make([]uint32, len(types))
	if d.l.getConfigAttribs(d.dpy, profile, ep, unsafe.Pointer(&a[0]), int32(len(a))) != statusSuccess {
		for i := range out {
			out[i] = attribNotSupported
		}
		return out
	}
	for i := range a {
		out[i] = a[i].Value
	}
	return out
}

// Info returns what the device supports.
func (d *Device) Info() DeviceInfo { return d.info }

// Release drops a reference. The display stays initialised while the
// process runs (re-initialising a driver is slow and some drivers leak
// on vaTerminate); it is terminated only when marked dead.
func (d *Device) Release() {
	d.mu.Lock()
	if d.refs > 0 {
		d.refs--
	}
	d.mu.Unlock()
}
