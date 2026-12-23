package js

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
)

// TestSwitchScan covers the switch dispatch tables (vm_switch.go): constant
// tables (map lookup), variable and `X || (X = ...)` cases (scan), and the
// hand-over to the generic case tests.
func TestSwitchScan(t *testing.T) {
	cases := []struct{ name, src, want string }{
		{"const strings and numbers", `
		  function f(x){ switch (x) {
		    case "a": return 1; case "b": return 2; case 3: return 3; case -0: return 4; case NaN: return 5;
		    case "c": return 6; case "a": return 7; case 2+2: return 8; case "d": case "e": return 9;
		    default: return 0; case "f": return 10; case 1e3: return 11; case "g": return 12 } }
		  [f("a"), f("b"), f(3), f(0), f(-0), f(NaN), f("c"), f(4), f("d"), f("e"), f("f"), f(1000), f("g"),
		   f("zz"), f("3"), f(true), f(null), f(undefined), f({}), f(3n), f("a" + "bc".slice(0, 0))].join()`,
			"1,2,3,4,4,0,6,8,9,9,10,11,12,0,0,0,0,0,0,0,1"},
		{"fallthrough and default in the middle", `
		  function f(x){ var r = []; switch (x) { case 1: r.push(1); case 2: r.push(2); break;
		    default: r.push("d"); case 3: r.push(3); case 4: r.push(4); break; case 5: r.push(5) } return r.join("") }
		  [f(1), f(2), f(3), f(4), f(5), f(9)].join()`, "12,2,34,4,5,d34"},
		{"lazy case variables", `
		  var log = [], K1, K2, K3, K4, K5, K6;
		  function dec(s){ log.push(s); return s.toUpperCase() }
		  function run(op){ switch (op) {
		    case K1 || (K1 = dec("a")): return 1; case K2 || (K2 = dec("b")): return 2;
		    case K3 || (K3 = dec("c")): return 3; case K4 || (K4 = dec("d")): return 4;
		    case K5 || (K5 = dec("e")): return 5; case K6 || (K6 = dec("f")): return 6; default: return 0 } }
		  var r = [run("C"), log.join(""), run("A"), log.join(""), run("E"), log.join(""), run("Z"), log.join(""), run("Z"), log.join("")];
		  K3 = ""; r.push(run("C"), log.join(""));
		  K2 = "C"; r.push(run("C"));
		  r.join()`, "3,abc,1,abc,5,abcde,0,abcdef,0,abcdef,3,abcdefc,2"},
		{"closure variables at several depths", `
		  function outer(){ var a = "x", b = "y"; return function(){ var c = "z", d = "w"; return function(v){
		    switch (v) { case a: return 1; case b: return 2; case c: return 3; case d: return 4; case "q": return 5 } return 0 } }() }
		  var g = outer(); [g("x"), g("y"), g("z"), g("w"), g("q"), g("n")].join()`, "1,2,3,4,5,0"},
		{"locals, arguments and objects", `
		  function f(v, p, q){ var o1 = {}, o2 = p; let l = q;
		    switch (v) { case p: return "p"; case q: return "q"; case o1: return "o1"; case l: return "l"; case o2: return "o2" } return "-" }
		  var o = {}, s = "s";
		  [f(o, o, s), f(s, o, s), f({}, o, s), f(1, 2, 1)].join()`, "p,q,-,q"},
		{"TDZ", `
		  function f(v){ switch (v) { case 1: return 1; case 2: return 2; case 3: return 3; case k: return 4; case 5: return 5 } let k = 9 }
		  var r = [f(1), f(3)]; try { f(5) } catch (e) { r.push(e.constructor.name) } r.join()`, "1,3,ReferenceError"},
		{"generic case stops the scan", `
		  var calls = 0; function g(){ calls++; return "g" }
		  function f(v){ switch (v) { case "a": return 1; case "b": return 2; case "c": return 3; case "d": return 4;
		    case g(): return 5; case "e": return 6 } return 0 }
		  [f("a"), calls, f("d"), calls, f("g"), calls, f("e"), calls, f("x"), calls].join()`, "1,0,4,0,5,1,6,2,0,3"},
		{"string table cases", `
		  var k = 0x2a, DM = ["p", "q", "r", "s"], log = [];
		  function run(op){ switch (op) { case DM[0x2a ^ k]: return 1; case DM[0x2b ^ k]: return 2; case DM[2]: return 3;
		    case DM[k ^ 0x29]: return 4; case DM[k]: return 5 } return 0 }
		  var r = [run("p"), run("q"), run("r"), run("s"), run("t"), run(undefined)];
		  DM[1] = "t"; r.push(run("t"), run("q"));
		  Object.defineProperty(DM, 2, { get(){ log.push("g"); return "z" } });
		  r.push(run("z"), log.length);
		  k = { valueOf(){ log.push("v"); return 0x2a } };
		  r.push(run("p"), log.join(""));
		  r.join()`, "1,2,3,4,0,5,2,0,3,1,1,gv"},
		{"generic and falsy cases between scanned ones", `
		  var log = [], K1, K2, K3, K4, arr = ["m", "n"];
		  function dec(s){ log.push(s); return s === "b" ? "" : s.toUpperCase() }
		  function run(op){ switch (op) { case K1 || (K1 = dec("a")): return 1; case K2 || (K2 = dec("b")): return 2;
		    case arr[0]: return 3; case K3 || (K3 = dec("c")): return 4; case K4 || (K4 = dec("d")): return 5;
		    case arr[1]: return 6; case "x": return 7 } return 0 }
		  [run("D"), log.join(""), run("n"), log.join(""), run("x"), log.join(""), run("m"), log.join(""), run("q"), log.join("")].join()`,
			"5,abcd,6,abcdb,7,abcdbb,3,abcdbbb,0,abcdbbbb"},
		{"rope discriminant", `
		  var s = "ab"; for (var i = 0; i < 30; i++) s += "c";
		  var key = s.slice(0, 0) + s;
		  function f(v){ switch (v) { case "a": return 1; case "b": return 2; case "c": return 3; case "d": return 4;
		    case "e": return 5; case "f": return 6; case "g": return 7; case "h": return 8; case "i": return 9;
		    case "j": return 10; case "k": return 11; case "l": return 12; case "m": return 13; case key: return 14 } return 0 }
		  [f(s), f("ab" + "c".repeat(30)), f("m")].join()`, "14,14,13"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rt := New()
			got, _ := rt.ToString(mustRun(t, rt, c.src))
			if got != c.want {
				t.Errorf("got  %s\nwant %s", got, c.want)
			}
		})
	}
}

