//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

// Constantes ioctl de PTY (asm-generic, iguales en amd64/arm64).
const (
	tiocgptn   = 0x80045430 // TIOCGPTN: numero del esclavo
	tiocsptlck = 0x40045431 // TIOCSPTLCK: desbloquear esclavo
	tiocswinsz = 0x5414     // TIOCSWINSZ: tamano de ventana
)

func ioctl(fd uintptr, req uint, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, uintptr(req), uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

// openPTY abre el par maestro/esclavo de un PTY sin dependencias.
func openPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("terminal: abrir /dev/ptmx: %w", err)
	}
	unlock := 0
	if err := ioctl(master.Fd(), tiocsptlck, unsafe.Pointer(&unlock)); err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("terminal: desbloquear PTY: %w", err)
	}
	var num uint
	if err := ioctl(master.Fd(), tiocgptn, unsafe.Pointer(&num)); err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("terminal: nombre del PTY: %w", err)
	}
	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", num), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("terminal: abrir esclavo PTY: %w", err)
	}
	return master, slave, nil
}

type winsize struct {
	rows, cols, xpix, ypix uint16
}

func setWinsize(f *os.File, cols, rows int) error {
	ws := winsize{rows: uint16(rows), cols: uint16(cols)}
	return ioctl(f.Fd(), tiocswinsz, unsafe.Pointer(&ws))
}

type linuxPTY struct {
	master    *os.File
	cmd       *exec.Cmd
	closeOnce sync.Once
}

func (p *linuxPTY) Read(b []byte) (int, error)  { return p.master.Read(b) }
func (p *linuxPTY) Write(b []byte) (int, error) { return p.master.Write(b) }
func (p *linuxPTY) Resize(cols, rows int) error { return setWinsize(p.master, cols, rows) }
func (p *linuxPTY) Wait() error                 { return p.cmd.Wait() }
func (p *linuxPTY) Pid() int {
	if p.cmd.Process == nil {
		return 0
	}
	return p.cmd.Process.Pid
}
func (p *linuxPTY) finish() {}

func (p *linuxPTY) Kill() error {
	if p.cmd.Process == nil {
		return nil
	}
	// Arbol completo, no solo el grupo de la shell: con control de
	// trabajos cada comando corre en su propio grupo (tcsetpgrp) y
	// matar -pid de la shell dejaba vivo el trabajo en primer plano
	// (ej. llama-server de un atajo seguia ocupando su puerto).
	// Se mata todo lo que comparta sesion con la shell (es lider de
	// sesion, Setsid) mas sus descendientes por ppid, en varias
	// pasadas por si algo se relanza al morir el padre.
	shellPID := p.cmd.Process.Pid
	for intento := 0; intento < 4; intento++ {
		pids, grupos := sessionTreePIDs(shellPID)
		if len(pids) == 0 {
			break
		}
		for pgid := range grupos {
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
		for _, pid := range pids {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if pidAlive(shellPID) {
		return p.cmd.Process.Kill()
	}
	return nil
}

// sessionTreePIDs devuelve los pid de la sesion de la shell y sus
// descendientes, con los grupos de procesos que ocupan.
func sessionTreePIDs(shellPID int) (pids []int, grupos map[int]bool) {
	grupos = map[int]bool{}
	type info struct{ ppid, pgrp, session int }
	todos := map[int]info{}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return []int{shellPID}, map[int]bool{shellPID: true}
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
		// Tras comm: state ppid pgrp session ...
		fields := strings.Fields(string(data)[i+1:])
		if len(fields) < 4 || fields[0] == "Z" {
			continue
		}
		ppid, _ := strconv.Atoi(fields[1])
		pgrp, _ := strconv.Atoi(fields[2])
		session, _ := strconv.Atoi(fields[3])
		todos[pid] = info{ppid, pgrp, session}
	}
	// Descendientes por ppid desde la shell.
	enArbol := map[int]bool{shellPID: true}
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
		if in.session == shellPID || enArbol[pid] {
			pids = append(pids, pid)
			if in.pgrp > 0 {
				grupos[in.pgrp] = true
			}
		}
	}
	return pids, grupos
}

func (p *linuxPTY) Close() error {
	var err error
	p.closeOnce.Do(func() { err = p.master.Close() })
	return err
}

// startPTY arranca la shell interactiva sobre un PTY: sesion nueva
// con el esclavo como terminal de control, para Ctrl+C, trabajos en
// segundo plano y programas interactivos.
func startPTY(shell shellSpec, cwd string, env []string, cols, rows int) (ptyProc, error) {
	master, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	_ = setWinsize(master, cols, rows)
	cmd := exec.Command(shell.Path, shell.interactiveArgs()...)
	cmd.Dir = cwd
	cmd.Env = mergeEnv(env, []string{"SHELL=" + shell.Path})
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		master.Close()
		slave.Close()
		return nil, err
	}
	slave.Close()
	return &linuxPTY{master: master, cmd: cmd}, nil
}

// setProcessGroup: grupo propio para poder matar el arbol entero al
// vencer el timeout de la herramienta shell.
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}

func procValue(file, key string) string {
	data, err := readRegularLimited(file, 1<<20)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, key) {
			return strings.TrimSpace(strings.TrimPrefix(line, key))
		}
	}
	return ""
}

// systemStats: RAM, uptime y disco raiz desde /proc y statfs. En
// contenedor, ram_total es el limite cgroup si es menor que el host.
func systemStats() []string {
	var lines []string
	lim := linuxCgroupLimits()
	if lim.memLimit > 0 {
		lines = append(lines,
			fmt.Sprintf("ram_total_gb: %.1f", float64(lim.memLimit)/1e9),
			fmt.Sprintf("ram_usada_gb: %.1f", float64(lim.memUsed)/1e9))
	} else {
		if v := procValue("/proc/meminfo", "MemTotal:"); v != "" {
			lines = append(lines, "ram_total: "+v)
		}
		if v := procValue("/proc/meminfo", "MemAvailable:"); v != "" {
			lines = append(lines, "ram_disponible: "+v)
		}
	}
	if data, err := readRegularLimited("/proc/uptime", 4096); err == nil {
		if fields := strings.Fields(string(data)); len(fields) > 0 {
			if secs, err := strconv.ParseFloat(fields[0], 64); err == nil {
				lines = append(lines, "uptime: "+(time.Duration(secs)*time.Second).Round(time.Minute).String())
			}
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		total := st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		lines = append(lines,
			fmt.Sprintf("disco_raiz_total_gb: %.1f", float64(total)/1e9),
			fmt.Sprintf("disco_raiz_libre_gb: %.1f", float64(free)/1e9))
	}
	return lines
}
