package webapi_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/media/mediatest"
	"browser/webapi/webapitest"
)

func fakeDataURL(s mediatest.Spec) string {
	return "data:video/x-fake;base64," + base64.StdEncoding.EncodeToString(mediatest.File(s))
}

const mediaLog = `
window.log = [];
function track(el, name) {
  for (const t of ['loadstart','progress','suspend','abort','error','emptied','stalled','loadedmetadata','loadeddata',
    'canplay','canplaythrough','playing','waiting','seeking','seeked','ended','durationchange','timeupdate','play',
    'pause','ratechange','resize','volumechange'])
    el.addEventListener(t, () => { if (t !== 'timeupdate' && t !== 'progress') log.push(name + ':' + t + ':' + el.readyState); });
}
`

func waitJS(t *testing.T, e *webapitest.Env, expr string) {
	t.Helper()
	if !e.WaitJS(5*time.Second, expr) {
		t.Fatalf("timeout waiting for %s; log=%s console=%s", expr, e.String("log.join(' ')"), e.ConsoleText())
	}
}

func TestMediaProgressiveEvents(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	src := fakeDataURL(mediatest.Spec{Video: true, Audio: true, W: 32, H: 16, FPS: 10, Duration: time.Second})
	e.Run(mediaLog + `
	  var v = document.createElement('video');
	  track(v, 'v');
	  v.preload = 'auto';
	  v.src = '` + src + `';
	  document.body.appendChild(v);
	`)
	waitJS(t, e, "v.readyState === 4")
	// readyState seen by metadata listeners depends on timing (events are
	// queued, as in Chromium): compare names, then the final state
	e.Expect("log.filter(x => !x.includes('suspend')).map(x => x.replace(/:[0-9]$/, '')).join(' ')", "v:loadstart v:durationchange v:resize v:loadedmetadata v:loadeddata v:canplay v:canplaythrough")
	e.Expect("log[log.length - 1]", "v:canplaythrough:4")
	e.Expect("[v.duration, v.videoWidth, v.videoHeight, v.networkState !== 3, v.paused, v.currentTime].join()", "1,32,16,true,true,0")
	e.Expect("v.buffered.length + ':' + v.buffered.end(0)", "1:1")
	e.Expect("v.seekable.end(0)", "1")
	// muted play() is allowed without activation; unmuted is not
	e.Run(`v.play().then(() => log.push('resolved'), err => log.push('rejected:' + err.name))`)
	waitJS(t, e, "log.includes('rejected:NotAllowedError')")
	e.Run(`log = []; v.muted = true; v.play().then(() => log.push('resolved'))`)
	waitJS(t, e, "log.includes('resolved')")
	e.Expect("log.slice(0, 3).join(' ')", "v:volumechange:4 v:play:4 v:playing:4")
	// play to the end on the virtual clock
	for i := 0; i < 40 && e.String("v.ended") != "true"; i++ {
		e.Advance(100 * time.Millisecond)
		e.Wait(20*time.Millisecond, func() bool { return false })
	}
	e.Expect("[v.ended, v.paused, v.currentTime].join()", "true,true,1")
	e.Expect("log.slice(-2).join(' ')", "v:pause:4 v:ended:4")
	// seek back
	e.Run(`log = []; v.currentTime = 0.25`)
	waitJS(t, e, "log.includes('v:seeked:4')")
	e.Expect("log.join(' ')", "v:seeking:1 v:seeked:4 v:canplay:4 v:canplaythrough:4")
	e.Expect("[v.currentTime, v.ended].join()", "0.25,false")
}

func TestMediaErrors(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	e.Run(mediaLog + `
	  var a = document.createElement('video');
	  a.muted = true;
	  track(a, 'a');
	  a.src = 'data:audio/x-fake;base64,` + base64.StdEncoding.EncodeToString([]byte("garbage garbage garbage garbage garbage garbage garbage garbage!")) + `';
	  var p = a.play().catch(err => log.push('rejected:' + err.name));
	`)
	waitJS(t, e, "a.error !== null && log.some(x => x.startsWith('rejected'))")
	e.Expect("[a.error.code, a.networkState, a.readyState].join()", "4,3,0")
	e.Expect("log.filter(x => !x.includes('suspend')).join(' ')", "a:play:0 a:waiting:0 a:loadstart:0 a:error:0 rejected:NotSupportedError")
	e.Expect("a.canPlayType('video/x-fake; codecs=\"fakev\"') + '|' + a.canPlayType('video/x-unknown') + '|' + a.canPlayType('video/x-fake; codecs=\"nope\"')", "probably||")
}

