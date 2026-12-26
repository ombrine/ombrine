//go:build darwin && !ios

package darwin

// Screen and window capture through ScreenCaptureKit (macOS 12.3+).
//
// Sources come from SCShareableContent (on-screen windows of other apps
// at the normal window layer, plus the displays) and are shown in the
// browser's own picker (SystemPicker is false: SCContentSharingPicker is
// not used). A capture is an SCStream with an SCContentFilter (a display
// with every window on it, ours included, or one desktop-independent window), an
// SCStreamConfiguration asking for BGRA at the source's pixel size, the
// requested minimum frame interval and cursor visibility, and a
// runtime-built output/delegate object (BrowserGoSCKOutput) whose
// callbacks run on the capture's own dispatch queue. A stream that stops
// with an error (the user stopped sharing from the menu bar, the window
// closed) ends the capture with ErrDeviceLost.
//
// Thumbnails use SCScreenshotManager (macOS 14+), or
// CGWindowListCreateImage / CGDisplayCreateImage where those still exist.
// Every completion handler wait has a timeout.

import (
	"errors"
	"image"
	"math"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

const (
	sckTimeout      = 10 * time.Second
	sckStopTimeout  = 5 * time.Second
	sckOutputScreen = 0 // SCStreamOutputTypeScreen
)

var (
	sendF32Once sync.Once
	sendF32     func(obj, sel uintptr, args ...any) float32
)

// msgF32 sends a float-returning message (SCContentFilter.pointPixelScale).
func msgF32(obj uintptr, name string) float32 {
	sendF32Once.Do(func() { purego.RegisterFunc(&sendF32, msgSendAddr) })
	return sendF32(obj, sel(name))
}

// ScreenCapture returns the ScreenCaptureKit capturer (ErrNoCapture before
// macOS 12.3). w is not needed: our own windows are told apart by process.
func (b *CaptureBackend) ScreenCapture(w ptypes.Window) (ptypes.ScreenCapturer, error) {
	if err := loadCapture(); err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	if !sckLoaded {
		return nil, errors.Join(ptypes.ErrNoCapture, errors.New("darwin capture: ScreenCaptureKit not available"))
	}
	return sckCapturer{}, nil
}

type sckCapturer struct{}

// SystemPicker is false: sources are listed for the browser's picker.
func (sckCapturer) SystemPicker() bool { return false }

// shareableContent fetches the on-screen displays and windows (+1
// retained SCShareableContent).
func shareableContent() (uintptr, error) {
	type result struct {
		content uintptr
		err     *nsError
	}
	r, err := awaitCompletion(sigBlockObjError, sckTimeout,
		func(blk uintptr) error {
			msg(class("SCShareableContent"), "getShareableContentExcludingDesktopWindows:onScreenWindowsOnly:completionHandler:",
				true, true, blk)
			return nil
		},
		func(a1, a2, _ uintptr) result {
			if a1 != 0 {
				return result{content: retain(a1)}
			}
			return result{err: readNSError(a2)}
		},
		func(r result) { release(r.content) })
	if err != nil {
		return 0, errors.Join(ptypes.ErrDeviceBusy, err)
	}
	if r.content == 0 {
		if r.err == nil {
			return 0, ptypes.ErrNoCapture
		}
		return 0, errors.Join(sckError(r.err.code, true), r.err)
	}
	return r.content, nil
}

// withContent runs fn with fresh shareable content inside an autorelease
// pool, after checking the screen-recording permission.
func withContent(fn func(content uintptr) error) error {
	if err := requestScreenCapture(); err != nil {
		return err
	}
	content, err := shareableContent()
	if err != nil {
		return err
	}
	capPool(func() {
		defer release(content)
		err = fn(content)
	})
	return err
}

func displayPixels(id uint32) (int, int) {
	mode := cgDisplayCopyDisplayMode(id)
	if mode == 0 {
		return 0, 0
	}
	defer cgDisplayModeRelease(mode)
	return int(cgDisplayModeGetPixelWidth(mode)), int(cgDisplayModeGetPixelHeight(mode))
}

// displayScale is the pixel/point ratio of an SCDisplay.
func displayScale(d uintptr) float64 {
	pw, _ := displayPixels(uint32(msg(d, "displayID")))
	if wpt := int64(msg(d, "width")); wpt > 0 && pw > 0 {
		return float64(pw) / float64(wpt)
	}
	return 1
}

// Sources lists the displays, then the windows of other applications.
// Without the screen-recording permission it asks for it (the system
// prompt, once per app) and returns ErrCaptureDenied.
func (sckCapturer) Sources() ([]ptypes.DisplaySource, error) {
	var out []ptypes.DisplaySource
	err := withContent(func(content uintptr) error {
		for i, d := range nsArray(msg(content, "displays"), ptypes.MaxDisplaySources) {
			fr := msgRect(d, "frame")
			out = append(out, ptypes.DisplaySource{
				ID:     sourceID(ptypes.DisplayMonitor, uint32(msg(d, "displayID"))),
				Kind:   ptypes.DisplayMonitor,
				Title:  i18n.T("platform_capture.screen_n", "Screen {n}", "n", i+1),
				Bounds: cgRect(fr.X, fr.Y, fr.W, fr.H),
			})
		}
		pid := int32(syscall.Getpid())
		for _, w := range nsArray(msg(content, "windows"), 4*ptypes.MaxDisplaySources) {
			if len(out) >= ptypes.MaxDisplaySources {
				break
			}
			if int64(msg(w, "windowLayer")) != 0 {
				continue // menus, the Dock, overlays
			}
			app := msg(w, "owningApplication")
			appName := ""
			if app != 0 {
				if int32(msg(app, "processID")) == pid {
					continue
				}
				appName = labelString(msg(app, "applicationName"), ptypes.MaxDeviceLabel)
			}
			fr := msgRect(w, "frame")
			if fr.W < 40 || fr.H < 40 {
				continue
			}
			title := windowTitle(appName, labelString(msg(w, "title"), ptypes.MaxDeviceLabel))
			if title == "" {
				continue
			}
			out = append(out, ptypes.DisplaySource{
				ID:     sourceID(ptypes.DisplayWindow, uint32(msg(w, "windowID"))),
				Kind:   ptypes.DisplayWindow,
				Title:  title,
				Bounds: cgRect(fr.X, fr.Y, fr.W, fr.H),
			})
		}
		return nil
	})
	return out, err
}

// sckSource is a display or window found in shareable content (borrowed).
type sckSource struct {
	kind       ptypes.DisplayKind
	obj        uintptr // SCDisplay or SCWindow
	wPt, hPt   float64 // size in points
	scale      float64 // pixels per point
	pixW, pixH int     // native pixel size (displays)
}

// findSource looks id up in content ("" = the first display).
func findSource(content uintptr, id string) (sckSource, error) {
	kind, num, ok := ptypes.DisplayMonitor, uint32(0), true
	if id != "" {
		if kind, num, ok = parseSourceID(id); !ok {
			return sckSource{}, ptypes.ErrDeviceNotFound
		}
	}
	displays := nsArray(msg(content, "displays"), ptypes.MaxDisplaySources)
	if kind == ptypes.DisplayMonitor {
		for _, d := range displays {
			if id != "" && uint32(msg(d, "displayID")) != num {
				continue
			}
			s := sckSource{kind: kind, obj: d, wPt: float64(int64(msg(d, "width"))), hPt: float64(int64(msg(d, "height")))}
			s.pixW, s.pixH = displayPixels(uint32(msg(d, "displayID")))
			s.scale = displayScale(d)
			return s, nil
		}
		return sckSource{}, ptypes.ErrDeviceNotFound
	}
	pid := int32(syscall.Getpid())
	for _, w := range nsArray(msg(content, "windows"), 4096) {
		if uint32(msg(w, "windowID")) != num {
			continue
		}
		if app := msg(w, "owningApplication"); app != 0 && int32(msg(app, "processID")) == pid {
			return sckSource{}, ptypes.ErrDeviceNotFound // never our own windows
		}
		fr := msgRect(w, "frame")
		s := sckSource{kind: kind, obj: w, wPt: fr.W, hPt: fr.H, scale: 1}
		if len(displays) > 0 {
			s.scale = displayScale(displays[0])
		}
		return s, nil
	}
	return sckSource{}, ptypes.ErrDeviceNotFound
}

// newFilter builds a +1 SCContentFilter for a source (displays include
// every window, ours too) and refines the pixel scale where macOS says it.
func newFilter(content uintptr, s *sckSource) uintptr {
	cls := class("SCContentFilter")
	if cls == 0 {
		return 0
	}
	var f uintptr
	if s.kind == ptypes.DisplayMonitor {
		// Our own windows stay in a whole-screen share, as in Chromium
		// and on the other platforms: the usual case is presenting
		// something in the browser, and leaving it out shows a hole.
		// (They are still left out of the window list; the picker
		// offers the tab instead.)
		f = msg(msg(cls, "alloc"), "initWithDisplay:excludingWindows:", s.obj, msg(class("NSArray"), "array"))
	} else {
		f = msg(msg(cls, "alloc"), "initWithDesktopIndependentWindow:", s.obj)
	}
	if f != 0 && msgBool(f, "respondsToSelector:", sel("pointPixelScale")) {
		if sc := float64(msgF32(f, "pointPixelScale")); sc > 0 && sc <= 8 {
			s.scale = sc
		}
	}
	return f
}

// pixelSize is the stream size for a source.
func (s *sckSource) pixelSize() (int, int, bool) {
	if s.kind == ptypes.DisplayMonitor && s.pixW > 0 && s.pixH > 0 {
		return streamSize(float64(s.pixW), float64(s.pixH), 1)
	}
	return streamSize(s.wPt, s.hPt, s.scale)
}

// ---------------------------------------------------------------- thumbnails

// Thumbnail captures one image of a source scaled to fit max.
func (sckCapturer) Thumbnail(id string, max image.Point) (*image.RGBA, error) {
	if max.X <= 0 || max.Y <= 0 || max.X > ptypes.MaxVideoDimension || max.Y > ptypes.MaxVideoDimension {
		return nil, ptypes.ErrCaptureFormat
	}
	if _, _, ok := parseSourceID(id); !ok {
		return nil, ptypes.ErrDeviceNotFound
	}
	var img *image.RGBA
	err := withContent(func(content uintptr) error {
		src, err := findSource(content, id)
		if err != nil {
			return err
		}
		pw, ph, ok := src.pixelSize()
		if !ok {
			return ptypes.ErrCaptureFormat
		}
		size := fitSize(image.Pt(pw, ph), max)
		cg, err := sourceImage(content, &src, id, size)
		if err != nil {
			return err
		}
		defer cgImageRelease(cg)
		img = cgImageToRGBA(cg, size)
		if img == nil {
			return ptypes.ErrCaptureFormat
		}
		return nil
	})
	return img, err
}

// sourceImage returns a +1 CGImage of the source at about size.
func sourceImage(content uintptr, src *sckSource, id string, size image.Point) (uintptr, error) {
	if mgr := class("SCScreenshotManager"); mgr != 0 {
		filter := newFilter(content, src)
		if filter == 0 {
			return 0, ptypes.ErrNoCapture
		}
		defer release(filter)
		cfg := allocInit("SCStreamConfiguration")
		if cfg == 0 {
			return 0, ptypes.ErrNoCapture
		}
		defer release(cfg)
		msg(cfg, "setWidth:", uint64(size.X))
		msg(cfg, "setHeight:", uint64(size.Y))
		msg(cfg, "setShowsCursor:", false)
		type result struct {
			img uintptr
			err *nsError
		}
		r, err := awaitCompletion(sigBlockImageErr, sckTimeout,
			func(blk uintptr) error {
				msg(mgr, "captureImageWithFilter:configuration:completionHandler:", filter, cfg, blk)
				return nil
			},
			func(a1, a2, _ uintptr) result {
				if a1 != 0 {
					return result{img: retain(a1)}
				}
				return result{err: readNSError(a2)}
			},
			func(r result) {
				if r.img != 0 {
					cgImageRelease(r.img)
				}
			})
		if err != nil {
			return 0, errors.Join(ptypes.ErrDeviceBusy, err)
		}
		if r.img == 0 {
			if r.err == nil {
				return 0, ptypes.ErrNoCapture
			}
			return 0, errors.Join(sckError(r.err.code, true), r.err)
		}
		return r.img, nil
	}
	_, num, _ := parseSourceID(id)
	var cg uintptr
	switch {
	case src.kind == ptypes.DisplayWindow && cgWindowListCreateImage != nil:
		// kCGWindowListOptionIncludingWindow, kCGWindowImageBoundsIgnoreFraming|NominalResolution
		cg = cgWindowListCreateImage(nsRect{X: math.Inf(1), Y: math.Inf(1)}, 1<<3, num, 1|1<<4)
	case src.kind == ptypes.DisplayMonitor && cgDisplayCreateImage != nil:
		cg = cgDisplayCreateImage(num)
	default:
		return 0, ptypes.ErrNoCapture
	}
	if cg == 0 {
		return 0, ptypes.ErrDeviceNotFound
	}
	return cg, nil
}

// cgImageToRGBA draws img scaled into an opaque RGBA image of size.
func cgImageToRGBA(img uintptr, size image.Point) *image.RGBA {
	if img == 0 || size.X <= 0 || size.Y <= 0 || size.X > ptypes.MaxVideoDimension || size.Y > ptypes.MaxVideoDimension {
		return nil
	}
	out := image.NewRGBA(image.Rect(0, 0, size.X, size.Y))
	cs := uintptr(0)
	if kCGColorSpaceSRGB != 0 {
		cs = cgColorSpaceCreateWithName(kCGColorSpaceSRGB)
	}
	if cs == 0 {
		cs = cgColorSpaceCreateDeviceRGB()
	}
	if cs == 0 {
		return nil
	}
	defer cfRelease(cs)
	const kCGImageAlphaNoneSkipLast = 5
	ctx := cgBitmapContextCreate(unsafe.Pointer(&out.Pix[0]), uintptr(size.X), uintptr(size.Y), 8,
		uintptr(out.Stride), cs, kCGImageAlphaNoneSkipLast)
	if ctx == 0 {
		return nil
	}
	cgContextSetInterpolationQuality(ctx, 3) // kCGInterpolationHigh
	cgContextDrawImage(ctx, nsRect{0, 0, float64(size.X), float64(size.Y)}, img)
	cgContextRelease(ctx)
	for i := 3; i < len(out.Pix); i += 4 {
		out.Pix[i] = 0xff
	}
	return out
}

// ---------------------------------------------------------------- capture

// sckCapture is an open SCStream.
type sckCapture struct {
	videoSession
	stream, output, filter, config, queue uintptr // retained
	running                               bool
	openDone                              chan struct{}
}

var (
	sckOutputs objRegistry[*sckCapture] // BrowserGoSCKOutput instance -> capture

	sckOutputOnce sync.Once
	sckOutputCls  uintptr
	sckOutputErr  error
)

func sckOutputClass() (uintptr, error) {
	sckOutputOnce.Do(func() {
		sckOutputCls, sckOutputErr = defineClass("BrowserGoSCKOutput", "NSObject",
			[]string{"SCStreamOutput", "SCStreamDelegate"},
			[]method{
				{selSCKSample.sel, sckSampleCallback, selSCKSample.types},
				{selSCKStopped.sel, sckStoppedCallback, selSCKStopped.types},
			})
	})
	return sckOutputCls, sckOutputErr
}

// sckSampleCallback runs on the capture's queue. Idle and blank frames
// carry no image buffer and are skipped.
func sckSampleCallback(self, cmd, stream, sb, typ uintptr) {
	defer func() { recover() }()
	if int64(typ) != sckOutputScreen || sb == 0 {
		return
	}
	c, ok := sckOutputs.get(self)
	if !ok {
		return
	}
	c.deliverPixelBuffer(cmSampleBufferGetImageBuffer(sb), hostCaptureTime(sb))
}

// sckStoppedCallback: the stream stopped with an error.
func sckStoppedCallback(self, cmd, stream, nserr uintptr) {
	defer func() { recover() }()
	c, ok := sckOutputs.get(self)
	if !ok {
		return
	}
	err := error(ptypes.ErrDeviceLost)
	if e := readNSError(nserr); e != nil {
		err = errors.Join(sckError(e.code, false), e)
	}
	c.end(err)
}

// Open starts capturing a source ("" = the first display) at up to fps
// frames a second, with or without the cursor. Frames are BGRA at the
// source's pixel size (bounded by MaxVideoDimension).
func (sckCapturer) Open(id string, fps float64, cursor bool) (ptypes.VideoCapture, error) {
	if !(fps > 0) {
		fps = 30
	}
	fps = math.Min(math.Max(fps, 1), ptypes.MaxVideoFPS)
	cls, err := sckOutputClass()
	if err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	c := &sckCapture{videoSession: newVideoSession(), openDone: make(chan struct{})}
	c.teardown = c.release
	defer close(c.openDone)
	err = withContent(func(content uintptr) error {
		src, err := findSource(content, id)
		if err != nil {
			return err
		}
		w, h, ok := src.pixelSize()
		if c.filter = newFilter(content, &src); c.filter == 0 {
			return ptypes.ErrNoCapture
		}
		if w2, h2, ok2 := src.pixelSize(); ok2 { // the filter may refine the scale
			w, h, ok = w2, h2, true
		}
		if !ok {
			return ptypes.ErrCaptureFormat
		}
		if c.config = allocInit("SCStreamConfiguration"); c.config == 0 {
			return ptypes.ErrNoCapture
		}
		msg(c.config, "setWidth:", uint64(w))
		msg(c.config, "setHeight:", uint64(h))
		msg(c.config, "setMinimumFrameInterval:", frameInterval(fps))
		msg(c.config, "setPixelFormat:", cvPixBGRA)
		msg(c.config, "setShowsCursor:", cursor)
		msg(c.config, "setQueueDepth:", int64(5))
		c.format = ptypes.VideoFormat{Width: w, Height: h, FPS: fps, Pix: ptypes.PixBGRA}

		if c.output = msg(msg(cls, "alloc"), "init"); c.output == 0 {
			return ptypes.ErrNoCapture
		}
		sckOutputs.put(c.output, c)
		label := []byte(brand.AppID + ".screen\x00")
		if c.queue = dispatchQueueCreate(&label[0], 0); c.queue == 0 {
			return ptypes.ErrNoCapture
		}
		c.stream = msg(msg(class("SCStream"), "alloc"), "initWithFilter:configuration:delegate:", c.filter, c.config, c.output)
		if c.stream == 0 {
			return ptypes.ErrNoCapture
		}
		var nserr uintptr
		if !msgBool(c.stream, "addStreamOutput:type:sampleHandlerQueue:error:", c.output, int64(sckOutputScreen), c.queue, unsafe.Pointer(&nserr)) {
			if e := readNSError(nserr); e != nil {
				return errors.Join(sckError(e.code, true), e)
			}
			return ptypes.ErrNoCapture
		}
		return nil
	})
	if err == nil {
		err = c.start()
	}
	if err != nil {
		c.end(err)
		return nil, err
	}
	return c, nil
}

// start runs startCaptureWithCompletionHandler: and waits for it.
func (c *sckCapture) start() error {
	e, err := awaitCompletion(sigBlockError, sckTimeout,
		func(blk uintptr) error {
			msg(c.stream, "startCaptureWithCompletionHandler:", blk)
			return nil
		},
		func(a1, _, _ uintptr) *nsError { return readNSError(a1) },
		nil)
	if err != nil {
		return errors.Join(ptypes.ErrDeviceBusy, err)
	}
	if e != nil {
		return errors.Join(sckError(e.code, true), e)
	}
	c.running = true
	return nil
}

// release stops the stream and frees everything (teardown goroutine).
func (c *sckCapture) release() {
	<-c.openDone
	if c.stream != 0 && c.running {
		awaitCompletion(sigBlockError, sckStopTimeout,
			func(blk uintptr) error {
				msg(c.stream, "stopCaptureWithCompletionHandler:", blk)
				return nil
			},
			func(a1, _, _ uintptr) bool { return a1 == 0 },
			nil)
	}
	drainQueue(c.queue, sckStopTimeout)
	sckOutputs.del(c.output)
	withPool(func() { // -dealloc may autorelease
		for _, o := range []uintptr{c.stream, c.output, c.filter, c.config} {
			release(o)
		}
	})
	if c.queue != 0 {
		dispatchRelease(c.queue)
	}
	c.stream, c.output, c.filter, c.config, c.queue = 0, 0, 0, 0, 0
}
