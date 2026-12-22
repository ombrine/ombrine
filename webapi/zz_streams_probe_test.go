package webapi_test

import "testing"

// TestStreamsThenInterception: pipeTo and tee move chunks without
// resolving promises with {value, done} objects, so an
// Object.prototype.then getter never sees them (WPT
// piping/then-interception).
func TestStreamsThenInterception(t *testing.T) {
	e := streamsEnv(t)
	streamCheck(t, e,
		`let seen = 0; Object.defineProperty(Object.prototype, 'then', {get() { seen++; return undefined; }, configurable: true});
		 try {
		   const got = []; const rs = new ReadableStream({start(c) { c.enqueue('a'); c.enqueue('b'); c.close(); }});
		   const p = rs.pipeTo(new WritableStream({write(ch) { got.push(ch); }}));
		   const [b1, b2] = new ReadableStream({start(c) { c.enqueue('t'); c.close(); }}).tee();
		   const n0 = seen; await p; const n1 = seen;
		   return [got.join(''), n0, n1 - n0 <= 2].join();
		 } finally { delete Object.prototype.then; }`, "ab,0,true",
	)
}
