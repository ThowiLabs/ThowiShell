//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// killPIDTree: taskkill /T (arbol completo); /F solo con force.
func killPIDTree(pid int, force bool) error {
	args := []string{"/PID", strconv.Itoa(pid), "/T"}
	if force {
		args = append(args, "/F")
	}
	kill := exec.Command("taskkill", args...)
	kill.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if err := kill.Run(); err != nil {
		if !pidAlive(pid) {
			return nil
		}
		if force {
			return err
		}
		// Sin /F taskkill manda WM_CLOSE: una consola puede ignorarlo.
		// El manager espera y reintenta con force.
		return nil
	}
	return nil
}

func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return false
	}
	defer windows.CloseHandle(h)
	var code uint32
	if err := windows.GetExitCodeProcess(h, &code); err != nil {
		return false
	}
	return code == 259 // STILL_ACTIVE
}

type processMemoryCounters struct {
	Cb                         uint32
	PageFaultCount             uint32
	PeakWorkingSetSize         uintptr
	WorkingSetSize             uintptr
	QuotaPeakPagedPoolUsage    uintptr
	QuotaPagedPoolUsage        uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage     uintptr
	PagefileUsage              uintptr
	PeakPagefileUsage          uintptr
}

var procGetProcessMemoryInfo = windows.NewLazySystemDLL("psapi.dll").NewProc("GetProcessMemoryInfo")

// procUsage: segundos de CPU (kernel+usuario) y working set.
func procUsage(pid int) (cpuSecs float64, ramBytes uint64, ok bool) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return 0, 0, false
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return 0, 0, false
	}
	cpuSecs = float64(kernel.Nanoseconds()+user.Nanoseconds()) / 1e9
	var pmc processMemoryCounters
	pmc.Cb = uint32(unsafe.Sizeof(pmc))
	if r, _, _ := procGetProcessMemoryInfo.Call(uintptr(h), uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.Cb)); r != 0 {
		ramBytes = uint64(pmc.WorkingSetSize)
	}
	return cpuSecs, ramBytes, true
}

// platformElevatedStart: administrador directo; si no, UAC con un
// wrapper que arranca el hijo elevado, redirige su salida a archivos
// (entre niveles de integridad no hay pipe) y espera su fin. El
// manager lee los archivos como si fueran el pipe de salida.
func platformElevatedStart(spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) (*bgHandle, error) {
	if esAdmin() {
		return startCmdBackground(exec.Command(spec.Path, spec.oneShotArgs(command)...), cwd, env, "")
	}
	dir, err := os.MkdirTemp("", "thowishell-proceso-")
	if err != nil {
		return nil, err
	}
	outFile := filepath.Join(dir, "salida.txt")
	errFile := filepath.Join(dir, "error.txt")
	pidFile := filepath.Join(dir, "pid.txt")

	var childPath string
	var childArgs []string
	if spec.base() == "cmd" {
		script := filepath.Join(dir, "run.cmd")
		if err := os.WriteFile(script, []byte("@echo off\r\n"+command+"\r\n"), 0o600); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		childPath, childArgs = spec.Path, []string{"/C", script}
	} else {
		script := filepath.Join(dir, "run.ps1")
		if err := os.WriteFile(script, []byte(command+"\r\n"), 0o600); err != nil {
			os.RemoveAll(dir)
			return nil, err
		}
		childPath = spec.Path
		if spec.base() != "powershell" && spec.base() != "pwsh" {
			childPath = "powershell.exe"
		}
		childArgs = []string{"-NoLogo", "-NoProfile", "-ExecutionPolicy", "Bypass", "-File", script}
	}
	quoted := make([]string, len(childArgs))
	for i, a := range childArgs {
		quoted[i] = psQuote(a)
	}
	workDir := ""
	if cwd != "" {
		workDir = " -WorkingDirectory " + psQuote(cwd)
	}
	wrapper := fmt.Sprintf(`try {
$p = Start-Process -FilePath %s -ArgumentList @(%s) -Verb RunAs -PassThru -RedirectStandardOutput %s -RedirectStandardError %s%s
Set-Content -Path %s -Value $p.Id
$p.WaitForExit()
exit $p.ExitCode
} catch {
[Console]::Error.WriteLine($_.Exception.Message)
exit 1223
}`, psQuote(childPath), strings.Join(quoted, ","), psQuote(outFile), psQuote(errFile), workDir, psQuote(pidFile))

	powershell := "powershell.exe"
	if spec.base() == "powershell" || spec.base() == "pwsh" {
		powershell = spec.Path
	}
	cmd := exec.Command(powershell, "-NoLogo", "-NoProfile", "-Command", wrapper)
	setProcessGroup(cmd)
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	var wrapBuf strings.Builder
	cmd.Stdout, cmd.Stderr = &wrapBuf, &wrapBuf
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	// Espera breve a que el UAC se acepte y exista el pid elevado.
	childPID := 0
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				childPID = pid
				break
			}
		}
		if !pidAlive(cmd.Process.Pid) {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if childPID == 0 {
		_ = cmd.Wait()
		os.RemoveAll(dir)
		msg := strings.TrimSpace(wrapBuf.String())
		return nil, fmt.Errorf("elevacion cancelada o no disponible (UAC): %s. Acepta el aviso UAC en el escritorio o ejecuta thowishell.exe como administrador", msg)
	}
	reader := &tailFilesReader{files: []string{outFile, errFile}, done: make(chan struct{})}
	return &bgHandle{
		pid:    childPID,
		output: reader,
		wait: func() int {
			err := cmd.Wait()
			reader.finish()
			if err == nil {
				return 0
			}
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			return -1
		},
		kill: func(force bool) error {
			// Matar el arbol elevado puede fallar por integridad.
			err := killPIDTree(childPID, force)
			if force {
				_ = killProcessTree(cmd)
			}
			return err
		},
		cleanup: func() { os.RemoveAll(dir) },
	}, nil
}

// tailFilesReader sigue archivos de salida del proceso elevado UAC
// como si fueran un pipe: devuelve datos nuevos y bloquea sin datos.
type tailFilesReader struct {
	files   []string
	offsets []int64
	done    chan struct{}
	once    bool
	buf     []byte
}

func (r *tailFilesReader) finish() {
	if !r.once {
		r.once = true
		close(r.done)
	}
}

func (r *tailFilesReader) Read(p []byte) (int, error) {
	for {
		if len(r.buf) > 0 {
			n := copy(p, r.buf)
			r.buf = r.buf[n:]
			return n, nil
		}
		if r.offsets == nil {
			r.offsets = make([]int64, len(r.files))
		}
		for i, path := range r.files {
			f, err := os.Open(path)
			if err != nil {
				continue
			}
			if _, err := f.Seek(r.offsets[i], 0); err == nil {
				chunk := make([]byte, 8192)
				n, _ := f.Read(chunk)
				if n > 0 {
					r.offsets[i] += int64(n)
					r.buf = chunk[:n]
				}
			}
			f.Close()
			if len(r.buf) > 0 {
				break
			}
		}
		if len(r.buf) > 0 {
			continue
		}
		select {
		case <-r.done:
			// Ultima pasada por si quedo salida sin leer.
			for i, path := range r.files {
				if data, err := os.ReadFile(path); err == nil && int64(len(data)) > r.offsets[i] {
					r.buf = data[r.offsets[i]:]
					r.offsets[i] = int64(len(data))
					break
				}
			}
			if len(r.buf) == 0 {
				return 0, fmt.Errorf("fin de salida")
			}
		case <-time.After(300 * time.Millisecond):
		}
	}
}
