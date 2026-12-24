package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// The expected values below were measured in Chromium 156 on a Linux
// desktop (no WebGPU adapter, no speech voices, no devices granted, the
// US keyboard layout, the on-device model not downloaded).

const chromeAPIsDoc = `<!doctype html><html><body><div id=t style="display:block;color:rgb(10,20,30);width:100px;margin-top:5px;opacity:0.5;font-family:Arial, sans-serif;position:relative;z-index:3;--foo: bar baz;line-height:20px">x</div></body></html>`

func chromeSecureEnv(t *testing.T) *webapitest.Env {
	return webapitest.New(t, chromeAPIsDoc, webapitest.Options{URL: "https://example.test/"})
}

// settle reads a promise's outcome into a global: "RES:<String(value)>"
// or "REJ:<constructor>|<name>|<message>".
const settleJS = `function settle(name, f) {
	var p; try { p = f(); } catch (e) { self[name] = 'THROW:' + e.constructor.name + '|' + e.name + '|' + e.message; return; }
	if (!(p instanceof Promise)) { self[name] = 'NOTPROMISE'; return; }
	p.then(function(v) { self[name] = 'RES:' + (Array.isArray(v) ? JSON.stringify(v) : String(v)); },
		function(e) { self[name] = 'REJ:' + e.constructor.name + '|' + e.name + '|' + e.message; });
}
function thrown(f) { try { f(); return 'no throw'; } catch (e) { return e.constructor.name + '|' + e.name + '|' + e.message; } }
0`

// illegal is the brand-check failure: Chromium's text is "Illegal
// invocation", in a "Failed to execute ..." context for promise
// operations; the context format belongs to the binding layer.
func illegal(t *testing.T, e *webapitest.Env, expr string) {
	t.Helper()
	got := e.String(expr)
	if !strings.HasPrefix(got, "REJ:TypeError|TypeError|") && !strings.HasPrefix(got, "TypeError|TypeError|") || !strings.HasSuffix(got, "Illegal invocation") {
		t.Errorf("%s: got %q, want an Illegal invocation TypeError", expr, got)
	}
}

