package webapi_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"runtime"
	"strings"
	"testing"
	"time"

	"browser/dom"
	"browser/webapi"
	"browser/webapi/webapitest"
)

const cvPage = `<!doctype html><body><canvas id=c width=40 height=30></canvas><canvas id=d></canvas>
<img id=xo src="http://other.test/a.png"><img id=so src="/a.png"><img id=cors src="http://other.test/b.png" crossorigin>
<img id=pending src="/pending.png"></body>`

// cvErr evaluates expr and yields the name of the exception it throws.
func cvErr(expr string) string {
	return `(() => { try { ` + expr + `; return 'none' } catch (e) { return e.name } })()`
}

func cvEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, cvPage)
	e.Run(`var c = document.getElementById('c'), ctx = c.getContext('2d');`)
	return e
}

func solidImage(w, h int, col color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < len(img.Pix); i += 4 {
		img.Pix[i], img.Pix[i+1], img.Pix[i+2], img.Pix[i+3] = col.R, col.G, col.B, col.A
	}
	return img
}

func TestCanvasContextBasics(t *testing.T) {
	e := cvEnv(t)
	e.Expect(`c.getContext('2d') === ctx`, "true")
	e.Expect(`ctx instanceof CanvasRenderingContext2D && ctx.canvas === c`, "true")
	e.Expect(`c.getContext('webgl') === null && c.getContext('bitmaprenderer') === null`, "true")
	e.Expect(`c.width + 'x' + c.height`, "40x30")
	e.Expect(`const d = document.getElementById('d'); d.width + 'x' + d.height`, "300x150")
	e.Expect(cvErr(`c.getContext()`), "TypeError")
	e.Expect(`JSON.stringify(ctx.getContextAttributes())`, `{"alpha":true,"colorSpace":"srgb","desynchronized":false,"willReadFrequently":false}`)
	e.Expect(`ctx.isContextLost()`, "false")
	e.Expect(`Object.prototype.toString.call(ctx)`, "[object CanvasRenderingContext2D]")
	e.Expect(cvErr(`CanvasRenderingContext2D.prototype.fillRect.call({}, 0, 0, 1, 1)`), "TypeError")
	e.Expect(cvErr(`ctx.fillRect(0, 0, 1)`), "TypeError")
}

func TestCanvasFillRect(t *testing.T) {
	e := cvEnv(t)
	before := e.Renders
	e.Run(`ctx.fillStyle = 'red'; ctx.fillRect(0, 0, 10, 10);`)
	e.Expect(`Array.from(ctx.getImageData(5, 5, 1, 1).data).join()`, "255,0,0,255")
	e.Expect(`Array.from(ctx.getImageData(15, 15, 1, 1).data).join()`, "0,0,0,0")
	if e.Renders == before {
		t.Errorf("drawing did not request a render")
	}
	n := e.Doc.GetElementByID("c")
	bmp := e.W.CanvasBitmap(n)
	if bmp == nil {
		t.Fatal("CanvasBitmap returned nil")
	}
	if b := bmp.Bounds(); b.Dx() != 40 || b.Dy() != 30 {
		t.Errorf("bitmap bounds %v", b)
	}
	if got := bmp.RGBAAt(5, 5); got != (color.RGBA{255, 0, 0, 255}) {
		t.Errorf("pixel (5,5) = %v", got)
	}
	if got := bmp.RGBAAt(20, 20); got != (color.RGBA{}) {
		t.Errorf("pixel (20,20) = %v", got)
	}
	if e.W.CanvasBitmap(e.Doc.GetElementByID("d")) != nil {
		t.Errorf("canvas without context should have no bitmap")
	}
	e.Run(`ctx.clearRect(0, 0, 5, 5)`)
	e.Expect(`ctx.getImageData(1, 1, 1, 1).data[3]`, "0")
	e.Run(`ctx.strokeStyle = 'blue'; ctx.lineWidth = 2; ctx.strokeRect(20, 10, 10, 10)`)
	e.Expect(`Array.from(ctx.getImageData(20, 15, 1, 1).data).join()`, "0,0,255,255")
	e.Expect(`ctx.getImageData(25, 15, 1, 1).data[3]`, "0")
}

