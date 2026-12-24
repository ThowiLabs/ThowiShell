//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// defaultTermCwd: carpeta inicial de terminales nuevas. Como servicio
// LocalSystem el perfil propio es systemprofile, inutil para trabajar:
// se busca el perfil del usuario interactivo de la consola, y si no
// hay sesion, Public y por ultimo la raiz del disco del sistema.
func defaultTermCwd() string {
	if p := perfilInteractivo(); esDir(p) {
		return p
	}
	if p := os.Getenv("USERPROFILE"); esDir(p) && !esSystemProfile(p) {
		return p
	}
	if p := os.Getenv("PUBLIC"); esDir(p) {
		return p
	}
	if esDir(`C:\Users\Public`) {
		return `C:\Users\Public`
	}
	if d := os.Getenv("SystemDrive"); d != "" && esDir(d+`\`) {
		return d + `\`
	}
	return `C:\`
}

func esDir(p string) bool {
	if p == "" {
		return false
	}
	st, err := os.Stat(p)
	return err == nil && st.IsDir()
}

func esSystemProfile(p string) bool {
	return strings.EqualFold(filepath.Base(filepath.Clean(p)), "systemprofile")
}

var (
	kernel32cwd = windows.NewLazySystemDLL("kernel32.dll")
	wtsapi32    = windows.NewLazySystemDLL("wtsapi32.dll")
	userenv     = windows.NewLazySystemDLL("userenv.dll")

	procWTSGetActiveConsoleSessionId = kernel32cwd.NewProc("WTSGetActiveConsoleSessionId")
	procWTSQueryUserToken            = wtsapi32.NewProc("WTSQueryUserToken")
	procGetUserProfileDirectoryW     = userenv.NewProc("GetUserProfileDirectoryW")
)

// perfilInteractivo devuelve C:\Users\<usuario> de la sesion de
// consola activa. WTSQueryUserToken exige SYSTEM, que es justo como
// corre el servicio; fuera de el devuelve "" y manda el respaldo.
func perfilInteractivo() string {
	sesion, _, _ := procWTSGetActiveConsoleSessionId.Call()
	if sesion == 0xFFFFFFFF {
		return ""
	}
	var token windows.Token
	r, _, _ := procWTSQueryUserToken.Call(sesion, uintptr(unsafe.Pointer(&token)))
	if r == 0 || token == 0 {
		return ""
	}
	defer token.Close()
	buf := make([]uint16, 512)
	size := uint32(len(buf))
	r, _, _ = procGetUserProfileDirectoryW.Call(uintptr(token),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)))
	if r == 0 {
		return ""
	}
	p := syscall.UTF16ToString(buf)
	if esSystemProfile(p) {
		return ""
	}
	return p
}
