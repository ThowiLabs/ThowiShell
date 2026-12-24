//go:build !windows

package main

import "os"

// defaultTermCwd: carpeta inicial de terminales nuevas, el home del
// usuario (root en el host) y "/" como ultimo respaldo.
func defaultTermCwd() string {
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		if st, err := os.Stat(h); err == nil && st.IsDir() {
			return h
		}
	}
	if h := os.Getenv("HOME"); h != "" {
		if st, err := os.Stat(h); err == nil && st.IsDir() {
			return h
		}
	}
	return "/"
}
