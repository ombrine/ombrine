package term

import (
	"os"
	"path/filepath"
	"testing"
)

func TestIsTerminalNonTTY(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Skip("no pipes:", err)
	}
	defer r.Close()
	defer w.Close()
	if IsTerminal(r.Fd()) || IsTerminal(w.Fd()) {
		t.Fatal("pipe reported as terminal")
	}
	f, err := os.Create(filepath.Join(t.TempDir(), "f"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if IsTerminal(f.Fd()) {
		t.Fatal("regular file reported as terminal")
	}
	if IsTerminal(^uintptr(0) >> 1) {
		t.Fatal("bogus fd reported as terminal")
	}
}

func TestOpenNonTTY(t *testing.T) {
	if IsTerminal(os.Stdin.Fd()) && IsTerminal(os.Stdout.Fd()) {
		t.Skip("running on a terminal")
	}
	tm, err := Open()
	if err == nil || tm != nil {
		t.Fatalf("Open on a non-terminal: %v %v", tm, err)
	}
}

func TestZeroTerm(t *testing.T) {
	var tm Term
	for i := 0; i < 2; i++ {
		if err := tm.Restore(); err != nil {
			t.Fatalf("Restore on zero Term: %v", err)
		}
		if err := tm.Close(); err != nil {
			t.Fatalf("Close on zero Term: %v", err)
		}
	}
	if err := tm.Raw(); err == nil {
		t.Fatal("Raw on zero Term succeeded")
	}
	if _, err := tm.Write([]byte("x")); err == nil {
		t.Fatal("Write on zero Term succeeded")
	}
	if _, err := tm.Read(make([]byte, 1)); err == nil {
		t.Fatal("Read on zero Term succeeded")
	}
	if _, _, err := tm.Size(); err == nil {
		t.Fatal("Size on zero Term succeeded")
	}
	var nilTerm *Term
	if err := nilTerm.Restore(); err != nil {
		t.Fatal(err)
	}
}

// TestTTY exercises a real terminal when the tests run on one (go test
// normally redirects output, so this is mostly for manual runs with -v
// from an interactive shell or under script(1)).
func TestTTY(t *testing.T) {
	tm, err := Open()
	if err != nil {
		t.Skip("no terminal:", err)
	}
	defer tm.Close()
	cols, rows, err := tm.Size()
	if err != nil || cols < 0 || rows < 0 {
		t.Fatalf("Size: %d %d %v", cols, rows, err)
	}
	if err := tm.Raw(); err != nil {
		t.Fatal(err)
	}
	if err := tm.Suspend(); err != nil {
		t.Fatal(err)
	}
	if err := tm.Resume(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := tm.Restore(); err != nil {
			t.Fatal(err)
		}
	}
	if err := tm.Close(); err != nil {
		t.Fatal(err)
	}
	if err := tm.Raw(); err == nil {
		t.Fatal("Raw after Close succeeded")
	}
	t.Logf("terminal %dx%d", cols, rows)
}
