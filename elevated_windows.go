//go:build windows

package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/windows"
)

func esAdmin() bool {
	return windows.GetCurrentProcessToken().IsElevated()
}

func elevationInfo() elevatedInfo {
	info := elevatedInfo{SO: "windows", Metodo: "ninguno", EsAdminWindows: esAdmin()}
	if info.EsAdminWindows {
		info.YaElevado, info.PuedeElevar, info.Metodo = true, true, "administrador"
		info.Detalle = "thowishell.exe ya corre como administrador: elevated:true ejecuta directo"
	} else {
		info.PuedeElevar, info.Metodo = true, "uac"
		info.Detalle = "no elevado: elevated:true pide UAC en el escritorio del usuario (Start-Process -Verb RunAs); si lo rechaza o no hay sesion interactiva, falla. Para elevar siempre, ejecuta thowishell.exe como administrador"
	}
	return info
}

// powershellAbs: PowerShell por ruta absoluta, nunca PATH/cwd.
func powershellAbs(spec shellSpec) string {
	if (spec.base() == "powershell" || spec.base() == "pwsh") && filepath.IsAbs(spec.Path) {
		return spec.Path
	}
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	return filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
}

// elevatedChild: el comando viaja como -EncodedCommand en la linea
// de comandos del hijo elevado, sin script temporal que otro
// proceso del mismo usuario pueda sustituir mientras UAC espera
// (TS-03). Los secretos siguen viajando por el entorno heredado.
func elevatedChild(spec shellSpec, command string) (string, []string) {
	ps := powershellAbs(spec)
	if spec.base() == "cmd" {
		cmdPath := spec.Path
		if !filepath.IsAbs(cmdPath) {
			cmdPath = system32Path("cmd.exe")
		}
		script := "& " + psQuote(cmdPath) + " /C " + psQuote(command) + "; exit $LASTEXITCODE"
		return ps, []string{"-NoLogo", "-NoProfile", "-EncodedCommand", psEncodedCommand(script)}
	}
	child := ps
	if (spec.base() == "powershell" || spec.base() == "pwsh") && filepath.IsAbs(spec.Path) {
		child = spec.Path
	}
	return child, []string{"-NoLogo", "-NoProfile", "-EncodedCommand", psEncodedCommand(command)}
}

