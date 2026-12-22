package webapi_test

import (
	"testing"
	"time"

	"browser/webapi/webapitest"
)

func locksEnv(t *testing.T, origin string) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: origin + "/"})
}

// WPT web-locks: lock grant order, shared/exclusive, held until the
// callback's promise settles.
func TestLocksBasic(t *testing.T) {
	e := locksEnv(t, "https://locks-basic.test")
	e.Run(`
	  var log = [], rel = {};
	  const held = (tag) => (lock) => { log.push(tag + ':' + lock.name + ':' + lock.mode); return new Promise(r => rel[tag] = r); };
	  navigator.locks.request('L', held('A')).then(v => log.push('A-done:' + v));
	  navigator.locks.request('L', {mode: 'shared'}, held('B'));
	  navigator.locks.request('L', {mode: 'shared'}, held('C'));
	  navigator.locks.request('L', held('D'));
	  navigator.locks.request('other', held('E'));
	  log.push('sync');
	`)
	e.RunTasks()
	check(t, e, `log.join()`, "sync,A:L:exclusive,E:other:exclusive")
	e.Run(`rel.A(42)`)
	e.RunTasks()
	check(t, e, `log.join()`, "sync,A:L:exclusive,E:other:exclusive,A-done:42,B:L:shared,C:L:shared")
	e.Run(`var q; navigator.locks.query().then(s => q = s)`)
	e.RunTasks()
	check(t, e,
		`q.held.map(l => l.name + '/' + l.mode).join()`, "other/exclusive,L/shared,L/shared",
		`q.pending.map(l => l.name + '/' + l.mode).join()`, "L/exclusive",
		`typeof q.held[0].clientId == 'string' && q.held[0].clientId.length > 0 && q.held[0].clientId === q.pending[0].clientId`, "true",
	)
	e.Run(`rel.B(); rel.C()`)
	e.RunTasks()
	check(t, e, `log.slice(-1)[0]`, "D:L:exclusive")
	e.Run(`rel.D(); rel.E()`)
	e.RunTasks()
	e.Run(`navigator.locks.query().then(s => q = s)`)
	e.RunTasks()
	check(t, e, `q.held.length + ',' + q.pending.length`, "0,0")
	noErrors(t, e)
}

func TestLocksOptions(t *testing.T) {
	e := locksEnv(t, "https://locks-opts.test")
	e.Run(`
	  var log = [], rel;
	  const res = (p, tag) => p.then(v => log.push(tag + ':ok:' + v), e => log.push(tag + ':' + e.name));
	  res(navigator.locks.request('-x', () => 1), 'dash');
	  res(navigator.locks.request('x', {steal: true, ifAvailable: true}, () => 1), 'steal+if');
	  res(navigator.locks.request('x', {steal: true, mode: 'shared'}, () => 1), 'steal+shared');
	  res(navigator.locks.request('x', {signal: new AbortController().signal, ifAvailable: true}, () => 1), 'signal+if');
	  res(navigator.locks.request('x', {mode: 'bogus'}, () => 1), 'mode');
	  res(navigator.locks.request('x'), 'nocb');
	  res(navigator.locks.request('x', {}), 'nocb2');
	  res(navigator.locks.request('x', {signal: AbortSignal.abort()}, () => 1), 'aborted');
	  res(navigator.locks.request('x', {signal: 1}, () => 1), 'badsignal');
	  res(navigator.locks.request('L', l => new Promise(r => rel = r)), 'first');
	  res(navigator.locks.request('L', {ifAvailable: true}, l => 'if:' + l), 'ifavail');
	  res(navigator.locks.request('free', {ifAvailable: true}, l => 'if:' + l.name), 'ifavail2');
	  const ac = new AbortController();
	  res(navigator.locks.request('L', {signal: ac.signal}, l => 'never'), 'signal');
	  res(navigator.locks.request('L', () => { throw new TypeError('boom') }), 'throws');
	  ac.abort();
	`)
	e.RunTasks()
	e.Run(`log.push('--'); res(navigator.locks.request('L', {steal: true}, l => 'stolen-by-me'), 'steal')`)
	e.RunTasks()
	check(t, e, `log.join()`, "dash:NotSupportedError,steal+if:NotSupportedError,steal+shared:NotSupportedError,signal+if:NotSupportedError,mode:TypeError,nocb:TypeError,nocb2:TypeError,aborted:AbortError,badsignal:TypeError,signal:AbortError,ifavail:ok:if:null,ifavail2:ok:if:free,--,first:AbortError,steal:ok:stolen-by-me,throws:TypeError")
	e.Run(`rel('late')`)
	e.RunTasks()
	check(t, e, `log.length`, "16")
	check(t, e,
		`String(navigator.locks) + typeof Lock + typeof LockManager + (navigator.locks === navigator.locks)`, "[object LockManager]functionfunctiontrue",
		`try { new Lock() } catch (e) { e.name }`, "TypeError",
		`LockManager.prototype.request.length + ',' + LockManager.prototype.query.length`, "2,0",
	)
}

