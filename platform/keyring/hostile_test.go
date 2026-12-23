//go:build linux

package keyring

// Regression tests for a hostile or slow Secret Service and for other
// clients of the session bus (security review DB-2, DB-4 to DB-6, DB-8).

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

func shortTimeouts(t *testing.T, call, prompt time.Duration) {
	oc, op := callTimeout, promptTimeout
	callTimeout, promptTimeout = call, prompt
	t.Cleanup(func() { callTimeout, promptTimeout = oc, op })
}

// DB-4: Prompt.Completed from another bus client does not end the prompt.
func TestForgedPromptCompletedIgnored(t *testing.T) {
	shortTimeouts(t, time.Second, 1500*time.Millisecond)
	for _, dismissed := range []bool{true, false} {
		b := dbustest.New(t)
		f := &fakeSS{}
		f.install(b)
		kr := NewSecretService(b.Addr)
		key := bytes.Repeat([]byte{7}, 32)
		blob, err := kr.Protect(testID, key)
		if err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		f.locked = true
		f.mu.Unlock()
		b.Handle(ssPrompt, "Prompt", func(p *dbustest.Peer, m *dbus.Message) {
			p.Reply(m, "")
			go func() {
				time.Sleep(50 * time.Millisecond)
				// another client: broadcast, then addressed to us, then
				// from the right sender on another path
				p.Signal(":1.666", m.Path, ssPrompt, "Completed", "bv", dismissed, dbus.Variant{Sig: "ao", Value: []dbus.ObjectPath{colPath}})
				p.Send(&dbus.Message{Type: dbus.TypeSignal, Sender: ":1.666", Destination: p.Name, Path: m.Path, Interface: ssPrompt, Member: "Completed",
					Signature: "bv", Body: []any{dismissed, dbus.Variant{Sig: "ao", Value: []dbus.ObjectPath{colPath}}}})
				p.Signal("", "/org/freedesktop/secrets/prompt/other", ssPrompt, "Completed", "bv", dismissed, dbus.Variant{Sig: "ao", Value: []dbus.ObjectPath{colPath}})
			}()
		})
		start := time.Now()
		_, err = kr.Unprotect(testID, blob)
		if d := time.Since(start); d < time.Second || err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Fatalf("dismissed=%v: Unprotect returned after %v: %v", dismissed, d, err)
		}
	}
}

// DB-2: a reply from another client (guessing the serial) is not taken
// for the service's: neither a forged OpenSession error (which would
// force a plain session) nor a forged secret.
func TestForgedRepliesIgnored(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	kr := NewSecretService(b.Addr)
	key := bytes.Repeat([]byte{9}, 32)
	blob, err := kr.Protect(testID, key)
	if err != nil {
		t.Fatal(err)
	}
	open := b.Handler(ssService, "OpenSession")
	get := b.Handler(ssItem, "GetSecret")
	b.Handle(ssService, "OpenSession", func(p *dbustest.Peer, m *dbus.Message) {
		p.Send(&dbus.Message{Type: dbus.TypeError, ReplySerial: m.Serial, Sender: ":1.666", ErrorName: errNotSupported, Signature: "s", Body: []any{"no"}})
		open(p, m)
	})
	b.Handle(ssItem, "GetSecret", func(p *dbustest.Peer, m *dbus.Message) {
		sess, _ := m.Body[0].(dbus.ObjectPath)
		p.Send(&dbus.Message{Type: dbus.TypeMethodReturn, ReplySerial: m.Serial, Sender: ":1.666", Signature: "(oayays)",
			Body: []any{dbus.Struct{sess, []byte{}, bytes.Repeat([]byte{0x66}, 32), "text/plain"}}})
		get(p, m)
	})
	f.sawDH = false
	got, err := kr.Unprotect(testID, blob)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("Unprotect: %x %v", got, err)
	}
	if !f.sawDH {
		t.Fatal("a forged error forced a plain session")
	}
}

