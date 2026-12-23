//go:build !windows && !darwin

package keyring

import (
	"bytes"
	"os"
	"testing"
)

// TestRealSecretService runs against the session bus's Secret Service
// when BROWSER_KEYRING_REAL=1, e.g. in a private session:
//
//	HOME=$(mktemp -d) dbus-run-session -- sh -c \
//	  'printf pw | gnome-keyring-daemon --unlock --components=secrets >/dev/null;
//	   BROWSER_KEYRING_REAL=1 go test -run Real -v ./platform/keyring'
//
// Never run it against your own desktop session's keyring.
func TestRealSecretService(t *testing.T) {
	if os.Getenv("BROWSER_KEYRING_REAL") != "1" {
		t.Skip("set BROWSER_KEYRING_REAL=1 (private dbus session with a Secret Service)")
	}
	kr, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	id := "00000000000000000000000000c0ffee"
	key := bytes.Repeat([]byte{0x5a}, 32)
	blob, err := kr.Protect(id, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := kr.Unprotect(id, blob)
	if err != nil || !bytes.Equal(got, key) {
		t.Fatalf("round trip: %x %v", got, err)
	}
	// replace
	key2 := bytes.Repeat([]byte{0x33}, 32)
	if _, err := kr.Protect(id, key2); err != nil {
		t.Fatal(err)
	}
	if got, _ := kr.Unprotect(id, blob); !bytes.Equal(got, key2) {
		t.Fatalf("replace: %x", got)
	}
	if err := kr.(Deleter).Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := kr.Unprotect(id, blob); err != ErrNotFound {
		t.Fatalf("after delete: %v", err)
	}
	ss, err := kr.(*secretService).connect(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("backend %s OK, dh-ietf1024 session: %v", kr.Name(), ss.key != nil)
	ss.close()
}
