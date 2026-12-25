package cloudflaredbin

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDetectOrdenYErrores(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if info := Detect("", dir); info.Installed {
		t.Fatalf("sin binario no debe detectar: %+v", info)
	}
	// Copia gestionada sin marcador valido: no cuenta.
	managed := ManagedPath(dir)
	if err := os.MkdirAll(filepath.Dir(managed), 0o755); err != nil {
		t.Fatal(err)
	}
	contenido := []byte("\x7fELF-falso")
	if runtime.GOOS == "windows" {
		contenido = []byte("MZ-falso")
	}
	if err := os.WriteFile(managed, contenido, 0o755); err != nil {
		t.Fatal(err)
	}
	if info := Detect("", dir); info.Installed {
		t.Fatalf("gestionado sin verificar no cuenta: %+v", info)
	}
	suma := sha256.Sum256(contenido)
	if err := os.WriteFile(managed+".sha256", []byte("sha256:"+hex.EncodeToString(suma[:])+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if info := Detect("", dir); !info.Installed || info.Source != "gestionado" {
		t.Fatalf("gestionado verificado: %+v", info)
	}
	// PATH gana a la copia gestionada.
	enPath := filepath.Join(dir, "cloudflared")
	if runtime.GOOS == "windows" {
		enPath += ".exe"
	}
	if err := os.WriteFile(enPath, contenido, 0o755); err != nil {
		t.Fatal(err)
	}
	if info := Detect("", dir); info.Source != "PATH" {
		t.Fatalf("PATH debe ganar: %+v", info)
	}
	// Configurado invalido: error claro, no se ignora.
	info := Detect(filepath.Join(dir, "no-existe"), dir)
	if info.Installed || !strings.Contains(info.Error, "CLOUDFLARED_BIN") {
		t.Fatalf("configurado invalido: %+v", info)
	}
	if _, err := Install(context.Background(), filepath.Join(dir, "no-existe"), dir); err == nil {
		t.Fatal("Install con CLOUDFLARED_BIN invalido debe fallar sin descargar")
	}
}

func TestVersionEInstallYaInstalado(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("script de prueba unix")
	}
	dir := t.TempDir()
	falso := filepath.Join(dir, "cloudflared")
	script := "#!/bin/sh\necho 'cloudflared version 2026.1.2 (built 2026-01-01)'\n"
	if err := os.WriteFile(falso, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	v, err := Version(context.Background(), falso)
	if err != nil || v != "2026.1.2" {
		t.Fatalf("Version: %q %v", v, err)
	}
	info, err := Install(context.Background(), falso, dir)
	if err != nil || !info.Installed || info.Version != "2026.1.2" || info.Source != "CLOUDFLARED_BIN" {
		t.Fatalf("Install ya instalado: %+v %v", info, err)
	}
}
