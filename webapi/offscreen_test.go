package webapi_test

import (
	"image"
	"image/color"
	"testing"
	"time"

	"browser/netload"
	"browser/webapi"
	"browser/webapi/webapitest"
)

// OffscreenCanvas transfer to workers and placeholder presentation
// (offscreen_xfer.go).

const offPage = `<!doctype html><body><canvas id=c width=8 height=4></canvas><canvas id=d width=8 height=4></canvas>
<img id=xo src="http://other.invalid/x.png"></body>`

func offEnv(t *testing.T, files map[string]string) *webapitest.Env {
	t.Helper()
	s := newWorkerServer(t, files)
	e := webapitest.New(t, offPage, webapitest.Options{URL: s.URL + "/page", Loader: netload.NewLoader()})
	t.Cleanup(e.W.Close)
	e.Run(`var c = document.getElementById('c'), log = [];`)
	return e
}

// placeholderPixel waits until the placeholder's frame has pixel (x, y)
// equal to want and returns the frame.
func placeholderPixel(t *testing.T, e *webapitest.Env, id string, x, y int, want color.RGBA) *image.RGBA {
	t.Helper()
	n := e.Doc.GetElementByID(id)
	var img *image.RGBA
	ok := e.Wait(5*time.Second, func() bool {
		img = e.W.CanvasBitmap(n)
		return img != nil && image.Pt(x, y).In(img.Rect) && img.RGBAAt(x, y) == want
	})
	if !ok {
		var got any = "nil"
		if img != nil && image.Pt(x, y).In(img.Rect) {
			got = img.RGBAAt(x, y)
		}
		t.Fatalf("placeholder %s pixel (%d,%d) = %v, want %v; console: %s", id, x, y, got, want, e.ConsoleText())
	}
	return img
}

var (
	red   = color.RGBA{255, 0, 0, 255}
	green = color.RGBA{0, 255, 0, 255}
	blue  = color.RGBA{0, 0, 255, 255}
)

func TestOffscreenWorker2DPlaceholder(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data.canvas, ctx = oc.getContext('2d');
  let n = 0;
  function frame() {
    ctx.fillStyle = 'rgb(255,0,0)';
    ctx.fillRect(0, 0, oc.width, oc.height);
    if (++n < 3) requestAnimationFrame(frame);
    else postMessage(['drawn', oc instanceof OffscreenCanvas, oc.width, oc.height, n, typeof requestAnimationFrame].join(':'));
  }
  requestAnimationFrame(frame);
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => log.push(ev.data);
w.postMessage({canvas: oc}, [oc]);
log.push(oc.width + 'x' + oc.height);`)
	if got := waitLog(t, e, 2); got != "0x0,drawn:true:8:4:3:function" {
		t.Fatalf("log = %s", got)
	}
	img := placeholderPixel(t, e, "c", 7, 3, red)
	if img.Rect.Dx() != 8 || img.Rect.Dy() != 4 {
		t.Fatalf("frame size %v", img.Rect)
	}
	// the placeholder and the detached OffscreenCanvas
	e.Expect(cvErr(`c.getContext('2d')`), "InvalidStateError")
	e.Expect(cvErr(`c.width = 3`), "InvalidStateError")
	e.Expect(cvErr(`oc.getContext('2d')`), "InvalidStateError")
	e.Expect(cvErr(`oc.transferToImageBitmap()`), "InvalidStateError")
	e.Expect(cvErr(`w.postMessage(oc, [oc])`), "DataCloneError")
	e.Expect(cvErr(`w.postMessage(new OffscreenCanvas(1, 1))`), "DataCloneError") // transfer only
	e.Expect(cvErr(`var k = new OffscreenCanvas(1, 1); k.getContext('2d'); w.postMessage(k, [k])`), "InvalidStateError")
	e.Expect(`c.width + 'x' + c.height`, "8x4")
}

func TestOffscreenWorkerResizesPlaceholder(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data, ctx = oc.getContext('2d');
  oc.width = 20; oc.height = 10;
  ctx.fillStyle = 'rgb(0,0,255)';
  ctx.fillRect(0, 0, 20, 10);
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js'); w.postMessage(oc, [oc]);`)
	img := placeholderPixel(t, e, "c", 19, 9, blue)
	if img.Rect.Dx() != 20 || img.Rect.Dy() != 10 {
		t.Fatalf("frame size %v", img.Rect)
	}
	e.Expect(`c.width + 'x' + c.height`, "20x10")
	// the main thread still may not resize it
	e.Expect(cvErr(`c.height = 3`), "InvalidStateError")
	// drawImage of the placeholder reads the committed frame
	e.Expect(`var d = document.getElementById('d').getContext('2d'); d.drawImage(c, 0, 0); Array.from(d.getImageData(1, 1, 1, 1).data).join()`, "0,0,255,255")
}

