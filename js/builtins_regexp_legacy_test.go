package js

import "testing"

// TestRegExpLegacyStatics covers RegExp.$1-$9, input/$_, lastMatch/$&,
// lastParen/$+, leftContext/$` and rightContext/$' (legacy RegExp features
// proposal), which a widely used hand-drawn shape library's SVG path
// tokenizer reads after String.prototype.match.
func TestRegExpLegacyStatics(t *testing.T) {
	tests := []struct{ src, want string }{
		{`RegExp.$1 + "|" + RegExp.input + "|" + RegExp.lastMatch`, "||"},
		{`"xab".match(/^x(a)(b)/); [RegExp.$1, RegExp.$2, RegExp.lastMatch, RegExp["$&"], RegExp.input, RegExp.leftContext, RegExp.lastParen, RegExp.$3].join()`, "a,b,xab,xab,xab,,b,"},
		{`/(\d+)/.test("ab12cd"); [RegExp.$1, RegExp.rightContext, RegExp["$'"], RegExp["$` + "`" + `"], RegExp["$_"], RegExp["$+"]].join()`, "12,cd,cd,ab,ab12cd,12"},
		{`"a1b2c3".replace(/(\w)(\d)/g, function () { return RegExp.$1 }) + RegExp.lastMatch`, "cccc3"},
		{`"a,b;c".split(/([,;])/); [RegExp.$1, RegExp.leftContext, RegExp.rightContext].join("|")`, ";|a,b|c"},
		{`"zz".search(/(z)$/); /(x)/.exec("nomatch"); RegExp.$1 + RegExp.leftContext`, "zz"},
		{`/(z)/.exec("z"); RegExp.input = "set"; [RegExp.input, RegExp.$_, RegExp.$1].join()`, "set,set,z"},
		{`"q(r)".match(/\((r)|(s)/); [RegExp.lastParen, RegExp.$1, RegExp.$2].join()`, ",r,"},
		{`"aaa".match(/a/g); RegExp.lastMatch + RegExp.leftContext`, "aaa"},
		{`var r = /(c)/y; r.lastIndex = 2; r.test("abc"); RegExp.$1`, "c"},
		{`[..."a1b2".matchAll(/(\d)/g)]; RegExp.$1`, "2"},
		{`"abcdefghijk".match(/(a)(b)(c)(d)(e)(f)(g)(h)(i)(j)(k)/); RegExp.$9 + RegExp.lastParen`, "ik"},
		// a subclass instance invalidates the statics; a realm regexp restores them
		{`class S extends RegExp {}; new S("a").exec("a"); var e; try { RegExp.$1 } catch (x) { e = x.name } /(b)/.exec("abc"); e + RegExp.$1`, "TypeErrorb"},
		{`class S extends RegExp {}; try { Object.getOwnPropertyDescriptor(RegExp, "$1").get.call(S); "no" } catch (x) { x.name }`, "TypeError"},
		{`class S extends RegExp {}; try { new S("a").compile("b"); "no" } catch (x) { x.name }`, "TypeError"},
		{`var d = Object.getOwnPropertyDescriptor(RegExp, "$1"); [typeof d.get, d.set, d.enumerable, d.configurable].join()`, "function,,false,true"},
		{`var d = Object.getOwnPropertyDescriptor(RegExp, "input"); [typeof d.get, typeof d.set, d.enumerable, d.configurable].join()`, "function,function,false,true"},
	}
	for _, tc := range tests {
		v, err := New().RunScript("t.js", tc.src)
		if err != nil {
			t.Errorf("%s: %v", tc.src, err)
			continue
		}
		if got := v.StringValue(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.src, got, tc.want)
		}
	}
}
