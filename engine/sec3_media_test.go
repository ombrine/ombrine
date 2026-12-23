package engine

// Regression tests for security review 3, media findings (M1, M3, M5, M6,
// M4, M2 from script). Helpers carry the sec3m prefix so that other
// sec3_*_test.go files of this package cannot collide with them.

import (
	"encoding/binary"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/media/mediatest"
)

// sec3mWAV builds a PCM16 mono WAV with a loud 440 Hz sine (peak 0.61).
func sec3mWAV(rate, seconds int) []byte {
	n := rate * seconds
	b := make([]byte, 44+2*n)
	copy(b, "RIFF")
	binary.LittleEndian.PutUint32(b[4:], uint32(36+2*n))
	copy(b[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(b[16:], 16)
	binary.LittleEndian.PutUint16(b[20:], 1)
	binary.LittleEndian.PutUint16(b[22:], 1)
	binary.LittleEndian.PutUint32(b[24:], uint32(rate))
	binary.LittleEndian.PutUint32(b[28:], uint32(2*rate))
	binary.LittleEndian.PutUint16(b[32:], 2)
	binary.LittleEndian.PutUint16(b[34:], 16)
	copy(b[36:], "data")
	binary.LittleEndian.PutUint32(b[40:], uint32(2*n))
	for i := 0; i < n; i++ {
		v := int16(20000 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
		binary.LittleEndian.PutUint16(b[44+2*i:], uint16(v))
	}
	return b
}

func sec3mAttr(tp *testPage, name string) (v string, ok bool) {
	tp.do(func(d *Doc) {
		if b := d.Document().Body(); b != nil {
			v, ok = b.GetAttribute(name)
		}
	})
	return
}

func sec3mWaitAttr(t *testing.T, tp *testPage, name string, max time.Duration) string {
	t.Helper()
	deadline := time.Now().Add(max)
	for time.Now().Before(deadline) {
		if v, ok := sec3mAttr(tp, name); ok {
			return v
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for body[%s]", name)
	return ""
}

// M1: a MediaElementAudioSourceNode of a media element whose resource is
// CORS-cross-origin outputs silence (Chromium: "MediaElementAudioSource
// outputs zeroes due to CORS access restrictions"), including through a
// same-origin URL that redirects cross-origin and after src is switched
// to a cross-origin URL once the node exists. Same-origin media and
// crossorigin media that passes the CORS check keep their samples.
func TestSec3WebAudioCrossOriginSilence(t *testing.T) {
	wav := sec3mWAV(8000, 4)
	var sawCookie atomic.Int32
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/login":
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "secret", Path: "/"})
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte("<!doctype html><title>victim</title>ok"))
		case "/voicemail.wav":
			if c, err := r.Cookie("sid"); err == nil && c.Value == "secret" {
				sawCookie.Store(1)
			}
			if o := r.Header.Get("Origin"); o != "" && r.URL.Query().Get("acao") != "" {
				w.Header().Set("Access-Control-Allow-Origin", o)
			}
			w.Header().Set("Content-Type", "audio/wav")
			w.Write(wav)
		case "/back.wav":
			// cross-origin hop that sends the request back to the page's
			// origin: the response is still tainted
			http.Redirect(w, r, r.URL.Query().Get("to"), http.StatusFound)
		}
	}))
	defer victim.Close()
	type variant struct {
		name, src, attrs, switchTo string
		wantSamples                bool
	}
	variants := []variant{
		{name: "cross-origin-no-cors", src: victim.URL + "/voicemail.wav"},
		{name: "same-origin-redirecting-cross-origin", src: "/r.wav"},
		{name: "cross-then-back-to-same-origin", src: "@back"},
		{name: "src-switched-after-connect", src: "/own.wav", switchTo: victim.URL + "/voicemail.wav"},
		{name: "crossorigin-without-acao-fails", src: victim.URL + "/voicemail.wav", attrs: "crossorigin"},
		{name: "same-origin", src: "/own.wav", wantSamples: true},
		{name: "crossorigin-with-acao", src: victim.URL + "/voicemail.wav?acao=1", attrs: "crossorigin", wantSamples: true},
	}
	for _, vt := range variants {
		t.Run(vt.name, func(t *testing.T) {
			var attackerURL string
			attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/r.wav":
					http.Redirect(w, r, victim.URL+"/voicemail.wav", http.StatusFound)
					return
				case "/own.wav":
					w.Header().Set("Content-Type", "audio/wav")
					w.Write(wav)
					return
				}
				src := vt.src
				if src == "@back" {
					src = victim.URL + "/back.wav?to=" + attackerURL + "/own.wav"
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprintf(w, `<!doctype html><body style="margin:0">
<button id=b style="display:block;width:300px;height:120px">click</button>
<audio id=a preload=auto %s src="%s"></audio>
<script>
b.onclick = async () => {
  try {
    const ac = new AudioContext();
    const src = ac.createMediaElementSource(a);
    const an = ac.createAnalyser();
    src.connect(an);
    const g = ac.createGain(); g.gain.value = 0; an.connect(g); g.connect(ac.destination);
    const sw = %q;
    if (sw) { a.src = sw; }
    a.play().catch(e => { document.body.dataset.play = e.name; });
    const buf = new Float32Array(an.fftSize);
    let max = 0, n = 0;
    const t = setInterval(() => {
      an.getFloatTimeDomainData(buf);
      for (const x of buf) max = Math.max(max, Math.abs(x));
      if (max > 0.2 || ++n > 100) {
        clearInterval(t);
        document.body.dataset.max = String(max);
      }
    }, 20);
  } catch (e) { document.body.dataset.max = 'ERR ' + e; }
};
</script>`, vt.attrs, src, vt.switchTo)
			}))
			defer attacker.Close()
			attackerURL = attacker.URL
			tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
			tp.load(victim.URL + "/login")
			tp.load(attacker.URL)
			tp.waitFor("button", func(d *Doc) bool { return d.Document().GetElementByID("b") != nil })
			tp.click("b")
			v := sec3mWaitAttr(t, tp, "data-max", 20*time.Second)
			if strings.HasPrefix(v, "ERR") {
				t.Fatalf("script error: %s", v)
			}
			f, _ := strconv.ParseFloat(v, 64)
			if vt.wantSamples && f < 0.2 {
				t.Errorf("expected the samples (peak %.3f)", f)
			}
			if !vt.wantSamples && f > 0.01 {
				t.Errorf("LEAK: cross-origin audio samples readable through Web Audio (peak %.3f, want silence)", f)
			}
		})
	}
}

