//go:build !linux

package telegram

import (
	"fmt"
	"os"
)

// openRegularFile exige archivo regular de como mucho max bytes,
// por fstat tras abrir (en Windows no hay FIFO POSIX que bloquee).
func openRegularFile(path string, max int64) (*os.File, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		f.Close()
		return nil, nil, fmt.Errorf("%s no es un archivo regular", path)
	}
	if info.Size() > max {
		f.Close()
		return nil, nil, fmt.Errorf("archivo de %d bytes: la Bot API admite hasta 50 MiB; usa download_create", info.Size())
	}
	return f, info, nil
}
