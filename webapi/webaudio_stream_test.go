package webapi_test

import (
	"strconv"
	"strings"
	"testing"
	"time"
)

// waStreamCatch returns "name: message" of what f throws.
const waStreamCatch = `(function(f){try{f();return 'none'}catch(e){return e.name + ': ' + e.message}})`

// peakJS evaluates to the analyser's peak frequency (Hz) and its level
// (dB) as "hz,db".
const peakJS = `(an => { const f = new Float32Array(an.frequencyBinCount); an.getFloatFrequencyData(f);
	let best = 1; for (let i = 1; i < f.length; i++) if (f[i] > f[best]) best = i;
	return (best * an.context.sampleRate / an.fftSize) + ',' + f[best]; })`

// rmsJS evaluates to the RMS of the analyser's current time-domain window.
const rmsJS = `(an => { const d = new Float32Array(an.fftSize); an.getFloatTimeDomainData(d);
	let s = 0; for (const v of d) s += v * v; return Math.sqrt(s / d.length); })`

func TestMediaStreamAudioNodesInterfaces(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true, video: true}).then(s => { __streams.push(s); window.s = s; return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	h.Activation = true
	check(t, e,
		`[typeof MediaStreamAudioSourceNode, typeof MediaStreamAudioDestinationNode, typeof AudioContext.prototype.createMediaStreamSource, typeof AudioContext.prototype.createMediaStreamDestination].join()`,
		"function,function,function,function",
		`Object.getPrototypeOf(MediaStreamAudioSourceNode.prototype) === AudioNode.prototype && Object.getPrototypeOf(MediaStreamAudioDestinationNode.prototype) === AudioNode.prototype`, "true",
		`[MediaStreamAudioSourceNode.length, MediaStreamAudioDestinationNode.length].join()`, "2,1",
		`'createMediaStreamSource' in BaseAudioContext.prototype || 'createMediaStreamSource' in OfflineAudioContext.prototype`, "false",
		`var ctx = new AudioContext(); var src = ctx.createMediaStreamSource(s);
		 [src instanceof MediaStreamAudioSourceNode, src.numberOfInputs, src.numberOfOutputs, src.channelCount, src.channelCountMode, src.mediaStream === s, src.context === ctx].join()`,
		"true,0,1,2,max,true,true",
		`var dest = ctx.createMediaStreamDestination(); var dt = dest.stream.getAudioTracks()[0];
		 [dest instanceof MediaStreamAudioDestinationNode, dest.numberOfInputs, dest.numberOfOutputs, dest.channelCount, dest.channelCountMode, dest.stream.getTracks().length, dt.label, dt.kind, dt.readyState, dest.stream === dest.stream, dest.stream.active].join()`,
		"true,1,0,2,explicit,1,MediaStreamAudioDestinationNode,audio,live,true,true",
		`var ds = dt.getSettings(); [Object.keys(ds).join(' '), ds.channelCount, ds.latency, ds.sampleRate, ds.sampleSize, typeof ds.deviceId, ds.deviceId.length > 0].join()`,
		"channelCount deviceId latency sampleRate sampleSize,2,0.01,48000,16,string,true",
		`var g = ctx.createGain(); g.connect(dest) === dest`, "true",
		waStreamCatch+`(() => dest.connect(g))`, "IndexSizeError: Failed to execute 'connect' on 'AudioNode': output index (0) exceeds number of outputs (0).",
		`var d2 = new MediaStreamAudioDestinationNode(ctx, {channelCount: 1}); [d2.channelCount, d2.channelCountMode, d2.stream !== dest.stream].join()`, "1,explicit,true",
		`var n2 = new MediaStreamAudioSourceNode(ctx, {mediaStream: s}); [n2.mediaStream === s, n2.numberOfOutputs].join()`, "true,1",
		// Chromium's errors (recorded with fake devices).
		waStreamCatch+`(() => ctx.createMediaStreamSource(new MediaStream()))`,
		"InvalidStateError: Failed to execute 'createMediaStreamSource' on 'AudioContext': MediaStream has no audio track",
		waStreamCatch+`(() => ctx.createMediaStreamSource(new MediaStream(s.getVideoTracks())))`,
		"InvalidStateError: Failed to execute 'createMediaStreamSource' on 'AudioContext': MediaStream has no audio track",
		waStreamCatch+`(() => new MediaStreamAudioSourceNode(ctx, {}))`,
		"TypeError: Failed to construct 'MediaStreamAudioSourceNode': Failed to read the 'mediaStream' property from 'MediaStreamAudioSourceOptions': Required member is undefined.",
		waeCatch+`(() => new MediaStreamAudioSourceNode(ctx, {mediaStream: {}}))`, "TypeError",
		waeCatch+`(() => ctx.createMediaStreamSource({}))`, "TypeError",
		waeCatch+`(() => new MediaStreamAudioSourceNode(new OfflineAudioContext(1, 128, 48000), {mediaStream: s}))`, "TypeError",
		waeCatch+`(() => new MediaStreamAudioDestinationNode(new OfflineAudioContext(1, 128, 48000)))`, "TypeError",
		waeCatch+`(() => MediaStreamAudioSourceNode.prototype.mediaStream)`, "TypeError",
		// Stopping the destination's track ends it.
		`dt.stop(); [dt.readyState, dest.stream.active].join()`, "ended,false",
	)
	noErrors(t, e)
}

// TestMediaStreamAudioSourceTone is the design's acceptance test: a
// MediaStreamAudioSourceNode feeds an AnalyserNode the synthetic
// microphone's tone (440 Hz, with a 1 kHz burst in the first 50 ms of
// every second) at the right frequency; stopping the track silences it.
func TestMediaStreamAudioSourceTone(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true}).then(s => { __streams.push(s); window.s = s; return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	h.Activation = true
	e.Run(`window.ctx = new AudioContext(); window.an = ctx.createAnalyser(); an.fftSize = 4096;
		ctx.createMediaStreamSource(s).connect(an);`)
	if st := e.String(`ctx.state`); st != "running" {
		t.Fatalf("context state %s", st)
	}
	var last string
	ok := e.Wait(5*time.Second, func() bool {
		last = e.String(peakJS + `(an)`)
		hz, db := splitPair(last)
		return hz > 420 && hz < 460 && db > -40
	})
	if !ok {
		t.Fatalf("no 440 Hz peak from the microphone: last peak %s", last)
	}
	// Stopping the track: the node goes silent (the analyser's smoothing
	// does not matter for the time-domain window).
	e.Run(`s.getAudioTracks()[0].stop()`)
	if !e.Wait(2*time.Second, func() bool { return parseF(e.String(rmsJS+`(an)`)) < 1e-4 }) {
		t.Fatalf("still audio after stop: rms %s", e.String(rmsJS+`(an)`))
	}
	noErrors(t, e)
}

// TestMediaStreamAudioSourceSuspended checks that a context which does
// not consume (suspended) never blocks the capture goroutine: another
// context fed by the same track keeps receiving fresh audio well past the
// engine's 500 ms buffer.
func TestMediaStreamAudioSourceSuspended(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(`window.__streams = [];`)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true}).then(s => { __streams.push(s); window.s = s; return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	// A suspended context (no activation) first, so its sink comes first.
	e.Run(`window.idle = new AudioContext(); window.idleSrc = idle.createMediaStreamSource(s); idleSrc.connect(idle.createAnalyser());`)
	if st := e.String(`idle.state`); st != "suspended" {
		t.Fatalf("idle context state %s", st)
	}
	h.Activation = true
	e.Run(`window.ctx = new AudioContext(); window.an = ctx.createAnalyser(); an.fftSize = 2048;
		ctx.createMediaStreamSource(s).connect(an);`)
	start := time.Now()
	e.Wait(1500*time.Millisecond, func() bool { return false })
	// Sample a few windows over the next second: each must be fresh audio.
	for i := 0; i < 5; i++ {
		if rms := parseF(e.String(rmsJS + `(an)`)); rms < 0.05 {
			t.Fatalf("running context starved %v after start: rms %g", time.Since(start), rms)
		}
		e.Wait(200*time.Millisecond, func() bool { return false })
	}
	// Closing the running context and suspending nothing else: the idle
	// one still never blocks; stopping the track releases the device.
	e.Run(`ctx.close(); s.getTracks().forEach(t => t.stop());`)
	noErrors(t, e)
}

func splitPair(s string) (float64, float64) {
	a, b, _ := strings.Cut(s, ",")
	return parseF(a), parseF(b)
}

func parseF(s string) float64 {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return -1e9
	}
	return f
}
