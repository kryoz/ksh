//go:build unix

package tools

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// ownProcessGroup puts the shell in a process group of its own and makes a
// cancelled context take the whole group down: killing the shell alone
// leaves every server, watcher or compiler it started running without a
// master, holding ports and CPU past the turn that asked for them.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