func TestCanvasStyles(t *testing.T) {
	e := cvEnv(t)
	e.Expect(`ctx.fillStyle`, "#000000")
	e.Expect(`ctx.fillStyle = 'red'; ctx.fillStyle`, "#ff0000")
	e.Expect(`ctx.fillStyle = 'rgba(0, 0, 255, 0.5)'; ctx.fillStyle`, "rgba(0, 0, 255, 0.5)")
	e.Expect(`ctx.fillStyle = 'not a color'; ctx.fillStyle`, "rgba(0, 0, 255, 0.5)")
	e.Expect(`ctx.strokeStyle = 'hsl(120, 100%, 50%)'; ctx.strokeStyle`, "#00ff00")
	e.Expect(`ctx.shadowColor = 'white'; ctx.shadowColor`, "#ffffff")
	e.Expect(`var g = ctx.createLinearGradient(0, 0, 10, 0); ctx.fillStyle = g; ctx.fillStyle === g`, "true")
	e.Expect(`g instanceof CanvasGradient`, "true")
	e.Expect(`ctx.save(); ctx.fillStyle = 'green'; ctx.restore(); ctx.fillStyle === g`, "true")
	e.Expect(`ctx.globalAlpha = 0.5; ctx.globalAlpha = 2; ctx.globalAlpha`, "0.5")
	e.Expect(`ctx.globalCompositeOperation = 'multiply'; ctx.globalCompositeOperation = 'bogus'; ctx.globalCompositeOperation`, "multiply")
	e.Expect(`ctx.lineWidth = 3; ctx.lineWidth = -1; ctx.lineWidth`, "3")
	e.Expect(`ctx.lineCap = 'round'; ctx.lineCap = 'x'; ctx.lineCap`, "round")
	e.Expect(`ctx.setLineDash([1, 2, 3]); ctx.getLineDash().join()`, "1,2,3,1,2,3")
	e.Expect(`ctx.font`, "10px sans-serif")
	e.Expect(`ctx.font = 'bold 20px serif'; ctx.font`, "bold 20px serif")
	e.Expect(`ctx.textAlign = 'center'; ctx.textAlign`, "center")
	e.Expect(`ctx.imageSmoothingEnabled = false; ctx.imageSmoothingEnabled`, "false")
	e.Expect(`ctx.imageSmoothingQuality = 'high'; ctx.imageSmoothingQuality`, "high")
	e.Expect(`ctx.filter`, "none")
	e.Expect(`ctx.reset(); ctx.fillStyle + ' ' + ctx.lineWidth + ' ' + ctx.font`, "#000000 1 10px sans-serif")
}

func TestCanvasGradients(t *testing.T) {
	e := cvEnv(t)
	e.Run(`var g = ctx.createLinearGradient(0, 0, 40, 0);
		g.addColorStop(0, 'red'); g.addColorStop(1, 'blue');
		ctx.fillStyle = g; ctx.fillRect(0, 0, 40, 30);`)
	e.Expect(`const p = ctx.getImageData(0, 5, 1, 1).data; p[0] > 200 && p[2] < 50`, "true")
	e.Expect(`const q = ctx.getImageData(39, 5, 1, 1).data; q[2] > 200 && q[0] < 50`, "true")
	e.Expect(cvErr(`g.addColorStop(0.5, 'nope')`), "SyntaxError")
	e.Expect(cvErr(`g.addColorStop(2, 'red')`), "IndexSizeError")
	e.Expect(cvErr(`g.addColorStop(NaN, 'red')`), "TypeError")
	e.Expect(cvErr(`ctx.createLinearGradient(0, 0, Infinity, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.createRadialGradient(0, 0, -1, 0, 0, 5)`), "IndexSizeError")
	e.Expect(`ctx.createConicGradient(0, 10, 10) instanceof CanvasGradient`, "true")
	e.Expect(cvErr(`new CanvasGradient()`), "TypeError")
}

func TestCanvasPathsAndFillRule(t *testing.T) {
	e := cvEnv(t)
	e.Run(`ctx.fillStyle = '#0f0';
		ctx.beginPath(); ctx.rect(0, 0, 30, 30); ctx.rect(10, 10, 10, 10); ctx.fill('evenodd');`)
	e.Expect(`ctx.getImageData(15, 15, 1, 1).data[3]`, "0")
	e.Expect(`ctx.getImageData(5, 5, 1, 1).data[1]`, "255")
	e.Run(`ctx.fill('nonzero')`)
	e.Expect(`ctx.getImageData(15, 15, 1, 1).data[1]`, "255")
	e.Expect(cvErr(`ctx.fill('bogus')`), "TypeError")
	e.Expect(`ctx.isPointInPath(15, 15) + ' ' + ctx.isPointInPath(15, 15, 'evenodd') + ' ' + ctx.isPointInPath(35, 5)`, "true false false")
	e.Run(`ctx.beginPath(); ctx.moveTo(0, 0); ctx.lineTo(40, 0); ctx.lineWidth = 4;`)
	e.Expect(`ctx.isPointInStroke(20, 1) + ' ' + ctx.isPointInStroke(20, 10)`, "true false")
	e.Expect(cvErr(`ctx.arc(10, 10, -1, 0, 1)`), "IndexSizeError")
	e.Expect(cvErr(`ctx.roundRect(0, 0, 10, 10, [1, 2, 3, 4, 5])`), "RangeError")
	e.Expect(cvErr(`ctx.roundRect(0, 0, 10, 10, [1, {x: 2, y: 3}])`), "none")
	e.Expect(cvErr(`ctx.arcTo(0, 0, 1, 1, -2)`), "IndexSizeError")
	e.Expect(cvErr(`ctx.ellipse(10, 10, 5, 3, 0, 0, Math.PI * 2, true)`), "none")
	e.Expect(cvErr(`ctx.bezierCurveTo(1, 2, 3, 4, 5)`), "TypeError")
}

