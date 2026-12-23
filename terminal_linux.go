//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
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

// sysprocAttr: sesion nueva con el esclavo como terminal de control,
// para Ctrl+C, trabajos en segundo plano y programas interactivos.
func sysprocAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
}
