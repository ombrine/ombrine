//go:build unix

package tui

import (
	"os"
	"syscall"
)

// jobSignals are caught for job control (jobctl.go).
var jobSignals = []os.Signal{syscall.SIGTSTP, syscall.SIGCONT}

func isStopSignal(s os.Signal) bool { return s == syscall.SIGTSTP }

// stopSelf stops the process: SIGSTOP cannot be caught, and unlike
// SIGTSTP it also stops a process in an orphaned process group.
func stopSelf() error { return syscall.Kill(os.Getpid(), syscall.SIGSTOP) }
