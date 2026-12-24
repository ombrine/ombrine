package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/webapi"
	"browser/webapi/webapitest"
)

func newWorkletEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><html><body></body></html>", webapitest.Options{URL: "https://example.test/"})
}

// waModule defines window.mod(src): a blob URL for a worklet module.
const waModule = `window.mod = src => URL.createObjectURL(new Blob([src], {type: 'text/javascript'}));`

// waitAsync runs an async expression (any env) and returns its string.
func waitAsync(t *testing.T, e *webapitest.Env, expr string) string {
	t.Helper()
	e.Run(`window.__r = undefined; (async () => { try { return String(await (` + expr + `)); } catch (e) { return 'throw ' + e.name + ': ' + e.message; } })().then(v => window.__r = v);`)
	if !e.WaitJS(10*time.Second, `window.__r !== undefined`) {
		t.Fatalf("timeout: %s", expr)
	}
	return e.String(`window.__r`)
}

func TestAudioWorkletInterfaces(t *testing.T) {
	e := newWorkletEnv(t)
	e.Run(waModule)
	check(t, e,
		`[typeof AudioWorklet, typeof Worklet, typeof AudioWorkletNode, typeof AudioParamMap, typeof AudioWorkletProcessor, typeof registerProcessor].join()`,
		"function,function,function,function,undefined,undefined",
		`var ctx = new OfflineAudioContext(1, 512, 12800); var aw = ctx.audioWorklet;
		 [aw instanceof AudioWorklet, aw instanceof Worklet, aw === ctx.audioWorklet, aw.port instanceof MessagePort, typeof aw.addModule].join()`,
		"true,true,true,true,function",
		`Object.getPrototypeOf(AudioWorkletNode.prototype) === AudioNode.prototype`, "true",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'nope'))`, "InvalidStateError",
	)
	src := `
		registerProcessor('gain', class extends AudioWorkletProcessor {
			static get parameterDescriptors() { return [{name: 'gain', defaultValue: 0.5, minValue: 0, maxValue: 4}, {name: 'k', automationRate: 'k-rate'}]; }
			constructor(o) { super(); this.o = o; this.port.onmessage = e => this.port.postMessage(['echo', e.data, JSON.stringify(this.o)]); }
			process(inputs, outputs, params) {
				const g = params.gain, inp = inputs[0], out = outputs[0];
				for (let c = 0; c < out.length; c++)
					for (let i = 0; i < 128; i++) out[c][i] = (inp[c] ? inp[c][i] : 0) * (g.length > 1 ? g[i] : g[0]);
				return true;
			}
		});
		const errs = [];
		const tryReg = (n, f) => { try { registerProcessor(n, f); errs.push('none'); } catch (e) { errs.push(e.name); } };
		tryReg('', class extends AudioWorkletProcessor {});
		tryReg('gain', class extends AudioWorkletProcessor {});
		tryReg('arrow', () => {});
		tryReg('obj', {});
		tryReg('dup', class { static get parameterDescriptors() { return [{name: 'a'}, {name: 'a'}]; } });
		tryReg('range', class { static get parameterDescriptors() { return [{name: 'a', defaultValue: 5, maxValue: 1}]; } });
		tryReg('noiter', class { static get parameterDescriptors() { return 3; } });
		tryReg('set', class extends AudioWorkletProcessor { static get parameterDescriptors() { return new Set([{name: 's'}]); } process() { return true; } });
		port.onmessage = e => port.postMessage({errs, frame: currentFrame, rate: sampleRate, time: currentTime, illegal: (() => { try { new AudioWorkletProcessor(); return 'none'; } catch (e) { return e.name; } })()});
	`
	e.Run(`window.src = ` + jsQuote(src))
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	got := waitAsync(t, e, `new Promise(r => { ctx.audioWorklet.port.onmessage = e => r(JSON.stringify(e.data)); ctx.audioWorklet.port.postMessage('hi'); })`)
	want := `{"errs":["NotSupportedError","NotSupportedError","TypeError","TypeError","NotSupportedError","InvalidStateError","TypeError","none"],"frame":0,"rate":12800,"time":0,"illegal":"TypeError"}`
	if got != want {
		t.Errorf("global scope:\n got %s\nwant %s", got, want)
	}
	check(t, e,
		`var n = new AudioWorkletNode(ctx, 'gain', {parameterData: {gain: 2}});
		 [n.numberOfInputs, n.numberOfOutputs, n.channelCount, n.parameters instanceof AudioParamMap, n.parameters.size, [...n.parameters.keys()].join('+'),
		  n.parameters.get('gain').value, n.parameters.get('gain').defaultValue, n.parameters.get('gain').maxValue, n.parameters.get('k').automationRate, n.port instanceof MessagePort].join()`,
		"1,1,2,true,2,gain+k,2,0.5,4,k-rate,true",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'gain', {numberOfInputs: 0, numberOfOutputs: 0}))`, "NotSupportedError",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'gain', {numberOfOutputs: 2, outputChannelCount: [1]}))`, "IndexSizeError",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'gain', {channelCount: 0}))`, "NotSupportedError",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'gain', {outputChannelCount: [0]}))`, "NotSupportedError",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'gain', {channelCountMode: 'bogus'}))`, "TypeError",
		waeCatch+`(() => new AudioWorkletNode(ctx, 'set'))`, "none",
		`class X extends AudioWorkletNode {}; new X(ctx, 'gain') instanceof X`, "true",
	)
	// Port round trip with the processor (structured clone both ways).
	got = waitAsync(t, e, `new Promise(r => { n.port.onmessage = e => r(JSON.stringify(e.data)); n.port.postMessage({a: [1, 2]}); })`)
	if got != `["echo",{"a":[1,2]},"{\"numberOfInputs\":1,\"numberOfOutputs\":1,\"parameterData\":{\"gain\":2}}"]` {
		t.Errorf("port echo: %s", got)
	}
	// Rendering: constant 1 through gain 2, then a ramp to 4.
	got = waitAsync(t, e, `(() => { const c = new ConstantSourceNode(ctx); c.connect(n); n.connect(ctx.destination); c.start();
		n.parameters.get('gain').setValueAtTime(2, 256 / 12800); n.parameters.get('gain').linearRampToValueAtTime(4, 384 / 12800);
		return ctx.startRendering().then(b => { const d = b.getChannelData(0); return [d[0], d[255], d[320] > 2 && d[320] < 4, d[400]].join(); }); })()`)
	if got != "2,2,true,4" {
		t.Errorf("render: %s", got)
	}
	noErrors(t, e)
}

