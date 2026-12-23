//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
)

// killPIDTree mata el grupo de procesos (el proceso arranco con
// Setpgid, su pid es el grupo): SIGTERM suave o SIGKILL con force.
func killPIDTree(pid int, force bool) error {
	sig := syscall.SIGTERM
	if force {
		sig = syscall.SIGKILL
	}
	if err := syscall.Kill(-pid, sig); err != nil {
		if err := syscall.Kill(pid, sig); err != nil {
			if err == syscall.ESRCH {
				return nil
			}
			return err
		}
	}
	return nil
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// Zombie = muerto aunque el pid exista (padre que no hizo Wait).
	if data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		if i := strings.LastIndex(string(data), ")"); i >= 0 {
			fields := strings.Fields(string(data)[i+1:])
			if len(fields) > 0 && fields[0] == "Z" {
				return false
			}
		}
		return true
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

// procUsage: segundos de CPU acumulados (utime+stime) y RAM residente.
func procUsage(pid int) (cpuSecs float64, ramBytes uint64, ok bool) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, 0, false
	}
	i := strings.LastIndex(string(data), ")")
	if i < 0 {
		return 0, 0, false
	}
	fields := strings.Fields(string(data)[i+1:])
	// fields[0]=state (campo 3); utime=campo14 -> fields[11],
	// stime=campo15 -> fields[12], rss=campo24 -> fields[21] (paginas).
	if len(fields) < 22 {
		return 0, 0, false
	}
	utime, _ := strconv.ParseFloat(fields[11], 64)
	stime, _ := strconv.ParseFloat(fields[12], 64)
	rss, _ := strconv.ParseInt(fields[21], 10, 64)
	const userHZ = 100.0
	return (utime + stime) / userHZ, uint64(rss) * uint64(os.Getpagesize()), true
}

// platformElevatedStart: root directo; si no, sudo en segundo plano
// (misma via que shell elevated, sin esperar a que termine).
func platformElevatedStart(spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) (*bgHandle, error) {
	if os.Geteuid() == 0 {
		return startCmdBackground(exec.Command(spec.Path, spec.oneShotArgs(command)...), cwd, env, "")
	}
	sudo := sudoPath()
	if sudo == "" {
		return nil, fmt.Errorf("no se puede elevar: el proceso no es root y no hay sudo en esta maquina")
	}
	args := []string{}
	if len(envNames) > 0 {
		args = append(args, "--preserve-env="+strings.Join(envNames, ","))
	}
	stdin := ""
	if sudoPass != "" {
		args = append(args, "-S", "-p", "")
		stdin = sudoPass + "\n"
	} else {
		if !sudoSinPassword(sudo) {
			return nil, fmt.Errorf("sudo pide contrasena: pide un secreto con secret_request y pasa sudo_secret con su nombre")
		}
		args = append(args, "-n")
	}
	args = append(args, "--", spec.Path)
	args = append(args, spec.oneShotArgs(command)...)
	return startCmdBackground(exec.Command(sudo, args...), cwd, env, stdin)
}
