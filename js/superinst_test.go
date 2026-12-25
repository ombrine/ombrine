package js

import (
	"reflect"
	"strings"
	"testing"
)

// TestOpcodeAndStructLayout guards the contiguous fast-path opcode layout,
// Object Cache-Line-1 packing, and Env 64-byte size class.
func TestOpcodeAndStructLayout(t *testing.T) {
	if numFastOps >= 95 {
		t.Errorf("numFastOps = %d, want < 95", numFastOps)
	}
	fastOps := []int32{
		opPop, opDup, opUndef, opNull, opTrue, opFalse, opInt, opConst,
		opGetLocal, opSetLocal, opPutLocal, opGetArg, opPutArg,
		opGetEnv, opPutEnv, opGetEnvChk, opGetGlobal, opPutGlobal, opThis,
		opGetProp, opGetMethod, opPutProp, opGetElem, opPutElem, opDefineFieldName,
		opCall, opNew, opReturn, opNewObject, opArrayLit, opArrayPush, opClosure,
		opAdd, opSub, opMul, opDiv, opMod, opNeg, opBitNot,
		opBitAnd, opBitOr, opBitXor, opShl, opSar, opShr, opNot, opInc, opDec, opTypeof,
		opEq, opNe, opSeq, opSne, opLt, opGt, opLe, opGe,
		opJump, opJumpIfFalse, opJumpIfTrue, opJumpIfFalseKeep, opJumpIfTrueKeep,
		opSwitchScan, opCaseJump, opIterStep,
		opFThisGetProp, opFArgGetProp, opFLocalGetProp,
		opFLocalLocal, opFLocalInt, opFArgLocal, opFLocalArg, opFArgArg, opFArgInt,
		opFPutLocalGetLocal, opFPutPropPop,
		opFLtJumpF, opFGtJumpF, opFLeJumpF, opFGeJumpF,
		opFSeqJumpF, opFSneJumpF, opFSeqJumpT, opFSneJumpT,
		opFEnvJumpTK, opFEnvBitXor, opFEnvChkBitXor,
		opFLocalGetElem, opFLocalLtLocalJumpF, opFLocalLeLocalJumpF,
		opFLocalIntLtJumpF, opFIncLocal, opFDecLocal,
	}
	if len(fastOps) != int(numFastOps) {
		t.Errorf("fastOps list has %d entries, numFastOps = %d", len(fastOps), numFastOps)
	}
	for _, op := range fastOps {
		if op < 0 || op >= numFastOps {
			t.Errorf("fast opcode %s = %d, want in [0, %d)", opInfo[op].name, op, numFastOps)
		}
	}
	coldOps := []int32{
		opNop, opSwap, opDup2, opRot3, opPick, opVoid, opToNumeric,
		opToPropertyKey, opToPropertyKeyObj, opPopScope, opTryEnter, opTryExit,
		opJumpIfEqInt, opSwitchResume, opLoopHint, opDebugger,
		opGetLocalChk, opNewArray, opToString, opJumpIfNotNullishKeep,
		opJumpIfNullish, opJumpIfNotUndef,
	}
	for _, op := range coldOps {
		if op < numFastOps || op >= numOps {
			t.Errorf("cold opcode %s = %d, want in [%d, %d)", opInfo[op].name, op, numFastOps, numOps)
		}
	}
	// opLt..opGe must match opFLtJumpF..opFGeJumpF order (runSlow redispatch).
	if opGt-opLt != opFGtJumpF-opFLtJumpF ||
		opLe-opLt != opFLeJumpF-opFLtJumpF ||
		opGe-opLt != opFGeJumpF-opFLtJumpF {
		t.Errorf("compare opcode ordering mismatch between opLt..opGe and opFLtJumpF..opFGeJumpF")
	}

	// Object Cache-Line-1 packing and total size.
	ot := reflect.TypeOf(Object{})
	if sz := ot.Size(); sz > 120 {
		t.Errorf("sizeof(Object) = %d, want <= 120", sz)
	}
	for _, name := range []string{"shape", "slots", "elems", "class", "flags", "alen"} {
		f, ok := ot.FieldByName(name)
		if !ok {
			t.Fatalf("Object missing field %s", name)
		}
		end := f.Offset + f.Type.Size()
		if f.Offset >= 64 || end > 64 {
			t.Errorf("Object.%s spans [%d, %d), want inside Cache Line 1 (< 64)", name, f.Offset, end)
		}
	}

	// Env stays in the 64-byte size class with grand pointer included.
	if sz := reflect.TypeOf(Env{}).Size(); sz > 64 {
		t.Errorf("sizeof(Env) = %d, want <= 64", sz)
	}
}

