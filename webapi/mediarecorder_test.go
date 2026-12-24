package webapi_test

import (
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// awaitReal is await with the virtual clock following real time (the
// recorder works in real time).
func awaitReal(t *testing.T, e *webapitest.Env, expr string) string {
	t.Helper()
	e.Run(`window.__r = undefined; (async () => { try { return String(await (` + expr + `)); } catch (e) { return 'throw ' + e.name + ': ' + e.message; } })().then(v => window.__r = v);`)
	for deadline := time.Now().Add(15 * time.Second); time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
		e.Advance(5 * time.Millisecond)
		if e.String(`String(window.__r !== undefined)`) == "true" {
			return e.String(`window.__r`)
		}
	}
	t.Fatalf("timeout: %s", expr)
	return ""
}

// recCatch returns "name: message" of what f throws ("ok" or its value
// otherwise).
const recCatch = `(function(f){try{var v=f();return v===undefined?'ok':String(v)}catch(e){return e.name + ': ' + e.message}})`

// recLog is a helper recording a MediaRecorder's events as strings.
const recLog = `window.recLog = function(m) {
	var log = []; m.blobs = [];
	['start','stop','pause','resume','dataavailable','error'].forEach(function(t) {
		m.addEventListener(t, function(e) {
			var s = t + ':' + m.state;
			if (t == 'start') s += ':' + m.mimeType;
			if (t == 'dataavailable') { s += ':' + e.data.type + ':' + (e.data.size > 0) + ':' + (typeof e.timecode) + ':' + (e instanceof BlobEvent); m.blobs.push(e.data); }
			if (t == 'error') s += ':' + e.constructor.name + ':' + e.error.name + '/' + e.error.message;
			log.push(s);
		});
	});
	return log;
};
window.sleep = function(ms) { return new Promise(function(r) { setTimeout(r, ms); }); };`