// TestAudioWorkletProcessorError: a throwing process(), a non-callable
// process and a runaway loop all fire processorerror (an ErrorEvent) and
// silence the node; the runaway is stopped by the time budget.
func TestAudioWorkletProcessorError(t *testing.T) {
	defer webapi.SetWorkletCallBudgets(50*time.Millisecond, 200*time.Millisecond)()
	e := newWorkletEnv(t)
	e.Run(waModule)
	src := `
		registerProcessor('thrower', class extends AudioWorkletProcessor {
			process(i, o) { o[0][0].fill(1); if (currentFrame >= 256) throw new Error('boom'); return true; }
		});
		registerProcessor('nocall', class extends AudioWorkletProcessor { constructor() { super(); this.process = 7; } });
		registerProcessor('spin', class extends AudioWorkletProcessor { process() { for (;;) {} } });
		registerProcessor('badctor', class extends AudioWorkletProcessor { constructor() { super(); throw new TypeError('ctor'); } });
	`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new OfflineAudioContext(1, 1024, 12800);`)
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	got := waitAsync(t, e, `(() => {
		const out = window.out = [];
		const mk = name => { const n = new AudioWorkletNode(ctx, name); n.onprocessorerror = ev => out.push(name + ':' + (ev instanceof ErrorEvent) + ':' + ev.message); return n; };
		mk('thrower').connect(ctx.destination); mk('nocall'); mk('spin'); mk('badctor');
		return ctx.startRendering().then(b => { const d = b.getChannelData(0); return [d[128], d[255], d[256], d[1023]].join(); }); })()`)
	// (d[0] may be silent: when the runaway runs first in quantum 0 it
	// spends the quantum's worklet budget and the thrower is skipped)
	if got != "1,1,0,0" {
		t.Errorf("thrower output %s", got)
	}
	if !e.WaitJS(5*time.Second, `out.length >= 4`) {
		t.Fatalf("processorerror events: %s", e.String(`out.join('|')`))
	}
	got = e.String(`out.sort().join('|')`)
	for _, want := range []string{"badctor:true:", "ctor", "nocall:true:", "not callable", "spin:true:", "budget", "thrower:true:", "boom"} {
		if !strings.Contains(got, want) {
			t.Errorf("processor errors %q: missing %q", got, want)
		}
	}
}

// TestAudioWorkletKeepAlive: process() returning false keeps being called
// while an input is active and the microtask checkpoint runs once per
// quantum after all processors.
func TestAudioWorkletKeepAlive(t *testing.T) {
	e := newWorkletEnv(t)
	e.Run(waModule)
	src := `
		let calls = 0, micro = [];
		registerProcessor('once', class extends AudioWorkletProcessor {
			process(i) { calls++; Promise.resolve().then(() => micro.push(currentFrame)); return false; }
		});
		registerProcessor('report', class extends AudioWorkletProcessor {
			constructor() { super(); this.port.onmessage = () => this.port.postMessage({calls, micro: micro.length}); } process() { return true; }
		});
	`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new OfflineAudioContext(1, 1280, 12800);`)
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	got := waitAsync(t, e, `(() => {
		const c = new ConstantSourceNode(ctx); const a = new AudioWorkletNode(ctx, 'once'); c.connect(a); a.connect(ctx.destination);
		c.start(0); c.stop(512 / 12800);
		const rep = new AudioWorkletNode(ctx, 'report');
		return ctx.startRendering().then(() => new Promise(r => { rep.port.onmessage = e => r(JSON.stringify(e.data)); rep.port.postMessage(0); })); })()`)
	if got != `{"calls":4,"micro":4}` {
		t.Errorf("keep-alive: %s (want 4 calls: input active for 4 quanta)", got)
	}
	noErrors(t, e)
}