func TestWebGPUNoAdapter(t *testing.T) {
	e := chromeSecureEnv(t)
	e.Eval(settleJS)
	check(t, e,
		`typeof navigator.gpu + ',' + (navigator.gpu === navigator.gpu) + ',' + String(navigator.gpu)`, "object,true,[object GPU]",
		`Object.getOwnPropertyNames(GPU.prototype).join()`, "wgslLanguageFeatures,getPreferredCanvasFormat,requestAdapter,constructor",
		`GPU.prototype.requestAdapter.length + ',' + GPU.length`, "0,0",
		`settle('ra', () => navigator.gpu.requestAdapter()); settle('raHP', () => navigator.gpu.requestAdapter({powerPreference: 'high-performance'})); settle('raFL', () => navigator.gpu.requestAdapter({featureLevel: 'bogus'})); 0`, "0",
		`ra + ' ' + raHP + ' ' + raFL`, "RES:null RES:null RES:null",
		`settle('bad', () => navigator.gpu.requestAdapter(5)); settle('badPP', () => navigator.gpu.requestAdapter({powerPreference: 'bogus'})); 0`, "0",
		`bad`, "REJ:TypeError|TypeError|Failed to execute 'requestAdapter' on 'GPU': The provided value is not of type 'GPURequestAdapterOptions'.",
		`badPP`, "REJ:TypeError|TypeError|Failed to execute 'requestAdapter' on 'GPU': Failed to read the 'powerPreference' property from 'GPURequestAdapterOptions': The provided value 'bogus' is not a valid enum value of type GPUPowerPreference.",
		`settle('wrong', () => GPU.prototype.requestAdapter.call({})); 0`, "0",
		`navigator.gpu.getPreferredCanvasFormat()`, "rgba8unorm",
		`var wf = navigator.gpu.wgslLanguageFeatures; [String(wf), wf === navigator.gpu.wgslLanguageFeatures, wf.size, wf.has('subgroup_id'), wf.has('nope')].join()`,
		"[object WGSLLanguageFeatures],true,13,true,false",
		`Array.from(wf).slice(0, 3).join() + '|' + [...wf.keys()].length + '|' + JSON.stringify([...wf.entries()][0])`,
		`packed_4x8_integer_dot_product,subgroup_uniformity,immediate_address_space|13|["packed_4x8_integer_dot_product","packed_4x8_integer_dot_product"]`,
		`WGSLLanguageFeatures.prototype[Symbol.iterator] === WGSLLanguageFeatures.prototype.values`, "true",
		`Object.getOwnPropertyNames(WGSLLanguageFeatures.prototype).join()`, "size,entries,forEach,has,keys,values,constructor",
		`thrown(() => new GPU())`, "TypeError|TypeError|Failed to construct 'GPU': Illegal constructor",
		`thrown(() => new GPUAdapter())`, "TypeError|TypeError|Failed to construct 'GPUAdapter': Illegal constructor",
		`Object.getOwnPropertyNames(GPUAdapter.prototype).join()`, "features,limits,info,requestDevice,constructor",
		`Object.getPrototypeOf(GPUDevice.prototype) === EventTarget.prototype`, "true",
		`typeof GPUBufferUsage + ',' + GPUBufferUsage.MAP_WRITE + ',' + GPUBufferUsage.QUERY_RESOLVE + ',' + String(GPUBufferUsage)`, "object,2,512,[object GPUBufferUsage]",
		`JSON.stringify(Object.getOwnPropertyDescriptor(GPUShaderStage, 'COMPUTE'))`, `{"value":4,"writable":false,"enumerable":true,"configurable":false}`,
	)
	illegal(t, e, `wrong`)
	illegal(t, e, `thrown(() => GPU.prototype.getPreferredCanvasFormat.call({}))`)

	// [SecureContext]
	e2 := webapitest.New(t, chromeAPIsDoc)
	check(t, e2, `typeof navigator.gpu + ',' + typeof GPU + ',' + typeof GPUBufferUsage`, "undefined,undefined,undefined")

	// dedicated workers have it too
	e.Run(`var wk = new Worker(URL.createObjectURL(new Blob(["navigator.gpu.requestAdapter().then(a => postMessage(String(a) + ',' + navigator.gpu.getPreferredCanvasFormat() + ',' + navigator.gpu.wgslLanguageFeatures.size + ',' + typeof GPUAdapter))"]))); var wmsg = ''; wk.onmessage = ev => { wmsg = ev.data };`)
	if !e.WaitJS(5*time.Second, `wmsg !== ''`) {
		t.Fatal("worker did not answer")
	}
	check(t, e, `wmsg`, "null,rgba8unorm,13,function")
}

