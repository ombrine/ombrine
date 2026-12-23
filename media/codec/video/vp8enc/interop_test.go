package vp8enc

// Chromium interop page (not run by default):
//
//	VP8ENC_INTEROP_OUT=dir go test -run TestWriteInteropPage
//
// writes dir/interop.html: encoded streams (several configurations) and
// the SHA-256 of every frame as our decoder outputs it (visible I420
// planes). The page decodes the streams with WebCodecs' VideoDecoder and
// prints one RESULT line per stream; run it with
// chromium --headless --enable-logging=stderr file://dir/interop.html and
// read the VP8INTEROP console lines.
// Optional VP8ENC_INTEROP_CLIP (y4m) adds streams of a real clip.

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/media"
	"browser/media/codec/video"
	"browser/media/codec/video/vp8"
)

type interopStream struct {
	Name   string   `json:"name"`
	Frames []string `json:"frames"` // base64
	Keys   []bool   `json:"keys"`
	Hashes []string `json:"hashes"`
}

func frameHash(f *video.Frame) string {
	h := sha256.New()
	cw, ch := (f.Width+1)/2, (f.Height+1)/2
	for y := 0; y < f.Height; y++ {
		h.Write(f.Y[y*f.YStride : y*f.YStride+f.Width])
	}
	for y := 0; y < ch; y++ {
		h.Write(f.U[y*f.UVStride : y*f.UVStride+cw])
	}
	for y := 0; y < ch; y++ {
		h.Write(f.V[y*f.UVStride : y*f.UVStride+cw])
	}
	return hex.EncodeToString(h.Sum(nil))
}

func TestWriteInteropPage(t *testing.T) {
	dir := os.Getenv("VP8ENC_INTEROP_OUT")
	if dir == "" {
		t.Skip("VP8ENC_INTEROP_OUT not set")
	}
	type step struct {
		cfg     *video.EncoderConfig // reconfigure before this frame
		key     bool
		recover bool
		rate    int
	}
	type spec struct {
		name   string
		cfg    video.EncoderConfig
		frames int
		steps  map[int]step
		clip   *y4mClip
	}
	specs := []spec{
		{name: "360p-600k-1thread", cfg: video.EncoderConfig{Width: 640, Height: 360, FPS: 30, StartBitrate: 600000}, frames: 60},
		{name: "360p-4threads-4parts", cfg: video.EncoderConfig{Width: 640, Height: 360, FPS: 30, StartBitrate: 900000, Threads: 4}, frames: 40},
		{name: "720p-8threads", cfg: video.EncoderConfig{Width: 1280, Height: 720, FPS: 30, StartBitrate: 2000000, Threads: 8}, frames: 20},
		{name: "L1T3-golden", cfg: video.EncoderConfig{Width: 320, Height: 240, FPS: 30, StartBitrate: 300000, TemporalLayers: 3}, frames: 120},
		{name: "odd-99x61-keys-recovery", cfg: video.EncoderConfig{Width: 99, Height: 61, FPS: 15, StartBitrate: 100000}, frames: 40,
			steps: map[int]step{10: {key: true}, 20: {recover: true}, 25: {rate: 20000}, 30: {rate: 2000000}}},
		{name: "resize", cfg: video.EncoderConfig{Width: 320, Height: 180, FPS: 30, StartBitrate: 300000}, frames: 30,
			steps: map[int]step{10: {cfg: &video.EncoderConfig{Width: 160, Height: 90, FPS: 30, StartBitrate: 150000}},
				20: {cfg: &video.EncoderConfig{Width: 333, Height: 187, FPS: 30, StartBitrate: 300000, Threads: 2}}}},
		{name: "q0-lossless-ish", cfg: video.EncoderConfig{Width: 128, Height: 96, FPS: 30}, frames: 6},
		{name: "q127", cfg: video.EncoderConfig{Width: 128, Height: 96, FPS: 30}, frames: 6},
	}
	if p := os.Getenv("VP8ENC_INTEROP_CLIP"); p != "" {
		c, err := readY4M(p, 150)
		if err != nil {
			t.Fatal(err)
		}
		base := strings.TrimSuffix(filepath.Base(p), ".y4m")
		specs = append(specs,
			spec{name: base + "-500k", cfg: video.EncoderConfig{Width: c.w, Height: c.h, FPS: c.fps, StartBitrate: 500000}, frames: len(c.frames), clip: c},
			spec{name: base + "-L1T2-4threads", cfg: video.EncoderConfig{Width: c.w, Height: c.h, FPS: c.fps, StartBitrate: 1000000, Threads: 4, TemporalLayers: 2}, frames: len(c.frames), clip: c})
	}
	var streams []interopStream
	for _, sp := range specs {
		e := New()
		switch sp.name {
		case "q0-lossless-ish":
			e.SetFixedQ(0)
		case "q127":
			e.SetFixedQ(127)
		}
		cfg := sp.cfg
		if err := e.Configure(cfg); err != nil {
			t.Fatal(err)
		}
		d := vp8.New(video.Options{Threads: 1})
		st := interopStream{Name: sp.name}
		for i := 0; i < sp.frames; i++ {
			s := sp.steps[i]
			if s.cfg != nil {
				cfg = *s.cfg
				if err := e.Configure(cfg); err != nil {
					t.Fatal(err)
				}
			}
			if s.recover {
				e.RequestRecovery()
			}
			if s.rate > 0 {
				e.SetRates(s.rate, cfg.FPS)
			}
			var fr *video.Frame
			if sp.clip != nil {
				fr = sp.clip.frames[i]
			} else {
				fr = synthFrame(cfg.Width, cfg.Height, i)
			}
			ef, err := e.Encode(fr, s.key)
			if err != nil {
				t.Fatal(err)
			}
			if ef == nil {
				continue
			}
			out, err := d.Decode(media.Sample{Data: ef.Data})
			if err != nil || len(out) != 1 {
				t.Fatalf("%s frame %d: %v", sp.name, i, err)
			}
			checkRecon(t, e, out[0], sp.name)
			st.Frames = append(st.Frames, base64.StdEncoding.EncodeToString(ef.Data))
			st.Keys = append(st.Keys, ef.Key)
			st.Hashes = append(st.Hashes, frameHash(out[0]))
			out[0].Release()
		}
		d.Close()
		streams = append(streams, st)
	}
	js, err := json.Marshal(streams)
	if err != nil {
		t.Fatal(err)
	}
	page := strings.Replace(interopHTML, "/*STREAMS*/", string(js), 1)
	if err := os.WriteFile(filepath.Join(dir, "interop.html"), []byte(page), 0o644); err != nil {
		t.Fatal(err)
	}
}

