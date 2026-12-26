package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"browser/imagecodec"
)

// orientUpright is the 40x20 test picture: left half red, right half
// blue, a green 10x10 square in the top-left corner.
func orientUpright() *image.RGBA {
	m := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			c := color.RGBA{255, 0, 0, 255}
			switch {
			case x < 10 && y < 10:
				c = color.RGBA{0, 255, 0, 255}
			case x >= 20:
				c = color.RGBA{0, 0, 255, 255}
			}
			m.SetRGBA(x, y, c)
		}
	}
	return m
}

// orientJPEG returns the upright picture stored for EXIF orientation o
// (it displays upright once o is applied), with its APP1 Exif segment.
func orientJPEG(t testing.TB, o int) []byte {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, imagecodec.Orient(orientUpright(), imagecodec.InverseOrientation(o)), &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	tiff := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(tiff[18:], uint16(o))
	seg := append([]byte("Exif\x00\x00"), tiff...)
	app1 := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(app1[2:], uint16(len(seg)+2))
	b := buf.Bytes()
	out := append(append(append([]byte(nil), b[:2]...), app1...), seg...)
	return append(out, b[2:]...)
}

// colorName classifies a pixel of the test picture (JPEG-tolerant).
func colorName(r, g, b uint8) string {
	switch {
	case r > 180 && g < 90 && b < 90:
		return "red"
	case g > 180 && r < 90 && b < 90:
		return "green"
	case b > 180 && r < 90 && g < 90:
		return "blue"
	}
	return "rgb(" + strconv.Itoa(int(r)) + "," + strconv.Itoa(int(g)) + "," + strconv.Itoa(int(b)) + ")"
}

// TestImageOrientationEXIF: a JPEG with EXIF orientation 6 is shown
// upright by <img> and CSS backgrounds, reports its upright natural size,
// and is drawn upright by canvas; image-orientation: none shows the
// stored pixels (same-origin image) in layout and in drawImage on a
// canvas element that has it; createImageBitmap is upright whatever the CSS (its imageOrientation
// "none" is the former name of "from-image").
func TestImageOrientationEXIF(t *testing.T) {
	o6 := orientJPEG(t, 6)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/o6.jpg" {
			w.Header().Set("Content-Type", "image/jpeg")
			w.Write(o6)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0">
<img id=a src="/o6.jpg" style="display:block">
<img id=b src="/o6.jpg" style="display:block;image-orientation:none">
<div style="width:40px;height:20px;background:url(/o6.jpg)"></div>
<div style="width:20px;height:40px;background:url(/o6.jpg);image-orientation:none"></div>
<script>
function px(ctx, x, y) { return Array.from(ctx.getImageData(x, y, 1, 1).data.slice(0, 3)).join(' '); }
onload = async () => {
	const out = [];
	out.push(a.naturalWidth + 'x' + a.naturalHeight, b.naturalWidth + 'x' + b.naturalHeight, getComputedStyle(b).imageOrientation, getComputedStyle(a).imageOrientation);
	const c = document.createElement('canvas'); c.width = 40; c.height = 40;
	const x = c.getContext('2d');
	x.drawImage(a, 0, 0); out.push(px(x, 5, 5), px(x, 30, 10));
	const c2 = document.createElement('canvas'); c2.width = 40; c2.height = 40; c2.style.imageOrientation = 'none'; document.body.append(c2);
	const y = c2.getContext('2d'); y.drawImage(a, 0, 0); out.push(px(y, 5, 35), px(y, 10, 5));
	x.clearRect(0, 0, 40, 40); x.drawImage(b, 0, 0); out.push(px(x, 5, 5));
	const up = await createImageBitmap(b), raw = await createImageBitmap(a, {imageOrientation: 'none'}); // "none": former name of from-image
	const fl = await createImageBitmap(a, {imageOrientation: 'flipY'});
	out.push(up.width + 'x' + up.height, raw.width + 'x' + raw.height);
	x.clearRect(0, 0, 40, 40); x.drawImage(fl, 0, 0); out.push(px(x, 5, 15));
	const blob = await (await fetch('/o6.jpg')).blob();
	const bb = await createImageBitmap(blob), braw = await createImageBitmap(blob, {imageOrientation: 'none'});
	out.push(bb.width + 'x' + bb.height, braw.width + 'x' + braw.height);
	document.body.dataset.done = out.join('|');
};
</script>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	var got string
	tp.waitFor("script results", func(d *Doc) bool {
		got, _ = d.Document().Body().GetAttribute("data-done")
		return got != ""
	})
	t.Logf("results: %s", got)
	f := strings.Split(got, "|")
	name := func(s string) string {
		var r, g, b int
		p := strings.Fields(s)
		if len(p) == 3 {
			r, _ = strconv.Atoi(p[0])
			g, _ = strconv.Atoi(p[1])
			b, _ = strconv.Atoi(p[2])
		}
		return colorName(uint8(r), uint8(g), uint8(b))
	}
	if len(f) != 14 {
		t.Fatalf("script results %q", got)
	}
	want := []string{"40x20", "40x20", "none", "from-image", "green", "blue", "green", "blue", "green", "40x20", "40x20", "green", "40x20", "40x20"}
	gotv := []string{f[0], f[1], f[2], f[3], name(f[4]), name(f[5]), name(f[6]), name(f[7]), name(f[8]), f[9], f[10], name(f[11]), f[12], f[13]}
	if strings.Join(gotv, " ") != strings.Join(want, " ") {
		t.Fatalf("script results %q\n got  %v\n want %v", got, gotv, want)
	}
	// painted: #a upright at y 0, #b stored (rotated back) at y 20,
	// backgrounds at y 60 (upright) and 80 (stored)
	tp.idle()
	shot, err := tp.Screenshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	at := func(x, y int) string {
		c := shot.RGBAAt(x, y)
		return colorName(c.R, c.G, c.B)
	}
	checks := []struct {
		x, y int
		want string
	}{
		{5, 5, "green"}, {30, 10, "blue"}, {15, 15, "red"}, // #a
		{5, 20 + 35, "green"}, {10, 20 + 5, "blue"}, // #b: rotated 90 CCW
		{5, 60 + 5, "green"}, {30, 60 + 10, "blue"}, // upright background
		{5, 80 + 35, "green"}, {10, 80 + 5, "blue"}, // image-orientation: none background
	}
	for _, c := range checks {
		if g := at(c.x, c.y); g != c.want {
			t.Errorf("pixel (%d,%d) = %s, want %s", c.x, c.y, g, c.want)
		}
	}
}

