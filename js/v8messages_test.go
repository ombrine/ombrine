package js

import "testing"

// TestV8ErrorMessages: engine error texts pages can see, as measured in
// Chromium 156 (constructor name and message).
func TestV8ErrorMessages(t *testing.T) {
	cases := [][2]string{
		{"var o={}; o.a=o; JSON.stringify(o)", "TypeError: Converting circular structure to JSON\n    --> starting at object with constructor 'Object'\n    --- property 'a' closes the circle"},
		{"var o={b:{c:[]}}; o.b.c.push(o); JSON.stringify(o)", "TypeError: Converting circular structure to JSON\n    --> starting at object with constructor 'Object'\n    |     property 'b' -> object with constructor 'Object'\n    |     property 'c' -> object with constructor 'Array'\n    --- index 0 closes the circle"},
		{"class Q{constructor(){this.s=this}}; JSON.stringify(new Q)", "TypeError: Converting circular structure to JSON\n    --> starting at object with constructor 'Q'\n    --- property 's' closes the circle"},
		{"var a=[]; a.push({x:a}); JSON.stringify(a)", "TypeError: Converting circular structure to JSON\n    --> starting at object with constructor 'Array'\n    |     index 0 -> object with constructor 'Object'\n    --- property 'x' closes the circle"},
		{"JSON.parse('{x')", "SyntaxError: Expected property name or '}' in JSON at position 1 (line 1 column 2)"},
		{"JSON.parse('{\"a\":1,}')", "SyntaxError: Expected double-quoted property name in JSON at position 7 (line 1 column 8)"},
		{"JSON.parse('{\"a\" 1}')", "SyntaxError: Expected ':' after property name in JSON at position 5 (line 1 column 6)"},
		{"JSON.parse('{\"a\":1 \"b\"}')", "SyntaxError: Expected ',' or '}' after property value in JSON at position 7 (line 1 column 8)"},
		{"JSON.parse('[1,]')", "SyntaxError: Unexpected token ']', \"[1,]\" is not valid JSON"},
		{"JSON.parse('[1 2]')", "SyntaxError: Expected ',' or ']' after array element in JSON at position 3 (line 1 column 4)"},
		{"JSON.parse('')", "SyntaxError: Unexpected end of JSON input"},
		{"JSON.parse('[')", "SyntaxError: Unexpected end of JSON input"},
		{"JSON.parse('{')", "SyntaxError: Expected property name or '}' in JSON at position 1 (line 1 column 2)"},
		{"JSON.parse('\"abc')", "SyntaxError: Unterminated string in JSON at position 4 (line 1 column 5)"},
		{"JSON.parse('\"a\\u0001\"')", "SyntaxError: Bad control character in string literal in JSON at position 2 (line 1 column 3)"},
		{"JSON.parse('\"\\\\x\"')", "SyntaxError: Bad escaped character in JSON at position 2 (line 1 column 3)"},
		{"JSON.parse('\"\\\\u12\"')", "SyntaxError: Bad Unicode escape in JSON at position 5 (line 1 column 6)"},
		{"JSON.parse('-')", "SyntaxError: No number after minus sign in JSON at position 1 (line 1 column 2)"},
		{"JSON.parse('1.')", "SyntaxError: Unterminated fractional number in JSON at position 2 (line 1 column 3)"},
		{"JSON.parse('1e')", "SyntaxError: Exponent part is missing a number in JSON at position 2 (line 1 column 3)"},
		{"JSON.parse('01')", "SyntaxError: Unexpected number in JSON at position 1 (line 1 column 2)"},
		{"JSON.parse('1 2')", "SyntaxError: Unexpected non-whitespace character after JSON at position 2 (line 1 column 3)"},
		{"JSON.parse('tru')", "SyntaxError: Unexpected end of JSON input"},
		{"JSON.parse('x')", "SyntaxError: Unexpected token 'x', \"x\" is not valid JSON"},
		{"JSON.parse('abc')", "SyntaxError: Unexpected token 'a', \"abc\" is not valid JSON"},
		{"JSON.parse('undefined')", "SyntaxError: \"undefined\" is not valid JSON"},
		{"JSON.parse('{\"a\":x}')", "SyntaxError: Unexpected token 'x', \"{\"a\":x}\" is not valid JSON"},
		{"JSON.parse('[1,\\n2,\\nx]')", "SyntaxError: Unexpected token 'x', \"[1,\n2,\nx]\" is not valid JSON"},
		{"JSON.parse('\\r\\n\\r\\n  x')", "SyntaxError: Unexpected token 'x', \"\r\n\r\n  x\" is not valid JSON"},
		{"JSON.parse('\"é\" x')", "SyntaxError: Unexpected non-whitespace character after JSON at position 4 (line 1 column 5)"},
		{"JSON.parse('[\"😀\", x]')", "SyntaxError: Unexpected token 'x', \"[\"😀\", x]\" is not valid JSON"},
		{"JSON.parse('{\"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa\": x, \"bbbbbbbbbbbbbbbbbbbbbbbbbbb\": 2}')", "SyntaxError: Unexpected token 'x', ...\"aaaaaaa\": x, \"bbbbbb\"... is not valid JSON"},
		{"JSON.parse('NaN')", "SyntaxError: \"NaN\" is not valid JSON"},
		{"JSON.parse(\"'a'\")", "SyntaxError: Unexpected token ''', \"'a'\" is not valid JSON"},
		{"new RegExp('a','zz')", "SyntaxError: Invalid flags supplied to RegExp constructor 'zz'"},
		{"new RegExp('a','gg')", "SyntaxError: Invalid flags supplied to RegExp constructor 'gg'"},
		{"class A extends null { constructor(){ super() } }; new A", "TypeError: Super constructor null of A is not a constructor"},
		{"var B = class extends Object {}; Object.setPrototypeOf(B, null); new B", "TypeError: Super constructor null of B is not a constructor"},
		{"class C2 extends Object {}; Object.setPrototypeOf(C2, Math); new C2", "TypeError: Super constructor #<Object> of C2 is not a constructor"},
		{"new Intl.NumberFormat('xx-invalid-locale-zz')", "RangeError: Invalid language tag: xx-invalid-locale-zz"},
		{"new Intl.DateTimeFormat('en-u-ca-bogus-x')", "RangeError: Invalid language tag: en-u-ca-bogus-x"},
		{"Intl.getCanonicalLocales('a_b')", "RangeError: Invalid language tag: a_b"},
		{"new Intl.Collator('')", "RangeError: Invalid language tag: "},
		{"'a'.localeCompare('b','!!')", "RangeError: Invalid language tag: !!"},
		{"new Uint8Array(-1)", "RangeError: Invalid typed array length: -1"},
		{"new ArrayBuffer(-1)", "RangeError: Invalid array buffer length"},
		{"new Uint8Array(2**53)", "RangeError: Invalid typed array length: 9007199254740992"},
		{"new ArrayBuffer(2**53)", "RangeError: Invalid array buffer length"},
		{"(1).toString(1)", "RangeError: toString() radix argument must be between 2 and 36"},
		{"Object.freeze([1]).push(2)", "TypeError: Cannot add property 1, object is not extensible"},
		{"'use strict'; Object.freeze({a:1}).a = 2", "TypeError: Cannot assign to read only property 'a' of object '#<Object>'"},
	}
	for _, c := range cases {
		rt := New()
		v, err := rt.RunScript("t.js", "try { (0, eval)("+quoteJS(c[0])+"); 'no throw' } catch (e) { e.constructor.name + ': ' + e.message }")
		if err != nil {
			t.Errorf("%s: %v", c[0], err)
			continue
		}
		s, _ := rt.ToString(v)
		if got := s; got != c[1] {
			t.Errorf("%s:\n got %q\nwant %q", c[0], got, c[1])
		}
	}
}

func quoteJS(s string) string {
	b := []byte{'"'}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '"', '\\':
			b = append(b, '\\', c)
		case '\n':
			b = append(b, '\\', 'n')
		case '\r':
			b = append(b, '\\', 'r')
		default:
			b = append(b, c)
		}
	}
	return string(append(b, '"'))
}
