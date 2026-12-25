//go:build windows

package winprint

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"browser/internal/printraster"
)

var (
	winspool = syscall.NewLazyDLL("winspool.drv")
	gdi32    = syscall.NewLazyDLL("gdi32.dll")

	procEnumPrintersW       = winspool.NewProc("EnumPrintersW")
	procGetDefaultPrinterW  = winspool.NewProc("GetDefaultPrinterW")
	procOpenPrinterW        = winspool.NewProc("OpenPrinterW")
	procClosePrinter        = winspool.NewProc("ClosePrinter")
	procGetPrinterW         = winspool.NewProc("GetPrinterW")
	procDeviceCapabilitiesW = winspool.NewProc("DeviceCapabilitiesW")
	procDocumentPropertiesW = winspool.NewProc("DocumentPropertiesW")

	procCreateDCW        = gdi32.NewProc("CreateDCW")
	procDeleteDC         = gdi32.NewProc("DeleteDC")
	procGetDeviceCaps    = gdi32.NewProc("GetDeviceCaps")
	procStartDocW        = gdi32.NewProc("StartDocW")
	procEndDoc           = gdi32.NewProc("EndDoc")
	procAbortDoc         = gdi32.NewProc("AbortDoc")
	procStartPage        = gdi32.NewProc("StartPage")
	procEndPage          = gdi32.NewProc("EndPage")
	procStretchDIBits    = gdi32.NewProc("StretchDIBits")
	procSetStretchBltMod = gdi32.NewProc("SetStretchBltMode")
)

const (
	printerEnumLocal       = 0x2
	printerEnumConnections = 0x4

	dmOutBuffer = 2
	dmInBuffer  = 8
	idOK        = 1

	dcPapers          = 2
	dcPaperSize       = 3
	dcBins            = 6
	dcDuplex          = 7
	dcBinNames        = 12
	dcEnumResolutions = 13
	dcPaperNames      = 16
	dcCopies          = 18
	dcCollate         = 22
	dcColorDevice     = 32

	horzRes         = 8
	vertRes         = 10
	logPixelsX      = 88
	logPixelsY      = 90
	physicalWidth   = 110
	physicalHeight  = 111
	physicalOffsetX = 112
	physicalOffsetY = 113

	dibRGBColors = 0
	srcCopy      = 0x00CC0020
	colorOnColor = 3

	maxCapCount = 4096 // a capability with more entries is ignored (buffer size)
	maxEnumBuf  = 4 << 20
	cacheTTL    = time.Minute
)

const ptrSize = int(unsafe.Sizeof(uintptr(0)))

// alignedBytes returns n zero bytes, 8-byte aligned (DEVMODEW and the
// spooler's structures want natural alignment).
func alignedBytes(n int) []byte {
	if n <= 0 {
		n = 1
	}
	u := make([]uint64, (n+7)/8)
	return unsafe.Slice((*byte)(unsafe.Pointer(&u[0])), n)
}

// readPtr reads a pointer-sized little-endian value.
func readPtr(b []byte, off int) uintptr {
	if ptrSize == 8 {
		return uintptr(binary.LittleEndian.Uint64(b[off:]))
	}
	return uintptr(binary.LittleEndian.Uint32(b[off:]))
}

