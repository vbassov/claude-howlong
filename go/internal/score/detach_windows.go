//go:build windows

package score

import (
	"os/exec"
	"syscall"
)

// detach lets the process outlive its parent and keeps it from opening a console window.
func detach(cmd *exec.Cmd) {
	const detachedProcess, newProcessGroup, noWindow = 0x00000008, 0x00000200, 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | newProcessGroup | noWindow, HideWindow: true}
}
