//go:build !linux && !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

// Otros sistemas (macOS, BSD): panel, MCP y herramientas funcionan;
// la terminal interactiva solo esta implementada en Linux y Windows.
func startPTY(shell shellSpec, cwd string, env []string, cols, rows int) (ptyProc, error) {
	return nil, fmt.Errorf("terminal: no soportada en %s", runtime.GOOS)
}

func setProcessGroup(cmd *exec.Cmd) {}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}

func systemStats() []string { return nil }
