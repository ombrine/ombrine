package webapi_test

import "testing"

// TestBinaryPaths covers the byte paths that use the js binary API
// (results match Chromium).
func TestBinaryPaths(t *testing.T) {
	e := newEnv(t, ``)
	// hidden in non-isolated documents (isolation.go); bring it back to
	// test how the bindings treat shared buffers
	e.W.ExposeSharedArrayBufferForTest()
	check(t, e,
		// TextEncoder / TextDecoder
		`var u = new TextEncoder().encode('h\u00e9\ud83d\ude00'); u.constructor.name + ':' + u.length + ':' + u.join()`, "Uint8Array:7:104,195,169,240,159,152,128",
		`var d = new Uint8Array(5), x = new TextEncoder().encodeInto('ab\u00e9\ud83d\ude00', d); x.read + ':' + x.written + ':' + d.join()`, "3:4:97,98,195,169,0",
		`var b = new ArrayBuffer(4), dv = new Uint8Array(b); structuredClone(b, {transfer: [b]}); JSON.stringify(new TextEncoder().encodeInto('abc', dv))`, `{"read":0,"written":0}`,
		cvErr(`new TextEncoder().encodeInto('a', new Int8Array(2))`), "TypeError",
		`new TextDecoder().decode(new Uint8Array([104, 105, 0xc3, 0xa9]).subarray(1))`, "i\u00e9",
		`new TextDecoder().decode(new DataView(new Uint8Array([65, 66, 67]).buffer, 1))`, "BC",
		`JSON.stringify(new TextDecoder().decode(b))`, `""`,
		cvErr(`new TextDecoder().decode('x')`), "TypeError",
		// structuredClone and transfer
		`var b8 = new ArrayBuffer(8), v = new Uint16Array(b8, 2, 2); v[0] = 513; var c = structuredClone({v: v, b: b8}); [c.v.constructor.name, c.v.byteOffset, c.v.length, c.v[0], c.v.buffer === c.b, c.b.byteLength, b8.byteLength].join()`, "Uint16Array,2,2,513,true,8,8",
		`var t = structuredClone({v: v}, {transfer: [b8]}); [b8.byteLength, b8.detached, v.length, t.v.length, t.v[0], t.v.buffer.byteLength].join()`, "0,true,0,2,513,8",
		cvErr(`structuredClone(b8)`), "DataCloneError",
		cvErr(`structuredClone(1, {transfer: [{}]})`), "DataCloneError",
		cvErr(`var b2 = new ArrayBuffer(2); structuredClone(1, {transfer: [b2, b2]})`), "DataCloneError",
		cvErr(`structuredClone(1, {transfer: [b8]})`), "DataCloneError",
		cvErr(`structuredClone(1, {transfer: 5})`), "TypeError",
		cvErr(`structuredClone(1, 5)`), "TypeError",
		cvErr(`structuredClone(new SharedArrayBuffer(2))`), "DataCloneError",
		`var dv2 = structuredClone(new DataView(new ArrayBuffer(6), 1, 3)); dv2.constructor.name + ':' + dv2.byteOffset + ':' + dv2.byteLength`, "DataView:1:3",
		// crypto.getRandomValues
		`var r = new Uint8Array(16); crypto.getRandomValues(r) === r && r.some(x => x !== 0)`, "true",
		cvErr(`crypto.getRandomValues(new Float32Array(2))`), "TypeMismatchError",
		cvErr(`crypto.getRandomValues(new DataView(new ArrayBuffer(2)))`), "TypeMismatchError",
		cvErr(`crypto.getRandomValues(new Uint8Array(65537))`), "QuotaExceededError",
		`crypto.getRandomValues(new Uint8Array(65536)).length + ':' + typeof crypto.getRandomValues(new BigInt64Array(2))[0]`, "65536:bigint",
		`var dd = new Uint8Array(4); structuredClone(dd.buffer, {transfer: [dd.buffer]}); crypto.getRandomValues(dd).length`, "0",
		// Blob / File / Response
		`var bl = new Blob(['ab', new Uint8Array([99, 100]), new Uint16Array([0x6665]).buffer, new DataView(new Uint8Array([103, 104, 105]).buffer, 1, 1)]); bl.size`, "7",
		`var bx = new ArrayBuffer(3); structuredClone(bx, {transfer: [bx]}); new Blob([bx]).size + ':' + new File([new Uint8Array([1, 2, 3])], 'n').size`, "0:3",
		`new Blob([new SharedArrayBuffer(2)]).size`, "26",
	)
	e.Run(`var out = []; (async () => {
		out.push(await bl.text());
		var ab = await bl.arrayBuffer(); out.push(ab.constructor.name, ab.byteLength, new Uint8Array(ab)[2]);
		var by = await bl.bytes(); by[0] = 0; out.push(by.constructor.name, (await bl.text())[0]);
		var rb = await new Response(new Uint8Array([7, 8, 9])).arrayBuffer(); out.push(new Uint8Array(rb).join());
		out.push((await new Response(new Uint8Array([1, 2]).buffer).bytes()).join());
		out.push(await new Request('http://x/', {method: 'POST', body: new Uint8Array([72, 73])}).text());
		out.push('done');
	})()`)
	e.RunTasks()
	e.Expect(`out.join('|')`, "abcdefh|ArrayBuffer|7|99|Uint8Array|a|7,8,9|1,2|HI|done")
}