// M3: Chromium's autoplay policy: muted play() is allowed without a
// gesture, but unmuting by script without activation pauses the element
// (AutoplayPolicy::RequestAutoplayUnmute).
func TestSec3AutoplayMutedPlayThenUnmute(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body>
<video id=u preload=auto src="/m.fake"></video>
<video id=v preload=auto src="/m.fake"></video>
<script>
const out = [];
u.play().then(() => out.push('unmuted play(): RESOLVED'), e => out.push('unmuted play(): ' + e.name));
v.muted = true;
v.play().then(() => {
  out.push('muted play(): resolved');
  v.muted = false;
  setTimeout(() => {
    out.push('after unmute: paused=' + v.paused + ' muted=' + v.muted);
    document.body.dataset.out = out.join(' | ');
  }, 300);
}, e => { out.push('muted play(): ' + e.name); document.body.dataset.out = out.join(' | '); });
</script>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	v := sec3mWaitAttr(t, tp, "data-out", 20*time.Second)
	if !strings.Contains(v, "muted play(): resolved") {
		t.Fatalf("muted play() must be allowed: %s", v)
	}
	if strings.Contains(v, "unmuted play(): RESOLVED") {
		t.Errorf("unmuted play() without gesture resolved: %s", v)
	}
	if !strings.Contains(v, "paused=true muted=false") {
		t.Errorf("BYPASS: muted play() then script unmute keeps playing with sound: %s", v)
	}
}