func TestOffscreenWorkerRAFDrivesCommits(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data, ctx = oc.getContext('2d');
  let n = 0, t0 = 0;
  function frame(ts) {
    if (!n) t0 = ts;
    ctx.fillStyle = n % 2 ? 'rgb(0,255,0)' : 'rgb(255,0,0)';
    ctx.fillRect(0, 0, 8, 4);
    if (++n < 30) requestAnimationFrame(frame);
    else postMessage('done:' + n + ':' + (ts - t0 >= 29 * 12));
  }
  requestAnimationFrame(frame);
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => log.push(ev.data); w.postMessage(oc, [oc]);`)
	if got := waitLog(t, e, 1); got != "done:30:true" {
		t.Fatalf("log = %s", got)
	}
	n := e.Doc.GetElementByID("c")
	// one commit per worker animation frame (the frame callbacks drew)
	_, _, _, seq := webapi.OffscreenLinkStatsForTest(e.W, n)
	if seq != 30 {
		t.Fatalf("commits = %d, want 30", seq)
	}
	placeholderPixel(t, e, "c", 0, 0, green) // the last frame (n = 29)
	// an idle worker commits nothing
	time.Sleep(100 * time.Millisecond)
	e.RunTasks()
	if _, _, _, s2 := webapi.OffscreenLinkStatsForTest(e.W, n); s2 != seq {
		t.Fatalf("idle worker committed %d frames", s2-seq)
	}
	// a feed (compositor) sees the same frames
	f := e.W.PlaceholderFeed(n)
	if f == nil {
		t.Fatal("no placeholder feed")
	}
	img, fs := f.Grab()
	if img == nil || fs != seq || img.RGBAAt(0, 0) != green {
		t.Fatalf("feed grab %v seq %d", img, fs)
	}
	if e.W.PlaceholderFeed(e.Doc.GetElementByID("d")) != nil {
		t.Fatal("feed for a plain canvas")
	}
}

func TestOffscreenTaintCarriedAcross(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = async (e) => {
  const {canvas: oc, bitmap} = e.data, ctx = oc.getContext('2d');
  ctx.drawImage(bitmap, 0, 0);
  const r = [];
  try { ctx.getImageData(0, 0, 1, 1); r.push('read') } catch (err) { r.push(err.name) }
  try { await oc.convertToBlob(); r.push('blob') } catch (err) { r.push(err.name) }
  const bm = oc.transferToImageBitmap();
  ctx.drawImage(bm, 0, 0);
  postMessage(r.join(':'));
};`})
	e.Images[e.Doc.GetElementByID("xo")] = solidImage(8, 4, green)
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => log.push(ev.data);
createImageBitmap(document.getElementById('xo')).then(b => w.postMessage({canvas: oc, bitmap: b}, [oc, b]));`)
	e.RunTasks()
	if got := waitLog(t, e, 1); got != "SecurityError:SecurityError" {
		t.Fatalf("worker log = %s", got)
	}
	placeholderPixel(t, e, "c", 1, 1, green) // the pixels show
	e.Expect(cvErr(`c.toDataURL()`), "SecurityError")
	e.Expect(cvErr(`c.toBlob(() => {})`), "SecurityError")
	e.Expect(cvErr(`var d = document.getElementById('d').getContext('2d'); d.drawImage(c, 0, 0); d.getImageData(0, 0, 1, 1)`), "SecurityError")
	e.Run(`var r2; createImageBitmap(c).then(b => { const k = document.createElement('canvas').getContext('2d'); k.drawImage(b, 0, 0);
try { k.getImageData(0, 0, 1, 1); r2 = 'clean' } catch (err) { r2 = err.name } });`)
	e.RunTasks()
	e.Expect(`r2`, "SecurityError")
}

func TestOffscreenWorkerWebGL(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data, gl = oc.getContext('webgl');
  requestAnimationFrame(() => {
    gl.clearColor(0, 1, 0, 1); gl.clear(gl.COLOR_BUFFER_BIT);
    requestAnimationFrame(() => {
      // presented: without preserveDrawingBuffer the buffer starts cleared
      const px = new Uint8Array(4); gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, px);
      postMessage((gl instanceof WebGLRenderingContext) + ':' + px.join());
    });
  });
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => log.push(ev.data); w.postMessage(oc, [oc]);`)
	placeholderPixel(t, e, "c", 3, 2, green)
	if got := waitLog(t, e, 1); got != "true:0,0,0,0" {
		t.Fatalf("log = %s", got)
	}
}