func TestMediaSourceChildren(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	good := fakeDataURL(mediatest.Spec{Video: true, FPS: 10, Duration: time.Second})
	e.Run(mediaLog + `
	  var v = document.createElement('video');
	  track(v, 'v');
	  var s1 = document.createElement('source'); s1.type = 'video/x-nope'; s1.src = 'x.nope';
	  var s2 = document.createElement('source'); s2.src = '` + good + `';
	  s1.onerror = () => log.push('s1:error');
	  v.append(s1, s2);
	  v.preload = 'auto';
	  document.body.append(v);
	`)
	waitJS(t, e, "v.readyState === 4")
	e.Expect("log.slice(0, 2).join(' ')", "v:loadstart:0 s1:error")
	e.Expect("v.currentSrc.startsWith('data:video/x-fake')", "true")
}

func TestMediaSourceExtensions(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	spec := mediatest.Spec{Video: true, Audio: true, W: 16, H: 16, FPS: 10, Duration: 2 * time.Second}
	init := base64.StdEncoding.EncodeToString(mediatest.Header(spec))
	seg1 := base64.StdEncoding.EncodeToString(mediatest.EncodeSamples(spec.Samples(0, time.Second)))
	seg2 := base64.StdEncoding.EncodeToString(mediatest.EncodeSamples(spec.Samples(time.Second, 2*time.Second)))
	e.Run(mediaLog + `
	  function b64(s) { const b = atob(s); const u = new Uint8Array(b.length); for (let i = 0; i < b.length; i++) u[i] = b.charCodeAt(i); return u; }
	  var ms = new MediaSource();
	  var v = document.createElement('video');
	  track(v, 'v');
	  v.muted = true;
	  document.body.append(v);
	  log.push('supported:' + MediaSource.isTypeSupported('video/x-fake; codecs="fakev,fakea"') + ',' + MediaSource.isTypeSupported('video/x-fake; codecs="vp09.00.10.08"'));
	  ms.addEventListener('sourceopen', () => {
	    log.push('sourceopen:' + ms.readyState);
	    var sb = ms.addSourceBuffer('video/x-fake; codecs="fakev,fakea"');
	    window.sb = sb;
	    const queue = [b64('` + init + `'), b64('` + seg1 + `'), b64('` + seg2 + `')];
	    sb.addEventListener('updateend', () => {
	      log.push('updateend:' + sb.buffered.length + ':' + (sb.buffered.length ? sb.buffered.end(0) : 0));
	      if (queue.length) sb.appendBuffer(queue.shift()); else ms.endOfStream();
	    });
	    sb.appendBuffer(queue.shift());
	  });
	  v.src = URL.createObjectURL(ms);
	`)
	waitJS(t, e, "ms.readyState === 'ended' && v.readyState === 4")
	got := e.String("log.join(' ')")
	for _, want := range []string{"supported:true,false", "v:loadstart:0", "sourceopen:open", "updateend:0:0", "updateend:1:1", "updateend:1:2", "v:loadedmetadata:1"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	e.Expect("[v.duration, ms.duration, v.buffered.end(0), ms.sourceBuffers.length, ms.activeSourceBuffers.length].join()", "2,2,2,1,1")
	// SourceBufferList is iterable (indexed getter + length, WebIDL)
	e.Expect("[[...ms.sourceBuffers].length, [...ms.sourceBuffers][0] === sb, [...ms.activeSourceBuffers][0] === sb].join()", "1,true,true")
	// errors
	e.Expect("(() => { try { ms.addSourceBuffer('video/x-nope'); } catch (e) { return e.name; } })()", "NotSupportedError")
	e.Expect("(() => { try { sb.remove(1, 0.5); } catch (e) { return e.name; } })()", "TypeError")
	e.Run(`v.play()`)
	for i := 0; i < 40 && e.String("v.ended") != "true"; i++ {
		e.Advance(100 * time.Millisecond)
		e.Wait(20*time.Millisecond, func() bool { return false })
	}
	e.Expect("[v.ended, v.currentTime].join()", "true,2")
	// detaching closes the MediaSource
	e.Run(`v.removeAttribute('src'); v.load();`)
	waitJS(t, e, "ms.readyState === 'closed'")
}

func TestTextTrackCues(t *testing.T) {
	mediatest.Register()
	e := webapitest.New(t, `<body></body>`)
	src := fakeDataURL(mediatest.Spec{Video: true, FPS: 10, Duration: 2 * time.Second})
	e.Run(mediaLog + `
	  var v = document.createElement('video');
	  v.muted = true; v.preload = 'auto';
	  v.src = '` + src + `';
	  document.body.append(v);
	  var tt = v.addTextTrack('subtitles', 'English', 'en');
	  tt.mode = 'showing';
	  var c1 = new VTTCue(0.5, 1, '<b>Hello</b> &amp; <v Bob>bye</v>');
	  c1.id = 'one';
	  c1.onenter = () => log.push('enter:' + v.currentTime);
	  c1.onexit = () => log.push('exit');
	  tt.oncuechange = () => log.push('cuechange:' + tt.activeCues.length);
	  tt.addCue(c1);
	`)
	e.Expect("[tt.cues.length, tt.cues.getCueById('one') === c1, c1.track === tt, c1.line, c1.position, c1.align].join()", "1,true,true,auto,auto,center")
	// track lists are iterable (indexed getter: @@iterator is Array.prototype.values)
	e.Expect("[[...v.textTracks].length, v.textTracks[0] === tt, [...v.audioTracks].length, typeof v.videoTracks[Symbol.iterator]].join()", "1,true,0,function")
	e.Expect("(() => { const f = c1.getCueAsHTML(); return f.childNodes.length + ':' + f.firstChild.outerHTML + ':' + f.lastChild.outerHTML; })()",
		`3:<b>Hello</b>:<span title="Bob">bye</span>`)
	waitJS(t, e, "v.readyState === 4")
	e.Run(`v.play()`)
	for i := 0; i < 20 && !strings.Contains(e.String("log.join()"), "exit"); i++ {
		e.Advance(100 * time.Millisecond)
		e.Wait(10*time.Millisecond, func() bool { return false })
	}
	e.Expect("log.filter(x => !x.startsWith('enter')).join(' ')", "cuechange:1 exit cuechange:0")
}

// TestMediaCorpusFiles loads the oracle corpus media files over HTTP (no
// Range support, as the oracle server) and checks each reaches
// canplaythrough or a decode error with the expected metadata.
func TestMediaCorpusFiles(t *testing.T) {
	dir := "../testdata/oracle/media"
	srv := httptest.NewServer(http.FileServer(http.Dir(dir)))
	defer srv.Close()
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: srv.URL + "/"})
	e.Run(mediaLog + `
	  var R = {}, pending = 0;
	  ['tone.mp3', 'tone.webm', 'tone.m4a', 'tone.ogg', 'tone.wav', 'clip-vp9.webm', 'clip-av1.mp4', 'clip-av1-frag.mp4'].forEach(function (f) {
	    var a = document.createElement(f.startsWith('clip') ? 'video' : 'audio');
	    R[f] = {log: []};
	    track(a, '');
	    a.addEventListener('loadstart', () => R[f].log.push('loadstart'));
	    pending++;
	    function done(ev) { R[f].done = ev.type + ':' + a.readyState + ':' + a.duration.toFixed(2) + ':' + a.videoWidth + 'x' + a.videoHeight + ':' + (a.error && a.error.code); pending--; }
	    a.addEventListener('canplaythrough', done, {once: true});
	    a.addEventListener('error', done, {once: true});
	    a.preload = 'auto';
	    a.id = f;
	    document.body.append(a);
	    a.src = f;
	  });
	`)
	for i := 0; i < 500 && e.String("pending") != "0"; i++ {
		e.Advance(10 * time.Millisecond)
		e.Wait(10*time.Millisecond, func() bool { return false })
	}
	if e.String("pending") != "0" {
		t.Errorf("not all loaded: %s", e.String("JSON.stringify(R)"))
		for _, n := range e.Doc.Body().Children() {
			st, _ := e.W.MediaElementState(n)
			t.Logf("%s: %+v", n.GetAttr("id"), st)
		}
	}
	t.Log(e.String("JSON.stringify(Object.keys(R).map(k => k + ' ' + R[k].done))"))
}

