package js

import (
	"encoding/json"
	"testing"
)

// TestAnnexBBlockFunctionEval covers Annex B.3.3 block-level function
// hoisting combined with direct eval, with, arguments, catch and parameter
// names, in sloppy and strict code (expected values from V8). A block
// function's var-scope store used to count environments from the var
// scope instead of the block, so a block with its own environment (direct
// eval, with in a nested function) wrote past the function environment's
// slots ("internal error: index out of range"), seen in a widely used bot
// defence script.
func TestAnnexBBlockFunctionEval(t *testing.T) {
	tests := []struct{ name, src, want string }{
		{"evalBlock", `(function(){var a; {function g(){return 1} eval("")} return typeof g})()`, "function"},
		{"evalBlockCall", `(function(){var a; {function g(){return 7} eval("a=g()")} return a+g()})()`, "14"},
		{"withBlock", `(function(){{function g(){} var a=1; with({}){} } return typeof g})()`, "function"},
		{"withAround", `(function(){var o={g:5}; with(o){ {function g(){return 2}} } return [o.g, typeof g]})()`, "5,function"},
		{"withAroundEval", `(function(){var o={g:5}; with(o){ {function g(){return 2} eval("")} } return [o.g, typeof g]})()`, "5,function"},
		{"nestedWith", `(function(){var a=1; {function g(){} function x(){ with({}); }} return typeof g+typeof x})()`, "functionfunction"},
		{"tryWith", `(function(){try{function g(){} var a=1; function x(){ var u; with(u){} }}catch(e){} return typeof g})()`, "function"},
		{"evalInsideFn", `(function(){ {function g(){return 3}} return eval("g()")})()`, "3"},
		{"evalDefinesBlockFn", `(function(){ eval("{function h(){return 4}}"); return h()})()`, "4"},
		{"evalDefinesBlockFnEval", `(function(){ eval("{function h(){return 4} eval('')}"); return h()})()`, "4"},
		{"evalDefinesBlockFnWith", `(function(){ eval("with({}){ {function h(){return 6}} }"); return h()})()`, "6"},
		{"globalEvalBlock", `{function gq1(){return 8} eval("")} typeof gq1`, "function"},
		{"globalEvalBlockWith", `with({gq2:1}){ {function gq2(){return 9}} } typeof gq2`, "function"},
		{"arguments", `(function(){ {function arguments(){} } return typeof arguments})()`, "function"},
		{"argumentsEval", `(function(){ {function arguments(){} eval("")} return typeof arguments})()`, "function"},
		{"argumentsEval2", `(function(){ eval(""); {function arguments(){} } return typeof arguments})()`, "function"},
		{"argsObj", `(function(a){ {function a(){} eval("")} return typeof arguments[0]})(1)`, "number"},
		{"paramSkip", `(function(f){ {function f(){} } return typeof f})(1)`, "number"},
		{"paramSkipEval", `(function(f){ {function f(){} eval("")} return typeof f})(1)`, "number"},
		{"letConflict", `(function(){ let g = 1; {function g(){} eval("")} return typeof g})()`, "number"},
		{"letInnerConflict", `(function(){ { let g = 1; {function g(){} eval("")} } return typeof g})()`, "undefined"},
		{"strictNoHoist", `(function(){"use strict"; {function g(){} eval("")} return typeof g})()`, "undefined"},
		{"strictWith", `(function(){"use strict"; {function g(){} } return typeof g})()`, "undefined"},
		{"beforeBlock", `(function(){ var r = typeof g; {function g(){} eval("")} return r + typeof g})()`, "undefinedfunction"},
		{"deepBlocks", `(function(){ {{{function g(){return 1} eval("")}}} return g()})()`, "1"},
		{"deepBlocksLet", `(function(){ { let x=1; { let y=2; {function g(){return x+y} eval("")}}} return g()})()`, "3"},
		{"switchCase", `(function(){ switch(1){case 1: function g(){return 1} eval("")} return g()})()`, "1"},
		{"ifDecl", `(function(){ if (true) function g(){return 2}; eval(""); return g()})()`, "2"},
		{"labelled", `(function(){ {L: function g(){return 3} eval("")} return g()})()`, "3"},
		{"closureCapture", `(function(){ var fs=[]; for (var i=0;i<2;i++){ function g(){return i} fs.push(g); eval("") } return fs[0]()+fs[1]()})()`, "4"},
		{"forLetBlock", `(function(){ for (let i=0;i<2;i++){ function g(){return i} eval("") } return g()})()`, "1"},
		{"arrowEval", `(function(){ var f = () => { {function g(){return 5} eval("")} return g() }; return f()})()`, "5"},
		{"innerEvalDeclare", `(function(){ {function g(){return 1} eval("var g = 2")} return g})()`, "E:SyntaxError"},
		{"blockInCatch", `(function(){ try { throw 1 } catch (e) { {function e2(){return 1}} eval("") } return e2()})()`, "1"},
		{"catchSameName", `(function(){ try { throw 1 } catch (g) { {function g(){return 1}} eval("") } return typeof g})()`, "function"},
		{"generatorBlock", `(function(){ {function* g(){} eval("")} return typeof g})()`, "undefined"},
		{"asyncBlock", `(function(){ {async function g(){} eval("")} return typeof g})()`, "undefined"},
		{"dupBlock", `(function(){ {function g(){return 1} function g(){return 2} eval("")} return g()})()`, "2"},
		{"evalLetSkip", `(function(){ let g=1; { eval("{function g(){return 2}}") } return typeof g })()`, "number"},
		{"evalLetSkip2", `(function(){ { let g=1; eval("{function g(){return 2}}"); return typeof g } })()`, "number"},
		{"evalLetSkip3", `(function(){ { let g=1; eval("{function g(){return 2}}") } return typeof g })()`, "undefined"},
		{"evalLetSkip4", `(function(){ let g=1; eval("{function g(){return 2}}"); return typeof g })()`, "number"},
		{"evalVarConflict", `(function(){ { let g=1; eval("var g") } })()`, "E:SyntaxError"},
		{"evalVarConflictBlockFn", `(function(){ { function g(){} eval("var g") } })()`, "E:SyntaxError"},
		{"evalFnConflictBlockFn", `(function(){ { function g(){} eval("function g(){}") } })()`, "E:SyntaxError"},
		{"evalCatch", `(function(){ try{throw 0}catch(g){ eval("{function g(){return 2}}"); return typeof g } })()`, "number"},
		{"evalCatch2", `(function(){ try{throw 0}catch(g){ eval("{function g(){return 2}}") } return typeof g })()`, "function"},
		{"evalCatchVar", `(function(){ try{throw 0}catch(g){ eval("var g = 5") } return typeof g })()`, "undefined"},
		{"paramDefault", `(function(a = 1){ {function a(){} } return typeof a})()`, "number"},
		{"paramRest", `(function(...f){ {function f(){} } return typeof f})()`, "object"},
		{"paramPattern", `(function({f}){ {function f(){} } return typeof f})({f:1})`, "number"},
	}
	for _, tc := range tests {
		q, _ := json.Marshal(tc.src)
		v, err := New().RunScript("t.js", "var r; try { r = String((0, eval)("+string(q)+")) } catch (e) { r = 'E:' + e.name } r")
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if got := v.StringValue(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}