func TestOffscreenWorkerBlobAndBitmap(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = async (e) => {
  const oc = e.data, ctx = oc.getContext('2d');
  ctx.fillStyle = 'rgb(255,0,0)'; ctx.fillRect(0, 0, 8, 4);
  const blob = await oc.convertToBlob();
  const bm = oc.transferToImageBitmap();
  postMessage({s: blob.type + ':' + (blob.size > 0) + ':' + bm.width + 'x' + bm.height, bm}, [bm]);
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => { const k = document.getElementById('d').getContext('2d'); k.drawImage(ev.data.bm, 0, 0);
  log.push(ev.data.s + ':' + Array.from(k.getImageData(1, 1, 1, 1).data).join()); };
w.postMessage(oc, [oc]);`)
	if got := waitLog(t, e, 1); got != "image/png:true:8x4:255,0,0,255" {
		t.Fatalf("log = %s", got)
	}
}

func TestOffscreenWorkerToWorker(t *testing.T) {
	e := offEnv(t, map[string]string{
		"/a.js": js + "\n" + `
onmessage = (e) => {
  const b = new Worker('/b.js');
  b.onmessage = (m) => postMessage('a:' + m.data);
  b.postMessage(e.data, [e.data]);
  postMessage('a:' + e.data.width);
};`,
		"/b.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data, ctx = oc.getContext('2d');
  ctx.fillStyle = 'rgb(0,0,255)'; ctx.fillRect(0, 0, 8, 4);
  postMessage('b:' + oc.width + 'x' + oc.height);
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/a.js');
w.onmessage = (ev) => log.push(ev.data); w.postMessage(oc, [oc]);`)
	if got := waitLog(t, e, 2); got != "a:0,a:b:8x4" {
		t.Fatalf("log = %s", got)
	}
	placeholderPixel(t, e, "c", 7, 3, blue)
}

func TestOffscreenCleanup(t *testing.T) {
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
onmessage = (e) => {
  const oc = e.data, ctx = oc.getContext('2d');
  oc.width = 64; oc.height = 64;
  let n = 0;
  (function frame() {
    ctx.fillStyle = 'rgb(255,0,0)'; ctx.fillRect(0, 0, 64, 64);
    if (++n === 5) postMessage('drawn');
    requestAnimationFrame(frame);
  })();
};`})
	e.Run(`var oc = c.transferControlToOffscreen(), w = new Worker('/w.js');
w.onmessage = (ev) => log.push(ev.data); w.postMessage(oc, [oc]);`)
	waitLog(t, e, 1)
	n := e.Doc.GetElementByID("c")
	placeholderPixel(t, e, "c", 63, 63, red)
	nbuf, px, _, _ := webapi.OffscreenLinkStatsForTest(e.W, n)
	if nbuf < 1 || nbuf > 4 || px != int64(nbuf)*64*64 {
		t.Fatalf("link buffers %d (%d px)", nbuf, px)
	}
	if sh := webapi.CanvasSharedPixelsForTest(e.W); sh < px {
		t.Fatalf("page budget %d px < link %d px", sh, px)
	}
	// terminating the worker frees the spare buffers; the last frame stays
	e.Run(`w.terminate()`)
	if !e.Wait(5*time.Second, func() bool { return e.W.LiveWorkers() == 0 }) {
		t.Fatal("worker did not exit")
	}
	nbuf2, _, _, seq := webapi.OffscreenLinkStatsForTest(e.W, n)
	if nbuf2 > 2 {
		t.Fatalf("buffers after terminate: %d", nbuf2)
	}
	placeholderPixel(t, e, "c", 0, 0, red)
	time.Sleep(50 * time.Millisecond)
	if _, _, _, s2 := webapi.OffscreenLinkStatsForTest(e.W, n); s2 != seq {
		t.Fatalf("commits after terminate: %d", s2-seq)
	}
	// closing the page (navigation) frees everything
	e.W.Close()
	nbuf3, px3, dead, _ := webapi.OffscreenLinkStatsForTest(e.W, n)
	if nbuf3 != 0 || px3 != 0 || !dead {
		t.Fatalf("after close: %d buffers, %d px, dead %v", nbuf3, px3, dead)
	}
	if sh := webapi.CanvasSharedPixelsForTest(e.W); sh != 0 {
		t.Fatalf("page budget after close: %d px", sh)
	}
}

func TestOffscreenPageBudget(t *testing.T) {
	// a worker's canvases count against the page budget: the page's own
	// 64x64 bitmap leaves no room for a worker's 64x64 one
	defer webapi.SetCanvasBudgetForTest(64*64 + 100)()
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
function probe(n) {
  const k = new OffscreenCanvas(n, n).getContext('2d');
  k.fillStyle = 'rgb(255,0,0)'; k.fillRect(0, 0, n, n);
  return k.getImageData(0, 0, 1, 1).data[0];
}
postMessage('big:' + probe(64));
postMessage('small:' + probe(8));`})
	e.Run(`var big = document.createElement('canvas'); big.width = 64; big.height = 64; var bctx = big.getContext('2d'); bctx.fillRect(0, 0, 1, 1);
var w = new Worker('/w.js'); w.onmessage = (ev) => log.push(ev.data);`)
	// over budget, the worker's big canvas gets an empty bitmap (nothing
	// is drawn); the small one fits
	if got := waitLog(t, e, 2); got != "big:0,small:255" {
		t.Fatalf("log = %s", got)
	}
	if sh := webapi.CanvasSharedPixelsForTest(e.W); sh < 64*64 {
		t.Fatalf("page budget %d px, want at least the page's bitmap", sh)
	}
}