func TestCanvasTransforms(t *testing.T) {
	e := cvEnv(t)
	e.Run(`ctx.translate(10, 10); ctx.fillRect(0, 0, 5, 5);`)
	e.Expect(`ctx.getImageData(12, 12, 1, 1).data[3] + ' ' + ctx.getImageData(2, 2, 1, 1).data[3]`, "255 0")
	e.Expect(`const m = ctx.getTransform(); m instanceof DOMMatrix && m.e === 10 && m.f === 10`, "true")
	e.Expect(`ctx.scale(2, 3); const m2 = ctx.getTransform(); m2.a + ',' + m2.d`, "2,3")
	e.Expect(`ctx.setTransform({a: 2, d: 2, e: 1}); const m3 = ctx.getTransform(); [m3.a, m3.b, m3.c, m3.d, m3.e, m3.f].join()`, "2,0,0,2,1,0")
	e.Expect(`ctx.setTransform(new DOMMatrix([1, 0, 0, 1, 7, 8])); ctx.getTransform().f`, "8")
	e.Expect(cvErr(`ctx.setTransform({a: 2, m11: 3})`), "TypeError")
	e.Expect(`ctx.setTransform(1, 0, 0, 1, 3, 4); ctx.getTransform().e`, "3")
	e.Expect(`ctx.resetTransform(); ctx.getTransform().isIdentity`, "true")
	e.Expect(`ctx.setTransform(); ctx.getTransform().isIdentity`, "true")
	e.Expect(`ctx.rotate(Math.PI / 2); Math.round(ctx.getTransform().b)`, "1")
	e.Expect(`ctx.resetTransform(); ctx.transform(1, 0, 0, 1, 5, 0); ctx.transform(1, 0, 0, 1, 5, 0); ctx.getTransform().e`, "10")
}

func TestCanvasImageData(t *testing.T) {
	e := cvEnv(t)
	e.Expect(`var id = ctx.createImageData(2, 2); id.width + 'x' + id.height + ' ' + id.data.length + ' ' + id.colorSpace`, "2x2 16 srgb")
	e.Expect(`id.data instanceof Uint8ClampedArray && id.data === id.data`, "true")
	e.Run(`id.data[0] = 10; id.data[1] = 20; id.data[2] = 30; id.data[3] = 255; id.data[7] = 300;
		ctx.putImageData(id, 3, 3);`)
	e.Expect(`Array.from(ctx.getImageData(3, 3, 2, 1).data).join()`, "10,20,30,255,0,0,0,255")
	// Dirty rectangle: only the second row.
	e.Run(`const id2 = new ImageData(2, 2); id2.data.fill(200); ctx.putImageData(id2, 10, 10, 0, 1, 2, 1);`)
	e.Expect(`ctx.getImageData(10, 10, 1, 1).data[3] + ' ' + ctx.getImageData(10, 11, 1, 1).data[0]`, "0 200")
	e.Expect(`new ImageData(new Uint8ClampedArray(16), 2).height`, "2")
	e.Expect(`const arr = new Uint8ClampedArray(8); new ImageData(arr, 1, 2).data === arr`, "true")
	e.Expect(cvErr(`new ImageData(0, 1)`), "IndexSizeError")
	e.Expect(cvErr(`new ImageData(new Uint8ClampedArray(5), 1)`), "InvalidStateError")
	e.Expect(cvErr(`new ImageData(new Uint8ClampedArray(12), 2)`), "IndexSizeError")
	e.Expect(cvErr(`new ImageData(new Uint8ClampedArray(16), 2, 3)`), "IndexSizeError")
	e.Expect(cvErr(`new ImageData(new Uint8Array(4), 1)`), "IndexSizeError")
	e.Expect(cvErr(`new ImageData(1)`), "TypeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 0, 1)`), "IndexSizeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, NaN, 1)`), "TypeError")
	e.Expect(cvErr(`ctx.createImageData(0, 5)`), "IndexSizeError")
	e.Expect(cvErr(`ctx.putImageData({}, 0, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.putImageData(id, 0, 0, 0)`), "TypeError")
	e.Expect(`ctx.createImageData(id).width`, "2")
	e.Expect(`ctx.getImageData(0, 0, 2, 2, {colorSpace: 'display-p3'}).colorSpace`, "display-p3")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 2, 2, {colorSpace: 'bogus'})`), "TypeError")
	// Negative sizes extend up/left.
	e.Expect(`ctx.getImageData(5, 5, -2, -2).width`, "2")
	// structuredClone copies the pixels.
	e.Expect(`const cl = structuredClone(id); cl !== id && cl instanceof ImageData && cl.data !== id.data && Array.from(cl.data).join() === Array.from(id.data).join()`, "true")
}

