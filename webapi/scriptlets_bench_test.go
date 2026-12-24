package webapi_test

import (
	"testing"

	"browser/webapi/webapitest"
)

// Microbenchmarks verifying that documents without scriptlets stay on the
// untouched fast paths for JSON.parse and setTimeout.

func BenchmarkNoScriptletsJSONParse(b *testing.B) {
	e := webapitest.New(b, `<!doctype html>`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`JSON.parse('{"a":1,"b":[2,3,4],"c":{"d":"ok"}}')`)
	}
}

func BenchmarkNoScriptletsSetTimeout(b *testing.B) {
	e := webapitest.New(b, `<!doctype html>`)
	e.Run(`function noop(){}`)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		e.Run(`var id = setTimeout(noop, 1000); clearTimeout(id);`)
	}
}
