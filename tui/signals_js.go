//go:build js && wasm

package tui

import (
	"os"
	"syscall"
)

// termSignals: js/wasm has no SIGHUP.
var termSignals = []os.Signal{syscall.SIGTERM, syscall.SIGINT, syscall.SIGQUIT}
