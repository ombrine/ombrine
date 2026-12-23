package webapi_test

import (
	"strings"
	"testing"
	"time"

	"browser/webapi/webapitest"
)

// streamCheck runs pairs of (async function body, expected String(result)).
// The body runs inside an async function; its return value is compared.
func streamCheck(t *testing.T, e *webapitest.Env, pairs ...string) {
	t.Helper()
	for i := 0; i+1 < len(pairs); i += 2 {
		src := `window.__r = undefined; (async () => {` + pairs[i] + `})().then(v => { window.__r = String(v); }, e => { window.__r = 'ERR:' + (e && e.name) + ':' + (e && e.message); }); 0`
		e.Eval(src)
		for k := 0; k < 50; k++ {
			e.Advance(time.Millisecond)
			e.W.PerformMicrotaskCheckpoint()
			if v := e.Eval(`window.__r`); !v.IsUndefined() {
				break
			}
		}
		got := e.String(`String(window.__r)`)
		if got != pairs[i+1] {
			t.Errorf("%s\n got: %q\nwant: %q", pairs[i], got, pairs[i+1])
		}
	}
}

const streamsJSHelpers = `
window.readAll = async function (rs) {
  const r = rs.getReader(), out = [];
  for (;;) { const {value, done} = await r.read(); if (done) return out; out.push(value); }
};
window.bytesOf = async function (rs) {
  const chunks = await readAll(rs); let n = 0; for (const c of chunks) n += c.byteLength;
  const u = new Uint8Array(n); let o = 0; for (const c of chunks) { u.set(c, o); o += c.byteLength; } return u;
};
window.flush = () => new Promise(r => setTimeout(r, 0));
`

func streamsEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	e := newEnv(t, "")
	e.Eval(streamsJSHelpers)
	return e
}

func TestStreamsInterfaces(t *testing.T) {
	e := streamsEnv(t)
	check(t, e,
		`[typeof ReadableStream, typeof WritableStream, typeof TransformStream, typeof ReadableStreamDefaultReader, typeof ReadableStreamBYOBReader, typeof ReadableByteStreamController, typeof ReadableStreamBYOBRequest, typeof ReadableStreamDefaultController, typeof WritableStreamDefaultWriter, typeof WritableStreamDefaultController, typeof TransformStreamDefaultController, typeof ByteLengthQueuingStrategy, typeof CountQueuingStrategy, typeof TextEncoderStream, typeof TextDecoderStream, typeof CompressionStream, typeof DecompressionStream].join()`,
		strings.TrimSuffix(strings.Repeat("function,", 17), ","),
		`try { new ReadableStreamDefaultController(); 'no' } catch (e) { e.name }`, "TypeError",
		`var rs = new ReadableStream(); [rs.locked, Object.prototype.toString.call(rs)].join()`, "false,[object ReadableStream]",
		`var r = rs.getReader(); [rs.locked, r instanceof ReadableStreamDefaultReader].join()`, "true,true",
		`try { rs.getReader(); 'no' } catch (e) { e.name }`, "TypeError",
		`r.releaseLock(); rs.locked`, "false",
		`try { new ReadableStream({type: 'nope'}); 'no' } catch (e) { e.name }`, "TypeError",
		`try { new ReadableStream({}, {highWaterMark: -1}); 'no' } catch (e) { e.name }`, "RangeError",
		`try { new ReadableStream({type: 'bytes'}, {size() {}}); 'no' } catch (e) { e.name }`, "RangeError",
		`try { new ReadableStream({start() { throw new SyntaxError('x') }}); 'no' } catch (e) { e.name }`, "SyntaxError",
		`try { new WritableStream({type: 'x'}); 'no' } catch (e) { e.name }`, "RangeError",
		`try { new TransformStream({readableType: 'bytes'}); 'no' } catch (e) { e.name }`, "RangeError",
		`var s = new ByteLengthQueuingStrategy({highWaterMark: 16}); [s.highWaterMark, s.size(new Uint8Array(5)), s.size === new ByteLengthQueuingStrategy({highWaterMark: 1}).size].join()`, "16,5,true",
		`var c = new CountQueuingStrategy({highWaterMark: 2}); [c.highWaterMark, c.size()].join()`, "2,1",
		`try { new CountQueuingStrategy(); 'no' } catch (e) { e.name }`, "TypeError",
		`typeof ReadableStream.prototype[Symbol.asyncIterator] === 'function' && ReadableStream.prototype[Symbol.asyncIterator] === ReadableStream.prototype.values`, "true",
		`class MyRS extends ReadableStream {}; var m = new MyRS(); [m instanceof MyRS, m.locked].join()`, "true,false",
	)
	// getter order: strategy before underlyingSource, members lexicographic
	check(t, e,
		`var log = []; var p = (n, o) => new Proxy(o, {get(t, k) { if (typeof k === 'string') log.push(n + '.' + k); return t[k]; }}); new ReadableStream(p('src', {}), p('st', {})); log.join()`,
		"st.highWaterMark,st.size,src.autoAllocateChunkSize,src.cancel,src.pull,src.start,src.type",
		`log = []; new WritableStream(p('sink', {}), p('st', {})); log.join()`,
		"st.highWaterMark,st.size,sink.abort,sink.close,sink.start,sink.type,sink.write",
		`log = []; new TransformStream(p('tr', {}), p('ws', {}), p('rs', {})); log.join()`,
		"ws.highWaterMark,ws.size,rs.highWaterMark,rs.size,tr.cancel,tr.flush,tr.readableType,tr.start,tr.transform,tr.writableType",
	)
	noErrors(t, e)
}

