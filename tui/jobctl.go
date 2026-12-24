package tui

import (
	"fmt"
	"os"

	"browser/internal/i18n"
)

// Job control (Ctrl-Z, kill -TSTP, fg). Raw mode turns Ctrl-Z into a
// key, so the TUI stops itself: it leaves the alternate screen and
// mouse/paste modes, gives the terminal its original (cooked) settings
// back, and stops the process (SIGSTOP; the shell sees a stopped job).
// SIGTSTP from elsewhere does the same. On SIGCONT (fg, or a continue
// after any stop, when the shell may have reset the terminal) raw mode is
// applied again and the screen is entered and repainted.

// SignalError is returned by Run when a signal (interrupt, hangup,
// termination) ended the session: the terminal has been restored; the
// caller should exit with a failure status (128+signal number by
// convention).
type SignalError struct{ Sig os.Signal }

func (e *SignalError) Error() string { return fmt.Sprintf("terminated by %v", e.Sig) }

// suspender is the optional part of a Terminal for job control
// (platform/term.Term).
type suspender interface {
	Suspend() error
}

// stopProcess stops the process until SIGCONT (tests replace it).
var stopProcess = stopSelf

// testJobSignals, when set (tests), feeds job-control signals to a TUI
// running on a fake terminal.
var testJobSignals chan os.Signal

// suspend restores the terminal and stops the process.
func (a *app) suspend() {
	if a.job == nil {
		a.setStatus(i18n.T("tui.jobctl.cannot", "cannot suspend here"), true)
		return
	}
	if a.mode == modeEdit {
		a.endEdit()
	}
	a.imagesLeave()
	a.img.kitty, a.img.shown = nil, false // freed: sent again after fg
	a.scr.Leave()
	if s, ok := a.t.(suspender); ok {
		s.Suspend()
	} else {
		a.t.Restore()
	}
	a.suspended = true
	if err := stopProcess(); err != nil {
		a.resume() // not stopped: carry on
		a.setStatus(i18n.T("tui.jobctl.failed", "cannot suspend: {err}", "err", err.Error()), true)
	}
}

// resume re-applies raw mode and repaints (SIGCONT). It also runs after
// a stop the TUI did not ask for: the shell may have reset the terminal.
func (a *app) resume() {
	a.suspended = false
	a.t.Raw()
	a.scr.Enter()
	a.resize()
}

// jobSignal handles SIGTSTP / SIGCONT.
func (a *app) jobSignal(s os.Signal) {
	if isStopSignal(s) {
		a.suspend()
		return
	}
	a.resume()
}