// strAt reads the NUL-terminated UTF-16 string a spooler structure points
// at, which must lie inside buf (else "").
func strAt(buf []byte, p uintptr) string {
	if p == 0 || len(buf) == 0 {
		return ""
	}
	base := uintptr(unsafe.Pointer(&buf[0]))
	if p < base || p >= base+uintptr(len(buf)) {
		return ""
	}
	off := int(p - base)
	var u []uint16
	for i := off; i+1 < len(buf) && len(u) < 512; i += 2 {
		c := binary.LittleEndian.Uint16(buf[i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return syscall.UTF16ToString(u)
}

func utf16Ptr(s string) (*uint16, error) {
	if s == "" || len(s) > 1024 || strings.IndexByte(s, 0) >= 0 {
		return nil, errors.New("winprint: bad printer name")
	}
	return syscall.UTF16PtrFromString(s)
}

// enumPrinterNames lists the local and connected queues (level 4: fast,
// no round trip to print servers).
func enumPrinterNames() ([]string, error) {
	var need, count uint32
	procEnumPrintersW.Call(printerEnumLocal|printerEnumConnections, 0, 4, 0, 0,
		uintptr(unsafe.Pointer(&need)), uintptr(unsafe.Pointer(&count)))
	if need == 0 {
		return nil, nil
	}
	for try := 0; try < 3; try++ {
		if need > maxEnumBuf {
			return nil, errors.New("winprint: printer list too large")
		}
		buf := alignedBytes(int(need))
		r, _, e := procEnumPrintersW.Call(printerEnumLocal|printerEnumConnections, 0, 4,
			uintptr(unsafe.Pointer(&buf[0])), uintptr(need), uintptr(unsafe.Pointer(&need)), uintptr(unsafe.Pointer(&count)))
		if r == 0 {
			if e == syscall.ERROR_INSUFFICIENT_BUFFER {
				continue // the list grew
			}
			return nil, fmt.Errorf("winprint: EnumPrinters: %v", e)
		}
		// PRINTER_INFO_4W: pPrinterName, pServerName, Attributes
		size := 3 * ptrSize // two pointers and a DWORD padded to pointer alignment
		var out []string
		for i := 0; i < int(count) && (i+1)*size <= len(buf) && len(out) < MaxPrinters; i++ {
			if name := strAt(buf, readPtr(buf, i*size)); name != "" {
				out = append(out, name)
			}
		}
		runtime.KeepAlive(buf)
		return out, nil
	}
	return nil, errors.New("winprint: EnumPrinters kept growing")
}

func defaultPrinterName() string {
	var n uint32
	procGetDefaultPrinterW.Call(0, uintptr(unsafe.Pointer(&n)))
	if n == 0 || n > 4096 {
		return ""
	}
	buf := make([]uint16, n)
	r, _, _ := procGetDefaultPrinterW.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	if r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf)
}

type hprinter uintptr

func openPrinter(name *uint16) (hprinter, error) {
	var h hprinter
	r, _, e := procOpenPrinterW.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&h)), 0)
	if r == 0 || h == 0 {
		return 0, fmt.Errorf("winprint: OpenPrinter: %v", e)
	}
	return h, nil
}

func (h hprinter) close() { procClosePrinter.Call(uintptr(h)) }

// portName returns the queue's port (PRINTER_INFO_5W), "" if unknown.
func (h hprinter) portName() string {
	var need uint32
	procGetPrinterW.Call(uintptr(h), 5, 0, 0, uintptr(unsafe.Pointer(&need)))
	if need == 0 || need > 64<<10 {
		return ""
	}
	buf := alignedBytes(int(need))
	r, _, _ := procGetPrinterW.Call(uintptr(h), 5, uintptr(unsafe.Pointer(&buf[0])), uintptr(need), uintptr(unsafe.Pointer(&need)))
	if r == 0 || len(buf) < 2*ptrSize {
		return ""
	}
	s := strAt(buf, readPtr(buf, ptrSize)) // pPortName
	runtime.KeepAlive(buf)
	return s
}

// defaultDevmode returns the driver's default DEVMODEW for the queue.
func (h hprinter) defaultDevmode(name *uint16) (devmode, error) {
	r, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(name)), 0, 0, 0)
	n := int(int32(r))
	if n < devmodeSize-64 || n > maxDevmode {
		return nil, errors.New("winprint: bad DEVMODE size from the driver")
	}
	// slack for drivers that write a little past what they asked for
	buf := alignedBytes(n + 1024)
	r, _, _ = procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&buf[0])), 0, dmOutBuffer)
	if int32(r) != idOK || !validDevmode(buf) {
		return nil, errors.New("winprint: the driver returned no usable DEVMODE")
	}
	return devmode(buf), nil
}

// mergeDevmode lets the driver validate in (DM_IN_BUFFER|DM_OUT_BUFFER);
// in itself when the driver refuses.
func (h hprinter) mergeDevmode(name *uint16, in devmode) devmode {
	out := alignedBytes(len(in))
	r, _, _ := procDocumentPropertiesW.Call(0, uintptr(h), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(&out[0])),
		uintptr(unsafe.Pointer(&in[0])), dmInBuffer|dmOutBuffer)
	if int32(r) != idOK || !validDevmode(out) {
		return in
	}
	return devmode(out)
}

// deviceCap calls DeviceCapabilitiesW for a capability whose output is
// elem bytes per entry (0: a plain value).
func deviceCap(name, port *uint16, capability int, elem int) (int, []byte) {
	call := func(out unsafe.Pointer) int {
		r, _, _ := procDeviceCapabilitiesW.Call(uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(port)), uintptr(capability), uintptr(out), 0)
		return int(int32(r))
	}
	n := call(nil)
	if elem == 0 || n <= 0 {
		return n, nil
	}
	if n > maxCapCount {
		return -1, nil
	}
	buf := alignedBytes(n * elem)
	m := call(unsafe.Pointer(&buf[0]))
	runtime.KeepAlive(buf)
	if m <= 0 {
		return m, nil
	}
	return min(m, n), buf
}

