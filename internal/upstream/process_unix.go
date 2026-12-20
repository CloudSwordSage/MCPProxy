//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris

package upstream

import (
	"errors"
	"os/exec"
	"syscall"
)

type unixTree struct {
	pgid int
}

func configureProcessTreePlatform(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func newProcessTree(pid int) (processTree, error) {
	return &unixTree{pgid: pid}, nil
}

func (t *unixTree) terminateTree() error {
	return signalGroup(t.pgid, syscall.SIGTERM)
}

func (t *unixTree) forceKill() error {
	return signalGroup(t.pgid, syscall.SIGKILL)
}

func (t *unixTree) close() {}

func signalGroup(pgid int, signal syscall.Signal) error {
	err := syscall.Kill(-pgid, signal)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
