//go:build linux || darwin

package terminal

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestSessionInputBackpressure(t *testing.T) {
	emu := New(80, 24)
	s, err := Start(emu, Config{
		Shell: "/bin/sh",
		Args:  []string{"-c", "stty raw -echo; printf READY; sleep 30"},
		Env:   []string{"PATH=/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	waitFor(t, "raw mode", func() bool { return screenContains(emu, "READY") })

	result := make(chan error, 1)
	go func() {
		input := []byte(strings.Repeat("x", 1<<20))
		n, err := s.Write(input)
		if err == nil && n != len(input) {
			err = fmt.Errorf("queued %d of %d bytes", n, len(input))
		}
		result <- err
	}()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("terminal input blocked behind a child that is not reading")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.inputDone:
	case <-time.After(time.Second):
		t.Fatal("closing the session did not release its writer")
	}
	if _, err := s.Write([]byte("late")); err == nil {
		t.Fatal("closed session accepted input")
	}
}

func TestSessionPTYInputOutputResize(t *testing.T) {
	emu := New(40, 6)
	var updates int
	s, err := Start(emu, Config{
		Shell:    "/bin/sh",
		Args:     []string{"-c", "printf 'hello\\n'; read x; echo got:$x; sleep 0.1"},
		Env:      []string{"TERM=xterm-256color", "PATH=/bin:/usr/bin"},
		OnOutput: func() { updates++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	waitFor(t, "hello", func() bool { return screenContains(emu, "hello") })
	if _, err := s.Write([]byte("world\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "got:world", func() bool { return screenContains(emu, "got:world") })
	if err := s.Resize(20, 3); err != nil {
		t.Fatal(err)
	}
	if c, r := emu.Size(); c != 20 || r != 3 {
		t.Errorf("size = %dx%d, want 20x3", c, r)
	}
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	waitFor(t, "process exited", func() bool { return screenContains(emu, "process exited") })
	if updates == 0 {
		t.Error("OnOutput never called")
	}
}

func TestSessionCloseKillsChild(t *testing.T) {
	emu := New(40, 6)
	s, err := Start(emu, Config{
		Shell: "/bin/sh",
		Args:  []string{"-c", "sleep 30"},
		Env:   []string{"PATH=/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Close took %v", d)
	}
}

// The shell's own exit status reaches the session, for a nonzero exit.
func TestSessionExitStatus(t *testing.T) {
	emu := New(40, 6)
	s, err := Start(emu, Config{
		Shell: "/bin/sh",
		Args:  []string{"-c", "exit 3"},
		Env:   []string{"PATH=/bin:/usr/bin"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	waitFor(t, "exit status 3", func() bool { return screenContains(emu, "exit status 3") })
}
