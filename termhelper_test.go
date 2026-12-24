package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// El bloque de entorno de CreateProcess (Windows) debe ir ordenado
// por nombre sin distinguir mayusculas.
func TestSortEnv(t *testing.T) {
	got := sortEnv([]string{"windir=C:\\Windows", "PATH=C:\\bin", "SystemRoot=C:\\Windows", "APPDATA=C:\\a"})
	want := "APPDATA=C:\\a|PATH=C:\\bin|SystemRoot=C:\\Windows|windir=C:\\Windows"
	if strings.Join(got, "|") != want {
		t.Fatalf("sortEnv: %q", got)
	}
}

// Una shell que muere al instante (el bug ConPTY en Windows: stdin
// heredado de NUL, EOF inmediato, cero salida) debe dejar
// diagnostico con la shell intentada y el resultado; una salida
// normal tras trabajar no avisa.
func TestDiagSalidaShell(t *testing.T) {
	diag := diagSalidaShell(`C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`,
		120*time.Millisecond, 0, nil)
	if !strings.Contains(diag, "powershell.exe") || !strings.Contains(diag, "codigo de salida 0") {
		t.Fatalf("diag pronto: %q", diag)
	}
	diag = diagSalidaShell("pwsh.exe", time.Second, 10, errors.New("exit status 1"))
	if !strings.Contains(diag, "exit status 1") {
		t.Fatalf("diag error: %q", diag)
	}
	if diag := diagSalidaShell("pwsh.exe", time.Minute, 5000, nil); diag != "" {
		t.Fatalf("salida normal no avisa: %q", diag)
	}
}

// Si el ayudante no puede arrancar la shell, el error exacto queda
// en el archivo ready para que el principal lo devuelva al panel.
func TestWriteReadyError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "term", "s.ready")
	writeReadyError(path, "no se pudo arrancar la shell pwsh.exe: boom")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var ready struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(data, &ready); err != nil || !strings.Contains(ready.Error, "pwsh.exe") {
		t.Fatalf("ready error: %s %v", data, err)
	}
	writeReadyError("", "sin ruta") // no debe explotar
}
