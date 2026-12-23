//go:build !linux && !windows

package main

import (
	"fmt"
	"os/exec"
	"runtime"
)

func killPIDTree(pid int, force bool) error {
	proc, err := exec.LookPath("kill")
	_ = proc
	if err != nil {
		return err
	}
	sig := "-TERM"
	if force {
		sig = "-KILL"
	}
	return exec.Command("kill", sig, fmt.Sprint(pid)).Run()
}

func pidAlive(pid int) bool {
	return pid > 0 && exec.Command("kill", "-0", fmt.Sprint(pid)).Run() == nil
}

func procUsage(pid int) (float64, uint64, bool) { return 0, 0, false }

func platformElevatedStart(spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) (*bgHandle, error) {
	return nil, fmt.Errorf("no se puede elevar: no implementado en %s", runtime.GOOS)
}
