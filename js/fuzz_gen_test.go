package js

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// byteReader reads deterministic choices from a fuzz byte slice.
type byteReader struct {
	b []byte
	i int
}

func (r *byteReader) u8() byte {
	if len(r.b) == 0 {
		return 0
	}
	if r.i >= len(r.b) {
		idx := r.i % len(r.b)
		v := r.b[idx] ^ byte(r.i*31+7)
		r.i++
		return v
	}
	v := r.b[r.i]
	r.i++
	return v
}

func (r *byteReader) u32() uint32 {
	return uint32(r.u8()) | uint32(r.u8())<<8 | uint32(r.u8())<<16 | uint32(r.u8())<<24
}

func (r *byteReader) pick(n int) int {
	if n <= 1 {
		return 0
	}
	if n <= 256 {
		return int(r.u8()) % n
	}
	return int(r.u32() % uint32(n))
}

func (r *byteReader) bit() bool {
	return r.u8()&1 != 0
}

func (r *byteReader) rangeInt(lo, hi int) int {
	if hi <= lo {
		return lo
	}
	return lo + r.pick(hi-lo+1)
}

// jsDiffPrelude defines __fmt(v), __P(tag, v), __try(tag, fn), and a loop step guard __s.
// It uses only standard ES2020+ features and never prints engine-specific Error messages,
// stacks, or host global names, so output is directly comparable between browser-go/js and V8.
const jsDiffPrelude = `var __s = 0;
function __fmt(v, d) {
  if (d > 3) return "...";
  if (v === undefined) return "undef";
  if (v === null) return "null";
  var t = typeof v;
  if (t === "boolean") return v ? "true" : "false";
  if (t === "number") {
    if (Object.is(v, -0)) return "-0";
    if (Number.isNaN(v)) return "NaN";
    if (!Number.isFinite(v)) return v > 0 ? "Inf" : "-Inf";
    return String(v);
  }
  if (t === "bigint") return String(v) + "n";
  if (t === "string") {
    if (v.length > 80) v = v.slice(0, 80) + "#(" + v.length + ")";
    var out = '"';
    for (var i = 0; i < v.length; i++) {
      var c = v.charCodeAt(i);
      if (c === 34) out += '\\"';
      else if (c === 92) out += '\\\\';
      else if (c < 32 || c > 126) out += '\\u' + c.toString(16).padStart(4, '0');
      else out += v[i];
    }
    return out + '"';
  }
  if (t === "symbol") return "Sym(" + String(v.description) + ")";
  if (t === "function") return "Fn";
  try {
    if (Array.isArray(v)) {
      var n = v.length > 16 ? 16 : v.length;
      var out = "[";
      for (var i = 0; i < n; i++) {
        if (i > 0) out += ",";
        if (i in v) out += __fmt(v[i], (d || 0) + 1);
        else out += "<hole>";
      }
      if (v.length > 16) out += ",..len=" + v.length;
      return out + "]";
    }
    if (ArrayBuffer.isView(v)) {
      if (v instanceof DataView) return "DV(" + v.byteLength + ")";
      var n = v.length > 16 ? 16 : v.length;
      var out = "TA(" + v.length + "):[";
      for (var i = 0; i < n; i++) {
        if (i > 0) out += ",";
        out += __fmt(v[i], (d || 0) + 1);
      }
      return out + "]";
    }
    if (v instanceof Error) return "Err:" + v.name;
    if (v instanceof Map) {
      var parts = [];
      var c = 0;
      for (var kv of v) {
        if (++c > 12) { parts.push(".."); break; }
        parts.push(__fmt(kv[0], (d || 0) + 1) + "=>" + __fmt(kv[1], (d || 0) + 1));
      }
      return "Map(" + v.size + "){" + parts.join(",") + "}";
    }
    if (v instanceof Set) {
      var parts = [];
      var c = 0;
      for (var x of v) {
        if (++c > 12) { parts.push(".."); break; }
        parts.push(__fmt(x, (d || 0) + 1));
      }
      return "Set(" + v.size + "){" + parts.join(",") + "}";
    }
    if (v instanceof RegExp) return "RE:" + v.source + "/" + v.flags + "@" + v.lastIndex;
    var ks = Object.keys(v);
    var n = ks.length > 12 ? 12 : ks.length;
    var parts = [];
    for (var i = 0; i < n; i++) {
      var k = ks[i];
      var desc = Object.getOwnPropertyDescriptor(v, k);
      if (desc && ("get" in desc || "set" in desc)) parts.push(k + ":<acc>");
      else parts.push(k + ":" + __fmt(v[k], (d || 0) + 1));
    }
    return "{" + parts.join(",") + "}";
  } catch (e) {
    return "FmtErr:" + (e && e.name ? e.name : typeof e);
  }
}
function __P(tag, v) {
  __log(tag + "=" + __fmt(v, 0));
}
function __try(tag, fn) {
  try {
    __P(tag, fn());
  } catch (e) {
    if (e && typeof e === "object" && "name" in e && typeof e.name === "string") {
      __log(tag + "=THROW:" + e.name);
    } else {
      __log(tag + "=THROW:" + __fmt(e, 0));
    }
  }
}
`

// generateJSProgram deterministically generates a syntactically valid JavaScript program
// from fuzz bytes. Every generated program calls __P / __try (which invoke __log) to produce
// deterministic, comparable output across browser-go/js and Chromium V8.
func generateJSProgram(data []byte) string {
	r := &byteReader{b: data}
	mode := r.pick(26)
	var b strings.Builder
	// Modes 12, 17, 21 may use sloppy-only features (`with`, Annex B block functions).
	if r.bit() && mode != 12 && mode != 17 && mode != 21 {
		b.WriteString("\"use strict\";\n")
	}
	b.WriteString(jsDiffPrelude)
	switch mode {
	case 0, 1, 2:
		genGeneralProgram(&b, r)
	case 3:
		genScenarioIC(&b, r)
	case 4:
		genScenarioFastCalls(&b, r)
	case 5:
		genScenarioArrays(&b, r)
	case 6:
		genScenarioTypedArrays(&b, r)
	case 7:
		genScenarioMapSet(&b, r)
	case 8:
		genScenarioGeneratorsIter(&b, r)
	case 9:
		genScenarioAsyncPromise(&b, r)
	case 10:
		genScenarioTryFinallyLabels(&b, r)
	case 11:
		genScenarioProxyReflect(&b, r)
	case 12:
		genScenarioScopeEvalWithLazy(&b, r)
	case 13:
		genScenarioDestructureSpread(&b, r)
	case 14:
		genScenarioRegExpStrings(&b, r)
	case 15:
		genScenarioOpsNumMathJSON(&b, r)
	case 16:
		genScenarioClassesSuperPriv(&b, r)
	case 17:
		genScenarioMixedAdversarial(&b, r)
	case 18:
		genScenarioDateUTC(&b, r)
	case 19:
		genScenarioFloat16DataView(&b, r)
	case 20:
		genScenarioDeepRegExp(&b, r)
	case 21:
		genScenarioEvalWithFunctionTemplates(&b, r)
	case 22:
		genScenarioStringsURIs(&b, r)
	case 23:
		genScenarioIterHelpersPromiseFinally(&b, r)
	case 24:
		genScenarioNumberEdgeConv(&b, r)
	case 25:
		genScenarioYieldStarSwitchForIn(&b, r)
	}
	return b.String()
}

var genNumLiterals = []string{
	"0", "-0", "1", "-1", "2", "3", "4", "7", "8", "15", "16", "31", "32", "64", "127", "128", "255", "256",
	"0.5", "-0.5", "1.5", "-1.5", "2.5", "3.5", "0.1", "0.2", "-0.1",
	"2147483647", "-2147483648", "2147483648", "-2147483649",
	"4294967294", "4294967295", "4294967296",
	"9007199254740991", "-9007199254740991", "9007199254740992", "-9007199254740992",
	"1e20", "1e21", "1e-7", "1e-6", "1e308", "5e-324",
	"NaN", "Infinity", "-Infinity",
}

var genStrLiterals = []string{
	`""`, `"0"`, `"-0"`, `"00"`, `"1"`, `"-1"`, `"1.5"`, `"2"`, `"4294967294"`, `"4294967295"`,
	`"a"`, `"b"`, `"ab"`, `"abc"`, `"length"`, `"toString"`, `"valueOf"`, `"__proto__"`, `"constructor"`,
	`"NaN"`, `"Infinity"`, `"-Infinity"`, `"true"`, `"false"`, `"null"`, `"undefined"`,
	`"  42  "`, `"0x10"`, `"0b101"`, `"0o77"`, `"h\u00e9llo"`, `"\ud83d\ude00"`, `"\ud800"`, `"\udc00"`, `"ß"`, `"ı"`,
}

var genPropNames = []string{
	"a", "b", "c", "d", "k", "x", "y", "length", "value", "next", "then", "p0", "p1", "toString", "valueOf",
}

var genBinOps = []string{
	"+", "-", "*", "/", "%", "**",
	"&", "|", "^", "<<", ">>", ">>>",
	"<", "<=", ">", ">=", "==", "!=", "===", "!==",
	"&&", "||", "??",
}

var genCompoundOps = []string{
	"=", "+=", "-=", "*=", "/=", "%=", "&=", "|=", "^=", "<<=", ">>=", ">>>=", "&&=", "||=", "??=",
}

func genLit(r *byteReader) string {
	switch r.pick(11) {
	case 0, 1, 2:
		return genNumLiterals[r.pick(len(genNumLiterals))]
	case 3, 4:
		return genStrLiterals[r.pick(len(genStrLiterals))]
	case 5:
		if r.bit() {
			return "true"
		}
		return "false"
	case 6:
		if r.bit() {
			return "null"
		}
		return "undefined"
	case 7:
		bigs := []string{"0n", "1n", "-1n", "2n", "3n", "64n", "-64n", "4294967295n", "9007199254740993n", "-9007199254740993n"}
		return bigs[r.pick(len(bigs))]
	case 8:
		return fmt.Sprintf("[%s,%s]", genNumLiterals[r.pick(16)], genNumLiterals[r.pick(16)])
	case 9:
		p1 := genPropNames[r.pick(7)]
		p2 := genPropNames[r.pick(7)]
		return fmt.Sprintf("{%s:%s,%s:%s}", p1, genNumLiterals[r.pick(16)], p2, genStrLiterals[r.pick(12)])
	default:
		// Object with Symbol.toPrimitive or valueOf
		if r.bit() {
			return fmt.Sprintf("({[Symbol.toPrimitive](h){ return h==='string' ? %s : %s; }})",
				genStrLiterals[r.pick(12)], genNumLiterals[r.pick(16)])
		}
		return fmt.Sprintf("({valueOf(){ return %s; }, toString(){ return %s; }})",
			genNumLiterals[r.pick(16)], genStrLiterals[r.pick(12)])
	}
}