func TestCanvasDrawImage(t *testing.T) {
	e := cvEnv(t)
	e.Run(`var src = document.createElement('canvas'); src.width = 2; src.height = 2;
		const sctx = src.getContext('2d'); sctx.fillStyle = '#f00'; sctx.fillRect(0, 0, 2, 2);
		ctx.imageSmoothingEnabled = false;
		ctx.drawImage(src, 0, 0, 20, 20);`)
	e.Expect(`Array.from(ctx.getImageData(10, 10, 1, 1).data).join()`, "255,0,0,255")
	e.Expect(`ctx.getImageData(25, 25, 1, 1).data[3]`, "0")
	e.Run(`ctx.drawImage(src, 30, 0)`)
	e.Expect(`ctx.getImageData(31, 1, 1, 1).data[0]`, "255")
	e.Run(`ctx.drawImage(src, 0, 0, 1, 1, 30, 20, 4, 4)`)
	e.Expect(`ctx.getImageData(33, 23, 1, 1).data[0]`, "255")
	e.Expect(cvErr(`ctx.drawImage({}, 0, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.drawImage(new ImageData(1, 1), 0, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.drawImage(document.body, 0, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.drawImage(src, 0)`), "TypeError")
	e.Expect(cvErr(`ctx.drawImage(src, 0, 0, 1)`), "TypeError")
	e.Expect(cvErr(`const z = document.createElement('canvas'); z.width = 0; ctx.drawImage(z, 0, 0)`), "InvalidStateError")
	// An image that is not loaded draws nothing.
	e.Expect(cvErr(`ctx.drawImage(document.getElementById('pending'), 0, 0)`), "none")
	e.Expect(cvErr(`ctx.drawImage(document.createElement('video'), 0, 0)`), "none")
	// Drawing a canvas onto itself.
	e.Expect(cvErr(`ctx.drawImage(c, 1, 1)`), "none")
	// Patterns.
	e.Run(`ctx.reset(); const pat = ctx.createPattern(src, 'repeat'); ctx.fillStyle = pat; ctx.fillRect(0, 0, 40, 30);`)
	e.Expect(`ctx.getImageData(35, 25, 1, 1).data[0]`, "255")
	e.Expect(`ctx.fillStyle instanceof CanvasPattern`, "true")
	e.Expect(cvErr(`ctx.createPattern(src, 'bogus')`), "SyntaxError")
	e.Expect(`ctx.createPattern(document.getElementById('pending'), 'repeat')`, "null")
	e.Expect(cvErr(`ctx.createPattern(src, null).setTransform({e: 1})`), "none")
}

func TestCanvasImageElement(t *testing.T) {
	e := cvEnv(t)
	e.Images[e.Doc.GetElementByID("so")] = solidImage(4, 4, color.RGBA{0, 0, 255, 255})
	e.Images[e.Doc.GetElementByID("xo")] = solidImage(4, 4, color.RGBA{0, 255, 0, 255})
	e.Images[e.Doc.GetElementByID("cors")] = solidImage(4, 4, color.RGBA{255, 255, 0, 255})
	// the host fetched 'cors' in CORS mode and the CORS check passed
	// (provenance; the crossorigin attribute alone never makes it clean)
	e.CleanImages = map[*dom.Node]bool{e.Doc.GetElementByID("cors"): true}
	e.Run(`ctx.drawImage(document.getElementById('so'), 0, 0)`)
	e.Expect(`Array.from(ctx.getImageData(1, 1, 1, 1).data).join()`, "0,0,255,255")
	e.Run(`ctx.drawImage(document.getElementById('cors'), 10, 0)`)
	e.Expect(`ctx.getImageData(11, 1, 1, 1).data[0]`, "255")
	e.Expect(`c.toDataURL().slice(0, 22)`, "data:image/png;base64,")
	// Cross-origin image taints the canvas.
	e.Run(`ctx.drawImage(document.getElementById('xo'), 20, 0)`)
	e.Expect(cvErr(`ctx.getImageData(0, 0, 1, 1)`), "SecurityError")
	e.Expect(cvErr(`c.toDataURL()`), "SecurityError")
	e.Expect(cvErr(`c.toBlob(() => {})`), "SecurityError")
	// Pixels were still drawn.
	if got := e.W.CanvasBitmap(e.Doc.GetElementByID("c")).RGBAAt(21, 1); got != (color.RGBA{0, 255, 0, 255}) {
		t.Errorf("cross-origin pixel = %v", got)
	}
	// Resizing does not clear the taint; a tainted canvas taints others.
	e.Expect(cvErr(`c.width = 40; ctx.getImageData(0, 0, 1, 1)`), "SecurityError")
	e.Run(`var d = document.getElementById('d'), dctx = d.getContext('2d'); dctx.drawImage(c, 0, 0);`)
	e.Expect(cvErr(`dctx.getImageData(0, 0, 1, 1)`), "SecurityError")
	// A pattern of a cross-origin image taints when used.
	e.Run(`var o = document.createElement('canvas'), octx = o.getContext('2d');
		octx.fillStyle = octx.createPattern(document.getElementById('xo'), 'repeat');`)
	e.Expect(cvErr(`octx.getImageData(0, 0, 1, 1)`), "SecurityError")
	// createImageBitmap of a cross-origin image is not origin-clean either.
	e.Run(`var r; createImageBitmap(document.getElementById('xo')).then(b => {
		const k = document.createElement('canvas').getContext('2d'); k.drawImage(b, 0, 0);
		try { k.getImageData(0, 0, 1, 1); r = 'clean' } catch (err) { r = err.name } });`)
	e.RunTasks()
	e.Expect(`r`, "SecurityError")
	// Adding crossorigin to an image loaded without CORS does not launder
	// it (audit F4): cleanliness comes from load provenance only.
	e.Run(`document.getElementById('xo').setAttribute('crossorigin', 'anonymous');
		var q = document.createElement('canvas').getContext('2d'); q.drawImage(document.getElementById('xo'), 0, 0);`)
	e.Expect(cvErr(`q.getImageData(0, 0, 1, 1)`), "SecurityError")
}