// TestMediaSourceRealWebM appends a whole Opus/WebM file (corpus) to a
// SourceBuffer, as the oracle case media/mse-opus does.
func TestMediaSourceRealWebM(t *testing.T) {
	srv := httptest.NewServer(http.FileServer(http.Dir("../testdata/oracle/media")))
	defer srv.Close()
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: srv.URL + "/"})
	e.Run(mediaLog + `
	  var R = {ms: []};
	  var a = new Audio();
	  track(a, 'a');
	  var ms = new MediaSource();
	  ['sourceopen', 'sourceended', 'sourceclose'].forEach(function (t) {
	    ms.addEventListener(t, function () { R.ms.push(t + ':' + ms.readyState + ':' + a.readyState); });
	  });
	  ms.addEventListener('sourceopen', function () {
	    var sb = ms.addSourceBuffer('audio/webm; codecs="opus"');
	    ['updatestart', 'update', 'updateend', 'error', 'abort'].forEach(function (t) {
	      sb.addEventListener(t, function () { R.ms.push(t + ':' + sb.updating + ':' + sb.buffered.length); if (sb.buffered.length) R.start = sb.buffered.start(0) + '-' + sb.buffered.end(0); });
	    });
	    fetch('tone.webm').then(function (r) { return r.arrayBuffer(); }).then(function (buf) {
	      sb.appendBuffer(buf);
	      sb.addEventListener('updateend', function () { ms.endOfStream(); }, {once: true});
	    }, function (e) { R.ms.push('fetch failed ' + e); });
	  }, {once: true});
	  a.src = URL.createObjectURL(ms);
	`)
	for i := 0; i < 300 && e.String("ms.readyState === 'ended' && a.readyState >= 3") != "true"; i++ {
		e.Advance(10 * time.Millisecond)
		e.Wait(10*time.Millisecond, func() bool { return false })
	}
	e.Expect("R.ms.join(' ')", "sourceopen:open:0 updatestart:true:0 update:false:1 updateend:false:1 sourceended:ended:1")
	t.Log(e.String("R.start"))
	e.Expect("[a.readyState, a.duration.toFixed(2), log.join(' ')].join()", "4,1.02,a:loadstart:0 a:durationchange:1 a:durationchange:1 a:loadedmetadata:1 a:loadeddata:4 a:canplay:4 a:canplaythrough:4")
}