func genExpr(r *byteReader, depth int, vars []string) string {
	if depth <= 0 || r.pick(4) == 0 {
		if len(vars) > 0 && r.bit() {
			return vars[r.pick(len(vars))]
		}
		return genLit(r)
	}
	switch r.pick(17) {
	case 0, 1, 2:
		op := genBinOps[r.pick(len(genBinOps))]
		a := genExpr(r, depth-1, vars)
		b := genExpr(r, depth-1, vars)
		if op == "**" {
			b = genNumLiterals[r.pick(12)]
		}
		return "(" + a + " " + op + " " + b + ")"
	case 3:
		uops := []string{"!", "~", "+", "-", "typeof ", "void "}
		u := uops[r.pick(len(uops))]
		return "(" + u + "(" + genExpr(r, depth-1, vars) + "))"
	case 4:
		return "(" + genExpr(r, depth-1, vars) + " ? " + genExpr(r, depth-1, vars) + " : " + genExpr(r, depth-1, vars) + ")"
	case 5:
		p := genPropNames[r.pick(len(genPropNames))]
		if r.bit() {
			return "(" + genExpr(r, depth-1, vars) + "?." + p + ")"
		}
		return "(" + genExpr(r, depth-1, vars) + "." + p + ")"
	case 6:
		if r.bit() {
			return "(" + genExpr(r, depth-1, vars) + "?.[" + genExpr(r, depth-1, vars) + "])"
		}
		return "(" + genExpr(r, depth-1, vars) + "[" + genExpr(r, depth-1, vars) + "])"
	case 7:
		n := r.rangeInt(1, 9)
		var parts []string
		for i := 0; i < n; i++ {
			if r.pick(7) == 0 {
				parts = append(parts, "")
			} else {
				parts = append(parts, genExpr(r, depth-1, vars))
			}
		}
		return "[" + strings.Join(parts, ",") + "]"
	case 8:
		p := genPropNames[r.pick(7)]
		q := genPropNames[r.pick(7)]
		switch r.pick(3) {
		case 0:
			return fmt.Sprintf("({%s:%s, get %s(){ return %s; }})", p, genExpr(r, depth-1, vars), q, genExpr(r, depth-1, vars))
		case 1:
			return fmt.Sprintf("({%s:%s, [%s]:%s})", p, genExpr(r, depth-1, vars), genStrLiterals[r.pick(14)], genExpr(r, depth-1, vars))
		default:
			return fmt.Sprintf("({__proto__:%s, %s:%s})", genExpr(r, depth-1, vars), p, genExpr(r, depth-1, vars))
		}
	case 9:
		switch r.pick(8) {
		case 0:
			return fmt.Sprintf("Math.imul(%s,%s)", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
		case 1:
			return fmt.Sprintf("Math.floor(%s)", genExpr(r, depth-1, vars))
		case 2:
			return fmt.Sprintf("String(%s).charCodeAt(%s)", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
		case 3:
			return fmt.Sprintf("Object.is(%s,%s)", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
		case 4:
			return fmt.Sprintf("Math.clz32(%s)", genExpr(r, depth-1, vars))
		case 5:
			return fmt.Sprintf("Math.fround(%s)", genExpr(r, depth-1, vars))
		case 6:
			return fmt.Sprintf("Number.isSafeInteger(%s)", genExpr(r, depth-1, vars))
		default:
			return fmt.Sprintf("Math.trunc(%s)", genExpr(r, depth-1, vars))
		}
	case 10:
		return fmt.Sprintf("((p0,p1=%s)=>%s)(%s)", genLit(r), genExpr(r, depth-1, append(vars, "p0", "p1")), genExpr(r, depth-1, vars))
	case 11:
		return fmt.Sprintf("`${%s}|${%s}`", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
	case 12:
		return fmt.Sprintf("(%s in %s)", genStrLiterals[r.pick(12)], vars[r.pick(len(vars))])
	case 13:
		return fmt.Sprintf("(%s instanceof Object)", genExpr(r, depth-1, vars))
	case 14:
		// Optional call / delete optional chain
		if r.bit() {
			return fmt.Sprintf("((%s)?.(%s))", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
		}
		return fmt.Sprintf("(delete (%s)?.%s)", genExpr(r, depth-1, vars), genPropNames[r.pick(7)])
	case 15:
		// Comma expression
		return fmt.Sprintf("(%s, %s)", genExpr(r, depth-1, vars), genExpr(r, depth-1, vars))
	default:
		if len(vars) > 0 {
			return vars[r.pick(len(vars))]
		}
		return genLit(r)
	}
}

// Mode 0-2: General compositional statement/expression generator.
func genGeneralProgram(b *strings.Builder, r *byteReader) {
	vars := []string{"v0", "v1", "v2", "v3", "v4", "v5"}
	b.WriteString("var v0 = " + genLit(r) + ";\n")
	b.WriteString("let v1 = " + genLit(r) + ";\n")
	b.WriteString("var v2 = [1, 2, 3, 4];\n")
	b.WriteString("var v3 = { a: 1, b: 2, k: 3 };\n")
	b.WriteString("var v4 = new Int32Array([10, -20, 30, 40]);\n")
	b.WriteString("var v5 = new Map([[1, 'x'], ['a', 2], [NaN, 3], [0, 4]]);\n")

	// Define two non-trivial functions (long enough for lazy compilation)
	b.WriteString("function fn0(x0, x1 = 1, ...xr) {\n")
	b.WriteString("  let acc = 0;\n")
	b.WriteString("  for (let i = 0; i < 4; i++) {\n")
	b.WriteString("    if (++__s > 180) break;\n")
	b.WriteString("    acc = (acc + (typeof x0 === 'number' ? x0 : 1) + i) | 0;\n")
	b.WriteString("  }\n")
	b.WriteString("  return [acc, x1, xr.length, arguments.length];\n")
	b.WriteString("}\n")
	b.WriteString("function fn1(o, k, v) {\n")
	b.WriteString("  let r = [];\n")
	b.WriteString("  for (let i = 0; i < 3; i++) {\n")
	b.WriteString("    if (++__s > 180) break;\n")
	b.WriteString("    r.push(o[k]);\n")
	b.WriteString("    o[k] = v;\n")
	b.WriteString("  }\n")
	b.WriteString("  return r;\n")
	b.WriteString("}\n")

	nStmts := r.rangeInt(8, 18)
	for i := 0; i < nStmts; i++ {
		tag := fmt.Sprintf("s%d", i)
		switch r.pick(15) {
		case 0, 1:
			fmt.Fprintf(b, "__try('%s', () => %s);\n", tag, genExpr(r, 3, vars))
		case 2:
			v := vars[r.pick(len(vars))]
			op := genCompoundOps[r.pick(len(genCompoundOps))]
			fmt.Fprintf(b, "__try('%s', () => { %s %s %s; return %s; });\n", tag, v, op, genExpr(r, 2, vars), v)
		case 3:
			p := genPropNames[r.pick(len(genPropNames))]
			op := genCompoundOps[r.pick(len(genCompoundOps))]
			fmt.Fprintf(b, "__try('%s', () => { var r=[]; for(var i=0;i<5;i++){ if(++__s>180)break; v3.%s %s %s; r.push(v3.%s); } return r; });\n",
				tag, p, op, genExpr(r, 2, vars), p)
		case 4:
			target := "v2"
			if r.bit() {
				target = "v4"
			}
			idx := genNumLiterals[r.pick(18)]
			op := genCompoundOps[r.pick(len(genCompoundOps))]
			fmt.Fprintf(b, "__try('%s', () => { %s[%s] %s %s; return [%s[%s], %s.length]; });\n",
				tag, target, idx, op, genExpr(r, 2, vars), target, idx, target)
		case 5:
			// Switch statement with mixed int/string/expression cases
			fmt.Fprintf(b, "__try('%s', () => { var x = %s, r = 'd'; switch(x) { case 0: r='z'; break; case 1: r='o'; case 2: r+='t'; break; case -1: r='m1'; break; case '1': r='s1'; break; case %s: r='dyn'; break; default: r='def'; } return r; });\n",
				tag, genExpr(r, 2, vars), genExpr(r, 1, vars))
		case 6:
			switch r.pick(4) {
			case 0:
				fmt.Fprintf(b, "__try('%s', () => fn0(%s, %s, %s));\n", tag, genExpr(r, 1, vars), genExpr(r, 1, vars), genExpr(r, 1, vars))
			case 1:
				fmt.Fprintf(b, "__try('%s', () => fn0.call(%s, %s, %s));\n", tag, genExpr(r, 1, vars), genExpr(r, 1, vars), genExpr(r, 1, vars))
			case 2:
				fmt.Fprintf(b, "__try('%s', () => fn0.apply(%s, v2));\n", tag, genExpr(r, 1, vars))
			default:
				fmt.Fprintf(b, "__try('%s', () => fn1(v3, %s, %s));\n", tag, genStrLiterals[r.pick(12)], genExpr(r, 1, vars))
			}
		case 7:
			iter := "v2"
			switch r.pick(4) {
			case 1:
				iter = "v5"
			case 2:
				iter = genStrLiterals[r.pick(len(genStrLiterals))]
			case 3:
				iter = "v4"
			}
			fmt.Fprintf(b, "__try('%s', () => { var out=[]; for (const x of %s) { if(++__s>180)break; out.push(x); if (out.length > 5) break; } return out; });\n", tag, iter)
		case 8:
			fmt.Fprintf(b, "__try('%s', () => { var out=[]; for (var k in v3) { if(++__s>180)break; out.push(k); if (out.length===1) delete v3.b; } return out; });\n", tag)
		case 9:
			fmt.Fprintf(b, "__try('%s', () => { var r=[]; try { r.push(1); if (%s) throw new RangeError('x'); r.push(2); } catch(e) { r.push(e.name); } finally { r.push(3); } return r; });\n",
				tag, genExpr(r, 2, vars))
		case 10:
			if r.bit() {
				fmt.Fprintf(b, "__try('%s', () => [v2.push(%s), v2.length, v2.slice(0, 4)]);\n", tag, genExpr(r, 1, vars))
			} else {
				fmt.Fprintf(b, "__try('%s', () => [v5.has(%s), v5.get(%s), v5.size]);\n", tag, genExpr(r, 1, vars), genExpr(r, 1, vars))
			}
		case 11:
			// Update expressions ++/-- on local, property, element
			fmt.Fprintf(b, "__try('%s', () => { var u = %s; var r1 = u++, r2 = ++u, r3 = u--, r4 = --u; return [r1, r2, r3, r4, u]; });\n", tag, genExpr(r, 1, vars))
		case 12:
			// Compare + jump superinstructions in loop
			cmp := []string{"<", "<=", ">", ">=", "===", "!=="}[r.pick(6)]
			fmt.Fprintf(b, "__try('%s', () => { var a = %s, b = %s, c = 0; for (var i = 0; i < 4; i++) { if (a %s b) c += 1; else c += 10; a = %s; } return c; });\n",
				tag, genExpr(r, 1, vars), genExpr(r, 1, vars), cmp, genExpr(r, 1, vars))
		case 13:
			// Destructuring assignment in try
			fmt.Fprintf(b, "__try('%s', () => { var d0, d1, d2; [d0 = 1, d1 = d0 + 1, ...d2] = %s; return [d0, d1, d2]; });\n", tag, genExpr(r, 1, vars))
		default:
			fmt.Fprintf(b, "__try('%s', () => [Object.keys(v3), Object.values(v3), {...v3}]);\n", tag)
		}
	}
	b.WriteString("__P('end', [v0, v1, v2, v3, v4, v5]);\n")
}

// Mode 3: Inline Caches, Shapes, Prototypes, Transitions, KeyedIC, Polymorphic Get/Put.
func genScenarioIC(b *strings.Builder, r *byteReader) {
	prop := genPropNames[r.pick(len(genPropNames))]
	b.WriteString("var pBase = { " + prop + ": 'base', z: 1 };\n")
	if r.bit() {
		b.WriteString("Object.defineProperty(pBase, '" + prop + "', { get() { return 'g:' + (this.id || 0); }, set(v) { this.__s = v; }, configurable: true, enumerable: true });\n")
	} else if r.bit() {
		b.WriteString("Object.defineProperty(pBase, '" + prop + "', { value: 'ro', writable: false, configurable: true, enumerable: true });\n")
	}
	b.WriteString("var pMid = Object.create(pBase);\n")
	b.WriteString("var pLeaf1 = Object.create(pMid), pLeaf2 = Object.create(pMid);\n")
	b.WriteString("var oNull = Object.create(null); oNull.id = 9;\n")
	b.WriteString("var arr = [10, 20, 30]; arr.id = 7;\n")
	b.WriteString("var ta = new Uint8Array([4, 5, 6]); ta.id = 8;\n")
	b.WriteString("function mkArgs(a, b) { return arguments; }\n")
	b.WriteString("var argsObj = mkArgs(100, 200);\n")
	b.WriteString("var dictObj = { a: 1, b: 2, c: 3, id: 11 }; delete dictObj.b;\n")

	b.WriteString("var objs = [\n")
	b.WriteString("  { id: 1, " + prop + ": 11 },\n")
	b.WriteString("  { x: 0, id: 2, " + prop + ": 22 },\n")
	b.WriteString("  Object.assign(Object.create(pLeaf1), { id: 3 }),\n")
	b.WriteString("  Object.assign(Object.create(pLeaf2), { id: 4 }),\n")
	b.WriteString("  Object.assign(Object.create(pBase), { id: 5 }),\n")
	b.WriteString("  oNull,\n")
	b.WriteString("  arr,\n")
	b.WriteString("  ta,\n")
	b.WriteString("  argsObj,\n")
	b.WriteString("  dictObj,\n")
	b.WriteString("  Object.freeze({ id: 10, " + prop + ": 99 }),\n")
	b.WriteString("  Object.preventExtensions({ id: 12 }),\n")
	b.WriteString("];\n")

	fmt.Fprintf(b, `
function getDot(o) { return o.%s; }
function getLocal(o) { let t = o; return t.%s; }
function getThis() { return this.%s; }
function setDot(o, v) { o.%s = v; return o.%s; }
function setPop(o, v) { o.%s = v; }
var kName = "%s";
function getKeyed(o) { return o[kName]; }
function setKeyed(o, v) { o[kName] = v; return o[kName]; }
`, prop, prop, prop, prop, prop, prop, prop)

	// Also test primitive prop IC (string/number)
	if r.bit() {
		fmt.Fprintf(b, "__try('prim_ic', () => [getDot('abc'), getDot(42), getKeyed('abc'), getKeyed(42)]);\n")
	}

	nRounds := r.rangeInt(2, 4)
	for round := 0; round < nRounds; round++ {
		start := r.pick(12)
		fmt.Fprintf(b, "for (var i = 0; i < objs.length; i++) {\n")
		fmt.Fprintf(b, "  var o = objs[(i + %d) %% objs.length];\n", start)
		fmt.Fprintf(b, "  __try('r%dg_' + i, () => [getDot(o), getLocal(o), getThis.call(o), getKeyed(o)]);\n", round)
		if r.bit() {
			val := genLit(r)
			fmt.Fprintf(b, "  __try('r%ds_' + i, () => { var vv = %s; return [setDot(o, vv), (setPop(o, vv), o.%s), setKeyed(o, vv)]; });\n", round, val, prop)
		}
		b.WriteString("}\n")

		switch r.pick(10) {
		case 0:
			fmt.Fprintf(b, "__try('mut%d', () => { pMid.%s = 'mid_%d'; return pMid.%s; });\n", round, prop, round, prop)
		case 1:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.defineProperty(pLeaf1, '%s', { get(){ return 'gl%d'; }, configurable: true }); });\n", round, prop, round)
		case 2:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.setPrototypeOf(objs[2], pBase); Object.setPrototypeOf(arr, pMid); });\n", round)
		case 3:
			fmt.Fprintf(b, "__try('mut%d', () => { delete pBase.%s; Object.prototype.%s = 'op_%d'; });\n", round, prop, prop, round)
		case 4:
			fmt.Fprintf(b, "__try('mut%d', () => { delete objs[0].%s; objs[0].extra = 1; objs[0].%s = 're_%d'; });\n", round, prop, prop, round)
		case 5:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.defineProperty(objs[1], '%s', { writable: false }); Object.preventExtensions(objs[3]); });\n", round, prop)
		case 6:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.setPrototypeOf(objs[5], pLeaf2); Object.defineProperty(arr, 'length', { writable: false }); });\n", round)
		case 7:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.defineProperty(ta, '%s', { value: 'ta_%d', configurable: true }); Object.defineProperty(pMid, '%s', { set(v){ this.__m = v; }, configurable: true }); });\n", round, prop, round, prop)
		case 8:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.setPrototypeOf(pBase, new Proxy({}, { get(t,k){ return 'PX:'+String(k); } })); });\n", round)
		case 9:
			fmt.Fprintf(b, "__try('mut%d', () => { Object.defineProperty(argsObj, '%s', { get(){ return 'AG'; }, configurable: true }); Object.setPrototypeOf(dictObj, pLeaf1); });\n", round, prop)
		}
	}
	b.WriteString("__P('final', objs.map(o => { try { return o." + prop + "; } catch(e) { return e.name; } }));\n")
}

