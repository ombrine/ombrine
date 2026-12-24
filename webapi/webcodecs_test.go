package webapi_test

import (
	"strings"
	"testing"

	"browser/webapi/webapitest"
)

func newCodecEnv(t *testing.T) *webapitest.Env {
	return webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://example.test/"})
}

// wcCatch returns "name: message" of what f throws ("ok" or its value).
const wcCatch = `(function(f){try{var v=f();return v===undefined?'ok':String(v)}catch(e){return e.name + ': ' + e.message}})`

func TestWebCodecsExposure(t *testing.T) {
	e := newCodecEnv(t)
	check(t, e,
		`['VideoDecoder','VideoEncoder','AudioDecoder','AudioEncoder','VideoFrame','AudioData','EncodedVideoChunk','EncodedAudioChunk','VideoColorSpace'].map(n => typeof self[n]).join()`,
		"function,function,function,function,function,function,function,function,function",
		`Object.getPrototypeOf(VideoDecoder.prototype) === EventTarget.prototype && 'ondequeue' in VideoDecoder.prototype`, "true",
		`Object.getOwnPropertyNames(VideoDecoder.prototype).sort().join()`,
		"close,configure,constructor,decode,decodeQueueSize,flush,ondequeue,reset,state",
	)
	noErrors(t, e)
	// [SecureContext] codecs are absent from insecure documents; the data
	// types stay.
	ins := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "http://example.test/"})
	check(t, ins,
		`[typeof VideoDecoder, typeof AudioEncoder, typeof VideoFrame, typeof EncodedVideoChunk, typeof AudioData].join()`,
		"undefined,undefined,function,function,function",
	)
}

func TestWebCodecsVideoFrameBuffer(t *testing.T) {
	e := newCodecEnv(t)
	// a 4x2 I420 frame: Y 0..7, U 100,101, V 200,201
	e.Run(`window.yuv = new Uint8Array([0,1,2,3,4,5,6,7, 100,101, 200,201]);
		window.f = new VideoFrame(yuv, {format: 'I420', codedWidth: 4, codedHeight: 2, timestamp: 42, duration: 7});`)
	check(t, e,
		`[f.format, f.codedWidth, f.codedHeight, f.displayWidth, f.displayHeight, f.timestamp, f.duration, f.visibleRect.width, f.colorSpace.matrix, f.colorSpace.fullRange].join()`,
		"I420,4,2,4,2,42,7,4,bt709,false",
		`f.allocationSize()`, "12",
		`f.allocationSize({format: 'RGBA'})`, "32",
		wcCatch+`(() => new VideoFrame(yuv, {format: 'I420', codedWidth: 4, codedHeight: 4, timestamp: 0}))`,
		"TypeError: Failed to construct 'VideoFrame': data is not large enough: 12 bytes, 24 needed.",
		wcCatch+`(() => new VideoFrame(yuv, {format: 'I420', codedWidth: 4, codedHeight: 2}))`,
		"TypeError: Failed to construct 'VideoFrame': Failed to read the 'timestamp' property from 'VideoFrameBufferInit': Required member is undefined.",
	)
	if got := await(t, e, `(async () => { const d = new Uint8Array(12); const l = await f.copyTo(d); return d.join(' ') + '|' + l.map(p => p.offset + '/' + p.stride).join(' '); })()`); got != "0 1 2 3 4 5 6 7 100 101 200 201|0/4 8/2 10/2" {
		t.Errorf("copyTo: %s", got)
	}
	if got := await(t, e, `(async () => { const d = new Uint8Array(20); const l = await f.copyTo(d, {rect: {x: 2, y: 0, width: 2, height: 2}, layout: [{offset: 0, stride: 3}, {offset: 10, stride: 1}, {offset: 15, stride: 1}]}); return d.join(' '); })()`); got != "2 3 0 6 7 0 0 0 0 0 101 0 0 0 0 201 0 0 0 0" {
		t.Errorf("copyTo rect/layout: %s", got)
	}
	check(t, e,
		`var g = f.clone(); f.close(); [f.format, f.codedWidth, g.format, g.timestamp].join()`, ",0,I420,42",
		wcCatch+`(() => f.clone())`, "InvalidStateError: Failed to execute 'clone' on 'VideoFrame': Cannot clone closed VideoFrame.",
		`g.close(); 'ok'`, "ok",
	)
	noErrors(t, e)
}