func TestMediaRecorderInterface(t *testing.T) {
	e, _ := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true, video: true}).then(s => { __streams.push(s); window.s = s; window.as = new MediaStream(s.getAudioTracks()); return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	// Answers recorded from Chromium 156.
	check(t, e,
		`Object.getOwnPropertyNames(MediaRecorder.prototype).sort().join()`,
		"audioBitrateMode,audioBitsPerSecond,constructor,mimeType,ondataavailable,onerror,onpause,onresume,onstart,onstop,pause,requestData,resume,start,state,stop,stream,videoBitsPerSecond",
		`Object.getPrototypeOf(MediaRecorder.prototype) === EventTarget.prototype && MediaRecorder.length === 1 && String(new MediaRecorder(s)) === '[object MediaRecorder]'`, "true",
		recCatch+`(() => new MediaRecorder())`, "TypeError: Failed to construct 'MediaRecorder': 1 argument required, but only 0 present.",
		recCatch+`(() => new MediaRecorder(null))`, "TypeError: Failed to construct 'MediaRecorder': parameter 1 is not of type 'MediaStream'.",
		recCatch+`(() => new MediaRecorder(s, 5))`, "TypeError: Failed to construct 'MediaRecorder': The provided value is not of type 'MediaRecorderOptions'.",
		recCatch+`(() => new MediaRecorder(s, {audioBitrateMode: 'foo'}))`, "TypeError: Failed to construct 'MediaRecorder': Failed to read the 'audioBitrateMode' property from 'MediaRecorderOptions': The provided value 'foo' is not a valid enum value of type BitrateMode.",
		recCatch+`(() => new MediaRecorder(s, {videoKeyFrameIntervalDuration: 1000, videoKeyFrameIntervalCount: 30}))`, "NotSupportedError: Failed to construct 'MediaRecorder': Both videoKeyFrameIntervalDuration and videoKeyFrameIntervalCount can't be specified.",
		recCatch+`(() => new MediaRecorder(s, {mimeType: 'video/ogg'}))`, "NotSupportedError: Failed to construct 'MediaRecorder': Failed to initialize native MediaRecorder the type provided (video/ogg) is not supported.",
		`function d(o) { var m = new MediaRecorder(s, o); return [m.mimeType, m.state, m.videoBitsPerSecond, m.audioBitsPerSecond, m.audioBitrateMode, m.stream === s].join(); }
		 [d(), d({bitsPerSecond: 1000000}), d({bitsPerSecond: 1000}), d({bitsPerSecond: 1e12}), d({audioBitsPerSecond: 64000, videoBitsPerSecond: 500000}),
		  d({audioBitsPerSecond: 1e9, videoBitsPerSecond: 1e10}), d({audioBitsPerSecond: 64000, videoBitsPerSecond: 500000, bitsPerSecond: 3000000}),
		  d({audioBitsPerSecond: -1}), d({audioBitsPerSecond: NaN}), d({audioBitrateMode: 'constant'}), d({mimeType: ' video/webm'}), d({mimeType: 'VIDEO/WEBM;CODECS=VP8'})].join('|')`,
		",inactive,2500000,128000,variable,true|,inactive,900000,100000,variable,true|,inactive,75000,5000,variable,true|,inactive,2146973647,510000,variable,true|"+
			",inactive,500000,64000,variable,true|,inactive,1410065408,1000000000,variable,true|,inactive,2700000,300000,variable,true|"+
			",inactive,2500000,2147483647,variable,true|,inactive,2500000,0,variable,true|,inactive,2500000,128000,constant,true| video/webm,inactive,2500000,128000,variable,true|"+
			"VIDEO/WEBM;CODECS=VP8,inactive,2500000,128000,variable,true",
		`var m = new MediaRecorder(s); [`+recCatch+`(() => m.stop()), `+recCatch+`(() => m.pause()), `+recCatch+`(() => m.resume()), `+recCatch+`(() => m.requestData())].join('|')`,
		"ok|InvalidStateError: Failed to execute 'pause' on 'MediaRecorder': The MediaRecorder's state is 'inactive'.|InvalidStateError: Failed to execute 'resume' on 'MediaRecorder': The MediaRecorder's state is 'inactive'.|InvalidStateError: Failed to execute 'requestData' on 'MediaRecorder': The MediaRecorder's state is 'inactive'.",
		recCatch+`(() => new MediaRecorder(new MediaStream()).start())`, "NotSupportedError: Failed to execute 'start' on 'MediaRecorder': The MediaRecorder cannot start becausethere are no audio or video tracks available.",
		recCatch+`(() => new MediaRecorder(s, {mimeType: 'audio/webm'}).start())`, "NotSupportedError: Failed to execute 'start' on 'MediaRecorder': There was an error starting the MediaRecorder.",
		`var m2 = new MediaRecorder(as); m2.start(); var r = [m2.state, m2.mimeType, `+recCatch+`(() => m2.start())]; m2.pause(); r.push(m2.state, `+recCatch+`(() => m2.pause())); m2.resume(); r.push(m2.state); m2.stop(); r.push(m2.state); r.join('|')`,
		"recording||InvalidStateError: Failed to execute 'start' on 'MediaRecorder': The MediaRecorder's state is 'recording'.|paused|ok|recording|inactive",
		`var b = new BlobEvent('dataavailable', {data: new Blob(['x'])}); [b.type, b.data.size, b.timecode, b.bubbles, b.cancelable, Object.getOwnPropertyNames(BlobEvent.prototype).sort().join(' ')].join()`,
		"dataavailable,1,NaN,false,false,constructor data timecode",
		recCatch+`(() => new BlobEvent('x', {}))`, "TypeError: Failed to construct 'BlobEvent': Failed to read the 'data' property from 'BlobEventInit': Required member is undefined.",
		recCatch+`(() => new BlobEvent('x'))`, "TypeError: Failed to construct 'BlobEvent': 2 arguments required, but only 1 present.",
		`new BlobEvent('x', {data: new Blob([]), timecode: 12.5}).timecode`, "12.5",
		`[MediaRecorder.isTypeSupported(''), MediaRecorder.isTypeSupported('video/webm;codecs=vp8,opus'), MediaRecorder.isTypeSupported('audio/webm;codecs=opus'), MediaRecorder.isTypeSupported('audio/webm;codecs=pcm'), MediaRecorder.isTypeSupported('video/ogg'), MediaRecorder.isTypeSupported('audio/webm;codecs=vp8')].join()`,
		"true,true,true,true,false,false",
	)
	noErrors(t, e)
}

func TestMediaRecorderRecording(t *testing.T) {
	e, _ := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];` + recLog)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true, video: {width: 160, height: 120}}).then(s => { __streams.push(s); window.s = s; window.as = new MediaStream(s.getAudioTracks()); return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	// Chromium 156's event order for the same script.
	got := awaitReal(t, e, `(async function() {
		var m = new MediaRecorder(s); var log = recLog(m);
		m.start(); log.push('sync:' + m.state + ':' + m.mimeType);
		await sleep(400); m.requestData(); log.push('afterRD');
		await sleep(150); m.pause(); log.push('afterPause'); m.resume(); log.push('afterResume');
		await sleep(150); m.pause(); await sleep(50); m.stop(); log.push('afterStop:' + m.state);
		for (var i = 0; i < 100 && log[log.length-1].indexOf('stop:') != 0; i++) await sleep(20);
		var head = new Uint8Array(await m.blobs[0].arrayBuffer()).slice(0, 4).join();
		var all = new Uint8Array(await new Blob(m.blobs).arrayBuffer());
		return log.join('\n') + '\nhead:' + head + '\nsize>1000:' + (all.length > 1000);
	})()`)
	want := `sync:recording:
start:recording:video/webm;codecs=vp8,opus
afterRD
dataavailable:recording:video/webm;codecs=vp8,opus:true:number:true
afterPause
afterResume
pause:recording
resume:recording
pause:paused
afterStop:inactive
dataavailable:inactive:video/webm;codecs=vp8,opus:true:number:true
stop:inactive
head:26,69,223,163
size>1000:true`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// stop() right after start(), and pause/resume/pause/stop in one task
	got = awaitReal(t, e, `(async function() {
		var m = new MediaRecorder(as); var log = recLog(m);
		m.start(); m.stop(); log.push('sync:' + m.state);
		for (var i = 0; i < 100 && log.length < 4; i++) await sleep(20);
		var m2 = new MediaRecorder(as); var log2 = recLog(m2);
		m2.start(); m2.pause(); m2.resume(); m2.pause(); m2.stop();
		for (var i = 0; i < 100 && log2.length < 6; i++) await sleep(20);
		var m3 = new MediaRecorder(as); var log3 = recLog(m3);
		m3.start(); m3.requestData(); m3.requestData(); await sleep(100); m3.stop();
		for (var i = 0; i < 100 && log3.length < 5; i++) await sleep(20);
		return [log.join(' '), log2.join(' '), log3.join(' '), m3.blobs.map(b => b.size > 0).join()].join('\n');
	})()`)
	want = `sync:inactive start:inactive:audio/webm;codecs=opus dataavailable:inactive:audio/webm;codecs=opus:true:number:true stop:inactive
pause:inactive resume:inactive pause:inactive start:inactive:audio/webm;codecs=opus dataavailable:inactive:audio/webm;codecs=opus:true:number:true stop:inactive
start:recording:audio/webm;codecs=opus dataavailable:recording:audio/webm;codecs=opus:false:number:true dataavailable:recording:audio/webm;codecs=opus:false:number:true dataavailable:inactive:audio/webm;codecs=opus:true:number:true stop:inactive
false,false,true`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	// restart, timeslices, track removal, end of the tracks
	got = awaitReal(t, e, `(async function() {
		var m = new MediaRecorder(as); var log = recLog(m);
		m.start(); await sleep(150); m.stop(); m.start(); log.push('restart:' + m.state); await sleep(150); m.stop();
		for (var i = 0; i < 100 && log.length < 7; i++) await sleep(20);
		var m2 = new MediaRecorder(as); var n = 0; m2.ondataavailable = function() { n++; };
		m2.start(100); await sleep(700); m2.stop(); await sleep(200);
		var s2 = new MediaStream([s.getVideoTracks()[0].clone(), s.getAudioTracks()[0].clone()]);
		__streams.push(s2.clone()); // stopped at cleanup (live clones keep the device open)
		__streams.push(new MediaStream(s2.getTracks()));
		var m3 = new MediaRecorder(s2); var log3 = recLog(m3);
		m3.start(); await sleep(200); s2.removeTrack(s2.getAudioTracks()[0]); log3.push('removed:' + m3.state);
		for (var i = 0; i < 100 && log3.length < 5; i++) await sleep(20);
		var t1 = s.getVideoTracks()[0].clone(), t2 = s.getAudioTracks()[0].clone();
		var m4 = new MediaRecorder(new MediaStream([t1, t2])); var log4 = recLog(m4);
		m4.start(); await sleep(200); t1.stop(); await sleep(150); log4.push('mid:' + m4.state); t2.stop();
		for (var i = 0; i < 100 && log4.length < 4; i++) await sleep(20);
		return [log.join(' '), n >= 4 ? 'slices' : 'slices:' + n, log3.join(' '), log4.join(' ')].join('\n');
	})()`)
	want = `start:recording:audio/webm;codecs=opus restart:recording dataavailable:recording:audio/webm;codecs=opus:true:number:true stop:recording start:recording:audio/webm;codecs=opus dataavailable:inactive:audio/webm;codecs=opus:true:number:true stop:inactive
slices
start:recording:video/webm;codecs=vp8,opus removed:recording error:inactive:ErrorEvent:InvalidModificationError/Tracks in MediaStream were removed. dataavailable:inactive:video/webm;codecs=vp8,opus:true:number:true stop:inactive
start:recording:video/webm;codecs=vp8,opus mid:recording dataavailable:inactive:video/webm;codecs=vp8,opus:true:number:true stop:inactive`
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	noErrors(t, e)
}