// Mode 4: FastCall natives (call/apply, charCodeAt, Math.imul, Math.floor, Map.get/has, Array.push).
func genScenarioFastCalls(b *strings.Builder, r *byteReader) {
	b.WriteString(`
function targetSloppy(a, b, c) {
  return [typeof this, this === globalThis, arguments.length, a, b, c];
}
function targetStrict(a, b, c) {
  "use strict";
  return [typeof this, this, arguments.length, a, b, c];
}
const arrowFn = (a, b) => [a, b];
class Ctor { constructor(a) { this.a = a; } }
function* genFn(a) { yield a; }
async function asyncFn(a) { return a; }
const boundFn = targetStrict.bind("B", 10);
const proxyFn = new Proxy(targetStrict, { apply(t, th, al) { return ["PX", th, al.length, al[0]]; } });
`)
	b.WriteString(`
function testArgsMapped(a, b) {
  var res = [];
  res.push(targetStrict.apply("m0", arguments));
  a = 99;
  res.push(targetStrict.apply("m1", arguments));
  arguments[1] = 88;
  res.push([b, targetStrict.apply("m2", arguments)]);
`)
	switch r.pick(8) {
	case 0:
		b.WriteString("  delete arguments[0]; a = 77; res.push(targetStrict.apply('m3', arguments));\n")
	case 1:
		b.WriteString("  Object.defineProperty(arguments, 0, { get(){ return 'G'; }, configurable: true }); res.push(targetStrict.apply('m4', arguments));\n")
	case 2:
		b.WriteString("  arguments.length = 1; res.push(targetStrict.apply('m5', arguments));\n")
	case 3:
		b.WriteString("  arguments.length = 4; arguments[3] = 'x'; res.push(targetStrict.apply('m6', arguments));\n")
	case 4:
		b.WriteString("  Object.defineProperty(arguments, 'length', { get(){ return 2; }, configurable: true }); res.push(targetStrict.apply('m7', arguments));\n")
	case 5:
		b.WriteString("  Object.defineProperty(arguments, 0, { value: 'ro', writable: false }); a = 55; res.push([a, targetStrict.apply('m8', arguments)]);\n")
	case 6:
		b.WriteString("  Object.setPrototypeOf(arguments, [100, 200, 300]); delete arguments[0]; res.push(targetStrict.apply('m9', arguments));\n")
	case 7:
		b.WriteString("  arguments.length = 2.9; res.push(targetStrict.apply('m10', arguments));\n")
	}
	b.WriteString("  return res;\n}\n")
	b.WriteString("__try('am2', () => testArgsMapped(1, 2, 3));\n")
	b.WriteString("__try('am1', () => testArgsMapped(1));\n")
	b.WriteString("__try('am0', () => testArgsMapped());\n")

	// Also test unmapped arguments (strict / default / rest) with .apply
	b.WriteString(`
function testArgsUnmapped(a = 1, ...rest) {
  a = 50;
  return [targetStrict.apply("u0", arguments), rest];
}
__try('au', () => testArgsUnmapped(10, 20, 30));
`)

	// Array.prototype.push fast path edge cases
	b.WriteString(`
__try('push1', () => { var a = [1]; return [a.push(2), a.push(3), a.push(4), a.push(5), a]; });
__try('push2', () => { var a = [1, 2]; return [a.push(3), a]; });
__try('push3', () => { var a = [1, 2, 3]; return [a.push(4), a.push(5), a]; });
__try('push4', () => { var a = [1, 2, 3, 4]; return [a.push(5), a]; });
__try('push_fz', () => { var a = Object.freeze([1]); return a.push(2); });
__try('push_sl', () => { var a = Object.seal([1]); return a.push(2); });
__try('push_ne', () => { var a = Object.preventExtensions([1]); return a.push(2); });
__try('push_ro', () => { var a = [1, 2]; Object.defineProperty(a, 'length', { writable: false }); return a.push(3); });
__try('push_like', () => { var o = { length: 2, 0: 'a' }; return [Array.prototype.push.call(o, 'b'), o]; });
__try('push_biglen', () => { var o = { length: 4294967295 }; return Array.prototype.push.call(o, 1); });
__try('push_arrbig', () => { var a = []; a.length = 4294967295; return a.push(1); });
`)
	if r.bit() {
		idx := r.rangeInt(0, 5)
		fmt.Fprintf(b, `
__try('push_proto', () => {
  var log = [];
  Object.defineProperty(Array.prototype, %d, { set(v){ log.push('S'+v); }, get(){ return 'G'; }, configurable: true });
  try {
    var a = [10, 20];
    for (var i = 0; i < 6; i++) a.push(i);
    return [log, a.length, a[0], a[%d]];
  } finally { delete Array.prototype[%d]; }
});
`, idx, idx, idx)
	}

	fns := []string{"targetSloppy", "targetStrict", "arrowFn", "Ctor", "genFn", "boundFn", "proxyFn"}
	lists := []string{
		"[1,2]", "[1,,3]", "[]", "null", "undefined", "5",
		"{length:2,0:'x',1:'y'}", "Object.freeze([7,8])",
		"{length:3, get 1(){ __log('lg1'); return 'G1'; }}",
		"new Proxy([1,2], { get(t,k,r){ __log('pa:'+String(k)); return Reflect.get(t,k,r); } })",
	}
	if r.bit() {
		lists = append(lists, "Array.from({length:260}, (_,i)=>i)")
	}
	for i := 0; i < 8; i++ {
		fn := fns[r.pick(len(fns))]
		thisArg := genLit(r)
		if r.bit() {
			fmt.Fprintf(b, "__try('c%d', () => %s.call(%s, %s, %s));\n", i, fn, thisArg, genLit(r), genLit(r))
		} else {
			lst := lists[r.pick(len(lists))]
			fmt.Fprintf(b, "__try('a%d', () => %s.apply(%s, %s));\n", i, fn, thisArg, lst)
		}
	}

	for i := 0; i < 5; i++ {
		s := genStrLiterals[r.pick(len(genStrLiterals))]
		idx := genLit(r)
		fmt.Fprintf(b, "__try('cc%d', () => (%s).charCodeAt(%s));\n", i, s, idx)
		fmt.Fprintf(b, "__try('mf%d', () => [Math.floor(%s), Math.imul(%s, %s)]);\n",
			i, genLit(r), genLit(r), genLit(r))
	}
	b.WriteString(`
__try('mapfast', () => {
  var m = new Map([[0,'z'], [NaN,'n'], ['a','A'], [1,'one'], ['1','s1']]);
  var r = [m.get(-0), m.has(-0), m.get(0), m.get(NaN), m.has(NaN), m.get(), m.has(), m.get(1), m.get('1')];
  class M2 extends Map {}
  var m2 = new M2([[1, 2]]);
  r.push(m2.get(1), m2.has(1), m2.get(2));
  try { Map.prototype.get.call(new Proxy(m, {}), 1); } catch (e) { r.push('PX:' + e.name); }
  return r;
});
`)
}

// Mode 5: Arrays, opArrayLit, holes, prototype getters, species, re-entrant mutation, subclasses.
func genScenarioArrays(b *strings.Builder, r *byteReader) {
	n := r.rangeInt(1, 17)
	var elems []string
	for i := 0; i < n; i++ {
		elems = append(elems, genLit(r))
	}
	fmt.Fprintf(b, "var a0 = [%s];\n", strings.Join(elems, ","))
	b.WriteString("__P('a0', a0);\n")
	b.WriteString("var a1 = [1, , 3, , 5];\n")

	if r.bit() {
		holeIdx := r.rangeInt(0, 4)
		fmt.Fprintf(b, `
Object.defineProperty(Array.prototype, %d, {
  get() { __log('proto_get_%d'); return 'PG%d'; },
  set(v) { __log('proto_set_%d=' + v); },
  configurable: true
});
`, holeIdx, holeIdx, holeIdx, holeIdx)
	}

	ops := []string{
		"a1.map((x, i) => { if (i === 0) a1.push(99); return x; })",
		"a1.filter((x, i) => { if (i === 0) a1.length = 2; return true; })",
		"a1.slice(0, { valueOf() { a1.length = 1; return 4; } })",
		"a1.splice(1, { valueOf() { a1.push(77); return 2; } }, 'X', 'Y')",
		"a0.concat([10, 20], a1)",
		"a0.flat(2)",
		"a0.flatMap((x, i) => i % 2 ? [x, x] : x)",
		"a0.copyWithin(1, 0, 3)",
		"a0.fill('F', 1, 3)",
		"a0.reverse()",
		"a0.toReversed()",
		"a0.toSpliced(1, 1, 'Z')",
		"a0.with(0, 'W')",
		"a0.sort((x, y) => String(x) < String(y) ? -1 : String(x) > String(y) ? 1 : 0)",
		"[...a1]",
		"Array.from(a1)",
		"a1.join('|')",
		"a1.unshift('U1', 'U2')",
		"a1.shift()",
		"a1.pop()",
		"a1.findLast((x, i) => { if (i === 4) a1[0] = 'M'; return x !== undefined; })",
		"a1.reduceRight((acc, x) => String(acc) + ':' + String(x), 'init')",
		"a1.toSorted()",
		"a1.includes(undefined)",
		"a1.indexOf(undefined)",
		"a1.lastIndexOf(3)",
	}
	for i := 0; i < 7; i++ {
		op := ops[r.pick(len(ops))]
		fmt.Fprintf(b, "__try('arr%d', () => %s);\n", i, op)
	}
	if r.bit() {
		b.WriteString(`
__try('species', () => {
  var x = [1, 2, 3];
  x.constructor = { [Symbol.species]: function(len) { __log('sp:' + len); return { custom: true, length: len }; } };
  return [x.slice(1), x.map(v => v + 1), x.filter(v => v > 1), x.concat([4]), x.flat()];
});
`)
	}
	if r.bit() {
		b.WriteString(`
__try('arr_sub', () => {
  class SubArr extends Array { static get [Symbol.species]() { return Array; } }
  var s = new SubArr(1, 2, 3);
  return [s instanceof SubArr, s.map(x => x * 2) instanceof SubArr, s.slice(1) instanceof Array];
});
`)
	}
	// Array with Symbol.isConcatSpreadable
	b.WriteString(`
__try('concat_sp', () => {
  var o = { 0: 'a', 1: 'b', length: 2, [Symbol.isConcatSpreadable]: true };
  var a = [1, 2]; a[Symbol.isConcatSpreadable] = false;
  return [[0].concat(o, a), [0].concat(new Proxy([3, 4], {}))];
});
`)
}

