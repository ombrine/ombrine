package webapi_test

import (
	"testing"

	"browser/profile/idb"
	"browser/webapi"
	"browser/webapi/webapitest"
)

func idbEnv(t *testing.T) *webapitest.Env {
	t.Helper()
	return webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "https://idb.test/"})
}

func TestIDBBasicFlow(t *testing.T) {
	e := idbEnv(t)
	e.Run(`
	  var log = [];
	  var req = indexedDB.open('db1', 2);
	  req.onupgradeneeded = (ev) => {
	    log.push('upgrade:' + ev.oldVersion + '->' + ev.newVersion);
	    var db = req.result;
	    var s = db.createObjectStore('s', {keyPath: 'id'});
	    s.createIndex('byName', 'name');
	    s.put({id: 1, name: 'b'});
	    s.put({id: 2, name: 'a'});
	    req.transaction.oncomplete = () => log.push('vc-complete');
	  };
	  req.onsuccess = () => {
	    log.push('success:' + req.result.version);
	    var db = req.result;
	    var tx = db.transaction('s', 'readwrite');
	    var st = tx.objectStore('s');
	    st.get(1).onsuccess = (e) => log.push('get1:' + e.target.result.name);
	    st.index('byName').getAll().onsuccess = (e) => log.push('idx:' + e.target.result.map(x => x.id).join());
	    st.add({id: 1}).onerror = (e) => { log.push('add-err:' + e.target.error.name); e.preventDefault(); };
	    st.openCursor(null, 'prev').onsuccess = (e) => {
	      var c = e.target.result;
	      if (c) { log.push('cur:' + c.key); c.continue(); } else log.push('cur-end');
	    };
	    tx.oncomplete = () => log.push('complete');
	  };
	  log.push('sync');
	`)
	e.RunTasks()
	check(t, e, `log.join()`, "sync,upgrade:0->2,vc-complete,success:2,get1:b,idx:2,1,add-err:ConstraintError,cur:2,cur:1,cur-end,complete")
	noErrors(t, e)
}

// testharness-style helper: runs async JS that sets window.done and
// collects failures in window.fails.
func idbRun(t *testing.T, e *webapitest.Env, src string) {
	t.Helper()
	e.Run(`var fails = [], done = false;
	  function assert_equals(a, b, m) { if (a !== b) fails.push((m || '') + ': got ' + String(a) + ', want ' + String(b)); }
	  function assert_throws(name, f, m) { try { f(); fails.push((m || '') + ': did not throw ' + name); } catch (e) { if (e.name !== name) fails.push((m || '') + ': threw ' + e.name + ', want ' + name); } }
	  function deleteAll(names, then) { let n = names.length; if (!n) return then(); names.forEach(x => indexedDB.deleteDatabase(x).onsuccess = () => { if (--n == 0) then(); }); }
	` + src)
	for i := 0; i < 50; i++ {
		e.RunTasks()
		e.Advance(10 * 1e6)
		if e.W.Runtime().ToBoolean(e.Eval(`done`)) {
			break
		}
	}
	check(t, e, `done`, "true", `fails.join('\n')`, "")
	noErrors(t, e)
}

