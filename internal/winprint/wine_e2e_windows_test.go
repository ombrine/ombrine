//go:build windows

package winprint

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// End-to-end print under wine (WINPRINT_WINE_E2E=1): installs a
// PostScript printer with a minimal PPD in the wine prefix, lists it and
// prints a one-page PDF to a file through the whole GDI path. Never run
// on a real Windows machine (it adds a printer).

var (
	procAddPrinterDriverW = winspool.NewProc("AddPrinterDriverW")
	procAddPrinterW       = winspool.NewProc("AddPrinterW")
	procGetDriverDir      = winspool.NewProc("GetPrinterDriverDirectoryW")
)

type driverInfo3 struct {
	cVersion                                           uint32
	name, env, driverPath, dataFile, configFile, helpF *uint16
	dependentFiles, monitorName, defaultDataType       *uint16
}

type printerInfo2 struct {
	serverName, printerName, shareName, portName, driverName, comment, location *uint16
	devMode                                                                     uintptr
	sepFile, printProcessor, datatype, parameters                               *uint16
	securityDescriptor                                                          uintptr
	attributes, priority, defaultPriority, startTime, untilTime, status, cJobs  uint32
	averagePPM                                                                  uint32
}

const testPPD = `*PPD-Adobe: "4.3"
*FormatVersion: "4.3"
*FileVersion: "1.0"
*LanguageVersion: English
*LanguageEncoding: ISOLatin1
*PCFileName: "GOTEST.PPD"
*Manufacturer: "Test"
*Product: "(GoTest)"
*ModelName: "GoTest Printer"
*ShortNickName: "GoTest Printer"
*NickName: "GoTest Printer"
*PSVersion: "(3010.000) 0"
*LanguageLevel: "3"
*ColorDevice: True
*DefaultColorSpace: RGB
*TTRasterizer: Type42
*DefaultResolution: 300dpi
*OpenUI *PageSize/Media Size: PickOne
*DefaultPageSize: A4
*PageSize A4/A4: "<</PageSize[595 842]>>setpagedevice"
*PageSize Letter/US Letter: "<</PageSize[612 792]>>setpagedevice"
*CloseUI: *PageSize
*OpenUI *PageRegion: PickOne
*DefaultPageRegion: A4
*PageRegion A4/A4: "<</PageSize[595 842]>>setpagedevice"
*PageRegion Letter/US Letter: "<</PageSize[612 792]>>setpagedevice"
*CloseUI: *PageRegion
*DefaultImageableArea: A4
*ImageableArea A4/A4: "18 18 577 824"
*ImageableArea Letter/US Letter: "18 18 594 774"
*DefaultPaperDimension: A4
*PaperDimension A4/A4: "595 842"
*PaperDimension Letter/US Letter: "612 792"
*OpenUI *Duplex/Two-sided: PickOne
*DefaultDuplex: None
*Duplex None/Off: "<</Duplex false>>setpagedevice"
*Duplex DuplexNoTumble/Long edge: "<</Duplex true/Tumble false>>setpagedevice"
*Duplex DuplexTumble/Short edge: "<</Duplex true/Tumble true>>setpagedevice"
*CloseUI: *Duplex
*DefaultFont: Courier
*Font Courier: Standard "(002.004S)" Standard ROM
`

// a one-page A4 PDF with a red square
func testPDF() []byte {
	content := "1 0 0 rg 100 600 200 200 re f\n"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 595 842] /Contents 4 0 R /Resources << >> >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%sendstream", len(content), content),
	}
	var b bytes.Buffer
	b.WriteString("%PDF-1.4\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func u16(s string) *uint16 { p, _ := syscall.UTF16PtrFromString(s); return p }

func TestWineEndToEnd(t *testing.T) {
	if os.Getenv("WINPRINT_WINE_E2E") != "1" {
		t.Skip("set WINPRINT_WINE_E2E=1 (wine only)")
	}
	dir := t.TempDir()
	// the driver's data file lives in the printer driver directory
	ddir := make([]uint16, 1024)
	var need uint32
	if r, _, e := procGetDriverDir.Call(0, 0, 1, uintptr(unsafe.Pointer(&ddir[0])), uintptr(2*len(ddir)), uintptr(unsafe.Pointer(&need))); r == 0 {
		t.Fatalf("GetPrinterDriverDirectory: %v", e)
	}
	ppd := filepath.Join(syscall.UTF16ToString(ddir), "gotest.ppd")
	if err := os.WriteFile(ppd, []byte(testPPD), 0o644); err != nil {
		t.Fatal(err)
	}
	di := driverInfo3{cVersion: 3, name: u16("Wine PostScript Driver"), driverPath: u16("wineps.drv"),
		dataFile: u16(ppd), configFile: u16("wineps.drv"), defaultDataType: u16("RAW")}
	if r, _, e := procAddPrinterDriverW.Call(0, 3, uintptr(unsafe.Pointer(&di))); r == 0 {
		t.Logf("AddPrinterDriver: %v (may already exist)", e)
	}
	pi := printerInfo2{printerName: u16("GoTestPS"), portName: u16("FILE:"), driverName: u16("Wine PostScript Driver"),
		printProcessor: u16("wineps"), datatype: u16("RAW")}
	if r, _, e := procAddPrinterW.Call(0, 2, uintptr(unsafe.Pointer(&pi))); r == 0 {
		t.Logf("AddPrinter: %v (may already exist)", e)
	} else {
		procClosePrinter.Call(r)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	ps, err := Printers(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var p *Printer
	for i := range ps {
		t.Logf("printer %+v", ps[i])
		if ps[i].Name == "GoTestPS" {
			p = &ps[i]
		}
	}
	if p == nil {
		t.Fatal("GoTest printer not listed")
	}
	out := filepath.Join(dir, "out.ps")
	err = Print(ctx, "GoTestPS", testPDF(), JobOptions{Title: "e2e", Copies: 2, PaperW: 210, PaperH: 297, Duplex: DuplexLong,
		SetColor: true, Color: true, OutputFile: out})
	if err != nil {
		t.Fatalf("Print: %v", err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("output %d bytes, head %q", len(b), b[:min(len(b), 200)])
	if !bytes.HasPrefix(b, []byte("%!PS")) || len(b) < 10000 {
		t.Fatalf("not a PostScript job with an image: %d bytes", len(b))
	}
	// the driver makes the copies (DC_COPIES 999): one page, copies=2
	if n := bytes.Count(b, []byte("%%Page: ")); n != 1 || !bytes.Contains(b, []byte("copies=2")) {
		t.Errorf("%d pages in the output, or no copies=2", n)
	}
	// the page is mapped 1:1 onto the paper: drawn at minus the printable
	// area offset (18 pt = 75 px at 300 dpi), full A4 width in bands
	if !bytes.Contains(b, []byte("-75 -75 translate\n2479 256 scale")) {
		t.Error("unexpected page placement")
	}
	if f := os.Getenv("WINPRINT_WINE_OUT"); f != "" {
		os.WriteFile(f, b, 0o644)
	}
}
