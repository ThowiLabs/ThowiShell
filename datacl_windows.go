//go:build windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// restrictDataACL (TS-20): en Windows chmod no basta; se quita la
// herencia y se deja solo usuario actual, Administradores y SYSTEM.
// Best-effort: si icacls falla, quedan los permisos existentes.
func restrictDataACL(path string) {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	icacls := filepath.Join(sysRoot, "System32", "icacls.exe")
	user := os.Getenv("USERNAME")
	grants := []string{"/grant:r", "*S-1-5-32-544:F", "*S-1-5-18:F"}
	if user != "" && !strings.ContainsAny(user, " \t") {
		grants = append(grants, user+":F")
	}
	// La cuenta virtual del servicio necesita acceso a data/.
	grants = append(grants, windowsServiceAccount+":M")
	cmd := exec.Command(icacls, append([]string{path, "/inheritance:r"}, grants...)...)
	_ = cmd.Run()
}
