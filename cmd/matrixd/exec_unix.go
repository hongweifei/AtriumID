//go:build unix

package main

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// configureCommand runs the control script in its own process group so a
// timeout also terminates docker CLI children instead of leaving them behind.
func configureCommand(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
