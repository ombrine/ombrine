// Shared helpers for the error-message probe (page and worker).
var CASES = [], WCASES = [];
function C(id, src){ CASES.push([id, src]); }
function W(id, src){ WCASES.push([id, src]); }
function B(id, src){ C(id, src); W(id, src); }
function el(t){ return document.createElement(t || 'div'); }
function cv(){ return el('canvas').getContext('2d'); }
function gl(){ return el('canvas').getContext('webgl'); }
function gl2(){ return el('canvas').getContext('webgl2'); }
function getter(o, name){ return Object.getOwnPropertyDescriptor(o, name).get; }
function setter(o, name){ return Object.getOwnPropertyDescriptor(o, name).set; }
var _ac; function ac(){ return _ac || (_ac = new AudioContext()); }
function leb(n){ var o = []; do { var b = n & 0x7f; n >>>= 7; if (n) b |= 0x80; o.push(b); } while (n); return o; }
function wstr(s){ var o = leb(s.length); for (var i = 0; i < s.length; i++) o.push(s.charCodeAt(i)); return o; }
function wsec(id, body){ return [id].concat(leb(body.length), body); }
function wvec(items){ var o = leb(items.length); items.forEach(function(x){ o = o.concat(x); }); return o; }
function wmodule(secs){ var o = [0, 0x61, 0x73, 0x6d, 1, 0, 0, 0]; secs.forEach(function(s){ o = o.concat(s); }); return new Uint8Array(o); }
function wbody(code){ var b = [0].concat(code, [0x0b]); return leb(b.length).concat(b); }
var T0 = [0x60, 0, 0], T1 = [0x60, 0, 1, 0x7f], T2 = [0x60, 1, 0x7f, 1, 0x7f], T3 = [0x60, 1, 0x7e, 1, 0x7e];
function trapBytes(){
  var names = ['unreachable', 'divz', 'overflow', 'trunc', 'oob', 'nullcall', 'sigmis', 'tableoob', 'recurse', 'id', 'id64', 'remz'];
  var types = [0, 1, 1, 1, 1, 0, 0, 0, 0, 2, 3, 1];
  var bodies = [[0x00], [0x41, 1, 0x41, 0, 0x6d], [0x41, 0x80, 0x80, 0x80, 0x80, 0x78, 0x41, 0x7f, 0x6d], [0x43, 0, 0, 0x80, 0x7f, 0xa8],
    [0x41, 0xf0, 0xa2, 0x04, 0x28, 2, 0], [0x41, 0, 0x11, 0, 0], [0x41, 1, 0x11, 0, 0], [0x41, 9, 0x11, 0, 0], [0x10, 8], [0x20, 0], [0x20, 0], [0x41, 1, 0x41, 0, 0x6f]];
  return wmodule([
    wsec(1, wvec([T0, T1, T2, T3])),
    wsec(3, wvec(types.map(function(t){ return [t]; }))),
    wsec(4, wvec([[0x70, 0, 2]])),
    wsec(5, wvec([[0, 1]])),
    wsec(7, wvec(names.map(function(n, i){ return wstr(n).concat([0, i]); }))),
    wsec(9, wvec([[0, 0x41, 1, 0x0b, 1, 1]])),
    wsec(10, wvec(bodies.map(wbody)))
  ]);
}
var _ti; function trap(){ return _ti || (_ti = new WebAssembly.Instance(new WebAssembly.Module(trapBytes())).exports); }
// impBytes(desc): a module importing "m" "f" with the given import descriptor
function impBytes(desc){ return wmodule([wsec(1, wvec([T0])), wsec(2, wvec([wstr('m').concat(wstr('f'), desc)]))]); }
function impMod(desc){ return new WebAssembly.Module(impBytes(desc)); }
var IF = [0, 0], IT = [1, 0x70, 0, 1], IM = [2, 0, 1], IG = [3, 0x7f, 0];
function desc(e){
  if (e === null || (typeof e !== 'object' && typeof e !== 'function')) return 'value ' + String(e);
  var ctor = '?'; try { ctor = e.constructor && e.constructor.name; } catch (_) {}
  var s = ctor;
  if (typeof DOMException !== 'undefined' && e instanceof DOMException) s = 'DOMException(' + e.name + ',' + e.code + ')';
  else if (e.name !== ctor) s += '(' + e.name + ')';
  return s + ': ' + e.message;
}
function stackInfo(e){
  if (e === null || typeof e !== 'object') return 'n/a';
  var own = Object.prototype.hasOwnProperty.call(e, 'stack');
  var d = Object.getOwnPropertyDescriptor(e, 'stack');
  var kind = d ? ('value' in d ? 'data' : 'accessor') + (d.enumerable ? ',enum' : '') + (d.writable ? ',w' : '') + (d.configurable ? ',c' : '') : 'none';
  var st = e.stack;
  if (typeof st !== 'string') return (own ? 'own ' : 'inherited ') + kind + ' ' + typeof st;
  var lines = st.split('\n');
  var head = lines[0] === (e.name + ': ' + e.message) ? 'NAME: MESSAGE' : (lines[0] === ('Error: ' + e.message) ? 'Error: MESSAGE' : lines[0]);
  var f = (lines[1] || '').replace(/\(?[a-z]+:\/\/[^\s)]*\)?/g, 'URL').replace(/<anonymous>:\d+:\d+/g, '<anonymous>:L:C');
  return (own ? 'own ' : 'inherited ') + kind + ' | ' + head + ' | ' + f;
}
function delay(ms){ return new Promise(function(res){ setTimeout(function(){ res('timeout'); }, ms); }); }
async function runCase(src){
  var f, r;
  try { f = new Function('return (' + src + '\n)'); } catch (_) {
    try { f = new Function(src); } catch (e) { return ['compile ' + desc(e), '']; }
  }
  try { r = f(); } catch (e) { return ['throw ' + desc(e), stackInfo(e)]; }
  if (r && (typeof r === 'object' || typeof r === 'function') && typeof r.then === 'function') {
    try { r = await Promise.race([r, delay(2000)]); } catch (e) { return ['reject ' + desc(e), stackInfo(e)]; }
    return [r === 'timeout' ? 'pending' : 'resolved', ''];
  }
  return ['no throw', ''];
}

