//go:build !linux && !windows

package main

import "fmt"

func binaryName() string { return "thowishell" }

func maybeRunAsService(args []string) (bool, error) { return false, nil }

// En otros SO el instalador de servicio no esta soportado.
func runInstallCommand(args []string) error {
	if _, err := parseInstallArgs(args); err != nil {
		return err
	}
	return fmt.Errorf("--install/--remove solo estan soportados en Linux (systemd, OpenRC, runit, SysV) y Windows (servicio SCM)")
}
