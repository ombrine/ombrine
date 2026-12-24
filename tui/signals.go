//go:build !(js && wasm)

package tui

import (
	"os"
	"syscall"
)

// termSignals end the session cleanly (see Run).
var termSignals = []os.Signal{syscall.SIGTERM, syscall.SIGHUP, syscall.SIGINT, syscall.SIGQUIT}
