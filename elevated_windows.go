//go:build windows

package main

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

func platformElevatedRun(ctx context.Context, spec shellSpec, command, cwd string, env, envNames []string, sudoPass string) ([]byte, int, error) {
	if esAdmin() {
		return runShellCommand(ctx, spec, command, cwd, env, envNames, false, "")
	}
	// Sin elevar: UAC via Start-Process -Verb RunAs. La salida del
	// proceso elevado no se puede redirigir por pipe entre niveles de
	// integridad, asi que va a archivos temporales que luego leemos.
	dir, err := os.MkdirTemp("", "thowishell-elevado-")
	if err != nil {
		return nil, -1, err
	}
	defer os.RemoveAll(dir)
	outFile := filepath.Join(dir, "salida.txt")
	errFile := filepath.Join(dir, "error.txt")
	pidFile := filepath.Join(dir, "pid.txt")

	// El comando va en un script temporal (sin valores de secretos:
	// env_secrets viajan por el entorno heredado, no por el archivo).
	var childPath string
	var childArgs []string
	if spec.base() == "cmd" {
		script := filepath.Join(dir, "run.cmd")
		if err := os.WriteFile(script, []byte("@echo off\r\n"+command+"\r\n"), 0o600); err != nil {
			return nil, -1, err
		}
		childPath, childArgs = spec.Path, []string{"/C", script}
	} else {
		script := filepath.Join(dir, "run.ps1")
		if err := os.WriteFile(script, []byte(command+"\r\n"), 0o600); err != nil {
			return nil, -1, err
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
	// El pid se guarda antes de esperar para poder matar el arbol si
	// vence el timeout (puede fallar por integridad; se intenta).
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
	cmd := exec.CommandContext(ctx, powershell, "-NoLogo", "-NoProfile", "-Command", wrapper)
	setProcessGroup(cmd)
	cmd.Cancel = func() error {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				kill := exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/T", "/F")
				kill.SysProcAttr = cmd.SysProcAttr
				_ = kill.Run()
			}
		}
		return killProcessTree(cmd)
	}
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	wrapOut, runErr := cmd.CombinedOutput()
	out, _ := os.ReadFile(outFile)
	errOut, _ := os.ReadFile(errFile)
	combined := append(out, errOut...)
	if runErr != nil {
		if ee, ok := runErr.(*exec.ExitError); ok {
			if ee.ExitCode() == 1223 {
				msg := strings.TrimSpace(string(wrapOut))
				return combined, ee.ExitCode(), fmt.Errorf("elevacion cancelada o no disponible (UAC): %s. Acepta el aviso UAC en el escritorio o ejecuta thowishell.exe como administrador", msg)
			}
			return combined, ee.ExitCode(), nil
		}
		return combined, -1, runErr
	}
	return combined, 0, nil
}