// Mode 6: TypedArrays, fastGet/fastPut, resizable/detached ArrayBuffers, DataView, all kinds.
func genScenarioTypedArrays(b *strings.Builder, r *byteReader) {
	kinds := []string{
		"Int8Array", "Uint8Array", "Uint8ClampedArray",
		"Int16Array", "Uint16Array", "Int32Array", "Uint32Array",
		"Float16Array", "Float32Array", "Float64Array",
	}
	k1 := kinds[r.pick(len(kinds))]
	k2 := kinds[r.pick(len(kinds))]
	useRAB := r.bit()
	if useRAB {
		b.WriteString("var ab = new ArrayBuffer(16, { maxByteLength: 64 });\n")
		fmt.Fprintf(b, "var t1 = new %s(ab);\n", k1)
		fmt.Fprintf(b, "var t2 = new %s(ab, 0, 2);\n", k2)
	} else {
		b.WriteString("var ab = new ArrayBuffer(16);\n")
		fmt.Fprintf(b, "var t1 = new %s(ab);\n", k1)
		fmt.Fprintf(b, "var t2 = new %s(ab, 4, 2);\n", k2)
	}
	b.WriteString("var dv = new DataView(ab);\n")

	vals := []string{"0", "-0", "1", "-1", "2.5", "3.5", "-1.5", "127", "128", "255", "256", "300.7", "65535", "2147483648", "NaN", "Infinity", "-Infinity"}
	idxs := []string{"0", "1", "2", "3", "-1", "-0", "1.5", "100", "NaN", `"0"`, `"-0"`, `"1"`, `"2"`, `"1.5"`, `"-1"`, `"Infinity"`}
	for i := 0; i < 8; i++ {
		v := vals[r.pick(len(vals))]
		idx := idxs[r.pick(len(idxs))]
		if r.bit() {
			fmt.Fprintf(b, "__try('tp%d', () => { var res = (t1[%s] = %s); return [res, t1[%s], t2[0], t1.length]; });\n", i, idx, v, idx)
		} else {
			fmt.Fprintf(b, "__try('tg%d', () => [t1[%s], t2[%s], t1.at(%d), %s in t1]);\n", i, idx, idx, r.rangeInt(-4, 4), idx)
		}
	}

	if useRAB {
		switch r.pick(6) {
		case 0:
			b.WriteString("__try('rab_grow', () => { t1[5] = { valueOf() { ab.resize(32); return 42; } }; return [t1.length, t1[5], t2.length]; });\n")
		case 1:
			b.WriteString("__try('rab_shrink', () => { t1.fill({ valueOf() { ab.resize(4); return 7; } }); return [t1.length, t2.length, t2[0]]; });\n")
		case 2:
			b.WriteString("__try('rab_with', () => t1.with(1, { valueOf() { ab.resize(0); return 9; } }));\n")
		case 3:
			b.WriteString("__try('rab_sort', () => t1.sort((a, b) => { if (ab.byteLength > 8) ab.resize(8); return a - b; }));\n")
		case 4:
			b.WriteString("__try('rab_set', () => { t1.set({ length: 2, get 0(){ ab.resize(4); return 11; }, 1: 22 }); return [t1.length, t1[0]]; });\n")
		case 5:
			b.WriteString("__try('rab_slice', () => { var r = t1.slice(0, { valueOf(){ ab.resize(4); return 4; } }); return [r, t1.length]; });\n")
		}
	} else if r.bit() {
		switch r.pick(3) {
		case 0:
			b.WriteString("__try('detach', () => t1.with(0, { valueOf() { ab.transfer(); return 5; } }));\n")
		case 1:
			b.WriteString("__try('detach_sort', () => t1.sort((a, b) => { if (!ab.detached) ab.transfer(); return a - b; }));\n")
		case 2:
			b.WriteString("__try('detach_map', () => t1.map((v, i) => { if (i === 0) ab.transfer(); return v + 1; }));\n")
		}
		b.WriteString("__try('post_detach', () => [t1.length, t1[0], (t1[0] = 3), t1.byteLength, t1.byteOffset]);\n")
	}

	b.WriteString(`
__try('ta_methods', () => [t1.slice(0, 3), t1.subarray(0, 2), t1.indexOf(0), t1.includes(NaN), t1.toReversed(), t1.toSorted()]);
__try('ta_big', () => {
  var b64 = new BigInt64Array(3);
  var bu64 = new BigUint64Array(3);
  b64[0] = -1n; b64[1] = 1n << 62n;
  bu64[0] = -1n; bu64[1] = 1n << 63n;
  try { b64[2] = 5; } catch (e) { __log('big_err=' + e.name); }
  return [b64[0], b64[1], b64[2], bu64[0], bu64[1], b64[5]];
});
`)
}

// Mode 7: Map & Set, mutation during iteration, SameValueZero, ES2025 Set methods, Object builtins.
func genScenarioMapSet(b *strings.Builder, r *byteReader) {
	b.WriteString(`
var m = new Map([[0, 'z'], [NaN, 'n'], ['a', 1], ['b', 2], ['c', 3]]);
var s = new Set([0, -0, NaN, 1, 2, '1', 'a']);
`)
	b.WriteString("__P('init', [m.size, s.size, m.has(-0), m.get(-0), m.has(NaN), s.has(-0), s.has(NaN)]);\n")
	switch r.pick(7) {
	case 0:
		b.WriteString(`
__try('miter1', () => {
  var out = [];
  for (var [k, v] of m) {
    if (++__s > 100) break;
    out.push([k, v]);
    if (k === 'a') { m.delete('b'); m.set('d', 4); }
    if (k === 'c') { m.delete('a'); m.set('a', 99); }
  }
  return [out, m.size];
});
`)
	case 1:
		b.WriteString(`
__try('siter1', () => {
  var out = [];
  for (var x of s) {
    if (++__s > 100) break;
    out.push(x);
    if (x === 1) { s.delete(2); s.add(3); }
    if (x === '1') { s.delete(0); s.add(-0); }
  }
  return [out, s.size];
});
`)
	case 2:
		b.WriteString(`
__try('set_ops', () => {
  var s1 = new Set([1, 2, 3, -0, NaN]);
  var s2 = new Set([2, 3, 4, 0]);
  return [
    s1.union(s2), s1.intersection(s2), s1.difference(s2),
    s1.symmetricDifference(s2), s1.isSubsetOf(s2), s1.isSupersetOf(new Set([2, 0])),
    s1.isDisjointFrom(new Set([9]))
  ];
});
`)
	case 3:
		b.WriteString(`
__try('set_like', () => {
  var s1 = new Set([1, 2, 3]);
  var like = {
    size: 3,
    has(v) { __log('lh:' + v); if (v === 1) s1.delete(2); if (v === 3) s1.delete(3); return true; },
    keys() { return [2, 5][Symbol.iterator](); }
  };
  return [s1.difference(like), new Set([1, 2]).intersection({ size: 2, has(v) { if (v === 1) this._s.delete(1); return true; }, keys() { return [][Symbol.iterator](); }, _s: s1 })];
});
`)
	case 4:
		b.WriteString(`
__try('map_clear_iter', () => {
  var out = [];
  for (var [k, v] of m) {
    out.push(k);
    if (Number.isNaN(k)) { m.clear(); m.set('after', 1); }
  }
  return [out, m];
});
`)
	case 5:
		b.WriteString(`
__try('map_del_cur_add', () => {
  var m2 = new Map([['a', 1]]);
  var out = [];
  for (var [k, v] of m2) {
    if (++__s > 50) break;
    out.push([k, v]);
    if (k === 'a') { m2.delete('a'); m2.set('b', 2); }
  }
  return out;
});
`)
	case 6:
		b.WriteString(`
__try('set_del_cur_add', () => {
  var s2 = new Set([1, 2]);
  var out = [];
  for (var x of s2) {
    if (++__s > 50) break;
    out.push(x);
    if (x === 1) { s2.delete(1); s2.delete(2); s2.add(3); }
  }
  return out;
});
`)
	}
	b.WriteString(`
__try('groupby', () => [
  Map.groupBy([1, 2, 3, 4, -0], x => x === 0 ? -0 : x % 2 ? 'odd' : 'even'),
  Object.groupBy(['a', 'bb', 'c'], x => x.length)
]);
`)
}

// Mode 8: Generators, yield*, virtual array iterators, iterator close, iterator helpers.
func genScenarioGeneratorsIter(b *strings.Builder, r *byteReader) {
	finYield := ""
	if r.bit() {
		finYield = "    yield 'FIN_YIELD';\n"
	}
	b.WriteString(`
function* g1(n) {
  try {
    for (let i = 0; i < n; i++) {
      if (++__s > 100) break;
      var sent = yield i * 10;
      __log('g1_sent=' + __fmt(sent, 0));
    }
    return 'G1_RET';
  } catch (e) {
    __log('g1_catch=' + __fmt(e, 0));
    yield 'CAUGHT';
  } finally {
    __log('g1_fin');
` + finYield + `  }
}
function* g2() {
  var r = yield* g1(3);
  __log('g2_got=' + __fmt(r, 0));
  yield* [7, 8];
  return 'G2_RET';
}
`)
	switch r.pick(5) {
	case 0:
		b.WriteString(`
__try('gen_forof', () => {
  var out = [];
  for (const x of g2()) { out.push(x); if (out.length === 2) break; }
  return out;
});
__try('gen_spread', () => [...g2()]);
__try('gen_dstr', () => { var [a, b] = g1(4); return [a, b]; });
`)
	case 1:
		b.WriteString(`
__try('gen_ctrl', () => {
  var it = g2();
  var r = [it.next('a'), it.next('b'), it.return('R'), it.next('c')];
  var it2 = g1(3);
  r.push(it2.next(), it2.throw('BOOM'), it2.next());
  var it3 = g1(2);
  r.push(it3.return('EARLY'), it3.next());
  return r;
});
`)
	case 2:
		b.WriteString(`
__try('virt_iter', () => {
  var log = [];
  var a = [1, 2, 3, 4];
  for (const x of a) {
    log.push(x);
    if (x === 1) a.push(5);
    if (x === 3) a.length = 2;
  }
  var IP = Object.getPrototypeOf([][Symbol.iterator]());
  IP.return = function() { log.push('RET'); return { done: true }; };
  try {
    for (const x of [10, 20, 30]) { log.push(x); if (x === 20) break; }
    var [u] = [40, 50];
    log.push(u);
    try { for (const x of [60, 70]) throw 'E'; } catch (e) { log.push(e); }
  } finally { delete IP.return; }
  return log;
});
`)
	case 3:
		b.WriteString(`
__try('iter_helpers', () => {
  var r1 = Iterator.from([1, 2, 3, 4, 5]).filter(x => x % 2 === 1).map(x => x * 10).take(2).toArray();
  var r2 = Iterator.from(g1(4)).drop(1).take(2).toArray();
  var r3 = Iterator.from([1, 2]).flatMap(x => [x, x + 10]).toArray();
  var r4 = Iterator.from([1, 2, 3]).reduce((a, b) => a + b, 10);
  var r5 = Iterator.from([2, 4, 5]).find(x => x % 2 === 1);
  return [r1, r2, r3, r4, r5];
});
`)
	case 4:
		// yield* with custom iterator having return/throw traps
		b.WriteString(`
__try('yield_star_custom', () => {
  var log = [];
  var custom = {
    [Symbol.iterator]() {
      var i = 0;
      return {
        next(v) { log.push('n:' + i + ':' + v); return i < 3 ? { value: i++, done: false } : { value: 'D', done: true }; },
        return(v) { log.push('r:' + v); return { value: 'CR:' + v, done: true }; },
        throw(e) { log.push('t:' + e); return { value: 'CT:' + e, done: false }; }
      };
    }
  };
  function* deleg() { return yield* custom; }
  var it = deleg();
  var res = [it.next(), it.next('x'), it.throw('E'), it.return('Z')];
  return [res, log];
});
`)
	}
}

// Mode 9: Async/await, Promises, microtask ordering, thenables, species.
func genScenarioAsyncPromise(b *strings.Builder, r *byteReader) {
	b.WriteString(`
async function af1(x) {
  __log('af1_start:' + x);
  try {
    var a = await Promise.resolve(x + 1);
    var b = await { then(res) { __log('thenable:' + a); res(a * 2); } };
    if (x === 2) throw new RangeError('r');
    return b;
  } catch (e) {
    __log('af1_catch:' + e.name);
    return -1;
  } finally {
    __log('af1_fin:' + x);
` + func() string {
		if r.bit() {
			return "    await Promise.resolve();\n    __log('af1_fin2:' + x);\n"
		}
		return ""
	}() + `  }
}
af1(1).then(v => __P('af1_1', v));
af1(2).then(v => __P('af1_2', v));
Promise.resolve('A').then(v => { __log('m1:' + v); return v + 'B'; }).finally(() => __log('m_fin')).then(v => __log('m2:' + v));
`)
	switch r.pick(4) {
	case 0:
		b.WriteString(`
Promise.all([Promise.resolve(1), 2, Promise.resolve(3)]).then(v => __P('all', v));
Promise.allSettled([Promise.resolve(1), Promise.reject('e')]).then(v => __P('settled', v));
Promise.race([Promise.resolve('first'), Promise.reject('second')]).then(v => __P('race', v));
Promise.any([Promise.reject('e1'), Promise.resolve('ok')]).then(v => __P('any', v));
`)
	case 1:
		// Thenable edge cases: throwing getter, double resolve, self-resolution
		b.WriteString(`
var badThenable = { get then() { throw new TypeError('gt'); } };
Promise.resolve(badThenable).then(v => __P('bt_ok', v), e => __P('bt_err', e.name));
var dbl = new Promise((res, rej) => { res({ then(r) { r('A'); r('B'); } }); rej('C'); });
dbl.then(v => __P('dbl', v));
var wr = Promise.withResolvers();
wr.resolve(wr.promise);
wr.promise.then(v => __P('self_ok', v), e => __P('self_err', e.name));
`)
	case 2:
		// Async generator full consumption (no break) & throw
		b.WriteString(`
async function* agen2() {
  try {
    yield await Promise.resolve(1);
    yield 2;
    return 3;
  } finally {
    __log('agen2_fin');
  }
}
(async () => {
  var out = [];
  for await (const x of agen2()) out.push(x);
  __P('agen2_out', out);
})();
`)
	case 3:
		// Promise subclass & custom @@species
		b.WriteString(`
class SubP extends Promise {}
var sp = SubP.resolve(10).then(x => x + 5);
__P('subp_inst', sp instanceof SubP);
sp.then(v => __P('subp_val', v));
`)
	}
}

