package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// Benchmarks of the binding layer's hot paths: DOM attribute getters and
// operations on prototypes, global (Window) members, and window creation.
// Run with: go test ./webapi -run XXX -bench Binding

func benchLoop(b *testing.B, setup, body string) {
	e := webapitest.New(b, "<!doctype html><html><body><div id=d class='a b' title=t><span>x</span></div><input id=i value=v></body></html>")
	e.Run(setup)
	e.Run(`function __bench(n) { var r; for (var k = 0; k < n; k++) { ` + body + ` } return r; }`)
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Eval(`__bench(1000)`)
	}
}

func BenchmarkBindingGetter(b *testing.B) {
	benchLoop(b, `var d = document.getElementById('d');`, `r = d.id; r = d.className; r = d.title; r = d.firstChild;`)
}

func BenchmarkBindingMethod(b *testing.B) {
	benchLoop(b, `var d = document.getElementById('d');`, `r = d.getAttribute('title'); r = d.hasAttribute('id');`)
}

func BenchmarkBindingSetter(b *testing.B) {
	benchLoop(b, `var i = document.getElementById('i');`, `i.value = 'x' + (k & 7); i.title = 'y';`)
}

func BenchmarkBindingGlobal(b *testing.B) {
	benchLoop(b, ``, `r = document; r = window.innerWidth; r = self; r = location;`)
}

func BenchmarkBindingGlobalCall(b *testing.B) {
	benchLoop(b, ``, `r = getComputedStyle; r = setTimeout; r = window.atob('YQ==');`)
}

func BenchmarkBindingNewWindow(b *testing.B) {
	for i := 0; i < b.N; i++ {
		webapitest.New(b, "<!doctype html><p>x")
	}
}
