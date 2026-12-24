package tui

import (
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"
)

// TestOriginTextNesting: nested blob:/view-source: URLs (page-chosen)
// are cut after a few levels, in linear time (review nx4 suspected #3).
func TestOriginTextNesting(t *testing.T) {
	deep := strings.Repeat("view-source:", 200000) + "https://a.example/"
	start := time.Now()
	got := originText(deep)
	if len(got) > 200 || !strings.HasSuffix(got, "...") || time.Since(start) > time.Second {
		t.Fatalf("%d bytes in %v: %.80q", len(got), time.Since(start), got)
	}
	if originText("blob:https://a.example/x") != "blob:a.example" {
		t.Fatal(originText("blob:https://a.example/x"))
	}
}

// TestHoldStderr: lines written while the TUI runs are held and written
// sanitised afterwards; later writes (goroutines outliving Run) are passed
// on sanitised, and os.Stderr is not written again (review nx4 suspected
// #1: data race with those goroutines).
func TestHoldStderr(t *testing.T) {
	saved := os.Stderr
	defer func() { os.Stderr = saved }()
	r, w, err := os.Pipe()
	if err != nil {
		t.Skip(err)
	}
	os.Stderr = w
	restore := holdStderr()
	held := os.Stderr
	fmt.Fprint(os.Stderr, "during\x1b[31m\n")
	time.Sleep(50 * time.Millisecond)
	restore()
	if os.Stderr != held {
		t.Fatal("os.Stderr written by restore")
	}
	fmt.Fprint(held, "after\x1b]52;c;x\x07\n")
	time.Sleep(50 * time.Millisecond)
	w.Close()
	out, _ := io.ReadAll(r)
	if !strings.Contains(string(out), "during") || !strings.Contains(string(out), "after") || strings.ContainsRune(string(out), 0x1b) {
		t.Fatalf("%q", out)
	}
}