// M5: a cross-origin frame does not inherit the embedder's activation
// for autoplay / AudioContext unless the <iframe allow> list delegates
// "autoplay" (Chromium's autoplay permission policy); a same-origin
// frame does.
func TestSec3AutoplayCrossOriginFrameActivation(t *testing.T) {
	mediatest.Register()
	file := mediatest.File(mediatest.Spec{Video: true, Audio: true, W: 64, H: 32, FPS: 10, Duration: 5 * time.Second})
	frameHTML := []byte(`<!doctype html><body><video id=v preload=auto src="/m.fake"></video><script>
const t = setInterval(() => {
  v.play().then(() => {
    clearInterval(t);
    const ac = new AudioContext();
    setTimeout(() => { document.body.dataset.out = 'played paused=' + v.paused + ' ac=' + ac.state; }, 100);
  }, e => {});
}, 50);
</script>`)
	serve := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/m.fake" {
			w.Header().Set("Content-Type", "video/x-fake")
			w.Write(file)
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write(frameHTML)
	}
	ad := httptest.NewServer(http.HandlerFunc(serve))
	defer ad.Close()
	for _, c := range []struct {
		name, frame, allow string
		want               bool
	}{
		{"cross-origin-no-allow", ad.URL + "/f", "", false},
		{"cross-origin-allow-autoplay", ad.URL + "/f", `allow="autoplay"`, true},
		{"same-origin", "/f", "", true},
	} {
		t.Run(c.name, func(t *testing.T) {
			top := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					serve(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/html")
				fmt.Fprintf(w, `<!doctype html><body style="margin:0">
<button id=b style="display:block;width:300px;height:100px">x</button>
<iframe id=f %s src="%s" style="width:200px;height:100px"></iframe>`, c.allow, c.frame)
			}))
			defer top.Close()
			tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
			tp.load(top.URL)
			frameOut := func() (s string, ok bool) {
				tp.do(func(d *Doc) {
					for _, ch := range d.ds.childFrames() {
						if ch.doc != nil && ch.doc.Body() != nil {
							s, ok = ch.doc.Body().GetAttribute("data-out")
						}
					}
				})
				return
			}
			time.Sleep(500 * time.Millisecond)
			if s, ok := frameOut(); ok {
				t.Fatalf("iframe played before any gesture: %s", s)
			}
			tp.click("b")
			deadline := time.Now().Add(3 * time.Second)
			got := ""
			for time.Now().Before(deadline) {
				if s, ok := frameOut(); ok {
					got = s
					break
				}
				time.Sleep(25 * time.Millisecond)
			}
			if c.want && got == "" {
				t.Errorf("frame should be allowed to play after the embedder's gesture")
			}
			if !c.want && got != "" {
				t.Errorf("POLICY GAP: cross-origin frame without allow=autoplay played after a gesture in the embedder: %s", got)
			}
		})
	}
}

// M6: MediaError.message of a cross-origin no-CORS resource carries no
// text derived from the response bytes (Chromium reports a generic
// message for media that would taint the origin).
func TestSec3MediaErrorMessageCrossOrigin(t *testing.T) {
	bodies := map[string][]byte{
		"/a": append([]byte{0, 0, 0, 5}, []byte("SECRET-TOKEN-0123456789")...),
		"/b": append([]byte{0, 0, 0, 1, 'a', 'b', 'c', 'd', 0xC0}, []byte("7654321")...),
	}
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if b, ok := bodies[r.URL.Path]; ok {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.Write(append(b, make([]byte, 80)...))
			return
		}
		http.NotFound(w, r)
	}))
	defer victim.Close()
	attacker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprintf(w, `<!doctype html><body>
<script>
async function probe(path) {
  return new Promise(res => {
    const v = document.createElement('video');
    const s = document.createElement('source');
    s.src = %q + path; s.type = 'video/mp4';
    v.appendChild(s);
    v.onloadstart = () => { v.textContent = ''; };
    v.onerror = () => res(path + ' => ' + (v.error ? v.error.code + ' ' + v.error.message : 'no error object'));
    v.onloadedmetadata = () => res(path + ' => metadata');
    setTimeout(() => res(path + ' => timeout'), 5000);
    document.body.appendChild(v);
  });
}
(async () => {
  const out = [];
  for (const p of ['/a', '/b']) out.push(await probe(p));
  document.body.dataset.out = out.join(' || ');
})();
</script>`, victim.URL)
	}))
	defer attacker.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(attacker.URL)
	v := sec3mWaitAttr(t, tp, "data-out", 20*time.Second)
	if strings.Contains(v, "SECR") || strings.Contains(v, "abcd") || strings.Contains(v, "size") {
		t.Errorf("LEAK: response-derived detail in MediaError.message: %s", v)
	}
}

