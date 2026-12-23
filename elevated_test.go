package main

import (
	"encoding/json"
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestElevatedInfo(t *testing.T) {
	info := elevationInfo()
	out, isErr := toolElevatedInfo()
	if isErr {
		t.Fatal(out)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("elevated_info no es JSON: %v", err)
	}
	for _, k := range []string{"ya_elevado", "puede_elevar", "metodo", "sudo_disponible", "sudo_sin_password", "es_admin_windows"} {
		if _, ok := parsed[k]; !ok {
			t.Errorf("falta campo %s", k)
		}
	}
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		if !info.YaElevado || !info.PuedeElevar || info.Metodo != "root" {
			t.Fatalf("como root debe reportar ya_elevado: %+v", info)
		}
	}
}

func TestShellElevated(t *testing.T) {
	a, _ := testApp(t)
	out, isErr := a.callTool("shell", []byte(`{"command":"id -u","elevated":true}`))
	if runtime.GOOS == "linux" && os.Geteuid() == 0 {
		if isErr || !strings.Contains(out[0]["text"].(string), "0") {
			t.Fatalf("shell elevated como root: %v %v", out, isErr)
		}
	}
	// sudo_secret inexistente: error claro, sin ejecutar.
	out, isErr = a.callTool("shell", []byte(`{"command":"id","elevated":true,"sudo_secret":"NO_EXISTE_XYZ"}`))
	if !isErr || !strings.Contains(out[0]["text"].(string), "NO_EXISTE_XYZ") {
		t.Fatalf("sudo_secret inexistente debe fallar claro: %v %v", out, isErr)
	}
}

func TestPsQuote(t *testing.T) {
	if got := psQuote(`C:\Users\O'Brien\run.ps1`); got != `'C:\Users\O''Brien\run.ps1'` {
		t.Fatalf("psQuote: %s", got)
	}
}
