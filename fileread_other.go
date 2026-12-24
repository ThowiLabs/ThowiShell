//go:build !linux

package main

import "os"

// Sin FIFO POSIX que bloquee al abrir (Windows) o con la misma
// comprobacion de regular por fstat tras abrir.
func openNonBlock(path string) (*os.File, error) { return os.Open(path) }

func openWriteNoFollow(path string, mode os.FileMode) (*os.File, error) {
	// La comprobacion Lstat de writeFileNoFollow va antes; aqui se
	// repite justo antes de abrir para acotar la ventana.
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, &os.PathError{Op: "open", Path: path, Err: os.ErrInvalid}
	}
	return os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode)
}