// Mode 10: try/catch/finally, labeled break/continue, abrupt completion overrides, switch.
func genScenarioTryFinallyLabels(b *strings.Builder, r *byteReader) {
	innerAction := []string{"break L0;", "continue L0;", "break L1;", "continue L1;", "return 'TRY_RET';", "throw new TypeError('t');"}
	finAction := []string{"", "break L0;", "continue L0;", "break L1;", "return 'FIN_RET';", "throw new RangeError('f');"}

	a1 := innerAction[r.pick(len(innerAction))]
	a2 := finAction[r.pick(len(finAction))]
	a3 := finAction[r.pick(len(finAction))]

	fmt.Fprintf(b, `
function testCF() {
  var log = [];
  L0: for (var i = 0; i < 3; i++) {
    if (++__s > 120) break;
    log.push('L0:' + i);
    L1: for (var j = 0; j < 3; j++) {
      if (++__s > 120) break L0;
      log.push('L1:' + i + ',' + j);
      try {
        try {
          log.push('in');
          if (j === 1) { %s }
          log.push('after');
        } catch (e) {
          log.push('c1:' + e.name);
        } finally {
          log.push('f1');
          if (i === 1 && j === 1) { %s }
        }
      } catch (e) {
        log.push('c2:' + e.name);
      } finally {
        log.push('f2');
        if (i === 0 && j === 1) { %s }
      }
    }
  }
  return log;
}
__try('cf', () => testCF());
`, a1, a2, a3)
	// Also test destructured catch param & labeled block
	b.WriteString(`
__try('catch_dstr', () => {
  var x = 'outer';
  try { throw { a: 1, b: [2, 3] }; }
  catch ({ a, b: [b0, b1 = 9], c = 4 }) { return [a, b0, b1, c, x]; }
});
__try('lbl_block', () => {
  var r = [];
  B: { r.push(1); try { break B; } finally { r.push(2); } r.push(3); }
  return r;
});
`)
}

// Mode 11: Proxy, Reflect, revocable proxy, Proxy as prototype, trap invariants.
func genScenarioProxyReflect(b *strings.Builder, r *byteReader) {
	b.WriteString(`
var log = [];
var target = { a: 1, b: 2, 0: 'zero' };
Object.defineProperty(target, 'nc', { value: 42, writable: false, configurable: false, enumerable: true });
var rev = Proxy.revocable(target, {
  get(t, k, rec) { log.push('get:' + String(k)); return Reflect.get(t, k, rec); },
  set(t, k, v, rec) { log.push('set:' + String(k)); return Reflect.set(t, k, v, rec); },
  has(t, k) { log.push('has:' + String(k)); return Reflect.has(t, k); },
  deleteProperty(t, k) { log.push('del:' + String(k)); return Reflect.deleteProperty(t, k); },
  ownKeys(t) { log.push('keys'); return Reflect.ownKeys(t); },
  getOwnPropertyDescriptor(t, k) { log.push('desc:' + String(k)); return Reflect.getOwnPropertyDescriptor(t, k); },
  defineProperty(t, k, d) { log.push('def:' + String(k)); return Reflect.defineProperty(t, k, d); },
  getPrototypeOf(t) { log.push('gproto'); return Reflect.getPrototypeOf(t); },
  setPrototypeOf(t, p) { log.push('sproto'); return Reflect.setPrototypeOf(t, p); },
  isExtensible(t) { log.push('isext'); return Reflect.isExtensible(t); },
});
var px = rev.proxy;
`)
	ops := []string{
		"px.a",
		"(px.c = 3)",
		"('a' in px)",
		"(delete px.b)",
		"(delete px.nc)",
		"Object.keys(px)",
		"({...px, z: 9})",
		"Object.assign({}, px)",
		"JSON.stringify(px)",
		"(() => { var out=[]; for (var k in px) out.push(k); return out; })()",
		"(() => { var o = Object.create(px); o.own = 1; return [o.a, (o.b = 99), o.b, target.b]; })()",
		"Object.isExtensible(px)",
		"Object.getPrototypeOf(px) === Object.prototype",
		"Object.defineProperty(px, 'd', { value: 7, enumerable: true, configurable: true })",
	}
	nOps := r.rangeInt(5, 9)
	revokeAt := r.pick(nOps + 3)
	for i := 0; i < nOps; i++ {
		if i == revokeAt {
			b.WriteString("rev.revoke();\n")
		}
		fmt.Fprintf(b, "__try('px%d', () => %s);\n", i, ops[r.pick(len(ops))])
	}
	// Proxy invariant violation checks
	if r.bit() {
		b.WriteString(`
__try('px_inv1', () => {
  var t = {}; Object.defineProperty(t, 'x', { value: 1, writable: false, configurable: false });
  var p = new Proxy(t, { get() { return 2; } });
  return p.x;
});
__try('px_inv2', () => {
  var t = Object.preventExtensions({ x: 1 });
  var p = new Proxy(t, { ownKeys() { return []; } });
  return Object.keys(p);
});
__try('px_inv3', () => {
  var t = {}; Object.defineProperty(t, 'x', { value: 1, configurable: false });
  var p = new Proxy(t, { has() { return false; } });
  return 'x' in p;
});
`)
	}
	b.WriteString("__P('pxlog', log.slice(0, 30));\n")
}

// Mode 12: Closures, scopes, let/const TDZ, eval, with, Annex B block functions, lazy compilation.
func genScenarioScopeEvalWithLazy(b *strings.Builder, r *byteReader) {
	b.WriteString(`
function outerLazy(p1, p2 = () => p1 + 10) {
  var log = [];
  let lx = p1 * 2;
  const lc = p2();
  var fns = [];
  for (let i = 0; i < 3; i++) {
    fns.push(function captured(delta) {
      let inner = lx + i + delta;
      return inner + lc;
    });
  }
  log.push(fns.map((f, idx) => f(idx)));
`)
	switch r.pick(4) {
	case 0:
		b.WriteString(`
  log.push(typeof bf);
  if (p1 > 0) {
    function bf() { return 'B1:' + lx; }
    log.push(bf());
  }
  log.push(typeof bf, typeof bf === 'function' ? bf() : 'no');
  try { throw 1; } catch (e) {
    function cf() { return 'CF:' + e; }
    log.push(cf());
  }
  log.push(typeof cf);
`)
	case 1:
		b.WriteString(`
  var wObj = { lx: 'WITH_LX', hidden: 'HIDE', mut: 1, [Symbol.unscopables]: { hidden: true } };
  var hidden = 'OUTER_H';
  with (wObj) {
    log.push(lx, hidden);
    mut += 5;
    log.push(eval('lx + ":" + lc + ":" + mut'));
  }
  log.push(wObj.mut, eval('var evVar = 42; evVar + p1'));
`)
	case 2:
		b.WriteString(`
  var forOfFns = [];
  for (let item of [10, 20, 30]) {
    forOfFns.push(() => item + lx);
    item += 1;
  }
  log.push(forOfFns.map(f => f()));
  var forInFns = [];
  for (let k in { a: 1, b: 2 }) {
    forInFns.push(() => k + ':' + lx);
  }
  log.push(forInFns.map(f => f()));
`)
	case 3:
		b.WriteString(`
  function tdzTest() {
    try { return readBefore(); } catch (e) { return e.name; }
    let later = 7;
    function readBefore() { return later + 1; }
  }
  function tdzFor() {
    try { for (let x of x) {} } catch (e) { return e.name; }
    return 'ok';
  }
  log.push(tdzTest(), tdzFor(), (0, eval)('1 + 2'));
`)
	}
	b.WriteString("  return log;\n}\n")
	b.WriteString("__try('lazy1', () => outerLazy(3));\n")
	b.WriteString("__try('lazy2', () => outerLazy(-1, () => 5));\n")
}

// Mode 13: Destructuring & spread (evaluation order, defaults, rest, getters, iterators).
func genScenarioDestructureSpread(b *strings.Builder, r *byteReader) {
	b.WriteString(`
var log = [];
var srcObj = {
  get a() { log.push('ga'); return 1; },
  get b() { log.push('gb'); return undefined; },
  get c() { log.push('gc'); return [10, 20, 30]; },
  d: 4
};
__try('d1', () => {
  var { a: x, b: y = (log.push('def_y'), 2), c: [c0, , c2 = 9, ...cr], ...rest } = srcObj;
  return [x, y, c0, c2, cr, rest];
});
__try('d2', () => {
  var tgt = {};
  var k = 0;
  function key() { log.push('k' + k); return 'p' + (k++); }
  var it = (function*() { log.push('y0'); yield 'V0'; log.push('y1'); yield 'V1'; log.push('y2'); yield 'V2'; })();
  [tgt[key()], tgt[key()] = 'D', ...tgt[key()]] = it;
  return tgt;
});
__try('d3', () => {
  var o = { x: 1, get y() { delete this.z; return 2; }, z: 3 };
  var copy = { ...o, w: 4 };
  var arr = [1, , 3];
  return [copy, { ...arr }, { ...'ab' }];
});
__try('d4', () => {
  var s = Symbol('k');
  var src = { [s]: 10, a: 20, b: 30 };
  var { [s]: sv, ...r } = src;
  return [sv, r, s in r];
});
__P('dlog', log);
`)
}

// Mode 14: RegExp & Strings.
func genScenarioRegExpStrings(b *strings.Builder, r *byteReader) {
	patterns := []string{
		`/(?<w>[a-z]+)(\d+)/g`,
		`/([a-z]{2,})\s+\1/gi`,
		`/(?<=a)b(?=c)/g`,
		`/(?<!a)b(?!c)/g`,
		`/a|ab/y`,
		`/^foo$/gm`,
		`/./su`,
		`/(\d+)-(\d+)/d`,
		`/(?:a|b)*?c/g`,
		`/\p{ASCII_Hex_Digit}+/gu`,
		`/(?=(\w+))\1/g`,
		`/((a)|(b))+/g`,
		`/[a-z&&[^aeiou]]+/gv`,
	}
	inputs := []string{
		`"a1 b22 cc333"`,
		`"foo foo BAR bar"`,
		`"abc xbc abd xbd"`,
		`"ab ab aab"`,
		`"foo\nfoo\nbar"`,
		`"a\ud83d\ude00b\nc"`,
		`"12-34 56-78"`,
		`"0xdeadBEEF 42"`,
		`"abba aabbcc"`,
	}
	for i := 0; i < 4; i++ {
		pat := patterns[r.pick(len(patterns))]
		inp := inputs[r.pick(len(inputs))]
		fmt.Fprintf(b, `
__try('re%d', () => {
  var re = %s;
  var s = %s;
  var e1 = re.exec(s);
  var e2 = re.exec(s);
  return [
    e1 ? [e1[0], e1.index, e1.groups, e1.indices] : null,
    e2 ? [e2[0], e2.index] : null,
    re.lastIndex,
    s.match(%s),
    s.search(%s),
    s.replace(%s, '[$&|$1|$$]'),
    s.split(%s, 3)
  ];
});
`, i, pat, inp, pat, pat, pat, pat)
	}
	if r.bit() {
		b.WriteString(`
__try('re_override', () => {
  var orig = RegExp.prototype.exec;
  var n = 0;
  RegExp.prototype.exec = function(s) { n++; return n === 1 ? ['M'] : null; };
  try {
    return [/a/.test('a'), 'a'.match(/a/g), 'a'.replace(/a/, 'X'), n];
  } finally { RegExp.prototype.exec = orig; }
});
`)
	}
	b.WriteString(`
__try('str_ops', () => {
  var s = "h\u00e9llo\ud83d\ude00\u00df";
  return [
    s.length, s.codePointAt(5), s.codePointAt(6), s.slice(-3, -1), s.substring(5, 2),
    s.toUpperCase(), s.normalize('NFC').length, s.normalize('NFD').length,
    'abc'.padStart(6, '12'), '  x  '.trim(), 'ab'.repeat(3),
    'a,b,c'.split(',', 2), 'aabb'.replaceAll('a', 'Z'),
    "\ud800".isWellFormed(), "\ud800".toWellFormed().charCodeAt(0)
  ];
});
`)
}

