package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testSecretsApp(t *testing.T) *app {
	t.Helper()
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.appKey(); err != nil {
		t.Fatal(err)
	}
	return &app{store: st}
}

func TestSecretoTemporal(t *testing.T) {
	a := testSecretsApp(t)
	row, err := a.createSecretRequest("HF_TOKEN", "token de HF", "temporal", 48)
	if err != nil {
		t.Fatal(err)
	}
	if row.Expires > time.Now().Add(24*time.Hour+time.Minute).Unix() {
		t.Fatalf("ttl no limitado a 24h: %d", row.Expires)
	}
	if _, err := a.secretValue("HF_TOKEN"); err == nil || !strings.Contains(err.Error(), "pendiente") {
		t.Fatalf("pendiente debe fallar: %v", err)
	}
	// El nombre se puede editar al guardar.
	if err := a.saveSecret(row.ID, "MI_TOKEN", "temporal", "", "valor-secreto"); err != nil {
		t.Fatal(err)
	}
	got, err := a.secretValue("MI_TOKEN")
	if err != nil || got != "valor-secreto" {
		t.Fatalf("descifrado: %q %v", got, err)
	}
	// En la BD no esta el valor en claro.
	var ct string
	_ = a.store.db.QueryRow(`SELECT ciphertext FROM secrets WHERE name='MI_TOKEN'`).Scan(&ct)
	if strings.Contains(ct, "valor-secreto") || ct == "" {
		t.Fatal("ciphertext invalido")
	}
	for _, s := range a.listSecrets() {
		if s.Name == "MI_TOKEN" && s.Status != "guardado" {
			t.Fatal("estado incorrecto")
		}
	}
}

func TestSecretoTemporalExpirado(t *testing.T) {
	a := testSecretsApp(t)
	if err := a.saveSecret(0, "VIEJO", "temporal", "", "x"); err != nil {
		t.Fatal(err)
	}
	_, _ = a.store.db.Exec(`UPDATE secrets SET expires=? WHERE name='VIEJO'`, time.Now().Add(-time.Hour).Unix())
	if _, err := a.secretValue("VIEJO"); err == nil {
		t.Fatal("expirado debe fallar")
	}
	if len(a.listSecrets()) != 0 {
		t.Fatal("expirado debe borrarse")
	}
}

func TestSecretoPermanenteBloqueado(t *testing.T) {
	a := testSecretsApp(t)
	// Sin login (sin clave en memoria) no se puede ni guardar.
	if err := a.saveSecret(0, "GH_TOKEN", "permanente", "", "ghp_x"); err == nil ||
		!strings.Contains(err.Error(), "inicia sesión en el panel") {
		t.Fatalf("debe pedir login: %v", err)
	}
	a.unlockSecrets("clave-admin")
	if err := a.saveSecret(0, "GH_TOKEN", "permanente", "", "ghp_x"); err != nil {
		t.Fatal(err)
	}
	// Simula reinicio: otra app sobre la misma BD, sin clave en memoria.
	b := &app{store: a.store}
	if _, err := b.secretValue("GH_TOKEN"); err == nil ||
		!strings.Contains(err.Error(), "inicia sesión en el panel para desbloquear") {
		t.Fatalf("bloqueado tras reinicio: %v", err)
	}
	b.unlockSecrets("clave-admin")
	got, err := b.secretValue("GH_TOKEN")
	if err != nil || got != "ghp_x" {
		t.Fatalf("desbloqueado: %q %v", got, err)
	}
}

func TestEditGrepGlob(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n// hola mundo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("hola otra vez\nhola\n"), 0o644)

	out, isErr := toolEditFile([]byte(`{"path":"` + filepath.Join(dir, "a.go") + `","old_text":"hola mundo","new_text":"adios"}`))
	if isErr {
		t.Fatal(out)
	}
	if _, isErr := toolEditFile([]byte(`{"path":"` + filepath.Join(dir, "sub", "b.txt") + `","old_text":"hola","new_text":"x"}`)); !isErr {
		t.Fatal("edit con varias coincidencias debe fallar")
	}
	if _, isErr := toolEditFile([]byte(`{"path":"` + filepath.Join(dir, "a.go") + `","old_text":"no existe","new_text":"x"}`)); !isErr {
		t.Fatal("edit sin coincidencias debe fallar")
	}
	out, isErr = toolGrep([]byte(`{"pattern":"hola","path":"` + dir + `"}`))
	if isErr || !strings.Contains(out, "b.txt:1:") {
		t.Fatalf("grep: %s", out)
	}
	out, isErr = toolGlob([]byte(`{"pattern":"**/*.go","path":"` + dir + `"}`))
	if isErr || !strings.Contains(out, "a.go") || strings.Contains(out, "b.txt") {
		t.Fatalf("glob: %s", out)
	}
}