func TestKeyboardMap(t *testing.T) {
	e := chromeSecureEnv(t)
	e.Eval(settleJS)
	check(t, e,
		`String(navigator.keyboard) + ',' + (navigator.keyboard === navigator.keyboard)`, "[object Keyboard],true",
		`Object.getOwnPropertyNames(Keyboard.prototype).join()`, "getLayoutMap,lock,unlock,constructor",
		`Object.getOwnPropertyNames(KeyboardLayoutMap.prototype).join()`, "size,entries,forEach,get,has,keys,values,constructor",
		`var m1; navigator.keyboard.getLayoutMap().then(m => m1 = m); 0`, "0",
		`[String(m1), m1.size, m1.get('KeyA'), m1.get('Nope'), m1.has('Quote'), m1.get('IntlBackslash')].join()`, "[object KeyboardLayoutMap],48,a,,true,<",
		`[...m1].slice(0, 4).map(e => e.join('=')).join(' ')`, "KeyK=k KeyG=g Digit2=2 Digit0=0",
		`KeyboardLayoutMap.prototype[Symbol.iterator] === KeyboardLayoutMap.prototype.entries`, "true",
		`var m2; navigator.keyboard.getLayoutMap().then(m => m2 = m); 0`, "0",
		`m1 === m2`, "false",
		`thrown(() => m1.get())`, "TypeError|TypeError|Failed to execute 'get' on 'KeyboardLayoutMap': 1 argument required, but only 0 present.",
		`settle('l0', () => navigator.keyboard.lock()); settle('l1', () => navigator.keyboard.lock(['KeyA', 'Escape'])); settle('l2', () => navigator.keyboard.lock(['Bogus'])); settle('l3', () => navigator.keyboard.lock('KeyA')); 0`, "0",
		`[l0, l1].join()`, "RES:undefined,RES:undefined",
		`l2`, "REJ:DOMException|InvalidAccessError|No valid key codes passed into lock().",
		`l3`, "REJ:TypeError|TypeError|Failed to execute 'lock' on 'Keyboard': The provided value cannot be converted to a sequence.",
		`String(navigator.keyboard.unlock())`, "undefined",
		`thrown(() => new Keyboard())`, "TypeError|TypeError|Failed to construct 'Keyboard': Illegal constructor",
		`settle('wrong', () => Keyboard.prototype.getLayoutMap.call({})); 0`, "0",
	)
	illegal(t, e, `wrong`)
	check(t, webapitest.New(t, chromeAPIsDoc), `typeof navigator.keyboard + ',' + typeof Keyboard`, "undefined,undefined")

	// a cross-origin frame: no keyboard-map feature, and not a primary
	// top-level browsing context
	_, c := chromeFramePair(t, "https://a.test/", "https://b.test/")
	c.Eval(settleJS)
	check(t, c,
		`settle('m', () => navigator.keyboard.getLayoutMap()); settle('l', () => navigator.keyboard.lock()); 0`, "0",
		`m`, "REJ:DOMException|SecurityError|getLayoutMap() must be called from a top-level browsing context or allowed by the permission policy.",
		`l`, "REJ:DOMException|InvalidStateError|Failed to execute 'lock' on 'Keyboard': lock() must be called from a primary top-level browsing context.",
	)
	_, c = chromeFramePair(t, "https://a.test/", "https://a.test/f")
	c.Eval(settleJS)
	check(t, c, `settle('m', () => navigator.keyboard.getLayoutMap().then(m => m.size)); 0`, "0", `m`, "RES:48")
	// delegated by the iframe's allow attribute (as Turnstile's widget
	// iframe does: allow="...; keyboard-map; ..."), or not
	for _, tc := range [][2]string{
		{"fullscreen; keyboard-map; gamepad", "RES:48"},
		{"keyboard-map https://b.test", "RES:48"},
		{"keyboard-map https://c.test", "REJ:DOMException|SecurityError|getLayoutMap() must be called from a top-level browsing context or allowed by the permission policy."},
		{"keyboard-map 'none'", "REJ:DOMException|SecurityError|getLayoutMap() must be called from a top-level browsing context or allowed by the permission policy."},
	} {
		p, c := chromeFramePair(t, "https://a.test/", "https://b.test/")
		el, _ := p.Host.Doc.QuerySelector("iframe")
		el.SetAttribute("allow", tc[0])
		c.Eval(settleJS)
		check(t, c, `settle('m', () => navigator.keyboard.getLayoutMap().then(m => m.size)); 0`, "0", `m`, tc[1])
	}
}