// elevatedTempDir: directorio temporal con ACL restringida a
// Administradores, SYSTEM y el usuario actual (la salida del hijo
// elevado va a archivos ahi: entre niveles de integridad no hay
// pipe). Sin ACL no se sigue: seria sustituible.
func elevatedTempDir(prefix string) (string, error) {
	dir, err := os.MkdirTemp("", prefix)
	if err != nil {
		return "", err
	}
	grants := []string{"/grant:r", "*S-1-5-32-544:F", "*S-1-5-18:F"}
	if u, err := user.Current(); err == nil && u.Username != "" {
		grants = append(grants, u.Username+":F")
	}
	cmd := exec.Command(system32Path("icacls.exe"),
		append([]string{dir, "/inheritance:r"}, grants...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		os.RemoveAll(dir)
		return "", fmt.Errorf("no se pudo restringir la ACL de %s: %v (%s)", dir, err, strings.TrimSpace(string(out)))
	}
	return dir, nil
}

// validateElevatedPID comprueba que el pid anunciado por el wrapper
// es el hijo esperado: >1, imagen con el mismo nombre y creado no
// antes de arrancar el wrapper. Devuelve su identidad (creacion).
func validateElevatedPID(pid int, childPath string, notBefore time.Time) (string, error) {
	if pid <= 1 {
		return "", fmt.Errorf("pid elevado invalido: %d", pid)
	}
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	if err != nil {
		return "", err
	}
	defer windows.CloseHandle(h)
	buf := make([]uint16, 1024)
	size := uint32(len(buf))
	if err := windows.QueryFullProcessImageName(h, 0, &buf[0], &size); err != nil {
		return "", err
	}
	image := windows.UTF16ToString(buf[:size])
	if !strings.EqualFold(filepath.Base(image), filepath.Base(childPath)) {
		return "", fmt.Errorf("pid %d es %s, no el hijo elevado esperado", pid, image)
	}
	var creation, exit, kernel, userT windows.Filetime
	if err := windows.GetProcessTimes(h, &creation, &exit, &kernel, &userT); err != nil {
		return "", err
	}
	if creation.Nanoseconds() < notBefore.Add(-5*time.Second).UnixNano() {
		return "", fmt.Errorf("pid %d existia antes del UAC: no es el hijo elevado", pid)
	}
	return strconv.FormatInt(creation.Nanoseconds(), 10), nil
}

// elevatedWrapper es el PowerShell no elevado que pide UAC con
// Start-Process -Verb RunAs. El pid del hijo llega por su stdout
// (pipe nuestro, no un pid.txt falsificable, TS-03) y se valida
// contra el handle antes de usarlo para matar.
type elevatedWrapper struct {
	cmd       *exec.Cmd
	startedAt time.Time
	childPath string

	mu       sync.Mutex
	pid      int
	identity string
	pidErr   error
	pidReady chan struct{}
	once     sync.Once
	stderr   strings.Builder
	pipeW    *os.File
}

func startElevatedWrapper(ctx context.Context, spec shellSpec, command, cwd string, env []string, outFile, errFile string) (*elevatedWrapper, error) {
	if len(psEncodedCommand(command)) > 28000 {
		return nil, fmt.Errorf("comando demasiado largo para elevar via UAC (EncodedCommand): guardalo en un script y ejecutalo, o ejecuta thowishell.exe como administrador")
	}
	childPath, childArgs := elevatedChild(spec, command)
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
[Console]::Out.WriteLine("PID:" + $p.Id)
[Console]::Out.Flush()
$p.WaitForExit()
exit $p.ExitCode
} catch {
[Console]::Error.WriteLine($_.Exception.Message)
exit 1223
}`, psQuote(childPath), strings.Join(quoted, ","), psQuote(outFile), psQuote(errFile), workDir)

	var cmd *exec.Cmd
	if ctx != nil {
		cmd = exec.CommandContext(ctx, powershellAbs(spec), "-NoLogo", "-NoProfile", "-EncodedCommand", psEncodedCommand(wrapper))
	} else {
		cmd = exec.Command(powershellAbs(spec), "-NoLogo", "-NoProfile", "-EncodedCommand", psEncodedCommand(wrapper))
	}
	setProcessGroup(cmd)
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	ew := &elevatedWrapper{cmd: cmd, childPath: childPath, pidReady: make(chan struct{}), pipeW: w}
	cmd.Stdout = w
	cmd.Stderr = &ew.stderr
	if ctx != nil {
		cmd.Cancel = func() error {
			ew.killChild(true)
			return killProcessTree(cmd)
		}
		cmd.WaitDelay = 5 * time.Second
	}
	ew.startedAt = time.Now()
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	w.Close()
	ew.pipeW = nil
	go func() {
		defer r.Close()
		sc := bufio.NewScanner(io.LimitReader(r, 64<<10))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if !strings.HasPrefix(line, "PID:") {
				continue
			}
			pid, err := strconv.Atoi(strings.TrimPrefix(line, "PID:"))
			ew.mu.Lock()
			if err == nil {
				ew.pid = pid
				ew.identity, ew.pidErr = validateElevatedPID(pid, childPath, ew.startedAt)
			} else {
				ew.pidErr = err
			}
			ew.mu.Unlock()
			ew.once.Do(func() { close(ew.pidReady) })
		}
		ew.once.Do(func() { close(ew.pidReady) })
	}()
	return ew, nil
}

// childPID espera el pid validado (o el fin del wrapper).
func (ew *elevatedWrapper) childPID(timeout time.Duration) (int, string, error) {
	select {
	case <-ew.pidReady:
	case <-time.After(timeout):
		return 0, "", fmt.Errorf("timeout esperando el pid elevado (UAC sin aceptar?)")
	}
	ew.mu.Lock()
	defer ew.mu.Unlock()
	if ew.pidErr != nil {
		return 0, "", ew.pidErr
	}
	if ew.pid <= 1 {
		return 0, "", fmt.Errorf("el wrapper no anuncio pid elevado")
	}
	return ew.pid, ew.identity, nil
}

// killChild mata el arbol elevado solo si el pid sigue siendo el
// mismo proceso validado (identidad de creacion).
func (ew *elevatedWrapper) killChild(force bool) error {
	ew.mu.Lock()
	pid, identity := ew.pid, ew.identity
	ew.mu.Unlock()
	if pid <= 1 || identity == "" {
		return fmt.Errorf("sin pid elevado validado que matar")
	}
	if !pidAlive(pid) {
		return nil
	}
	if !procIdentityMatches(pid, identity, "") {
		return fmt.Errorf("pid %d ya no es el hijo elevado: no se mata", pid)
	}
	return killPIDTree(pid, force)
}

func (ew *elevatedWrapper) wait() error { return ew.cmd.Wait() }

func platformElevatedRun(ctx context.Context, spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) ([]byte, int, error) {
	if esAdmin() {
		return runShellCommand(ctx, spec, command, cwd, env, envNames, false, "")
	}
	dir, err := elevatedTempDir("thowishell-elevado-")
	if err != nil {
		return nil, -1, err
	}
	defer os.RemoveAll(dir)
	outFile := filepath.Join(dir, "salida.txt")
	errFile := filepath.Join(dir, "error.txt")

	ew, err := startElevatedWrapper(ctx, spec, command, cwd, env, outFile, errFile)
	if err != nil {
		return nil, -1, err
	}
	runErr := ew.wait()
	out := readRegularCapped(outFile, 16<<20)
	errOut := readRegularCapped(errFile, 16<<20)
	combined := append(out, errOut...)
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			if ee.ExitCode() == 1223 {
				msg := strings.TrimSpace(ew.stderr.String())
				return combined, ee.ExitCode(), fmt.Errorf("elevacion cancelada o no disponible (UAC): %s. Acepta el aviso UAC en el escritorio o ejecuta thowishell.exe como administrador", msg)
			}
			return combined, ee.ExitCode(), nil
		}
		return combined, -1, runErr
	}
	return combined, 0, nil
}