// TestImageOrientationCrossOrigin: image-orientation: none does not apply
// to a cross-origin image (layout and canvas), as CSS Images 3 requires.
func TestImageOrientationCrossOrigin(t *testing.T) {
	o6 := orientJPEG(t, 6)
	img := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(o6)
	}))
	defer img.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0">
<img id=b src="` + img.URL + `/o6.jpg" style="display:block;image-orientation:none">
<script>onload = () => { document.body.dataset.done = b.naturalWidth + 'x' + b.naturalHeight; };</script>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	tp.waitFor("load", func(d *Doc) bool { return d.Document().Body().HasAttribute("data-done") })
	var box string
	tp.do(func(d *Doc) {
		bb, _ := d.Layout().BorderBox(d.Document().GetElementByID("b"))
		box = strconv.Itoa(int(bb.W())) + "x" + strconv.Itoa(int(bb.H()))
	})
	if box != "40x20" {
		t.Errorf("cross-origin image-orientation:none box %s, want 40x20 (upright)", box)
	}
}

func makePNGChunk(typ string, data []byte) []byte {
	var b bytes.Buffer
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(data)))
	b.Write(lenBuf[:])
	b.WriteString(typ)
	b.Write(data)
	crc := crc32.NewIEEE()
	crc.Write([]byte(typ))
	crc.Write(data)
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	b.Write(crcBuf[:])
	return b.Bytes()
}

func pngChunks(t testing.TB, img image.Image) (ihdr, idat []byte) {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	b := buf.Bytes()
	for i := 8; i+12 <= len(b); {
		l := int(binary.BigEndian.Uint32(b[i : i+4]))
		typ := string(b[i+4 : i+8])
		data := b[i+8 : i+8+l]
		switch typ {
		case "IHDR":
			ihdr = append([]byte(nil), data...)
		case "IDAT":
			idat = append(idat, data...)
		}
		i += 12 + l
	}
	return ihdr, idat
}

// orientAPNG builds a 2-frame APNG with an eXIf orientation chunk o:
// frame 0 displays upright as orientUpright() (40x20: green top-left, red left,
// blue right) and frame 1 displays upright as a 40x20 inverted-color picture
// (blue left, red right, green bottom-right).
func orientAPNG(t testing.TB, o int) []byte {
	t.Helper()
	f0Up := orientUpright()
	f1Up := image.NewRGBA(image.Rect(0, 0, 40, 20))
	for y := 0; y < 20; y++ {
		for x := 0; x < 40; x++ {
			c := color.RGBA{0, 0, 255, 255}
			if x >= 20 {
				c = color.RGBA{255, 0, 0, 255}
			}
			if x >= 30 && y >= 10 {
				c = color.RGBA{0, 255, 0, 255}
			}
			f1Up.SetRGBA(x, y, c)
		}
	}
	inv := imagecodec.InverseOrientation(o)
	f0Raw := imagecodec.Orient(f0Up, inv)
	f1Raw := imagecodec.Orient(f1Up, inv)
	ihdr, idat0 := pngChunks(t, f0Raw)
	_, idat1 := pngChunks(t, f1Raw)
	sw, sh := uint32(f0Raw.Bounds().Dx()), uint32(f0Raw.Bounds().Dy())

	tiff := []byte("MM\x00*\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00\x00")
	binary.BigEndian.PutUint16(tiff[18:], uint16(o))

	actl := make([]byte, 8)
	binary.BigEndian.PutUint32(actl[0:], 2) // num_frames
	binary.BigEndian.PutUint32(actl[4:], 0) // num_plays (loop forever)

	fctl := func(seq uint32) []byte {
		d := make([]byte, 26)
		binary.BigEndian.PutUint32(d[0:], seq)
		binary.BigEndian.PutUint32(d[4:], sw)
		binary.BigEndian.PutUint32(d[8:], sh)
		binary.BigEndian.PutUint16(d[20:], 20)   // delay_num
		binary.BigEndian.PutUint16(d[22:], 1000) // delay_den (20ms)
		return d
	}
	fdat := make([]byte, 4+len(idat1))
	binary.BigEndian.PutUint32(fdat[0:], 2) // seq
	copy(fdat[4:], idat1)

	var out bytes.Buffer
	out.Write([]byte("\x89PNG\r\n\x1a\n"))
	out.Write(makePNGChunk("IHDR", ihdr))
	out.Write(makePNGChunk("eXIf", tiff))
	out.Write(makePNGChunk("acTL", actl))
	out.Write(makePNGChunk("fcTL", fctl(0)))
	out.Write(makePNGChunk("IDAT", idat0))
	out.Write(makePNGChunk("fcTL", fctl(1)))
	out.Write(makePNGChunk("fdAT", fdat))
	out.Write(makePNGChunk("IEND", nil))
	return out.Bytes()
}