func TestWebCodecsVideoFrameCanvas(t *testing.T) {
	e := newCodecEnv(t)
	e.Run(`window.cv = document.createElement('canvas'); cv.width = 4; cv.height = 4;
		var ctx = cv.getContext('2d'); ctx.fillStyle = 'rgb(255,0,0)'; ctx.fillRect(0, 0, 4, 4);
		window.vf = new VideoFrame(cv, {timestamp: 5});
		var out = document.createElement('canvas'); out.width = 4; out.height = 4;
		window.octx = out.getContext('2d'); octx.drawImage(vf, 0, 0);`)
	check(t, e,
		`[vf.format, vf.codedWidth, vf.timestamp].join()`, "RGBA,4,5",
		`Array.from(octx.getImageData(1, 1, 1, 1).data).join()`, "255,0,0,255",
		wcCatch+`(() => new VideoFrame(cv))`, "TypeError: Failed to construct 'VideoFrame': timestamp required to construct VideoFrame from this source.",
		`vf.close(); `+wcCatch+`(() => octx.drawImage(vf, 0, 0))`, "InvalidStateError: Failed to execute 'drawImage' on 'CanvasRenderingContext2D': The VideoFrame has been closed.",
	)
	if got := await(t, e, `(async () => { const f = new VideoFrame(cv, {timestamp: 1}); const b = await createImageBitmap(f); f.close(); return b.width + 'x' + b.height; })()`); got != "4x4" {
		t.Errorf("createImageBitmap: %s", got)
	}
	noErrors(t, e)
}

func TestWebCodecsChunksAndAudioData(t *testing.T) {
	e := newCodecEnv(t)
	check(t, e,
		`var c = new EncodedVideoChunk({type: 'key', timestamp: 10, duration: 300, data: new Uint8Array([10, 11, 12])}); var d = new Uint8Array(3); c.copyTo(d); [c.type, c.timestamp, c.duration, c.byteLength, d.join(' ')].join()`,
		"key,10,300,3,10 11 12",
		wcCatch+`(() => c.copyTo(new Uint8Array(2)))`, "TypeError: Failed to execute 'copyTo' on 'EncodedVideoChunk': The destination buffer is not large enough.",
		`var buf = new ArrayBuffer(4); var c2 = new EncodedAudioChunk({type: 'delta', timestamp: -5, data: buf, transfer: [buf]}); [c2.type, c2.timestamp, c2.duration, c2.byteLength, buf.byteLength].join()`,
		"delta,-5,,4,0",
		`var a = new AudioData({format: 's16', sampleRate: 8000, numberOfFrames: 2, numberOfChannels: 2, timestamp: 1, data: new Int16Array([1, -1, 32767, -32768])});
		 var p = new Float32Array(2); a.copyTo(p, {planeIndex: 1, format: 'f32-planar'}); [a.format, a.sampleRate, a.numberOfFrames, a.duration, a.allocationSize({planeIndex: 0}), Array.from(p).map(x => x.toFixed(4)).join(' ')].join()`,
		"s16,8000,2,250,8,-0.0000 -1.0000",
		wcCatch+`(() => a.copyTo(new Int16Array(4), {planeIndex: 1}))`, "RangeError: Failed to execute 'copyTo' on 'AudioData': plane index 1 is out of range for an interleaved format.",
	)
	noErrors(t, e)
}

