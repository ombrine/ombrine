//go:build linux

package keyring

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"math/big"
	"sync"
	"testing"
	"time"

	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

// fakeSS is a Secret Service on the fake bus: one collection, items
// with attributes, dh-ietf1024 and plain sessions, optional locking with
// an unlock prompt.
type fakeSS struct {
	mu       sync.Mutex
	noDH     bool
	locked   bool // collection locked (unlock needs a prompt)
	dismiss  bool // the user dismisses the prompt
	items    map[dbus.ObjectPath]*fakeItem
	sessions map[dbus.ObjectPath][]byte // AES key (nil: plain)
	next     int
	sawDH    bool
	hostile  string // "badpad", "hugekey", "badsig"
}

type fakeItem struct {
	attrs  map[string]string
	secret []byte
}

const colPath = dbus.ObjectPath("/org/freedesktop/secrets/collection/login")

func attrsOf(v any) map[string]string {
	m := map[string]string{}
	ents, _ := v.([]dbus.DictEntry)
	for _, e := range ents {
		k, _ := e.Key.(string)
		s, _ := e.Value.(string)
		m[k] = s
	}
	return m
}

func (f *fakeSS) install(b *dbustest.Bus) {
	b.Handle(ssService, "OpenSession", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		defer f.mu.Unlock()
		alg, _ := m.Body[0].(string)
		f.next++
		path := dbus.ObjectPath(fmt.Sprintf("/org/freedesktop/secrets/session/s%d", f.next))
		if f.sessions == nil {
			f.sessions = map[dbus.ObjectPath][]byte{}
		}
		switch {
		case alg == algDH && !f.noDH:
			v, _ := m.Body[1].(dbus.Variant)
			cpub, _ := v.Value.([]byte)
			priv, _ := rand.Int(rand.Reader, ietf1024Prime)
			spub := new(big.Int).Exp(big.NewInt(2), priv, ietf1024Prime)
			shared := new(big.Int).Exp(new(big.Int).SetBytes(cpub), priv, ietf1024Prime)
			ikm := make([]byte, 128)
			shared.FillBytes(ikm)
			key, _ := hkdf.Key(sha256.New, ikm, nil, "", 16)
			f.sessions[path] = key
			f.sawDH = true
			out := spub.Bytes()
			if f.hostile == "baddh" {
				out = []byte{1}
			}
			p.Reply(m, "vo", dbus.Variant{Sig: "ay", Value: out}, path)
		case alg == algPlain:
			f.sessions[path] = nil
			p.Reply(m, "vo", dbus.Variant{Sig: "s", Value: ""}, path)
		default:
			p.ReplyError(m, "org.freedesktop.DBus.Error.NotSupported", "algorithm not supported")
		}
	})
	b.Handle("org.freedesktop.Secret.Session", "Close", func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "") })
	b.Handle(ssService, "ReadAlias", func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "o", colPath) })
	b.Handle("org.freedesktop.DBus.Properties", "Get", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p.Reply(m, "v", dbus.Variant{Sig: "b", Value: f.locked})
	})
	b.Handle(ssService, "SearchItems", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		defer f.mu.Unlock()
		want := attrsOf(m.Body[0])
		var found []dbus.ObjectPath
		for path, it := range f.items {
			ok := true
			for k, v := range want {
				if it.attrs[k] != v {
					ok = false
				}
			}
			if ok {
				found = append(found, path)
			}
		}
		if f.locked {
			p.Reply(m, "aoao", []dbus.ObjectPath{}, found)
		} else {
			p.Reply(m, "aoao", found, []dbus.ObjectPath{})
		}
	})
	b.Handle(ssService, "Unlock", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "aoo", []dbus.ObjectPath{}, dbus.ObjectPath("/org/freedesktop/secrets/prompt/p1"))
	})
	b.Handle(ssPrompt, "Prompt", func(p *dbustest.Peer, m *dbus.Message) {
		p.Reply(m, "")
		f.mu.Lock()
		dismiss := f.dismiss
		var objs []dbus.ObjectPath
		if !dismiss {
			f.locked = false
			objs = append(objs, colPath)
			for path := range f.items {
				objs = append(objs, path)
			}
		}
		f.mu.Unlock()
		go func() {
			time.Sleep(20 * time.Millisecond) // the user types the password
			p.Signal("", m.Path, ssPrompt, "Completed", "bv", dismiss, dbus.Variant{Sig: "ao", Value: objs})
		}()
	})
	b.Handle(ssPrompt, "Dismiss", func(p *dbustest.Peer, m *dbus.Message) { p.Reply(m, "") })
	b.Handle(ssCollection, "CreateItem", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var attrs map[string]string
		props, _ := m.Body[0].([]dbus.DictEntry)
		for _, e := range props {
			if k, _ := e.Key.(string); k == ssItem+".Attributes" {
				v, _ := e.Value.(dbus.Variant)
				attrs = attrsOf(v.Value)
			}
		}
		st, _ := m.Body[1].(dbus.Struct)
		sess, _ := st[0].(dbus.ObjectPath)
		iv, _ := st[1].([]byte)
		val, _ := st[2].([]byte)
		if key := f.sessions[sess]; key != nil {
			b, _ := aes.NewCipher(key)
			pt := make([]byte, len(val))
			cipher.NewCBCDecrypter(b, iv).CryptBlocks(pt, val)
			val = pt[:len(pt)-int(pt[len(pt)-1])]
		}
		if f.items == nil {
			f.items = map[dbus.ObjectPath]*fakeItem{}
		}
		// replace=true: same attributes replace the item
		for path, it := range f.items {
			if it.attrs[vaultAttr] == attrs[vaultAttr] {
				delete(f.items, path)
			}
		}
		f.next++
		path := dbus.ObjectPath(fmt.Sprintf("%s/i%d", colPath, f.next))
		f.items[path] = &fakeItem{attrs: attrs, secret: append([]byte(nil), val...)}
		p.Reply(m, "oo", path, dbus.ObjectPath("/"))
	})
	b.Handle(ssItem, "GetSecret", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		defer f.mu.Unlock()
		it := f.items[m.Path]
		sess, _ := m.Body[0].(dbus.ObjectPath)
		if it == nil {
			p.ReplyError(m, "org.freedesktop.Secret.Error.NoSuchObject", "no item")
			return
		}
		val := it.secret
		var iv []byte
		if key := f.sessions[sess]; key != nil {
			iv = make([]byte, 16)
			rand.Read(iv)
			pad := 16 - len(val)%16
			pt := append(append([]byte(nil), val...), bytes.Repeat([]byte{byte(pad)}, pad)...)
			if f.hostile == "badpad" {
				pt[len(pt)-1] = 0x33
			}
			b, _ := aes.NewCipher(key)
			ct := make([]byte, len(pt))
			cipher.NewCBCEncrypter(b, iv).CryptBlocks(ct, pt)
			val = ct
		}
		if f.hostile == "hugekey" {
			val = make([]byte, 1<<20)
		}
		if f.hostile == "badsig" {
			p.Reply(m, "s", "nope")
			return
		}
		p.Reply(m, "(oayays)", dbus.Struct{sess, iv, val, "text/plain"})
	})
	b.Handle(ssItem, "Delete", func(p *dbustest.Peer, m *dbus.Message) {
		f.mu.Lock()
		delete(f.items, m.Path)
		f.mu.Unlock()
		p.Reply(m, "o", dbus.ObjectPath("/"))
	})
}