func TestStreamsReadableDefault(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const rs = new ReadableStream({start(c) { c.enqueue('a'); c.enqueue('b'); c.close(); }}); return (await readAll(rs)).join();`, "a,b",
		// read() resolves in enqueue order, pending reads are fulfilled directly
		`let c; const rs = new ReadableStream({start(x) { c = x; }}); const r = rs.getReader();
		 const p1 = r.read(), p2 = r.read(); c.enqueue(1); c.enqueue(2); c.close();
		 const a = await p1, b = await p2, d = await r.read(); return [a.value, a.done, b.value, d.done].join();`, "1,false,2,true",
		// desiredSize and backpressure
		`let c; new ReadableStream({start(x) { c = x; }}, {highWaterMark: 3}); const a = c.desiredSize; c.enqueue('x'); c.enqueue('y'); return [a, c.desiredSize].join();`, "3,1",
		`let c; new ReadableStream({start(x) { c = x; }}, {highWaterMark: 10, size(ch) { return ch.length; }}); c.enqueue('abcd'); return c.desiredSize;`, "6",
		`let c; const rs = new ReadableStream({start(x) { c = x; }}, {size() { return -1; }}); try { c.enqueue(1); } catch (e) { return e.name + ',' + c.desiredSize; }`, "RangeError,null",
		// pull is called after start, and whenever desiredSize > 0
		`const log = []; let n = 0; const rs = new ReadableStream({start() { log.push('start'); }, pull(c) { log.push('pull'); c.enqueue(n++); if (n == 3) c.close(); }}, {highWaterMark: 2});
		 await flush(); log.push('q'); const out = await readAll(rs); return log.join() + '|' + out.join();`, "start,pull,pull,q,pull|0,1,2",
		// cancel
		`let reason; const rs = new ReadableStream({cancel(r) { reason = r; return 'ignored'; }}); const v = await rs.cancel('why'); return [v, reason].join();`, ",why",
		`const rs = new ReadableStream(); rs.getReader(); try { await rs.cancel(); } catch (e) { return e.name; }`, "TypeError",
		`const rs = new ReadableStream({start(c) { c.error(new RangeError('boom')); }}); const r = rs.getReader(); try { await r.read(); } catch (e) { return e.name + ':' + (await r.closed.catch(x => x.message)); }`, "RangeError:boom",
		// releaseLock rejects pending reads and closed with TypeError
		`const rs = new ReadableStream(); const r = rs.getReader(); const p = r.read(); r.releaseLock(); const res = await p.catch(e => e.name); const cl = await r.closed.catch(e => e.name); return res + ',' + cl + ',' + rs.locked;`, "TypeError,TypeError,false",
		`const rs = new ReadableStream({start(c) { c.close(); }}); const r = rs.getReader(); await r.closed; return (await r.read()).done;`, "true",
		// a closed controller throws
		`let c; new ReadableStream({start(x) { c = x; x.close(); }}); try { c.enqueue(1); } catch (e) { return e.name; }`, "TypeError",
		// pull rejection errors the stream
		`const rs = new ReadableStream({pull() { return Promise.reject(new SyntaxError('p')); }}); try { await rs.getReader().read(); } catch (e) { return e.name; }`, "SyntaxError",
		// start promise rejection errors the stream
		`const rs = new ReadableStream({start() { return Promise.reject(new SyntaxError('s')); }}); try { await rs.getReader().closed; } catch (e) { return e.name; }`, "SyntaxError",
	)
	noErrors(t, e)
}

func TestStreamsOrdering(t *testing.T) {
	e := streamsEnv(t)
	// microtask order of read() resolution vs plain promises (values
	// confirmed against Chromium, testdata/oracle/js/streams-ordering)
	streamCheck(t, e,
		`const log = []; let c; const rs = new ReadableStream({start(x) { c = x; }}); const r = rs.getReader();
		 r.read().then(v => log.push('read1:' + v.value));
		 Promise.resolve().then(() => log.push('p1')).then(() => log.push('p2'));
		 c.enqueue('a');
		 r.read().then(v => log.push('read2:' + v.value));
		 c.enqueue('b');
		 await flush(); return log.join();`, "p1,read1:a,read2:b,p2",
		`const log = []; const rs = new ReadableStream({start(c) { c.enqueue('x'); }}); const r = rs.getReader();
		 Promise.resolve().then(() => log.push('p1'));
		 r.read().then(v => log.push('read:' + v.value));
		 Promise.resolve().then(() => log.push('p2'));
		 await flush(); return log.join();`, "p1,read:x,p2",
		// pull is called one microtask tick after start resolves
		`const log = []; new ReadableStream({start() { log.push('start'); }, pull() { log.push('pull'); }});
		 Promise.resolve().then(() => log.push('a')).then(() => log.push('b')).then(() => log.push('c'));
		 await flush(); return log.join();`, "start,pull,a,b,c",
	)
	noErrors(t, e)
}

func TestStreamsTee(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const rs = new ReadableStream({start(c) { c.enqueue('a'); c.enqueue('b'); c.close(); }}); const [b1, b2] = rs.tee();
		 const [x, y] = await Promise.all([readAll(b1), readAll(b2)]); return x.join() + '|' + y.join() + '|' + rs.locked;`, "a,b|a,b|true",
		// canceling both branches cancels the source with both reasons
		`let reason; const rs = new ReadableStream({cancel(r) { reason = r; }}); const [b1, b2] = rs.tee();
		 const p1 = b1.cancel('r1'); const p2 = b2.cancel('r2'); await Promise.all([p1, p2]); return Array.isArray(reason) + ':' + reason.join();`, "true:r1,r2",
		// errors propagate to both branches
		`let c; const rs = new ReadableStream({start(x) { c = x; }}); const [b1, b2] = rs.tee(); c.error(new TypeError('e'));
		 const r1 = await b1.getReader().closed.catch(e => e.message), r2 = await b2.getReader().closed.catch(e => e.message); return r1 + r2;`, "ee",
		// byte stream tee: chunks are copies
		`const rs = new ReadableStream({type: 'bytes', start(c) { c.enqueue(new Uint8Array([1, 2, 3])); c.close(); }}); const [b1, b2] = rs.tee();
		 const r1 = b1.getReader({mode: 'byob'}); const v = await r1.read(new Uint8Array(8)); const w = await readAll(b2);
		 return [Array.from(v.value).join(''), w.length, Array.from(w[0]).join(''), w[0].buffer !== v.value.buffer].join();`, "123,1,123,true",
	)
	noErrors(t, e)
}