func TestWebCodecsConfigSupport(t *testing.T) {
	e := newCodecEnv(t)
	cases := []struct{ expr, want string }{
		{`VideoDecoder.isConfigSupported({codec: 'vp8'}).then(s => s.supported + ',' + s.config.codec)`, "true,vp8"},
		{`VideoDecoder.isConfigSupported({codec: 'vp09.00.10.08', codedWidth: 640, codedHeight: 480}).then(s => s.supported)`, "true"},
		{`VideoDecoder.isConfigSupported({codec: 'av01.0.04M.08'}).then(s => s.supported)`, "true"},
		{`VideoDecoder.isConfigSupported({codec: 'vp9'}).then(s => s.supported)`, "false"},
		{`VideoDecoder.isConfigSupported({codec: 'Vp09.00.10.08'}).then(s => s.supported)`, "false"},
		{`VideoDecoder.isConfigSupported({codec: ''})`, "throw TypeError: Failed to execute 'isConfigSupported' on 'VideoDecoder': Invalid codec; codec is required."},
		{`VideoEncoder.isConfigSupported({codec: 'vp8', width: 640, height: 480, scalabilityMode: 'L1T2', futureConfigFeature: 1}).then(s => [s.supported, s.config.scalabilityMode, 'futureConfigFeature' in s.config].join())`, "true,L1T2,false"},
		{`VideoEncoder.isConfigSupported({codec: 'vp8', width: 640, height: 480, scalabilityMode: 'ABC'}).then(s => s.supported)`, "false"},
		{`VideoEncoder.isConfigSupported({codec: 'vp8', width: 0, height: 480})`, "throw TypeError: Failed to execute 'isConfigSupported' on 'VideoEncoder': Invalid width or height; they must be non-zero."},
		{`AudioDecoder.isConfigSupported({codec: 'opus', sampleRate: 48000, numberOfChannels: 2}).then(s => s.supported)`, "true"},
		{`AudioDecoder.isConfigSupported({codec: 'vorbis', sampleRate: 48000, numberOfChannels: 2}).then(s => s.supported)`, "true"},
		// supported, but configure() without a description fails
		{`(async () => { let err = ''; const d = new AudioDecoder({output: () => {}, error: e => err = e.name}); d.configure({codec: 'vorbis', sampleRate: 48000, numberOfChannels: 2}); try { await d.flush(); } catch (e) { return err + ',' + e.name; } })()`, "NotSupportedError,NotSupportedError"},
		// a visibleRect crops buffer frames (Chromium)
		{`(async () => { const f = new VideoFrame(new Uint8Array(12), {format: 'I420', codedWidth: 4, codedHeight: 2, timestamp: 0, visibleRect: {x: 2, y: 0, width: 2, height: 2}}); return [f.codedWidth, f.visibleRect.x, f.visibleRect.width, f.allocationSize()].join(); })()`, "2,0,2,6"},
		{`AudioEncoder.isConfigSupported({codec: 'opus', sampleRate: 48000, numberOfChannels: 2, opus: {}}).then(s => [s.supported, s.config.opus.frameDuration, s.config.opus.complexity, s.config.opus.format].join())`, "true,20000,9,opus"},
		{`AudioEncoder.isConfigSupported({codec: 'opus', sampleRate: 48000, numberOfChannels: 2, opus: {frameDuration: 2501}})`, "throw TypeError: Failed to execute 'isConfigSupported' on 'AudioEncoder': Opus frameDuration must be a multiple of 2500 between 2500 and 120000."},
		{`AudioEncoder.isConfigSupported({codec: 'mp4a.40.2', sampleRate: 48000, numberOfChannels: 2}).then(s => s.supported)`, "false"},
	}
	for _, c := range cases {
		if got := await(t, e, c.expr); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
}

// TestWebCodecsVP8RoundTrip encodes canvas frames with VP8, decodes the
// chunks and checks frame count, sizes, timestamps and the colour.
func TestWebCodecsVP8RoundTrip(t *testing.T) {
	e := newCodecEnv(t)
	e.Run(`window.rt = (async () => {
		const chunks = []; let cfg = null; const log = [];
		const enc = new VideoEncoder({output: (c, m) => { chunks.push(c); if (m && m.decoderConfig) cfg = m.decoderConfig; }, error: e => log.push('encerr ' + e.message)});
		enc.configure({codec: 'vp8', width: 64, height: 48, bitrate: 500000, framerate: 30});
		const cv = new OffscreenCanvas(64, 48); const ctx = cv.getContext('2d');
		for (let i = 0; i < 5; i++) {
			ctx.fillStyle = 'rgb(0,0,255)'; ctx.fillRect(0, 0, 64, 48);
			const f = new VideoFrame(cv, {timestamp: i * 33333, duration: 33333});
			enc.encode(f, {keyFrame: i == 0}); f.close();
		}
		await enc.flush(); enc.close();
		const frames = [];
		const dec = new VideoDecoder({output: f => { frames.push(f); }, error: e => log.push('decerr ' + e.message)});
		dec.configure(cfg);
		for (const c of chunks) dec.decode(c);
		await dec.flush();
		const px = new Uint8Array(frames[0].allocationSize({format: 'RGBA'}));
		await frames[0].copyTo(px, {format: 'RGBA'});
		const res = [chunks.length, chunks[0].type, chunks[1].type, cfg.codec, frames.length, frames[0].format, frames[0].codedWidth + 'x' + frames[0].codedHeight,
			frames.map(f => f.timestamp).join(' '), px[0] < 40 && px[1] < 40 && px[2] > 200 ? 'blue' : 'rgb ' + px[0] + ' ' + px[1] + ' ' + px[2], log.join(';')];
		frames.forEach(f => f.close());
		return res.join('|');
	})()`)
	got := await(t, e, `rt`)
	want := "5|key|delta|vp8|5|I420|64x48|0 33333 66666 99999 133332|blue|"
	if got != want {
		t.Errorf("round trip:\n got %s\nwant %s", got, want)
	}
	noErrors(t, e)
}

func TestWebCodecsDecoderErrors(t *testing.T) {
	e := newCodecEnv(t)
	cases := []struct{ expr, want string }{
		// state errors are synchronous
		{`(async () => { const d = new VideoDecoder({output: () => {}, error: () => {}}); try { d.decode(new EncodedVideoChunk({type: 'key', timestamp: 0, data: new Uint8Array(1)})); } catch (e) { return e.name; } })()`, "InvalidStateError"},
		// a delta chunk first is a DataError
		{`(async () => { const d = new VideoDecoder({output: () => {}, error: () => {}}); d.configure({codec: 'vp8'}); try { d.decode(new EncodedVideoChunk({type: 'delta', timestamp: 0, data: new Uint8Array(10)})); } catch (e) { return e.name; } })()`, "DataError"},
		// an unsupported codec closes the decoder with NotSupportedError
		{`(async () => { let err = ''; const d = new VideoDecoder({output: () => {}, error: e => err = e.name}); d.configure({codec: 'bogus'}); try { await d.flush(); } catch (e) { return [err, e.name, d.state].join(); } })()`, "NotSupportedError,NotSupportedError,closed"},
		// garbage marked key: EncodingError, no panic
		{`(async () => { let err = ''; const d = new VideoDecoder({output: () => {}, error: e => err = e.name}); d.configure({codec: 'vp8'});
			d.decode(new EncodedVideoChunk({type: 'key', timestamp: 0, data: new Uint8Array([0x10, 0x02, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x00, 0x40, 0x00, 0xff, 0xff])}));
			try { await d.flush(); return 'flushed ' + err; } catch (e) { return [err, e.name, d.state].join(); } })()`, "EncodingError,EncodingError,closed"},
		// reset rejects pending flushes with AbortError, queue drops to 0
		{`(async () => { const d = new VideoDecoder({output: f => f.close(), error: () => {}}); d.configure({codec: 'vp8'});
			d.decode(new EncodedVideoChunk({type: 'key', timestamp: 0, data: new Uint8Array([0x10, 0x00, 0x00, 0x9d, 0x01, 0x2a, 0x40, 0x00, 0x40, 0x00])}));
			const q = d.decodeQueueSize; const p = d.flush(); d.reset(); try { await p; return 'resolved'; } catch (e) { return [q, d.decodeQueueSize, e.name, d.state].join(); } })()`, "1,0,AbortError,unconfigured"},
	}
	for _, c := range cases {
		if got := await(t, e, c.expr); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
}

func TestWebCodecsPostMessageTransfer(t *testing.T) {
	e := newCodecEnv(t)
	got := await(t, e, `new Promise(res => {
		const f = new VideoFrame(new Uint8Array(16), {format: 'RGBA', codedWidth: 2, codedHeight: 2, timestamp: 9});
		const ch = new MessageChannel();
		ch.port2.onmessage = ev => res([ev.data.f.format, ev.data.f.timestamp, f.format === null, ev.data.c.byteLength].join());
		ch.port1.postMessage({f, c: new EncodedVideoChunk({type: 'key', timestamp: 0, data: new Uint8Array(3)})}, [f]);
	})`)
	if got != "RGBA,9,true,3" {
		t.Errorf("transfer: %s", got)
	}
	if got := await(t, e, `(async () => { const f = new VideoFrame(new Uint8Array(16), {format: 'RGBA', codedWidth: 2, codedHeight: 2, timestamp: 0}); f.close(); try { structuredClone(f); } catch (e) { return e.name; } })()`); !strings.Contains(got, "DataCloneError") {
		t.Errorf("clone closed: %s", got)
	}
}