func TestCanvasToDataURL(t *testing.T) {
	e := cvEnv(t)
	e.Run(`ctx.fillStyle = '#123456'; ctx.fillRect(0, 0, 40, 30)`)
	u := e.String(`c.toDataURL()`)
	const pfx = "data:image/png;base64,"
	if !strings.HasPrefix(u, pfx) {
		t.Fatalf("toDataURL = %.40q", u)
	}
	raw, err := base64.StdEncoding.DecodeString(u[len(pfx):])
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != 40 || b.Dy() != 30 {
		t.Errorf("decoded size %v", b)
	}
	if r, g, b, a := img.At(10, 10).RGBA(); r>>8 != 0x12 || g>>8 != 0x34 || b>>8 != 0x56 || a>>8 != 255 {
		t.Errorf("decoded pixel %x %x %x %x", r>>8, g>>8, b>>8, a>>8)
	}
	e.Expect(`c.toDataURL('image/jpeg', 0.5).slice(0, 23)`, "data:image/jpeg;base64,")
	e.Expect(`c.toDataURL('image/bogus').slice(0, 22)`, pfx)
	e.Expect(`document.getElementById('d').toDataURL().slice(0, 22)`, pfx)
	e.Expect(`const z = document.createElement('canvas'); z.height = 0; z.toDataURL()`, "data:,")
	e.Run(`var called = 'no'; c.toBlob(b => { called = (b === null || b instanceof Blob) ? 'yes' : 'bad' });`)
	e.Expect(`called`, "no")
	e.RunTasks()
	e.Expect(`called`, "yes")
	e.Expect(cvErr(`c.toBlob()`), "TypeError")
}

func TestCanvasText(t *testing.T) {
	e := cvEnv(t)
	e.Expect(`var m = ctx.measureText('Hello'); m instanceof TextMetrics && m.width > 0`, "true")
	e.Expect(`ctx.measureText('').width`, "0")
	e.Expect(`typeof m.actualBoundingBoxAscent + typeof m.fontBoundingBoxDescent + typeof m.alphabeticBaseline`, "numbernumbernumber")
	e.Expect(`ctx.font = '20px sans-serif'; ctx.measureText('Hello').width > m.width`, "true")
	e.Expect(cvErr(`ctx.measureText()`), "TypeError")
	e.Run(`ctx.fillStyle = 'black'; ctx.fillText('MMMM', 0, 25);`)
	e.Expect(`Array.from(ctx.getImageData(0, 0, 40, 30).data).some((v, i) => i % 4 === 3 && v > 0)`, "true")
	e.Expect(cvErr(`ctx.strokeText('x', 0, 10, 100)`), "none")
}

func TestCanvasPath2D(t *testing.T) {
	e := cvEnv(t)
	e.Run(`var p = new Path2D('M0 0 H10 V10 H0 Z'); ctx.fillStyle = '#00f'; ctx.fill(p);`)
	e.Expect(`ctx.getImageData(5, 5, 1, 1).data[2] + ' ' + ctx.getImageData(15, 15, 1, 1).data[3]`, "255 0")
	e.Expect(`ctx.isPointInPath(p, 5, 5) + ' ' + ctx.isPointInPath(p, 50, 50)`, "true false")
	e.Expect(`ctx.isPointInStroke(p, 10, 5)`, "true")
	e.Run(`var q = new Path2D(); q.addPath(p, {e: 20, f: 10}); ctx.fill(q);`)
	e.Expect(`ctx.getImageData(25, 15, 1, 1).data[2]`, "255")
	e.Expect(`const p3 = new Path2D(p); ctx.isPointInPath(p3, 5, 5)`, "true")
	e.Expect(`const p4 = new Path2D(); p4.rect(0, 0, 2, 2); p4.arc(5, 5, 1, 0, 1); p4.roundRect(0, 0, 4, 4, 1); ctx.isPointInPath(p4, 1, 1)`, "true")
	e.Expect(cvErr(`new Path2D().addPath({})`), "TypeError")
	e.Expect(cvErr(`new Path2D().arc(0, 0, -1, 0, 1)`), "IndexSizeError")
	e.Run(`ctx.save(); ctx.beginPath(); ctx.clip(new Path2D('M30 0h10v10h-10z')); ctx.fillStyle = '#f00'; ctx.fillRect(0, 0, 40, 30); ctx.restore();`)
	e.Expect(`ctx.getImageData(35, 5, 1, 1).data[0] + ' ' + ctx.getImageData(35, 25, 1, 1).data[0]`, "255 0")
	e.Expect(`new Path2D('M 0 0 L garbage') instanceof Path2D`, "true")
}

