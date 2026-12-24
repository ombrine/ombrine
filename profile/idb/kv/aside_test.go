package kv

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// A store file is never silently destroyed: a foreign header moves it
// aside, a damaged record copies it aside before the log is cut there,
// and only the torn tail of an interrupted append is dropped silently.

func quietLog(t *testing.T) *[]string {
	var got []string
	old := Logf
	Logf = func(format string, args ...any) { got = append(got, fmt.Sprintf(format, args...)) }
	t.Cleanup(func() { Logf = old })
	return &got
}

func writeRecords(t *testing.T, path string, n int) {
	t.Helper()
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < n; i++ {
		tx := s.Begin()
		tx.Put([]byte(fmt.Sprint("k", i)), bytes.Repeat([]byte{'v'}, 100))
		if err := tx.Commit(false); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
}

func copiesOf(path string) []string {
	m, _ := filepath.Glob(path + ".corrupt-*")
	return m
}

func TestForeignHeaderSetAside(t *testing.T) {
	logs := quietLog(t)
	path := filepath.Join(t.TempDir(), "db.kv")
	data := []byte("SOMEOTHERFORMAT with data that is not ours")
	os.WriteFile(path, data, 0o600)
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 0 {
		t.Error("foreign file loaded")
	}
	s.Close()
	m := copiesOf(path)
	if len(m) != 1 {
		t.Fatalf("copies = %v", m)
	}
	if got, _ := os.ReadFile(m[0]); !bytes.Equal(got, data) {
		t.Error("foreign file not preserved")
	}
	if len(*logs) == 0 {
		t.Error("nothing logged")
	}
}

func TestDamagedRecordCopiedAside(t *testing.T) {
	quietLog(t)
	path := filepath.Join(t.TempDir(), "db.kv")
	writeRecords(t, path, 10)
	data, _ := os.ReadFile(path)
	// flip a byte of the last record's value: a complete record with a
	// bad CRC
	data[len(data)-50] ^= 0xff
	os.WriteFile(path, data, 0o600)
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	n := s.Len()
	s.Close()
	if n != 9 {
		t.Errorf("records kept = %d", n)
	}
	m := copiesOf(path)
	if len(m) != 1 {
		t.Fatalf("copies = %v", m)
	}
	if got, _ := os.ReadFile(m[0]); !bytes.Equal(got, data) {
		t.Error("the damaged file was not copied whole")
	}
}

func TestTornTailSilent(t *testing.T) {
	logs := quietLog(t)
	path := filepath.Join(t.TempDir(), "db.kv")
	writeRecords(t, path, 3)
	// an interrupted append: a zero placeholder header and part of the
	// payload
	f, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	f.Write(make([]byte, 8))
	f.Write([]byte{1, 1, 2, 'k'})
	f.Close()
	s, err := Open(path, Options{NoSync: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.Len() != 3 {
		t.Errorf("records = %d", s.Len())
	}
	s.Close()
	if m := copiesOf(path); len(m) != 0 || len(*logs) != 0 {
		t.Errorf("torn tail set aside: %v %q", m, *logs)
	}
}
