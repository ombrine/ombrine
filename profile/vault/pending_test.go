package vault

import (
	"errors"
	"fmt"
	"testing"
)

// Logins saved before the vault is set up stay in memory: offered by
// Matches, replaced (not duplicated) on a second save, never dropped
// silently when the list is full, and written once the user sets up.
func TestPendingLoginsKeptUntilSetup(t *testing.T) {
	dir := t.TempDir()
	v := Open(dir, Options{}) // no keyring, no file
	if st, _ := v.State(); st != StateNeedsSetup {
		t.Fatalf("state %v", st)
	}
	if err := v.SaveLogin("https://a.example", "u", "p1", false); !errors.Is(err, ErrNeedsSetup) {
		t.Fatal(err)
	}
	if err := v.SaveLogin("https://a.example", "u", "p2", false); !errors.Is(err, ErrNeedsSetup) {
		t.Fatal(err)
	}
	m := v.Matches("https://a.example")
	if len(m) != 1 || m[0].Password != "p2" {
		t.Fatalf("matches %+v", m)
	}
	if k, _ := v.Classify("https://a.example", "u", "p2"); k != OfferNone {
		t.Errorf("classify of the pending login: %v", k)
	}
	for i := 1; i < pendingMaxCount; i++ {
		if err := v.SaveLogin("https://a.example", fmt.Sprint("user", i), "p", false); !errors.Is(err, ErrNeedsSetup) {
			t.Fatalf("save %d: %v", i, err)
		}
	}
	if err := v.SaveLogin("https://a.example", "one-too-many", "p", false); !errors.Is(err, ErrTooMany) {
		t.Fatalf("full pending list: %v", err)
	}
	if err := v.UsePlaintext(); err != nil {
		t.Fatal(err)
	}
	if v.Count() != pendingMaxCount || v.HasPending() {
		t.Fatalf("after setup: count %d pending %v", v.Count(), v.HasPending())
	}
}