// TestAnimatedAPNGEXIFOrientation: an animated APNG with EXIF orientation 6
// (stored 20x40, upright 40x20) has oriented dimensions and pixels for every
// frame in both kept-in-memory and on-demand decoded modes, and reports upright
// naturalWidth/naturalHeight in <img>.
func TestAnimatedAPNGEXIFOrientation(t *testing.T) {
	apng := orientAPNG(t, 6)
	if o := imagecodec.Orientation(apng); o != 6 {
		t.Fatalf("Orientation = %d, want 6", o)
	}
	// Pre-decoded (kept frames) mode
	st := decodeAnimatedLimit(apng, nil, maxAnimFramePixels, 1<<20)
	if st == nil || st.n != 2 || len(st.frames) != 2 {
		t.Fatalf("kept decode failed: %+v", st)
	}
	if st.buf.Rect.Dx() != 40 || st.buf.Rect.Dy() != 20 {
		t.Fatalf("kept buf size %v, want 40x20", st.buf.Rect)
	}
	for i, want := range []struct {
		x, y int
		col  string
	}{
		{5, 5, "green"},
		{35, 15, "blue"},
	} {
		c := st.frames[0].RGBAAt(want.x, want.y)
		if g := colorName(c.R, c.G, c.B); g != want.col {
			t.Errorf("kept frame 0[%d] (%d,%d) = %s, want %s", i, want.x, want.y, g, want.col)
		}
	}
	if c := st.frames[1].RGBAAt(35, 15); colorName(c.R, c.G, c.B) != "green" {
		t.Errorf("kept frame 1 (35,15) = %v, want green", c)
	}
	if c := st.frames[1].RGBAAt(5, 5); colorName(c.R, c.G, c.B) != "blue" {
		t.Errorf("kept frame 1 (5,5) = %v, want blue", c)
	}

	// On-demand decoded mode (keep = 1 forces st.dec != nil)
	st2 := decodeAnimatedLimit(apng, nil, maxAnimFramePixels, 1)
	if st2 == nil || st2.dec == nil {
		t.Fatalf("on-demand decode failed: %+v", st2)
	}
	if st2.buf.Rect.Dx() != 40 || st2.buf.Rect.Dy() != 20 {
		t.Fatalf("on-demand buf size %v, want 40x20", st2.buf.Rect)
	}
	if c := st2.buf.RGBAAt(5, 5); colorName(c.R, c.G, c.B) != "green" {
		t.Errorf("on-demand frame 0 (5,5) = %v, want green", c)
	}
	// Advance to frame 1 via syncAnimDecoded
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a.png" {
			w.Header().Set("Content-Type", "image/png")
			w.Write(apng)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body style="margin:0"><img id=a src="/a.png" style="display:block"><script>
onload = () => { document.body.dataset.done = a.naturalWidth + 'x' + a.naturalHeight; };
</script></body>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	var nat string
	tp.waitFor("apng load", func(d *Doc) bool {
		nat, _ = d.Document().Body().GetAttribute("data-done")
		return nat != ""
	})
	if nat != "40x20" {
		t.Errorf("<img> natural size = %s, want 40x20", nat)
	}
	// Exercise syncAnimDecoded on the page loop with st2
	tp.do(func(d *Doc) {
		e := &imgEntry{url: "test://apng", state: imgOK, img: st2.buf, anim: st2}
		st2.cur = 1
		d.ds.syncAnimDecoded(e)
		if st2.shown != 1 {
			t.Errorf("on-demand shown = %d, want 1", st2.shown)
		}
		if c := st2.buf.RGBAAt(35, 15); colorName(c.R, c.G, c.B) != "green" {
			t.Errorf("on-demand frame 1 (35,15) = %v, want green", c)
		}
		if c := st2.buf.RGBAAt(5, 5); colorName(c.R, c.G, c.B) != "blue" {
			t.Errorf("on-demand frame 1 (5,5) = %v, want blue", c)
		}
	})
}
