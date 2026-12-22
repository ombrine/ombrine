package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// BenchmarkGetImageData1000 measures getImageData on a 1000x1000 canvas
// (4 MB crossing from Go into a Uint8ClampedArray).
func BenchmarkGetImageData1000(b *testing.B) {
	e := webapitest.New(b, `<!doctype html><body><canvas id=c width=1000 height=1000></canvas></body>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d'); ctx.fillStyle = 'red'; ctx.fillRect(0, 0, 500, 500);`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`var id = ctx.getImageData(0, 0, 1000, 1000);`)
	}
	b.StopTimer()
	e.Expect(`id.data.length + ':' + id.data[0] + ':' + id.data[4*999*1000]`, "4000000:255:0")
}

// BenchmarkPutImageData1000 measures putImageData of a 1000x1000
// ImageData (4 MB crossing from a Uint8ClampedArray into Go).
func BenchmarkPutImageData1000(b *testing.B) {
	e := webapitest.New(b, `<!doctype html><body><canvas id=c width=1000 height=1000></canvas></body>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d'); var id = ctx.createImageData(1000, 1000); id.data[0] = 7; id.data[3] = 255;`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`ctx.putImageData(id, 0, 0);`)
	}
	b.StopTimer()
	e.Expect(`ctx.getImageData(0, 0, 1, 1).data.join()`, "7,0,0,255")
}

// TestImageDataRoundTrip checks the binary fast paths of ImageData.
func TestImageDataRoundTrip(t *testing.T) {
	e := webapitest.New(t, `<!doctype html><body><canvas id=c width=4 height=3></canvas></body>`)
	e.Run(`var ctx = document.getElementById('c').getContext('2d');`)
	check(t, e,
		`var d = new ImageData(new Uint8ClampedArray([1,2,3,255, 4,5,6,255]), 2); ctx.putImageData(d, 1, 1); ctx.getImageData(1, 1, 2, 1).data.join()`, "1,2,3,255,4,5,6,255",
		`d.data[0] = 300; d.data[0]`, "255",
		`var g = ctx.getImageData(0, 0, 4, 3); g.data instanceof Uint8ClampedArray && g.data.length === 48 && g.data.buffer.byteLength === 48`, "true",
		`structuredClone(g).data.length`, "48",
		`var s = new Uint8ClampedArray(16); s[0] = 9; s[3] = 255; ctx.putImageData(new ImageData(s, 2, 2), 0, 0); ctx.getImageData(0, 0, 1, 1).data.join()`, "9,0,0,255",
		`(() => { const x = ctx.createImageData(2, 2); structuredClone(x.data.buffer, {transfer: [x.data.buffer]}); try { ctx.putImageData(x, 0, 0); return 'none' } catch (e) { return e.name } })()`, "InvalidStateError",
	)
}
