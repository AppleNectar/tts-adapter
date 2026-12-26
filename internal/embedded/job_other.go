//go:build !windows

package embedded

import "os/exec"

type procGuard struct {
	cmd *exec.Cmd
}

func configureHiddenCommand(_ *exec.Cmd) {}

func attachProcessGuard(cmd *exec.Cmd) (*procGuard, error) {
	return &procGuard{cmd: cmd}, nil
}

func (g *procGuard) Terminate() {
	if g != nil && g.cmd != nil && g.cmd.Process != nil {
		_ = g.cmd.Process.Kill()
	}
}

func (g *procGuard) Close() {}