// Event order of an upgrade with another connection open: versionchange
// on the old connection, blocked, then upgradeneeded once it closes.
func TestIDBUpgradeEventOrder(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  var log = [];
	  var r1 = indexedDB.open('ev', 1);
	  r1.onupgradeneeded = (ev) => { log.push('up1:' + ev.oldVersion + ':' + ev.newVersion + ':' + r1.transaction.mode); };
	  r1.onsuccess = () => {
	    var db1 = r1.result;
	    db1.onversionchange = (ev) => { log.push('vc:' + ev.oldVersion + ':' + ev.newVersion); setTimeout(() => { db1.close(); log.push('closed'); }, 0); };
	    var r2 = indexedDB.open('ev', 2);
	    r2.onblocked = (ev) => log.push('blocked:' + ev.oldVersion + ':' + ev.newVersion);
	    r2.onupgradeneeded = (ev) => log.push('up2:' + ev.oldVersion + ':' + ev.newVersion);
	    r2.onsuccess = () => {
	      log.push('ok2:' + r2.result.version);
	      r2.result.close();
	      var d = indexedDB.deleteDatabase('ev');
	      d.onsuccess = (ev) => { log.push('deleted:' + ev.oldVersion + ':' + ev.newVersion); assert_equals(log.join(), 'up1:0:1:versionchange,vc:1:2,blocked:1:2,closed,up2:1:2,ok2:2,deleted:2:null'); done = true; };
	    };
	  };
	`)
}

// Transactions are active only during the task that created them and
// their request callbacks; they auto-commit afterwards.
func TestIDBTransactionLifetime(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  var r = indexedDB.open('life', 1);
	  r.onupgradeneeded = () => r.result.createObjectStore('s');
	  r.onsuccess = () => {
	    var db = r.result;
	    var tx = db.transaction('s', 'readwrite');
	    var s = tx.objectStore('s');
	    var log = [];
	    s.put(1, 'a').onsuccess = () => { log.push('put-a'); s.put(2, 'b').onsuccess = () => log.push('put-b'); };
	    Promise.resolve().then(() => { s.put(3, 'c'); log.push('microtask-ok'); });
	    setTimeout(() => assert_throws('TransactionInactiveError', () => s.put(4, 'd'), 'after task'), 0);
	    tx.oncomplete = () => {
	      log.push('complete');
	      assert_equals(log.join(), 'microtask-ok,put-a,put-b,complete');
	      assert_throws('InvalidStateError', () => tx.objectStore('s'), 'finished');
	      var rt = db.transaction('s').objectStore('s').getAll();
	      rt.onsuccess = () => { assert_equals(rt.result.join(), '1,2,3'); db.close(); deleteAll(['life'], () => done = true); };
	    };
	  };
	`)
}

