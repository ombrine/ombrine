//go:build !unix

package tui

import (
	"errors"
	"os"
)

// No job control outside Unix (Windows consoles have no Ctrl-Z stop).
var jobSignals []os.Signal

func isStopSignal(os.Signal) bool { return false }

func stopSelf() error { return errors.New("no job control on this system") }
