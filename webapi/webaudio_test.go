package webapi_test

import (
	"fmt"
	"math"
	"strconv"
	"testing"
	"time"
)

const waeCatch = `(function(f){try{f();return 'none'}catch(e){return e.name}})`

func TestWebAudioInterfaces(t *testing.T) {
	e := newEnv(t, `<audio id=a></audio>`)
	check(t, e,
		`[typeof AudioContext, typeof OfflineAudioContext, typeof BaseAudioContext, typeof AudioNode, typeof AudioParam,
		  typeof GainNode, typeof OscillatorNode, typeof AudioBufferSourceNode, typeof AnalyserNode, typeof AudioBuffer,
		  typeof PeriodicWave, typeof MediaElementAudioSourceNode, typeof ConstantSourceNode].join()`,
		"function,function,function,function,function,function,function,function,function,function,function,function,function",
		`Object.getPrototypeOf(AudioContext.prototype) === BaseAudioContext.prototype && Object.getPrototypeOf(BaseAudioContext.prototype) === EventTarget.prototype`, "true",
		`Object.getPrototypeOf(OscillatorNode.prototype) === AudioScheduledSourceNode.prototype`, "true",
		waeCatch+`(() => new AudioNode())`, "TypeError",
		waeCatch+`(() => new BaseAudioContext())`, "TypeError",
		// Without user activation a context stays suspended (autoplay policy).
		`var ctx = new AudioContext(); ctx.state`, "suspended",
		`ctx.sampleRate`, "48000",
		`ctx.destination instanceof AudioDestinationNode && ctx.destination.maxChannelCount`, "2",
		`var g = ctx.createGain(); g instanceof GainNode && g.context === ctx && g.numberOfInputs + ',' + g.numberOfOutputs`, "1,1",
		`g.gain instanceof AudioParam && g.gain === g.gain && [g.gain.value, g.gain.defaultValue].join()`, "1,1",
		`g.gain.value = 0.5; g.gain.value`, "0.5",
		`g.gain.setValueAtTime(0, 0) === g.gain`, "true",
		waeCatch+`(() => g.gain.setValueAtTime(1, -1))`, "RangeError",
		waeCatch+`(() => g.gain.exponentialRampToValueAtTime(0, 1))`, "RangeError",
		waeCatch+`(() => g.gain.value = NaN)`, "TypeError",
		`g.connect(ctx.destination) === ctx.destination`, "true",
		waeCatch+`(() => g.connect(ctx.destination, 3))`, "IndexSizeError",
		waeCatch+`(() => g.disconnect(ctx.createGain()))`, "InvalidAccessError",
		waeCatch+`(() => g.connect(new OfflineAudioContext(1, 128, 8000).destination))`, "InvalidAccessError",
		`g.channelCountMode = 'bogus'; g.channelCountMode`, "max",
		`g.channelCount = 1; g.channelCount`, "1",
		waeCatch+`(() => { g.channelCount = 0 })`, "NotSupportedError",
		`var o = ctx.createOscillator(); [o.type, o.frequency.value, o.detune.value].join()`, "sine,440,0",
		`o.type = 'square'; o.type`, "square",
		waeCatch+`(() => { o.type = 'custom' })`, "InvalidStateError",
		waeCatch+`(() => { o.start(); o.start() })`, "InvalidStateError",
		`var b = ctx.createBuffer(2, 100, 22050); [b.numberOfChannels, b.length, b.sampleRate, b.duration.toFixed(5)].join()`, "2,100,22050,0.00454",
		`b.getChannelData(0) instanceof Float32Array && b.getChannelData(0) === b.getChannelData(0) && b.getChannelData(1).length`, "100",
		waeCatch+`(() => b.getChannelData(2))`, "IndexSizeError",
		waeCatch+`(() => ctx.createBuffer(0, 1, 8000))`, "NotSupportedError",
		`var src = new Float32Array([1, 2, 3]); b.copyToChannel(src, 1, 10); var dst = new Float32Array(3); b.copyFromChannel(dst, 1, 10); dst.join()`, "1,2,3",
		`new AudioBuffer({length: 5, sampleRate: 8000}).numberOfChannels`, "1",
		`var bs = new AudioBufferSourceNode(ctx, {buffer: b, loop: true, playbackRate: 2}); [bs.buffer === b, bs.loop, bs.playbackRate.value].join()`, "true,true,2",
		waeCatch+`(() => { bs.buffer = ctx.createBuffer(1, 1, 8000) })`, "InvalidStateError",
		`var an = ctx.createAnalyser(); [an.fftSize, an.frequencyBinCount, an.minDecibels, an.maxDecibels, an.smoothingTimeConstant].join()`, "2048,1024,-100,-30,0.8",
		waeCatch+`(() => { an.fftSize = 100 })`, "IndexSizeError",
		`var pw = ctx.createPeriodicWave(new Float32Array([0, 0]), new Float32Array([0, 1])); pw instanceof PeriodicWave`, "true",
		`o.setPeriodicWave(pw); o.type`, "custom",
		`var me = ctx.createMediaElementSource(document.getElementById('a')); me.mediaElement === document.getElementById('a')`, "true",
		waeCatch+`(() => ctx.createMediaElementSource(document.getElementById('a')))`, "InvalidStateError",
		`typeof ctx.createConvolver + ',' + typeof AudioWorkletNode`, "undefined,undefined",
		`var bq = ctx.createBiquadFilter(); [bq.type, bq.frequency.value, bq.Q.value, bq.gain.value].join()`, "lowpass,350,1,0",
		`bq.type = 'notch'; bq.type = 'bogus'; bq.type`, "notch",
		`var fr = new Float32Array([350, -5]), mg = new Float32Array(2), ph = new Float32Array(2); bq.getFrequencyResponse(fr, mg, ph); [mg[0] < 1e-3, isNaN(mg[1])].join()`, "true,true",
		waeCatch+`(() => bq.getFrequencyResponse(fr, new Float32Array(1), ph))`, "InvalidAccessError",
		`var dl = new DelayNode(ctx, {maxDelayTime: 2, delayTime: 0.5}); [dl.delayTime.value, dl.delayTime.maxValue].join()`, "0.5,2",
		waeCatch+`(() => ctx.createDelay(200))`, "NotSupportedError",
		`var spn = ctx.createStereoPanner(); spn.pan.value + ',' + spn.channelCountMode`, "0,clamped-max",
		waeCatch+`(() => { spn.channelCountMode = 'max' })`, "NotSupportedError",
		`var spl = ctx.createChannelSplitter(4); [spl.numberOfOutputs, spl.channelCount, spl.channelInterpretation].join()`, "4,4,discrete",
		waeCatch+`(() => { spl.channelInterpretation = 'speakers' })`, "InvalidStateError",
		`new ChannelMergerNode(ctx, {numberOfInputs: 3}).numberOfInputs`, "3",
		`var wsn = ctx.createWaveShaper(); wsn.curve`, "null",
		`wsn.curve = new Float32Array([-1, 1]); wsn.curve instanceof Float32Array && wsn.curve.length`, "2",
		waeCatch+`(() => { wsn.curve = new Float32Array([0, 1]) })`, "InvalidStateError",
		`var dcn = ctx.createDynamicsCompressor(); [dcn.threshold.value, dcn.knee.value, dcn.ratio.value, dcn.reduction, dcn.attack.automationRate].join()`, "-24,30,12,0,k-rate",
	)
	noErrors(t, e)
}