const testID = "0123456789abcdef0123456789abcdef"

func TestSecretServiceDH(t *testing.T) {
	for _, noDH := range []bool{false, true} {
		t.Run(fmt.Sprintf("noDH=%v", noDH), func(t *testing.T) {
			b := dbustest.New(t)
			f := &fakeSS{noDH: noDH}
			f.install(b)
			kr := NewSecretService(b.Addr)
			key := bytes.Repeat([]byte{0xA5}, 32)
			blob, err := kr.Protect(testID, key)
			if err != nil {
				t.Fatal(err)
			}
			if f.sawDH == noDH {
				t.Fatalf("DH used: %v", f.sawDH)
			}
			if bytes.Contains(blob, key) {
				t.Fatal("blob contains the key")
			}
			got, err := kr.Unprotect(testID, blob)
			if err != nil || !bytes.Equal(got, key) {
				t.Fatalf("unprotect: %x %v", got, err)
			}
			// another vault id finds nothing
			other := "ffffffffffffffffffffffffffffffff"
			if _, err := kr.Unprotect(other, []byte("ss:"+other)); err != ErrNotFound {
				t.Fatalf("other id: %v", err)
			}
			if err := kr.(Deleter).Delete(testID); err != nil {
				t.Fatal(err)
			}
			if _, err := kr.Unprotect(testID, blob); err != ErrNotFound {
				t.Fatalf("after delete: %v", err)
			}
		})
	}
}

func TestSecretServiceLockedPrompt(t *testing.T) {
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
	got, err := kr.Unprotect(testID, blob)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("unlock via prompt: %v", err)
	}
	f.mu.Lock()
	f.locked, f.dismiss = true, true
	f.mu.Unlock()
	if _, err := kr.Unprotect(testID, blob); err == nil {
		t.Fatal("dismissed prompt returned a key")
	}
}

func TestSecretServiceHostile(t *testing.T) {
	for _, h := range []string{"badpad", "hugekey", "badsig", "baddh"} {
		t.Run(h, func(t *testing.T) {
			b := dbustest.New(t)
			f := &fakeSS{}
			f.install(b)
			kr := NewSecretService(b.Addr)
			key := bytes.Repeat([]byte{1}, 32)
			if h != "baddh" {
				if _, err := kr.Protect(testID, key); err != nil {
					t.Fatal(err)
				}
			}
			f.mu.Lock()
			f.hostile = h
			f.mu.Unlock()
			if got, err := kr.Unprotect(testID, []byte("ss:"+testID)); err == nil {
				t.Fatalf("hostile %s accepted: %x", h, got)
			}
		})
	}
	// wrong blob
	b := dbustest.New(t)
	(&fakeSS{}).install(b)
	if _, err := NewSecretService(b.Addr).Unprotect(testID, []byte("ss:other")); err == nil {
		t.Fatal("foreign blob accepted")
	}
	// no service on the bus: an error, quickly
	b2 := dbustest.New(t)
	start := time.Now()
	if _, err := NewSecretService(b2.Addr).Unprotect(testID, []byte("ss:"+testID)); err == nil {
		t.Fatal("no service: no error")
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("no service: slow failure")
	}
}