// TestSuperinstFusion verifies that fuse() emits all 6 new loop/array
// superinstructions on representative JavaScript loops.
func TestSuperinstFusion(t *testing.T) {
	src := `
function loops(input) {
	var arr = input;
	var n = arr.length;
	var s = 0;
	for (var i = 0; i < n; i++) {
		s += arr[i];
	}
	for (var j = 0; j <= n; j++) {
		s += j;
	}
	for (var k = 0; k < 64; k++) {
		s += k;
	}
	for (var m = n; m > 0; m--) {
		s += m;
	}
	return s;
}
`
	rt := New()
	code, err := rt.compileScript("fuse.js", src)
	if err != nil {
		t.Fatal(err)
	}
	var ensureAll func(fc *FuncCode)
	ensureAll = func(fc *FuncCode) {
		if err := rt.ensureCompiled(fc); err != nil {
			t.Fatal(err)
		}
		for _, c := range fc.funcs {
			ensureAll(c)
		}
	}
	ensureAll(code)
	dis := code.disassemble()
	wantOps := []int32{
		opFLocalGetElem,
		opFLocalLtLocalJumpF,
		opFLocalLeLocalJumpF,
		opFLocalIntLtJumpF,
		opFIncLocal,
		opFDecLocal,
	}
	for _, op := range wantOps {
		name := opInfo[op].name
		if !strings.Contains(dis, name) {
			t.Errorf("disassembly missing %s:\n%s", name, dis)
		}
	}
}

