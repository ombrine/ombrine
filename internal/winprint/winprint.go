// Package winprint prints to Windows spooler printers through GDI, with
// no cgo: winspool.drv and gdi32.dll are called through syscall.
//
// Printers lists the queues (EnumPrintersW) with their capabilities
// (DeviceCapabilitiesW: paper sizes, duplex, colour, copies, collate,
// resolutions, paper sources). Print takes the PDF the engine produced,
// renders each page with internal/printraster at the device resolution
// (at most MaxDPI) and draws it with StretchDIBits in horizontal bands,
// mapped 1:1 onto the physical paper; job options go into the driver's
// DEVMODEW (DocumentPropertiesW). Every driver accepts GDI, so this works
// for any installed printer, at the cost of sending a raster.
//
// The portable parts (DEVMODEW layout, capability buffers, placement and
// band math, pixel conversion) are in files without build tags and are
// tested on every OS; the syscalls are in winprint_windows.go. On other
// systems Printers returns no printers and Print fails.
package winprint

import (
	"encoding/binary"
	"errors"
	"math"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Limits: printer drivers are third-party code, so everything they return
// is bounded.
const (
	MaxPrinters    = 64
	maxPapers      = 256
	maxBins        = 64
	maxResolutions = 64
	maxDevmode     = 256 << 10 // dmSize + dmDriverExtra
	maxNameRunes   = 64
	MaxDPI         = 600
	maxCopies      = 999
	bandRows       = 256 // rows per StretchDIBits call
)

// ErrUnsupported is returned by Print on systems other than Windows.
var ErrUnsupported = errors.New("winprint: printing through the Windows spooler is only available on Windows")

// Paper is a paper size a printer takes.
type Paper struct {
	Name string  // the driver's name ("A4", "Letter")
	ID   int     // DMPAPER_* or driver form number (dmPaperSize)
	W, H float64 // portrait size, mm
}

// Bin is a paper source.
type Bin struct {
	Name string
	ID   int // DMBIN_* (dmDefaultSource)
}

// Printer is a spooler queue and its capabilities.
type Printer struct {
	Name         string
	Default      bool
	Papers       []Paper
	DefaultPaper int // ID of the driver's default paper (0: unknown)
	Duplex       bool
	Color        bool
	Collate      bool
	MaxCopies    int   // 0: unknown (the driver does not do copies)
	Resolutions  []int // dpi, ascending, distinct
	Bins         []Bin
}

// Duplex modes of JobOptions.
const (
	DuplexOff   = 0
	DuplexLong  = 1 // bound on the long edge (DMDUP_VERTICAL)
	DuplexShort = 2 // bound on the short edge (DMDUP_HORIZONTAL)
)

// JobOptions are the job settings; zero values keep the driver default.
type JobOptions struct {
	Title     string
	Copies    int // <= 1: one
	Uncollate bool
	PaperID   int     // dmPaperSize; 0: match PaperW/PaperH, else custom size
	PaperW    float64 // portrait paper size in mm (used when PaperID is 0)
	PaperH    float64
	Landscape bool
	Duplex    int // DuplexOff, DuplexLong, DuplexShort; -1: driver default
	SetColor  bool
	Color     bool // with SetColor: colour (else monochrome)
	DPI       int  // dmPrintQuality / dmYResolution; 0: driver default
	Bin       int  // dmDefaultSource; 0: driver default
	// OutputFile, if set, sends the job to this file instead of the
	// printer's port (DOCINFOW.lpszOutput; tests, and "Microsoft Print to
	// PDF" without its save dialog). The UI never sets it.
	OutputFile string
}

// ---------------------------------------------------------------------------
// DEVMODEW (wingdi.h). It has no pointers, so the layout is the same on
// 386, amd64 and arm64; offsets are pinned by a test.

const (
	dmOffDeviceName    = 0 // [32]uint16
	dmOffSpecVersion   = 64
	dmOffDriverVersion = 66
	dmOffSize          = 68
	dmOffDriverExtra   = 70
	dmOffFields        = 72
	dmOffOrientation   = 76
	dmOffPaperSize     = 78
	dmOffPaperLength   = 80
	dmOffPaperWidth    = 82
	dmOffScale         = 84
	dmOffCopies        = 86
	dmOffDefaultSource = 88
	dmOffPrintQuality  = 90
	dmOffColor         = 92
	dmOffDuplex        = 94
	dmOffYResolution   = 96
	dmOffTTOption      = 98
	dmOffCollate       = 100
	dmOffFormName      = 102 // [32]uint16
	dmOffLogPixels     = 166
	dmOffNup           = 180
	devmodeSize        = 220 // sizeof(DEVMODEW)
)

// dmFields bits.
const (
	dmOrientation   = 0x00000001
	dmPaperSize     = 0x00000002
	dmPaperLength   = 0x00000004
	dmPaperWidth    = 0x00000008
	dmFormName      = 0x00010000
	dmCopies        = 0x00000100
	dmDefaultSource = 0x00000200
	dmPrintQuality  = 0x00000400
	dmColor         = 0x00000800
	dmDuplex        = 0x00001000
	dmYResolution   = 0x00002000
	dmCollate       = 0x00008000
)

// Field values.
const (
	dmorientPortrait  = 1
	dmorientLandscape = 2
	dmcolorMono       = 1
	dmcolorColor      = 2
	dmdupSimplex      = 1
	dmdupVertical     = 2
	dmdupHorizontal   = 3
	dmcollateFalse    = 0
	dmcollateTrue     = 1
)

// devmode is a DEVMODEW plus the driver's private bytes.
type devmode []byte

// validDevmode checks a driver-returned DEVMODEW: dmSize covers the
// public fields this package writes and dmSize + dmDriverExtra fits.
func validDevmode(b []byte) bool {
	if len(b) < dmOffCollate+2 {
		return false
	}
	size := int(binary.LittleEndian.Uint16(b[dmOffSize:]))
	extra := int(binary.LittleEndian.Uint16(b[dmOffDriverExtra:]))
	return size >= dmOffCollate+2 && size+extra <= len(b) && size+extra <= maxDevmode
}

func (d devmode) u16(off int) uint16 { return binary.LittleEndian.Uint16(d[off:]) }
func (d devmode) i16(off int) int16  { return int16(d.u16(off)) }
func (d devmode) fields() uint32     { return binary.LittleEndian.Uint32(d[dmOffFields:]) }

func (d devmode) set16(off int, v int16, field uint32) {
	binary.LittleEndian.PutUint16(d[off:], uint16(v))
	binary.LittleEndian.PutUint32(d[dmOffFields:], d.fields()|field)
}

// clear drops fields from dmFields (the driver then ignores them).
func (d devmode) clear(field uint32) {
	binary.LittleEndian.PutUint32(d[dmOffFields:], d.fields()&^field)
}

// clamp16 bounds v to a positive int16.
func clamp16(v int) int16 {
	return int16(max(1, min(v, math.MaxInt16)))
}

// apply writes the job options into a valid DEVMODEW. p is the printer's
// capabilities (for paper matching and the copies limit).
func (d devmode) apply(o JobOptions, p *Printer) {
	orient := int16(dmorientPortrait)
	if o.Landscape {
		orient = dmorientLandscape
	}
	d.set16(dmOffOrientation, orient, dmOrientation)
	// a driver default with a custom size or form name would override a
	// standard dmPaperSize: those fields go when we pick the paper
	if id := o.PaperID; id > 0 {
		d.clear(dmPaperWidth | dmPaperLength | dmFormName)
		d.set16(dmOffPaperSize, clamp16(id), dmPaperSize)
	} else if o.PaperW > 0 && o.PaperH > 0 {
		if pp, ok := matchPaper(p, o.PaperW, o.PaperH); ok {
			d.clear(dmPaperWidth | dmPaperLength | dmFormName)
			d.set16(dmOffPaperSize, clamp16(pp.ID), dmPaperSize)
		} else if o.PaperW <= 3000 && o.PaperH <= 3000 {
			// custom size, tenths of a millimetre (DMPAPER_USER)
			d.clear(dmFormName)
			d.set16(dmOffPaperSize, 256, dmPaperSize)
			d.set16(dmOffPaperWidth, clamp16(int(math.Round(o.PaperW*10))), dmPaperWidth)
			d.set16(dmOffPaperLength, clamp16(int(math.Round(o.PaperH*10))), dmPaperLength)
		}
	}
	if n := driverCopies(o, p); n > 1 {
		d.set16(dmOffCopies, int16(n), dmCopies)
		col := int16(dmcollateTrue)
		if o.Uncollate {
			col = dmcollateFalse
		}
		d.set16(dmOffCollate, col, dmCollate)
	} else if o.Copies > 1 {
		// we repeat the document ourselves: one driver copy
		d.set16(dmOffCopies, 1, dmCopies)
	}
	switch o.Duplex {
	case DuplexOff:
		d.set16(dmOffDuplex, dmdupSimplex, dmDuplex)
	case DuplexLong:
		d.set16(dmOffDuplex, dmdupVertical, dmDuplex)
	case DuplexShort:
		d.set16(dmOffDuplex, dmdupHorizontal, dmDuplex)
	}
	if o.SetColor {
		c := int16(dmcolorMono)
		if o.Color {
			c = dmcolorColor
		}
		d.set16(dmOffColor, c, dmColor)
	}
	if o.DPI > 0 {
		d.set16(dmOffPrintQuality, clamp16(o.DPI), dmPrintQuality)
		d.set16(dmOffYResolution, clamp16(o.DPI), dmYResolution)
	}
	if o.Bin > 0 {
		d.set16(dmOffDefaultSource, clamp16(o.Bin), dmDefaultSource)
	}
}

// driverCopies is the copy count given to the driver: all of them when it
// can make that many, else 1 (Print repeats the document).
func driverCopies(o JobOptions, p *Printer) int {
	n := min(o.Copies, maxCopies)
	if n <= 1 || p == nil || p.MaxCopies < n {
		return 1
	}
	return n
}

// copyPlan says how Print makes the copies the driver does not: passes
// over the document (collated) and repeats of each page (uncollated).
func copyPlan(o JobOptions, p *Printer) (passes, repeats int) {
	n := min(o.Copies, maxCopies)
	if n <= 1 || driverCopies(o, p) > 1 {
		return 1, 1
	}
	if o.Uncollate {
		return 1, n
	}
	return n, 1
}

// matchPaper finds the printer's paper of a portrait size in mm (1 mm
// tolerance).
func matchPaper(p *Printer, w, h float64) (Paper, bool) {
	if p == nil {
		return Paper{}, false
	}
	if w > h {
		w, h = h, w
	}
	for _, pp := range p.Papers {
		if math.Abs(pp.W-w) <= 1 && math.Abs(pp.H-h) <= 1 {
			return pp, true
		}
	}
	return Paper{}, false
}

// ---------------------------------------------------------------------------
// Capability buffers (DeviceCapabilitiesW output).

// cleanName decodes a fixed-size, NUL-padded UTF-16 name and drops
// control characters; at most maxNameRunes runes.
func cleanName(u []uint16) string {
	for i, c := range u {
		if c == 0 {
			u = u[:i]
			break
		}
	}
	var sb strings.Builder
	n := 0
	for _, r := range utf16.Decode(u) {
		if r < 0x20 || r >= 0x7f && r < 0xa0 || r == 0xfffd || r >= 0x200b && r <= 0x200f || r >= 0x202a && r <= 0x202e {
			r = ' '
		}
		if n >= maxNameRunes {
			break
		}
		sb.WriteRune(r)
		n++
	}
	return strings.Join(strings.Fields(sb.String()), " ")
}

func le16s(b []byte) []uint16 {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return u
}

// parseNames splits n fixed-width UTF-16 names of width chars each.
func parseNames(b []byte, n, width int) []string {
	n = min(n, len(b)/(2*width))
	out := make([]string, n)
	for i := range out {
		out[i] = cleanName(le16s(b[2*width*i : 2*width*(i+1)]))
	}
	return out
}

// parseWords reads n WORDs.
func parseWords(b []byte, n int) []int {
	n = min(n, len(b)/2)
	out := make([]int, n)
	for i := range out {
		out[i] = int(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return out
}

// parsePoints reads n POINTs (two LONGs).
func parsePoints(b []byte, n int) [][2]int32 {
	n = min(n, len(b)/8)
	out := make([][2]int32, n)
	for i := range out {
		out[i] = [2]int32{int32(binary.LittleEndian.Uint32(b[8*i:])), int32(binary.LittleEndian.Uint32(b[8*i+4:]))}
	}
	return out
}

// buildPapers combines DC_PAPERS ids, DC_PAPERNAMES (64 WCHARs each) and
// DC_PAPERSIZE (tenths of mm): entries without a sane size are skipped,
// unnamed ones get their size as name, duplicates (same id) dropped.
func buildPapers(ids []int, names []string, sizes [][2]int32) []Paper {
	n := min(len(ids), len(sizes), maxPapers)
	var out []Paper
	seen := map[int]bool{}
	for i := 0; i < n; i++ {
		w, h := float64(sizes[i][0])/10, float64(sizes[i][1])/10
		if !(w >= 10) || !(h >= 10) || w > 10000 || h > 10000 || ids[i] <= 0 || seen[ids[i]] {
			continue
		}
		seen[ids[i]] = true
		if w > h {
			w, h = h, w
		}
		name := ""
		if i < len(names) {
			name = names[i]
		}
		if name == "" {
			name = fmtMM(w) + " x " + fmtMM(h) + " mm"
		}
		out = append(out, Paper{Name: name, ID: ids[i], W: w, H: h})
	}
	return out
}

func fmtMM(v float64) string { return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) }

// buildBins combines DC_BINS ids and DC_BINNAMES (24 WCHARs each).
func buildBins(ids []int, names []string) []Bin {
	n := min(len(ids), len(names), maxBins)
	var out []Bin
	seen := map[int]bool{}
	for i := 0; i < n; i++ {
		if ids[i] <= 0 || names[i] == "" || seen[ids[i]] {
			continue
		}
		seen[ids[i]] = true
		out = append(out, Bin{Name: names[i], ID: ids[i]})
	}
	return out
}

// buildResolutions turns DC_ENUMRESOLUTIONS (x, y LONG pairs) into
// distinct ascending dpi values (the smaller of x and y).
func buildResolutions(pts [][2]int32) []int {
	var out []int
	for i, p := range pts {
		if i >= maxResolutions {
			break
		}
		d := int(min(p[0], p[1]))
		if d < 50 || d > 9600 {
			continue
		}
		dup := false
		for _, v := range out {
			dup = dup || v == d
		}
		if !dup {
			out = append(out, d)
		}
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Page placement and bands.

// deviceCaps are the GetDeviceCaps values of a printer DC.
type deviceCaps struct {
	dpiX, dpiY     int // LOGPIXELSX/Y
	physW, physH   int // PHYSICALWIDTH/HEIGHT (device px)
	offX, offY     int // PHYSICALOFFSETX/Y: printable area origin on the paper
	horzRes, vertR int // HORZRES/VERTRES: printable area size
}

func (c deviceCaps) valid() bool {
	return c.dpiX >= 50 && c.dpiY >= 50 && c.dpiX <= 9600 && c.dpiY <= 9600 &&
		c.physW > 0 && c.physH > 0 && c.physW < 1<<20 && c.physH < 1<<20
}

// renderDPI is the resolution to render pages at for a device.
func renderDPI(c deviceCaps) float64 {
	d := min(c.dpiX, c.dpiY, MaxDPI)
	return float64(max(d, 72))
}

// rect is a device rectangle (DC coordinates: the printable area's
// origin is 0,0).
type rect struct{ x, y, w, h int }

// placePage maps a wPt x hPt page onto the physical paper: 1:1 when the
// sizes agree within 1%, else scaled down to fit (never up) and centred.
// The result is in DC coordinates (shifted by the physical offset), so
// the printer clips its unprintable edges as it would on any page.
func placePage(wPt, hPt float64, c deviceCaps) rect {
	w := wPt / 72 * float64(c.dpiX)
	h := hPt / 72 * float64(c.dpiY)
	pw, ph := float64(c.physW), float64(c.physH)
	if !(w > 0) || !(h > 0) {
		return rect{-c.offX, -c.offY, c.physW, c.physH}
	}
	x, y := 0.0, 0.0
	if math.Abs(w-pw) > pw*0.01 || math.Abs(h-ph) > ph*0.01 {
		s := math.Min(1, math.Min(pw/w, ph/h))
		w, h = w*s, h*s
		x, y = (pw-w)/2, (ph-h)/2
	} else {
		w, h = pw, ph
	}
	return rect{int(math.Round(x)) - c.offX, int(math.Round(y)) - c.offY, max(1, int(math.Round(w))), max(1, int(math.Round(h)))}
}

// band is a slice of source rows [y0, y1) and its destination rows.
type band struct{ y0, y1, dy, dh int }

// bands splits srcH rows drawn into dst into bands of at most rows rows
// whose destinations tile dst exactly.
func bands(srcH int, dst rect, rows int) []band {
	if srcH <= 0 || rows <= 0 {
		return nil
	}
	var out []band
	edge := func(y int) int { return dst.y + int(math.Round(float64(y)*float64(dst.h)/float64(srcH))) }
	for y0 := 0; y0 < srcH; y0 += rows {
		y1 := min(y0+rows, srcH)
		d0, d1 := edge(y0), edge(y1)
		if d1 <= d0 {
			continue // shrunk to nothing
		}
		out = append(out, band{y0, y1, d0, d1 - d0})
	}
	return out
}

// dibStride is the row size of a 24-bit DIB of width w (DWORD aligned).
func dibStride(w int) int { return (w*3 + 3) &^ 3 }

// toBGR converts rows [y0, y1) of an RGBA image (stride, w pixels per row)
// into a top-down 24-bit DIB buffer; buf is reused when large enough.
func toBGR(pix []byte, stride, w, y0, y1 int, buf []byte) []byte {
	ds := dibStride(w)
	n := ds * (y1 - y0)
	if cap(buf) < n {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	for y := y0; y < y1; y++ {
		src := pix[y*stride : y*stride+4*w]
		dst := buf[(y-y0)*ds : (y-y0)*ds+ds]
		for x := 0; x < w; x++ {
			dst[3*x] = src[4*x+2]
			dst[3*x+1] = src[4*x+1]
			dst[3*x+2] = src[4*x]
		}
		for i := 3 * w; i < ds; i++ {
			dst[i] = 0
		}
	}
	return buf
}

// bitmapInfoHeader encodes a BITMAPINFOHEADER (40 bytes) for a top-down
// 24-bit DIB.
func bitmapInfoHeader(w, h int) [40]byte {
	var b [40]byte
	binary.LittleEndian.PutUint32(b[0:], 40)
	binary.LittleEndian.PutUint32(b[4:], uint32(int32(w)))
	binary.LittleEndian.PutUint32(b[8:], uint32(-int32(h))) // negative: top-down
	binary.LittleEndian.PutUint16(b[12:], 1)                // planes
	binary.LittleEndian.PutUint16(b[14:], 24)               // bits per pixel
	binary.LittleEndian.PutUint32(b[16:], 0)                // BI_RGB
	binary.LittleEndian.PutUint32(b[20:], uint32(dibStride(w)*h))
	return b
}

// docName cleans a job title for DOCINFOW (shown in the print queue).
func docName(title string) string {
	s := strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(title, "\uFFFD"))
	s = strings.TrimSpace(s)
	if s == "" {
		s = "Untitled"
	}
	if r := []rune(s); len(r) > 200 {
		s = string(r[:200])
	}
	return s
}
