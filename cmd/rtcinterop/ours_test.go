package main

import (
	"strings"
	"testing"
)

func TestUntrustedPayload(t *testing.T) {
	for _, c := range []struct {
		in, want string
		ok       bool
	}{
		{"Result:\n<untrusted-page-content id=\"3f9a1c0b\" origin=\"http://127.0.0.1:1\">\n{\"a\":1}\n</untrusted-page-content id=\"3f9a1c0b\">", `{"a":1}`, true},
		{"Result:\n<untrusted-page-content id=\"x\">\ntrue\n</untrusted-page-content id=\"x\">", "true", true},
		{"Result:\n<untrusted-page-content id=\"x\">\n\"a\\nb\"\n</untrusted-page-content id=\"x\">", `"a\nb"`, true},
		{"evaluation failed", "", false},
		{"<untrusted-page-content id=\"x\">\n{", "", false},
	} {
		got, ok := untrustedPayload(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("untrustedPayload(%q) = %q, %v; want %q, %v", c.in, got, ok, c.want, c.ok)
		}
	}
}

func TestMatchResponse(t *testing.T) {
	if _, ok, _ := matchResponse([]byte(`{"jsonrpc":"2.0","method":"notifications/message"}`), 1); ok {
		t.Error("notification matched")
	}
	if _, ok, _ := matchResponse([]byte(`{"jsonrpc":"2.0","id":2,"result":{}}`), 1); ok {
		t.Error("other id matched")
	}
	res, ok, err := matchResponse([]byte(`{"jsonrpc":"2.0","id":1,"result":{"x":1}}`), 1)
	if !ok || err != nil || string(res) != `{"x":1}` {
		t.Errorf("result: %s %v %v", res, ok, err)
	}
	_, ok, err = matchResponse([]byte(`{"jsonrpc":"2.0","id":1,"error":{"code":-32601,"message":"no such method"}}`), 1)
	if !ok || err == nil || !strings.Contains(err.Error(), "no such method") {
		t.Errorf("error: %v %v", ok, err)
	}
}
