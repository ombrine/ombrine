package vault

import (
	"bytes"
	"errors"
	"testing"
)

// multiKeyring holds a stray duplicate item before the real one, like a
// Secret Service with two items of the same attributes: Unprotect
// returns the stray key, UnprotectAll both.
type multiKeyring struct{ secKeyring }

func (k *multiKeyring) UnprotectAll(id string, blob []byte) ([][]byte, error) {
	right, ok := k.lookup(id)
	if !ok {
		return nil, errors.New("no such item")
	}
	return [][]byte{bytes.Repeat([]byte{9}, 32), append([]byte(nil), right...)}, nil
}

// DB-5: the vault keeps the keyring key that matches its key check value
// instead of reporting the vault as locked or damaged because of a stray
// keyring item.
func TestKeyringDuplicateItemPicksMatchingKey(t *testing.T) {
	dir := t.TempDir()
	kr := &multiKeyring{}
	v := Open(dir, Options{Protector: kr})
	if err := v.SaveLogin("https://a.example", "u", "p", false); err != nil {
		t.Fatal(err)
	}
	v.Close()
	kr.wrong = true // Unprotect alone would return the stray key
	v = Open(dir, Options{Protector: kr})
	if st, err := v.State(); st != StateOpen || v.Count() != 1 {
		t.Fatalf("state=%v err=%v count=%d", st, err, v.Count())
	}
	// only wrong keys: locked with ErrKeyMismatch, not broken
	only := &onlyWrongKeyring{&kr.secKeyring}
	v = Open(dir, Options{Protector: only})
	if st, err := v.State(); st != StateLocked || !errors.Is(err, ErrKeyMismatch) {
		t.Fatalf("only wrong keys: state=%v err=%v", st, err)
	}
}

type onlyWrongKeyring struct{ *secKeyring }

func (k *onlyWrongKeyring) UnprotectAll(id string, blob []byte) ([][]byte, error) {
	return [][]byte{bytes.Repeat([]byte{9}, 32), bytes.Repeat([]byte{8}, 32)}, nil
}
