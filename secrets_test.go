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

func TestFillTokenUnSoloUso(t *testing.T) {
	a := testSecretsApp(t)
	row, err := a.createSecretRequest("HF_TOKEN", "token de HF", "temporal", 24)
	if err != nil {
		t.Fatal(err)
	}
	token, fillExpires, err := a.issueFillToken(row.ID)
	if err != nil || token == "" {
		t.Fatalf("token: %q %v", token, err)
	}
	if fillExpires > time.Now().Add(31*time.Minute).Unix() {
		t.Fatal("el enlace debe expirar en 30 min")
	}
	// En BD solo el hash, nunca el token en claro.
	var hash string
	_ = a.store.db.QueryRow(`SELECT fill_token_hash FROM secrets WHERE id=?`, row.ID).Scan(&hash)
	if hash == "" || hash == token || strings.Contains(hash, token) {
		t.Fatal("fill_token_hash invalido")
	}
	if _, _, ok := a.secretByFillToken(token); !ok {
		t.Fatal("token valido rechazado")
	}
	if _, _, ok := a.secretByFillToken("token-inventado"); ok {
		t.Fatal("token inventado aceptado")
	}
	// Guardar por URL, con nombre editado.
	if _, err := a.fillSecret(token, "MI_HF", "valor-123"); err != nil {
		t.Fatal(err)
	}
	got, err := a.secretValue("MI_HF")
	if err != nil || got != "valor-123" {
		t.Fatalf("valor: %q %v", got, err)
	}
	// Un solo uso: reutilizar falla.
	if _, err := a.fillSecret(token, "MI_HF", "otro"); err == nil {
		t.Fatal("token reutilizado aceptado")
	}
	if _, _, ok := a.secretByFillToken(token); ok {
		t.Fatal("token usado sigue valido")
	}
}

func TestFillTokenExpirado(t *testing.T) {
	a := testSecretsApp(t)
	row, _ := a.createSecretRequest("GH_TOKEN", "", "temporal", 24)
	token, _, _ := a.issueFillToken(row.ID)
	_, _ = a.store.db.Exec(`UPDATE secrets SET fill_expires=? WHERE id=?`, time.Now().Add(-time.Minute).Unix(), row.ID)
	if _, _, ok := a.secretByFillToken(token); ok {
		t.Fatal("token expirado aceptado")
	}
	a.cleanupExpiredFill()
	var hash string
	_ = a.store.db.QueryRow(`SELECT fill_token_hash FROM secrets WHERE id=?`, row.ID).Scan(&hash)
	if hash != "" {
		t.Fatal("la limpieza debe invalidar el token vencido")
	}
	// La solicitud sigue pendiente en el panel.
	for _, s := range a.listSecrets() {
		if s.Name == "GH_TOKEN" && s.Status != "pendiente" {
			t.Fatal("la solicitud debe seguir pendiente")
		}
	}
}

func TestPermanentePorURLSinLogin(t *testing.T) {
	a := testSecretsApp(t)
	row, _ := a.createSecretRequest("GH_TOKEN", "", "permanente", 0)
	token, _, _ := a.issueFillToken(row.ID)
	// Sin login: se guarda envuelto con la APP_KEY.
	if _, err := a.fillSecret(token, "GH_TOKEN", "ghp_secreto"); err != nil {
		t.Fatal(err)
	}
	var wrapped int
	var ct string
	_ = a.store.db.QueryRow(`SELECT wrapped,ciphertext FROM secrets WHERE name='GH_TOKEN'`).Scan(&wrapped, &ct)
	if wrapped != 1 || strings.Contains(ct, "ghp_secreto") {
		t.Fatal("debe quedar envuelto y cifrado")
	}
	// Sin login no se puede usar.
	if _, err := a.secretValue("GH_TOKEN"); err == nil ||
		!strings.Contains(err.Error(), "inicia sesión en el panel") {
		t.Fatalf("envuelto sin login debe bloquear: %v", err)
	}
	// Al iniciar sesion se re-cifra con la clave de la contrasena.
	a.unlockSecrets("clave-admin")
	_ = a.store.db.QueryRow(`SELECT wrapped FROM secrets WHERE name='GH_TOKEN'`).Scan(&wrapped)
	if wrapped != 0 {
		t.Fatal("tras login debe quedar re-cifrado")
	}
	got, err := a.secretValue("GH_TOKEN")
	if err != nil || got != "ghp_secreto" {
		t.Fatalf("valor tras login: %q %v", got, err)
	}
	// Y tras reinicio vuelve a bloquear hasta el login.
	b := &app{store: a.store}
	if _, err := b.secretValue("GH_TOKEN"); err == nil {
		t.Fatal("tras reinicio debe bloquear")
	}
}
