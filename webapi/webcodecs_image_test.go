package webapi_test

import (
	"encoding/base64"
	"os"
	"testing"
)

// wcBytesJS returns a JS expression evaluating to a Uint8Array of file f.
func wcBytesJS(t *testing.T, f string) string {
	t.Helper()
	b, err := os.ReadFile(f)
	if err != nil {
		t.Skip(err)
	}
	return `Uint8Array.from(atob('` + base64.StdEncoding.EncodeToString(b) + `'), c => c.charCodeAt(0))`
}

func TestWebCodecsImageDecoder(t *testing.T) {
	e := newCodecEnv(t)
	e.Run(`window.gif = ` + wcBytesJS(t, "../imagecodec/testdata/gif/pil_disp0.gif") + `;
		window.jpg6 = ` + wcBytesJS(t, "../imagecodec/testdata/jpeg/exif_orient6.jpg") + `;`)
	cases := []struct{ expr, want string }{
		{`Promise.all(['image/png', 'image/gif', 'image/avif', 'image/webp', 'image/jpeg', 'image/svg+xml', 'image/x-icon'].map(t => ImageDecoder.isTypeSupported(t))).then(r => r.join())`,
			"true,true,true,true,true,false,true"},
		{`ImageDecoder.isTypeSupported('junk')`, "throw TypeError: Failed to execute 'isTypeSupported' on 'ImageDecoder': Invalid MIME type."},
		// PNG made by a canvas
		{`(async () => {
			const cv = new OffscreenCanvas(6, 4); const ctx = cv.getContext('2d'); ctx.fillStyle = 'rgb(0,255,0)'; ctx.fillRect(0, 0, 6, 4);
			const buf = await (await cv.convertToBlob()).arrayBuffer();
			const d = new ImageDecoder({data: buf, type: 'image/png'});
			await d.tracks.ready;
			const t = d.tracks.selectedTrack;
			const r = await d.decode();
			const px = new Uint8Array(r.image.allocationSize({format: 'RGBA'})); await r.image.copyTo(px, {format: 'RGBA'});
			let range = ''; try { await d.decode({frameIndex: 1}); } catch (e) { range = e.name; }
			return [d.type, d.complete, d.tracks.length, d.tracks.selectedIndex, t.animated, t.frameCount, t.repetitionCount, r.complete, r.image.displayWidth + 'x' + r.image.displayHeight, r.image.timestamp, px.slice(0, 4).join(' '), range].join();
		})()`, "image/png,true,1,0,false,1,0,true,6x4,0,0 255 0 255,RangeError"},
		// animated GIF: frames, timestamps, durations
		{`(async () => {
			const d = new ImageDecoder({data: gif, type: 'image/gif'});
			await d.tracks.ready;
			const t = d.tracks.selectedTrack;
			const a = await d.decode({frameIndex: 0}), b = await d.decode({frameIndex: 1});
			return [t.animated, t.frameCount > 1, a.image.timestamp, b.image.timestamp == a.image.duration, a.image.duration > 0].join();
		})()`, "true,true,0,true,true"},
		// EXIF orientation 6 becomes rotation 90 (display size swapped)
		{`(async () => {
			const d = new ImageDecoder({data: jpg6, type: 'image/jpeg'});
			const r = await d.decode();
			return [r.image.rotation, r.image.flip, r.image.displayWidth == r.image.visibleRect.height].join();
		})()`, "90,false,true"},
		// unsupported type: NotSupportedError, decoder closed
		{`(async () => { const d = new ImageDecoder({data: gif, type: 'junk/type'}); try { await d.tracks.ready; } catch (e) { return e.name; } })()`, "NotSupportedError"},
		// type mismatch and garbage: EncodingError
		{`(async () => { const d = new ImageDecoder({data: gif, type: 'image/png'}); try { await d.decode(); } catch (e) { return e.name; } })()`, "EncodingError"},
		{`(async () => { const d = new ImageDecoder({data: new Uint8Array([0x89, 0x50, 0x4e, 0x47, 1, 2, 3]), type: 'image/png'}); try { await d.decode(); } catch (e) { return e.name; } })()`, "EncodingError"},
		// a truncated GIF: completed resolves (data fully buffered), decode fails
		{`(async () => { const d = new ImageDecoder({data: gif.slice(0, 40), type: 'image/gif'}); await d.completed; try { await d.decode({frameIndex: 5}); return 'decoded'; } catch (e) { return e.name; } })()`, "EncodingError"},
		// deselecting the track
		{`(async () => { const d = new ImageDecoder({data: gif, type: 'image/gif'}); await d.tracks.ready; d.tracks.selectedTrack.selected = false;
			let s = [d.tracks.selectedIndex, d.tracks.selectedTrack]; try { await d.decode(); } catch (e) { s.push(e.name); }
			d.tracks[0].selected = true; const r = await d.decode(); s.push(r.image.codedWidth > 0); return s.join(); })()`, "-1,,InvalidStateError,true"},
		// ReadableStream input, in two chunks
		{`(async () => {
			const half = gif.length >> 1;
			let i = 0; const rs = new ReadableStream({pull(c) { if (i == 0) c.enqueue(gif.slice(0, half)); else if (i == 1) c.enqueue(gif.slice(half)); else c.close(); i++; }});
			const d = new ImageDecoder({data: rs, type: 'image/gif'});
			const r = await d.decode({frameIndex: 1}); await d.completed;
			return [d.complete, r.image.timestamp > 0, d.tracks.selectedTrack.frameCount > 1].join();
		})()`, "true,true,true"},
		{`(async () => { const d = new ImageDecoder({data: gif, type: 'image/gif'}); const p = d.decode(); d.close(); try { await p; } catch (e) { return e.name + ',' + (await d.decode().catch(e => e.name)); } })()`, "AbortError,InvalidStateError"},
		{`(async () => { try { new ImageDecoder({data: new Uint8Array(0), type: 'image/png'}); } catch (e) { return e.name; } })()`, "TypeError"},
	}
	for _, c := range cases {
		if got := await(t, e, c.expr); got != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.expr, got, c.want)
		}
	}
	noErrors(t, e)
}
