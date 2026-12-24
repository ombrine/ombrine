package engine

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestImageForWebGLStraightAlpha: WebGL uploads get the straight-alpha
// decode (colour kept under alpha 0, no premultiply rounding), and an SVG
// image without an intrinsic size is 0x0.
func TestImageForWebGLStraightAlpha(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	src.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 0})
	src.SetNRGBA(1, 0, color.NRGBA{191, 127, 255, 64})
	var pb bytes.Buffer
	png.Encode(&pb, src)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(pb.Bytes())
		case "/v.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><rect width="50" height="50" fill="blue"/></svg>`))
		case "/o.png":
			w.Header().Set("Content-Type", "image/png")
			w.Write(orientedPNG(t))
		case "/n.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><rect width="10" height="10"/></svg>`))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><img id=a src="/a.png"><img id=n src="/n.svg"><img id=v src="/v.svg"><img id=vs src="/v.svg" width=20 height=10><img id=o src="/o.png">`))
		}
	}))
	defer srv.Close()
	tp := newTestPage(t, false)
	tp.load(srv.URL + "/p")
	var straight, svgImg, vbImg, vbSized, oriented image.Image
	tp.do(func(d *Doc) {
		doc := d.Document()
		straight = d.ds.imageForWebGL(doc.GetElementByID("a"))
		svgImg = d.ds.imageForWebGL(doc.GetElementByID("n"))
		vbImg = d.ds.imageForWebGL(doc.GetElementByID("v"))
		vbSized = d.ds.imageForWebGL(doc.GetElementByID("vs"))
		oriented = d.ds.imageForWebGL(doc.GetElementByID("o"))
	})
	if straight == nil {
		t.Fatal("no image")
	}
	for x, want := range []color.NRGBA{{255, 0, 0, 0}, {191, 127, 255, 64}} {
		got := color.NRGBAModel.Convert(straight.At(x, 0)).(color.NRGBA)
		if got != want {
			t.Errorf("pixel %d = %v, want %v (%T)", x, got, want, straight)
		}
	}
	if svgImg == nil || !svgImg.Bounds().Empty() {
		t.Errorf("SVG without intrinsic size: got %v, want an empty image", svgImg)
	}
	if vbImg == nil || !vbImg.Bounds().Empty() {
		t.Errorf("SVG with only a viewBox: got %v, want an empty image", vbImg)
	}
	if vbSized == nil || vbSized.Bounds().Dx() != 20 || vbSized.Bounds().Dy() != 10 {
		t.Errorf("SVG without natural size, <img width=20 height=10>: got %v", vbSized)
	}
	// orientation 6 (rotate 90 CW): the 2x1 source becomes 1x2, its left
	// (red) pixel on top
	if oriented == nil || oriented.Bounds().Dx() != 1 || oriented.Bounds().Dy() != 2 {
		t.Fatalf("EXIF-oriented PNG: got %v", oriented)
	}
	if c := color.NRGBAModel.Convert(oriented.At(0, 0)).(color.NRGBA); c != (color.NRGBA{255, 0, 0, 255}) {
		t.Errorf("EXIF-oriented top pixel %v, want red", c)
	}
}

// orientedPNG is a 2x1 PNG (red, green) with an eXIf chunk saying
// orientation 6.
func orientedPNG(t *testing.T) []byte {
	src := image.NewNRGBA(image.Rect(0, 0, 2, 1))
	src.SetNRGBA(0, 0, color.NRGBA{255, 0, 0, 255})
	src.SetNRGBA(1, 0, color.NRGBA{0, 255, 0, 255})
	var b bytes.Buffer
	if err := png.Encode(&b, src); err != nil {
		t.Fatal(err)
	}
	// big-endian TIFF with one IFD entry: Orientation (0x112), SHORT, 1, 6
	exif := []byte{'M', 'M', 0, 42, 0, 0, 0, 8, 0, 1, 0x01, 0x12, 0, 3, 0, 0, 0, 1, 0, 6, 0, 0, 0, 0, 0, 0}
	chunk := make([]byte, 0, len(exif)+12)
	chunk = binary.BigEndian.AppendUint32(chunk, uint32(len(exif)))
	chunk = append(chunk, "eXIf"...)
	chunk = append(chunk, exif...)
	chunk = binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
	p := b.Bytes()
	// insert after IHDR (8-byte signature + 25-byte IHDR chunk)
	out := append([]byte{}, p[:33]...)
	out = append(out, chunk...)
	return append(out, p[33:]...)
}
