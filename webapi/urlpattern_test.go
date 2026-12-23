package webapi_test

import "testing"

// TestURLPattern covers the URLPattern binding: both constructor
// overloads, exec() result shape, getters, the tentative statics and the
// TypeErrors WebIDL and the URL Pattern Standard require.
func TestURLPattern(t *testing.T) {
	e := newEnv(t, ``)
	check(t, e,
		`new URLPattern('https://example.com/:id').pathname`, "/:id",
		`new URLPattern('https://example.com/:id').port`, "",
		`new URLPattern({pathname: '/a'}).protocol`, "*",
		`new URLPattern('/x/*', 'https://h.test/base').hostname`, "h.test",
		`new URLPattern({pathname: '/A'}, {ignoreCase: true}).test({pathname: '/a'})`, "true",
		`new URLPattern('/A', 'https://h.test', {ignoreCase: true}).test('https://h.test/a')`, "true",
		`new URLPattern(undefined, undefined).test('https://x/')`, "true",
		`var r = new URLPattern({pathname: '/b/:id(\\d+)/:rest?'}).exec('https://h/b/12'); JSON.stringify([r.inputs, r.pathname.input, r.pathname.groups.id, 'rest' in r.pathname.groups, r.pathname.groups.rest === undefined])`,
		`[["https://h/b/12"],"/b/12","12",true,true]`,
		`JSON.stringify(new URLPattern({search: 'q'}).exec({search: '?q'}).inputs)`, `[{"search":"?q"}]`,
		`new URLPattern({pathname: '/b'}).exec('https://h/c')`, "null",
		`new URLPattern({pathname: '(a)'}).hasRegExpGroups`, "true",
		`new URLPattern({pathname: ':a'}).hasRegExpGroups`, "false",
		`URLPattern.compareComponent('pathname', new URLPattern({pathname: '/a'}), new URLPattern({pathname: '/:a'}))`, "1",
		`new URLPattern({pathname: '/:a'}).generate('pathname', {a: 'x y'})`, "/x%20y",
		cvErr(`new URLPattern({pathname: '()'})`), "TypeError",
		cvErr(`new URLPattern('/relative')`), "TypeError",
		cvErr(`new URLPattern({}, 'https://base/')`), "TypeError",
		cvErr(`new URLPattern('/a', {}, 'https://base/')`), "TypeError",
		cvErr(`new URLPattern({}).test({}, 'https://base/')`), "TypeError",
		cvErr(`new URLPattern(new URL('https://example.org/%('))`), "TypeError",
		cvErr(`URLPattern.compareComponent('nope', new URLPattern({}), new URLPattern({}))`), "TypeError",
		cvErr(`new URLPattern({pathname: '/:a'}).generate('pathname', {})`), "TypeError",
		cvErr(`URLPattern.prototype.test.call({}, 'https://x/')`), "TypeError",
		`URLPattern.length`, "0",
	)
	noErrors(t, e)
}