// TestOfflineSuspendBinding: OfflineAudioContext.suspend/resume.
func TestOfflineSuspendBinding(t *testing.T) {
	e := newWorkletEnv(t)
	got := waitAsync(t, e, `(() => {
		const ctx = new OfflineAudioContext(1, 1024, 12800), seen = [];
		ctx.suspend(256 / 12800).then(() => { seen.push(ctx.currentTime * 12800 + ':' + ctx.state); ctx.resume(); });
		const bad = [ctx.suspend(256 / 12800), ctx.suspend(2), ctx.suspend(-1)].map(p => p.then(() => 'ok', e => e.name));
		return Promise.all(bad).then(b => ctx.startRendering().then(() => seen.concat(b).join())); })()`)
	if got != "256:suspended,InvalidStateError,InvalidStateError,RangeError" {
		t.Errorf("suspend: %s", got)
	}
}

// TestAudioContextSinkId: setSinkId accepts the default device and
// renders silently with {type: "none"}; unknown ids fail.
func TestAudioContextSinkId(t *testing.T) {
	e, h := newCaptureEnv(t, `<audio id=a></audio>`)
	h.Activation = true
	got := await(t, e, `(async () => {
		const ctx = new AudioContext(), out = [ctx.sinkId === ''];
		let changes = 0; ctx.onsinkchange = () => changes++;
		out.push(await ctx.setSinkId('nope').then(() => 'ok', e => e.name));
		await ctx.setSinkId('id-fake-speaker-0'); out.push(ctx.sinkId);
		await ctx.setSinkId({type: 'none'}); out.push(ctx.sinkId.type);
		await ctx.setSinkId(''); out.push(JSON.stringify(ctx.sinkId));
		const a = document.getElementById('a');
		out.push(await a.setSinkId('nope').then(() => 'ok', e => e.name));
		await a.setSinkId('id-fake-speaker-0'); out.push(a.sinkId);
		await new Promise(r => setTimeout(r, 0));
		out.push(changes);
		return out.join(); })()`)
	if got != `true,NotFoundError,id-fake-speaker-0,none,"",NotFoundError,id-fake-speaker-0,3` {
		t.Errorf("sinkId: %s", got)
	}
}