func TestBuiltinAINoModel(t *testing.T) {
	e := chromeSecureEnv(t)
	e.Eval(settleJS)
	check(t, e,
		`['Summarizer', 'Translator', 'LanguageDetector', 'LanguageModel', 'Writer', 'Rewriter'].map(n => typeof self[n]).join()`, "function,function,function,function,undefined,undefined",
		`Object.getOwnPropertyNames(Summarizer).join()`, "length,name,prototype,availability,create",
		`Summarizer.availability.length + ',' + Translator.availability.length + ',' + Translator.create.length`, "0,1,1",
		`Function.prototype.toString.call(Summarizer.availability)`, "function availability() { [native code] }",
		`thrown(() => new Summarizer.availability())`, "TypeError|TypeError|Summarizer.availability is not a constructor",
		`thrown(() => new Summarizer())`, "TypeError|TypeError|Failed to construct 'Summarizer': Illegal constructor",
		`Object.getPrototypeOf(LanguageModel.prototype) === EventTarget.prototype`, "true",
		`settle('s', () => Summarizer.availability()); settle('d', () => LanguageDetector.availability({})); settle('m', () => LanguageModel.availability(null)); settle('tr', () => Translator.availability({sourceLanguage: 'en', targetLanguage: 'fr'})); 0`, "0",
		`[s, d, m, tr].join()`, "RES:unavailable,RES:unavailable,RES:unavailable,RES:unavailable",
		`settle('t0', () => Translator.availability()); settle('t1', () => Translator.availability({sourceLanguage: 'en'})); settle('s5', () => Summarizer.availability(5)); settle('st', () => Summarizer.availability({type: 'bogus'})); settle('sl', () => Summarizer.availability({expectedInputLanguages: ['xx-bogus!!']})); 0`, "0",
		`t0`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'Translator': 1 argument required, but only 0 present.",
		`settle('tn', () => Translator.availability(null)); 0`, "0",
		`tn`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'Translator': The provided value is not of type 'TranslatorCreateCoreOptions'.",
		`t1`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'Translator': Failed to read the 'targetLanguage' property from 'TranslatorCreateCoreOptions': Required member is undefined.",
		`s5`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'Summarizer': The provided value is not of type 'SummarizerCreateCoreOptions'.",
		`st`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'Summarizer': Failed to read the 'type' property from 'SummarizerCreateCoreOptions': The provided value 'bogus' is not a valid enum value of type SummarizerType.",
		`sl`, "REJ:RangeError|RangeError|Failed to execute 'availability' on 'Summarizer': Invalid language tag: xx-bogus!!",
		`settle('lb', () => LanguageModel.availability({expectedInputs: [{type: 'bogus'}]})); 0`, "0",
		`lb`, "REJ:TypeError|TypeError|Failed to execute 'availability' on 'LanguageModel': Failed to read the 'expectedInputs' property from 'LanguageModelCreateCoreOptions': Failed to read the 'type' property from 'LanguageModelExpected': The provided value 'bogus' is not a valid enum value of type LanguageModelMessageType.",
		`settle('cs', () => Summarizer.create()); settle('ct', () => Translator.create({sourceLanguage: 'en', targetLanguage: 'fr'})); settle('cm', () => Summarizer.create({monitor: 5})); 0`, "0",
		`cs`, "REJ:DOMException|NotSupportedError|The device is unable to create a session to run the model. Please check the result of availability() first.",
		`ct`, "REJ:DOMException|NotSupportedError|Unable to create translator for the given source and target language.",
		`cm`, "REJ:TypeError|TypeError|Failed to execute 'create' on 'Summarizer': Failed to read the 'monitor' property from 'SummarizerCreateOptions': The given value is not a function.",
		`var ac = new AbortController(); ac.abort(); settle('ca', () => Summarizer.create({signal: ac.signal})); 0`, "0",
		`ca`, "REJ:DOMException|AbortError|Failed to execute 'create' on 'Summarizer': signal is aborted without reason",
	)
	check(t, webapitest.New(t, chromeAPIsDoc), `typeof Summarizer + ',' + typeof LanguageModel`, "undefined,undefined")

	// a cross-origin frame without allow=: creation is denied by policy
	_, c := chromeFramePair(t, "https://a.test/", "https://b.test/")
	c.Eval(settleJS)
	check(t, c,
		`settle('a', () => Summarizer.availability()); settle('c', () => LanguageModel.create()); 0`, "0",
		`a`, "RES:unavailable",
		`c`, "REJ:DOMException|NotAllowedError|Access denied because the Permission Policy is not enabled.",
	)
}

