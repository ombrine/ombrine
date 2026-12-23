//go:build !linux

package chromium

import "os/exec"

func setProcAttr(cmd *exec.Cmd) {}

// killTree kills the browser process (child processes follow it on
// their own on these systems; the harness targets Linux lab hosts).
func killTree(cmd *exec.Cmd) {
	if cmd.Process != nil {
		cmd.Process.Kill()
	}
}
