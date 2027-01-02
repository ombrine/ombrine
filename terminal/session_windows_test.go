package terminal

import (
	"os"
	"testing"
	"time"
)

func TestSessionReleasesProcessHandle(t *testing.T) {
	shell := os.Getenv("COMSPEC")
	if shell == "" {
		shell = "cmd.exe"
	}
	s, err := Start(New(40, 6), Config{
		Shell: shell,
		Args:  []string{"/d", "/q", "/c", "exit 0"},
	})
	if err != nil {
		t.Skipf("no pseudo-console here: %v", err)
	}
	defer s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	s.pty.mu.Lock()
	handle, exited := s.pty.proc, s.pty.exited
	s.pty.mu.Unlock()
	if !exited || handle != 0 {
		t.Fatalf("finished shell retained process handle %v (exited=%v)", handle, exited)
	}
}

// The shell's output reaches the screen, typed lines reach the shell as
// commands, and a resize gets through.
func TestSessionPTYInputOutputResize(t *testing.T) {
	emu := New(40, 6)
	var updates int
	env := []string{"TERM=xterm-256color", "PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")}
	s, err := Start(emu, Config{
		Shell:    os.Getenv("COMSPEC"),
		Args:     []string{"/d", "/q", "/k", "echo hello"},
		Env:      env,
		OnOutput: func() { updates++ },
	})
	if err != nil {
		t.Skipf("no pseudo-console here: %v", err)
	}
	defer s.Close()
	waitFor(t, "hello", func() bool { return screenContains(emu, "hello") })
	if _, err := s.Write([]byte("echo got:world\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "got:world", func() bool { return screenContains(emu, "got:world") })
	// Grow the screen: mode con's report is several lines, which would
	// scroll off a small one.
	if err := s.Resize(100, 30); err != nil {
		t.Fatal(err)
	}
	if c, r := emu.Size(); c != 100 || r != 30 {
		t.Errorf("size = %dx%d, want 100x30", c, r)
	}
	// mode con gives the size the console reports.
	if _, err := s.Write([]byte("mode con\r")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "mode con output", func() bool { return screenContains(emu, "100") && screenContains(emu, "30") })
	if _, err := s.Write([]byte("exit 3\r")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	if updates == 0 {
		t.Error("OnOutput never called")
	}
}

func TestSessionCloseKillsChild(t *testing.T) {
	emu := New(40, 6)
	s, err := Start(emu, Config{
		Shell: os.Getenv("COMSPEC"),
		Args:  []string{"/d", "/q", "/c", "ping -n 60 127.0.0.1 >nul"},
		Env:   []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")},
	})
	if err != nil {
		t.Skipf("no pseudo-console here: %v", err)
	}
	start := time.Now()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Errorf("Close took %v", d)
	}
}

// A program the shell left running keeps the console alive, but not the
// tab: the session ends with its shell.
func TestSessionEndsWithShell(t *testing.T) {
	emu := New(40, 6)
	s, err := Start(emu, Config{
		Shell: os.Getenv("COMSPEC"),
		Args:  []string{"/d", "/q", "/c", "start /b ping -n 60 127.0.0.1 >nul"},
		Env:   []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")},
	})
	if err != nil {
		t.Skipf("no pseudo-console here: %v", err)
	}
	defer s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	if !screenContains(emu, "process exited") {
		t.Error("no exit message")
	}
}

func TestSessionExitStatus(t *testing.T) {
	emu := New(40, 6)
	s, err := Start(emu, Config{
		Shell: os.Getenv("COMSPEC"),
		Args:  []string{"/d", "/q", "/c", "exit 3"},
		Env:   []string{"PATH=" + os.Getenv("PATH"), "SystemRoot=" + os.Getenv("SystemRoot")},
	})
	if err != nil {
		t.Skipf("no pseudo-console here: %v", err)
	}
	defer s.Close()
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("session did not finish")
	}
	waitFor(t, "exit status 3", func() bool { return screenContains(emu, "exit status 3") })
}
