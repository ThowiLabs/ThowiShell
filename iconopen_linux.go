//go:build linux

package main

import (
	"os"
	"syscall"
)

// openIconFile abre el icono sin seguir symlinks (O_NOFOLLOW) y
// sin bloquear en un FIFO (O_NONBLOCK; el tipo se exige despues
// por fstat en loadAppIcon).
func openIconFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
}
