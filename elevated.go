package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf16"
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
		if err := validateSudoPass(sudoPass); err != nil {
			return nil, -1, err
		}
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

// validateSudoPass rechaza saltos de linea/NUL: con sudo -S todo lo
// que siga al primer salto quedaria en stdin del comando (TS-18).
func validateSudoPass(pass string) error {
	if strings.ContainsAny(pass, "\r\n\x00") {
		return fmt.Errorf("la contrasena de sudo no puede contener saltos de linea")
	}
	return nil
}

// psEncodedCommand codifica un script PowerShell como
// -EncodedCommand (UTF-16LE + base64): el comando elevado viaja en
// la linea de comandos, sin archivo temporal sustituible (TS-03).
func psEncodedCommand(script string) string {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, len(u)*2)
	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(b)
}

// psQuote cita un valor como cadena PowerShell de comillas simples.
func psQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