func TestIDBKeysAndCursors(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  assert_equals(indexedDB.cmp(1, '1'), -1, 'number < string');
	  assert_equals(indexedDB.cmp(new Date(0), 1e10), 1, 'date > number');
	  assert_equals(indexedDB.cmp('b', new Uint8Array([0])), -1, 'string < binary');
	  assert_equals(indexedDB.cmp(new ArrayBuffer(1), []), -1, 'binary < array');
	  assert_equals(indexedDB.cmp([1, 2], [1, 2]), 0);
	  assert_equals(indexedDB.cmp([1], [1, 0]), -1);
	  assert_equals(indexedDB.cmp(-0, 0), 0);
	  assert_throws('DataError', () => indexedDB.cmp(NaN, 1), 'NaN');
	  assert_throws('DataError', () => indexedDB.cmp({}, 1), 'object');
	  var cyc = []; cyc.push(cyc);
	  assert_throws('DataError', () => indexedDB.cmp(cyc, 1), 'cycle');
	  assert_equals(IDBKeyRange.bound(1, 5, true).includes(1), false);
	  assert_equals(IDBKeyRange.lowerBound(3).upperOpen, true);
	  assert_throws('DataError', () => IDBKeyRange.bound(5, 1), 'bad bound');

	  var r = indexedDB.open('cur', 1);
	  r.onupgradeneeded = () => {
	    var s = r.result.createObjectStore('s', {keyPath: ['a', 'b']});
	    s.createIndex('a', 'a');
	    s.createIndex('tags', 'tags', {multiEntry: true});
	    s.add({a: 2, b: 1, tags: ['x', 'y']});
	    s.add({a: 1, b: 2, tags: ['y']});
	    s.add({a: 1, b: 1, tags: ['y', 'y', 'z']});
	    s.add({a: 3, b: 0, tags: []});
	  };
	  r.onsuccess = () => {
	    var db = r.result;
	    var s = db.transaction('s').objectStore('s');
	    var out = {};
	    function walk(name, req, f) {
	      out[name] = [];
	      req.onsuccess = () => { var c = req.result; if (!c) return; out[name].push(f(c)); c.continue(); };
	    }
	    walk('pk', s.openCursor(), c => c.primaryKey.join(':'));
	    walk('prev', s.openKeyCursor(null, 'prev'), c => c.key.join(':'));
	    walk('a-nextunique', s.index('a').openCursor(null, 'nextunique'), c => c.key + '=' + c.primaryKey.join(':'));
	    walk('a-prevunique', s.index('a').openCursor(null, 'prevunique'), c => c.key + '=' + c.primaryKey.join(':'));
	    walk('tags', s.index('tags').openKeyCursor(), c => c.key + '=' + c.primaryKey.join(':'));
	    walk('range', s.index('a').openCursor(IDBKeyRange.bound(1, 2, false, true)), c => c.value.b);
	    var adv = s.openCursor(); var advLog = []; var first = true;
	    adv.onsuccess = () => { var c = adv.result; if (!c) return; advLog.push(c.key.join(':')); if (first) { first = false; c.advance(2); } else c.continue(); };
	    var cpk = s.index('tags').openCursor(); var cpkLog = []; var jumped = false;
	    cpk.onsuccess = () => { var c = cpk.result; if (!c) return; cpkLog.push(c.key + '=' + c.primaryKey.join(':')); if (!jumped) { jumped = true; c.continuePrimaryKey('y', [2, 1]); } else c.continue(); };
	    s.transaction.oncomplete = () => {
	      assert_equals(out.pk.join(), '1:1,1:2,2:1,3:0', 'pk');
	      assert_equals(out.prev.join(), '3:0,2:1,1:2,1:1', 'prev');
	      assert_equals(out['a-nextunique'].join(), '1=1:1,2=2:1,3=3:0', 'nextunique');
	      assert_equals(out['a-prevunique'].join(), '3=3:0,2=2:1,1=1:1', 'prevunique');
	      assert_equals(out.tags.join(), 'x=2:1,y=1:1,y=1:2,y=2:1,z=1:1', 'multiEntry');
	      assert_equals(out.range.join(), '1,2', 'range');
	      assert_equals(advLog.join(), '1:1,2:1,3:0', 'advance');
	      assert_equals(cpkLog.join(), 'x=2:1,y=2:1,z=1:1', 'continuePrimaryKey');
	      db.close(); deleteAll(['cur'], () => done = true);
	    };
	  };
	`)
}

func TestIDBErrorsAndUpdate(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  var r = indexedDB.open('err', 1);
	  r.onupgradeneeded = () => {
	    var db = r.result;
	    var s = db.createObjectStore('s', {autoIncrement: true, keyPath: 'id'});
	    s.createIndex('u', 'u', {unique: true});
	    assert_throws('ConstraintError', () => db.createObjectStore('s'), 'dup store');
	    assert_throws('SyntaxError', () => db.createObjectStore('t', {keyPath: 'a b'}), 'bad keyPath');
	    assert_throws('InvalidAccessError', () => db.createObjectStore('t', {keyPath: '', autoIncrement: true}), 'empty keyPath + autoIncrement');
	    assert_throws('DataCloneError', () => s.put({f() {}}), 'function value');
	    assert_throws('DataError', () => s.put({id: {}}), 'invalid inline key');
	  };
	  r.onsuccess = () => {
	    var db = r.result;
	    assert_throws('NotFoundError', () => db.transaction('nope'), 'unknown store');
	    assert_throws('InvalidAccessError', () => db.transaction([]), 'empty scope');
	    var tx = db.transaction('s', 'readwrite');
	    var s = tx.objectStore('s');
	    assert_throws('ReadOnlyError', () => db.transaction('s').objectStore('s').put({}), 'readonly');
	    s.add({u: 1});
	    var dup = s.add({u: 1});
	    var log = [];
	    dup.onerror = (ev) => { log.push('req:' + dup.error.name); };
	    tx.onerror = (ev) => { log.push('tx-bubble:' + ev.target.error.name); };
	    db.onerror = (ev) => { log.push('db-bubble'); };
	    tx.onabort = () => {
	      log.push('abort:' + tx.error.name);
	      assert_equals(log.join(), 'req:ConstraintError,tx-bubble:ConstraintError,db-bubble,abort:ConstraintError');
	      var tx2 = db.transaction('s', 'readwrite');
	      var s2 = tx2.objectStore('s');
	      s2.put({u: 'x', n: 1});
	      var c = s2.openCursor();
	      c.onsuccess = () => {
	        var cur = c.result;
	        if (!cur) return;
	        assert_throws('DataError', () => cur.update({id: 99, u: 'x'}), 'update changes key');
	        cur.update({id: cur.primaryKey, u: 'y', n: 2}).onsuccess = (ev) => assert_equals(ev.target.result, cur.primaryKey, 'update result');
	      };
	      tx2.oncomplete = () => {
	        db.transaction('s').objectStore('s').index('u').get('y').onsuccess = (ev) => {
	          assert_equals(ev.target.result.n, 2, 'updated value');
	          db.close(); deleteAll(['err'], () => done = true);
	        };
	      };
	    };
	  };
	`)
}

