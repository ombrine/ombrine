package webapi_test

import (
	"testing"

	"browser/webapi"
	"browser/webapi/webapitest"
)

func nsEnv(t *testing.T, url, ns string) *webapitest.Env {
	t.Helper()
	e := webapitest.New(t, "<!doctype html><body></body>", webapitest.Options{URL: url, Window: webapi.Options{StorageNamespace: ns}})
	t.Cleanup(e.W.Close)
	return e
}

// TestStorageNamespaceBroadcastChannel: same origin, same top-level site,
// but another profile (a private window, another container): no
// BroadcastChannel message crosses.
func TestStorageNamespaceBroadcastChannel(t *testing.T) {
	a := nsEnv(t, "https://a.test/one", "")
	b := nsEnv(t, "https://a.test/two", "ctr:work@1")
	c := nsEnv(t, "https://a.test/three", "ctr:work@1")
	for _, e := range []*webapitest.Env{a, b, c} {
		e.Run(`var log = []; var bc = new BroadcastChannel("chan"); bc.onmessage = function(e) { log.push(e.data) };`)
	}
	a.Run(`bc.postMessage("from-default")`)
	b.Run(`bc.postMessage("from-work")`)
	for i := 0; i < 5; i++ {
		for _, e := range []*webapitest.Env{a, b, c} {
			e.RunTasks()
		}
	}
	if got := a.String("log.join()"); got != "" {
		t.Errorf("default profile got %q", got)
	}
	if got := b.String("log.join()"); got != "" {
		t.Errorf("sender got %q", got)
	}
	if got := c.String("log.join()"); got != "from-work" {
		t.Errorf("same container got %q, want from-work", got)
	}
}

// TestStorageNamespaceLocks: a lock held in one profile does not block
// the same origin in another one (lock state would be a cross-profile
// signal).
func TestStorageNamespaceLocks(t *testing.T) {
	a := nsEnv(t, "https://a.test/", "")
	b := nsEnv(t, "https://a.test/", "mem:7")
	if a.String("typeof navigator.locks") != "object" {
		t.Skip("no navigator.locks in this environment")
	}
	a.Run(`navigator.locks.request("L", function() { return new Promise(function() {}) })`)
	for i := 0; i < 3; i++ {
		a.RunTasks()
	}
	b.Run(`var st = "pending"; navigator.locks.request("L", {ifAvailable: true}, function(l) { st = l ? "granted" : "unavailable" })`)
	for i := 0; i < 5; i++ {
		a.RunTasks()
		b.RunTasks()
	}
	if got := b.String("st"); got != "granted" {
		t.Errorf("other profile: %s (lock shared across profiles)", got)
	}
	c := nsEnv(t, "https://a.test/", "")
	c.Run(`var st = "pending"; navigator.locks.request("L", {ifAvailable: true}, function(l) { st = l ? "granted" : "unavailable" })`)
	for i := 0; i < 5; i++ {
		a.RunTasks()
		c.RunTasks()
	}
	if got := c.String("st"); got != "unavailable" {
		t.Errorf("same profile: %s", got)
	}
}
