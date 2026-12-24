package webapi_test

import "testing"

// TestWebGLUnpackColorSpace: DOM sources are converted to the context's
// unpackColorSpace (sRGB green and red in Display P3 are 117,251,76 and
// 234,51,35, the WebGL CTS values); an ImageData in display-p3 is
// converted back to sRGB; ArrayBufferView uploads are never converted.
func TestWebGLUnpackColorSpace(t *testing.T) {
	e := glEnv(t)
	e.Run(`var gl = c.getContext('webgl2');
	var tex = gl.createTexture(); gl.bindTexture(gl.TEXTURE_2D, tex);
	var fb = gl.createFramebuffer(); gl.bindFramebuffer(gl.FRAMEBUFFER, fb);
	function up(src) {
		gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, src);
		gl.framebufferTexture2D(gl.FRAMEBUFFER, gl.COLOR_ATTACHMENT0, gl.TEXTURE_2D, tex, 0);
		var p = new Uint8Array(4); gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, p); return Array.from(p).join();
	}
	function px(r, g, b, cs) { var d = new ImageData(1, 1, cs ? {colorSpace: cs} : undefined); d.data.set([r, g, b, 255]); return d; }`)
	e.Expect(`gl.unpackColorSpace`, "srgb")
	e.Expect(`up(px(0, 255, 0))`, "0,255,0,255")
	e.Expect(`gl.unpackColorSpace = 'display-p3'; up(px(0, 255, 0))`, "117,251,76,255")
	e.Expect(`up(px(255, 0, 0))`, "234,51,35,255")
	e.Expect(`up(px(117, 251, 76, 'display-p3'))`, "117,251,76,255")
	e.Expect(`gl.unpackColorSpace = 'srgb'; var g = up(px(117, 251, 76, 'display-p3')).split(',').map(Number); g[0] < 4 && g[1] > 251 && g[2] < 4`, "true")
	e.Expect(`gl.unpackColorSpace = 'display-p3'; gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, 1, 1, 0, gl.RGBA, gl.UNSIGNED_BYTE, new Uint8Array([0, 255, 0, 255]));
		var p = new Uint8Array(4); gl.readPixels(0, 0, 1, 1, gl.RGBA, gl.UNSIGNED_BYTE, p); Array.from(p).join()`, "0,255,0,255")
	e.Expect(`gl.getError()`, "0")
}
