//go:build !windows && !(darwin || dragonfly || freebsd || linux || netbsd || openbsd || solaris)

package upstream

import (
	"os"
	"os/exec"
)

type fallbackTree struct {
	pid int
}

func configureProcessTreePlatform(cmd *exec.Cmd) {}

func newProcessTree(pid int) (processTree, error) {
	return &fallbackTree{pid: pid}, nil
}

func (t *fallbackTree) terminateTree() error { return t.forceKill() }

func (t *fallbackTree) forceKill() error {
	proc, err := os.FindProcess(t.pid)
	if err != nil {
		return err
	}
	return proc.Kill()
}

func (t *fallbackTree) close() {}
