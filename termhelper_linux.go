//go:build linux

package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// detachHelper: sesion nueva para que el ayudante no muera con el
// principal (ni con su terminal de control al reiniciar el servicio).
// Con systemd hace falta ademas KillMode=process en la unidad, o el
// cgroup se lleva al ayudante al parar el servicio.
func detachHelper(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func ignoreHangup() {
	signal.Ignore(syscall.SIGHUP)
}

const tiocgpgrp = 0x540F // TIOCGPGRP: grupo en primer plano del PTY

// foregroundInfo: proceso en primer plano del PTY (tcgetpgrp sobre el
// maestro) y cwd de la shell desde /proc. Ocupado = el primer plano
// no es la propia shell (hay un comando corriendo).
func foregroundInfo(proc ptyProc) (proceso string, ocupado bool, cwd string) {
	p, ok := proc.(*linuxPTY)
	if !ok || p.cmd.Process == nil {
		return "", false, ""
	}
	shellPID := p.cmd.Process.Pid
	if link, err := os.Readlink(fmt.Sprintf("/proc/%d/cwd", shellPID)); err == nil {
		cwd = link
	}
	var pgid int32
	if err := ioctl(p.master.Fd(), tiocgpgrp, unsafe.Pointer(&pgid)); err != nil || pgid <= 0 {
		return "", false, cwd
	}
	if int(pgid) == shellPID {
		return shellName(shellPID), false, cwd
	}
	return shellName(int(pgid)), true, cwd
}

func shellName(pid int) string {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil {
		return "proceso " + strconv.Itoa(pid)
	}
	return strings.TrimSpace(string(data))
}