// receiverSweep: every operation, getter and setter of every interface prototype object called with a plain
// object as receiver. Returns {Iface: {"m:name"|"g:name"|"s:name": outcome}} leaving out the usual outcome
// (a synchronous TypeError "Illegal invocation"), plus "#n" = number of members tried.
var ES_GLOBALS = 'Object Function Array Number Boolean String Symbol BigInt Math Date RegExp Error AggregateError EvalError RangeError ReferenceError SyntaxError TypeError URIError SuppressedError Promise Proxy Reflect JSON Map Set WeakMap WeakSet WeakRef FinalizationRegistry ArrayBuffer SharedArrayBuffer DataView Atomics Int8Array Uint8Array Uint8ClampedArray Int16Array Uint16Array Int32Array Uint32Array Float16Array Float32Array Float64Array BigInt64Array BigUint64Array Intl WebAssembly Iterator AsyncDisposableStack DisposableStack'.split(' ');
async function receiverSweep(){
  var g = typeof window !== 'undefined' ? window : self, out = {}, pending = [];
  var names = Object.getOwnPropertyNames(g).sort();
  function rec(iface, key, f, args){
    var r;
    try { r = f.apply({}, args); } catch (e) { var d = desc(e); if (d !== 'TypeError: Illegal invocation') out[iface][key] = 'throw ' + d; return; }
    if (r && (typeof r === 'object' || typeof r === 'function') && typeof r.then === 'function') {
      pending.push(Promise.race([r, delay(3000)]).then(function(v){ out[iface][key] = v === 'timeout' ? 'pending' : 'resolved'; }, function(e){ out[iface][key] = 'reject ' + desc(e); }));
    } else out[iface][key] = 'no throw';
  }
  for (var i = 0; i < names.length; i++) {
    var n = names[i];
    if (!/^[A-Z]/.test(n) || ES_GLOBALS.indexOf(n) >= 0) continue;
    var X; try { X = g[n]; } catch (e) { continue; }
    if (typeof X !== 'function') continue;
    var P = X.prototype;
    if (!P || typeof P !== 'object' || P.constructor !== X || X.name !== n) continue;
    var ds = Object.getOwnPropertyDescriptors(P), cnt = 0;
    out[n] = {};
    for (var k in ds) {
      if (k === 'constructor') continue;
      var d = ds[k];
      if (typeof d.value === 'function') { cnt++; rec(n, 'm:' + k, d.value, []); }
      if (typeof d.get === 'function') { cnt++; rec(n, 'g:' + k, d.get, []); }
      if (typeof d.set === 'function') { cnt++; rec(n, 's:' + k, d.set, ['x']); }
    }
    out[n]['#n'] = cnt;
  }
  await Promise.all(pending);
  return out;
}
