package main

import (
	"context"
	"encoding/json"
	"os/exec"
	"strings"
	"time"
)

// Permisos elevados para la herramienta shell (elevated:true):
//   - Linux: root directo; si no, sudo -n (sin contrasena) o sudo -S
//     con la contrasena de un secreto (sudo_secret), inyectada por
//     stdin sin aparecer en comando, respuesta ni log.
//   - Windows: si el proceso ya es administrador, directo; si no,
//     Start-Process -Verb RunAs (UAC interactivo en el escritorio del
//     usuario) capturando salida a archivos temporales. Sin trucos
//     para saltar UAC: si se rechaza, error claro.
// elevated_info dice antes de intentarlo si se puede elevar y como.

type elevatedInfo struct {
	SO              string `json:"so"`
	YaElevado       bool   `json:"ya_elevado"`
	PuedeElevar     bool   `json:"puede_elevar"`
	Metodo          string `json:"metodo"`
	SudoDisponible  bool   `json:"sudo_disponible"`
	SudoSinPassword bool   `json:"sudo_sin_password"`
	EsAdminWindows  bool   `json:"es_admin_windows"`
	Detalle         string `json:"detalle"`
}

func toolElevatedInfo() (string, bool) {
	out, _ := json.MarshalIndent(elevationInfo(), "", "  ")
	return string(out), false
}

// runShellCommand ejecuta la shell (normal o elevada) con timeout y
// kill de arbol. Devuelve salida combinada y codigo de salida (-1 si
// no arranco). sudoPass solo se usa en Linux con elevated.
func runShellCommand(ctx context.Context, spec shellSpec, command, cwd string, env, envNames []string, elevated bool, sudoPass string) ([]byte, int, error) {
	if elevated {
		out, code, err := platformElevatedRun(ctx, spec, command, cwd, env, envNames, sudoPass)
		if sudoPass != "" {
			out = []byte(strings.ReplaceAll(string(out), sudoPass, "***"))
		}
		return out, code, err
	}
	cmd := exec.CommandContext(ctx, spec.Path, spec.oneShotArgs(command)...)
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killProcessTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			return out, ee.ExitCode(), nil
		}
		return out, -1, err
	}
	return out, 0, nil
}

// psQuote cita un valor como cadena PowerShell de comillas simples.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
