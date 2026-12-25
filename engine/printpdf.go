package engine

import (
	"bytes"
	"context"
	"image"
	"net/url"
	"time"

	"browser/dom"
	"browser/gfx/pdf"
	"browser/internal/brand"
)

// printPDF lays out the document for print and renders the selected
// pages as PDF (vector output: gfx/pdf).
func (p *Page) printPDF(ctx context.Context, ds *docState, s PrintSettings) ([]byte, PrintInfo, error) {
	job, err := p.layoutForPrint(ds, s)
	if err != nil {
		return nil, PrintInfo{}, err
	}
	return p.renderPDF(ctx, ds, job)
}

// printPreviewedPDF renders the job of the session's last preview (named
// by s.PreviewJob) as PDF: what is printed is what was previewed, even if
// the page changed its document since.
func (p *Page) printPreviewedPDF(ctx context.Context, ds *docState, s PrintSettings) ([]byte, PrintInfo, error) {
	if p.printDoc != nil && ds != p.printDoc {
		return nil, PrintInfo{}, ErrPrintDocumentChanged
	}
	if ds == nil || p.printDoc == nil {
		return nil, PrintInfo{}, ErrPrintPreviewStale
	}
	pj := ds.printPrev
	if pj == nil || pj.id != s.PreviewJob || pj.s != previewKey(s) {
		return nil, PrintInfo{}, ErrPrintPreviewStale
	}
	if ds.printMedia == nil {
		// paint as in the print layout (embedded viewers check it)
		ds.printMedia = &pj.job.env
		defer func() { ds.printMedia = nil }()
	}
	return p.renderPDF(ctx, ds, pj.job)
}

// renderPDF renders the selected pages of a laid-out job as PDF.
func (p *Page) renderPDF(ctx context.Context, ds *docState, job *printJob) ([]byte, PrintInfo, error) {
	var buf bytes.Buffer
	ua := ""
	if p.cfg.UserAgent != "" {
		ua = p.cfg.UserAgent
	}
	doc := pdf.New(&buf, pdf.Options{
		Title:        pdfTitle(job.title, job.url), // printoutline.go
		Subject:      pdfSourceURL(job.url),
		Lang:         docLang(ds),
		Creator:      ua,
		Producer:     brand.Name,
		CreationDate: time.Now(),
		JPEGData:     ds.jpegSource(),
	})
	// internal links: fragment targets on the printed pages
	outIdx := map[int]int{}
	for k, i := range job.selected {
		outIdx[i] = k
	}
	base := ds.url
	dests := map[string]bool{}
	for k, i := range job.selected {
		if ctx != nil && ctx.Err() != nil {
			return nil, job.info(), ctx.Err()
		}
		pg := doc.BeginPage(job.paperW*0.75, job.paperH*0.75)
		c := pg.Canvas()
		ds.framesPainted = map[*dom.Node]bool{}
		p.safely("print", func() { job.drawPage(c, i, k+1, len(job.selected)) })
		for _, l := range job.pageLinks(i) {
			frag, same := sameDocFragment(base, l.href)
			for _, r := range l.rects {
				if same && frag != "" {
					if job.addDestination(ds, doc, frag, outIdx, dests) {
						pg.AddInternalLink(r, frag)
					}
					continue
				}
				pg.AddLink(r, l.href)
			}
		}
		if err := pg.End(); err != nil {
			return nil, job.info(), err
		}
	}
	doc.SetOutline(job.outline(ds, outIdx)) // bookmarks from the headings (printoutline.go)
	if err := doc.Close(); err != nil {
		return nil, job.info(), err
	}
	return buf.Bytes(), job.info(), nil
}

// sameDocFragment reports whether href points into the document at base,
// and its fragment.
func sameDocFragment(base *url.URL, href string) (string, bool) {
	if base == nil {
		return "", false
	}
	u, err := url.Parse(href)
	if err != nil || u.Fragment == "" {
		return "", false
	}
	b := *base
	b.Fragment, b.RawFragment = "", ""
	v := *u
	v.Fragment, v.RawFragment = "", ""
	return u.Fragment, v.String() == b.String()
}