func TestWebAudioOfflineFingerprint(t *testing.T) {
	// The classic audio fingerprint (oscillator rendered offline) plus a
	// gain ramp, the oncomplete event and the promise.
	e := newEnv(t, ``)
	e.Run(`
		var done = '', sum = 0, viaEvent = false;
		var oc = new OfflineAudioContext(1, 4410, 44100);
		var osc = oc.createOscillator();
		osc.type = 'triangle';
		osc.frequency.value = 1000;
		var g = new GainNode(oc, {gain: 0});
		g.gain.linearRampToValueAtTime(1, 0.1);
		osc.connect(g).connect(oc.destination);
		osc.start(0);
		var ended = false;
		osc.onended = function() { ended = true };
		osc.stop(0.05);
		oc.oncomplete = function(ev) { viaEvent = ev.renderedBuffer instanceof AudioBuffer && ev instanceof OfflineAudioCompletionEvent };
		oc.startRendering().then(function(buf) {
			var d = buf.getChannelData(0);
			for (var i = 0; i < d.length; i++) sum += Math.abs(d[i]);
			done = [buf.length, buf.sampleRate, d[2300] === 0, d[1000] !== 0, oc.state].join();
		});
	`)
	if !e.WaitJS(5*time.Second, `done !== ''`) {
		t.Fatal("startRendering did not resolve")
	}
	check(t, e,
		`done`, "4410,44100,true,true,closed",
		`viaEvent && ended`, "true",
		`sum > 100 && sum < 1200`, "true",
	)
	noErrors(t, e)
}

