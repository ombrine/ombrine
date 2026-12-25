package js

import (
	"testing"
)

func runProtectorJS(t *testing.T, rt *Runtime, src string) Value {
	t.Helper()
	v, err := rt.RunScript("test.js", src)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	return v
}

type protectorNoopHooks struct{}

func (protectorNoopHooks) GetOwn(*Runtime, PropertyKey) (Value, bool, error) {
	return Undefined, false, nil
}
func (protectorNoopHooks) SetOwn(*Runtime, PropertyKey, Value) (bool, error) { return false, nil }
func (protectorNoopHooks) Delete(*Runtime, PropertyKey) (bool, error)        { return false, nil }
func (protectorNoopHooks) OwnKeys(*Runtime) []PropertyKey                    { return nil }

func TestNoIndexedProtoProtector(t *testing.T) {
	t.Run("initialAndNonIndexProp", func(t *testing.T) {
		rt := New()
		if !rt.noIndexedProto {
			t.Fatal("expected fresh runtime to have noIndexedProto=true")
		}
		if rt.arrayProto.flags&ofProtoWatched == 0 || rt.objectProto.flags&ofProtoWatched == 0 {
			t.Fatal("expected Array.prototype and Object.prototype to have ofProtoWatched set")
		}
		runProtectorJS(t, rt, `
			Array.prototype.customMethod = function() { return 1; };
			Object.prototype.customTag = "ok";
		`)
		if !rt.noIndexedProto {
			t.Fatal("non-indexed properties on prototypes must not invalidate noIndexedProto")
		}
	})

	t.Run("arrayProtoIndexWrite", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var a = new Array(8);
			var before = a[0];
			Array.prototype[0] = 99;
			var after = a[0];
			[before === undefined, after === 99].join(",");
		`)
		if rt.noIndexedProto {
			t.Fatal("Array.prototype[0] = 99 must invalidate noIndexedProto")
		}
		if got := v.StringValue(); got != "true,true" {
			t.Fatalf("got %q, want true,true", got)
		}
	})

	t.Run("arrayProtoPushUnshiftSplice", func(t *testing.T) {
		for _, code := range []string{
			`Array.prototype.push(77);`,
			`Array.prototype.unshift(88);`,
			`Array.prototype.splice(0, 0, 55);`,
		} {
			rt := New()
			runProtectorJS(t, rt, code)
			if rt.noIndexedProto {
				t.Fatalf("%s must invalidate noIndexedProto", code)
			}
			v := runProtectorJS(t, rt, `(new Array(4))[0]`)
			if v.Kind() != KindNumber {
				t.Fatalf("%s: expected inherited element on hole, got %v", code, v.Export())
			}
		}
	})

	t.Run("arrayProtoSetterOnHole", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var log = "";
			var a1 = new Array(10);      // preallocated elems with holes
			var a2 = new Array(80000);   // unallocated elems
			a1[1] = 10;                  // warm fast path while protector intact
			Object.defineProperty(Array.prototype, "0", {
				set(v) { log += (log ? "|" : "") + "set0:" + v; },
				get() { return 123; },
				configurable: true
			});
			a1[0] = 42;
			a2[0] = 43;
			var a3 = [];
			a3.push(44);
			var own = Object.prototype.hasOwnProperty;
			[log, a1[0], own.call(a1, "0"), own.call(a2, "0"), own.call(a3, "0")].join(",");
		`)
		if rt.noIndexedProto {
			t.Fatal("defineProperty(Array.prototype, '0', setter) must invalidate noIndexedProto")
		}
		if got, want := v.StringValue(), "set0:42|set0:43|set0:44,123,false,false,false"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("arrayProtoReadOnlyIndexStrict", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			"use strict";
			Object.defineProperty(Array.prototype, "2", { value: 7, writable: false, configurable: true });
			var a = new Array(5);
			var threw = false;
			try { a[2] = 9; } catch (e) { threw = e instanceof TypeError; }
			[threw, a[2], Object.prototype.hasOwnProperty.call(a, "2")].join(",");
		`)
		if rt.noIndexedProto {
			t.Fatal("read-only index on Array.prototype must invalidate noIndexedProto")
		}
		if got, want := v.StringValue(), "true,7,false"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("objectProtoIndexAndSetter", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var hits = 0;
			Object.prototype[1] = 123;
			Object.defineProperty(Object.prototype, "2", {
				set(v) { hits += v; },
				configurable: true
			});
			var a = new Array(5);
			a[2] = 5;
			var b = new Array(70000);
			b[2] = 6;
			[a[1], hits, Object.prototype.hasOwnProperty.call(a, "2")].join(",");
		`)
		if rt.noIndexedProto {
			t.Fatal("index property on Object.prototype must invalidate noIndexedProto")
		}
		if got, want := v.StringValue(), "123,11,false"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("setPrototypeOfArrayProto", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var called = 0;
			var custom = Object.create(Object.prototype);
			Object.defineProperty(custom, "3", {
				set(v) { called = v; },
				get() { return 303; },
				configurable: true
			});
			Object.setPrototypeOf(Array.prototype, custom);
			var a = new Array(6);
			a[3] = 77;
			[called, a[3], Object.prototype.hasOwnProperty.call(a, "3")].join(",");
		`)
		if rt.noIndexedProto {
			t.Fatal("Object.setPrototypeOf(Array.prototype, ...) must invalidate noIndexedProto")
		}
		if got, want := v.StringValue(), "77,303,false"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("goAPIMutators", func(t *testing.T) {
		rt := New()
		rt.arrayProto.DefineDataProperty("0", Int(11), true, true, true)
		if rt.noIndexedProto {
			t.Fatal("arrayProto.DefineDataProperty('0', ...) must invalidate noIndexedProto")
		}

		rt2 := New()
		getter := rt2.NewFunction("get", 0, func(_ *Runtime, _ Value, _ []Value) (Value, error) { return Int(22), nil })
		rt2.objectProto.DefineAccessor("0", getter, nil, true, true)
		if rt2.noIndexedProto {
			t.Fatal("objectProto.DefineAccessor('0', ...) must invalidate noIndexedProto")
		}

		rt3 := New()
		p := rt3.NewObject()
		if !rt3.arrayProto.SetPrototype(p) {
			t.Fatal("arrayProto.SetPrototype failed")
		}
		if rt3.noIndexedProto {
			t.Fatal("arrayProto.SetPrototype must invalidate noIndexedProto")
		}

		rt4 := New()
		if !rt4.objectProto.SetHostHooks(protectorNoopHooks{}) {
			t.Fatal("objectProto.SetHostHooks failed")
		}
		if rt4.noIndexedProto {
			t.Fatal("objectProto.SetHostHooks must invalidate noIndexedProto")
		}
	})
}

func TestArrayHoleWriteAndDenseGrowth(t *testing.T) {
	t.Run("nsieveSmallAndLarge", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			function nsieve(m) {
				var isPrime = new Array(m + 1);
				var count = 0;
				for (var i = 2; i <= m; i++) isPrime[i] = true;
				for (var i = 2; i <= m; i++) {
					if (isPrime[i]) {
						for (var k = i + i; k <= m; k += i) isPrime[k] = false;
						count++;
					}
				}
				return count;
			}
			[nsieve(10000), nsieve(100000)].join(",");
		`)
		if got, want := v.StringValue(), "1229,9592"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("sequentialAndFill", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var a = [];
			for (var i = 0; i < 5000; i++) a[i] = i * 2;
			var b = new Array(1000).fill(7);
			var c = new Array(70000).fill(3);
			[a.length, a[4999], b.length, b[0], b[999], c.length, c[0], c[69999]].join(",");
		`)
		if got, want := v.StringValue(), "5000,9998,1000,7,7,70000,3,3"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("nonExtensibleHole", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var a = new Array(4);
			a[0] = 1;
			Object.preventExtensions(a);
			a[0] = 10;
			a[1] = 20; // sloppy: fails silently
			var threw = false;
			(function() {
				"use strict";
				try { a[2] = 30; } catch (e) { threw = e instanceof TypeError; }
			})();
			[a[0], 1 in a, 2 in a, threw].join(",");
		`)
		if got, want := v.StringValue(), "10,false,false,true"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("readOnlyLength", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var a = new Array(4);
			a[0] = 1;
			Object.defineProperty(a, "length", { writable: false });
			a[2] = 22; // hole within length: allowed
			a[4] = 44; // past read-only length (sloppy): must not store
			var threw = false;
			(function() {
				"use strict";
				try { a[4] = 55; } catch (e) { threw = e instanceof TypeError; }
			})();
			[a.length, a[2], 4 in a, threw].join(",");
		`)
		if got, want := v.StringValue(), "4,22,false,true"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("sparseAndOwnIndexAccessor", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			var a = new Array(10);
			a[100000] = 42;
			var acc = new Array(5);
			var gotSet = 0;
			Object.defineProperty(acc, "2", {
				get() { return gotSet + 1; },
				set(v) { gotSet = v; },
				configurable: true
			});
			acc[2] = 99;
			acc[3] = 5;
			[a.length, a[100000], a[50000] === undefined, gotSet, acc[2], acc[3]].join(",");
		`)
		if got, want := v.StringValue(), "100001,42,true,99,100,5"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("maxUint32NotArrayIndex", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			Array.prototype["4294967295"] = "sentinel";
			var a = [1, 2, 3];
			a[4294967295];
		`)
		if !rt.noIndexedProto {
			t.Fatal("4294967295 is not an array index and must not invalidate noIndexedProto")
		}
		if got := v.StringValue(); got != "sentinel" {
			t.Fatalf("got %q, want sentinel", got)
		}
	})
}

func TestPolymorphicAndMegamorphicIC(t *testing.T) {
	t.Run("twoWayInline", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			function getX(o) { return o.x; }
			function setX(o, v) { o.x = v; }
			function callM(o) { return o.m(); }
			function Vec(x, y) { this.x = x; this.y = y; }
			Vec.prototype.m = function() { return this.x + this.y; };
			function Col(r, g, x) { this.r = r; this.g = g; this.x = x; }
			Col.prototype.m = function() { return this.x * 2; };

			var a = new Vec(3, 4);
			var b = new Col(1, 2, 5);
			var sum = 0;
			for (var i = 0; i < 100; i++) {
				var o = (i & 1) ? a : b;
				sum += getX(o) + callM(o);
				setX(o, getX(o) + 1);
			}
			[sum, a.x, b.x].join(",");
		`)
		if got, want := v.StringValue(), "7375,53,55"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("fourWayAndSixteenWayMegamorphic", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			function readVal(o) { return o.val; }
			function writeVal(o, v) { o.val = v; }
			function readProto(o) { return o.tag; }
			function callOp(o, k) { return o.op(k); }

			var objs = [];
			for (var i = 0; i < 16; i++) {
				var proto = { tag: "P" + i, op: (function(n) { return function(k) { return this.val + n + k; }; })(i) };
				var o = Object.create(proto);
				for (var j = 0; j < i; j++) o["pad" + j] = j;
				o.val = i * 10;
				objs.push(o);
			}

			var total = 0;
			var tags = "";
			for (var round = 0; round < 5; round++) {
				for (var i = 0; i < objs.length; i++) {
					var o = objs[i];
					total += readVal(o) + callOp(o, round);
					writeVal(o, readVal(o) + 1);
					if (round === 4) tags += readProto(o);
				}
			}
			if (tags !== "P0P1P2P3P4P5P6P7P8P9P10P11P12P13P14P15") {
				throw new Error("bad tags: " + tags);
			}
			[total, objs[0].val, objs[15].val].join(",");
		`)
		if rt.vm.pcache == nil {
			t.Fatal("expected megamorphic accesses to populate vm.pcache")
		}
		// Per round r (0..4), object i starts at 10*i + r:
		// readVal + callOp = (10*i + r) + (10*i + r + i + r) = 21*i + 3*r
		// sum_{i=0..15} 21*i = 21 * 120 = 2520; over 5 rounds: 12600
		// sum_{r=0..4} 16 * 3 * r = 48 * 10 = 480; total = 13080
		if got, want := v.StringValue(), "13080,5,155"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("mutationsInvalidateCaches", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			"use strict";
			function getX(o) { return o.x; }
			function setX(o, v) { o.x = v; }
			function getP(o) { return o.p; }

			// Warm megamorphic cache with 12 shapes (own + depth-1 proto)
			var protos = [];
			var objs = [];
			for (var i = 0; i < 12; i++) {
				var pr = { p: i + 100 };
				var o = Object.create(pr);
				for (var j = 0; j < i; j++) o["k" + j] = j;
				o.x = i;
				protos.push(pr);
				objs.push(o);
			}
			for (var r = 0; r < 3; r++) {
				for (var i = 0; i < objs.length; i++) {
					getX(objs[i]);
					setX(objs[i], i + r);
					getP(objs[i]);
				}
			}

			// 1. Make own property read-only on cached shape #1 (shape2) and #9 (pcache)
			Object.defineProperty(objs[1], "x", { writable: false });
			Object.defineProperty(objs[9], "x", { writable: false });
			var err1 = false, err9 = false;
			try { setX(objs[1], 999); } catch (e) { err1 = e instanceof TypeError; }
			try { setX(objs[9], 999); } catch (e) { err9 = e instanceof TypeError; }

			// 2. Convert own data property to getter/setter on cached shape #8
			var backing = 500;
			Object.defineProperty(objs[8], "x", {
				get() { return backing; },
				set(v) { backing = v * 2; },
				configurable: true
			});
			setX(objs[8], 21);
			var g8 = getX(objs[8]);

			// 3. Delete cached property on #7
			delete objs[7].x;
			var d7 = getX(objs[7]);

			// 4. Mutate prototype & shadow prototype property on #10 and #11
			Object.setPrototypeOf(objs[10], { p: 777 });
			objs[11].p = 888;
			var p10 = getP(objs[10]);
			var p11 = getP(objs[11]);

			[err1, err9, g8, d7 === undefined, p10, p11].join(",");
		`)
		if got, want := v.StringValue(), "true,true,42,true,777,888"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("arrayLengthMixedWithObjects", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			function getLen(o) { return o.length; }
			function setLen(o, n) { o.length = n; }
			var items = [
				{ a: 1, length: 10 },
				{ b: 1, c: 2, length: 20 },
				[1, 2, 3, 4],
				{ d: 1, e: 2, f: 3, length: 30 },
				{ g: 1, h: 2, i: 3, j: 4, length: 40 },
				{ k: 1, l: 2, m: 3, n: 4, o: 5, length: 50 },
				{ p: 1, q: 2, r: 3, s: 4, t: 5, u: 6, length: 60 },
				{ v: 1, w: 2, x: 3, y: 4, z: 5, a1: 6, a2: 7, length: 70 },
			];
			var sum = 0;
			for (var r = 0; r < 3; r++) {
				for (var i = 0; i < items.length; i++) sum += getLen(items[i]);
			}
			setLen(items[2], 2);
			setLen(items[0], 11);
			[sum, items[2].length, items[2][2] === undefined, items[0].length].join(",");
		`)
		if got, want := v.StringValue(), "852,2,true,11"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("polyTransitionsAndGetters", func(t *testing.T) {
		rt := New()
		v := runProtectorJS(t, rt, `
			function init(o, v) { o.z = v; }
			var a = { a: 1 };
			var b = { b: 1, c: 2 };
			var c = { d: 1, e: 2, f: 3 };
			init(a, 10);
			init(b, 20);
			init(c, 30);
			init(a, 11); // update existing on shape2 / poly
			init(b, 21);
			init(c, 31);
			[a.z, b.z, c.z].join(",");
		`)
		if got, want := v.StringValue(), "11,21,31"; got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})
}