const interopHTML = `<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>vp8enc interop</title></head>
<body><pre id="out">RUNNING</pre>
<script>
const streams = /*STREAMS*/;
const out = document.getElementById('out');
function log(s) { out.textContent += '\n' + s; console.log('VP8INTEROP ' + s); }
function b64(s) { const b = atob(s); const u = new Uint8Array(b.length); for (let i = 0; i < b.length; i++) u[i] = b.charCodeAt(i); return u; }
async function hex(buf) { const h = new Uint8Array(await crypto.subtle.digest('SHA-256', buf)); return Array.from(h, x => x.toString(16).padStart(2, '0')).join(''); }
async function run(st) {
  const got = [];
  let failed = '';
  const dec = new VideoDecoder({
    output: async (f) => {
      try {
        const w = f.visibleRect.width, h = f.visibleRect.height;
        const cw = (w + 1) >> 1, ch = (h + 1) >> 1;
        const buf = new Uint8Array(w * h + 2 * cw * ch);
        await f.copyTo(buf, {layout: [{offset: 0, stride: w}, {offset: w * h, stride: cw}, {offset: w * h + cw * ch, stride: cw}]});
        got.push({fmt: f.format, w, h, p: hex(buf)});
      } catch (e) { failed = 'copyTo: ' + e; }
      f.close();
    },
    error: (e) => { failed = 'decoder error: ' + e; },
  });
  dec.configure({codec: 'vp8', optimizeForLatency: true});
  for (let i = 0; i < st.frames.length; i++) {
    dec.decode(new EncodedVideoChunk({type: st.keys[i] ? 'key' : 'delta', timestamp: i * 33333, data: b64(st.frames[i])}));
  }
  await dec.flush().catch(e => { failed = failed || ('flush: ' + e); });
  dec.close();
  let ok = 0, first = -1;
  for (let i = 0; i < got.length; i++) {
    const h = await got[i].p;
    if (h === st.hashes[i]) ok++; else if (first < 0) first = i;
  }
  const fmt = got.length ? got[0].fmt : '-';
  log('RESULT ' + st.name + ' ' + (ok === st.hashes.length && got.length === st.hashes.length ? 'PASS' : 'FAIL') +
      ' match=' + ok + '/' + st.hashes.length + ' decoded=' + got.length + ' format=' + fmt +
      (first >= 0 ? ' firstMismatch=' + first : '') + (failed ? ' ' + failed : ''));
}
(async () => {
  if (typeof VideoDecoder === 'undefined') { log('RESULT none FAIL no WebCodecs'); }
  else {
    const sup = await VideoDecoder.isConfigSupported({codec: 'vp8'});
    log('vp8 supported: ' + sup.supported);
    for (const st of streams) { try { await run(st); } catch (e) { log('RESULT ' + st.name + ' FAIL ' + e); } }
  }
  log('DONE');
})();
</script></body></html>
`
