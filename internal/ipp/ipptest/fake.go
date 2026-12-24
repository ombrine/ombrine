// Package ipptest provides a fake driverless (IPP Everywhere) printer
// and a PWG Raster reader for tests of the print path. Nothing here is
// linked into the browser.
package ipptest

import (
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"

	"browser/internal/ipp"
)

// Printer is a fake IPP Everywhere printer: Get-Printer-Attributes,
// Validate-Job and Print-Job on any resource path.
type Printer struct {
	Name       string   // printer-name (default "Fake Printer")
	UUID       string   // printer-uuid without urn:uuid:
	PDF        bool     // lists application/pdf
	PWG        bool     // lists image/pwg-raster (sgray_8, srgb_8 at 300 and 600 dpi)
	Color      bool     // color modes
	Duplex     bool     // two-sided
	SheetBack  string   // pwg-raster-document-sheet-back (default "normal")
	Media      []string // media-supported (default A4, Letter)
	Extra      []ipp.Attribute
	NotAccepts bool // printer-is-accepting-jobs false

	mu   sync.Mutex
	jobs []Job
}

// Job is a received Print-Job.
type Job struct {
	Request *ipp.Message
	Format  string
	Data    []byte
	Path    string
}

// Jobs returns the jobs received so far.
func (p *Printer) Jobs() []Job {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]Job(nil), p.jobs...)
}

// Start serves p on a loopback port and returns the server and the
// printer URI (ipp://127.0.0.1:PORT/ipp/print).
func Start(p *Printer) (*httptest.Server, string) {
	srv := httptest.NewServer(p)
	return srv, "ipp://" + strings.TrimPrefix(srv.URL, "http://") + "/ipp/print"
}

const maxBody = 256 << 20

func (p *Printer) attrs() []ipp.Attribute {
	name := p.Name
	if name == "" {
		name = "Fake Printer"
	}
	var formats []ipp.Value
	if p.PDF {
		formats = append(formats, ipp.MimeType("application/pdf"))
	}
	if p.PWG {
		formats = append(formats, ipp.MimeType(ipp.FormatPWGRaster))
	}
	formats = append(formats, ipp.MimeType("image/jpeg"))
	media := p.Media
	if media == nil {
		media = []string{ipp.MediaA4, ipp.MediaLetter}
	}
	var mv []ipp.Value
	for _, m := range media {
		mv = append(mv, ipp.Keyword(m))
	}
	as := []ipp.Attribute{
		ipp.Attr("printer-name", ipp.Name(name)),
		ipp.Attr("printer-info", ipp.Text(name)),
		ipp.Attr("printer-make-and-model", ipp.Text("Fake IPP Everywhere")),
		ipp.Attr("printer-state", ipp.Enum(3)),
		ipp.Attr("printer-is-accepting-jobs", ipp.Boolean(!p.NotAccepts)),
		ipp.Attr("document-format-supported", formats...),
		ipp.Attr("media-supported", mv...),
		ipp.Attr("media-default", mv[0]),
		ipp.Attr("copies-supported", ipp.RangeOf(1, 99)),
		ipp.Attr("print-quality-supported", ipp.Enum(3), ipp.Enum(4), ipp.Enum(5)),
		ipp.Attr("media-source-supported", ipp.Keyword("auto"), ipp.Keyword("main"), ipp.Keyword("manual")),
		ipp.Attr("multiple-document-handling-supported", ipp.Keyword("separate-documents-collated-copies"),
			ipp.Keyword("separate-documents-uncollated-copies")),
		ipp.Attr("number-up-supported", ipp.Integer(1)),
	}
	if p.UUID != "" {
		as = append(as, ipp.Attr("printer-uuid", ipp.URI("urn:uuid:"+p.UUID)))
	}
	if p.Color {
		as = append(as, ipp.Attr("print-color-mode-supported", ipp.Keyword("auto"), ipp.Keyword("monochrome"), ipp.Keyword("color")),
			ipp.Attr("color-supported", ipp.Boolean(true)))
	} else {
		as = append(as, ipp.Attr("print-color-mode-supported", ipp.Keyword("monochrome")))
	}
	if p.Duplex {
		as = append(as, ipp.Attr("sides-supported", ipp.Keyword("one-sided"), ipp.Keyword("two-sided-long-edge"), ipp.Keyword("two-sided-short-edge")))
	} else {
		as = append(as, ipp.Attr("sides-supported", ipp.Keyword("one-sided")))
	}
	if p.PWG {
		sb := p.SheetBack
		if sb == "" {
			sb = "normal"
		}
		types := []ipp.Value{ipp.Keyword("sgray_8")}
		if p.Color {
			types = append(types, ipp.Keyword("srgb_8"))
		}
		as = append(as,
			ipp.Attr("pwg-raster-document-resolution-supported",
				ipp.Value{Tag: ipp.TagResolution, Resolution: [3]int32{300, 300, 3}},
				ipp.Value{Tag: ipp.TagResolution, Resolution: [3]int32{600, 600, 3}}),
			ipp.Attr("pwg-raster-document-type-supported", types...),
			ipp.Attr("pwg-raster-document-sheet-back", ipp.Keyword(sb)))
	}
	return append(as, p.Extra...)
}