// TestSwitchScanDifferential compares random switches with the equivalent
// if/else chains (same test order, strict equality).
func TestSwitchScanDifferential(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	atoms := []string{`"a"`, `"b"`, `"c"`, `1`, `2`, `-0`, `NaN`, `null`, `true`, `"1"`, `V1`, `V2`, `(V3 || (V3 = mk("z")))`,
		`(V4 || (V4 = mk("a")))`, `o`, `arr[0]`, `(mk("s"), "c")`, `V5 || (V5 = mk(""))`, `V6 || (V6 = mk(0))`, `(19 ^ VK)`, `VK ^ 3`, `(2 ^ VO)`, `0x7cd47589 ^ VK`,
		`arr[VK ^ 17]`, `arr[1]`, `arr[VS]`, `ga[0]`, `arr[(16 ^ VK) - 1]`, `tbl[VK ^ 19]`, `tbl[VZ]`}
	inputs := `["a","b","c",1,2,0,-0,NaN,null,true,"1","z",o,{},undefined,"x",18,2093180200]`
	for iter := 0; iter < 200; iter++ {
		n := 4 + rnd.Intn(14)
		var sw, ifs strings.Builder
		sw.WriteString("switch (v) {")
		for i := 0; i < n; i++ {
			a := atoms[rnd.Intn(len(atoms))]
			fmt.Fprintf(&sw, " case %s: return %d;", a, i)
			if i > 0 {
				ifs.WriteString(" else ")
			}
			fmt.Fprintf(&ifs, "if (v === (%s)) return %d;", a, i)
		}
		sw.WriteString(" } return -1")
		ifs.WriteString(" return -1")
		src := fmt.Sprintf(`var log = [], o = {}, arr = ["z"], V1 = "b", V2 = 2, V3, V4, V5, V6, VK = 17, VO = { valueOf(){ log.push("vo"); return 3 } }, VS = "0", VZ = 0,
  ga = [], tbl = ["a", "b", "c", 2, 1];
Object.defineProperty(ga, 0, { get(){ log.push("ga"); return "c" } });
		  function mk(s){ log.push(s); return s }
		  function fs(v){ %s }
		  var r1 = %s.map(fs).join() + "|" + log.join();
		  log = []; V3 = V4 = V5 = V6 = undefined;
		  function fi(v){ %s }
		  var r2 = %s.map(fi).join() + "|" + log.join();
		  r1 === r2 ? "ok" : r1 + " vs " + r2`, sw.String(), inputs, ifs.String(), inputs)
		rt := New()
		if got, _ := rt.ToString(mustRun(t, rt, src)); got != "ok" {
			t.Fatalf("%s\n%s", sw.String(), got)
		}
	}
}

const switchVMSrc = `
  var K = [], ops = [];
  function dec(i){ return "op" + i }
  var src = "var A0";
  for (var i = 1; i < 64; i++) src += ",A" + i;
  src += "; return function(prog, n){ var acc = 0, pc = 0; for (var s = 0; s < n; s++) { switch (prog[pc++ % prog.length]) {";
  for (var i = 0; i < 64; i++) src += "case A" + i + " || (A" + i + " = dec(" + i + ")): acc += " + i + "; continue;";
  src += "} } return acc }";
  var vmrun = Function("dec", src)(dec);
  var prog = []; for (var i = 0; i < 200; i++) prog.push("op" + ((i * 37) % 64));
`

// BenchmarkSwitchScanVM: the obfuscated inner-VM dispatch shape.
func BenchmarkSwitchScanVM(b *testing.B) {
	rt := New()
	mustRunB(b, rt, switchVMSrc)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("b.js", `vmrun(prog, 2000)`); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkSwitchScanConst: a switch over many string constants.
func BenchmarkSwitchScanConst(b *testing.B) {
	rt := New()
	mustRunB(b, rt, `var names = []; for (var i = 0; i < 40; i++) names.push("k" + i);
	  var src = "switch (k) {"; for (var i = 0; i < 40; i++) src += "case 'k" + i + "': return " + i + ";"; src += "} return -1";
	  var sw = Function("k", src);
	  function loop(){ var t = 0; for (var i = 0; i < 2000; i++) t += sw(names[(i * 7) % 40]); return t }`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := rt.RunScript("b.js", `loop()`); err != nil {
			b.Fatal(err)
		}
	}
}