func TestSpeechSynthesisNoVoices(t *testing.T) {
	e := webapitest.New(t, chromeAPIsDoc) // also in insecure contexts
	e.Eval(settleJS)
	check(t, e,
		`JSON.stringify(Object.getOwnPropertyDescriptor(window, 'speechSynthesis'), (k, v) => typeof v === 'function' ? 'fn' : v)`, `{"get":"fn","enumerable":true,"configurable":true}`,
		`Object.getOwnPropertyNames(SpeechSynthesis.prototype).join()`, "pending,speaking,paused,onvoiceschanged,cancel,getVoices,pause,resume,speak,constructor",
		`var ss = speechSynthesis, vc = 0; ss.addEventListener('voiceschanged', () => vc++); [ss === speechSynthesis, ss.getVoices().length, ss.getVoices() === ss.getVoices(), ss.pending, ss.speaking, ss.paused, ss.onvoiceschanged].join()`, "true,0,false,false,false,false,",
		`var u = new SpeechSynthesisUtterance('hello'); [u.text, u.lang, String(u.voice), u.volume, u.rate, u.pitch, String(u.onstart)].join('|')`, "hello||null|1|1|1|null",
		`var u0 = new SpeechSynthesisUtterance(); u0.rate = 20; u0.volume = 3; u0.pitch = -1; [JSON.stringify(u0.text), u0.rate, u0.volume, u0.pitch].join()`, `"",10,1,0`,
		`u0.rate = 0.3; u0.rate`, "0.30000001192092896",
		`thrown(() => { u0.rate = NaN })`, "TypeError|TypeError|Failed to set the 'rate' property on 'SpeechSynthesisUtterance': The provided float value is non-finite.",
		`thrown(() => { u0.voice = {} })`, "TypeError|TypeError|Failed to set the 'voice' property on 'SpeechSynthesisUtterance': Failed to convert value to 'SpeechSynthesisVoice'.",
		`thrown(() => ss.speak({}))`, "TypeError|TypeError|Failed to execute 'speak' on 'SpeechSynthesis': parameter 1 is not of type 'SpeechSynthesisUtterance'.",
		`thrown(() => new SpeechSynthesis()) + ' ' + thrown(() => new SpeechSynthesisVoice())`, "TypeError|TypeError|Failed to construct 'SpeechSynthesis': Illegal constructor TypeError|TypeError|Failed to construct 'SpeechSynthesisVoice': Illegal constructor",
		`var evs = []; u.onerror = ev => evs.push(ev.constructor.name + ':' + ev.error + ':' + (ev.utterance === u) + ':' + (typeof ev.elapsedTime)); ss.speak(u); [ss.pending, ss.speaking].join()`, "false,false",
	)
	e.RunTasks()
	check(t, e,
		`vc + ' ' + evs.join()`, "1 SpeechSynthesisErrorEvent:not-allowed:true:number",
		`thrown(() => new SpeechSynthesisEvent('x'))`, "TypeError|TypeError|Failed to construct 'SpeechSynthesisEvent': 2 arguments required, but only 1 present.",
		`thrown(() => new SpeechSynthesisEvent('x', {}))`, "TypeError|TypeError|Failed to construct 'SpeechSynthesisEvent': Failed to read the 'utterance' property from 'SpeechSynthesisEventInit': Required member is undefined.",
		`var se = new SpeechSynthesisEvent('x', {utterance: u, charIndex: 3, charLength: 4, elapsedTime: 1.5, name: 'n'}); [se.type, se.charIndex, se.charLength, se.elapsedTime, se.name, se.utterance === u, se.bubbles].join('|')`, "x|3|4|1.5|n|true|false",
		`thrown(() => new SpeechSynthesisErrorEvent('x', {utterance: u}))`, "TypeError|TypeError|Failed to construct 'SpeechSynthesisErrorEvent': Failed to read the 'error' property from 'SpeechSynthesisErrorEventInit': Required member is undefined.",
		`thrown(() => new SpeechSynthesisErrorEvent('x', {utterance: u, error: 'bogus'}))`, "TypeError|TypeError|Failed to construct 'SpeechSynthesisErrorEvent': Failed to read the 'error' property from 'SpeechSynthesisErrorEventInit': The provided value 'bogus' is not a valid enum value of type SpeechSynthesisErrorCode.",
		`new SpeechSynthesisErrorEvent('x', {utterance: u, error: 'canceled'}).error`, "canceled",
	)
	illegal(t, e, `thrown(() => SpeechSynthesis.prototype.getVoices.call({}))`)

	// with user activation the queue runs, and each utterance fails
	// (no speech engine)
	e.Host.Activation = true
	check(t, e,
		`var log = []; var u2 = new SpeechSynthesisUtterance('a'), u3 = new SpeechSynthesisUtterance('b'); u2.onerror = ev => log.push('u2 ' + ev.error + ' ' + [ss.pending, ss.speaking].join('/')); u3.onerror = ev => log.push('u3 ' + ev.error); ss.speak(u2); ss.speak(u3); [ss.pending, ss.speaking, ss.paused].join()`, "true,true,false",
	)
	e.RunTasks()
	e.RunTasks()
	check(t, e, `log.join() + ' ' + [ss.pending, ss.speaking].join()`, "u2 synthesis-failed false/true,u3 synthesis-failed false,false")

	// windows only
	e.Run(`var wk = new Worker(URL.createObjectURL(new Blob(["postMessage(typeof speechSynthesis + ',' + typeof SpeechSynthesisUtterance)"]))); var wmsg = ''; wk.onmessage = ev => { wmsg = ev.data };`)
	if !e.WaitJS(5*time.Second, `wmsg !== ''`) {
		t.Fatal("worker did not answer")
	}
	check(t, e, `wmsg`, "undefined,undefined")
}

