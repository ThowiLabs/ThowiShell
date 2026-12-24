package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
)

// Lecturas de archivo acotadas (TS-16): solo archivos regulares,
// con tope comprobado por fstat y LimitReader. Un FIFO/dispositivo
// no bloquea ni agota RAM: en Linux se abre O_NONBLOCK y se rechaza
// por tipo antes de leer un byte.

// openRegular abre path y exige archivo regular de como mucho max
// bytes (max<0 = sin tope de tamano, sigue exigiendo regular).
func openRegular(path string, max int64) (*os.File, os.FileInfo, error) {
	f, err := openNonBlock(path)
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
	if max >= 0 && info.Size() > max {
		f.Close()
		return nil, nil, fmt.Errorf("%s supera el limite de %d bytes", path, max)
	}
	return f, info, nil
}

// readRegularLimited lee un archivo regular entero con tope.
func readRegularLimited(path string, max int64) ([]byte, error) {
	f, _, err := openRegular(path, max)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s supera el limite de %d bytes", path, max)
	}
	return data, nil
}

// hashFileContent: sha256 en streaming de un archivo ya abierto,
// exigiendo regular y tope; deja el offset al principio.
func hashOpenedFile(f *os.File, max int64) (string, int64, error) {
	info, err := f.Stat()
	if err != nil {
		return "", 0, err
	}
	if !info.Mode().IsRegular() {
		return "", 0, fmt.Errorf("no es un archivo regular")
	}
	if max >= 0 && info.Size() > max {
		return "", 0, fmt.Errorf("supera el limite de %d bytes", max)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, max+1))
	if err != nil {
		return "", 0, err
	}
	if max >= 0 && n > max {
		return "", 0, fmt.Errorf("supera el limite de %d bytes", max)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// writeFileNoFollow escribe sin seguir un symlink en el destino:
// si el destino es symlink se rechaza (instalador root, TS-21).
func writeFileNoFollow(path string, data []byte, mode os.FileMode) error {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s es un symlink: rechazado", path)
	}
	f, err := openWriteNoFollow(path, mode)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// ensureDirNoSymlink crea el directorio si falta y rechaza que el
// propio directorio (o su ultimo componente) sea un symlink.
func ensureDirNoSymlink(path string, mode os.FileMode) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s es un symlink: rechazado", path)
		}
		if !info.IsDir() {
			return fmt.Errorf("%s no es un directorio", path)
		}
		return nil
	}
	return os.MkdirAll(path, mode)
}

// readRegularCapped lee como mucho max bytes de un archivo regular
// (sin error si es mas grande: devuelve el prefijo).
func readRegularCapped(path string, max int64) []byte {
	f, _, err := openRegular(path, -1)
	if err != nil {
		return nil
	}
	defer f.Close()
	data, _ := io.ReadAll(io.LimitReader(f, max))
	return data
}