func TestStreamsWritable(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const out = []; const ws = new WritableStream({write(ch) { out.push(ch); }}); const w = ws.getWriter();
		 await w.write('a'); await w.write('b'); await w.close(); return out.join() + ',' + ws.locked;`, "a,b,true",
		// backpressure: desiredSize and ready
		`let resolveWrite; const ws = new WritableStream({write() { return new Promise(r => resolveWrite = r); }}, {highWaterMark: 2});
		 const w = ws.getWriter(); const d0 = w.desiredSize; w.write(1); w.write(2); w.write(3); const d1 = w.desiredSize;
		 let ready = false; w.ready.then(() => ready = true); await flush(); const r1 = ready;
		 resolveWrite(); await flush(); resolveWrite(); await flush();
		 return [d0, d1, r1, ready, w.desiredSize].join();`, "2,-1,false,true,1",
		// abort: signal fires, pending writes reject, abort() is called once with the reason
		`const log = []; let ctl; const ws = new WritableStream({start(c) { ctl = c; }, write(ch, c) { return new Promise(r => c.signal.addEventListener('abort', r)); }, abort(r) { log.push('abort:' + r); }});
		 ctl.signal.addEventListener('abort', () => log.push('signal:' + ctl.signal.reason));
		 const w = ws.getWriter(); await flush(); const wp = w.write('x'); const wp2 = w.write('y'); const ap = w.abort('R');
		 log.push('w2:' + await wp2.catch(e => e)); await ap; return log.join();`, "signal:R,abort:R,w2:R",
		// close() on a locked stream rejects; writer.close twice rejects
		`const ws = new WritableStream(); ws.getWriter(); try { await ws.close(); } catch (e) { return e.name; }`, "TypeError",
		`const ws = new WritableStream(); const w = ws.getWriter(); w.close(); try { await w.close(); } catch (e) { return e.name; }`, "TypeError",
		// a throwing write errors the stream
		`const ws = new WritableStream({write() { throw new SyntaxError('w'); }}); const w = ws.getWriter(); const r = await w.write(1).catch(e => e.name); const c = await w.closed.catch(e => e.name); return r + c;`, "SyntaxErrorSyntaxError",
		// controller.error
		`let ctl; const ws = new WritableStream({start(c) { ctl = c; }}); const w = ws.getWriter(); ctl.error(new RangeError('x')); return await w.closed.catch(e => e.name);`, "RangeError",
		// releaseLock
		`const ws = new WritableStream(); const w = ws.getWriter(); w.releaseLock(); const c = await w.closed.catch(e => e.name); try { w.desiredSize; } catch (e) { return c + e.name + ws.locked; }`, "TypeErrorTypeErrorfalse",
	)
	noErrors(t, e)
}

func TestStreamsTransformAndPipe(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const ts = new TransformStream({transform(ch, c) { c.enqueue(ch.toUpperCase()); c.enqueue('!'); }});
		 const w = ts.writable.getWriter(); w.write('a'); w.write('b'); w.close(); return (await readAll(ts.readable)).join('');`, "A!B!",
		`const ts = new TransformStream(); const w = ts.writable.getWriter(); w.write(1); w.close(); return (await readAll(ts.readable)).join();`, "1",
		`const ts = new TransformStream({flush(c) { c.enqueue('end'); }}); const w = ts.writable.getWriter(); w.close(); return (await readAll(ts.readable)).join();`, "end",
		`const ts = new TransformStream({transform(ch, c) { c.terminate(); }}); const w = ts.writable.getWriter(); const p = w.write(1); const out = await readAll(ts.readable); return out.length + ',' + (await w.closed.catch(e => e.name));`, "0,TypeError",
		`const ts = new TransformStream({transform() { throw new URIError('t'); }}); const w = ts.writable.getWriter(); w.write(1).catch(() => {}); const r = ts.readable.getReader(); return await r.read().catch(e => e.name);`, "URIError",
		// pipeThrough / pipeTo
		`const rs = new ReadableStream({start(c) { 'abc'.split('').forEach(x => c.enqueue(x)); c.close(); }});
		 const out = await readAll(rs.pipeThrough(new TransformStream({transform(ch, c) { c.enqueue(ch + ch); }}))); return out.join();`, "aa,bb,cc",
		`const got = []; const rs = new ReadableStream({start(c) { c.enqueue(1); c.enqueue(2); c.close(); }});
		 const ws = new WritableStream({write(ch) { got.push(ch); }, close() { got.push('closed'); }});
		 await rs.pipeTo(ws); return got.join() + ',' + rs.locked + ',' + ws.locked;`, "1,2,closed,false,false",
		`const rs = new ReadableStream({start(c) { c.error(new SyntaxError('src')); }}); let ab;
		 const ws = new WritableStream({abort(r) { ab = r.name; }}); const r = await rs.pipeTo(ws).catch(e => e.name); return r + ',' + ab;`, "SyntaxError,SyntaxError",
		`const rs = new ReadableStream({start(c) { c.error(new SyntaxError('src')); }}); let ab = 'none';
		 const ws = new WritableStream({abort(r) { ab = r.name; }}); const r = await rs.pipeTo(ws, {preventAbort: true}).catch(e => e.name); return r + ',' + ab;`, "SyntaxError,none",
		`let cancelled; const rs = new ReadableStream({cancel(r) { cancelled = r.name; }}); const ws = new WritableStream({start(c) { c.error(new RangeError('d')); }});
		 const r = await rs.pipeTo(ws).catch(e => e.name); return r + ',' + cancelled;`, "RangeError,RangeError",
		`let cancelled; const rs = new ReadableStream({cancel(r) { cancelled = r.name; }}); const ac = new AbortController();
		 const p = rs.pipeTo(new WritableStream(), {signal: ac.signal}); ac.abort(); const r = await p.catch(e => e.name); return r + ',' + cancelled;`, "AbortError,AbortError",
		`const rs = new ReadableStream(); rs.getReader(); return await rs.pipeTo(new WritableStream()).catch(e => e.name);`, "TypeError",
		`try { new ReadableStream().pipeThrough({readable: 1, writable: 2}); } catch (e) { return e.name; }`, "TypeError",
		// preventClose leaves the destination open
		`const rs = new ReadableStream({start(c) { c.close(); }}); const ws = new WritableStream(); await rs.pipeTo(ws, {preventClose: true}); const w = ws.getWriter(); await w.write(1); return 'open';`, "open",
	)
	noErrors(t, e)
}