// DB-8: the key is sent in the clear only when the service answers
// NotSupported to DH, and never once it has negotiated DH before.
func TestPlainSessionOnlyWhenDHUnsupported(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	kr := NewSecretService(b.Addr)
	if _, err := kr.Protect(testID, bytes.Repeat([]byte{1}, 32)); err != nil {
		t.Fatal(err)
	}
	open := b.Handler(ssService, "OpenSession")
	for _, name := range []string{"org.freedesktop.DBus.Error.Failed", errNotSupported} {
		b.Handle(ssService, "OpenSession", func(p *dbustest.Peer, m *dbus.Message) {
			if alg, _ := m.Body[0].(string); alg == algDH {
				p.ReplyError(m, name, "refused")
				return
			}
			open(p, m)
		})
		if _, err := kr.Unprotect(testID, []byte("ss:"+testID)); err == nil {
			t.Fatalf("DH refused with %s after DH worked: the key went over a plain session", name)
		}
	}
	// a service that never supported DH still works (plain)
	b2 := dbustest.New(t)
	(&fakeSS{noDH: true}).install(b2)
	if _, err := NewSecretService(b2.Addr).Protect(testID, bytes.Repeat([]byte{1}, 32)); err != nil {
		t.Fatalf("plain-only service: %v", err)
	}
	// an error other than NotSupported is not a reason to go plain
	b3 := dbustest.New(t)
	f3 := &fakeSS{}
	f3.install(b3)
	b3.Handle(ssService, "OpenSession", func(p *dbustest.Peer, m *dbus.Message) {
		p.ReplyError(m, "org.freedesktop.DBus.Error.Failed", "busy")
	})
	if _, err := NewSecretService(b3.Addr).Protect(testID, bytes.Repeat([]byte{1}, 32)); err == nil {
		t.Fatal("Failed reply to DH led to a plain session")
	}
}

// DB-6: prompts are bounded by the operation's deadline, not each by its
// own timer.
func TestPromptsShareOperationDeadline(t *testing.T) {
	shortTimeouts(t, 500*time.Millisecond, 1500*time.Millisecond)
	b := dbustest.New(t)
	f := &fakeSS{locked: true}
	f.install(b)
	b.Handle(ssPrompt, "Prompt", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "")
		if m.Path == "/org/freedesktop/secrets/prompt/p1" {
			go func() {
				time.Sleep(promptTimeout - 200*time.Millisecond)
				p.Signal("", m.Path, ssPrompt, "Completed", "bv", false, dbus.Variant{Sig: "ao", Value: []dbus.ObjectPath{colPath}})
			}()
		}
	})
	b.Handle(ssCollection, "CreateItem", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "oo", dbus.ObjectPath("/"), dbus.ObjectPath("/org/freedesktop/secrets/prompt/p2"))
	})
	start := time.Now()
	_, err := NewSecretService(b.Addr).Protect(testID, bytes.Repeat([]byte{1}, 32))
	if d := time.Since(start); err == nil || d > callTimeout+promptTimeout+400*time.Millisecond {
		t.Fatalf("Protect returned after %v (operation bound %v): %v", d, callTimeout+promptTimeout, err)
	}
}

// DB-5: every item the keyring holds for the vault is offered.
func TestUnprotectAllReturnsEveryItem(t *testing.T) {
	b := dbustest.New(t)
	f := &fakeSS{}
	f.install(b)
	kr := NewSecretService(b.Addr)
	key := bytes.Repeat([]byte{3}, 32)
	if _, err := kr.Protect(testID, key); err != nil {
		t.Fatal(err)
	}
	other := bytes.Repeat([]byte{4}, 32)
	f.mu.Lock()
	f.items[colPath+"/stray"] = &fakeItem{attrs: attrs(testID), secret: other}
	f.items[colPath+"/dup"] = &fakeItem{attrs: attrs(testID), secret: key}
	f.mu.Unlock()
	keys, err := kr.(MultiUnprotector).UnprotectAll(testID, []byte("ss:"+testID))
	if err != nil || len(keys) != 2 {
		t.Fatalf("UnprotectAll: %d keys, %v", len(keys), err)
	}
	if !(bytes.Equal(keys[0], key) && bytes.Equal(keys[1], other) || bytes.Equal(keys[0], other) && bytes.Equal(keys[1], key)) {
		t.Fatalf("keys %x", keys)
	}
}