func TestOffscreenStructuredCloneKeepsPlaceholder(t *testing.T) {
	e := offEnv(t, nil)
	e.Expect(`var oc = c.transferControlToOffscreen(); var t2 = structuredClone(oc, {transfer: [oc]});
[oc.width, t2.width, t2.height, t2 instanceof OffscreenCanvas].join()`, "0,8,4,true")
	e.Run(`var x = t2.getContext('2d'); x.fillStyle = 'rgb(0,255,0)'; x.fillRect(0, 0, 8, 4);`)
	placeholderPixel(t, e, "c", 2, 2, green)
	// the same-window case commits asynchronously too
	e.Run(`t2.width = 16;`)
	e.Expect(`c.width`, "8")
	e.RunTasks()
	e.Expect(`c.width`, "16")
}

func TestImageBitmapRenderingContext(t *testing.T) {
	e := offEnv(t, nil)
	e.Run(`var d = document.getElementById('d'), r = d.getContext('bitmaprenderer'), out = [];
out.push(r instanceof ImageBitmapRenderingContext, r.canvas === d, d.getContext('bitmaprenderer') === r, d.getContext('2d'), d.getContext('webgl'));
var id = new ImageData(new Uint8ClampedArray([0, 0, 255, 255, 0, 0, 255, 255]), 2, 1);
createImageBitmap(id).then(b => { r.transferFromImageBitmap(b); out.push(b.width);
  try { r.transferFromImageBitmap(b) } catch (e) { out.push(e.name) } });`)
	e.RunTasks()
	e.Expect(`out.join()`, "true,true,true,,,0,InvalidStateError")
	img := e.W.CanvasBitmap(e.Doc.GetElementByID("d"))
	if img == nil || img.Rect.Dx() != 2 || img.RGBAAt(1, 0) != blue {
		t.Fatalf("bitmaprenderer bitmap %v", img)
	}
	e.Expect(`d.toDataURL().length > 30`, "true")
	e.Run(`r.transferFromImageBitmap(null)`)
	if img := e.W.CanvasBitmap(e.Doc.GetElementByID("d")); img != nil {
		t.Fatalf("after null: %v", img.Rect)
	}
	e.Expect(cvErr(`r.transferFromImageBitmap({})`), "TypeError")
	// OffscreenCanvas: transferToImageBitmap hands the bitmap back; a
	// tainted bitmap taints the canvas
	e.Images[e.Doc.GetElementByID("xo")] = solidImage(4, 4, green)
	e.Run(`var o = new OffscreenCanvas(4, 4), or = o.getContext('bitmaprenderer'), res = [];
createImageBitmap(id).then(b => { or.transferFromImageBitmap(b); const t = o.transferToImageBitmap(); res.push(t.width + 'x' + t.height);
  return createImageBitmap(document.getElementById('xo')) }).then(x => { or.transferFromImageBitmap(x); return o.convertToBlob() })
  .then(() => res.push('blob'), (e) => res.push(e.name));`)
	e.RunTasks()
	e.Expect(`res.join()`, "2x1,SecurityError")
	e.Expect(`[o.getContext('2d'), o.getContext('bitmaprenderer') === or].join()`, ",true")
}