// TestSuperinstSemantics exercises edge cases and slow-path fallbacks for
// all 6 new superinstructions, mid-sequence jumps, and error stack lines.
func TestSuperinstSemantics(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{
			"nan_comparisons",
			`function f() {
				var c = 0;
				var nan = NaN, lim = 5;
				for (var i = 0; i < nan; i++) c += 100;
				for (var i2 = nan; i2 < lim; i2++) c += 100;
				for (var i3 = 0; i3 <= nan; i3++) c += 100;
				for (var i4 = nan; i4 <= lim; i4++) c += 100;
				for (var i5 = nan; i5 < 10; i5++) c += 100;
				// Normal boundary check for <=
				var sum = 0;
				for (var j = 0; j <= lim; j++) sum += j;
				return c + ":" + sum;
			}
			f()`,
			"0:15",
		},
		{
			"coercion_fallbacks_cmp_and_inc_dec",
			`function f() {
				var log = [];
				var a = "2", b = 10;
				if (a < b) log.push("str-num");
				var s1 = "10", s2 = "2";
				if (s1 < s2) log.push("lex");
				if (s2 <= s1) log.push("bad"); else log.push("lex-le");
				var s3 = "5";
				if (s3 < 10) log.push("str-int");
				var obj = { valueOf() { log.push("vo"); return 3; } };
				if (obj < b) log.push("obj-lt");
				// inc / dec on non-number locals
				var sn = "7"; sn++; log.push(sn);
				var sd = "7"; sd--; log.push(sd);
				var bi = 10n; bi++; bi++; bi--; log.push(bi.toString());
				var oinc = { valueOf() { log.push("oinc"); return 41; } };
				oinc++;
				log.push(oinc);
				var odec = { valueOf() { log.push("odec"); return 10; } };
				odec--;
				log.push(odec);
				var symErr = "";
				var sym = Symbol("x");
				try { sym++; } catch (e) { symErr = e.name; }
				log.push(symErr);
				return log.join(",");
			}
			f()`,
			"str-num,lex,lex-le,str-int,vo,obj-lt,8,6,11,oinc,42,odec,9,TypeError",
		},
		{
			"local_getelem_sparse_exotic_typed_oob",
			`function f() {
				var res = [];
				// dense + sparse with pristine Array.prototype
				var a = [10, , 30];
				var n = 4;
				for (var i = 0; i < n; i++) res.push(String(a[i]));
				// -0, negative, float, NaN, string, object, 2^32-1 keys
				a[4294967295] = "max";
				var k0 = -0, kn = -1, kf = 1.5, knan = NaN, ks = "2", km = 4294967295;
				var ko = { toString() { return "0"; } };
				res.push(a[k0], String(a[kn]), String(a[kf]), String(a[knan]), a[ks], a[ko], a[km]);
				// mutated Array.prototype invalidates noIndexedProto
				Array.prototype[1] = "P1";
				var idx1 = 1;
				res.push(a[idx1]);
				delete Array.prototype[1];
				// typed array: in-bounds, OOB, detached, BigInt64Array
				var ta = new Int32Array([7, 8, 9]);
				var ti0 = 0, ti2 = 2, ti5 = 5;
				res.push(ta[ti0], ta[ti2], String(ta[ti5]));
				var ab = new ArrayBuffer(8);
				var tv = new Int32Array(ab);
				tv[0] = 55;
				res.push(tv[ti0]);
				ab.transfer();
				res.push(String(tv[ti0]));
				var bta = new BigInt64Array([123n]);
				res.push(bta[ti0].toString());
				// Proxy trap
				var hits = 0;
				var px = new Proxy([100, 200], {
					get(t, k, r) { hits++; return Reflect.get(t, k, r); }
				});
				res.push(px[ti0], px[idx1], hits);
				// String object exotic
				var so = new String("xyz");
				res.push(so[ti0], so[ti2]);
				// non-object primitive indexing
				var ps = "hi";
				res.push(ps[ti0], ps[idx1]);
				return res.join(",");
			}
			f()`,
			"10,undefined,30,undefined,10,undefined,undefined,undefined,30,10,max,P1,7,9,undefined,55,undefined,123,100,200,2,x,z,h,i",
		},
		{
			"mid_sequence_jumps_and_switch",
			`function f(mode) {
				var arr = [10, 20, 30, 40];
				var n = arr.length;
				var s = 0;
				outer: for (var i = 0; i < n; i++) {
					switch (mode) {
					case 0:
						if (i === 1) continue outer;
						s += arr[i];
						break;
					case 1:
						s += (i < 2 ? arr[i] : arr[n - 1]);
						break;
					default:
						if (i <= 2) {
							s += arr[i];
						} else {
							break outer;
						}
					}
				}
				return s;
			}
			[f(0), f(1), f(2)].join(",")`,
			"80,110,60",
		},
		{
			"env_grand_depths_0_to_6_with_eval_copyscope",
			`function run() {
				var d6 = 600;
				return (function() {
					var d5 = 500;
					return (function() {
						var d4 = 400;
						return (function() {
							var d3 = 300;
							return (function() {
								var d2 = 200;
								return (function() {
									var d1 = 100;
									return (function() {
										var d0 = 10;
										// exercise opGetEnv, opPutEnv, opFEnvBitXor, opFEnvJumpTK across depths 0..6
										var x0 = d0 ^ 1;
										var x1 = d1 ^ 1;
										var x2 = d2 ^ 1;
										var x3 = d3 ^ 1;
										var x4 = d4 ^ 1;
										var x5 = d5 ^ 1;
										var x6 = d6 ^ 1;
										d1 += 1; d2 += 2; d3 += 3; d4 += 4; d5 += 5; d6 += 6;
										var j2 = d2 || 999;
										var j5 = d5 || 999;
										// with + direct eval inside deep env
										var wres = 0;
										with ({ wv: 7 }) {
											wres = wv + d1 + d4 + d6 + eval("d3 + d5");
										}
										// per-iteration let closure (opCopyScope) reading deep envs
										var fns = [];
										for (let k = 0; k < 3; k++) {
											fns.push(() => k + d1 + d2 + d3 + d4 + d5 + d6);
										}
										// let TDZ check across depths (opGetEnvChk / opFEnvChkBitXor)
										let lz = 42;
										var chk = (() => (lz ^ 3) + lz)();
										return [
											x0, x1, x2, x3, x4, x5, x6,
											j2, j5, wres,
											fns[0](), fns[1](), fns[2](),
											chk
										].join(",");
									})();
								})();
							})();
						})();
					})();
				})();
			}
			run()`,
			"11,101,201,301,401,501,601,202,505,1926,2121,2122,2123,83",
		},
		{
			"mapped_arguments_and_proxy_through_superinst",
			`function mapped(a, b) {
				var args = arguments;
				var n = args.length;
				var sum1 = 0;
				for (var i = 0; i < n; i++) sum1 += args[i];
				a = 50;
				args[1] = 70;
				var sum2 = 0;
				for (var j = 0; j < n; j++) sum2 += args[j];
				return sum1 + ":" + sum2 + ":" + a + ":" + b;
			}
			mapped(10, 20)`,
			"30:120:50:70",
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rt := New()
			v, err := rt.RunScript(c.name+".js", c.src)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got := rt.ToGoString(v); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestLocalGetElemStackLine verifies that null[i] / undefined[i] inside a
// fused opFLocalGetElem throws TypeError with the exact source line number.
func TestLocalGetElemStackLine(t *testing.T) {
	src := "function boom(x) {\n" + // line 1
		"\tvar a = x;\n" + // line 2
		"\tvar i = 0;\n" + // line 3
		"\tvar pad = 1;\n" + // line 4
		"\treturn a[i] + pad;\n" + // line 5
		"}\n" + // line 6
		"var out = [];\n" +
		"for (var v of [null, undefined]) {\n" +
		"\ttry { boom(v); } catch (e) { out.push(e.name + '|' + e.stack); }\n" +
		"}\n" +
		"out.join('###')\n"
	rt := New()
	code, err := rt.compileScript("boom.js", src)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range code.funcs {
		if err := rt.ensureCompiled(fn); err != nil {
			t.Fatal(err)
		}
	}
	if dis := code.disassemble(); !strings.Contains(dis, opInfo[opFLocalGetElem].name) {
		t.Fatalf("expected %s in boom():\n%s", opInfo[opFLocalGetElem].name, dis)
	}
	v, err := rt.RunScript("boom.js", src)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(rt.ToGoString(v), "###")
	if len(parts) != 2 {
		t.Fatalf("expected 2 caught errors, got %d: %q", len(parts), rt.ToGoString(v))
	}
	for idx, p := range parts {
		if !strings.HasPrefix(p, "TypeError|") {
			t.Errorf("case %d: expected TypeError, got %q", idx, p)
		}
		if !strings.Contains(p, "boom.js:5:") {
			t.Errorf("case %d: expected stack to point to boom.js:5:, got:\n%s", idx, p)
		}
	}
}

type noopHostHooks struct{}

func (noopHostHooks) GetOwn(*Runtime, PropertyKey) (Value, bool, error) { return Undefined, false, nil }
func (noopHostHooks) SetOwn(*Runtime, PropertyKey, Value) (bool, error) { return false, nil }
func (noopHostHooks) Delete(*Runtime, PropertyKey) (bool, error)        { return false, nil }
func (noopHostHooks) OwnKeys(*Runtime) []PropertyKey                    { return nil }

// TestOfExoticParity verifies that o.flags&ofExotic != 0 matches o.ex != nil
// across ordinary and exotic object kinds (Proxy, mapped arguments,
// TypedArray, String object, String.prototype, and exotic host objects).
func TestOfExoticParity(t *testing.T) {
	rt := New()
	src := `
var list = [
	{},
	[1, 2, 3],
	new Proxy({}, {}),
	(function(a) { return arguments; })(1),
	(function(a) { "use strict"; return arguments; })(1),
	new Int32Array(4),
	new String("abc"),
	String.prototype
];
list
`
	v, err := rt.RunScript("exotic.js", src)
	if err != nil {
		t.Fatal(err)
	}
	arr := v.Object()
	if arr == nil {
		t.Fatal("expected array object")
	}
	wantExotic := []struct {
		name   string
		exotic bool
	}{
		{"plain object", false},
		{"dense array", false},
		{"Proxy", true},
		{"mapped arguments", true},
		{"strict unmapped arguments", false},
		{"Int32Array", true},
		{"String object", true},
		{"String.prototype", true},
	}
	if len(arr.elems) != len(wantExotic) {
		t.Fatalf("got %d objects, want %d", len(arr.elems), len(wantExotic))
	}
	for i, w := range wantExotic {
		o := arr.elems[i].Object()
		if o == nil {
			t.Fatalf("%s: expected object", w.name)
		}
		hasEx := o.ex != nil
		hasFlag := o.flags&ofExotic != 0
		if hasEx != hasFlag {
			t.Errorf("%s: o.ex!=nil (%v) != (o.flags&ofExotic!=0) (%v)", w.name, hasEx, hasFlag)
		}
		if hasFlag != w.exotic {
			t.Errorf("%s: ofExotic = %v, want %v", w.name, hasFlag, w.exotic)
		}
	}
	// Host exotic object created via NewExoticObject.
	ho := rt.NewExoticObject(nil, nil, noopHostHooks{})
	if ho.ex == nil || ho.flags&ofExotic == 0 {
		t.Errorf("NewExoticObject: ex=%v ofExotic=%v, want non-nil and true", ho.ex != nil, ho.flags&ofExotic != 0)
	}
}