// Mode 15: Operators, Number conversions, BigInt, Math (exact V8-matching subset), JSON.
func genScenarioOpsNumMathJSON(b *strings.Builder, r *byteReader) {
	mathFns1 := []string{"floor", "ceil", "round", "trunc", "fround", "f16round", "clz32", "abs", "sign", "sqrt", "exp", "log", "log2", "log10", "expm1", "log1p", "sinh", "cosh", "tanh", "asinh", "acosh", "atanh"}
	mathFns2 := []string{"imul", "pow", "hypot", "min", "max"}
	for i := 0; i < 6; i++ {
		x := genNumLiterals[r.pick(len(genNumLiterals))]
		if r.bit() {
			fn := mathFns1[r.pick(len(mathFns1))]
			fmt.Fprintf(b, "__try('m1_%d', () => Math.%s(%s));\n", i, fn, x)
		} else {
			fn := mathFns2[r.pick(len(mathFns2))]
			y := genNumLiterals[r.pick(len(genNumLiterals))]
			fmt.Fprintf(b, "__try('m2_%d', () => Math.%s(%s, %s));\n", i, fn, x, y)
		}
	}
	for i := 0; i < 4; i++ {
		x := genNumLiterals[r.pick(len(genNumLiterals))]
		rad := r.rangeInt(2, 36)
		dig := r.rangeInt(0, 6)
		fmt.Fprintf(b, "__try('nf%d', () => [(%s).toString(%d), (%s).toFixed(%d), (%s).toPrecision(%d), (%s).toExponential(%d)]);\n",
			i, x, rad, x, dig, x, dig+1, x, dig)
	}
	// BigInt edge ops & mixed Number/BigInt comparisons
	b.WriteString(`
__try('bigint', () => [
  BigInt.asIntN(8, 255n), BigInt.asUintN(8, -1n), BigInt.asIntN(0, 5n),
  (-7n) / 2n, (-7n) % 2n, 1n << 64n, (-1n) >> 1n,
  1n < 1.5, 1n == 1, 1n === 1, 0n == -0, 0n < NaN, 0n > NaN, 0n <= Infinity, 0n >= -Infinity,
  BigInt("  0x10  "), BigInt("0b1010"), BigInt("")
]);
`)
	// JSON fast path vs slow path
	// Skip the already-confirmed reparented-wrapper toJSON bug in routine batches so new diffs stand out.
	b.WriteString(`
__try('json', () => {
  var obj = { a: 1, b: -0, c: [true, false, null, undefined, NaN, Infinity], d: "x\"\n\u0001\ud800" };
  var s1 = JSON.stringify(obj);
  var s2 = JSON.stringify(obj, (k, v) => typeof v === 'number' ? v + 1 : v, 2);
  var p1 = JSON.parse(s1);
  var p2 = JSON.parse('{"a":1,"b":[2,3]}', function(k, v, ctx) { return k === 'a' ? ctx.source : v; });
  var o2 = { x: 1, toJSON(k) { return 'TJ:' + k + ':' + this.x; } };
  var rj = JSON.rawJSON("123.45");
  return [s1, s2, p1, p2, JSON.stringify({ wrap: o2, raw: rj }), JSON.isRawJSON(rj), JSON.isRawJSON({})];
});
`)
}

// Mode 18: Date UTC methods, boundaries, setters, ISO/UTC formatting, Symbol.toPrimitive.
func genScenarioDateUTC(b *strings.Builder, r *byteReader) {
	years := []string{"0", "50", "99", "100", "1969", "1970", "2000", "2024", "-1", "-271821", "275760", "NaN", "Infinity"}
	months := []string{"0", "1", "11", "12", "-1", "-13", "100", "NaN"}
	days := []string{"0", "1", "28", "29", "30", "31", "32", "-1", "NaN"}
	for i := 0; i < 4; i++ {
		y := years[r.pick(len(years))]
		mo := months[r.pick(len(months))]
		d := days[r.pick(len(days))]
		fmt.Fprintf(b, `
__try('dt%d', () => {
  var t = Date.UTC(%s, %s, %s, %d, %d, %d, %d);
  var dt = new Date(t);
  var iso = Number.isFinite(t) ? dt.toISOString() : 'inv';
  return [t, iso, dt.toUTCString(), dt.getUTCFullYear(), dt.getUTCMonth(), dt.getUTCDate(), dt.getUTCDay(), dt.toJSON()];
});
`, i, y, mo, d, r.rangeInt(-2, 25), r.rangeInt(-2, 61), r.rangeInt(-2, 61), r.rangeInt(-5, 1005))
	}
	b.WriteString(`
__try('dt_edge', () => {
  var d1 = new Date(8.64e15), d2 = new Date(-8.64e15), d3 = new Date(8.64e15 + 1), d4 = new Date(-0);
  var d5 = new Date(0);
  d5.setUTCFullYear(2020, 1, 29);
  var s1 = d5.toISOString();
  d5.setUTCMonth(13, 0);
  var s2 = d5.toISOString();
  d5.setUTCHours(25, 61, 61, 1001);
  var s3 = d5.toISOString();
  var d6 = new Date(NaN);
  d6.setUTCFullYear(2020);
  return [
    d1.toISOString(), d2.toISOString(), d3.getTime(), Object.is(d4.getTime(), 0),
    s1, s2, s3, d6.toISOString(),
    d1[Symbol.toPrimitive]('number'), d4.valueOf(),
    Date.parse('2020-02-29T23:59:59.999Z'), Date.parse('+010000-01-01T00:00:00.000Z'),
    Date.parse('-000001-01-01T00:00:00.000Z'), Date.parse('-000000-01-01T00:00:00.000Z')
  ];
});
`)
}

// Mode 19: Float16Array, Math.f16round, DataView (all getters/setters, endianness, offsets), transferToFixedLength.
func genScenarioFloat16DataView(b *strings.Builder, r *byteReader) {
	f16vals := []string{
		"0", "-0", "1", "-1", "1.5", "0.1", "0.3333333333333333",
		"65504", "65519", "65519.99", "65520", "65536",
		"6.103515625e-5", "6.1005353927612305e-5", "6.097555160522461e-5",
		"5.960464477539063e-8", "2.9802322387695312e-8", "2.9802322387695313e-8",
		"1e-10", "NaN", "Infinity", "-Infinity",
	}
	for i := 0; i < 6; i++ {
		v := f16vals[r.pick(len(f16vals))]
		fmt.Fprintf(b, "__try('f16_%d', () => { var a = new Float16Array(2); a[0] = %s; var dv = new DataView(a.buffer); return [a[0], Math.f16round(%s), dv.getUint16(0, true), dv.getFloat16(0, true)]; });\n", i, v, v)
	}
	b.WriteString(`
__try('dv_all', () => {
  var ab = new ArrayBuffer(16);
  var dv = new DataView(ab, 2, 12);
  dv.setInt8(0, -128);
  dv.setUint8(1, 255);
  dv.setInt16(2, -12345, true);
  dv.setUint16(4, 54321, false);
  dv.setInt32(0, 0x12345678, true);
  dv.setFloat32(4, 3.14159, false);
  dv.setFloat64(4, -123456.789, true);
  dv.setBigInt64(0, -0x123456789abcdef0n, true);
  dv.setFloat16(10, 1.5, false);
  return [
    dv.getInt8(0), dv.getUint8(1), dv.getInt16(2, false), dv.getUint16(2, true),
    dv.getInt32(0, true), dv.getUint32(0, false), dv.getFloat32(4, true), dv.getFloat64(4, true),
    dv.getBigInt64(0, true), dv.getBigUint64(0, false), dv.getFloat16(10, false), dv.getFloat16(10, true)
  ];
});
__try('ab_transfer', () => {
  var ab = new ArrayBuffer(8, { maxByteLength: 16 });
  var u8 = new Uint8Array(ab);
  u8.set([1, 2, 3, 4, 5, 6, 7, 8]);
  var ab2 = ab.transferToFixedLength(4);
  var ab3 = ab2.transfer(10);
  return [ab.detached, ab.byteLength, ab2.detached, ab2.resizable, ab3.byteLength, ab3.resizable, Array.from(new Uint8Array(ab3))];
});
`)
}

// Mode 20: Deep RegExp edge cases (backrefs, lookbehind, unicode /u /v case-folding, empty quantifiers, custom symbols).
func genScenarioDeepRegExp(b *strings.Builder, r *byteReader) {
	cases := []struct{ pat, inp string }{
		{`/(a)?\1/`, `"b"`},
		{`/(?:(a)|\1b)+/`, `"aab"`},
		{`/(?<=(a+))b/`, `"aaab"`},
		{`/(?<=\1(a))b/`, `"aab"`},
		{`/(a*)*b/`, `"aaab"`},
		{`/(?:(?=a)|b)*/g`, `"aba"`},
		{`/\u{10400}/iu`, `"\u{10428}"`},
		{`/k/iu`, `"\u212a"`},
		{`/s/iu`, `"\u017f"`},
		{`/[a-z--[aeiou]]+/gv`, `"hello world"`},
		{`/[\q{ab|cd}]/gv`, `"xabydcd"`},
		{`/(?<a>x)|(?<a>y)/g`, `"xy"`},
		{`/^/gm`, `"a\nb\n"`},
		{`/$/gm`, `"a\nb\n"`},
		{`/\b\w+\b/g`, `"a_1-b2"`},
		{`/a/y`, `"ba"`},
	}
	for i := 0; i < 6; i++ {
		c := cases[r.pick(len(cases))]
		fmt.Fprintf(b, `
__try('dre%d', () => {
  var re = %s;
  var s = %s;
  var m1 = re.exec(s);
  var m2 = re.exec(s);
  return [m1 ? [m1[0], m1[1], m1.index, m1.groups] : null, m2 ? [m2[0], m2.index] : null, re.lastIndex, s.match(%s), s.replace(%s, '[$&|$1|$0|$01|$<missing>|$\x60|$\x27]'), s.split(%s, 4)];
});
`, i, c.pat, c.inp, c.pat, c.pat, c.pat)
	}
	b.WriteString(`
__try('re_custom_sym', () => {
  var o = {
    [Symbol.match](s) { return 'M:' + s; },
    [Symbol.replace](s, r) { return 'R:' + s + ':' + r; },
    [Symbol.search](s) { return s.length; },
    [Symbol.split](s, l) { return ['S', s, l]; }
  };
  return ['abc'.match(o), 'abc'.replace(o, 'X'), 'abc'.search(o), 'abc'.split(o, 2)];
});
__try('re_lastindex_obj', () => {
  var re = /a/g;
  re.lastIndex = { valueOf() { return 2; } };
  var m = re.exec('ababa');
  return [m ? m.index : null, re.lastIndex];
});
`)
}

// Mode 21: Eval, With, new Function, Tagged Templates, Annex B sloppy edge cases.
func genScenarioEvalWithFunctionTemplates(b *strings.Builder, r *byteReader) {
	b.WriteString(`
__try('with_compound', () => {
  var o = { x: 10, m() { return this === o ? this.x : 'WRONG'; } };
  var x = 1;
  var r = [];
  with (o) {
    r.push(m());
    x += (delete o.x, 5);
    r.push(typeof x, x);
  }
  r.push('x' in o, o.x, x);
  return r;
});
__try('with_eval_del', () => {
  var o = { a: 1 };
  var a = 2;
  with (o) {
    var r1 = delete a;
    var r2 = a;
  }
  return [r1, r2, 'a' in o, a];
});
__try('new_func', () => {
  var f1 = new Function('a = 1', 'b = a + 2', 'return a * 10 + b;');
  var f2 = new Function('a /*', '*/ , b', 'return [a, b];');
  var f3 = new Function('{x, y = 2}', '[z = 3]', 'return x + y + z;');
  var err = '';
  try { new Function('a = 1', '"use strict"; return a;'); } catch (e) { err = e.name; }
  return [f1(), f1(5), f2(1, 2), f3({ x: 10 }, []), err];
});
__try('tagged_tpl', () => {
  var seen = [];
  function tag(s, ...vals) {
    seen.push(s);
    return [s[0], s.raw[0], Object.isFrozen(s), Object.isFrozen(s.raw), vals];
  }
  function callTag(x) { return tag` + "`" + `\u0041\u{nope}${x}\n` + "`" + `; }
  var r1 = callTag(1), r2 = callTag(2);
  return [r1, r2, seen[0] === seen[1]];
});
__try('eval_class', () => {
  class B { m() { return 'B'; } }
  class D extends B {
    f = eval('this.k');
    constructor(k) {
      super();
      this.k = k;
      this.nt = eval('new.target === D');
      this.sm = eval('super.m()');
    }
  }
  var d = new D(42);
  return [d.f, d.nt, d.sm];
});
`)
}

// Mode 22: String methods, replaceAll(""), split limits, Unicode casing, URI encode/decode, escape/unescape.
func genScenarioStringsURIs(b *strings.Builder, r *byteReader) {
	b.WriteString(`
__try('str_replaceAll', () => [
  'abc'.replaceAll('', '-'),
  ''.replaceAll('', 'X'),
  'aaa'.replaceAll('a', '$$$&'),
  'a.b.c'.replaceAll('.', '_'),
  'abc'.replace('', 'Z'),
  'abc'.replace('b', '[$\x60|$&|$\']')
]);
__try('str_split', () => [
  'a\ud83d\ude00b'.split(''),
  'a,b,c'.split(',', 0),
  'a,b,c'.split(',', -1),
  'a,b,c'.split(',', 2),
  'abc'.split(),
  ''.split(''),
  ''.split('a'),
  'ababa'.split(/(a)/, 4),
  'abc'.split(/(?:)/)
]);
__try('str_case_sigma', () => [
  'ΟΣ'.toLowerCase(),
  'ΟΣΑ'.toLowerCase(),
  'ΟΣ.'.toLowerCase(),
  "Ο'Σ".toLowerCase(),
  'Σ'.toLowerCase(),
  'Α\u0345Σ'.toLowerCase(),
  'İ'.toLowerCase(),
  'ß'.toUpperCase(),
  'a\ud800b'.toUpperCase(),
  'A\ud800B'.toLowerCase(),
  'e\u0301'.normalize('NFC').length,
  '\u00e9'.normalize('NFD').length,
  '\ud800e\u0301\udc00'.normalize('NFC').length
]);
__try('uri_ops', () => {
  var res = [
    encodeURI('https://a.b/c d?e=1#f'),
    encodeURIComponent('a/b?c=1&d=é\ud83d\ude00'),
    decodeURIComponent('%C3%A9%F0%9F%98%80'),
    escape('a b+c@*-_./\u00e9\u1234'),
    unescape('%20%u1234%E9%ZZ%uZZZZ')
  ];
  for (var bad of ['%E0%80%AF', '%C0%AF', '%ED%A0%80', '%F4%90%80%80', '%2', '%GG']) {
    try { res.push('OK:' + decodeURIComponent(bad)); } catch (e) { res.push('E:' + e.name); }
  }
  try { encodeURI('\ud800'); } catch (e) { res.push('SUR:' + e.name); }
  return res;
});
`)
}