func TestCanvasResize(t *testing.T) {
	e := cvEnv(t)
	e.Run(`ctx.fillStyle = 'red'; ctx.translate(1, 1); ctx.fillRect(0, 0, 40, 30);`)
	e.Expect(`c.width = 50; c.width + ' ' + ctx.fillStyle + ' ' + ctx.getTransform().e + ' ' + ctx.getImageData(5, 5, 1, 1).data[3]`, "50 #000000 0 0")
	n := e.Doc.GetElementByID("c")
	if b := e.W.CanvasBitmap(n).Bounds(); b.Dx() != 50 || b.Dy() != 30 {
		t.Errorf("bitmap after width change: %v", b)
	}
	e.Run(`ctx.fillRect(0, 0, 50, 30); c.setAttribute('height', '20');`)
	e.Expect(`c.height + ' ' + ctx.getImageData(5, 5, 1, 1).data[3]`, "20 0")
	if b := e.W.CanvasBitmap(n).Bounds(); b.Dx() != 50 || b.Dy() != 20 {
		t.Errorf("bitmap after height attribute: %v", b)
	}
	// Setting the same width still clears.
	e.Run(`ctx.fillRect(0, 0, 50, 20); c.width = c.width;`)
	e.Expect(`ctx.getImageData(5, 5, 1, 1).data[3]`, "0")
	e.Expect(`c.width = -1; c.width`, "300")
	e.Expect(`c.setAttribute('width', 'abc'); c.width`, "300")
	e.Expect(`c.removeAttribute('height'); c.height`, "150")
	e.Expect(`c.width = 100000; ctx.getImageData(0, 0, 1, 1).data[3]`, "0")
	e.Expect(`ctx.fillRect(0, 0, 10, 10); c.toDataURL()`, "data:,")
}

func TestCanvasImageBitmap(t *testing.T) {
	e := cvEnv(t)
	e.Run(`ctx.fillStyle = '#0f0'; ctx.fillRect(0, 0, 40, 30);
		var res = [];
		createImageBitmap(c).then(b => {
			res.push(b instanceof ImageBitmap, b.width + 'x' + b.height);
			const k = document.getElementById('d').getContext('2d'); k.drawImage(b, 0, 0);
			res.push(k.getImageData(1, 1, 1, 1).data[1]);
			b.close(); res.push(b.width);
			try { k.drawImage(b, 0, 0) } catch (err) { res.push(err.name) }
		});
		const id = new ImageData(4, 2); id.data.set([255, 0, 0, 255]);
		createImageBitmap(id, 0, 0, 2, 2).then(b => res.push('id ' + b.width + 'x' + b.height));
		createImageBitmap(id, {resizeWidth: 8, imageOrientation: 'flipY'}).then(b => res.push('rs ' + b.width + 'x' + b.height));
		createImageBitmap(id, 0, 0, 0, 1).catch(err => res.push('crop ' + err.name));
		createImageBitmap({}).catch(err => res.push('obj ' + err.name));
		createImageBitmap(document.getElementById('pending')).catch(err => res.push('pending ' + err.name));
		createImageBitmap(id, {resizeWidth: 0}).catch(err => res.push('rw0 ' + err.name));
		createImageBitmap(id, 0, 0, 1).catch(err => res.push('arity ' + err.name));`)
	e.RunTasks()
	e.Expect(`res.join('|')`, "true|40x30|255|0|InvalidStateError|id 2x2|rs 8x4|crop RangeError|obj TypeError|pending InvalidStateError|rw0 InvalidStateError|arity TypeError")
	// Structured clone of an ImageBitmap.
	e.Run(`var cb; createImageBitmap(c).then(b => { const k = structuredClone(b); cb = k !== b && k.width === 40; });`)
	e.RunTasks()
	e.Expect(`cb`, "true")
	e.Expect(cvErr(`new ImageBitmap()`), "TypeError")
}

