//go:build windows

package main

import (
	"os/exec"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// detachHelper: proceso desacoplado, sin consola y en grupo nuevo,
// para que el ayudante (dueno del ConPTY) sobreviva a que el proceso
// principal se cierre o se reinicie el servicio. Limite real: si el
// servicio se para con un job object que mata todo el arbol, o la
// maquina se apaga, el ayudante muere y la sesion se restaura desde
// SQLite con historial y shell nueva (ver README).
func detachHelper(cmd *exec.Cmd) {
	const detachedProcess = 0x00000008
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: detachedProcess | windows.CREATE_NEW_PROCESS_GROUP,
	}
}

func ignoreHangup() {}

var (
	procCreateToolhelp32Snapshot = kernel32.NewProc("CreateToolhelp32Snapshot")
	procProcess32FirstW          = kernel32.NewProc("Process32FirstW")
	procProcess32NextW           = kernel32.NewProc("Process32NextW")
)

// processEntry32 es PROCESSENTRY32W de TlHelp32.
type processEntry32 struct {
	Size          uint32
	Usage         uint32
	PID           uint32
	DefaultHeapID uintptr
	ModuleID      uint32
	Threads       uint32
	ParentPID     uint32
	PriClassBase  int32
	Flags         uint32
	ExeFile       [260]uint16
}

// foregroundInfo en Windows: no hay tcgetpgrp; se mira si la shell
// tiene procesos hijos (comando corriendo) con una foto Toolhelp.
// El cwd de la shell no es detectable de forma fiable desde fuera,
// asi que se devuelve vacio y se conserva el ultimo conocido.
func foregroundInfo(proc ptyProc) (proceso string, ocupado bool, cwd string) {
	p, ok := proc.(*conptyProc)
	if !ok {
		return "", false, ""
	}
	const th32csSnapProcess = 0x00000002
	snap, _, _ := procCreateToolhelp32Snapshot.Call(th32csSnapProcess, 0)
	if snap == 0 || snap == ^uintptr(0) {
		return "", false, ""
	}
	defer windows.CloseHandle(windows.Handle(snap))
	var entry processEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	r, _, _ := procProcess32FirstW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	for r != 0 {
		if entry.ParentPID == p.pid && entry.PID != p.pid {
			name := windows.UTF16ToString(entry.ExeFile[:])
			return strings.TrimSuffix(name, ".exe"), true, ""
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		r, _, _ = procProcess32NextW.Call(snap, uintptr(unsafe.Pointer(&entry)))
	}
	return "", false, ""
}
