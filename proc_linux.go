//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// procTreePIDs devuelve la raiz, sus descendientes por ppid y los
// que comparten sesion con ella (la shell de terminal es lider de
// sesion), con los grupos que ocupan. Se captura ANTES de senalar:
// un hijo con setsid propio sigue siendo descendiente por ppid
// mientras su padre viva, asi que el snapshot lo caza aunque haya
// escapado del grupo (TS-23).
func procTreePIDs(root int) (pids []int, grupos map[int]bool) {
	grupos = map[int]bool{}
	type info struct{ ppid, pgrp, session int }
	todos := map[int]info{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []int{root}, map[int]bool{root: true}
	}
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		data, err := readRegularLimited(fmt.Sprintf("/proc/%d/stat", pid), 64<<10)
		if err != nil {
			continue
		}
		i := strings.LastIndex(string(data), ")")
		if i < 0 {
			continue
		}
		fields := strings.Fields(string(data)[i+1:])
		if len(fields) < 4 || fields[0] == "Z" {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		pgrp, _ := strconv.Atoi(fields[2])
		session, _ := strconv.Atoi(fields[3])
		todos[pid] = info{ppid, pgrp, session}
	}
	enArbol := map[int]bool{root: true}
	for cambio := true; cambio; {
		cambio = false
		for pid, in := range todos {
			if !enArbol[pid] && enArbol[in.ppid] {
				enArbol[pid] = true
				cambio = true
			}
		}
	}
	for pid, in := range todos {
		if in.session == root || enArbol[pid] {
			pids = append(pids, pid)
			if in.pgrp > 1 {
				grupos[in.pgrp] = true
			}
		}
	}
	if len(pids) == 0 && pidAlive(root) {
		return []int{root}, map[int]bool{root: true}
	}
	return pids, grupos
}

// killTreeLinux senala todo el arbol capturado (descendientes,
// sesion y grupos), en varias pasadas re-escaneando mientras la
// raiz siga viva, por si algo se relanza o forkea al morir el
// padre. Residuo conocido (TS-23): un demonio que hizo doble fork
// + setsid y ya fue reparentado a init ANTES del primer snapshot
// no aparece ni por ppid ni por sesion y sobrevive; cerrarlo del
// todo exige cgroup v2 delegado o job object, que no siempre hay
// en contenedor/servicio, asi que no se promete.
func killTreeLinux(root int, sig syscall.Signal, pasadas int) {
	if root <= 1 {
		return
	}
	for intento := 0; intento < pasadas; intento++ {
		pids, grupos := procTreePIDs(root)
		if len(pids) == 0 {
			return
		}
		for pgid := range grupos {
			if pgid > 1 {
				_ = syscall.Kill(-pgid, sig)
			}
		}
		for _, pid := range pids {
			if pid > 1 {
				_ = syscall.Kill(pid, sig)
			}
		}
		if sig != syscall.SIGKILL || !pidAlive(root) {
			// Con SIGTERM una pasada basta (el manager espera y
			// fuerza despues); con SIGKILL se repite si la raiz
			// aun vive.
			if sig == syscall.SIGTERM {
				return
			}
			if !pidAlive(root) {
				return
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// killPIDTree mata el arbol completo, no solo el grupo: un hijo
// con setsid escapaba del kill -pid (TS-23). SIGTERM suave o
// SIGKILL con force.
func killPIDTree(pid int, force bool) error {
	if pid <= 1 {
		return fmt.Errorf("pid invalido: %d (nunca se mata pid<=1 ni el grupo)", pid)
	}
	sig := syscall.SIGTERM
	pasadas := 1
	if force {
		sig = syscall.SIGKILL
		pasadas = 4
	}
	killTreeLinux(pid, sig, pasadas)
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
