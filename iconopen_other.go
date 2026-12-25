//go:build !linux

package main

import (
	"fmt"
	"os"
)

// openIconFile en Windows/otros: sin O_NOFOLLOW, se rechaza el
// symlink por Lstat justo antes de abrir (la ruta la pone el
// dueno en APP_ICON; la ventana de carrera es minima) y el tipo
// regular se exige despues por fstat en loadAppIcon.
func openIconFile(path string) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("es un symlink: rechazado")
	}
	return os.Open(path)
}