func TestWebAudioChromiumFingerprint(t *testing.T) {
	// The classic audio fingerprint and its fingerprintjs2 variant
	// (setValueAtTime, plus a 'reduction' entry that is not an
	// AudioParam). Chromium 156 renders 124.04347776696522 for both; the
	// wave tables differ from Chromium's by FFT rounding (about 1e-8).
	e := newEnv(t, ``)
	e.Run(`
		var sums = [];
		function fp(variant) {
			var oc = new OfflineAudioContext(1, 5000, 44100);
			var osc = oc.createOscillator();
			osc.type = 'triangle';
			var k = oc.createDynamicsCompressor();
			var vals = [['threshold', -50], ['knee', 40], ['ratio', 12], ['reduction', -20], ['attack', 0], ['release', 0.25]];
			if (variant === 'fp2') {
				osc.frequency.setValueAtTime(10000, oc.currentTime);
				vals.forEach(function(v) {
					if (k[v[0]] !== undefined && typeof k[v[0]].setValueAtTime === 'function') k[v[0]].setValueAtTime(v[1], oc.currentTime);
				});
			} else {
				osc.frequency.value = 10000;
				vals.forEach(function(v) { if (v[0] !== 'reduction') k[v[0]].value = v[1]; });
			}
			osc.connect(k);
			k.connect(oc.destination);
			osc.start(0);
			return oc.startRendering().then(function(buf) {
				var d = buf.getChannelData(0), s = 0;
				for (var i = 4500; i < d.length; i++) s += Math.abs(d[i]);
				return [variant, s, k.reduction];
			});
		}
		Promise.all([fp('classic'), fp('fp2')]).then(function(r) { sums = r; });
	`)
	if !e.WaitJS(10*time.Second, `sums.length === 2`) {
		t.Fatal("startRendering did not resolve")
	}
	const want = 124.04347776696522
	for i := 0; i < 2; i++ {
		got, _ := strconv.ParseFloat(e.String(fmt.Sprintf(`String(sums[%d][1])`, i)), 64)
		red, _ := strconv.ParseFloat(e.String(fmt.Sprintf(`String(sums[%d][2])`, i)), 64)
		t.Logf("%s: sum %.17g (Chromium %.17g), reduction %v", e.String(fmt.Sprintf(`sums[%d][0]`, i)), got, want, red)
		if math.Abs(got-want)/want > 1e-7 {
			t.Errorf("variant %d: sum %.17g, Chromium %.17g", i, got, want)
		}
		if math.Abs(red-(-20.538288116455078)) > 1e-4 {
			t.Errorf("variant %d: reduction %v, Chromium -20.538288", i, red)
		}
	}
	noErrors(t, e)
}

func TestWebAudioDecodeError(t *testing.T) {
	e := newEnv(t, ``)
	e.Run(`
		var res = '';
		var oc = new OfflineAudioContext(1, 128, 8000);
		oc.decodeAudioData(new Uint8Array([1, 2, 3, 4]).buffer, null, function(err) { res += 'cb:' + err.name + ';' })
		  .catch(function(err) { res += 'promise:' + err.name });
	`)
	if !e.WaitJS(5*time.Second, `res.indexOf('promise') >= 0`) {
		t.Fatal("decodeAudioData did not reject")
	}
	check(t, e, `res`, "cb:EncodingError;promise:EncodingError")
}