// addDestination defines the named destination of fragment frag (the
// element with that id or the a element with that name) when it lies on
// a printed page.
func (job *printJob) addDestination(ds *docState, doc *pdf.Document, frag string, outIdx map[int]int, done map[string]bool) bool {
	if ok, seen := done[frag]; seen {
		return ok
	}
	done[frag] = false
	if len(done) > 10000 {
		return false
	}
	n := ds.doc.GetElementByID(frag)
	if n == nil {
		return false
	}
	r, ok := job.t.BorderBox(n)
	if !ok {
		return false
	}
	for i, pp := range job.pg.Pages {
		if r.Min.Y >= pp.Top-0.5 && r.Min.Y < pp.Top+pp.H {
			k, printed := outIdx[i]
			if !printed {
				return false
			}
			y := job.margins[i][0] + (r.Min.Y-pp.Top)*job.scale
			doc.AddDestination(frag, k, y)
			done[frag] = true
			return true
		}
	}
	return false
}

// jpegSource returns the original JPEG file of the document's decoded
// images (PDF passthrough), when it is safe: a baseline file whose
// pixels are exactly the decoded image (no EXIF rotation).
func (ds *docState) jpegSource() func(image.Image) []byte {
	m := map[image.Image][]byte{}
	for _, e := range ds.images {
		if e == nil || e.state != imgOK || e.anim != nil || len(e.enc) < 4 || e.enc[0] != 0xff || e.enc[1] != 0xd8 {
			continue
		}
		w, h, ok := jpegGeometry(e.enc)
		if !ok {
			continue
		}
		for _, im := range []image.Image{e.img, e.rgba} {
			if im == nil {
				continue
			}
			if b := im.Bounds(); b.Dx() == w && b.Dy() == h {
				m[im] = e.enc
			}
		}
	}
	return func(im image.Image) []byte { return m[im] }
}

// jpegGeometry reads the frame size of a JPEG file; ok is false when the
// file carries an EXIF orientation other than 1 (the decoded image is
// rotated) or is not understood.
func jpegGeometry(b []byte) (w, h int, ok bool) {
	i := 2
	for n := 0; n < 1000 && i+4 <= len(b); n++ {
		if b[i] != 0xff {
			return 0, 0, false
		}
		mk := b[i+1]
		if mk == 0xff {
			i++
			continue
		}
		if mk == 0xd8 || (mk >= 0xd0 && mk <= 0xd7) || mk == 0x01 {
			i += 2
			continue
		}
		l := int(b[i+2])<<8 | int(b[i+3])
		if l < 2 || i+2+l > len(b) {
			return 0, 0, false
		}
		seg := b[i+4 : i+2+l]
		switch {
		case mk == 0xe1 && len(seg) > 14 && string(seg[:6]) == "Exif\x00\x00":
			if o := exifOrientation(seg[6:]); o > 1 {
				return 0, 0, false
			}
		case mk >= 0xc0 && mk <= 0xcf && mk != 0xc4 && mk != 0xc8 && mk != 0xcc:
			if len(seg) < 6 {
				return 0, 0, false
			}
			h = int(seg[1])<<8 | int(seg[2])
			w = int(seg[3])<<8 | int(seg[4])
			return w, h, w > 0 && h > 0
		case mk == 0xda:
			return 0, 0, false
		}
		i += 2 + l
	}
	return 0, 0, false
}

// exifOrientation reads tag 0x0112 of IFD0 of a TIFF header (0: none).
func exifOrientation(t []byte) int {
	if len(t) < 8 {
		return 0
	}
	var u16 func(b []byte) int
	var u32 func(b []byte) int
	switch string(t[:2]) {
	case "II":
		u16 = func(b []byte) int { return int(b[0]) | int(b[1])<<8 }
		u32 = func(b []byte) int { return int(b[0]) | int(b[1])<<8 | int(b[2])<<16 | int(b[3])<<24 }
	case "MM":
		u16 = func(b []byte) int { return int(b[1]) | int(b[0])<<8 }
		u32 = func(b []byte) int { return int(b[3]) | int(b[2])<<8 | int(b[1])<<16 | int(b[0])<<24 }
	default:
		return 0
	}
	off := u32(t[4:8])
	if off < 8 || off+2 > len(t) {
		return 0
	}
	n := u16(t[off:])
	for k := 0; k < n && k < 512; k++ {
		e := off + 2 + 12*k
		if e+12 > len(t) {
			return 0
		}
		if u16(t[e:]) == 0x0112 {
			return u16(t[e+8:])
		}
	}
	return 0
}
