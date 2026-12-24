package tui

import (
	"io"
	"strings"
	"sync"
	"time"

	"browser/engine"
)

// Text mode has no console page (the GUI's about:inspect): with
// Config.ConsoleLog set, the pages' console errors and warnings are
// appended to it instead, one sanitized line each (engine.TerminalSafe:
// no escape sequences reach a terminal that shows the file), at most
// consoleLogMax bytes per run so a page logging in a loop cannot fill the
// disk.

const (
	consoleLogMax     = 16 << 20 // bytes written per run
	consoleLogLineMax = 8 << 10  // bytes of one message
)

// consoleLogger returns the engine's OnConsole callback for w (nil: the
// messages are dropped).
func consoleLogger(w io.Writer) func(level, msg string) {
	if w == nil {
		return func(level, msg string) {}
	}
	var mu sync.Mutex
	written := 0
	return func(level, msg string) {
		if level != "error" && level != "warn" && level != "warning" {
			return
		}
		if len(msg) > consoleLogLineMax {
			msg = msg[:consoleLogLineMax] + "…"
		}
		msg = strings.ReplaceAll(engine.TerminalSafe(msg), "\n", "\n    ")
		line := time.Now().Format("2006-01-02 15:04:05.000") + " console." + level + ": " + msg + "\n"
		mu.Lock()
		defer mu.Unlock()
		if written >= consoleLogMax {
			return
		}
		if written+len(line) > consoleLogMax {
			line, written = "(console log limit reached: later messages are dropped)\n", consoleLogMax
		}
		n, _ := io.WriteString(w, line)
		written += n
	}
}