// queryPrinter reads one queue's capabilities.
func queryPrinter(name string) (Printer, error) {
	p := Printer{Name: name}
	n16, err := utf16Ptr(name)
	if err != nil {
		return p, err
	}
	var port *uint16
	if h, err := openPrinter(n16); err == nil {
		if s := h.portName(); s != "" {
			port, _ = utf16Ptr(s)
		}
		if dm, err := h.defaultDevmode(n16); err == nil && dm.fields()&dmPaperSize != 0 {
			p.DefaultPaper = int(dm.i16(dmOffPaperSize))
		}
		h.close()
	}
	nIDs, ids := deviceCap(n16, port, dcPapers, 2)
	if nIDs < 0 {
		return p, errors.New("winprint: DeviceCapabilities failed")
	}
	nSz, sizes := deviceCap(n16, port, dcPaperSize, 8)
	nNames, names := deviceCap(n16, port, dcPaperNames, 128)
	p.Papers = buildPapers(parseWords(ids, nIDs), parseNames(names, max(nNames, 0), 64), parsePoints(sizes, max(nSz, 0)))
	if v, _ := deviceCap(n16, port, dcDuplex, 0); v == 1 {
		p.Duplex = true
	}
	if v, _ := deviceCap(n16, port, dcColorDevice, 0); v == 1 {
		p.Color = true
	}
	if v, _ := deviceCap(n16, port, dcCollate, 0); v == 1 {
		p.Collate = true
	}
	if v, _ := deviceCap(n16, port, dcCopies, 0); v > 1 {
		p.MaxCopies = min(v, maxCopies)
	}
	if n, b := deviceCap(n16, port, dcEnumResolutions, 8); n > 0 {
		p.Resolutions = buildResolutions(parsePoints(b, n))
	}
	nb, bins := deviceCap(n16, port, dcBins, 2)
	nbn, binNames := deviceCap(n16, port, dcBinNames, 48)
	if nb > 0 && nbn > 0 {
		p.Bins = buildBins(parseWords(bins, nb), parseNames(binNames, nbn, 24))
	}
	return p, nil
}

// Capability cache and single-flight enumeration: Printers runs when the
// print dialog opens, and a slow driver must not stall the next opening.

type capEntry struct {
	p   Printer
	err error
	at  time.Time
}

type flight struct {
	done chan struct{}
	ps   []Printer
	err  error
}

var (
	mu       sync.Mutex
	cur      *flight
	capCache = map[string]capEntry{}
)

func cachedPrinter(name string) (Printer, error) {
	mu.Lock()
	e, ok := capCache[name]
	mu.Unlock()
	if ok && time.Since(e.at) < cacheTTL {
		return e.p, e.err
	}
	p, err := queryPrinter(name)
	mu.Lock()
	if len(capCache) > 4*MaxPrinters {
		capCache = map[string]capEntry{}
	}
	capCache[name] = capEntry{p, err, time.Now()}
	mu.Unlock()
	return p, err
}

func enumerate() ([]Printer, error) {
	names, err := enumPrinterNames()
	if err != nil {
		return nil, err
	}
	def := defaultPrinterName()
	var out []Printer
	for _, n := range names {
		p, err := cachedPrinter(n)
		if err != nil {
			continue // a broken or unreachable queue: skip it
		}
		p.Default = n == def
		out = append(out, p)
	}
	return out, nil
}