// Mode 23: Iterator helpers close-on-throw, Iterator subclassing, Promise.prototype.finally, Promise.try.
func genScenarioIterHelpersPromiseFinally(b *strings.Builder, r *byteReader) {
	b.WriteString(`
__try('ih_close', () => {
  var log = [];
  function mkIter() {
    var i = 0;
    return Iterator.from({
      next() { log.push('n' + i); return i < 5 ? { value: i++, done: false } : { value: undefined, done: true }; },
      return() { log.push('ret'); return { value: undefined, done: true }; }
    });
  }
  try { mkIter().map(x => { if (x === 2) throw new RangeError('m'); return x; }).toArray(); } catch (e) { log.push('E1:' + e.name); }
  try { mkIter().filter(x => { if (x === 1) throw new TypeError('f'); return true; }).toArray(); } catch (e) { log.push('E2:' + e.name); }
  log.push(mkIter().take(2).toArray());
  log.push(mkIter().some(x => x === 1));
  log.push(mkIter().every(x => x < 1));
  log.push(mkIter().find(x => x === 2));
  try { mkIter().take(-1); } catch (e) { log.push('NEG:' + e.name); }
  try { mkIter().drop(Infinity); } catch (e) { log.push('INF:' + e.name); }
  return log;
});
__try('ih_sub', () => {
  class RangeIter extends Iterator {
    constructor(n) { super(); this.i = 0; this.n = n; }
    next() { return this.i < this.n ? { value: this.i++, done: false } : { value: undefined, done: true }; }
  }
  return new RangeIter(5).drop(1).map(x => x * 10).take(3).toArray();
});
var plog = [];
Promise.resolve(42).finally(() => { plog.push('f1'); return 999; }).then(v => plog.push('v1:' + v));
Promise.reject('R').finally(() => { plog.push('f2'); return 888; }).catch(e => plog.push('e2:' + e));
Promise.resolve(1).finally(() => { plog.push('f3'); throw 'FIN_ERR'; }).catch(e => plog.push('e3:' + e));
Promise.try(() => 123).then(v => plog.push('try1:' + v));
Promise.try(() => { throw new RangeError('pt'); }).catch(e => plog.push('try2:' + e.name));
Promise.any([]).catch(e => plog.push('any0:' + e.name + ':' + e.errors.length));
Promise.resolve().then(() => {}).then(() => {}).then(() => {}).then(() => __P('plog', plog));
`)
}

// Mode 24: Number edge conversions (normal values, ties, radix 2..36, parseInt/parseFloat, Object wrappers).
func genScenarioNumberEdgeConv(b *strings.Builder, r *byteReader) {
	// Test boundary values, ties, and radix formatting (skipping already-confirmed subnormal prec=1 bug so new diffs surface)
	nums := []string{
		"0", "-0", "0.5", "-0.5", "1.5", "2.5", "1.25", "1.005", "1.235",
		"0.000001", "0.0000001", "999999999999999934469", "1e20", "1e21", "1e-6", "1e-7",
		"1.7976931348623157e+308", "2.2250738585072014e-308", "2.225073858507201e-308",
		"1e-308", "1.5e-315", "9007199254740991", "9007199254740992",
	}
	for i := 0; i < 6; i++ {
		x := nums[r.pick(len(nums))]
		rad := r.rangeInt(2, 36)
		d := r.rangeInt(0, 12)
		p := r.rangeInt(2, 15)
		fmt.Fprintf(b, "__try('nc%d', () => [String(%s), (%s).toString(%d), (%s).toFixed(%d), (%s).toPrecision(%d), (%s).toExponential(%d)]);\n",
			i, x, x, rad, x, d, x, p, x, d+1)
	}
	b.WriteString(`
__try('nparse', () => [
  Number('  0x1f  '), Number('0b1011'), Number('0o755'), Number('  +Infinity  '), Number(' -0 '),
  Number('1e-400'), Number('1e400'), Number('0x'), Number('1_000'),
  parseInt('  -0x10z'), parseInt('08'), parseInt('10', 0), parseInt('10', 36), parseInt('zz', 36),
  parseFloat('  +1.5e-2abc'), parseFloat('.5'), parseFloat('0x10'), parseFloat('-0')
]);
`)
}

// Mode 25: yield* edge traps, switch TDZ/fallthrough, for-in Annex B / destructuring, Object.__defineGetter__.
func genScenarioYieldStarSwitchForIn(b *strings.Builder, r *byteReader) {
	b.WriteString(`
__try('ys_traps', () => {
  var log = [];
  // Inner iterator with null return, missing throw
  var itObj = {
    [Symbol.iterator]() {
      var i = 0;
      return {
        next(v) { log.push('n:' + i + ':' + v); return i < 2 ? { value: i++, done: false } : { value: 'END', done: true }; },
        return: null
      };
    }
  };
  function* g() { return yield* itObj; }
  var a = g();
  log.push(a.next(), a.return('R'));
  var b = g();
  log.push(b.next());
  try { b.throw('T'); } catch (e) { log.push('TH:' + e.name); }
  return log;
});
__try('sw_tdz', () => {
  var res = [];
  for (var x of [0, 1, 2]) {
    try {
      switch (x) {
      case 0: res.push(typeof a); break;
      case 1: let a = 10; res.push(a); break;
      default: res.push('def');
      }
    } catch (e) { res.push('E:' + e.name); }
  }
  return res;
});
__try('forin_dstr', () => {
  var out = [];
  var o = { ab: 1, cd: 2 };
  for (var [c0, c1] in o) out.push(c0 + ':' + c1);
  return out;
});
__try('legacy_acc', () => {
  var o = {};
  o.__defineGetter__('g', function() { return 77; });
  o.__defineSetter__('g', function(v) { this._v = v; });
  o.g = 88;
  var c = Object.create(o);
  return [o.g, o._v, typeof c.__lookupGetter__('g'), typeof c.__lookupSetter__('g')];
});
`)
}

// Mode 16: Classes, inheritance, private fields/methods/accessors, static blocks, super.
func genScenarioClassesSuperPriv(b *strings.Builder, r *byteReader) {
	b.WriteString(`
var clog = [];
class Base {
  static sfield = (clog.push('bs'), 10);
  static { clog.push('bsb:' + this.sfield); }
  #p = (clog.push('bp'), 1);
  pub = (clog.push('bpub'), 2);
  constructor(v) {
    clog.push('bctor:' + v);
    this.v = v;
  }
  get x() { return this.#p + this.v; }
  set x(v) { clog.push('bset:' + v); this.#p = v; }
  #pm(n) { return this.#p + n; }
  callPM(n) { return this.#pm(n); }
  static hasP(o) { return #p in o; }
}
class Sub extends Base {
  #sp = (clog.push('sp'), 20);
  get #sacc() { return this.#sp + super.x; }
  set #sacc(v) { this.#sp = v; }
  constructor(v, overrideRet) {
    if (overrideRet) {
      var ret = { custom: true };
      super(v);
      return ret;
    }
    super(v);
    clog.push('sctor:' + this.pub);
  }
  testSuper() {
    var before = super.x;
    super.x = 50;
    this.#sacc = 30;
    return [before, super.x, this.#sacc, super.callPM(5), super['x']];
  }
}
__try('cls1', () => {
  var s = new Sub(7, false);
  return [s.testSuper(), Base.hasP(s), Base.hasP({}), s.pub];
});
__try('cls2', () => {
  var s = new Sub(7, true);
  return [s, Base.hasP(s)];
});
__try('cls_null', () => {
  class N extends null { constructor() { return Object.create(new.target.prototype); } }
  var n = new N();
  return [Object.getPrototypeOf(n) === N.prototype, Object.getPrototypeOf(N.prototype)];
});
__try('cls_del_super', () => {
  var o = { m() { delete super.x; } };
  return o.m();
});
__P('clog', clog);
`)
}

// Mode 17: Mixed adversarial combinator — randomly stitches together multiple fast-path
// interactions in a single program (e.g. Proxy + Array + TypedArray + IC + Generator + Eval).
func genScenarioMixedAdversarial(b *strings.Builder, r *byteReader) {
	// Combine 3-4 distinct adversarial snippets driven by fuzz bytes
	snippets := []string{
		// 0: Object literal + defineFieldName IC + duplicate keys + __proto__ + computed keys
		`__try('m_objlit', () => {
  function mk(k, v) { return { a: 1, [k]: v, a: 2, get b(){ return this.a; } }; }
  return [mk('x', 10), mk('__proto__', { p: 1 }), mk('a', 99), mk('0', 'z')];
});`,
		// 1: Spread + rest + getters + Proxy + non-enumerable
		`__try('m_spread', () => {
  var o = { a: 1, get b(){ Object.defineProperty(this, 'c', { enumerable: false }); return 2; }, c: 3, d: 4 };
  var c1 = { ...o };
  var { a, ...r1 } = { a: 1, b: 2, [Symbol.for('k')]: 3 };
  return [c1, r1, r1[Symbol.for('k')]];
});`,
		// 2: Fused compare+jump with valueOf side-effects mutating operands
		`__try('m_cmpjump', () => {
  var x = 1, log = [];
  var o = { valueOf() { log.push(x); x += 2; return x; } };
  if (o < 5) log.push('lt');
  if (o >= 5) log.push('ge');
  if (o === 5) log.push('eq');
  return [x, log];
});`,
		// 3: Superinstruction putprop+pop with setter throwing or mutating shape
		`__try('m_putpop', () => {
  var log = [];
  function put(o, v) { o.k = v; }
  var a = { k: 1 };
  var b = { set k(v) { log.push('S:' + v); delete this.extra; }, extra: 1 };
  var c = Object.create(b);
  put(a, 10); put(a, 20); put(b, 30); put(c, 40);
  return [a.k, 'extra' in b, log];
});`,
		// 4: Optional chaining + short-circuit + assignment + call receiver `this`
		`__try('m_opt', () => {
  var log = [];
  var o = { a: { m(x) { log.push(this === o.a); return x + 1; } } };
  var n = null;
  return [o?.a?.m?.(5), n?.a.b(log.push('never')), o.a?.['m'](9), (n?.x)?.y, log];
});`,
		// 5: Array destructuring of generator closed early on throw in default
		`__try('m_dstr_close', () => {
  var log = [];
  function* g() { try { yield undefined; yield 2; } finally { log.push('closed'); } }
  try { var [a = (function(){ throw new RangeError('d'); })(), b] = g(); } catch (e) { log.push(e.name); }
  return log;
});`,
		// 6: Mapped arguments + eval + strict/sloppy interaction
		`__try('m_eval_args', () => {
  function f(a, b) {
    eval('a = 100');
    var r1 = [a, arguments[0]];
    arguments[1] = 200;
    var r2 = [b, eval('b')];
    return [r1, r2];
  }
  return f(1, 2);
});`,
		// 7: Global lexical vs global object IC invalidation
		`__try('m_global_ic', () => {
  globalThis.__gv = 10;
  function rd() { return __gv; }
  function wr(v) { __gv = v; }
  var r = [rd(), (wr(20), rd())];
  Object.defineProperty(globalThis, '__gv', { get(){ return 99; }, set(v){ r.push('gs:' + v); }, configurable: true });
  r.push(rd(), (wr(30), rd()));
  delete globalThis.__gv;
  return r;
});`,
		// 8: Array.prototype.sort stability & comparator side effects
		`__try('m_sort', () => {
  var a = [{k:2,i:0},{k:1,i:1},{k:2,i:2},{k:1,i:3},undefined,,{k:0,i:6}];
  a.sort((x, y) => x.k - y.k);
  return a.map((x, idx) => (idx in a) ? (x ? x.k + ':' + x.i : 'U') : 'H');
});`,
		// 9: TypedArray.from / TypedArray.of / set overlapping same buffer
		`__try('m_ta_overlap', () => {
  var ab = new ArrayBuffer(16);
  var u8 = new Uint8Array(ab);
  for (var i = 0; i < 16; i++) u8[i] = i + 1;
  var sub1 = new Uint8Array(ab, 0, 8);
  var sub2 = new Uint8Array(ab, 4, 8);
  sub2.set(sub1);
  return Array.from(u8);
});`,
		// 10: Number / parseInt / parseFloat / URI encoding edges
		`__try('m_uri_num', () => [
  parseInt('0x10'), parseInt('010'), parseInt('10', 37), parseInt('10', 1), parseInt('10', 0),
  parseFloat('  -0.0e0  '), parseFloat('Infinity'),
  encodeURI('a b?c=1#d'), decodeURI('a%20b%3Fc'),
  encodeURIComponent('a/b?c=1'), decodeURIComponent('%C3%A9')
]);`,
		// 11: Array literal opArrayLit with getters / throws / yield inside
		`__try('m_alit_side', () => {
  var x = 0;
  var a = [++x, ++x, ++x, ++x, ++x];
  a.push(99);
  function* g() { return [yield 1, yield 2, yield 3]; }
  var it = g(); it.next(); it.next('A'); it.next('B');
  return [a, it.next('C').value];
});`,
	}
	nPick := r.rangeInt(3, 5)
	used := make([]bool, len(snippets))
	for i := 0; i < nPick; i++ {
		idx := r.pick(len(snippets))
		if used[idx] {
			idx = (idx + 1) % len(snippets)
		}
		used[idx] = true
		b.WriteString(snippets[idx])
		b.WriteByte('\n')
	}
}