// TestAudioWorkletMicDemo is the demo: microphone -> bitcrusher/gain
// AudioWorkletNode -> MediaStreamAudioDestinationNode, whose track feeds
// a second context's analyser; a meter processor posts the mic level.
func TestAudioWorkletMicDemo(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(waModule)
	e.Run(`window.__streams = [];`)
	if got := await(t, e, `navigator.mediaDevices.getUserMedia({audio: true}).then(s => { __streams.push(s); window.s = s; return 'ok'; })`); got != "ok" {
		t.Fatalf("getUserMedia: %s", got)
	}
	h.Activation = true
	src := `
		registerProcessor('crusher', class extends AudioWorkletProcessor {
			static get parameterDescriptors() { return [{name: 'bits', defaultValue: 4, minValue: 1, maxValue: 16, automationRate: 'k-rate'}, {name: 'gain', defaultValue: 1}]; }
			process([input], [output], {bits, gain}) {
				const step = Math.pow(0.5, bits[0]);
				for (let c = 0; c < output.length; c++) {
					const x = input[c] || input[0], y = output[c];
					if (!x) continue;
					for (let i = 0; i < y.length; i++) y[i] = step * Math.round(x[i] / step) * (gain.length > 1 ? gain[i] : gain[0]);
				}
				return true;
			}
		});
		registerProcessor('meter', class extends AudioWorkletProcessor {
			constructor() { super(); this.n = 0; this.sum = 0; }
			process([input]) {
				const x = input[0];
				if (x) for (let i = 0; i < x.length; i++) this.sum += x[i] * x[i];
				if (++this.n % 40 === 0) { this.port.postMessage(Math.sqrt(this.sum / (40 * 128))); this.sum = 0; }
				return true;
			}
		});
	`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new AudioContext();`)
	if got := await(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	e.Run(`
		const mic = ctx.createMediaStreamSource(s);
		window.crush = new AudioWorkletNode(ctx, 'crusher', {parameterData: {gain: 2}});
		window.meter = new AudioWorkletNode(ctx, 'meter', {numberOfOutputs: 0});
		window.dest = ctx.createMediaStreamDestination();
		mic.connect(crush); mic.connect(meter); crush.connect(dest);
		window.levels = []; meter.port.onmessage = e => levels.push(e.data);
		window.ctx2 = new AudioContext(); window.an = ctx2.createAnalyser(); an.fftSize = 4096;
		ctx2.createMediaStreamSource(dest.stream).connect(an);
	`)
	if !e.WaitJS(5*time.Second, `levels.length >= 3 && levels[levels.length - 1] > 0.01`) {
		t.Fatalf("meter levels: %s", e.String(`JSON.stringify(levels)`))
	}
	if !e.WaitJS(5*time.Second, `(`+rmsJS+`)(an) > 0.01`) {
		t.Fatalf("no audio through the worklet and the stream destination: rms %s", e.String(`(`+rmsJS+`)(an)`))
	}
	// 4-bit quantisation: every sample is a multiple of 2/16 (gain 2).
	check(t, e, `(() => { const d = new Float32Array(an.fftSize); an.getFloatTimeDomainData(d);
		return d.every(v => Math.abs(v * 8 - Math.round(v * 8)) < 1e-4); })()`, "true")
	noErrors(t, e)
}


// TestAudioWorkletRealtimeRunaway: a runaway process() in a real-time
// context is stopped by the watchdog; the context keeps rendering.
func TestAudioWorkletRealtimeRunaway(t *testing.T) {
	e, h := newCaptureEnv(t, ``)
	e.Run(waModule)
	h.Activation = true
	e.Run(`window.src = ` + jsQuote(`registerProcessor('spin', class extends AudioWorkletProcessor { process() { for (;;) {} } });`) + `; window.ctx = new AudioContext();`)
	if got := await(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	e.Run(`window.errs = []; new AudioWorkletNode(ctx, 'spin').onprocessorerror = ev => errs.push(ev.message); window.t0 = ctx.currentTime;`)
	if !e.WaitJS(5*time.Second, `errs.length === 1 && ctx.currentTime > t0 + 0.2`) {
		t.Fatalf("errors %s, currentTime %s -> %s", e.String(`JSON.stringify(errs)`), e.String(`t0`), e.String(`ctx.currentTime`))
	}
	if got := e.String(`errs[0]`); !strings.Contains(got, "budget") {
		t.Errorf("message %q", got)
	}
}

// TestAudioWorkletWasm: the worklet realm has WebAssembly (no streaming
// functions, as in Chromium); a Wasm infinite loop in process() is
// stopped by the watchdog.
func TestAudioWorkletWasm(t *testing.T) {
	defer webapi.SetWorkletCallBudgets(50*time.Millisecond, 200*time.Millisecond)()
	e := newWorkletEnv(t)
	e.Run(waModule)
	// (module (func (export "spin") (loop (br 0))))
	src := `
		const bytes = new Uint8Array([0,97,115,109,1,0,0,0,1,4,1,96,0,0,3,2,1,0,7,8,1,4,115,112,105,110,0,0,10,9,1,7,0,3,64,12,0,11,11]);
		const inst = new WebAssembly.Instance(new WebAssembly.Module(bytes));
		registerProcessor('wspin', class extends AudioWorkletProcessor { process() { inst.exports.spin(); return true; } });
		port.onmessage = () => port.postMessage([typeof WebAssembly, typeof WebAssembly.compile, typeof WebAssembly.compileStreaming, typeof WebAssembly.instantiateStreaming].join());
	`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new OfflineAudioContext(1, 512, 12800);`)
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	if got := waitAsync(t, e, `new Promise(r => { ctx.audioWorklet.port.onmessage = e => r(e.data); ctx.audioWorklet.port.postMessage(0); })`); got != "object,function,undefined,undefined" {
		t.Errorf("WebAssembly in the worklet: %s", got)
	}
	e.Run(`window.errs = []; new AudioWorkletNode(ctx, 'wspin').onprocessorerror = ev => errs.push(ev.message);`)
	if got := waitAsync(t, e, `ctx.startRendering().then(() => 'done')`); got != "done" {
		t.Fatalf("render: %s", got)
	}
	if !e.WaitJS(5*time.Second, `errs.length === 1`) || !strings.Contains(e.String(`errs[0]`), "budget") {
		t.Errorf("wasm runaway: %s", e.String(`JSON.stringify(errs)`))
	}
}

