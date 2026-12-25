package pdfread

import (
	"errors"
	"fmt"
	"sync"

	"browser/pdfread/ccitt"
	"browser/pdfread/jbig2"
)

// CCITTFaxDecode and JBIG2Decode (bilevel image filters), decoded by
// pdfread/ccitt and pdfread/jbig2. Both decoders produce 1 = black; PDF
// image samples of these filters are 0 = black unless BlackIs1 (CCITT),
// so the output is inverted (as in pdf.js and PDFium).

func (d *Document) boolParm(parms Dict, key Name, def bool) bool {
	if v, ok := d.Resolve(parms[key]).(bool); ok {
		return v
	}
	return def
}

func (d *Document) intParm(parms Dict, key Name, def int) int {
	if v, ok := d.Int(parms[key]); ok {
		return v
	}
	return def
}

func (d *Document) ccittDecode(data []byte, parms Dict, maxOut, imgH int) ([]byte, error) {
	// ccitt.Decode treats maxOut <= 0 as its default cap: an exhausted
	// budget must not mean "default".
	if maxOut <= 0 {
		return nil, fmt.Errorf("%w: CCITTFaxDecode output", ErrBudget)
	}
	p := ccitt.Params{
		K:                      d.intParm(parms, "K", 0),
		Columns:                d.intParm(parms, "Columns", 1728),
		Rows:                   d.intParm(parms, "Rows", max(imgH, 0)), // the image height without /Rows
		EncodedByteAlign:       d.boolParm(parms, "EncodedByteAlign", false),
		EndOfLine:              d.boolParm(parms, "EndOfLine", false),
		EndOfBlock:             d.boolParm(parms, "EndOfBlock", true),
		DamagedRowsBeforeError: d.intParm(parms, "DamagedRowsBeforeError", 0),
	}
	out, err := ccitt.Decode(data, p, maxOut)
	if errors.Is(err, ccitt.ErrTooLarge) {
		return nil, fmt.Errorf("%w: CCITTFaxDecode: %v", ErrBudget, err)
	}
	if !d.boolParm(parms, "BlackIs1", false) {
		invert(out)
	}
	if err != nil && len(out) == 0 {
		return nil, err
	}
	return out, err
}

// jbig2GlobalsCache holds decoded JBIG2Globals streams: scanned books
// often share one large symbol dictionary across all pages.
type jbig2GlobalsCache struct {
	mu    sync.Mutex
	m     map[Ref]*jbig2.Globals
	bytes int64
}

const (
	maxJBIG2Globals      = 32
	maxJBIG2GlobalsBytes = 32 << 20
)

func (d *Document) jbig2Globals(parms Dict, b *Budget, o jbig2.Options) (*jbig2.Globals, error) {
	gs := d.Stream(parms["JBIG2Globals"])
	if gs == nil {
		return nil, nil
	}
	// A JBIG2Globals stream carries raw/compressed JBIG2 segments, never
	// another JBIG2Decode filter (prevents cyclic /JBIG2Globals recursion).
	for _, f := range filterList(d, gs.Dict) {
		if f.name == "JBIG2Decode" {
			return nil, fmt.Errorf("%w: recursive JBIG2Globals", ErrFormat)
		}
	}
	ref := gs.Ref()
	c := &d.jbig2G
	if ref != (Ref{}) {
		c.mu.Lock()
		g := c.m[ref]
		c.mu.Unlock()
		if g != nil {
			return g, nil
		}
	}
	data, err := d.Decode(gs, b)
	if len(data) == 0 {
		if errors.Is(err, ErrBudget) || errors.Is(err, ErrInterrupted) {
			return nil, err
		}
		return nil, nil
	}
	g, _ := jbig2.DecodeGlobals(data, o)
	if g != nil && ref != (Ref{}) {
		cost := g.Bytes()
		if cost <= maxJBIG2GlobalsBytes {
			c.mu.Lock()
			if c.m == nil || len(c.m) >= maxJBIG2Globals || c.bytes+cost > maxJBIG2GlobalsBytes {
				c.m = map[Ref]*jbig2.Globals{}
				c.bytes = 0
			}
			c.m[ref] = g
			c.bytes += cost
			c.mu.Unlock()
		}
	}
	return g, nil
}

func (d *Document) jbig2Decode(data []byte, parms Dict, maxOut int, b *Budget, imgW, imgH int) ([]byte, error) {
	// the page bitmap is at most maxOut bytes: 8 pixels a byte (an
	// exhausted budget must not fall back to the default cap)
	if maxOut <= 0 {
		return nil, fmt.Errorf("%w: JBIG2Decode output", ErrBudget)
	}
	maxPix := int64(maxOut) * 8
	if maxPix > jbig2.DefaultMaxPixels {
		maxPix = jbig2.DefaultMaxPixels
	}
	if b != nil && b.MaxPixels > 0 && b.MaxPixels < maxPix {
		maxPix = b.MaxPixels
	}
	// the image's own size bounds the work on hostile streams (with room
	// for symbol and pattern bitmaps: at least 16M pixels)
	// (only ever lowers the cap: a 1x1 image under a small budget used to
	// raise it to 16M pixels)
	if imgW > 0 && imgH > 0 {
		if int64(imgW) <= maxPix/int64(imgH) {
			maxPix = min(maxPix, max(int64(imgW)*int64(imgH), 16<<20))
		}
	}
	o := jbig2.Options{MaxPixels: maxPix}
	g, err := d.jbig2Globals(parms, b, o)
	if err != nil {
		return nil, err
	}
	_, _, bits, err := jbig2.DecodeWithGlobals(data, g, o)
	if len(bits) > maxOut {
		return nil, fmt.Errorf("%w: JBIG2Decode output", ErrBudget)
	}
	invert(bits)
	if err != nil && len(bits) == 0 {
		return nil, err
	}
	return bits, err
}

func invert(b []byte) {
	for i := range b {
		b[i] = ^b[i]
	}
}