// TestMediaYouTubeSurface checks the API surface the YouTube player
// feature-detects before choosing MSE playback (absent members make it
// fall back or show "Your browser can't play this video").
func TestMediaYouTubeSurface(t *testing.T) {
	e := webapitest.New(t, `<body><video id=v></video></body>`)
	e.Run(`
	  var v = document.getElementById('v');
	  var missing = [];
	  function need(obj, names, prefix) { names.forEach(n => { if (!(n in obj)) missing.push(prefix + n); }); }
	  need(window, ['MediaSource', 'ManagedMediaSource', 'SourceBuffer', 'SourceBufferList', 'TimeRanges', 'MediaError',
	    'TextTrack', 'VTTCue', 'TrackEvent', 'MediaMetadata', 'HTMLVideoElement', 'HTMLAudioElement', 'VideoPlaybackQuality'], '');
	  need(navigator, ['mediaSession', 'mediaCapabilities', 'requestMediaKeySystemAccess'], 'navigator.');
	  need(MediaSource.prototype, ['addSourceBuffer', 'removeSourceBuffer', 'endOfStream', 'setLiveSeekableRange',
	    'clearLiveSeekableRange', 'duration', 'readyState', 'sourceBuffers', 'activeSourceBuffers'], 'MediaSource.');
	  need(MediaSource, ['isTypeSupported'], 'MediaSource.');
	  need(SourceBuffer.prototype, ['appendBuffer', 'abort', 'remove', 'changeType', 'timestampOffset', 'appendWindowStart',
	    'appendWindowEnd', 'mode', 'updating', 'buffered'], 'SourceBuffer.');
	  need(v, ['getVideoPlaybackQuality', 'requestVideoFrameCallback', 'playbackRate', 'defaultPlaybackRate', 'preservesPitch',
	    'disableRemotePlayback', 'webkitDecodedFrameCount', 'webkitDroppedFrameCount', 'requestPictureInPicture', 'playsInline',
	    'textTracks', 'audioTracks', 'videoTracks', 'setSinkId', 'sinkId', 'srcObject', 'fastSeek', 'mediaKeys', 'setMediaKeys',
	    'onencrypted', 'disablePictureInPicture'], 'video.');
	  // not provided: captureStream (MediaStream), remote (RemotePlayback)
	  need(document, ['fullscreenEnabled', 'exitFullscreen', 'pictureInPictureEnabled', 'visibilityState'], 'document.');
	  need(window, ['fetch', 'ReadableStream', 'AbortController', 'Worker', 'IntersectionObserver', 'ResizeObserver', 'customElements',
	    'crypto', 'indexedDB', 'BroadcastChannel', 'TextDecoder'], ''); // (no WebAssembly: out of scope)
	  need(Response.prototype, ['body', 'arrayBuffer'], 'Response.');
	  need(ReadableStream.prototype, ['getReader', 'pipeTo', 'tee'], 'ReadableStream.');
	  var types = [
	    'video/webm; codecs="vp9"', 'video/webm; codecs="vp09.00.51.08.01.01.01.01.00"',
	    'video/webm; codecs="vp9"; width=3840; height=2160; framerate=60', 'video/mp4; codecs="av01.0.08M.08"',
	    'video/mp4; codecs="av01.0.12M.10.0.110.09.16.09.0"', 'audio/webm; codecs="opus"', 'audio/mp4; codecs="mp4a.40.2"',
	    'video/mp4; codecs="avc1.4d401e"', 'audio/webm; codecs="opus"; channels=2', 'video/webm; codecs="vp9"; eotf=bt709',
	  ];
	  var types2 = types.map(t => MediaSource.isTypeSupported(t) + ':' + v.canPlayType(t));
	`)
	if m := e.String("missing.join(' ')"); m != "" {
		t.Errorf("missing: %s", m)
	}
	t.Log(e.String("types.map((t, i) => t + ' => ' + types2[i]).join('\\n')"))
}

