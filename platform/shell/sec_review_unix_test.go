//go:build unix && !darwin

package shell

import (
	"os"
	"path/filepath"
	"testing"
)

func TestOpenFileUnixHardening(t *testing.T) {
	dir := t.TempDir()
	startFakeBus(t, portalHandler(0))

	// 1. Refuse .desktop / .sh / executable files without touching the bus.
	desktop := filepath.Join(dir, "evil.desktop")
	if err := os.WriteFile(desktop, []byte("[Desktop Entry]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := OpenFile(desktop); err == nil {
		t.Error("OpenFile allowed .desktop launcher")
	}

	// 2. Refuse regular file with execute bit set.
	bin := filepath.Join(dir, "payload.txt")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := OpenFile(bin); err == nil {
		t.Error("OpenFile allowed executable (+x) file")
	}

	// 3. Refuse symlinks (even if symlink name looks benign).
	target := filepath.Join(dir, "target.txt")
	if err := os.WriteFile(target, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "benign.txt")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := OpenFile(link); err == nil {
		t.Error("OpenFile followed symlink")
	}

	// 4. Refuse directories in OpenFile (ShowInFolder uses OpenDirectory).
	if err := OpenFile(dir); err == nil {
		t.Error("OpenFile allowed directory")
	}
}

func TestDBusSenderAuthentication(t *testing.T) {
	// A spoofed Response signal from another bus peer (:1.999) must be
	// ignored, and only the portal owner's Response (:1.77) accepted.
	startFakeBus(t, func(fc *fakeConn, m *message, fds []int) {
		switch m.member {
		case "OpenFile":
			tok := ""
			if args, err := m.args(); err == nil && len(args) == 3 {
				for _, e := range args[2].([]any) {
					de := e.(dictEntry)
					if de.key == "handle_token" {
						tok, _ = de.val.(variant).val.(string)
					}
				}
			}
			handle := requestPath(":1.42", tok)
			// Portal replies from sender ":1.77".
			rep := &message{typ: msgMethodReturn, replySerial: m.serial, sender: ":1.77", dest: ":1.42"}
			rep.setBody("o", handle)
			fc.send(rep)
			// Spoofed failure Response from attacker ":1.999".
			spoof := &message{typ: msgSignal, sender: ":1.999", path: handle, iface: portalReq, member: "Response", dest: ":1.42"}
			spoof.setBody("ua{sv}", uint32(2), map[string]variant{})
			fc.send(spoof)
			// Legitimate success Response from portal ":1.77".
			real := &message{typ: msgSignal, sender: ":1.77", path: handle, iface: portalReq, member: "Response", dest: ":1.42"}
			real.setBody("ua{sv}", uint32(0), map[string]variant{})
			fc.send(real)
		}
	})
	f := tempFile(t, "doc.txt")
	if err := OpenFile(f); err != nil {
		t.Fatalf("OpenFile accepted spoofed Response signal: %v", err)
	}
}