// Printers lists the spooler's queues with their capabilities. It returns
// when ctx ends even if a driver is slow (the enumeration then finishes in
// the background and fills the cache).
func Printers(ctx context.Context) ([]Printer, error) {
	mu.Lock()
	f := cur
	if f == nil {
		f = &flight{done: make(chan struct{})}
		cur = f
		go func() {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			ps, err := enumerate()
			mu.Lock()
			f.ps, f.err = ps, err
			cur = nil
			mu.Unlock()
			close(f.done)
		}()
	}
	mu.Unlock()
	select {
	case <-f.done:
		return f.ps, f.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Print prints a PDF document on the named queue (see the package
// comment). It blocks until the spooler has the whole job.
func Print(ctx context.Context, printer string, pdf []byte, o JobOptions) (err error) {
	n16, err := utf16Ptr(printer)
	if err != nil {
		return err
	}
	if len(pdf) == 0 {
		return errors.New("winprint: empty document")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	p, err := cachedPrinter(printer)
	if err != nil {
		return err
	}
	h, err := openPrinter(n16)
	if err != nil {
		return err
	}
	dm, err := h.defaultDevmode(n16)
	if err == nil {
		dm.apply(o, &p)
		dm = h.mergeDevmode(n16, dm)
	}
	h.close()
	drv, _ := syscall.UTF16PtrFromString("WINSPOOL")
	// dm's address is converted in the call expression (nil without a
	// DEVMODE) so that LazyProc.Call's uintptrescapes keeps it alive.
	hdc, _, e := procCreateDCW.Call(uintptr(unsafe.Pointer(drv)), uintptr(unsafe.Pointer(n16)), 0,
		uintptr(unsafe.Pointer(unsafe.SliceData(dm))))
	if hdc == 0 {
		return fmt.Errorf("winprint: CreateDC: %v", e)
	}
	defer procDeleteDC.Call(hdc)
	caps := func(i int) int {
		r, _, _ := procGetDeviceCaps.Call(hdc, uintptr(i))
		return int(int32(r))
	}
	dc := deviceCaps{dpiX: caps(logPixelsX), dpiY: caps(logPixelsY), physW: caps(physicalWidth), physH: caps(physicalHeight),
		offX: caps(physicalOffsetX), offY: caps(physicalOffsetY), horzRes: caps(horzRes), vertR: caps(vertRes)}
	if !dc.valid() {
		return errors.New("winprint: the printer reports an unusable page geometry")
	}
	title, _ := syscall.UTF16PtrFromString(docName(o.Title))
	di := docInfo{cbSize: int32(unsafe.Sizeof(docInfo{})), docName: title}
	if o.OutputFile != "" {
		if di.output, err = utf16Ptr(o.OutputFile); err != nil {
			return errors.New("winprint: bad output file name")
		}
	}
	if r, _, e := procStartDocW.Call(hdc, uintptr(unsafe.Pointer(&di))); int32(r) <= 0 {
		return fmt.Errorf("winprint: StartDoc: %v", e)
	}
	done := false
	defer func() {
		if !done {
			procAbortDoc.Call(hdc)
		}
	}()
	procSetStretchBltMod.Call(hdc, colorOnColor)
	passes, repeats := copyPlan(o, &p)
	var buf []byte
	bih := alignedBytes(40) // BITMAPINFOHEADER, DWORD aligned
	for pass := 0; pass < passes; pass++ {
		// a driver that kept the paper portrait (it ignored dmOrientation)
		// gets landscape pages turned onto it rather than shrunk
		ro := printraster.Options{DPI: renderDPI(dc), Portrait: dc.physW < dc.physH}
		err := printraster.RenderOpts(ctx, pdf, ro, func(pg printraster.Page) error {
			for r := 0; r < repeats; r++ {
				if err := drawPage(ctx, hdc, pg, dc, &buf, bih); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	if r, _, e := procEndDoc.Call(hdc); int32(r) <= 0 {
		return fmt.Errorf("winprint: EndDoc: %v", e)
	}
	done = true
	return nil
}

// docInfo is DOCINFOW.
type docInfo struct {
	cbSize   int32
	docName  *uint16
	output   *uint16
	datatype *uint16
	fwType   uint32
}

func drawPage(ctx context.Context, hdc uintptr, pg printraster.Page, dc deviceCaps, buf *[]byte, bih []byte) error {
	if r, _, e := procStartPage.Call(hdc); int32(r) <= 0 {
		return fmt.Errorf("winprint: StartPage: %v", e)
	}
	img := pg.Img
	w, h := img.Rect.Dx(), img.Rect.Dy()
	dst := placePage(pg.WPt, pg.HPt, dc)
	for _, b := range bands(h, dst, bandRows) {
		if err := ctx.Err(); err != nil {
			return err
		}
		*buf = toBGR(img.Pix, img.Stride, w, b.y0, b.y1, *buf)
		hdr := bitmapInfoHeader(w, b.y1-b.y0)
		copy(bih, hdr[:])
		r, _, e := procStretchDIBits.Call(hdc,
			uintptr(dst.x), uintptr(b.dy), uintptr(dst.w), uintptr(b.dh),
			0, 0, uintptr(w), uintptr(b.y1-b.y0),
			uintptr(unsafe.Pointer(&(*buf)[0])), uintptr(unsafe.Pointer(&bih[0])), dibRGBColors, srcCopy)
		if int32(r) == 0 || int32(r) == -1 {
			return fmt.Errorf("winprint: StretchDIBits: %v", e)
		}
	}
	if r, _, e := procEndPage.Call(hdc); int32(r) <= 0 {
		return fmt.Errorf("winprint: EndPage: %v", e)
	}
	return nil
}
