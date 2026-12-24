package ui

import (
	"bytes"
	"context"
	"io"
	"net/netip"
	"strings"
	"sync"
	"time"

	"browser/internal/dnssd"
	"browser/internal/ipp"
	"browser/internal/printraster"
)

// Driverless network printers (IPP Everywhere, AirPrint, Mopria) on
// every OS: found with DNS-SD (_ipp._tcp, internal/dnssd) while the print
// preview opens, asked for their capabilities (Get-Printer-Attributes)
// and sent the job directly (internal/ipp.Device): the PDF when the
// printer takes PDF, else PWG Raster rendered from it at the printer's
// resolution (internal/printraster). Only private, link-local and
// loopback addresses are used; nothing is sent beyond the LAN, and
// nothing at all unless the print preview is open.

const (
	netBrowseTimeout = 1500 * time.Millisecond
	netAttrTimeout   = 2500 * time.Millisecond
	netMaxPrinters   = 16
	netAttrParallel  = 8
)

// netPrinterDiscovery turns the DNS-SD source off (tests).
var netPrinterDiscovery = true

// netBrowse is dnssd.Browse (tests replace it).
var netBrowse = dnssd.Browse

// netDeviceConfig is the ipp.Config of discovered devices (tests set
// an HTTP client).
var netDeviceConfig = ipp.Config{}

func init() { printerSources = append(printerSources, netPrinters) }

// netResourcePath validates the DNS-SD "rp" key (default "ipp/print").
func netResourcePath(rp string, has bool) (string, bool) {
	if !has {
		return "ipp/print", true
	}
	rp = strings.TrimLeft(rp, "/")
	if len(rp) > 128 || strings.Contains(rp, "..") {
		return "", false
	}
	for i := 0; i < len(rp); i++ {
		c := rp[i]
		if c <= 0x20 || c >= 0x7f || c == '?' || c == '#' || c == '%' || c == '\\' {
			return "", false
		}
	}
	return rp, true
}

func netPrinters(ctx context.Context) ([]PrintDestination, error) {
	if !netPrinterDiscovery {
		return nil, nil
	}
	svcs, err := netBrowse(ctx, "_ipp._tcp", dnssd.Options{Timeout: netBrowseTimeout, MaxServices: netMaxPrinters * 4})
	if err != nil || len(svcs) == 0 {
		return nil, err
	}
	svcs = pickNetServices(svcs, netMaxPrinters)
	out := make([]*PrintDestination, len(svcs))
	sem := make(chan struct{}, netAttrParallel)
	var wg sync.WaitGroup
	for i, s := range svcs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if d, ok := netDestination(ctx, s); ok {
				out[i] = &d
			}
		}()
	}
	wg.Wait()
	var ds []PrintDestination
	for _, d := range out {
		if d != nil {
			ds = append(ds, *d)
		}
	}
	return ds, nil
}

// netPerHost is how many services one host (by name or first address)
// may contribute to the printers queried.
const netPerHost = 2

// pickNetServices keeps at most max services (in their order), at most
// netPerHost per host, so that one responder advertising many names
// cannot crowd the real printers out of the dialog.
func pickNetServices(svcs []dnssd.Service, max int) []dnssd.Service {
	perHost := map[string]int{}
	perAddr := map[netip.Addr]int{}
	var out []dnssd.Service
	for _, s := range svcs {
		if len(out) >= max {
			break
		}
		var a netip.Addr
		if len(s.Addrs) > 0 {
			a = s.Addrs[0]
		}
		h := strings.ToLower(s.Host)
		if perHost[h] >= netPerHost || perAddr[a] >= netPerHost {
			continue
		}
		perHost[h]++
		perAddr[a]++
		out = append(out, s)
	}
	return out
}

// txtUUID is the printer UUID of a DNS-SD TXT "uuid" value (with or
// without a urn:uuid: prefix, any case), lowercase; "" if malformed.
func txtUUID(v string) string {
	u := strings.TrimPrefix(strings.ToLower(v), "urn:uuid:")
	if len(u) == 36 && strings.Trim(u, "0123456789abcdef-") == "" {
		return u
	}
	return ""
}

// netDestination queries one discovered printer and builds its
// destination.
func netDestination(ctx context.Context, s dnssd.Service) (PrintDestination, bool) {
	rp, hasRP := s.TXT["rp"]
	rp, ok := netResourcePath(rp, hasRP)
	if !ok || len(s.Addrs) == 0 {
		return PrintDestination{}, false
	}
	var (
		dev *ipp.Device
		p   ipp.Printer
		err error
	)
	for _, a := range s.Addrs[:min(len(s.Addrs), 2)] {
		if !ipp.LocalAddr(a) {
			continue
		}
		dev, err = ipp.NewDevice(ipp.DeviceURI(a, s.Port, rp), netDeviceConfig)
		if err != nil {
			continue
		}
		actx, cancel := context.WithTimeout(ctx, netAttrTimeout)
		p, err = dev.Attributes(actx)
		cancel()
		if err == nil {
			break
		}
	}
	if dev == nil || err != nil || !p.Accepting {
		return PrintDestination{}, false
	}
	pdf := p.ListsPDF() || len(p.Formats) == 0
	pwg := p.SupportsPWGRaster()
	if !pdf && !pwg {
		return PrintDestination{}, false // URF-only (AirPrint) or PostScript printers: not yet
	}
	if p.UUID == "" {
		p.UUID = txtUUID(s.TXT["uuid"])
	}
	name := s.Instance
	if name == "" {
		name = p.DisplayName()
	}
	id := "net:" + s.Instance
	if p.UUID != "" {
		id = "net:" + p.UUID
	}
	d := ippDestination(p, id, name, func(ctx context.Context, data []byte, o ipp.JobOptions) error {
		if pdf {
			_, err := dev.Print(ctx, "application/pdf", bytes.NewReader(data), o, jobTimeout(len(data)))
			return err
		}
		return netPrintRaster(ctx, dev, p, data, o)
	})
	return d, true
}

func jobTimeout(n int) time.Duration {
	return 2*time.Minute + time.Duration(n/(1<<20))*time.Second
}

// netPrintRaster renders the PDF and streams it to the printer as PWG
// Raster.
func netPrintRaster(ctx context.Context, dev *ipp.Device, p ipp.Printer, pdf []byte, o ipp.JobOptions) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	dpi := p.RasterDPI()
	colorOut := p.RasterColor(o.ColorMode == "color" || o.ColorMode == "")
	duplex := o.Sides == ipp.SidesLongEdge || o.Sides == ipp.SidesShortEdge
	go func() {
		w := ipp.NewPWGWriter(pw)
		err := printraster.RenderOpts(ctx, pdf, printraster.Options{DPI: float64(dpi), Portrait: true}, func(pg printraster.Page) error {
			return w.WritePage(pg.Img, ipp.PWGPage{
				DPI: int(pg.DPI), Color: colorOut, WPt: pg.WPt, HPt: pg.HPt, MediaName: o.Media,
				Duplex: duplex, Tumble: o.Sides == ipp.SidesShortEdge, Back: duplex && pg.Index%2 == 1,
				SheetBack: p.SheetBack, TotalPages: pg.NPages, Quality: o.Quality,
			})
		})
		if err == nil {
			err = w.Flush()
		}
		pw.CloseWithError(err)
	}()
	// the raster is the oriented sheet: no orientation-requested
	o.Landscape = false
	_, err := dev.Print(ctx, ipp.FormatPWGRaster, pr, o, printSendTimeout)
	pr.CloseWithError(err) // stops the renderer if the printer gave up
	return err
}