func (p *Printer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/ipp" {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
	if err != nil {
		http.Error(w, "read error", http.StatusBadRequest)
		return
	}
	req, data, err := splitRequest(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	resp := &ipp.Message{Version: [2]byte{2, 0}, RequestID: req.RequestID, Groups: []ipp.Group{{Tag: ipp.TagOperationGroup, Attrs: []ipp.Attribute{
		ipp.Attr("attributes-charset", ipp.Charset("utf-8")), ipp.Attr("attributes-natural-language", ipp.Language("en")),
	}}}}
	op := req.Group(ipp.TagOperationGroup)
	switch req.Code {
	case ipp.OpGetPrinterAttributes:
		resp.Groups = append(resp.Groups, ipp.Group{Tag: ipp.TagPrinterGroup, Attrs: p.attrs()})
	case ipp.OpValidateJob:
	case ipp.OpPrintJob:
		format := op.String("document-format")
		ok := format == "application/pdf" && p.PDF || format == ipp.FormatPWGRaster && p.PWG
		if !ok {
			resp.Code = ipp.StatusClientFormatNotSupported
			break
		}
		p.mu.Lock()
		p.jobs = append(p.jobs, Job{Request: req, Format: format, Data: data, Path: r.URL.Path})
		id := len(p.jobs)
		p.mu.Unlock()
		resp.Groups = append(resp.Groups, ipp.Group{Tag: ipp.TagJobGroup, Attrs: []ipp.Attribute{
			ipp.Attr("job-id", ipp.Integer(int32(id))), ipp.Attr("job-state", ipp.Enum(3))}})
	default:
		resp.Code = 0x0501
	}
	out, err := resp.Encode()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/ipp")
	w.Write(out)
}

// splitRequest decodes the attribute part of an IPP request and returns
// the document data after it.
func splitRequest(b []byte) (*ipp.Message, []byte, error) {
	end, err := attributesEnd(b)
	if err != nil {
		return nil, nil, err
	}
	m, err := ipp.Decode(b[:end])
	if err != nil {
		return nil, nil, err
	}
	return m, b[end:], nil
}

// attributesEnd finds the end of the attribute part (after the
// end-of-attributes tag) by walking the TLVs.
func attributesEnd(b []byte) (int, error) {
	if len(b) < 9 {
		return 0, errors.New("short request")
	}
	i := 8
	for i < len(b) {
		tag := b[i]
		i++
		if tag == byte(ipp.TagEnd) {
			return i, nil
		}
		if tag < 0x10 {
			continue // group delimiter
		}
		if i+2 > len(b) {
			return 0, errors.New("truncated")
		}
		nl := int(binary.BigEndian.Uint16(b[i:]))
		i += 2 + nl
		if i+2 > len(b) {
			return 0, errors.New("truncated")
		}
		vl := int(binary.BigEndian.Uint16(b[i:]))
		i += 2 + vl
	}
	return 0, errors.New("no end-of-attributes")
}

// RasterPage is a decoded PWG Raster page.
type RasterPage struct {
	Header          []byte // the 1796-byte header
	Width           int
	Height          int
	BPP             int // bytes per pixel (1 or 3)
	DPI             int
	ColorSpace      int
	CrossFeed, Feed int32
	Pix             []byte // Width*BPP bytes per line
}

// Limits of DecodePWG.
const (
	maxRasterPages  = 64
	maxRasterPixels = 1 << 26
	// maxRasterBytes bounds the decoded bytes of a whole stream (RLE
	// expands up to 256 lines per byte)
	maxRasterBytes = 512 << 20
)

// DecodePWG decodes a PWG Raster stream (8-bit gray or RGB only).
func DecodePWG(b []byte) ([]RasterPage, error) {
	if len(b) < 4 || string(b[:4]) != "RaS2" {
		return nil, errors.New("pwg: bad sync word")
	}
	b = b[4:]
	be := binary.BigEndian
	var pages []RasterPage
	total := 0
	for len(b) > 0 {
		if len(pages) >= maxRasterPages {
			return nil, errors.New("pwg: too many pages")
		}
		if len(b) < 1796 {
			return nil, errors.New("pwg: short header")
		}
		h := b[:1796]
		b = b[1796:]
		if string(h[:9]) != "PwgRaster" {
			return nil, errors.New("pwg: bad header")
		}
		pg := RasterPage{Header: h, Width: int(be.Uint32(h[372:])), Height: int(be.Uint32(h[376:])),
			DPI: int(be.Uint32(h[276:])), ColorSpace: int(be.Uint32(h[400:])),
			CrossFeed: int32(be.Uint32(h[456:])), Feed: int32(be.Uint32(h[460:]))}
		bpc, bppBits, bpl := be.Uint32(h[384:]), be.Uint32(h[388:]), int(be.Uint32(h[392:]))
		if bpc != 8 || bppBits != 8 && bppBits != 24 {
			return nil, errors.New("pwg: unsupported depth")
		}
		pg.BPP = int(bppBits / 8)
		if pg.Width < 1 || pg.Height < 1 || pg.Width > 1<<15 || pg.Height > 1<<15 ||
			pg.Width*pg.Height > maxRasterPixels || bpl != pg.Width*pg.BPP {
			return nil, errors.New("pwg: bad dimensions")
		}
		// Pix grows with the decoded data: a header alone must not
		// allocate the whole page
		line := make([]byte, 0, min(bpl, len(b)*128*pg.BPP+pg.BPP))
		for y := 0; y < pg.Height; {
			if len(b) < 1 {
				return nil, errors.New("pwg: truncated")
			}
			rep := int(b[0]) + 1
			b = b[1:]
			line = line[:0]
			for len(line) < bpl {
				if len(b) < 1 {
					return nil, errors.New("pwg: truncated")
				}
				c := int(b[0])
				b = b[1:]
				switch {
				case c < 128:
					if len(b) < pg.BPP || len(line)+(c+1)*pg.BPP > bpl {
						return nil, errors.New("pwg: bad run")
					}
					for k := 0; k <= c; k++ {
						line = append(line, b[:pg.BPP]...)
					}
					b = b[pg.BPP:]
				case c > 128:
					n := (257 - c) * pg.BPP
					if len(b) < n || len(line)+n > bpl {
						return nil, errors.New("pwg: bad literal")
					}
					line = append(line, b[:n]...)
					b = b[n:]
				default:
					return nil, errors.New("pwg: reserved count 128")
				}
			}
			for k := 0; k < rep && y < pg.Height; k++ {
				if total += len(line); total > maxRasterBytes {
					return nil, errors.New("pwg: stream too large")
				}
				pg.Pix = append(pg.Pix, line...)
				y++
			}
		}
		pages = append(pages, pg)
	}
	return pages, nil
}
