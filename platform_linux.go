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
	// Arbol completo (descendientes por ppid + sesion + grupos,
	// varias pasadas): con control de trabajos cada comando corre
	// en su propio grupo y un setsid escapaba del grupo de la
	// shell (TS-23). Residuo: demonio ya reparentado a init antes
	// del snapshot; ver killTreeLinux.
	shellPID := p.cmd.Process.Pid
	killTreeLinux(shellPID, syscall.SIGKILL, 4)
	if pidAlive(shellPID) {
		return p.cmd.Process.Kill()
	}
	return nil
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
	// Timeout de shell: arbol completo, no solo el grupo (TS-23).
	killTreeLinux(cmd.Process.Pid, syscall.SIGKILL, 4)
	if pidAlive(cmd.Process.Pid) {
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