// TestAudioWorkletRunawayMicrotasks: promise jobs that never end, queued
// by process(), stop the realm at the first quantum (one processorerror)
// instead of spending the render budget on every quantum.
func TestAudioWorkletRunawayMicrotasks(t *testing.T) {
	defer webapi.SetWorkletCallBudgets(40*time.Millisecond, 100*time.Millisecond)()
	e := newWorkletEnv(t)
	e.Run(waModule)
	src := `function spin() { Promise.resolve().then(spin); }
		registerProcessor('micro', class extends AudioWorkletProcessor { process() { spin(); return true; } });`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new OfflineAudioContext(1, 128 * 16, 12800);`)
	if got := waitAsync(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	t0 := time.Now()
	e.Run(`window.errs = []; const n = new AudioWorkletNode(ctx, 'micro'); n.onprocessorerror = ev => errs.push(ev.message); n.connect(ctx.destination);`)
	if got := waitAsync(t, e, `ctx.startRendering().then(() => 'done')`); got != "done" {
		t.Fatalf("render: %s", got)
	}
	if d := time.Since(t0); d > 800*time.Millisecond {
		t.Errorf("16 quanta took %v: the runaway checkpoint was not stopped", d)
	}
	if !e.WaitJS(5*time.Second, `errs.length >= 1`) {
		t.Fatal("no processorerror")
	}
	if got := e.String(`errs.length + ' ' + errs[0]`); !strings.HasPrefix(got, "1 ") || !strings.Contains(got, "microtasks") {
		t.Errorf("processorerror: %s", got)
	}
}

// TestAudioWorkletSlowInBursts: a real-time processor that is slow every
// other quantum (each call within its budget) is stopped once it has
// fallen behind real time.
func TestAudioWorkletSlowInBursts(t *testing.T) {
	defer webapi.SetWorkletSlowSeconds(0.2)()
	e, h := newCaptureEnv(t, ``)
	e.Run(waModule)
	h.Activation = true
	src := `let q = 0;
		registerProcessor('alt', class extends AudioWorkletProcessor { process() {
			if (++q % 2) { const end = Date.now() + 10; while (Date.now() < end) {} }
			return true; } });`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new AudioContext();`)
	if got := await(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	e.Run(`window.errs = []; new AudioWorkletNode(ctx, 'alt').onprocessorerror = ev => errs.push(ev.message);`)
	if !e.WaitJS(10*time.Second, `errs.length === 1`) {
		t.Fatalf("not stopped: %s", e.String(`JSON.stringify(errs)`))
	}
	if got := e.String(`errs[0]`); !strings.Contains(got, "behind real time") {
		t.Errorf("message %q", got)
	}
}