func TestStreamsBYOB(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const rs = new ReadableStream({type: 'bytes', pull(c) { const v = c.byobRequest.view; v[0] = 7; v[1] = 8; c.byobRequest.respond(2); }});
		 const r = rs.getReader({mode: 'byob'}); const buf = new Uint8Array(4); const {value, done} = await r.read(buf);
		 return [value.length, value[0], value[1], value.byteOffset, value.buffer.byteLength, buf.byteLength, buf.buffer.detached, done].join();`, "2,7,8,0,4,0,true,false",
		// enqueue into a pending BYOB read copies into the provided buffer
		`let c; const rs = new ReadableStream({type: 'bytes', start(x) { c = x; }}); const r = rs.getReader({mode: 'byob'});
		 const p = r.read(new Uint16Array(2)); c.enqueue(new Uint8Array([1, 0, 2, 0, 3])); const {value} = await p;
		 const rest = await r.read(new Uint8Array(4)); return [value.constructor.name, Array.from(value).join(' '), Array.from(rest.value).join(' ')].join('|');`, "Uint16Array|1 2|3",
		// min
		`let c; const rs = new ReadableStream({type: 'bytes', start(x) { c = x; }}); const r = rs.getReader({mode: 'byob'});
		 const p = r.read(new Uint8Array(4), {min: 3}); let settled = false; p.then(() => settled = true);
		 c.enqueue(new Uint8Array([1, 2])); await flush(); const s1 = settled; c.enqueue(new Uint8Array([3, 4, 5])); const {value} = await p;
		 return [s1, Array.from(value).join('')].join();`, "false,1234",
		`const r = new ReadableStream({type: 'bytes'}).getReader({mode: 'byob'}); return [await r.read(new Uint8Array(0)).catch(e => e.name), await r.read(new Uint8Array(2), {min: 3}).catch(e => e.name), await r.read(new Uint8Array(2), {min: 0}).catch(e => e.name)].join();`, "TypeError,RangeError,TypeError",
		`try { new ReadableStream().getReader({mode: 'byob'}); } catch (e) { return e.name; }`, "TypeError",
		// default reader on a byte stream gets Uint8Arrays; enqueue transfers the buffer
		`let c; const rs = new ReadableStream({type: 'bytes', start(x) { c = x; }}); const u = new Uint8Array([9, 9]); c.enqueue(u); c.close();
		 const out = await readAll(rs); return [u.byteLength, out.length, out[0].constructor.name, out[0].join('')].join();`, "0,1,Uint8Array,99",
		// autoAllocateChunkSize gives a byobRequest to default readers
		`const rs = new ReadableStream({type: 'bytes', autoAllocateChunkSize: 16, pull(c) { const v = c.byobRequest.view; v[0] = 42; c.byobRequest.respond(1); c.close(); }});
		 const out = await readAll(rs); return out.map(x => x.length + ':' + x[0]).join();`, "1:42",
		// closing with a pending BYOB read: respond(0) completes it with done
		`let c; const rs = new ReadableStream({type: 'bytes', start(x) { c = x; }}); const r = rs.getReader({mode: 'byob'}); const p = r.read(new Uint8Array(3));
		 await flush(); c.close(); c.byobRequest.respond(0); const res = await p; return [res.done, res.value.length, res.value.buffer.byteLength].join();`, "true,0,3",
		// respondWithNewView
		`const rs = new ReadableStream({type: 'bytes', pull(c) { const v = c.byobRequest.view; const nv = new Uint8Array(v.buffer, v.byteOffset, 1); nv[0] = 5; c.byobRequest.respondWithNewView(nv); }});
		 const res = await rs.getReader({mode: 'byob'}).read(new Uint8Array(3)); return Array.from(res.value).join();`, "5",
		// invalidated byobRequest
		`let req; const rs = new ReadableStream({type: 'bytes', pull(c) { req = c.byobRequest; req.respond(1); }}); await rs.getReader({mode: 'byob'}).read(new Uint8Array(1));
		 try { req.respond(1); } catch (e) { return e.name + ',' + req.view; }`, "TypeError,null",
	)
	noErrors(t, e)
}

func TestStreamsAsyncIterAndFrom(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const rs = new ReadableStream({start(c) { c.enqueue(1); c.enqueue(2); c.close(); }}); const out = []; for await (const x of rs) out.push(x); return out.join() + ',' + rs.locked;`, "1,2,false",
		// breaking out cancels the stream (unless preventCancel)
		`let reason = 'none'; const rs = new ReadableStream({start(c) { c.enqueue(1); c.enqueue(2); }, cancel(r) { reason = String(r); }}); for await (const x of rs) break; return reason + ',' + rs.locked;`, "undefined,false",
		`let reason = 'none'; const rs = new ReadableStream({start(c) { c.enqueue(1); c.enqueue(2); }, cancel(r) { reason = String(r); }}); for await (const x of rs.values({preventCancel: true})) break; const r = rs.getReader(); return reason + ',' + (await r.read()).value;`, "none,2",
		`const it = new ReadableStream().values(); return [Object.prototype.toString.call(it), typeof it.next, typeof it.return, Object.getPrototypeOf(Object.getPrototypeOf(it)) === Object.getPrototypeOf(Object.getPrototypeOf(async function*(){}.prototype))].join();`, "[object ReadableStream AsyncIterator],function,function,true",
		`const it = new ReadableStream({start(c) { c.error(new SyntaxError('i')); }})[Symbol.asyncIterator](); const r = await it.next().catch(e => e.name); const d = await it.next(); return r + ',' + d.done;`, "SyntaxError,true",
		// from()
		`return (await readAll(ReadableStream.from([1, 2, 3]))).join();`, "1,2,3",
		`async function* g() { yield 'x'; yield 'y'; } return (await readAll(ReadableStream.from(g()))).join();`, "x,y",
		`return (await readAll(ReadableStream.from([Promise.resolve('p'), 'q']))).join();`, "p,q",
		`try { ReadableStream.from(5); } catch (e) { return e.name; }`, "TypeError",
		`let closed = false; function* g() { try { yield 1; yield 2; } finally { closed = true; } } const rs = ReadableStream.from(g()); const r = rs.getReader(); await r.read(); await r.cancel('c'); return closed;`, "true",
		`const rs = ReadableStream.from({[Symbol.asyncIterator]() { return {next() { return Promise.resolve(42); }}; }}); return await rs.getReader().read().catch(e => e.name);`, "TypeError",
	)
	noErrors(t, e)
}

