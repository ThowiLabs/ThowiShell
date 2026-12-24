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
	if pid <= 1 {
		return fmt.Errorf("pid invalido: %d (nunca se mata pid<=1 ni el grupo)", pid)
	}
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

// procIdentity: starttime de /proc/<pid>/stat (campo 22) + boot-id.
// Juntos identifican una encarnacion concreta del pid (TS-13).
func procIdentity(pid int) (start, boot string) {
	if pid <= 1 {
		return "", ""
	}
	data, err := readRegularLimited(fmt.Sprintf("/proc/%d/stat", pid), 64<<10)
	if err != nil {
		return "", ""
	}
	i := strings.LastIndex(string(data), ")")
	if i < 0 {
		return "", ""
	}
	fields := strings.Fields(string(data)[i+1:])
	// fields[0]=state (campo 3); starttime=campo 22 -> fields[19].
	if len(fields) < 20 {
		return "", ""
	}
	bootRaw, _ := readRegularLimited("/proc/sys/kernel/random/boot_id", 4096)
	return fields[19], strings.TrimSpace(string(bootRaw))
}

func procIdentityMatches(pid int, start, boot string) bool {
	if pid <= 1 || start == "" {
		return false
	}
	curStart, curBoot := procIdentity(pid)
	if curStart == "" || curStart != start {
		return false
	}
	// boot-id vacio en la fila (plataforma sin el) no invalida si el
	// starttime coincide; si ambos existen deben coincidir.
	return boot == "" || curBoot == "" || boot == curBoot
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	// Zombie = muerto aunque el pid exista (padre que no hizo Wait).
	if data, err := readRegularLimited(fmt.Sprintf("/proc/%d/stat", pid), 64<<10); err == nil {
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
	data, err := readRegularLimited(fmt.Sprintf("/proc/%d/stat", pid), 64<<10)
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
	if sudoPass == "" && !sudoSinPassword(sudo) {
		return nil, fmt.Errorf("sudo pide contrasena: pide un secreto con secret_request y pasa sudo_secret con su nombre")
	}
	args, stdin := sudoArgs(sudo, spec, command, envNames, sudoPass)
	return startCmdBackground(exec.Command(sudo, args...), cwd, env, stdin)
}