func TestLocksInsecureContext(t *testing.T) {
	e := locksEnv(t, "http://insecure.test")
	check(t, e, `typeof navigator.locks + typeof LockManager + typeof Lock + ('locks' in navigator)`, "undefinedundefinedundefinedfalse")
	l := locksEnv(t, "http://localhost:8000")
	check(t, l, `typeof navigator.locks`, "object")
}

// One lock manager per origin is shared across windows; closing a window
// releases its locks and drops its pending requests.
func TestLocksAcrossWindows(t *testing.T) {
	a := locksEnv(t, "https://locks-shared.test")
	b := locksEnv(t, "https://locks-shared.test")
	c := locksEnv(t, "https://locks-other.test")
	a.Run(`var log = []; navigator.locks.request('S', l => { log.push('a'); return new Promise(() => {}) }); navigator.locks.request('T', l => new Promise(() => {}))`)
	a.RunTasks()
	b.Run(`var log = []; navigator.locks.request('S', l => { log.push('b'); return 'x' }); navigator.locks.request('T', {ifAvailable: true}, l => log.push('T:' + l))`)
	c.Run(`var log = []; navigator.locks.request('S', l => { log.push('c') })`)
	b.RunTasks()
	c.RunTasks()
	check(t, a, `log.join()`, "a")
	check(t, b, `log.join()`, "T:null")
	check(t, c, `log.join()`, "c")
	b.Run(`var q; navigator.locks.query().then(s => q = s)`)
	b.RunTasks()
	check(t, b, `q.held.map(x => x.name).sort().join() + '|' + q.pending.map(x => x.name).join()`, "S,T|S")
	// a's window goes away: its locks are released, b gets S
	a.W.Close()
	if !b.Wait(5*time.Second, func() bool {
		v, _ := b.W.Eval(`log.join()`)
		s, _ := b.W.Runtime().ToString(v)
		return s == "T:null,b"
	}) {
		v, _ := b.W.Eval(`log.join()`)
		t.Fatalf("b did not get the lock after a closed: %v", v.Export())
	}
	b.Run(`navigator.locks.query().then(s => q = s)`)
	b.RunTasks()
	check(t, b, `q.held.length + ',' + q.pending.length`, "0,0")
}

// Untrusted input: many pending requests are bounded per window.
func TestLocksBounded(t *testing.T) {
	e := locksEnv(t, "https://locks-bound.test")
	e.Run(`
	  var errs = 0, okc = 0;
	  navigator.locks.request('B', () => new Promise(() => {}));
	  for (let i = 0; i < 1100; i++) navigator.locks.request('B', () => 1).then(() => okc++, e => { if (e.name == 'QuotaExceededError') errs++ });
	`)
	e.RunTasks()
	check(t, e, `errs > 0 && okc == 0`, "true")
}