func TestDeviceAPIsNoDevices(t *testing.T) {
	e := chromeSecureEnv(t)
	e.Eval(settleJS)
	check(t, e,
		`[String(navigator.hid), String(navigator.usb), String(navigator.serial), navigator.usb === navigator.usb].join()`, "[object HID],[object USB],[object Serial],true",
		`Object.getOwnPropertyNames(USB.prototype).join()`, "onconnect,ondisconnect,getDevices,constructor,requestDevice",
		`Object.getPrototypeOf(HID.prototype) === EventTarget.prototype && navigator.hid.onconnect === null`, "true",
		`settle('h', () => navigator.hid.getDevices()); settle('u', () => navigator.usb.getDevices()); settle('s', () => navigator.serial.getPorts()); 0`, "0",
		`[h, u, s].join()`, "RES:[],RES:[],RES:[]",
		`settle('hr', () => navigator.hid.requestDevice({filters: []})); settle('ur', () => navigator.usb.requestDevice({filters: []})); settle('sr', () => navigator.serial.requestPort()); settle('u0', () => navigator.usb.requestDevice()); 0`, "0",
		`hr`, "REJ:DOMException|SecurityError|Failed to execute 'requestDevice' on 'HID': Must be handling a user gesture to show a permission request.",
		`ur`, "REJ:DOMException|SecurityError|Failed to execute 'requestDevice' on 'USB': Must be handling a user gesture to show a permission request.",
		`sr`, "REJ:DOMException|SecurityError|Failed to execute 'requestPort' on 'Serial': Must be handling a user gesture to show a permission request.",
		`u0`, "REJ:TypeError|TypeError|Failed to execute 'requestDevice' on 'USB': 1 argument required, but only 0 present.",
		`thrown(() => new USBDevice())`, "TypeError|TypeError|Failed to construct 'USBDevice': Illegal constructor",
	)
	// with a user gesture: as a chooser the user closes
	e.Host.Activation = true
	check(t, e,
		`settle('hr', () => navigator.hid.requestDevice({filters: []})); settle('ur', () => navigator.usb.requestDevice({filters: []})); settle('sr', () => navigator.serial.requestPort()); 0`, "0",
		`hr`, "RES:[]",
		`ur`, "REJ:DOMException|NotFoundError|Failed to execute 'requestDevice' on 'USB': No device selected.",
		`sr`, "REJ:DOMException|NotFoundError|Failed to execute 'requestPort' on 'Serial': No port selected by the user.",
	)
	check(t, webapitest.New(t, chromeAPIsDoc), `typeof navigator.usb + ',' + typeof USB + ',' + typeof USBDevice`, "undefined,undefined,undefined")

	_, c := chromeFramePair(t, "https://a.test/", "https://b.test/")
	c.Eval(settleJS)
	check(t, c,
		`settle('u', () => navigator.usb.getDevices()); settle('s', () => navigator.serial.requestPort()); 0`, "0",
		`u`, `REJ:DOMException|SecurityError|Failed to execute 'getDevices' on 'USB': Access to the feature "usb" is disallowed by permissions policy.`,
		`s`, `REJ:DOMException|SecurityError|Failed to execute 'requestPort' on 'Serial': Access to the feature "serial" is disallowed by permissions policy.`,
	)
}

