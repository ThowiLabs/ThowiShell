//go:build linux

package main

import (
	"fmt"
	"os"
	"syscall"
)

// fileIdentity: dev+inode del archivo abierto (TS-14).
func fileIdentity(f *os.File) string {
	info, err := f.Stat()
	if err != nil {
		return ""
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		return fmt.Sprintf("%d:%d", st.Dev, st.Ino)
	}
	return ""
}
