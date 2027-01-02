//go:build linux || darwin || windows

package terminal

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestSessionInputQueueBounds(t *testing.T) {
	// Hold input in the queue without a writer, as when a PTY is stalled.
	s := &Session{pty: &ptyProcess{}, inputWake: make(chan struct{}, 1)}
	input := []byte("first")
	if n, err := s.Write(input); err != nil || n != len(input) {
		t.Fatalf("enqueue: %d %v", n, err)
	}
	input[0] = 'X'
	if string(s.inputQueue[0]) != "first" {
		t.Fatal("queued input retained the caller's mutable buffer")
	}
	rest := bytes.Repeat([]byte{'a'}, maxInputBytes-len(input))
	if _, err := s.Write(rest); err != nil {
		t.Fatal(err)
	}
	if n, err := s.Write([]byte("overflow")); n != 0 || err != ErrInputFull {
		t.Fatalf("byte limit: %d %v", n, err)
	}
	s.stopInput()
	if s.inputBytes != 0 || len(s.inputQueue) != 0 {
		t.Fatal("stopping input retained pending bytes")
	}

	s = &Session{pty: &ptyProcess{}, inputWake: make(chan struct{}, 1)}
	for range maxInputWrites {
		if _, err := s.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.Write([]byte("x")); n != 0 || err != ErrInputFull {
		t.Fatalf("write count limit: %d %v", n, err)
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func screenContains(emu *Emulator, want string) bool {
	s := emu.Snapshot()
	for y := range s.Cells {
		if strings.Contains(rowText(s, y), want) {
			return true
		}
	}
	return false
}