func TestCanvasOffscreen(t *testing.T) {
	e := cvEnv(t)
	e.Expect(`var oc = new OffscreenCanvas(10, 8); var o2 = oc.getContext('2d'); o2 instanceof OffscreenCanvasRenderingContext2D && o2.canvas === oc && oc.getContext('2d') === o2`, "true")
	e.Expect(`o2.fillStyle = '#f00'; o2.fillRect(0, 0, 5, 5); o2.getImageData(1, 1, 1, 1).data[0]`, "255")
	e.Expect(`ctx.drawImage(oc, 0, 0); ctx.getImageData(1, 1, 1, 1).data[0]`, "255")
	e.Expect(`const bm = oc.transferToImageBitmap(); bm.width + 'x' + bm.height + ' ' + o2.getImageData(1, 1, 1, 1).data[3]`, "10x8 0")
	e.Expect(`oc.width = 4; oc.width + ' ' + o2.getImageData(0, 0, 4, 1).width`, "4 4")
	e.Expect(cvErr(`new OffscreenCanvas(-1, 1)`), "TypeError")
	e.Expect(cvErr(`oc.getContext('bogus')`), "TypeError")
	e.Expect(`oc.getContext('webgl')`, "null")
	e.Expect(cvErr(`new OffscreenCanvas(2, 2).transferToImageBitmap()`), "InvalidStateError")
	e.Expect(`typeof oc.convertToBlob().then`, "function")
	e.Expect(`typeof oc.addEventListener`, "function")
	e.Expect(cvErr(`oc.addEventListener('x', () => {})`), "none")
}

