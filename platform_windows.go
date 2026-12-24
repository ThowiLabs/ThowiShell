//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Terminal en Windows con ConPTY real (Windows 10 1809+ / Server
// 2019+), sin CGO y sin dependencias nuevas: x/sys/windows ya trae
// CreatePseudoConsole, ResizePseudoConsole y la lista de atributos.

type conptyProc struct {
	hpc   windows.Handle
	inW   *os.File // entrada hacia la shell
	outR  *os.File // salida de la shell
	proc  windows.Handle
	pid   uint32
	once  sync.Once
	werr  error
	close sync.Once
}

func (p *conptyProc) Read(b []byte) (int, error)  { return p.outR.Read(b) }
func (p *conptyProc) Write(b []byte) (int, error) { return p.inW.Write(b) }

func (p *conptyProc) Resize(cols, rows int) error {
	cols, rows = clampConPTYSize(cols, rows)
	return windows.ResizePseudoConsole(p.hpc, windows.Coord{X: int16(cols), Y: int16(rows)})
}

// clampConPTYSize deja el tamano en el rango que acepta ConPTY
// (COORD es int16: un cols enorme desbordaria a negativo).
func clampConPTYSize(cols, rows int) (int, int) {
	if cols < 1 {
		cols = 1
	}
	if rows < 1 {
		rows = 1
	}
	if cols > 32767 {
		cols = 32767
	}
	if rows > 32767 {
		rows = 32767
	}
	return cols, rows
}

func (p *conptyProc) Pid() int { return int(p.pid) }

func (p *conptyProc) Wait() error {
	p.once.Do(func() {
		_, _ = windows.WaitForSingleObject(p.proc, windows.INFINITE)
		var code uint32
		if err := windows.GetExitCodeProcess(p.proc, &code); err == nil && code != 0 {
			p.werr = fmt.Errorf("exit status %d", code)
		}
		_ = windows.CloseHandle(p.proc)
	})
	return p.werr
}

// finish: al morir la shell la lectura del pipe puede quedarse
// bloqueada hasta cerrar el ConPTY. Se da un margen corto para que
// el lector drene la salida final antes de cerrar.
func (p *conptyProc) finish() {
	time.Sleep(100 * time.Millisecond)
	_ = p.Close()
}

func (p *conptyProc) Kill() error {
	// Arbol completo: la shell puede tener hijos (programas en la
	// terminal). taskkill /T mata por arbol ppid; residuo TS-23:
	// un hijo que rompa el arbol (breakaway/reparentado) antes del
	// kill puede sobrevivir sin job object asignado al arrancar.
	cmd := exec.Command(system32Path("taskkill.exe"), "/PID", strconv.Itoa(int(p.pid)), "/T", "/F")
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := cmd.Run(); err != nil {
		return windows.TerminateProcess(p.proc, 1)
	}
	return nil
}

func (p *conptyProc) Close() error {
	p.close.Do(func() {
		_ = p.inW.Close()
		_ = p.outR.Close()
		windows.ClosePseudoConsole(p.hpc)
	})
	return nil
}