func TestComputedStyleMap(t *testing.T) {
	e := webapitest.New(t, chromeAPIsDoc)
	e.Eval(settleJS)
	val := `function val(p) { var v = m.get(p); return v == null ? String(v) : v.constructor.name + '|' + String(v) + ('unit' in v ? '|' + v.value + '|' + v.unit : ''); } 0`
	check(t, e,
		`var el = document.getElementById('t'); var m = el.computedStyleMap(); String(m) + ',' + (m === el.computedStyleMap())`, "[object StylePropertyMapReadOnly],true",
		val, "0",
		`val('display')`, "CSSKeywordValue|block",
		`val('color')`, "CSSStyleValue|rgb(10, 20, 30)",
		`val('width')`, "CSSUnitValue|100px|100|px",
		`val('margin-top')`, "CSSUnitValue|5px|5|px",
		`val('opacity')`, "CSSUnitValue|0.5|0.5|number",
		`val('font-family')`, "CSSStyleValue|Arial, sans-serif",
		`val('position') + ' ' + val('z-index') + ' ' + val('line-height')`, "CSSKeywordValue|relative CSSUnitValue|3|3|number CSSUnitValue|20px|20|px",
		`val('--foo')`, "CSSUnparsedValue|bar baz",
		`val('--nope') + ' ' + m.has('--nope') + ' ' + m.has('display') + ' ' + m.getAll('display').length`, "undefined false true 1",
		`String(m.get('DISPLAY'))`, "block",
		`val('height') + ' ' + val('top') + ' ' + val('left')`, "CSSKeywordValue|auto CSSKeywordValue|auto CSSKeywordValue|auto",
		`thrown(() => m.get('bogus-prop'))`, "TypeError|TypeError|Failed to execute 'get' on 'StylePropertyMapReadOnly': Invalid propertyName: bogus-prop",
		`var ks = [...m.keys()]; [ks[ks.length - 1], ks.indexOf('display') >= 0, ks.length === m.size, ks.findIndex(k => k[0] === '-' && k[1] !== '-') > ks.indexOf('z-index')].join()`, "--foo,true,true,true",
		`var e0 = m.entries().next().value; [typeof e0[0], Array.isArray(e0[1]), e0[1].length].join() + ' ' + Object.prototype.toString.call(m.entries())`, "string,true,1 [object StylePropertyMapReadOnly Iterator]",
		`StylePropertyMapReadOnly.prototype[Symbol.iterator] === StylePropertyMapReadOnly.prototype.entries`, "true",
		`Object.getOwnPropertyNames(StylePropertyMapReadOnly.prototype).join()`, "size,get,getAll,has,entries,forEach,keys,values,constructor",
		`var d = document.createElement('div').computedStyleMap(); d.size + ' ' + d.get('display')`, "0 undefined",
		`var k = new CSSKeywordValue('auto'); [k instanceof CSSStyleValue, String(k), k.value].join()`, "true,auto,auto",
		`thrown(() => new CSSKeywordValue(''))`, "TypeError|TypeError|Failed to construct 'CSSKeywordValue': CSSKeywordValue does not support empty strings",
		`[String(new CSSUnitValue(5, 'px')), String(new CSSUnitValue(5, 'percent')), String(new CSSUnitValue(1.5, 'number')), String(new CSSUnitValue(0.1 + 0.2, 'em'))].join()`, "5px,5%,1.5,0.3em",
		`thrown(() => new CSSUnitValue(1, 'bogus'))`, "TypeError|TypeError|Failed to construct 'CSSUnitValue': Invalid unit: bogus",
		`thrown(() => new CSSUnitValue(NaN, 'px'))`, "TypeError|TypeError|Failed to construct 'CSSUnitValue': The provided double value is non-finite.",
		`thrown(() => new CSSStyleValue()) + ' ' + thrown(() => new StylePropertyMapReadOnly())`, "TypeError|TypeError|Failed to construct 'CSSStyleValue': Illegal constructor TypeError|TypeError|Failed to construct 'StylePropertyMapReadOnly': Illegal constructor",
		`var p = CSSStyleValue.parse('width', '10px'); p.constructor.name + '|' + p`, "CSSUnitValue|10px",
		`var p2 = CSSStyleValue.parse('display', 'block'); p2.constructor.name + '|' + p2`, "CSSKeywordValue|block",
		`thrown(() => CSSStyleValue.parse('width', 'zzz'))`, "TypeError|TypeError|Failed to execute 'parse' on 'CSSStyleValue': The value provided ('zzz') could not be parsed as a 'width'.",
		`thrown(() => CSSStyleValue.parse('nope', '1px'))`, "TypeError|TypeError|Failed to execute 'parse' on 'CSSStyleValue': Invalid property name",
		`JSON.stringify(new CSSUnitValue(5, 'px').type()) + ' ' + new CSSUnitValue(1, 'in').to('px') + ' ' + new CSSUnitValue(1, 'px').add(new CSSUnitValue(2, 'px')) + ' ' + new CSSUnitValue(1, 'px').equals(new CSSUnitValue(1, 'px'))`, `{"length":1} 96px 3px true`,
		`var uv = new CSSUnitValue(1, 'px'); uv.value = 7; String(uv)`, "7px",
		`var un = new CSSUnparsedValue(['a', ' b']); [String(un), un.length, un[1], [...un].join('|'), CSSUnparsedValue.prototype.entries === Array.prototype.entries].join()`, "a b,2, b,a| b,true",
		`un[2] = 'c'; un[0] = 'x'; String(un) + ' ' + Object.keys(un).join()`, "x b/**/c 0,1,2",
		`thrown(() => { 'use strict'; un[9] = 'z' })`, "RangeError|RangeError|Failed to set an indexed property [9] on 'CSSUnparsedValue': The index provided (9) is outside the range [0, 3].",
		`thrown(() => { 'use strict'; delete un[0] })`, "TypeError|TypeError|Failed to delete an indexed property [0] from 'CSSUnparsedValue': Index property deleter is not supported.",
		`thrown(() => un.forEach())`, "TypeError|TypeError|undefined is not a function",
		`thrown(() => new CSSUnitValue(1, 'px').to('s')) + ' ' + thrown(() => new CSSUnitValue(1, 'px').to('bogus'))`, "TypeError|TypeError|Failed to execute 'to' on 'CSSNumericValue': Cannot convert to s DOMException|SyntaxError|Failed to execute 'to' on 'CSSNumericValue': Invalid unit for conversion",
		`thrown(() => new CSSUnitValue(1, 'px').div(0))`, "RangeError|RangeError|Failed to execute 'div' on 'CSSNumericValue': Can't divide-by-zero",
		`[new CSSUnitValue(1, 'PX').unit, JSON.stringify(new CSSUnitValue(1, 'number').type()), JSON.stringify(new CSSUnitValue(1, 'percent').type()), String(new CSSUnitValue(2, 'number').mul(new CSSUnitValue(3, 'px')))].join()`, `px,{},{"percent":1},6px`,
	)
	illegal(t, e, `thrown(() => StylePropertyMapReadOnly.prototype.get.call({}, 'display'))`)
	illegal(t, e, `thrown(() => CSSStyleValue.prototype.toString.call({}))`)

	// a span's defaults
	e.Run(`var sp = document.createElement('span'); document.body.appendChild(sp); var ms = sp.computedStyleMap();`)
	check(t, e,
		`['display', 'width', 'margin-top', 'opacity', 'line-height'].map(p => { var v = ms.get(p); return v.constructor.name + '|' + v; }).join(' ')`,
		"CSSKeywordValue|inline CSSKeywordValue|auto CSSUnitValue|0px CSSUnitValue|1 CSSKeywordValue|normal",
	)

	// workers have the value classes, not the map
	e.Run(`var wk = new Worker(URL.createObjectURL(new Blob(["postMessage([typeof CSSStyleValue, typeof CSSUnitValue, typeof StylePropertyMapReadOnly, String(new CSSUnitValue(2, 'px'))].join())"]))); var wmsg = ''; wk.onmessage = ev => { wmsg = ev.data };`)
	if !e.WaitJS(5*time.Second, `wmsg !== ''`) {
		t.Fatal("worker did not answer")
	}
	check(t, e, `wmsg`, "function,function,undefined,2px")
}

// chromeFramePair returns a parent window whose iframe holds a child
// window, each at its own URL.
func chromeFramePair(t *testing.T, parentURL, childURL string) (parent, child *webapitest.Env) {
	child = webapitest.New(t, `<body></body>`, webapitest.Options{URL: childURL})
	parent = webapitest.New(t, `<body><iframe></iframe></body>`, webapitest.Options{URL: parentURL})
	el, _ := parent.Host.Doc.QuerySelector("iframe")
	if el == nil {
		t.Fatal("no iframe")
	}
	child.W.SetFrameParent(parent.W, el)
	return parent, child
}