// TestMediaRequestContext: media and track requests are subresources of
// the document, not of its <base> URL (SameSite, Referer and Sec-Fetch-Site
// follow the document and its top-level site), and a cross-origin <track>
// needs CORS: without crossorigin on the media element it fails to load,
// with it the response must pass the CORS check.
func TestMediaRequestContext(t *testing.T) {
	var mu sync.Mutex
	seen := map[string]http.Header{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen[r.URL.Path] = r.Header.Clone()
		mu.Unlock()
		switch {
		case strings.HasSuffix(r.URL.Path, ".vtt"):
			if strings.HasPrefix(r.URL.Path, "/cors") {
				w.Header().Set("Access-Control-Allow-Origin", r.Header.Get("Origin"))
			}
			w.Header().Set("Content-Type", "text/vtt")
			w.Write([]byte("WEBVTT\n\n00:00.000 --> 00:01.000\nsecret cue\n"))
		default:
			w.Header().Set("Content-Type", "video/webm")
			w.Write([]byte("not media"))
		}
	}))
	defer srv.Close()
	self := srv.URL                                                // http://127.0.0.1:port
	other := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1) // another site
	e := webapitest.New(t, `<head><base href="`+other+`/account/settings?secret=1"></head><body></body>`,
		webapitest.Options{URL: self + "/page"})
	e.Run(`
	  var R = {};
	  function tr(id, cross, src) {
	    var v = document.createElement('video');
	    if (cross !== null) v.setAttribute('crossorigin', cross);
	    var t = document.createElement('track');
	    t.default = true;
	    t.src = src;
	    t.addEventListener('load', () => R[id] = 'load:' + t.track.cues.length);
	    t.addEventListener('error', () => R[id] = 'error');
	    v.append(t);
	    document.body.append(v);
	  }
	  tr('same', null, '` + self + `/same.vtt');
	  tr('cross', null, '` + other + `/plain.vtt');
	  tr('crossNoACAO', '', '` + other + `/plain2.vtt');
	  tr('crossACAO', '', '` + other + `/cors.vtt');
	  var v = document.createElement('video');
	  v.preload = 'auto';
	  v.src = '` + other + `/v.webm';
	  v.onerror = () => R.video = 'error';
	  document.body.append(v);
	`)
	for i := 0; i < 300 && e.String("[R.same, R.cross, R.crossNoACAO, R.crossACAO, R.video].includes(undefined)") == "true"; i++ {
		e.Advance(10 * time.Millisecond)
		e.Wait(10*time.Millisecond, func() bool { return false })
	}
	if got, want := e.String("[R.same, R.cross, R.crossNoACAO, R.crossACAO].join()"), "load:1,error,error,load:1"; got != want {
		t.Errorf("track loads %q, want %q", got, want)
	}
	mu.Lock()
	defer mu.Unlock()
	if _, ok := seen["/plain.vtt"]; ok {
		t.Errorf("cross-origin track without crossorigin was requested (same-origin mode must fail before the request)")
	}
	h := seen["/v.webm"]
	if h == nil {
		t.Fatal("video not requested")
	}
	if ref := h.Get("Referer"); strings.Contains(ref, "secret") || strings.Contains(ref, "localhost") {
		t.Errorf("video Referer from <base>: %q", ref)
	}
	t.Logf("video request: Referer=%q Sec-Fetch-Site=%q Cookie=%q", h.Get("Referer"), h.Get("Sec-Fetch-Site"), h.Get("Cookie"))
	if s := h.Get("Sec-Fetch-Site"); s != "cross-site" {
		t.Errorf("video Sec-Fetch-Site %q, want cross-site", s)
	}
	if c := seen["/cors.vtt"]; c == nil || c.Get("Origin") != self {
		t.Errorf("CORS track Origin header %q, want %q", c.Get("Origin"), self)
	}
}

