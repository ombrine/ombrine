//go:build !js

package main

import (
	"os"
	"syscall"
)

// quitSignals end a run cleanly (closeOnSignal): the profile is flushed
// and closed first.
var quitSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
