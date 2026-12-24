package webapi_test

import (
	"runtime"
	"testing"
	"time"

	"browser/internal/gctune"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func TestImageDataMemoryBudget(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(150 * 100)()
	e := webapitest.New(t, `<!doctype html><canvas id=c width=100 height=100></canvas>`)
	e.Run(`var c = document.getElementById('c'), ctx = c.getContext('2d');
		ctx.fillStyle = '#0f0'; ctx.fillRect(0, 0, 100, 100);`)

	// Canvas holds 10,000 px of the 15,000 px budget; 5,000 px remain.
	// Exceeding the budget fails with RangeError across all allocating forms.
	e.Expect(cvErr(`new ImageData(200, 100)`), "RangeError")
	e.Expect(cvErr(`new ImageData(100, 100)`), "RangeError")
	e.Expect(cvErr(`ctx.createImageData(100, 100)`), "RangeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 100, 100)`), "RangeError")

	// Small ImageData within remaining budget succeeds and charges the budget.
	e.Run(`var small = new ImageData(50, 100);`) // 5,000 px -> budget now full (15,000 / 15,000)
	e.Expect(`small.width + 'x' + small.height + ':' + small.data.length`, "50x100:20000")
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != 15000 {
		t.Errorf("charged pixels = %d, want 15000", got)
	}

	// Now 0 px remain: createImageData(imagedata), getImageData, new ImageData and structuredClone fail.
	e.Expect(cvErr(`ctx.createImageData(small)`), "RangeError")
	e.Expect(cvErr(`ctx.createImageData(1, 1)`), "RangeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 1, 1)`), "RangeError")
	e.Expect(cvErr(`new ImageData(1, 1)`), "RangeError")
	e.Expect(cvErr(`structuredClone(small)`), "DataCloneError")

	// Wrapping an existing Uint8ClampedArray allocates no pixel buffer and succeeds.
	e.Expect(`new ImageData(small.data, 50, 100).data === small.data`, "true")

	// Freeing the canvas makes room for createImageData and getImageData.
	e.Run(`c.width = 0;`)
	e.Run(`var created = ctx.createImageData(small);`) // 5,000 px -> 10,000 / 15,000
	e.Expect(`created.width + 'x' + created.height`, "50x100")
	e.Run(`var got = ctx.getImageData(0, 0, 50, 100);`) // 5,000 px -> 15,000 / 15,000
	e.Expect(`got.width + 'x' + got.height`, "50x100")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 1, 1)`), "RangeError")
}

// noForceGCLimit lifts the process-wide limit on forced collections
// for a test that needs several in a row (internal/gctune).
func noForceGCLimit(t *testing.T) {
	old := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(0)
	t.Cleanup(func() {
		gctune.SetForceGCInterval(old)
		gctune.ResetForceGC()
	})
}

func TestImageDataBudgetGCRelease(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(100 * 100)()
	noForceGCLimit(t)
	e := webapitest.New(t, `<!doctype html><canvas id=c width=10 height=10></canvas>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');`) // 100 px

	// Hold an 8,000 px ImageData; a second 8,000 px allocation must fail.
	e.Run(`var id = new ImageData(80, 100);`)
	e.Expect(cvErr(`new ImageData(80, 100)`), "RangeError")

	// Dropping the ImageData wrapper while still holding id.data keeps the charge alive.
	e.Run(`var buf = id.data; id = null;`)
	e.Expect(cvErr(`new ImageData(80, 100)`), "RangeError")

	// Dropping id.data too lets GC release the charge; the next allocation succeeds.
	e.Run(`buf = null;`)
	e.Expect(cvErr(`window.id2 = ctx.createImageData(80, 100)`), "none")
	e.Expect(`id2.width + 'x' + id2.height`, "80x100")

	// Same for getImageData.
	e.Run(`id2 = null;`)
	e.Expect(cvErr(`window.id3 = ctx.getImageData(0, 0, 80, 100)`), "none")
	e.Expect(`id3.width + 'x' + id3.height`, "80x100")

	// Dropping id3 releases its charge back down to just the 10x10 canvas (100 px).
	e.Run(`id3 = null;`)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if webapi.CanvasSharedPixelsForTest(e.W) <= 100 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != 100 {
		t.Errorf("charged pixels after GC = %d, want 100", got)
	}

	// Dropping an ImageData also frees budget for a new canvas backing store.
	e.Run(`var hold = new ImageData(90, 100); hold = null;
		var big = document.createElement('canvas'); big.width = 90; big.height = 100;
		var bctx = big.getContext('2d'); bctx.fillStyle = '#0f0'; bctx.fillRect(0, 0, 10, 10);`)
	e.Expect(`bctx.getImageData(5, 5, 1, 1).data[1]`, "255")
}

func TestImageDataOverBudgetNoAllocation(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(1000)()
	e := webapitest.New(t, `<!doctype html><canvas id=c width=10 height=10></canvas>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');`)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	// Each of these would allocate 64 MiB (4000*4000*4) if not rejected up front.
	e.Expect(cvErr(`new ImageData(4000, 4000)`), "RangeError")
	e.Expect(cvErr(`ctx.createImageData(4000, 4000)`), "RangeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 4000, 4000)`), "RangeError")

	runtime.ReadMemStats(&after)
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 8<<20 {
		t.Errorf("rejected ImageData calls allocated %d MiB, want < 8 MiB", delta>>20)
	}
}

func TestCanvasFilterAndShadowMemoryBudget(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(150 * 100)()
	e := webapitest.New(t, `<!doctype html><canvas id=c width=100 height=100></canvas>`)
	e.Run(`var c = document.getElementById('c'), ctx = c.getContext('2d');`) // 10,000 px used, 5,000 px free

	// Full-canvas filtered draw needs > 5,000 px temporary layers -> blank result, no exception.
	beforePx := webapi.CanvasSharedPixelsForTest(e.W)
	e.Expect(cvErr(`ctx.filter = 'grayscale(100%)'; ctx.fillStyle = '#0f0'; ctx.fillRect(0, 0, 100, 100)`), "none")
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != beforePx {
		t.Errorf("temp filter charge leaked: got %d px, want %d", got, beforePx)
	}
	e.Expect(`ctx.getImageData(50, 50, 1, 1).data[3]`, "0")

	// Small filtered draw fits within the remaining 5,000 px budget and paints normally.
	beforePx = webapi.CanvasSharedPixelsForTest(e.W)
	e.Run(`ctx.fillStyle = '#0f0'; ctx.fillRect(2, 2, 10, 10);`)
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != beforePx {
		t.Errorf("in-budget filter charge leaked: got %d px, want %d", got, beforePx)
	}
	e.Expect(`const p = ctx.getImageData(6, 6, 1, 1).data; p[3] === 255 && p[0] === p[1] && p[1] === p[2]`, "true")

	// Full-canvas shadow draw needs > 5,000 px temporary layers -> blank result, no exception.
	e.Run(`ctx.clearRect(0, 0, 100, 100); ctx.filter = 'none';
		ctx.shadowColor = '#f00'; ctx.shadowOffsetX = 10; ctx.shadowBlur = 4;`)
	beforePx = webapi.CanvasSharedPixelsForTest(e.W)
	e.Expect(cvErr(`ctx.fillStyle = '#00f'; ctx.fillRect(0, 0, 100, 100)`), "none")
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != beforePx {
		t.Errorf("temp shadow charge leaked: got %d px, want %d", got, beforePx)
	}
	e.Expect(`ctx.getImageData(50, 50, 1, 1).data[3]`, "0")

	// Small shadow draw fits within the remaining 5,000 px budget and paints shape + shadow.
	beforePx = webapi.CanvasSharedPixelsForTest(e.W)
	e.Run(`ctx.shadowBlur = 2; ctx.fillStyle = '#00f'; ctx.fillRect(10, 10, 10, 10);`)
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != beforePx {
		t.Errorf("in-budget shadow charge leaked: got %d px, want %d", got, beforePx)
	}
	e.Expect(`ctx.getImageData(15, 15, 1, 1).data[2]`, "255")
	e.Expect(`ctx.getImageData(25, 15, 1, 1).data[0] > 0`, "true")

	// Combined filter + shadow: budget admits filter alone but rejects a
	// combined rect whose filter + shadow temp layers exceed 5,000 px.
	e.Run(`ctx.clearRect(0, 0, 100, 100);
		ctx.filter = 'grayscale(100%)';
		ctx.shadowColor = '#f00'; ctx.shadowOffsetX = 5; ctx.shadowBlur = 2;`)
	beforePx = webapi.CanvasSharedPixelsForTest(e.W)
	e.Run(`ctx.fillStyle = '#0f0'; ctx.fillRect(0, 0, 60, 60);`)
	if got := webapi.CanvasSharedPixelsForTest(e.W); got != beforePx {
		t.Errorf("temp filter+shadow charge leaked: got %d px, want %d", got, beforePx)
	}
	e.Expect(`ctx.getImageData(30, 30, 1, 1).data[3]`, "0")
}

func TestCanvasNormalBudgetUnaffected(t *testing.T) {
	// Under the default 1 GiB budget, normal ImageData, filters and shadows work.
	e := webapitest.New(t, `<!doctype html><canvas id=c width=200 height=100></canvas>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');
		ctx.filter = 'blur(3px)';
		ctx.fillStyle = '#0f0'; ctx.fillRect(20, 20, 40, 40);
		ctx.filter = 'drop-shadow(30px 0px 0px #00f)';
		ctx.fillStyle = '#f00'; ctx.fillRect(80, 20, 20, 20);
		ctx.filter = 'none';
		ctx.shadowColor = '#ff0'; ctx.shadowOffsetX = 10; ctx.shadowBlur = 4;
		ctx.fillStyle = '#0ff'; ctx.fillRect(140, 20, 20, 20);
		var a = new ImageData(200, 100);
		var b = ctx.createImageData(200, 100);
		var g = ctx.getImageData(0, 0, 200, 100);`)
	e.Expect(`a.width + ',' + b.width + ',' + g.width`, "200,200,200")
	e.Expect(`ctx.getImageData(40, 40, 1, 1).data[1] > 200`, "true")
	e.Expect(`ctx.getImageData(120, 30, 1, 1).data[2]`, "255")
	e.Expect(`ctx.getImageData(150, 30, 1, 1).data[1]`, "255")
}

func TestCanvasFilterAndShadowOverBudgetNoAllocation(t *testing.T) {
	// 1000x1000 canvas (1M px) leaves only 1,000 px free: full-canvas filter
	// and shadow draws must fail cleanly without allocating megabytes.
	defer webapi.SetCanvasBudgetForTest(1000*1000 + 1000)()
	e := webapitest.New(t, `<!doctype html><canvas id=c width=1000 height=1000></canvas>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');`)

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)

	e.Run(`ctx.fillStyle = '#0f0';
		ctx.filter = 'blur(8px)';
		for (let i = 0; i < 10; i++) ctx.fillRect(0, 0, 1000, 1000);
		ctx.filter = 'none';
		ctx.shadowColor = '#f00'; ctx.shadowBlur = 8; ctx.shadowOffsetX = 10;
		for (let i = 0; i < 10; i++) ctx.fillRect(0, 0, 1000, 1000);`)

	runtime.ReadMemStats(&after)
	if delta := after.TotalAlloc - before.TotalAlloc; delta > 8<<20 {
		t.Errorf("rejected filter/shadow draws allocated %d MiB, want < 8 MiB", delta>>20)
	}
	e.Expect(`ctx.getImageData(500, 500, 1, 1).data[3]`, "0")
}

func TestImageDataWorkerSharedBudget(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(64*64 + 100)()
	e := offEnv(t, map[string]string{"/w.js": js + "\n" + `
try {
  new ImageData(64, 64);
  postMessage('big:ok');
} catch (err) {
  postMessage('big:' + err.name);
}
try {
  const s = new ImageData(8, 8);
  postMessage('small:' + s.width + 'x' + s.height);
} catch (err) {
  postMessage('small:' + err.name);
}`})
	e.Run(`var held = new ImageData(64, 64);
		var w = new Worker('/w.js'); w.onmessage = (ev) => log.push(ev.data);`)
	if got := waitLog(t, e, 2); got != "big:RangeError,small:8x8" {
		t.Fatalf("log = %s", got)
	}
}

// TestImageDataBudgetFailsClosedUnderGCLimit: when the process-wide
// limit on forced collections denies a collection, an over-budget
// ImageData is refused at once (RangeError, no wait, no collection).
func TestImageDataBudgetFailsClosedUnderGCLimit(t *testing.T) {
	defer webapi.SetCanvasBudgetForTest(100 * 100)()
	old := gctune.ForceGCInterval()
	gctune.SetForceGCInterval(time.Hour)
	gctune.ResetForceGC()
	t.Cleanup(func() {
		gctune.SetForceGCInterval(old)
		gctune.ResetForceGC()
	})
	e := webapitest.New(t, `<!doctype html><canvas id=c width=10 height=10></canvas>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');`)
	gctune.ForceGC() // takes the only slot of the hour
	ran0, skipped0 := gctune.ForceGCStats()
	e.Run(`var id = new ImageData(80, 100);`)
	e.Expect(cvErr(`new ImageData(80, 100)`), "RangeError")
	e.Expect(cvErr(`ctx.getImageData(0, 0, 80, 100)`), "RangeError")
	ran1, skipped1 := gctune.ForceGCStats()
	if ran1 != ran0 || skipped1 < skipped0+2 {
		t.Errorf("forced collections ran %d, skipped %d; want 0 run, 2 skipped", ran1-ran0, skipped1-skipped0)
	}
	if got := webapi.CanvasSharedPixelsForTest(e.W); got > 100*100 {
		t.Errorf("charged pixels = %d, over the budget", got)
	}
}