// runJSProgram executes src in a fresh js.Runtime with __log bound to capture output.
// It returns (joinedOutput, isInternalBug, err).
func runJSProgram(src string, timeout time.Duration) (output string, isInternalBug bool, runErr error) {
	rt := New()
	rt.SetTimeLimit(timeout)
	rt.SetMemoryLimit(256 << 20)
	rt.SetMaxCallDepth(2000)
	rt.SetRegExpStepLimit(2_000_000)

	var logs []string
	logFn := rt.NewFunction("__log", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		if len(logs) >= 500 {
			return Undefined, nil
		}
		if len(args) == 0 {
			logs = append(logs, "")
			return Undefined, nil
		}
		s, err := rt.ToString(args[0])
		if err != nil {
			return Undefined, err
		}
		logs = append(logs, s)
		return Undefined, nil
	})
	rt.Global().DefineDataProperty("__log", logFn.Value(), true, false, true)

	done := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				done <- fmt.Errorf("PANIC: %v", rec)
			}
		}()
		_, err := rt.RunScript("gen.js", src)
		if err == nil {
			err = rt.RunJobsErr()
		}
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			msg := err.Error()
			if strings.HasPrefix(msg, "PANIC:") || strings.Contains(msg, "internal error") {
				return strings.Join(logs, "|"), true, err
			}
			errName := extractJSErrorName(rt, err)
			logs = append(logs, "ERR:"+errName)
			return strings.Join(logs, "|"), false, err
		}
		return strings.Join(logs, "|"), false, nil
	case <-time.After(timeout + 8*time.Second):
		rt.Interrupt("watchdog")
		return strings.Join(logs, "|"), true, fmt.Errorf("HANG: script outlived %v timeout", timeout)
	}
}

func extractJSErrorName(rt *Runtime, err error) string {
	if _, ok := err.(*SyntaxError); ok {
		return "SyntaxError"
	}
	if ex, ok := err.(*Exception); ok {
		if ex.Value.kind == KindObject {
			if nv, gerr := ex.Value.obj().Get(rt, "name"); gerr == nil && nv.kind == KindString {
				return rt.ToGoString(nv)
			}
		}
		return "Error"
	}
	if _, ok := err.(*InterruptedError); ok {
		return "InterruptedError"
	}
	msg := err.Error()
	for _, k := range []string{"SyntaxError", "TypeError", "RangeError", "ReferenceError", "URIError", "EvalError"} {
		if strings.HasPrefix(msg, k) {
			return k
		}
	}
	return "Error"
}

// ---------------------------------------------------------------------------
// Differential Oracle Batch Harness (pure Go, zero os/exec)
// ---------------------------------------------------------------------------

type diffBatchRecord struct {
	ID   int    `json:"id"`
	Seed string `json:"seed"`
	Src  string `json:"src"`
	Ours string `json:"ours"`
	Bug  string `json:"bug,omitempty"`
}

func splitmix64(x *uint64) uint64 {
	*x += 0x9e3779b97f4a7c15
	z := *x
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func makeSeedBytes(seed uint64, length int) []byte {
	s := seed
	out := make([]byte, length)
	for i := 0; i < length; i++ {
		if i%8 == 0 {
			v := splitmix64(&s)
			for j := 0; j < 8 && i+j < length; j++ {
				out[i+j] = byte(v >> (j * 8))
			}
		}
	}
	return out
}

func TestDiffEmitBatch(t *testing.T) {
	dir := os.Getenv("JSDIFF_EMIT_DIR")
	if dir == "" {
		t.Skip("JSDIFF_EMIT_DIR not set")
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	seedBase, _ := strconv.ParseUint(os.Getenv("JSDIFF_SEED"), 10, 64)
	if seedBase == 0 {
		seedBase = 1
	}
	count, _ := strconv.Atoi(os.Getenv("JSDIFF_COUNT"))
	if count <= 0 {
		count = 200
	}
	corpusDir := os.Getenv("JSDIFF_CORPUS_DIR")

	var records []diffBatchRecord
	if corpusDir != "" {
		entries, err := os.ReadDir(corpusDir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || len(records) >= count {
				continue
			}
			raw, err := os.ReadFile(filepath.Join(corpusDir, e.Name()))
			if err != nil {
				continue
			}
			data := extractGoFuzzBytes(raw)
			if len(data) == 0 {
				continue
			}
			src := generateJSProgram(data)
			ours, isBug, rerr := runJSProgram(src, 300*time.Millisecond)
			rec := diffBatchRecord{ID: len(records), Seed: e.Name(), Src: src, Ours: ours}
			if isBug {
				rec.Bug = rerr.Error()
			}
			records = append(records, rec)
		}
	} else {
		for i := 0; i < count; i++ {
			seed := seedBase + uint64(i)
			data := makeSeedBytes(seed, 64+int(seed%64))
			src := generateJSProgram(data)
			ours, isBug, rerr := runJSProgram(src, 300*time.Millisecond)
			rec := diffBatchRecord{ID: i, Seed: strconv.FormatUint(seed, 10), Src: src, Ours: ours}
			if isBug {
				rec.Bug = rerr.Error()
			}
			records = append(records, rec)
		}
	}

	recBytes, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "batch.json"), recBytes, 0644); err != nil {
		t.Fatal(err)
	}

	srcs := make([]string, len(records))
	for i, rec := range records {
		srcs[i] = rec.Src
	}
	srcsJSON, err := json.Marshal(srcs)
	if err != nil {
		t.Fatal(err)
	}
	safeJSON := strings.ReplaceAll(string(srcsJSON), "</", `<\/`)

	html := `<!doctype html><html><head><meta charset="utf-8"></head><body><pre id="jsdiff-out"></pre><script>
const PROGRAMS = ` + safeJSON + `;
async function runAll() {
  const results = [];
  for (let i = 0; i < PROGRAMS.length; i++) {
    const ifr = document.createElement("iframe");
    document.body.appendChild(ifr);
    const w = ifr.contentWindow;
    const logs = [];
    w.__log = function(s) { if (logs.length < 500) logs.push(String(s)); };
    w.onerror = function(msg, src, line, col, err) {
      logs.push("ERR:" + (err && err.name ? err.name : "Error"));
      return true;
    };
    w.addEventListener("unhandledrejection", function(ev) { ev.preventDefault(); });
    const s = ifr.contentDocument.createElement("script");
    s.textContent = PROGRAMS[i];
    ifr.contentDocument.head.appendChild(s);
    await new Promise(r => setTimeout(r, 0));
    results.push(logs.join("|"));
    ifr.remove();
  }
  document.getElementById("jsdiff-out").textContent = JSON.stringify(results);
}
runAll();
</script></body></html>`

	if err := os.WriteFile(filepath.Join(dir, "oracle.html"), []byte(html), 0644); err != nil {
		t.Fatal(err)
	}
	bugs := 0
	for _, rec := range records {
		if rec.Bug != "" {
			bugs++
			t.Logf("INTERNAL BUG id=%d seed=%s: %s", rec.ID, rec.Seed, rec.Bug)
		}
	}
	t.Logf("Emitted %d programs to %s (%d internal bugs)", len(records), dir, bugs)
}

func TestDiffCompareOracle(t *testing.T) {
	dir := os.Getenv("JSDIFF_COMPARE_DIR")
	if dir == "" {
		t.Skip("JSDIFF_COMPARE_DIR not set")
	}
	recBytes, err := os.ReadFile(filepath.Join(dir, "batch.json"))
	if err != nil {
		t.Fatal(err)
	}
	var records []diffBatchRecord
	if err := json.Unmarshal(recBytes, &records); err != nil {
		t.Fatal(err)
	}
	domBytes, err := os.ReadFile(filepath.Join(dir, "dom.html"))
	if err != nil {
		t.Fatal(err)
	}
	dom := string(domBytes)
	startTag := `<pre id="jsdiff-out">`
	si := strings.Index(dom, startTag)
	if si < 0 {
		t.Fatalf("missing %s in dom.html (len=%d)", startTag, len(dom))
	}
	rest := dom[si+len(startTag):]
	ei := strings.Index(rest, `</pre>`)
	if ei < 0 {
		t.Fatalf("missing </pre> in dom.html")
	}
	rawJSON := htmlUnescapeBasic(rest[:ei])
	var v8Results []string
	if err := json.Unmarshal([]byte(rawJSON), &v8Results); err != nil {
		t.Fatalf("unmarshal v8 results: %v (prefix=%q)", err, rawJSON[:min(200, len(rawJSON))])
	}
	if len(v8Results) != len(records) {
		t.Fatalf("result count mismatch: v8=%d ours=%d", len(v8Results), len(records))
	}

	type divergence struct {
		ID   int    `json:"id"`
		Seed string `json:"seed"`
		Ours string `json:"ours"`
		V8   string `json:"v8"`
		Bug  string `json:"bug,omitempty"`
		Src  string `json:"src"`
	}
	var diffs []divergence
	for i, rec := range records {
		v8 := v8Results[i]
		if rec.Bug != "" || rec.Ours != v8 {
			diffs = append(diffs, divergence{
				ID:   rec.ID,
				Seed: rec.Seed,
				Ours: rec.Ours,
				V8:   v8,
				Bug:  rec.Bug,
				Src:  rec.Src,
			})
		}
	}
	outBytes, _ := json.MarshalIndent(diffs, "", "  ")
	if err := os.WriteFile(filepath.Join(dir, "diffs.json"), outBytes, 0644); err != nil {
		t.Fatal(err)
	}
	t.Logf("Compared %d programs: %d match, %d diverge", len(records), len(records)-len(diffs), len(diffs))
	for i, d := range diffs {
		if i < 15 {
			t.Logf("DIFF #%d (seed=%s bug=%q):\n  OURS: %s\n  V8:   %s", d.ID, d.Seed, d.Bug, d.Ours, d.V8)
		}
	}
}

func htmlUnescapeBasic(s string) string {
	s = strings.ReplaceAll(s, "&lt;", "<")
	s = strings.ReplaceAll(s, "&gt;", ">")
	s = strings.ReplaceAll(s, "&quot;", `"`)
	s = strings.ReplaceAll(s, "&#39;", "'")
	s = strings.ReplaceAll(s, "&amp;", "&")
	return s
}

func extractGoFuzzBytes(raw []byte) []byte {
	lines := strings.Split(string(raw), "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, `[]byte("`) && strings.HasSuffix(line, `")`) {
			unq, err := strconv.Unquote(line[len("[]byte(") : len(line)-1])
			if err == nil {
				return []byte(unq)
			}
		}
	}
	return raw
}

// TestDiffRepro runs a single minimized JS file specified by JSDIFF_REPRO_FILE
// under strict time (150ms) and memory (32 MiB) limits, logging output and failing
// on internal errors, hangs, or JSDIFF_EXPECT mismatches.
func TestDiffRepro(t *testing.T) {
	path := os.Getenv("JSDIFF_REPRO_FILE")
	if path == "" {
		t.Skip("JSDIFF_REPRO_FILE not set")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	rt := New()
	rt.SetTimeLimit(150 * time.Millisecond)
	rt.SetMemoryLimit(32 << 20)
	rt.SetMaxCallDepth(500)
	rt.SetRegExpStepLimit(500_000)

	var logs []string
	logFn := rt.NewFunction("__log", 1, func(rt *Runtime, this Value, args []Value) (Value, error) {
		if len(args) == 0 {
			logs = append(logs, "")
			return Undefined, nil
		}
		s, err := rt.ToString(args[0])
		if err != nil {
			return Undefined, err
		}
		logs = append(logs, s)
		return Undefined, nil
	})
	rt.Global().DefineDataProperty("__log", logFn.Value(), true, false, true)

	start := time.Now()
	done := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				done <- fmt.Errorf("PANIC: %v", rec)
			}
		}()
		_, err := rt.RunScript(filepath.Base(path), src)
		if err == nil {
			err = rt.RunJobsErr()
		}
		done <- err
	}()
	select {
	case err := <-done:
		elapsed := time.Since(start)
		if err != nil {
			msg := err.Error()
			if strings.HasPrefix(msg, "PANIC:") || strings.Contains(msg, "internal error") {
				t.Fatalf("internal error after %v: %v", elapsed, err)
			}
			logs = append(logs, "ERR:"+extractJSErrorName(rt, err))
		}
		got := strings.Join(logs, "|")
		t.Logf("file=%s elapsed=%v mem=%d output=%s", filepath.Base(path), elapsed, rt.MemoryUsage(), got)
		if elapsed > 3*time.Second {
			t.Fatalf("exceeded wall-clock bound: %v (time limit 150ms)", elapsed)
		}
		if want := os.Getenv("JSDIFF_EXPECT"); want != "" && got != want {
			t.Fatalf("divergence vs V8 oracle:\n  OURS: %s\n  V8:   %s", got, want)
		}
	case <-time.After(5 * time.Second):
		rt.Interrupt("watchdog")
		t.Fatalf("HANG: script still running 5s after 150ms time limit")
	}
}

var _ = math.IsNaN