func TestIDBDatabasesAndStorage(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  var r = indexedDB.open('listed', 7);
	  r.onsuccess = () => {
	    r.result.close();
	    indexedDB.databases().then(list => {
	      assert_equals(JSON.stringify(list), '[{"name":"listed","version":7}]');
	      return navigator.storage.estimate();
	    }).then(est => {
	      assert_equals(typeof est.usage, 'number');
	      assert_equals(typeof est.quota, 'number');
	      assert_equals(est.quota > 0, true);
	      return navigator.storage.persisted();
	    }).then(p => {
	      assert_equals(p, false);
	      assert_equals(navigator.storage.getDirectory, undefined, 'no OPFS');
	      deleteAll(['listed'], () => done = true);
	    }).catch(e => { fails.push(String(e)); done = true; });
	  };
	`)
}

func TestIDBValuesRoundTrip(t *testing.T) {
	e := idbEnv(t)
	idbRun(t, e, `
	  var r = indexedDB.open('vals', 1);
	  r.onupgradeneeded = () => r.result.createObjectStore('s');
	  r.onsuccess = () => {
	    var db = r.result;
	    var o = {n: -0, s: 'x\uD800', d: new Date(5), re: /a/g, m: new Map([[1, 'a']]), set: new Set([2]),
	      buf: new Uint16Array([1, 2]).buffer, big: 10n, arr: [1, , 3], blob: new Blob(['hi'], {type: 'text/plain'})};
	    o.self = o;
	    var tx = db.transaction('s', 'readwrite');
	    tx.objectStore('s').put(o, 1);
	    tx.oncomplete = () => {
	      db.transaction('s').objectStore('s').get(1).onsuccess = (ev) => {
	        var v = ev.target.result;
	        assert_equals(Object.is(v.n, -0), true, '-0');
	        assert_equals(v.d instanceof Date && v.d.getTime(), 5, 'date');
	        assert_equals(v.re.source + v.re.flags, 'ag', 'regexp');
	        assert_equals(v.m.get(1), 'a', 'map');
	        assert_equals(v.set.has(2), true, 'set');
	        assert_equals(new Uint16Array(v.buf)[1], 2, 'buffer');
	        assert_equals(v.big, 10n, 'bigint');
	        assert_equals(v.arr.length === 3 && !(1 in v.arr), true, 'sparse array');
	        assert_equals(v.self, v, 'cycle');
	        assert_equals(v.blob instanceof Blob && v.blob.size, 2, 'blob');
	        v.blob.text().then(t => {
	          assert_equals(t, 'hi', 'blob text');
	          db.close(); deleteAll(['vals'], () => done = true);
	        });
	      };
	    };
	  };
	`)
}

func TestIDBOpaqueOriginDenied(t *testing.T) {
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: "data:text/html,x"})
	check(t, e,
		`try { indexedDB.open('x'); 'no' } catch (e) { e.name }`, "SecurityError",
		`try { indexedDB.deleteDatabase('x'); 'no' } catch (e) { e.name }`, "SecurityError",
	)
	e.Run(`var dbErr; indexedDB.databases().then(() => dbErr = 'resolved', e => dbErr = e.name)`)
	e.RunTasks()
	check(t, e, `dbErr`, "SecurityError")
}

// Closing a window releases its connections: a later upgrade elsewhere
// is not blocked.
func TestIDBWindowCloseReleases(t *testing.T) {
	e := idbEnv(t)
	e.Run(`var r = indexedDB.open('rel', 1); var ok = false; r.onsuccess = () => ok = true;`)
	e.RunTasks()
	check(t, e, `ok`, "true")
	s := webapi.StorageBucketForTest(e.W)
	e.W.Close()
	if s == nil {
		t.Fatal("no bucket")
	}
	var blocked, upgraded bool
	s.IndexedDB().Open("rel", 2, nil, idb.RequestCallbacks{
		Blocked: func(uint64, uint64, bool) { blocked = true },
		Upgrade: func(c *idb.Conn, tx *idb.Txn, _ uint64) { upgraded = true; tx.Abort() },
	}, idb.ConnCallbacks{})
	if blocked || !upgraded {
		t.Fatalf("blocked %v upgraded %v", blocked, upgraded)
	}
}
