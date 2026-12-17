//go:build unix

package proc

import (
	"errors"
	"os/exec"
	"syscall"
)

type group struct{}

func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func startGroup(*exec.Cmd) (group, error) { return group{}, nil }

func (*group) close() {}

func terminate(p *Process) { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGTERM) }

func kill(p *Process) { _ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL) }

func GroupAlive(pgid int) bool { return Alive(-pgid) }

func Alive(pid int) bool {
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