// startPTY crea el ConPTY y arranca la shell pegada a el.
func startPTY(shell shellSpec, cwd string, env []string, cols, rows int) (ptyProc, error) {
	cols, rows = clampConPTYSize(cols, rows)
	var inR, inW, outR, outW windows.Handle
	if err := windows.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return nil, fmt.Errorf("terminal: pipe de entrada: %w", err)
	}
	if err := windows.CreatePipe(&outR, &outW, nil, 0); err != nil {
		windows.CloseHandle(inR)
		windows.CloseHandle(inW)
		return nil, fmt.Errorf("terminal: pipe de salida: %w", err)
	}
	var hpc windows.Handle
	err := windows.CreatePseudoConsole(
		windows.Coord{X: int16(cols), Y: int16(rows)}, inR, outW, 0, &hpc)
	// Los extremos del ConPTY ya no hacen falta en este proceso.
	windows.CloseHandle(inR)
	windows.CloseHandle(outW)
	if err != nil {
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, fmt.Errorf("terminal: ConPTY no disponible (requiere Windows 10 1809+): %w", err)
	}
	attrs, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	defer attrs.Delete()
	// El valor del atributo es el HPCON en si, no un puntero a el:
	// se reinterpretan sus bits como Pointer sin convertir el handle.
	hpcValue := *(*unsafe.Pointer)(unsafe.Pointer(&hpc))
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE,
		hpcValue, unsafe.Sizeof(hpc)); err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	si := &windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(*si))
	// Clave: sin STARTF_USESTDHANDLES, CreateProcess clona en la
	// shell los handles estandar del ayudante cuando no son de
	// consola (stdin = NUL, stdout/stderr = archivo de log), y esos
	// ganan al pseudoconsola: la shell lee EOF al instante y sale
	// sin imprimir nada en la terminal («sesion terminada» siempre).
	// Con el flag y los handles a nulo, la inicializacion de consola
	// enlaza el ConPTY como entrada/salida, como hace Windows
	// Terminal.
	si.Flags = windows.STARTF_USESTDHANDLES
	si.StdInput = 0
	si.StdOutput = 0
	si.StdErr = 0

	argv := append([]string{shell.Path}, shell.interactiveArgs()...)
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = syscall.EscapeArg(a)
	}
	cmdLine, err := windows.UTF16PtrFromString(strings.Join(quoted, " "))
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, err
	}
	// Bloque de entorno UTF-16: K=V\0K=V\0\0. Windows exige el
	// bloque ordenado alfabeticamente por nombre.
	var block []uint16
	for _, kv := range sortEnv(env) {
		u, err := windows.UTF16FromString(kv)
		if err != nil {
			continue
		}
		block = append(block, u...) // UTF16FromString ya trae el \0
	}
	block = append(block, 0)
	var cwdPtr *uint16
	if cwd != "" {
		if _, err := os.Stat(cwd); err == nil {
			cwdPtr, _ = windows.UTF16PtrFromString(cwd)
		}
	}
	var pi windows.ProcessInformation
	err = windows.CreateProcess(nil, cmdLine, nil, nil, false,
		windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT,
		&block[0], cwdPtr, &si.StartupInfo, &pi)
	if err != nil {
		windows.ClosePseudoConsole(hpc)
		windows.CloseHandle(inW)
		windows.CloseHandle(outR)
		return nil, fmt.Errorf("terminal: arrancar %s en %q: %w", shell.Path, cwd, err)
	}
	_ = windows.CloseHandle(pi.Thread)
	return &conptyProc{
		hpc:  hpc,
		inW:  os.NewFile(uintptr(inW), "conpty-in"),
		outR: os.NewFile(uintptr(outR), "conpty-out"),
		proc: pi.Process,
		pid:  pi.ProcessId,
	}, nil
}

// setProcessGroup: grupo nuevo y sin ventana de consola propia para
// la herramienta shell (PowerShell/cmd no deben abrir ventana).
func setProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

func killProcessTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	kill := exec.Command(system32Path("taskkill.exe"), "/PID", strconv.Itoa(cmd.Process.Pid), "/T", "/F")
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := kill.Run(); err != nil {
		return cmd.Process.Kill()
	}
	return nil
}

var (
	kernel32           = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemory   = kernel32.NewProc("GlobalMemoryStatusEx")
	procGetTickCount64 = kernel32.NewProc("GetTickCount64")
)

type memoryStatusEx struct {
	Length               uint32
	MemoryLoad           uint32
	TotalPhys            uint64
	AvailPhys            uint64
	TotalPageFile        uint64
	AvailPageFile        uint64
	TotalVirtual         uint64
	AvailVirtual         uint64
	AvailExtendedVirtual uint64
}

// systemStats: RAM (GlobalMemoryStatusEx), uptime (GetTickCount64) y
// disco de la unidad del sistema (GetDiskFreeSpaceEx). Sin wmic ni
// PowerShell: APIs directas.
func systemStats() []string {
	var lines []string
	ms := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := procGlobalMemory.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		lines = append(lines,
			fmt.Sprintf("ram_total_gb: %.1f", float64(ms.TotalPhys)/1e9),
			fmt.Sprintf("ram_disponible_gb: %.1f", float64(ms.AvailPhys)/1e9))
	}
	if r, _, _ := procGetTickCount64.Call(); r != 0 {
		lines = append(lines, "uptime: "+(time.Duration(r)*time.Millisecond).Round(time.Minute).String())
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	if dir, err := windows.UTF16PtrFromString(drive + `\`); err == nil {
		var freeAvail, total, free uint64
		if err := windows.GetDiskFreeSpaceEx(dir, &freeAvail, &total, &free); err == nil {
			lines = append(lines,
				fmt.Sprintf("disco_sistema_total_gb: %.1f", float64(total)/1e9),
				fmt.Sprintf("disco_sistema_libre_gb: %.1f", float64(freeAvail)/1e9))
		}
	}
	return lines
}
