package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func testSecretsApp(t *testing.T) *app {
	t.Helper()
	dir := t.TempDir()
	st, err := openStore(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.appKey(); err != nil {
		t.Fatal(err)
	}
	return &app{cfg: config{DataDir: dir}, store: st}
}

func TestSecretoTemporal(t *testing.T) {
	a := testSecretsApp(t)
	row, err := a.createSecretRequest("HF_TOKEN", "token de HF", "temporal", 48, "")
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

func insertLegacyPermanente(t *testing.T, a *app, name, pass, value string) {
	t.Helper()
	key, err := a.derivePermKey(pass)
	if err != nil {
		t.Fatal(err)
	}
	ct, nonce, err := encryptSecret(key, value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.store.db.Exec(`INSERT INTO secrets(name,kind,description,ciphertext,nonce,status,expires,created,wrapped,key_version)
		VALUES(?,'permanente','',?,?,'guardado',0,?,0,0)`, name, ct, nonce, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
}

func TestSecretoPermanenteSinLogin(t *testing.T) {
	a := testSecretsApp(t)
	// Sin login se guarda y se usa: clave del servidor en datos.
	if err := a.saveSecret(0, "GH_TOKEN", "permanente", "", "ghp_x"); err != nil {
		t.Fatal(err)
	}
	if got, err := a.secretValue("GH_TOKEN"); err != nil || got != "ghp_x" {
		t.Fatalf("sin login: %q %v", got, err)
	}
	// Archivo de clave con permisos 600.
	info, err := os.Stat(filepath.Join(a.cfg.DataDir, "secrets.key"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("secrets.key permisos %o, quiero 600", info.Mode().Perm())
	}
	// Reinicio de verdad: cerrar y reabrir la BD, app nueva sin login.
	dir := a.cfg.DataDir
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	b := &app{cfg: config{DataDir: dir}, store: st}
	if got, err := b.secretValue("GH_TOKEN"); err != nil || got != "ghp_x" {
		t.Fatalf("tras reinicio sin login: %q %v", got, err)
	}
}

func TestSecretoPermanenteViejoMigra(t *testing.T) {
	a := testSecretsApp(t)
	insertLegacyPermanente(t, a, "VIEJO", "clave-admin", "valor-viejo")
	// Sin login: error de migracion pendiente, sin bloquear a los nuevos.
	if _, err := a.secretValue("VIEJO"); err == nil ||
		!strings.Contains(err.Error(), "pendiente de migrar") {
		t.Fatalf("viejo sin migrar: %v", err)
	}
	if err := a.saveSecret(0, "NUEVO", "permanente", "", "valor-nuevo"); err != nil {
		t.Fatal(err)
	}
	if got, err := a.secretValue("NUEVO"); err != nil || got != "valor-nuevo" {
		t.Fatalf("nuevo con viejo pendiente: %q %v", got, err)
	}
	// Primer login: migra una ultima vez.
	a.unlockSecrets("clave-admin")
	var version int
	_ = a.store.db.QueryRow(`SELECT key_version FROM secrets WHERE name='VIEJO'`).Scan(&version)
	if version != secretKeyVersionServer {
		t.Fatalf("key_version tras migrar: %d", version)
	}
	// Reinicio sin login: ya usable.
	b := &app{cfg: a.cfg, store: a.store}
	if got, err := b.secretValue("VIEJO"); err != nil || got != "valor-viejo" {
		t.Fatalf("migrado tras reinicio sin login: %q %v", got, err)
	}
}

func TestEditGrepGlob(t *testing.T) {
	dir := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dir, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\n// hola mundo\n"), 0o644)
	_ = os.WriteFile(filepath.Join(dir, "sub", "b.txt"), []byte("hola otra vez\nhola\n"), 0o644)

	out, isErr := toolEdit([]byte(`{"path":"` + filepath.Join(dir, "a.go") + `","old_text":"hola mundo","new_text":"adios"}`))
	if isErr {
		t.Fatal(out)
	}
	if _, isErr := toolEdit([]byte(`{"path":"` + filepath.Join(dir, "sub", "b.txt") + `","old_text":"hola","new_text":"x"}`)); !isErr {
		t.Fatal("edit con varias coincidencias debe fallar")
	}
	if _, isErr := toolEdit([]byte(`{"path":"` + filepath.Join(dir, "a.go") + `","old_text":"no existe","new_text":"x"}`)); !isErr {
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
	row, err := a.createSecretRequest("HF_TOKEN", "token de HF", "temporal", 24, "")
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
	row, _ := a.createSecretRequest("GH_TOKEN", "", "temporal", 24, "")
	token, _, _ := a.issueFillToken(row.ID)
	_, _ = a.store.db.Exec(`UPDATE secrets SET fill_expires=? WHERE id=?`, time.Now().Add(-time.Minute).Unix(), row.ID)
	if _, _, ok := a.secretByFillToken(token); ok {
		t.Fatal("token expirado aceptado")
	}
	a.cleanupExpiredFill()
	// La solicitud vencida sin llenar se descarta entera: no queda
	// fila huerfana en el panel ni en secret_list.
	var n int
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM secrets WHERE id=?`, row.ID).Scan(&n)
	if n != 0 {
		t.Fatal("la limpieza debe descartar la solicitud vencida")
	}
	for _, s := range a.listSecrets() {
		if s.Name == "GH_TOKEN" {
			t.Fatal("la solicitud vencida no debe aparecer al listar")
		}
	}
}

func TestPermanentePorURLSinLogin(t *testing.T) {
	a := testSecretsApp(t)
	row, _ := a.createSecretRequest("GH_TOKEN", "", "permanente", 0, "")
	token, _, _ := a.issueFillToken(row.ID)
	// Sin login: nace con la clave del servidor, usable ya.
	if _, err := a.fillSecret(token, "GH_TOKEN", "ghp_secreto"); err != nil {
		t.Fatal(err)
	}
	var wrapped, version int
	var ct string
	_ = a.store.db.QueryRow(`SELECT wrapped,key_version,ciphertext FROM secrets WHERE name='GH_TOKEN'`).Scan(&wrapped, &version, &ct)
	if wrapped != 0 || version != secretKeyVersionServer || strings.Contains(ct, "ghp_secreto") {
		t.Fatal("debe nacer con clave del servidor y cifrado")
	}
	got, err := a.secretValue("GH_TOKEN")
	if err != nil || got != "ghp_secreto" {
		t.Fatalf("valor sin login: %q %v", got, err)
	}
	// Tras reinicio sigue usable sin login.
	b := &app{cfg: a.cfg, store: a.store}
	if got, err := b.secretValue("GH_TOKEN"); err != nil || got != "ghp_secreto" {
		t.Fatalf("tras reinicio sin login: %q %v", got, err)
	}
}
