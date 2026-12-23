//go:build linux

package chromium

import (
	"os/exec"
	"syscall"
)

// setProcAttr puts Chromium in its own process group that dies with us.
func setProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}

// killTree kills Chromium's whole process group (zygotes, renderers).
func killTree(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	pg := cmd.Process.Pid
	syscall.Kill(-pg, syscall.SIGTERM)
	syscall.Kill(-pg, syscall.SIGKILL)
}