func TestStreamsText(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const ts = new TextDecoderStream(); const w = ts.writable.getWriter(); const bytes = new TextEncoder().encode('héllo €');
		 for (const b of bytes) w.write(new Uint8Array([b])); w.close(); return (await readAll(ts.readable)).join('');`, "héllo €",
		`const ts = new TextDecoderStream('utf-8', {fatal: true}); const w = ts.writable.getWriter(); w.write(new Uint8Array([0xe2, 0x82])); w.close().catch(() => {});
		 return await readAll(ts.readable).catch(e => e.name);`, "TypeError",
		`const ts = new TextDecoderStream(); const w = ts.writable.getWriter(); w.write(new Uint8Array([0xf0, 0x9f])); w.close(); return escape((await readAll(ts.readable)).join(''));`, "%uFFFD",
		`const ts = new TextDecoderStream(); const w = ts.writable.getWriter(); w.write('str').catch(() => {}); return await ts.readable.getReader().read().catch(e => e.name);`, "TypeError",
		`const ts = new TextEncoderStream(); const w = ts.writable.getWriter(); w.write('\ud83d'); w.write('\ude00a'); w.write(''); w.close();
		 const out = await readAll(ts.readable); return out.map(u => Array.from(u).join(' ')).join('|');`, "240 159 152 128 97",
		`const ts = new TextEncoderStream(); const w = ts.writable.getWriter(); w.write('a\ud83d'); w.close(); const out = await readAll(ts.readable); return out.map(u => Array.from(u).join(' ')).join('|');`, "97|239 191 189",
		`const d = new TextDecoderStream('utf-16le', {fatal: true, ignoreBOM: true}); return [d.encoding, d.fatal, d.ignoreBOM, new TextEncoderStream().encoding].join();`, "utf-16le,true,true,utf-8",
		`try { new TextDecoderStream('nope'); } catch (e) { return e.name; }`, "RangeError",
		`const rs = new ReadableStream({start(c) { c.enqueue('ab'); c.enqueue('c'); c.close(); }}); return (await readAll(rs.pipeThrough(new TextEncoderStream()).pipeThrough(new TextDecoderStream()))).join('');`, "abc",
	)
	noErrors(t, e)
}

func TestStreamsCompression(t *testing.T) {
	e := streamsEnv(t)
	e.Eval(`
window.roundTrip = async function (fmt, data, split) {
  const cs = new CompressionStream(fmt), w = cs.writable.getWriter(); w.write(data); w.close();
  const comp = await bytesOf(cs.readable);
  const ds = new DecompressionStream(fmt), dw = ds.writable.getWriter();
  for (let i = 0; i < comp.length; i += split) dw.write(comp.subarray(i, i + split)); dw.close();
  const out = await bytesOf(ds.readable);
  return [comp.length > 0, out.length, out.every((b, i) => b === data[i])].join();
};
window.inflate = async function (fmt, bytes) {
  const ds = new DecompressionStream(fmt), w = ds.writable.getWriter(); w.write(bytes).catch(() => {}); w.close().catch(() => {});
  try { return Array.from(await bytesOf(ds.readable)).join(' '); } catch (e) { return e.name; }
};
window.big = new Uint8Array(300000); for (let i = 0; i < big.length; i++) big[i] = (i * 7) % 251;
`)
	streamCheck(t, e,
		`return await roundTrip('gzip', new TextEncoder().encode('hello hello hello'), 1000);`, "true,17,true",
		`return await roundTrip('deflate', big, 7);`, "true,300000,true",
		`return await roundTrip('deflate-raw', big, 100000);`, "true,300000,true",
		`return await roundTrip('gzip', new Uint8Array(0), 1);`, "true,0,true",
		// header bytes
		`const cs = new CompressionStream('gzip'); const w = cs.writable.getWriter(); w.write(new Uint8Array([1])); w.close(); const b = await bytesOf(cs.readable); return [b[0], b[1], b[2]].join();`, "31,139,8",
		`const cs = new CompressionStream('deflate'); const w = cs.writable.getWriter(); w.close(); const b = await bytesOf(cs.readable); return [b[0] & 0x0f, ((b[0] << 8) | b[1]) % 31].join();`, "8,0",
		// raw deflate "a" (stored/fixed) -> 0x4b 0x04 0x00
		`return await inflate('deflate-raw', new Uint8Array([0x4b, 0x04, 0x00]));`, "97",
		// truncated input and trailing garbage are TypeErrors
		`return await inflate('deflate-raw', new Uint8Array([0x4b, 0x04]));`, "TypeError",
		`return await inflate('deflate-raw', new Uint8Array([0x4b, 0x04, 0x00, 0x00]));`, "TypeError",
		`return await inflate('gzip', new Uint8Array([1, 2, 3, 4]));`, "TypeError",
		`return await inflate('gzip', new Uint8Array(0));`, "TypeError",
		`const cs = new CompressionStream('gzip'); const w = cs.writable.getWriter(); w.write(new Uint8Array([5])); w.close(); const b = await bytesOf(cs.readable);
		 const two = new Uint8Array(b.length * 2); two.set(b); two.set(b, b.length); return await inflate('gzip', two);`, "TypeError",
		`const cs = new CompressionStream('deflate'); const w = cs.writable.getWriter(); w.write(new Uint8Array([5])); w.close(); const b = await bytesOf(cs.readable); b[b.length - 1] ^= 1; return await inflate('deflate', b);`, "TypeError",
		`try { new CompressionStream('brotli2'); } catch (e) { return e.name; }`, "TypeError",
		`const cs = new CompressionStream('gzip'); const w = cs.writable.getWriter(); w.write('str').catch(() => {}); return await cs.readable.getReader().read().catch(e => e.name);`, "TypeError",
		// output is chunked (at most 64 KiB per chunk)
		`const z = new Uint8Array(1 << 20); const cs = new CompressionStream('gzip'); const w = cs.writable.getWriter(); w.write(z); w.close(); const comp = await bytesOf(cs.readable);
		 const ds = new DecompressionStream('gzip'); const dw = ds.writable.getWriter(); dw.write(comp); dw.close(); const chunks = await readAll(ds.readable);
		 return [chunks.length >= 16, Math.max(...chunks.map(c => c.length)) <= 65536, chunks.reduce((a, c) => a + c.length, 0)].join();`, "true,true,1048576",
	)
	noErrors(t, e)
}

func TestStreamsFetchBody(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`const r = new Response('hello'); const b = r.body; return [b instanceof ReadableStream, b === r.body, r.bodyUsed, String(new Response(null).body), String(new Response().body)].join();`, "true,true,false,null,null",
		`const r = new Response('hello'); const out = await bytesOf(r.body); return [new TextDecoder().decode(out), r.bodyUsed].join();`, "hello,true",
		`const r = new Response('x'); r.body.getReader(); return await r.text().catch(e => e.name);`, "TypeError",
		`const r = new Response('x'); await r.text(); return [r.bodyUsed, r.body.locked, await r.text().catch(e => e.name)].join();`, "true,true,TypeError",
		`const rs = new ReadableStream({start(c) { c.enqueue(new TextEncoder().encode('st')); c.enqueue(new TextEncoder().encode('ream')); c.close(); }});
		 const r = new Response(rs); return [r.body === rs, await r.text(), r.bodyUsed].join();`, "true,stream,true",
		`const rs = new ReadableStream({start(c) { c.enqueue('notbytes'); c.close(); }}); return await new Response(rs).text().catch(e => e.name);`, "TypeError",
		`const rs = new ReadableStream(); rs.getReader(); try { new Response(rs); } catch (e) { return e.name; }`, "TypeError",
		`const r = new Response('clone me'); const b0 = r.body; const c = r.clone(); return [await c.text(), await r.text(), r.body !== b0].join();`, "clone me,clone me,true",
		`const rs = new ReadableStream({start(c) { c.enqueue(new Uint8Array([104, 105])); c.close(); }}); const r = new Response(rs); const c = r.clone(); return [await r.text(), await c.text()].join();`, "hi,hi",
		`const r = new Response('j'); await r.body.getReader().read(); try { r.clone(); } catch (e) { return e.name + r.bodyUsed; }`, "TypeErrortrue",
		`const big = 'x'.repeat(200000); const chunks = await readAll(new Response(big).body); return [chunks.length > 1, chunks.every(c => c.length <= 65536), chunks.reduce((a, c) => a + c.length, 0)].join();`, "true,true,200000",
		`const r = new Response('byob!'); const rd = r.body.getReader({mode: 'byob'}); const v = await rd.read(new Uint8Array(3)); return new TextDecoder().decode(v.value);`, "byo",
		`return await new Response(new Blob(['bl', 'ob']).stream()).text();`, "blob",
		`const s = new Blob(['abc']).stream(); const [x] = await readAll(s); return [x.constructor.name, x.join()].join();`, "Uint8Array,97,98,99",
		// Request with a stream body
		`try { new Request('http://example.test/', {method: 'POST', body: new ReadableStream()}); } catch (e) { return e.name; }`, "TypeError",
		`const rs = new ReadableStream({start(c) { c.enqueue(new Uint8Array([65])); c.close(); }}); const q = new Request('http://example.test/', {method: 'POST', body: rs, duplex: 'half'});
		 const same = q.body === rs; const c = q.clone(); return [same, q.body !== rs, await q.text(), await c.text(), q.bodyUsed].join();`, "true,true,A,A,true",
		`const q = new Request('http://example.test/', {method: 'POST', body: 'abc'}); return [q.body instanceof ReadableStream, String(new Request('http://example.test/').body)].join();`, "true,null",
	)
	noErrors(t, e)
}

func TestStreamsHostile(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		// PerformPromiseThen does not go through a patched Promise.prototype.then
		`const orig = Promise.prototype.then; let calls = 0; Promise.prototype.then = function (a, b) { calls++; return orig.call(this, a, b); };
		 try { const rs = new ReadableStream({start(c) { c.enqueue(1); c.close(); }}); const r = rs.getReader(); const x = await r.read(); const y = await r.read();
		   const p = new ReadableStream({start(c) { c.enqueue(3); c.close(); }}).pipeTo(new WritableStream()); await p;
		   const [b1, b2] = new ReadableStream({start(c) { c.enqueue(4); c.close(); }}).tee(); const z = await b2.getReader().read();
		   const n = calls; Promise.prototype.then = orig;
		   // one call: the test harness's own .then on this async function
		   return [x.value, y.done, z.value, n].join(); } finally { Promise.prototype.then = orig; }`, "1,true,4,1",
		// queue cap: the stream errors with a RangeError
		`let c; const rs = new ReadableStream({start(x) { c = x; }}, {highWaterMark: 0}); let err; try { for (let i = 0; i < 300000; i++) c.enqueue(i); } catch (e) { err = e.name; }
		 return err + ',' + (await rs.getReader().closed.catch(e => e.name));`, "RangeError,RangeError",
		// pending read requests are capped
		`const r = new ReadableStream().getReader(); let last; for (let i = 0; i < 270000; i++) { last = r.read(); last.catch(() => {}); } return await last.catch(e => e.name);`, "RangeError",
		// long tee and pipeThrough chains
		`let c; let s = new ReadableStream({start(x) { c = x; }}); const root = s; for (let i = 0; i < 2000; i++) s = s.tee()[0]; c.enqueue('deep'); c.close(); return (await readAll(s)).join();`, "deep",
		`let s = new ReadableStream({start(c) { c.enqueue(1); c.close(); }}); for (let i = 0; i < 500; i++) s = s.pipeThrough(new TransformStream({transform(ch, c) { c.enqueue(ch + 1); }})); return (await readAll(s)).join();`, "501",
		// brand checks and bad arguments never crash
		// (promise-returning operations reject on a bad `this`: WebIDL)
		`const out = []; const tryit = (f) => { try { const v = f(); if (v instanceof Promise) v.catch(() => {}); out.push(v instanceof Promise ? 'P' : 'ok'); } catch (e) { out.push(e.name); } };
		 tryit(() => ReadableStream.prototype.getReader.call({})); tryit(() => Object.getOwnPropertyDescriptor(ReadableStream.prototype, 'locked').get.call(ReadableStream.prototype));
		 tryit(() => ReadableStreamBYOBReader.prototype.read.call(new ReadableStream().getReader(), new Uint8Array(1))); tryit(() => new ReadableStreamBYOBReader({}));
		 tryit(() => new ReadableStreamDefaultReader(5)); tryit(() => WritableStreamDefaultWriter.prototype.write.call(1)); tryit(() => new TransformStream({transform: 5}));
		 tryit(() => new ReadableStream({pull: 'x'})); tryit(() => new ReadableStream({type: 'bytes', autoAllocateChunkSize: 0})); tryit(() => new ReadableStream({type: 'bytes', autoAllocateChunkSize: -1}));
		 return out.join();`, "TypeError,TypeError,P,TypeError,TypeError,P,TypeError,TypeError,TypeError,TypeError",
		`let req; const rs = new ReadableStream({type: 'bytes', pull(c) { req = c.byobRequest; }}); const r = rs.getReader({mode: 'byob'}); r.read(new Uint8Array(4)); await flush();
		 const out = []; for (const f of [() => req.respond(5), () => req.respondWithNewView(new Uint8Array(2)), () => req.respondWithNewView(new Uint8Array(req.view.buffer, 1, 1)), () => req.respond(1e300), () => req.respondWithNewView({})]) { try { f(); out.push('ok'); } catch (e) { out.push(e.name); } }
		 return out.join();`, "RangeError,RangeError,RangeError,TypeError,TypeError",
		`const rs = new ReadableStream({type: 'bytes', autoAllocateChunkSize: 2 ** 52}); return await rs.getReader().read().catch(e => e.name);`, "RangeError",
		// cloning a Response whose stream has an uncloneable chunk errors both branches
		`const r = new Response(new ReadableStream({start(c) { c.enqueue(() => 1); }})); const c = r.clone(); return [await r.text().catch(e => e.name), await c.text().catch(e => e.name)].join();`, "DataCloneError,DataCloneError",
		// a decompression bomb does not inflate ahead of the reader
		`const z = new Uint8Array(8 << 20); const cs = new CompressionStream('deflate'); const cw = cs.writable.getWriter(); cw.write(z); cw.close(); const comp = await bytesOf(cs.readable);
		 const ds = new DecompressionStream('deflate'); const w = ds.writable.getWriter(); let settled = false; w.write(comp).then(() => settled = true);
		 const r = ds.readable.getReader(); const first = await r.read(); await flush(); await flush(); const s1 = settled;
		 let n = first.value.length; for (;;) { const {value, done} = await r.read(); if (done) break; n += value.length; if (n >= (8 << 20)) break; } 
		 return [comp.length < 20000, first.value.length <= 65536, s1, n].join();`, "true,true,false,8388608",
	)
	noErrors(t, e)
}
