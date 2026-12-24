package ipp_test

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"io"
	"math/rand"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"browser/internal/ipp"
	"browser/internal/ipp/ipptest"
)

func startFake(t *testing.T, p *ipptest.Printer) (*ipp.Device, *ipptest.Printer) {
	t.Helper()
	srv, uri := ipptest.Start(p)
	t.Cleanup(srv.Close)
	d, err := ipp.NewDevice(uri, ipp.Config{HTTPClient: srv.Client(), User: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	return d, p
}

func TestDeviceAttributes(t *testing.T) {
	d, _ := startFake(t, &ipptest.Printer{Name: "Lab", UUID: "0a1b2c3d-0000-4000-8000-00000000abcd", PWG: true, Color: true, Duplex: true})
	p, err := d.Attributes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if p.Name != "Lab" || p.UUID != "0a1b2c3d-0000-4000-8000-00000000abcd" || !p.Color || !p.Duplex || p.MaxCopies != 99 {
		t.Fatalf("basic attributes: %+v", p)
	}
	if !p.Collate || !slices.Equal(p.Qualities, []string{"draft", "normal", "high"}) ||
		!slices.Equal(p.Sources, []string{"auto", "main", "manual"}) || len(p.NumberUp) != 0 {
		t.Fatalf("capabilities: %+v", p)
	}
	if p.ListsPDF() || !p.SupportsPWGRaster() || p.RasterDPI() != 300 || !slices.Equal(p.RasterResolutions, []int{300, 600}) {
		t.Fatalf("raster: %+v", p)
	}
	if !p.RasterColor(true) || p.RasterColor(false) {
		t.Fatal("RasterColor")
	}
}

func TestDevicePrintPDF(t *testing.T) {
	d, fp := startFake(t, &ipptest.Printer{PDF: true})
	o := ipp.JobOptions{Name: "Doc\x01", Copies: 2, Uncollated: true, Media: ipp.MediaA4, Source: "manual", Quality: "high", NumberUp: 4}
	id, err := d.Print(context.Background(), "application/pdf", strings.NewReader("%PDF-1.7 fake"), o, time.Minute)
	if err != nil || id != 1 {
		t.Fatal(id, err)
	}
	jobs := fp.Jobs()
	if len(jobs) != 1 || string(jobs[0].Data) != "%PDF-1.7 fake" || jobs[0].Path != "/ipp/print" {
		t.Fatalf("jobs %+v", jobs)
	}
	req := jobs[0].Request
	op := req.Group(ipp.TagOperationGroup)
	if op.String("printer-uri") != d.URI || op.String("job-name") != "Doc " || op.String("requesting-user-name") != "alice" {
		t.Fatal(req.Dump())
	}
	jg := req.Group(ipp.TagJobGroup)
	if jg.String("multiple-document-handling") != "separate-documents-uncollated-copies" || jg.Get("media") != nil {
		t.Fatal(req.Dump())
	}
	if v, _ := jg.Int("print-quality"); v != 5 {
		t.Fatal(req.Dump())
	}
	if v, _ := jg.Int("number-up"); v != 4 {
		t.Fatal(req.Dump())
	}
	mc := jg.Get("media-col")
	if mc == nil || len(mc.Values) != 1 || len(mc.Values[0].Members) != 2 {
		t.Fatal(req.Dump())
	}
	ms := mc.Values[0].Members[0]
	if ms.Name != "media-size" || ms.Values[0].Members[0].Values[0].Int != 21000 || ms.Values[0].Members[1].Values[0].Int != 29700 {
		t.Fatal(req.Dump())
	}
	if src := mc.Values[0].Members[1]; src.Name != "media-source" || src.Values[0].String != "manual" {
		t.Fatal(req.Dump())
	}
	// a format the printer does not take
	if _, err := d.Print(context.Background(), ipp.FormatPWGRaster, strings.NewReader("RaS2"), ipp.JobOptions{}, 0); err == nil {
		t.Fatal("expected format error")
	}
}

func testImage(w, h int, seed int64) *image.RGBA {
	r := rand.New(rand.NewSource(seed))
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{255, 255, 255, 255}
			switch {
			case y%7 == 3: // noise lines: literal runs
				c = color.RGBA{uint8(r.Intn(256)), uint8(r.Intn(256)), uint8(r.Intn(256)), 255}
			case x > w/3 && x < w/2: // a bar: repeat runs
				c = color.RGBA{10, 20, 30, 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img
}

func gray(c []byte) byte {
	return byte((299*int(c[0]) + 587*int(c[1]) + 114*int(c[2]) + 500) / 1000)
}

// checkRaster compares a decoded page with the source image, under the
// page's transforms.
func checkRaster(t *testing.T, pg ipptest.RasterPage, img *image.RGBA, colorOut bool) {
	t.Helper()
	w, h := img.Rect.Dx(), img.Rect.Dy()
	if pg.Width != w || pg.Height != h {
		t.Fatalf("size %dx%d, want %dx%d", pg.Width, pg.Height, w, h)
	}
	for y := 0; y < h; y++ {
		sy := y
		if pg.Feed < 0 {
			sy = h - 1 - y
		}
		for x := 0; x < w; x++ {
			sx := x
			if pg.CrossFeed < 0 {
				sx = w - 1 - x
			}
			src := img.Pix[sy*img.Stride+sx*4:]
			got := pg.Pix[(y*w+x)*pg.BPP:]
			if colorOut {
				if !bytes.Equal(got[:3], src[:3]) {
					t.Fatalf("pixel %d,%d: %v want %v", x, y, got[:3], src[:3])
				}
			} else if got[0] != gray(src) {
				t.Fatalf("gray pixel %d,%d: %d want %d", x, y, got[0], gray(src))
			}
		}
	}
}

func TestPWGRoundTrip(t *testing.T) {
	for _, colorOut := range []bool{false, true} {
		var buf bytes.Buffer
		pw := ipp.NewPWGWriter(&buf)
		imgs := []*image.RGBA{testImage(301, 517, 1), testImage(1, 1, 2), testImage(700, 3, 3)}
		for i, img := range imgs {
			if err := pw.WritePage(img, ipp.PWGPage{DPI: 300, Color: colorOut, TotalPages: 3, MediaName: ipp.MediaA4, Quality: "normal"}); err != nil {
				t.Fatal(i, err)
			}
		}
		if err := pw.Flush(); err != nil {
			t.Fatal(err)
		}
		pages, err := ipptest.DecodePWG(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if len(pages) != 3 {
			t.Fatalf("%d pages", len(pages))
		}
		for i, pg := range pages {
			if pg.DPI != 300 || (pg.ColorSpace == 19) != colorOut {
				t.Fatalf("page %d header: dpi %d cs %d", i, pg.DPI, pg.ColorSpace)
			}
			checkRaster(t, pg, imgs[i], colorOut)
		}
	}
}

func TestPWGSheetBack(t *testing.T) {
	cases := []struct {
		back       string
		tumble     bool
		cross, fed int32
	}{
		{"normal", false, 1, 1},
		{"flipped", false, 1, -1},
		{"flipped", true, -1, 1},
		{"rotated", false, -1, -1},
		{"rotated", true, 1, 1},
		{"manual-tumble", true, -1, -1},
		{"manual-tumble", false, 1, 1},
	}
	img := testImage(50, 40, 9)
	for _, c := range cases {
		var buf bytes.Buffer
		pw := ipp.NewPWGWriter(&buf)
		for i := 0; i < 2; i++ {
			pg := ipp.PWGPage{DPI: 300, Duplex: true, Tumble: c.tumble, Back: i == 1, SheetBack: c.back, Color: true}
			if err := pw.WritePage(img, pg); err != nil {
				t.Fatal(err)
			}
		}
		pw.Flush()
		pages, err := ipptest.DecodePWG(buf.Bytes())
		if err != nil {
			t.Fatal(err)
		}
		if pages[0].CrossFeed != 1 || pages[0].Feed != 1 || pages[1].CrossFeed != c.cross || pages[1].Feed != c.fed {
			t.Fatalf("%+v: front %d/%d back %d/%d", c, pages[0].CrossFeed, pages[0].Feed, pages[1].CrossFeed, pages[1].Feed)
		}
		checkRaster(t, pages[1], img, true)
	}
}

func TestDevicePrintPWGStream(t *testing.T) {
	d, fp := startFake(t, &ipptest.Printer{PWG: true})
	img := testImage(200, 300, 4)
	pr, pwr := io.Pipe()
	go func() {
		pw := ipp.NewPWGWriter(pwr)
		err := pw.WritePage(img, ipp.PWGPage{DPI: 300})
		if err == nil {
			err = pw.Flush()
		}
		pwr.CloseWithError(err)
	}()
	if _, err := d.Print(context.Background(), ipp.FormatPWGRaster, pr, ipp.JobOptions{Name: "r"}, time.Minute); err != nil {
		t.Fatal(err)
	}
	jobs := fp.Jobs()
	if len(jobs) != 1 || jobs[0].Format != ipp.FormatPWGRaster {
		t.Fatalf("jobs %+v", jobs)
	}
	pages, err := ipptest.DecodePWG(jobs[0].Data)
	if err != nil || len(pages) != 1 {
		t.Fatal(len(pages), err)
	}
	checkRaster(t, pages[0], img, false)
}

func TestNewDeviceRejects(t *testing.T) {
	for _, u := range []string{
		"ipp://8.8.8.8/ipp/print",
		"ipp://printer.local/ipp/print",
		"ipps://192.168.1.2/ipp/print",
		"http://192.168.1.2:631/ipp/print",
		"ipp://user@192.168.1.2/ipp/print",
		"ipp://192.168.1.2:0/ipp/print",
		"ipp://192.168.1.2:99999/ipp/print",
		"ipp://192.168.1.2/ipp/print?x=1",
		"ipp://224.0.0.251/",
		"ipp://[2001:db8::1]/ipp/print",
		"ipp://0.0.0.0/",
		"ipp:opaque",
		"",
	} {
		if _, err := ipp.NewDevice(u, ipp.Config{}); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	for _, u := range []string{"ipp://192.168.1.2/ipp/print", "ipp://10.0.0.1:8631/", "ipp://[fe80::1%25eth0]:631/ipp/print", "ipp://[fd00::5]/x"} {
		if _, err := ipp.NewDevice(u, ipp.Config{}); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
	if got := ipp.DeviceURI(netip.MustParseAddr("192.168.1.9"), 0, "/ipp/print"); got != "ipp://192.168.1.9:631/ipp/print" {
		t.Error(got)
	}
	if got := ipp.DeviceURI(netip.MustParseAddr("fe80::1%eth0"), 8631, "ipp/print"); got != "ipp://[fe80::1%25eth0]:8631/ipp/print" {
		t.Error(got)
	}
}

func TestDeviceRealDialerRefusesPublic(t *testing.T) {
	// the transport's dial check is independent of the URI check
	if ipp.LocalAddr(netip.MustParseAddr("93.184.216.34")) || !ipp.LocalAddr(netip.MustParseAddr("::ffff:192.168.0.1")) {
		t.Fatal("LocalAddr")
	}
}

// FuzzPWGRoundTrip encodes arbitrary small bitmaps and decodes them back.
func FuzzPWGRoundTrip(f *testing.F) {
	f.Add([]byte{3, 2, 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23})
	f.Add(bytes.Repeat([]byte{7}, 300))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 3 {
			return
		}
		w, h := int(data[0])%64+1, int(data[1])%64+1
		flags := data[2]
		data = data[3:]
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for i := range img.Pix {
			if len(data) > 0 {
				img.Pix[i] = data[i%len(data)] & (0xF0 | flags) // vary run lengths
			}
		}
		colorOut := flags&1 != 0
		var buf bytes.Buffer
		pw := ipp.NewPWGWriter(&buf)
		pg := ipp.PWGPage{DPI: 300, Color: colorOut, Duplex: flags&2 != 0, Tumble: flags&4 != 0, Back: flags&8 != 0,
			SheetBack: []string{"normal", "flipped", "rotated", "manual-tumble"}[flags>>4&3]}
		if err := pw.WritePage(img, pg); err != nil {
			t.Fatal(err)
		}
		pw.Flush()
		pages, err := ipptest.DecodePWG(buf.Bytes())
		if err != nil || len(pages) != 1 {
			t.Fatal(err)
		}
		checkRaster(t, pages[0], img, colorOut)
	})
}

// FuzzDecodePWG runs the test reader on arbitrary bytes (bounded, no
// panics).
func FuzzDecodePWG(f *testing.F) {
	var buf bytes.Buffer
	pw := ipp.NewPWGWriter(&buf)
	pw.WritePage(testImage(9, 9, 1), ipp.PWGPage{DPI: 300})
	pw.Flush()
	f.Add(buf.Bytes())
	f.Add([]byte("RaS2"))
	f.Fuzz(func(t *testing.T, data []byte) {
		ipptest.DecodePWG(data)
	})
}
