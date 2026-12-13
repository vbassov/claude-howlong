//go:build !windows

package score

import (
	"os/exec"
	"syscall"
)

// detach lets the process outlive its parent (its own session, so a closed terminal does not kill it).
func detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}