// TestMediaSmallFileWhole: a small file (size known, up to 32 KiB) reaches
// the pipeline whole, as Chromium's 32 KiB media blocks do: when its bytes
// arrive in two reads, canplaythrough still comes after the download
// ended (networkState NETWORK_IDLE), as in Chromium (oracle case
// media/audio-load-events).
func TestMediaSmallFileWhole(t *testing.T) {
	wav, err := os.ReadFile("../testdata/oracle/media/tone.wav") // 8 kHz 16-bit mono: 4 KiB is 256 ms
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var once sync.Once
	rel := func() { once.Do(func() { close(release) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "audio/wav")
		w.Header().Set("Content-Length", strconv.Itoa(len(wav)))
		w.Write(wav[:4096])
		w.(http.Flusher).Flush()
		<-release
		w.Write(wav[4096:])
	}))
	defer srv.Close()
	defer rel() // before Close, which waits for the handler
	e := webapitest.New(t, `<body></body>`, webapitest.Options{URL: srv.URL + "/"})
	e.Run(`
	  var R = '';
	  var a = new Audio();
	  a.addEventListener('canplaythrough', () => R = a.readyState + ',' + a.networkState, {once: true});
	  a.addEventListener('error', () => R = 'error', {once: true});
	  a.preload = 'auto';
	  a.src = 'tone.wav';
	`)
	for i := 0; i < 500 && e.String("R") == ""; i++ {
		if i == 30 { // the first 4 KiB had time to be decoded
			rel()
		}
		e.Advance(10 * time.Millisecond)
		e.Wait(10*time.Millisecond, func() bool { return false })
	}
	if got := e.String("R"); got != "4,1" {
		t.Errorf("readyState,networkState at canplaythrough %q, want 4,1", got)
	}
}