// M4: AudioBuffer storage is charged to a per-page media budget: a
// script cannot reserve gigabytes of AudioBuffers without an error.
func TestSec3WebAudioBufferBudget(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<!doctype html><body><script>
const keep = []; let msg = '';
try {
  const ac = new OfflineAudioContext(1, 128, 48000);
  for (let i = 0; i < 12; i++) keep.push(ac.createBuffer(32, 4194304, 48000)); // 512 MiB each
  msg = 'allocated ' + keep.length;
} catch (e) { msg = 'stopped after ' + keep.length + ': ' + e.name; }
window.keep = keep;
document.body.dataset.out = msg;
</script>`))
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	v := sec3mWaitAttr(t, tp, "data-out", 20*time.Second)
	if strings.HasPrefix(v, "allocated") {
		t.Errorf("NO BUDGET: 6 GiB of AudioBuffers reserved without an error: %s", v)
	}
	if !strings.Contains(v, "NotSupportedError") && !strings.Contains(v, "QuotaExceededError") && !strings.Contains(v, "RangeError") {
		t.Logf("result: %s", v)
	}
}

func sec3mBox(typ string, payload ...[]byte) []byte {
	n := 8
	for _, p := range payload {
		n += len(p)
	}
	b := make([]byte, 8, n)
	binary.BigEndian.PutUint32(b, uint32(n))
	copy(b[4:], typ)
	for _, p := range payload {
		b = append(b, p...)
	}
	return b
}

func sec3mU32(v ...uint32) []byte {
	b := make([]byte, 4*len(v))
	for i, x := range v {
		binary.BigEndian.PutUint32(b[4*i:], x)
	}
	return b
}

// sec3mSegment is a moof+mdat with n default-size (1 byte) samples.
func sec3mSegment(track, seq uint32, base uint64, n uint32) []byte {
	mk := func(dataOff uint32) []byte {
		tfhd := sec3mBox("tfhd", sec3mU32(0x020000|0x08|0x10|0x20, track, 1, 1, 0))
		tfdt := sec3mBox("tfdt", sec3mU32(0x01000000, uint32(base>>32), uint32(base)))
		trun := sec3mBox("trun", sec3mU32(0x000001, n, dataOff))
		return sec3mBox("moof", sec3mBox("mfhd", sec3mU32(0, seq)), sec3mBox("traf", tfhd, tfdt, trun))
	}
	moof := mk(0)
	moof = mk(uint32(len(moof) + 8))
	return append(moof, sec3mBox("mdat", make([]byte, n))...)
}

// M2 from page script: one small appendBuffer of many tiny frames does
// not block the event loop for seconds.
func TestSec3MSEAppendDoesNotBlockEventLoop(t *testing.T) {
	file, err := os.ReadFile("../media/container/mp4/testdata/dash_v.mp4")
	if err != nil {
		t.Skip(err)
	}
	off := 0
	for off+8 <= len(file) {
		sz := int(binary.BigEndian.Uint32(file[off:]))
		if string(file[off+4:off+8]) == "moof" || sz < 8 {
			break
		}
		off += sz
	}
	const n = 32768
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/init":
			w.Write(file[:off])
		case "/seg":
			w.Write(sec3mSegment(1, 1, 0, n))
		default:
			w.Header().Set("Content-Type", "text/html")
			w.Write([]byte(`<!doctype html><body><video id=v muted></video><script>
(async () => {
  try {
    const [init, seg] = await Promise.all(['/init', '/seg'].map(u => fetch(u).then(r => r.arrayBuffer())));
    const ms = new MediaSource();
    v.src = URL.createObjectURL(ms);
    await new Promise(r => ms.onsourceopen = r);
    const sb = ms.addSourceBuffer('video/mp4; codecs="vp09.00.10.08"');
    const once = (ev) => new Promise((res, rej) => { sb.addEventListener(ev, res, {once: true}); sb.addEventListener('error', () => rej(new Error('SourceBuffer error')), {once: true}); });
    sb.appendBuffer(init); await once('updateend');
    const t0 = performance.now();
    try { sb.appendBuffer(seg); await once('updateend'); } catch (e) {}
    document.body.dataset.out = String(Math.round(performance.now() - t0));
  } catch (e) { document.body.dataset.out = 'ERR ' + e; }
})();
</script>`))
		}
	}))
	defer srv.Close()
	tp := newTestPage(t, false, func(c *Config) { c.ScriptingEnabled = true })
	tp.load(srv.URL)
	v := sec3mWaitAttr(t, tp, "data-out", 60*time.Second)
	ms, err := strconv.Atoi(v)
	if err != nil {
		t.Fatalf("script: %s", v)
	}
	if ms > 2000 {
		t.Errorf("appendBuffer of %d one-byte frames took %d ms (quadratic append)", n, ms)
	}
}
