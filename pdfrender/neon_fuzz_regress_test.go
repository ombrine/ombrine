package pdfrender

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/gfx"
	"browser/pdfread"
)

// TestCyclicBlendModeArray: /BM 5 0 R where object 5 is [5 0 R] made
// blendMode recurse forever: a fatal, unrecoverable stack overflow.
// Nested arrays inside /BM are now skipped.
func TestCyclicBlendModeArray(t *testing.T) {
	data := pageDoc("/GS1 gs 0 0 1 rg 0 0 50 50 re f", "<< /ExtGState << /GS1 6 0 R >> >>",
		"[5 0 R /Multiply]",
		"<< /BM 5 0 R /ca 0.5 >>")
	d, err := pdfread.Open(data, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1}); err != nil {
		t.Fatal(err)
	}
	if got := blendMode(d, d.Resolve(pdfread.Ref{Num: 5})); got != gfx.Multiply {
		t.Errorf("blend mode %v, want Multiply", got)
	}
}

// TestCyclicSoftMask: an image whose /SMask is itself (or a two-image
// cycle) recursed decodeImage → applyMasks → decodeGrayMask until the
// stack overflowed (fatal). A soft-mask image's own /SMask and /Mask
// are ignored (ISO 32000-1 Table 89).
func TestCyclicSoftMask(t *testing.T) {
	img := func(mask int) string {
		return stream(fmt.Sprintf("/Type /XObject /Subtype /Image /Width 1 /Height 1 /BitsPerComponent 8 /ColorSpace /DeviceGray /SMask %d 0 R", mask), "\x80")
	}
	for _, objs := range [][]string{{img(5)}, {img(6), img(5)}} {
		d, err := pdfread.Open(pageDoc("q 50 0 0 50 0 0 cm /Im1 Do Q", "<< /XObject << /Im1 5 0 R >> >>", objs...), pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1}); err != nil {
			t.Fatal(err)
		}
	}
}

// TestStitchingFunctionDAG: a few stitching functions each listing the
// next one 200 times expand to 200^6 nodes; loading took far past the
// deadline. The expanded tree is capped (maxFuncNodes) and shared
// references are loaded once.
func TestStitchingFunctionDAG(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /Contents 4 0 R /Resources << /Shading << /Sh1 5 0 R >> >> >>",
		stream("", "/Sh1 sh"),
		"<< /ShadingType 2 /ColorSpace /DeviceRGB /Coords [0 0 100 0] /Function 6 0 R >>",
	}
	const depth, fan = 6, 200
	for lvl := 0; lvl < depth; lvl++ {
		var fns, bnds, encs strings.Builder
		for k := 0; k < fan; k++ {
			fmt.Fprintf(&fns, "%d 0 R ", 7+lvl)
			if k > 0 {
				fmt.Fprintf(&bnds, "%g ", float64(k)/fan)
			}
			encs.WriteString("0 1 ")
		}
		objs = append(objs, fmt.Sprintf("<< /FunctionType 3 /Domain [0 1] /Functions [%s] /Bounds [%s] /Encode [%s] >>", fns.String(), bnds.String(), encs.String()))
	}
	objs = append(objs, "<< /FunctionType 2 /Domain [0 1] /C0 [0 0 0] /C1 [1 1 1] /N 1 >>")
	d, err := pdfread.Open(buildPDF(objs, ""), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Now()
	New(d, Options{}).RenderPage(0, RenderOptions{Scale: 1})
	if el := time.Since(t0); el > time.Second {
		t.Errorf("render took %v", el)
	}
	// a legitimately shared sub-function within the cap still loads
	r := New(d, Options{})
	if _, err := r.loadFunction(pdfread.Ref{Num: 6 + depth - 1}, nil); err != nil {
		t.Errorf("one-level stitching function: %v", err)
	}
	if _, err := r.loadFunction(pdfread.Ref{Num: 6}, nil); err == nil {
		t.Error("200^6-node function tree loaded")
	}
}

// TestCodespaceRangeCap: 64000 codespace ranges made every shown byte
// scan them all (seconds per Tj, no deadline poll).
func TestCodespaceRangeCap(t *testing.T) {
	var cm strings.Builder
	for i := 0; i < 64; i++ {
		cm.WriteString("1000 begincodespacerange\n")
		for j := 0; j < 1000; j++ {
			cm.WriteString("<0001> <0001>\n")
		}
		cm.WriteString("endcodespacerange\n")
	}
	d, err := pdfread.Open(pageDoc("", "<< >>"), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	c := New(d, Options{}).parseCMap([]byte(cm.String()), 0)
	if c == nil || len(c.spaces) > maxCodespaces {
		t.Fatalf("codespaces not capped: %v", c != nil && len(c.spaces) > maxCodespaces)
	}
}