// TestOfflineWorkletRealmsRecycled: sequential OfflineAudioContexts with
// worklets do not run out of realms (finished ones make room).
func TestOfflineWorkletRealmsRecycled(t *testing.T) {
	e := newWorkletEnv(t)
	e.Run(waModule)
	got := waitAsync(t, e, `(async () => {
		const url = mod("registerProcessor('p', class extends AudioWorkletProcessor { process() { return false; } });");
		for (let i = 0; i < 20; i++) {
			const ctx = new OfflineAudioContext(1, 128, 12800);
			try { await ctx.audioWorklet.addModule(url); } catch (err) { return 'failed at #' + (i + 1) + ': ' + err.name; }
			new AudioWorkletNode(ctx, 'p').connect(ctx.destination);
			await ctx.startRendering();
		}
		return 'ok'; })()`)
	if got != "ok" {
		t.Errorf("sequential offline worklets: %s", got)
	}
}

// TestAudioContextCloseInterruptsWorklet: close() stops a process() that
// holds the engine lock at once instead of waiting for its budget.
func TestAudioContextCloseInterruptsWorklet(t *testing.T) {
	defer webapi.SetWorkletCallBudgets(3*time.Second, 3*time.Second)()
	e, h := newCaptureEnv(t, ``)
	e.Run(waModule)
	h.Activation = true
	src := `registerProcessor('hang', class extends AudioWorkletProcessor { process() { port.postMessage('in'); for (;;) {} } });`
	e.Run(`window.src = ` + jsQuote(src) + `; window.ctx = new AudioContext();`)
	if got := await(t, e, `ctx.audioWorklet.addModule(mod(src)).then(() => 'ok')`); got != "ok" {
		t.Fatalf("addModule: %s", got)
	}
	e.Run(`window.inside = false; window.errs = 0; ctx.audioWorklet.port.onmessage = () => inside = true;
		const n = new AudioWorkletNode(ctx, 'hang'); n.onprocessorerror = () => errs++;`)
	if !e.WaitJS(5*time.Second, `inside`) {
		t.Fatal("process() not entered")
	}
	t0 := time.Now()
	e.Run(`ctx.close();`)
	if d := time.Since(t0); d > time.Second {
		t.Errorf("close() took %v", d)
	}
	e.Run(`window.waited = false; setTimeout(() => waited = true, 0);`)
	e.WaitJS(time.Second, `waited`)
	check(t, e, `errs + ' ' + ctx.state`, "0 closed")
}
