//go:build unix

package webserve

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup runs cmd in its own process group and makes cancellation
// kill the whole group, so `agent` inside agent-box's bwrap sandbox goes too.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