func TestCanvasCurrentColor(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body style="color: rgb(0, 128, 0); font-size: 20px"><canvas id=c></canvas></body>`)
	e.Expect(`var ctx = document.getElementById('c').getContext('2d'); ctx.fillStyle = 'currentcolor'; ctx.fillStyle`, "#008000")
	e.Expect(`ctx.font = '2em serif'; ctx.font`, "40px serif")
}

func TestCanvasMemoryBudget(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(150 * 100)()
	e := webapitest.New(t, `<!doctype html><canvas id=a width=100 height=100></canvas><canvas id=b width=100 height=100></canvas>`)
	e.Run(`var a = document.getElementById('a'), b = document.getElementById('b');
		var actx = a.getContext('2d'), bctx = b.getContext('2d');
		actx.fillRect(0, 0, 10, 10); bctx.fillRect(0, 0, 10, 10);`)
	e.Expect(`actx.getImageData(1, 1, 1, 1).data[3] + ' ' + bctx.getImageData(1, 1, 1, 1).data[3]`, "255 0")
	e.Expect(`b.toDataURL()`, "data:,")
	if e.W.CanvasBitmap(e.Doc.GetElementByID("b")) != nil {
		t.Errorf("over-budget canvas has a bitmap")
	}
	// Freeing the first canvas' bitmap makes room for the second.
	e.Expect(`a.width = 0; b.width = 100; bctx.fillRect(0, 0, 10, 10); bctx.getImageData(1, 1, 1, 1).data[3]`, "255")
	// Over-budget createImageBitmap rejects asynchronously with InvalidStateError
	// (b is 100x100 = 10,000 px, so cloning it would exceed the 15,000 px budget).
	e.Expect(cvErr(`createImageBitmap(b)`), "none")
	e.Run(`var why; createImageBitmap(b).catch(err => why = err.name)`)
	e.RunTasks()
	e.Expect(`why`, "InvalidStateError")
}

func TestCanvasDecodeBlobImage(t *testing.T) {
	var buf bytes.Buffer
	if err := png.Encode(&buf, solidImage(3, 2, color.RGBA{255, 0, 0, 255})); err != nil {
		t.Fatal(err)
	}
	img, err := webapi.CanvasDecodeImageForTest(buf.Bytes())
	if err != nil || img.Bounds().Dx() != 3 || img.Bounds().Dy() != 2 {
		t.Fatalf("decode: %v %v", img, err)
	}
	if _, err := webapi.CanvasDecodeImageForTest([]byte("not an image")); err == nil {
		t.Errorf("garbage decoded")
	}
	// A PNG header claiming a huge size is rejected before allocation.
	huge := append([]byte(nil), buf.Bytes()...)
	huge[16], huge[17], huge[18], huge[19] = 0, 1, 0, 0 // width 65536
	huge[20], huge[21], huge[22], huge[23] = 0, 1, 0, 0
	if _, err := webapi.CanvasDecodeImageForTest(huge); err == nil {
		t.Errorf("huge image decoded")
	}

	e := cvEnv(t)
	if e.String(`typeof Blob`) != "function" {
		t.Skip("no Blob")
	}
	e.Run(`var bres = 'pending';
		fetch(c.toDataURL()).then(r => r.blob()).then(b => createImageBitmap(b)).then(bm => bres = bm.width + 'x' + bm.height, err => bres = 'err ' + err.name);
		createImageBitmap(new Blob(['junk'])).then(() => window.junk = 'ok', err => window.junk = err.name);`)
	if !e.WaitJS(5e9, `bres !== 'pending' && window.junk !== undefined`) {
		t.Skip("blob pipeline unavailable: " + e.String(`bres`))
	}
	e.Expect(`bres`, "40x30")
	e.Expect(`junk`, "InvalidStateError")
}

func TestCanvasHostileInput(t *testing.T) {
	e := cvEnv(t)
	got := e.String(`(() => {
		const bad = [];
		const vals = [undefined, null, NaN, Infinity, -Infinity, -1, 0, 1e308, -1e308, 2**31, -(2**31) - 1, '', 'x', {}, [], [1, 2],
			{x: NaN, y: Infinity}, Symbol.iterator, () => 0, new Uint8ClampedArray(4), document.body, c, new Path2D()];
		const sym = vals.indexOf(Symbol.iterator);
		const targets = [ctx, new Path2D(), new OffscreenCanvas(4, 4).getContext('2d')];
		for (const t of targets) {
			const proto = Object.getPrototypeOf(t);
			for (const name of Object.getOwnPropertyNames(proto)) {
				const d = Object.getOwnPropertyDescriptor(proto, name);
				if (name === 'constructor') continue;
				for (let i = 0; i < vals.length; i++) {
					const args = [vals[i], vals[(i + 3) % vals.length], vals[(i + 7) % vals.length], vals[(i + 1) % vals.length],
						vals[(i + 5) % vals.length], vals[(i + 2) % vals.length], vals[(i + 4) % vals.length], vals[i], vals[i], vals[i]];
					for (const n of [0, 1, 2, 3, 4, 5, 6, 7, 9]) {
						try {
							if (typeof d.value === 'function') d.value.apply(t, args.slice(0, n));
							else if (d.set && n === 1) d.set.call(t, args[0]);
						} catch (err) {
							if (String(err && err.message).includes('internal error')) bad.push(name + ': ' + err.message);
						}
					}
				}
			}
		}
		for (const v of vals) {
			for (const f of [() => new ImageData(v, v), () => new ImageData(v, 1), () => new Path2D(v), () => new OffscreenCanvas(v, v),
				() => createImageBitmap(v), () => createImageBitmap(c, v, v, v, v, v), () => c.toDataURL(v, v), () => c.getContext('2d', v),
				() => { c.width = v }, () => { c.height = v }, () => structuredClone(v)]) {
				try { f() } catch (err) { if (String(err && err.message).includes('internal error')) bad.push(String(err.message)) }
			}
		}
		return bad.slice(0, 5).join('\n');
	})()`)
	e.RunTasks()
	if got != "" {
		t.Errorf("internal errors:\n%s", got)
	}
	for _, l := range e.Errors() {
		if strings.Contains(l, "internal error") {
			t.Errorf("console: %s", l)
		}
	}
}

// hostilePNG returns a PNG header declaring a w x h image (no pixel data).
func hostilePNG(w, h uint32) []byte {
	var b bytes.Buffer
	b.Write([]byte("\x89PNG\r\n\x1a\n"))
	chunk := func(typ string, data []byte) {
		binary.Write(&b, binary.BigEndian, uint32(len(data)))
		td := append([]byte(typ), data...)
		b.Write(td)
		binary.Write(&b, binary.BigEndian, crc32.ChecksumIEEE(td))
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:], w)
	binary.BigEndian.PutUint32(ihdr[4:], h)
	ihdr[8], ihdr[9] = 8, 6 // 8-bit RGBA
	chunk("IHDR", ihdr)
	chunk("IDAT", []byte{0x78, 0x9c, 0x03, 0x00, 0x00, 0x00, 0x00, 0x01})
	chunk("IEND", nil)
	return b.Bytes()
}

// createImageBitmap(blob) decodes with the project's own decoders and
// their limits: a blob declaring huge dimensions is rejected from its
// header, quickly and without a large allocation.
func TestCreateImageBitmapHostileBlob(t *testing.T) {
	e := cvEnv(t)
	run := func(data []byte) {
		e.Run(`var res = 'pending'; createImageBitmap(new Blob([Uint8Array.from(atob('` + base64.StdEncoding.EncodeToString(data) + `'), c => c.charCodeAt(0))], {type: 'image/png'}))
			.then(b => { res = 'ok:' + b.width + 'x' + b.height }, err => { res = err.name })`)
		deadline := time.Now().Add(5 * time.Second)
		for e.String(`res`) == "pending" && time.Now().Before(deadline) {
			e.RunTasks()
			time.Sleep(5 * time.Millisecond)
		}
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	run(hostilePNG(30000, 30000)) // 900 MP, 3.6 GB of RGBA
	elapsed := time.Since(start)
	runtime.ReadMemStats(&after)
	e.Expect(`res`, "InvalidStateError")
	if elapsed > 2*time.Second {
		t.Errorf("hostile blob took %v", elapsed)
	}
	if d := after.TotalAlloc - before.TotalAlloc; d > 64<<20 {
		t.Errorf("hostile blob allocated %d MiB", d>>20)
	}
	run(hostilePNG(1, 1<<30)) // absurd height
	e.Expect(`res`, "InvalidStateError")
	// a valid image still decodes
	var buf bytes.Buffer
	png.Encode(&buf, solidImage(3, 2, color.RGBA{1, 2, 3, 255}))
	run(buf.Bytes())
	e.Expect(`res`, "ok:3x2")
}
