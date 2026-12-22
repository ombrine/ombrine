package js

import (
	"fmt"
	"sort"
	"strings"
	"testing"
)

func TestUnhandledRejectionTag(t *testing.T) {
	rt := New()
	var got []string
	rt.SetUnhandledRejectionTagHandler(func(p *Object, reason Value, tag any) {
		got = append(got, fmt.Sprintf("%s=%v", rt.ToGoString(reason), tag))
	})
	run := func(src string, tag any) {
		t.Helper()
		if _, err := rt.RunScriptTagged("t.js", src, tag); err != nil {
			t.Fatal(err)
		}
		rt.RunJobs()
	}
	run(`
		Promise.reject("direct");
		new Promise((_, rej) => rej("executor"));
		(async () => { await 0; throw "async"; })();
		Promise.reject("passthrough").then(() => 1);
		new Function("Promise.reject('dynamic')")();
		indirect = (0, eval)("Promise.reject('ieval')");
		var helper = function (v) { return Promise.reject(v); };
	`, "A")
	run(`
		Promise.reject("untagged");
		helper("helper");
		Promise.resolve().then(() => { throw "handler"; });
	`, nil)
	sort.Strings(got)
	want := "async=A,direct=A,dynamic=A,executor=A,handler=<nil>,helper=A,ieval=A,passthrough=A,untagged=<nil>"
	if s := strings.Join(got, ","); s != want {
		t.Fatalf("got  %s\nwant %s", s, want)
	}

	// without a tag handler the untagged callback still works
	rt2 := New()
	n := 0
	rt2.SetUnhandledRejectionHandler(func(p *Object, reason Value) { n++ })
	rt2.RunScriptTagged("t.js", `Promise.reject(1)`, "A")
	rt2.RunJobs()
	if n != 1 {
		t.Fatalf("untagged handler called %d times", n)
	}
	s, err := rt2.Compile("s.js", `Promise.reject(2)`)
	if err != nil {
		t.Fatal(err)
	}
	s.SetTag("B")
}
