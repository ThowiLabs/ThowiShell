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
	if pid <= 1 {
		return fmt.Errorf("pid invalido: %d", pid)
	}
	args := []string{"/PID", strconv.Itoa(pid), "/T"}
	if force {
		args = append(args, "/F")
	}
	kill := exec.Command(system32Path("taskkill.exe"), args...)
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

// system32Path: ruta absoluta en System32 (nunca PATH/cwd, TS-03/27).
func system32Path(name string) string {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	return filepath.Join(sysRoot, "System32", name)
}

// procIdentity: instante de creacion del proceso (FILETIME). Con el
// pid identifica una encarnacion concreta; boot-id no aplica.
func procIdentity(pid int) (string, string) {
	if pid <= 1 {
		return "", ""
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", ""
	}
	defer windows.CloseHandle(h)
	var creation, exit, kernel, user windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &user); err != nil {
		return "", ""
	}
	return strconv.FormatInt(creation.Nanoseconds(), 10), ""
}

func procIdentityMatches(pid int, start, boot string) bool {
	if pid <= 1 || start == "" {
		return false
	}
	cur, _ := procIdentity(pid)
	return cur != "" && cur == start && pidAlive(pid)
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

// platformElevatedStart: administrador directo; si no, UAC con el
// wrapper de elevated_windows.go (EncodedCommand, ACL en el temp,
// pid por pipe validado por handle: TS-03). La salida del hijo va a
// archivos que el manager lee como si fueran el pipe.
func platformElevatedStart(spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) (*bgHandle, error) {
	if esAdmin() {
		return startCmdBackground(exec.Command(spec.Path, spec.oneShotArgs(command)...), cwd, env, "")
	}
	dir, err := elevatedTempDir("thowishell-proceso-")
	if err != nil {
		return nil, err
	}
	outFile := filepath.Join(dir, "salida.txt")
	errFile := filepath.Join(dir, "error.txt")
	ew, err := startElevatedWrapper(nil, spec, command, cwd, env, outFile, errFile)
	if err != nil {
		os.RemoveAll(dir)
		return nil, err
	}
	// Espera a que el UAC se acepte y el wrapper anuncie el pid
	// validado; si el wrapper muere antes, pidReady se cierra sin pid.
	childPID, _, err := ew.childPID(2 * time.Minute)
	if err != nil {
		_ = killProcessTree(ew.cmd)
		_ = ew.wait()
		os.RemoveAll(dir)
		msg := strings.TrimSpace(ew.stderr.String())
		return nil, fmt.Errorf("elevacion cancelada o no disponible (UAC): %s %v. Acepta el aviso UAC en el escritorio o ejecuta thowishell.exe como administrador", msg, err)
	}
	reader := &tailFilesReader{files: []string{outFile, errFile}, done: make(chan struct{})}
	return &bgHandle{
		pid:    childPID,
		output: reader,
		wait: func() int {
			err := ew.wait()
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
			// Matar el arbol elevado puede fallar por integridad;
			// solo se mata el pid validado con su identidad.
			err := ew.killChild(force)
			if force {
				_ = killProcessTree(ew.cmd)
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
			// Ultima pasada por si quedo salida sin leer, en
			// chunks acotados (nunca el archivo entero en RAM).
			for i, path := range r.files {
				f, err := os.Open(path)
				if err != nil {
					continue
				}
				if _, err := f.Seek(r.offsets[i], 0); err == nil {
					chunk := make([]byte, 8192)
					if n, _ := f.Read(chunk); n > 0 {
						r.offsets[i] += int64(n)
						r.buf = chunk[:n]
					}
				}
				f.Close()
				if len(r.buf) > 0 {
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
