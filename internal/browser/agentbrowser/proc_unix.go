//go:build unix

package agentbrowser

import (
	"os/exec"
	"syscall"
)

func setGroup(c *exec.Cmd) { c.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func killGroup(pid int) { _ = syscall.Kill(-pid, syscall.SIGKILL) }

func killPid(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }
