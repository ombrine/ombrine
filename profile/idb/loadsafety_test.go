package idb

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"browser/profile/idb/kv"
)

// A database file the factory could not load is never written over:
// a corrupt one is set aside (not deleted), an unreadable one is left
// alone and its database lives in memory for the run.

func quietKV(t *testing.T) *[]string {
	var got []string
	old := kv.Logf
	kv.Logf = func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { kv.Logf = old })
	return &got
}

func makeLib(t *testing.T, dir string) string {
	t.Helper()
	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	o := open(t, f, "lib", 1, setupBooks)
	if o.err != nil || o.conn == nil {
		t.Fatalf("open: %+v", o)
	}
	tx, _ := mustTx(t, o.conn, []string{"books"}, ReadWrite)
	put(t, tx, o.conn.Schema().Store("books").ID, `{"title":"Kept","tags":[]}`)
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	o.conn.Close()
	f.Close()
	return filepath.Join(dir, fileName("lib"))
}

// TestCorruptDatabaseKeptAside: a database file without a readable
// schema (but with data) is renamed aside, not deleted.
func TestCorruptDatabaseKeptAside(t *testing.T) {
	logs := quietKV(t)
	dir := t.TempDir()
	path := filepath.Join(dir, fileName("x"))
	st, err := kv.Open(path, kv.Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	tx := st.Begin()
	tx.Put([]byte("not-the-schema"), []byte("data"))
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	st.Close()
	want, _ := os.ReadFile(path)

	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	if dbs := f.Databases(); len(dbs) != 0 {
		t.Fatalf("databases = %v", dbs)
	}
	f.Close()
	m, _ := filepath.Glob(path + ".corrupt-*")
	if len(m) != 1 {
		t.Fatalf("copies aside = %v (logs %q)", m, *logs)
	}
	if got, _ := os.ReadFile(m[0]); !bytes.Equal(got, want) {
		t.Error("the copy aside differs")
	}
	// clearing the bucket removes the copies too
	f = NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	f.DeleteAll()
	f.Close()
	if m, _ := filepath.Glob(path + ".corrupt-*"); len(m) != 0 {
		t.Errorf("copies left after DeleteAll: %v", m)
	}
}

// TestUnreadableDatabaseNotWritten: a database whose file cannot be
// opened is created anew in memory when a page opens it; its file is
// never touched.
func TestUnreadableDatabaseNotWritten(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("file permissions do not stop this user")
	}
	logs := quietKV(t)
	dir := t.TempDir()
	path := makeLib(t, dir)
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(path, 0)
	defer os.Chmod(path, 0o600)

	f := NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	o := open(t, f, "lib", 1, setupBooks)
	if o.err != nil || o.conn == nil || !o.upgraded {
		t.Fatalf("open: %+v", o)
	}
	tx, _ := mustTx(t, o.conn, []string{"books"}, ReadWrite)
	put(t, tx, o.conn.Schema().Store("books").ID, `{"title":"New","tags":[]}`)
	if err := tx.Commit(true); err != nil {
		t.Fatal(err)
	}
	o.conn.Close()
	f.Close()
	os.Chmod(path, 0o600)
	if got, _ := os.ReadFile(path); !bytes.Equal(got, want) {
		t.Fatal("an unloaded database file was written")
	}
	if len(*logs) == 0 {
		t.Error("nothing logged")
	}
	// readable again: the original data loads
	f = NewFactory(Options{Dir: dir, KV: kv.Options{NoSync: true}})
	defer f.Close()
	o = open(t, f, "lib", 1, nil)
	if o.conn == nil || o.upgraded {
		t.Fatalf("reopen: %+v", o)
	}
	o.conn.Close()
}
