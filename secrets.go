package main

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
)

// Secretos: el agente pide un dato sensible con secret_request y nunca
// ve el valor; secret_request devuelve una URL de llenado con token
// temporal de un solo uso (30 min, sin login) y Yahir pega el valor
// ahi. El panel /secrets logueado sigue para gestionar. Se guarda cifrado
// AES-256-GCM en SQLite y solo se inyecta como variable de entorno en
// shell (env_secrets), sin pasar por el comando ni por la respuesta.
//
// Temporal: clave derivada de secrets.key (archivo separado de la
// BD, TS-20), expira en <=24 h. Una copia de la BD sola ya no basta
// para descifrarlo. Los temporales viejos (APP_KEY en la BD) migran
// solos al listarlos/usarlos.
// Permanente: clave del servidor guardada en data/secrets.key (600),
// generada sola; usable tras reiniciar sin iniciar sesion. Compromiso:
// quien tenga acceso a los datos del servidor puede descifrarlos,
// igual que con la APP_KEY. Los permanentes viejos cifrados con la
// contrasena (key_version<2) migran a esta clave en el primer login
// o cambio de contrasena; los envueltos con APP_KEY migran solos.

var secretNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validSecretName(name string) bool { return secretNameRe.MatchString(name) }

type secretRow struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Kind        string `json:"kind"`
	Description string `json:"description,omitempty"`
	Note        string `json:"note,omitempty"`
	Status      string `json:"status"`
	Expires     int64  `json:"expires"`
	Created     int64  `json:"created"`
	KeyVersion  int    `json:"key_version,omitempty"`
}

// key_version 2 = clave del servidor (secrets.key). 0 = esquema viejo:
// contrasena del admin, o envuelto con APP_KEY si wrapped=1.
const secretKeyVersionServer = 2

// derivePermKey deriva la clave VIEJA de permanentes desde una
// contrasena (salt persistida en settings). Solo para migrar.
func (a *app) derivePermKey(pass string) ([]byte, error) {
	var v string
	err := a.store.db.QueryRow(`SELECT value FROM settings WHERE key='secret_salt'`).Scan(&v)
	if err == sql.ErrNoRows {
		salt := make([]byte, 16)
		_, _ = rand.Read(salt)
		v = base64.RawStdEncoding.EncodeToString(salt)
		if _, err := a.store.db.Exec(`INSERT INTO settings(key,value) VALUES('secret_salt',?)`, v); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	salt, err := base64.RawStdEncoding.DecodeString(v)
	if err != nil {
		return nil, err
	}
	return argon2.IDKey([]byte(pass), salt, 2, 19*1024, 1, 32), nil
}

// serverSecretKey lee o genera data/secrets.key (32 bytes, 600). Es la
// clave de los permanentes nuevos: no depende de la contrasena ni de
// iniciar sesion. Quien tenga los datos del servidor puede descifrarlos.
func (a *app) serverSecretKey() ([]byte, error) {
	a.secretsMu.Lock()
	defer a.secretsMu.Unlock()
	if len(a.serverKey) == 32 {
		return a.serverKey, nil
	}
	dir := a.cfg.DataDir
	if dir == "" || dir == "./data" {
		dir = a.store.dir
	}
	if dir == "" {
		return nil, fmt.Errorf("sin directorio de datos para la clave de secretos")
	}
	if err := secureDataDir(dir); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "secrets.key")
	read := func() ([]byte, error) {
		if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("clave de secretos es un symlink en %s: rechazado", path)
		}
		raw, err := readRegularLimited(path, 4096)
		if err != nil {
			return nil, err
		}
		key, err := base64.RawStdEncoding.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(key) != 32 {
			return nil, fmt.Errorf("clave de secretos invalida en %s", path)
		}
		_ = os.Chmod(path, 0o600)
		restrictDataACL(path)
		return key, nil
	}
	if key, err := read(); err == nil {
		a.serverKey = key
		return key, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if os.IsExist(err) { // otro proceso la creo a la vez
			k, rerr := read()
			if rerr == nil {
				a.serverKey = k
			}
			return k, rerr
		}
		return nil, err
	}
	if _, err := f.WriteString(base64.RawStdEncoding.EncodeToString(key) + "\n"); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	_ = os.Chmod(path, 0o600)
	a.serverKey = key
	return key, nil
}

// unlockSecrets: tras un login correcto, migra una ultima vez los
// permanentes viejos (contrasena o envueltos) a la clave del servidor.
// Si todos migran, la clave de contrasena se olvida.
func (a *app) unlockSecrets(pass string) {
	key, err := a.derivePermKey(pass)
	if err != nil {
		return
	}
	a.secretsMu.Lock()
	a.permKey = key
	a.secretsMu.Unlock()
	a.migratePermanentes(key)
	if a.legacyPermanentes() == 0 {
		a.secretsMu.Lock()
		a.permKey = nil
		a.secretsMu.Unlock()
	}
}

// secretKey: permanente usa secrets.key tal cual; temporal deriva
// de esa misma clave separada con separacion de dominio (TS-20).
// Nunca de la APP_KEY que vive dentro de la BD.
func (a *app) secretKey(kind string) ([]byte, error) {
	serverKey, err := a.serverSecretKey()
	if err != nil {
		return nil, err
	}
	if kind == "permanente" {
		return serverKey, nil
	}
	sum := sha256.Sum256(append([]byte("thowishell-secreto-temporal-v2:"), serverKey...))
	return sum[:], nil
}

// legacyTemporalKey: clave vieja de temporales (APP_KEY en BD).
// Solo para migrar los anteriores a TS-20.
func (a *app) legacyTemporalKey() ([]byte, error) {
	appKey, err := a.store.appKey()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("thowishell-secreto-temporal:"), appKey...))
	return sum[:], nil
}

// migrateTemporales re-cifra temporales viejos con la clave
// separada. Best-effort e idempotente.
func (a *app) migrateTemporales() {
	rows, err := a.store.db.Query(`SELECT id,ciphertext,nonce FROM secrets
		WHERE kind='temporal' AND status='guardado' AND key_version<?`, secretKeyVersionServer)
	if err != nil {
		return
	}
	type item struct {
		id        int64
		ct, nonce string
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.ct, &it.nonce); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	if len(items) == 0 {
		return
	}
	oldKey, err := a.legacyTemporalKey()
	if err != nil {
		return
	}
	newKey, err := a.secretKey("temporal")
	if err != nil {
		return
	}
	for _, it := range items {
		plain, err := decryptSecret(oldKey, it.ct, it.nonce)
		if err != nil {
			continue
		}
		ct, nonce, err := encryptSecret(newKey, plain)
		if err != nil {
			continue
		}
		_, _ = a.store.db.Exec(`UPDATE secrets SET ciphertext=?,nonce=?,key_version=? WHERE id=? AND key_version<?`,
			ct, nonce, secretKeyVersionServer, it.id, secretKeyVersionServer)
	}
}

// wrapKey: clave vieja de permanentes llenados por URL sin login.
// Esos migran solos a la clave del servidor, sin esperar login.
func (a *app) wrapKey() ([]byte, error) {
	appKey, err := a.store.appKey()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(append([]byte("thowishell-secreto-permanente-pendiente:"), appKey...))
	return sum[:], nil
}

func (a *app) permKeyOrNil() []byte {
	a.secretsMu.Lock()
	defer a.secretsMu.Unlock()
	return a.permKey
}

// legacyPermanentes cuenta permanentes viejos de contrasena sin migrar.
func (a *app) legacyPermanentes() int {
	var n int
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM secrets
		WHERE kind='permanente' AND status='guardado' AND wrapped=0 AND key_version<?`,
		secretKeyVersionServer).Scan(&n)
	return n
}

// migrateWrappedPermanentes pasa los envueltos con APP_KEY a la clave
// del servidor. No necesita login.
func (a *app) migrateWrappedPermanentes() { a.migratePermanentes(nil) }

// migratePermanentes re-cifra permanentes viejos con la clave del
// servidor: envueltos siempre; de contrasena solo si oldKey != nil.
func (a *app) migratePermanentes(oldKey []byte) {
	serverKey, err := a.serverSecretKey()
	if err != nil {
		return
	}
	wrap, err := a.wrapKey()
	if err != nil {
		return
	}
	rows, err := a.store.db.Query(`SELECT id,ciphertext,nonce,wrapped FROM secrets
		WHERE kind='permanente' AND status='guardado' AND key_version<?`, secretKeyVersionServer)
	if err != nil {
		return
	}
	type item struct {
		id        int64
		ct, nonce string
		wrapped   int
	}
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.ct, &it.nonce, &it.wrapped); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		src := oldKey
		if it.wrapped == 1 {
			src = wrap
		}
		if len(src) == 0 {
			continue // de contrasena y aun sin login: queda pendiente
		}
		plain, err := decryptSecret(src, it.ct, it.nonce)
		if err != nil {
			continue
		}
		ct, nonce, err := encryptSecret(serverKey, plain)
		if err != nil {
			continue
		}
		_, _ = a.store.db.Exec(`UPDATE secrets SET ciphertext=?,nonce=?,wrapped=0,key_version=? WHERE id=?`,
			ct, nonce, secretKeyVersionServer, it.id)
	}
}

func encryptSecret(key []byte, value string) (ciphertext, nonce string, err error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", "", err
	}
	n := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(n); err != nil {
		return "", "", err
	}
	ct := gcm.Seal(nil, n, []byte(value), nil)
	return base64.RawStdEncoding.EncodeToString(ct), base64.RawStdEncoding.EncodeToString(n), nil
}

func decryptSecret(key []byte, ciphertext, nonce string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ct, err1 := base64.RawStdEncoding.DecodeString(ciphertext)
	n, err2 := base64.RawStdEncoding.DecodeString(nonce)
	if err1 != nil || err2 != nil {
		return "", fmt.Errorf("secreto corrupto")
	}
	plain, err := gcm.Open(nil, n, ct, nil)
	if err != nil {
		return "", fmt.Errorf("no se pudo descifrar el secreto (contrasena cambiada?)")
	}
	return string(plain), nil
}

// purgeExpiredSecrets borra temporales vencidos y retira su tunel
// de llenado si quedara alguno (ningun borrado de secreto puede
// dejar un tunel publico huerfano).
func (a *app) purgeExpiredSecrets() {
	rows, err := a.store.db.Query(`SELECT id,fill_tunnel_id FROM secrets
		WHERE kind='temporal' AND expires>0 AND expires<=?`, time.Now().Unix())
	if err != nil {
		return
	}
	type item struct{ id, tunnel int64 }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.tunnel); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		if res, err := a.store.db.Exec(`DELETE FROM secrets WHERE id=?`, it.id); err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				a.scheduleTunnelRemove(it.tunnel)
			}
		}
	}
}

func clampTTL(hours int) int {
	if hours <= 0 {
		return 24
	}
	if hours > 24 {
		return 24
	}
	return hours
}

const maxSecretNote = 500

func cleanSecretNote(note string) (string, error) {
	note = strings.TrimSpace(note)
	if len([]rune(note)) > maxSecretNote {
		return "", fmt.Errorf("la nota supera %d caracteres", maxSecretNote)
	}
	return note, nil
}

// createSecretRequest crea una solicitud pendiente. Si ya habia una
// pendiente para la misma variable, la anterior se descarta
// (huerfana: su enlace y su tunel dejan de valer) y nace una nueva;
// la nota anterior se conserva si la nueva viene vacia.
func (a *app) createSecretRequest(name, description, kind string, ttlHours int, note string) (secretRow, error) {
	a.discardExpiredSecretRequests()
	a.purgeExpiredSecrets()
	note, err := cleanSecretNote(note)
	if err != nil {
		return secretRow{}, err
	}
	if !validSecretName(name) {
		return secretRow{}, fmt.Errorf("nombre invalido: usa letras, numeros y _ sin empezar por numero")
	}
	if kind != "temporal" && kind != "permanente" {
		return secretRow{}, fmt.Errorf("kind debe ser temporal o permanente")
	}
	expires := int64(0)
	if kind == "temporal" {
		expires = time.Now().Add(time.Duration(clampTTL(ttlHours)) * time.Hour).Unix()
	}
	var existing secretRow
	var fillTunnel int64
	err = a.store.db.QueryRow(`SELECT id,status,note,fill_tunnel_id FROM secrets WHERE name=?`, name).
		Scan(&existing.ID, &existing.Status, &existing.Note, &fillTunnel)
	if err == nil {
		if existing.Status == "guardado" {
			return secretRow{}, fmt.Errorf("ya existe un secreto guardado llamado %s", name)
		}
		// Huerfana: fuera fila, enlace y tunel propios.
		if _, err := a.store.db.Exec(`DELETE FROM secrets WHERE id=?`, existing.ID); err != nil {
			return secretRow{}, err
		}
		a.scheduleTunnelRemove(fillTunnel)
		if note == "" {
			note = existing.Note
		}
	}
	created := time.Now().Unix()
	res, err := a.store.db.Exec(`INSERT INTO secrets(name,kind,description,note,ciphertext,nonce,status,expires,created)
		VALUES(?,?,?,?,'','','pendiente',?,?)`, name, kind, description, note, expires, created)
	if err != nil {
		return secretRow{}, err
	}
	id, _ := res.LastInsertId()
	return secretRow{ID: id, Name: name, Kind: kind, Description: description, Note: note,
		Status: "pendiente", Expires: expires, Created: created}, nil
}

// saveSecret cifra y guarda el valor. Con id>0 completa una solicitud
// pendiente (el nombre puede venir editado); con id=0 crea directo.
func (a *app) saveSecret(id int64, name, kind, description, value string) error {
	return a.saveSecretMode(id, name, kind, description, value, nil, false)
}

// saveSecretNote igual que saveSecret pero fijando la nota (puede
// venir vacia para borrarla).
func (a *app) saveSecretNote(id int64, name, kind, description, value, note string) error {
	return a.saveSecretMode(id, name, kind, description, value, &note, false)
}

// allowWrap queda por compatibilidad: ya no hace falta envolver, el
// permanente nace con la clave del servidor y usable sin login.
func (a *app) saveSecretMode(id int64, name, kind, description, value string, note *string, allowWrap bool) error {
	a.purgeExpiredSecrets()
	if !validSecretName(name) {
		return fmt.Errorf("nombre invalido: usa letras, numeros y _ sin empezar por numero")
	}
	if kind != "temporal" && kind != "permanente" {
		return fmt.Errorf("kind debe ser temporal o permanente")
	}
	if value == "" {
		return fmt.Errorf("el valor es obligatorio")
	}
	finalNote := ""
	if note != nil {
		clean, err := cleanSecretNote(*note)
		if err != nil {
			return err
		}
		finalNote = clean
	} else if id > 0 {
		_ = a.store.db.QueryRow(`SELECT note FROM secrets WHERE id=?`, id).Scan(&finalNote)
	} else {
		_ = a.store.db.QueryRow(`SELECT note FROM secrets WHERE name=?`, name).Scan(&finalNote)
	}
	_ = allowWrap
	wrapped := 0
	keyVersion := secretKeyVersionServer // temporal y permanente: clave separada
	key, err := a.secretKey(kind)
	if err != nil {
		return err
	}
	ct, nonce, err := encryptSecret(key, value)
	if err != nil {
		return err
	}
	expires := int64(0)
	if kind == "temporal" {
		expires = time.Now().Add(24 * time.Hour).Unix()
		if id > 0 { // conserva la expiracion pedida en la solicitud
			var old int64
			if err := a.store.db.QueryRow(`SELECT expires FROM secrets WHERE id=? AND kind='temporal'`, id).Scan(&old); err == nil && old > time.Now().Unix() {
				expires = old
			}
		}
	}
	if id > 0 {
		var fillTunnel int64
		_ = a.store.db.QueryRow(`SELECT fill_tunnel_id FROM secrets WHERE id=?`, id).Scan(&fillTunnel)
		res, err := a.store.db.Exec(`UPDATE secrets SET name=?,kind=?,description=?,note=?,ciphertext=?,nonce=?,status='guardado',expires=?,wrapped=?,key_version=?,fill_token_hash='',fill_expires=0,fill_tunnel_id=0 WHERE id=?`,
			name, kind, description, finalNote, ct, nonce, expires, wrapped, keyVersion, id)
		if err != nil {
			return fmt.Errorf("no se pudo guardar (nombre en uso?)")
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return fmt.Errorf("la solicitud ya no existe")
		}
		a.scheduleTunnelRemove(fillTunnel) // el tunel propio ya cumplio
		return nil
	}
	_, err = a.store.db.Exec(`INSERT INTO secrets(name,kind,description,note,ciphertext,nonce,status,expires,created,wrapped,key_version)
		VALUES(?,?,?,?,?,?,'guardado',?,?,?,?)
		ON CONFLICT(name) DO UPDATE SET kind=excluded.kind,description=excluded.description,note=excluded.note,
		ciphertext=excluded.ciphertext,nonce=excluded.nonce,status='guardado',expires=excluded.expires,wrapped=excluded.wrapped,key_version=excluded.key_version`,
		name, kind, description, finalNote, ct, nonce, expires, time.Now().Unix(), wrapped, keyVersion)
	return err
}

func (a *app) listSecrets() []secretRow {
	a.migrateWrappedPermanentes()
	a.migrateTemporales()
	a.discardExpiredSecretRequests()
	a.purgeExpiredSecrets()
	rows, err := a.store.db.Query(`SELECT id,name,kind,description,note,status,expires,created,key_version FROM secrets ORDER BY status DESC, id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []secretRow{}
	for rows.Next() {
		var s secretRow
		if err := rows.Scan(&s.ID, &s.Name, &s.Kind, &s.Description, &s.Note, &s.Status, &s.Expires, &s.Created, &s.KeyVersion); err == nil {
			out = append(out, s)
		}
	}
	return out
}

func (a *app) deleteSecret(name string) bool {
	var fillTunnel int64
	_ = a.store.db.QueryRow(`SELECT fill_tunnel_id FROM secrets WHERE name=?`, name).Scan(&fillTunnel)
	res, err := a.store.db.Exec(`DELETE FROM secrets WHERE name=?`, name)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		a.scheduleTunnelRemove(fillTunnel)
	}
	return n > 0
}

// deleteSecretByID es el borrado del panel: mismo camino que
// deleteSecret, retirando el tunel temporal de llenado. Antes el
// handler borraba la fila a pelo y el tunel quedaba publico y
// huerfano para siempre.
func (a *app) deleteSecretByID(id int64) bool {
	var fillTunnel int64
	_ = a.store.db.QueryRow(`SELECT fill_tunnel_id FROM secrets WHERE id=?`, id).Scan(&fillTunnel)
	res, err := a.store.db.Exec(`DELETE FROM secrets WHERE id=?`, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	if n > 0 {
		a.scheduleTunnelRemove(fillTunnel)
	}
	return n > 0
}

// setSecretNote edita la nota de un secreto o solicitud (vacia la
// borra). La nota es metadato visible en secret_list y el panel;
// nunca contiene el valor.
func (a *app) setSecretNote(name, note string) (secretRow, error) {
	note, err := cleanSecretNote(note)
	if err != nil {
		return secretRow{}, err
	}
	res, err := a.store.db.Exec(`UPDATE secrets SET note=? WHERE name=?`, note, name)
	if err != nil {
		return secretRow{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return secretRow{}, fmt.Errorf("secreto no existe: %s", name)
	}
	for _, s := range a.listSecrets() {
		if s.Name == name {
			return s, nil
		}
	}
	return secretRow{}, fmt.Errorf("secreto no existe: %s", name)
}

func (a *app) setSecretNoteByID(id int64, note string) error {
	note, err := cleanSecretNote(note)
	if err != nil {
		return err
	}
	res, err := a.store.db.Exec(`UPDATE secrets SET note=? WHERE id=?`, note, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("el secreto ya no existe")
	}
	return nil
}

// secretValue descifra para inyectar en shell. Nunca se devuelve al agente.
func (a *app) secretValue(name string) (string, error) {
	if !validSecretName(name) {
		return "", fmt.Errorf("nombre de secreto invalido: %s", name)
	}
	var kind, status, ct, nonce string
	var expires int64
	var wrapped, keyVersion int
	err := a.store.db.QueryRow(`SELECT kind,status,ciphertext,nonce,expires,wrapped,key_version FROM secrets WHERE name=?`, name).
		Scan(&kind, &status, &ct, &nonce, &expires, &wrapped, &keyVersion)
	if err == sql.ErrNoRows {
		return "", fmt.Errorf("secreto %s no existe; pidelo con secret_request", name)
	}
	if err != nil {
		return "", err
	}
	if status != "guardado" {
		return "", fmt.Errorf("secreto %s pendiente: el usuario aun no lo guarda desde la URL de llenado", name)
	}
	if kind == "temporal" && expires > 0 && expires <= time.Now().Unix() {
		a.deleteSecret(name)
		return "", fmt.Errorf("secreto temporal %s expirado; pidelo de nuevo con secret_request", name)
	}
	if kind == "temporal" && keyVersion < secretKeyVersionServer {
		a.migrateTemporales()
		// Releer: si migro, el camino normal usa la clave separada.
		var kv int
		if err := a.store.db.QueryRow(`SELECT key_version FROM secrets WHERE name=?`, name).Scan(&kv); err == nil && kv >= secretKeyVersionServer {
			return a.secretValue(name)
		}
		oldKey, err := a.legacyTemporalKey()
		if err != nil {
			return "", err
		}
		return decryptSecret(oldKey, ct, nonce)
	}
	if kind == "permanente" && wrapped == 1 {
		a.migrateWrappedPermanentes() // envuelto viejo: migra sin login
		return a.secretValue(name)
	}
	if kind == "permanente" && keyVersion < secretKeyVersionServer {
		// Viejo de contrasena sin migrar: no bloquea a los nuevos.
		if key := a.permKeyOrNil(); len(key) > 0 {
			return decryptSecret(key, ct, nonce)
		}
		return "", fmt.Errorf("secreto permanente %s pendiente de migrar: inicia sesión en el panel una vez para migrarlo; despues ya no hara falta", name)
	}
	key, err := a.secretKey(kind)
	if err != nil {
		return "", err
	}
	return decryptSecret(key, ct, nonce)
}

// --- Panel /secrets ---

const iconLock = `<svg viewBox="0 0 24 24"><rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/></svg>`

func (a *app) secretsPage(w http.ResponseWriter, r *http.Request) {
	a.renderSecrets(w, r, "", "", "")
}

// noteModalHTML: editar la nota con boton + modal (pendientes y
// guardados). La nota se ve en la tarjeta/tabla y en secret_list.
func noteModalHTML(csrf string, s secretRow, open bool, value string) string {
	id := "modal-nota-" + strconv.FormatInt(s.ID, 10)
	return modalHTML(id, "Nota de "+s.Name, open,
		`<form method="post" action="/secrets/note/`+strconv.FormatInt(s.ID, 10)+`">`+csrf+
			`<label>Nota</label><input name="note" value="`+html.EscapeString(value)+`" maxlength="500" placeholder="Para que es, de donde salio...">`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconCheck+`Guardar nota</button></div></form>`)
}

func noteButton(s secretRow) string {
	return `<button class="btn ghost" type="button" title="Editar nota" aria-label="Editar nota de ` +
		html.EscapeString(s.Name) + `" data-open-modal="modal-nota-` +
		strconv.FormatInt(s.ID, 10) + `">` + iconPencil + `</button>`
}

// openModal: id del modal a reabrir tras un error al enviar, o "".
func (a *app) renderSecrets(w http.ResponseWriter, r *http.Request, errMsg, okMsg, openModal string) {
	secrets := a.listSecrets()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Secretos") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Secretos</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-secreto-nuevo">` + iconPlus + `Nuevo secreto</button></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	if okMsg != "" {
		b.WriteString(`<div class="ok">` + html.EscapeString(okMsg) + `</div>`)
	}
	if n := a.legacyPermanentes(); n > 0 {
		b.WriteString(`<div class="err">Hay secretos permanentes viejos pendientes de migrar: cierra sesion y vuelve a iniciar sesion una vez para migrarlos. Los nuevos ya no necesitan login.</div>`)
	}
	csrf := `<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">`
	pending := 0
	for _, s := range secrets {
		if s.Status != "pendiente" {
			continue
		}
		pending++
		exp := ""
		if s.Expires > 0 {
			exp = ` · expira ` + time.Unix(s.Expires, 0).Format("2006-01-02 15:04")
		}
		modalID := "modal-secreto-" + strconv.FormatInt(s.ID, 10)
		nameVal := s.Name
		if openModal == modalID && r.FormValue("name") != "" {
			nameVal = r.FormValue("name")
		}
		b.WriteString(`<div class="card"><h2>` + iconLock + ` Solicitud pendiente: <code>` +
			html.EscapeString(s.Name) + `</code></h2>`)
		if s.Description != "" {
			b.WriteString(`<p class="muted">` + html.EscapeString(s.Description) + `</p>`)
		}
		if s.Note != "" {
			b.WriteString(`<p class="muted">Nota: ` + html.EscapeString(s.Note) + `</p>`)
		}
		b.WriteString(`<p class="muted">Tipo: ` + html.EscapeString(s.Kind) + exp + `</p>` +
			`<button class="btn" type="button" data-open-modal="` + modalID + `">` + iconKey + `Completar</button> ` +
			noteButton(s) + ` ` +
			confirmButton("/secrets/delete/"+strconv.FormatInt(s.ID, 10),
				"Descartar solicitud", "Se descartara la solicitud pendiente \u00ab"+s.Name+"\u00bb y su enlace dejara de valer.",
				"Descartar", iconTrash, "danger") + `</div>`)
		noteVal := s.Note
		if openModal == "modal-nota-"+strconv.FormatInt(s.ID, 10) {
			noteVal = r.FormValue("note")
		}
		b.WriteString(noteModalHTML(csrf, s, openModal == "modal-nota-"+strconv.FormatInt(s.ID, 10), noteVal))
		b.WriteString(modalHTML(modalID, "Solicitud pendiente", openModal == modalID,
			`<form method="post" action="/secrets/save/`+strconv.FormatInt(s.ID, 10)+`">`+csrf+
				`<input type="hidden" name="kind" value="`+html.EscapeString(s.Kind)+`">`+
				`<input type="hidden" name="description" value="`+html.EscapeString(s.Description)+`">`+
				`<label>Nombre de variable</label><input name="name" value="`+html.EscapeString(nameVal)+`" required>`+
				`<label>Nota</label><input name="note" value="`+html.EscapeString(s.Note)+`" maxlength="500">`+
				`<label>Valor</label><input name="value" type="password" autocomplete="off" required>`+
				`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
				`<button class="btn" type="submit">`+iconKey+`Guardar</button></div></form>`))
	}
	kindSel := func(kind string) string {
		if openModal == "modal-secreto-nuevo" && r.FormValue("kind") == kind {
			return " selected"
		}
		return ""
	}
	nameNuevo := ""
	if openModal == "modal-secreto-nuevo" {
		nameNuevo = r.FormValue("name")
	}
	b.WriteString(modalHTML("modal-secreto-nuevo", "Nuevo secreto", openModal == "modal-secreto-nuevo",
		`<form method="post" action="/secrets">`+csrf+
			`<label>Nombre de variable</label><input name="name" placeholder="HF_TOKEN" value="`+html.EscapeString(nameNuevo)+`" required>`+
			`<label>Tipo</label><select name="kind"><option value="temporal"`+kindSel("temporal")+`>Temporal (24 h)</option><option value="permanente"`+kindSel("permanente")+`>Permanente</option></select>`+
			`<label>Nota</label><input name="note" maxlength="500" placeholder="Para que es, de donde salio...">`+
			`<label>Valor</label><input name="value" type="password" autocomplete="off" required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear</button></div></form>`))
	saved := []secretRow{}
	for _, s := range secrets {
		if s.Status == "guardado" {
			saved = append(saved, s)
		}
	}
	if len(saved) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Tipo</th><th>Estado</th><th>Nota</th><th>Expira</th><th></th></tr>`)
		for _, s := range saved {
			exp := "—"
			if s.Expires > 0 {
				exp = time.Unix(s.Expires, 0).Format("2006-01-02 15:04")
			}
			estado := s.Status
			if s.Kind == "permanente" && s.KeyVersion < secretKeyVersionServer {
				estado = "pendiente de migrar"
			}
			nota := s.Note
			if nota == "" {
				nota = "—"
			}
			b.WriteString(`<tr><td><code>` + html.EscapeString(s.Name) + `</code></td><td>` + html.EscapeString(s.Kind) +
				`</td><td>` + html.EscapeString(estado) + `</td><td>` + html.EscapeString(nota) +
				`</td><td>` + exp + `</td>` +
				`<td style="text-align:right;white-space:nowrap">` + noteButton(s) + ` ` + confirmButton("/secrets/delete/"+strconv.FormatInt(s.ID, 10),
				"Eliminar secreto", "Se eliminara el secreto \u00ab"+s.Name+"\u00bb. No se puede recuperar.",
				"Eliminar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table></div>`)
		for _, s := range saved {
			noteVal := s.Note
			if openModal == "modal-nota-"+strconv.FormatInt(s.ID, 10) {
				noteVal = r.FormValue("note")
			}
			b.WriteString(noteModalHTML(csrf, s, openModal == "modal-nota-"+strconv.FormatInt(s.ID, 10), noteVal))
		}
	} else if pending == 0 {
		b.WriteString(`<div class="card muted">Sin secretos todavia.</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) saveSecretHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	err := a.saveSecretNote(id, strings.TrimSpace(r.FormValue("name")), r.FormValue("kind"),
		r.FormValue("description"), r.FormValue("value"), r.FormValue("note"))
	if err != nil {
		a.renderSecrets(w, r, err.Error(), "", "modal-secreto-"+strconv.FormatInt(id, 10))
		return
	}
	a.renderSecrets(w, r, "", "Secreto guardado.", "")
}

func (a *app) createSecretHandler(w http.ResponseWriter, r *http.Request) {
	err := a.saveSecretNote(0, strings.TrimSpace(r.FormValue("name")), r.FormValue("kind"), "", r.FormValue("value"), r.FormValue("note"))
	if err != nil {
		a.renderSecrets(w, r, err.Error(), "", "modal-secreto-nuevo")
		return
	}
	a.renderSecrets(w, r, "", "Secreto guardado.", "")
}

func (a *app) noteSecretHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err := a.setSecretNoteByID(id, r.FormValue("note")); err != nil {
		a.renderSecrets(w, r, err.Error(), "", "modal-nota-"+strconv.FormatInt(id, 10))
		return
	}
	a.renderSecrets(w, r, "", "Nota guardada.", "")
}

func (a *app) deleteSecretHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.deleteSecretByID(id) // retira tambien su tunel de llenado
	http.Redirect(w, r, "/secrets", http.StatusSeeOther)
}

// --- MCP ---

// --- Llenado por URL con token temporal (sin login) ---

const fillTokenTTL = 30 * time.Minute

// issueFillToken genera el token de un solo uso; en BD solo va su hash.
func (a *app) issueFillToken(id int64) (string, int64, error) {
	token := randToken(32)
	expires := time.Now().Add(fillTokenTTL).Unix()
	_, err := a.store.db.Exec(`UPDATE secrets SET fill_token_hash=?,fill_expires=? WHERE id=? AND status='pendiente'`,
		hashToken(token), expires, id)
	return token, expires, err
}

// scheduleTunnelRemove detiene y borra un tunel creado para una
// solicitud. Con retardo: la respuesta puede venir por ese mismo tunel.
func (a *app) scheduleTunnelRemove(id int64) {
	if id <= 0 {
		return
	}
	a.removingMu.Lock()
	if a.removing == nil {
		a.removing = map[int64]bool{}
	}
	a.removing[id] = true
	a.removingMu.Unlock()
	go func() {
		time.Sleep(1500 * time.Millisecond)
		a.tm().remove(id)
		a.removingMu.Lock()
		delete(a.removing, id)
		a.removingMu.Unlock()
	}()
}

func (a *app) tunnelRemoving(id int64) bool {
	a.removingMu.Lock()
	defer a.removingMu.Unlock()
	return a.removing[id]
}

// cleanupExpiredFill se conserva como nombre historico: ahora
// descarta la solicitud entera, no solo su enlace.
func (a *app) cleanupExpiredFill() { a.discardExpiredSecretRequests() }

// discardExpiredSecretRequests borra las solicitudes pendientes sin
// llenar ya vencidas: enlace de llenado expirado (30 min), temporal
// expirado, o pendiente vieja sin enlace (limpiezas antiguas que
// solo invalidaban el token y dejaban la fila huerfana en el panel).
// Se llama al listar, al arrancar y cada minuto; detiene el tunel
// propio de cada solicitud descartada.
func (a *app) discardExpiredSecretRequests() {
	now := time.Now().Unix()
	rows, err := a.store.db.Query(`SELECT id,fill_tunnel_id FROM secrets
		WHERE status='pendiente' AND (
			(fill_expires>0 AND fill_expires<=?)
			OR (fill_token_hash='' AND created<=?)
			OR (kind='temporal' AND expires>0 AND expires<=?))`,
		now, now-int64(fillTokenTTL.Seconds()), now)
	if err != nil {
		return
	}
	type item struct{ id, tunnel int64 }
	var items []item
	for rows.Next() {
		var it item
		if err := rows.Scan(&it.id, &it.tunnel); err == nil {
			items = append(items, it)
		}
	}
	rows.Close()
	for _, it := range items {
		_, _ = a.store.db.Exec(`DELETE FROM secrets WHERE id=? AND status='pendiente'`, it.id)
		a.scheduleTunnelRemove(it.tunnel)
	}
}

// secretByFillToken resuelve el token sin filtrar nada si no vale.
func (a *app) secretByFillToken(token string) (secretRow, int64, bool) {
	if token == "" {
		return secretRow{}, 0, false
	}
	var row secretRow
	var fillExpires int64
	err := a.store.db.QueryRow(`SELECT id,name,kind,description,note,status,expires,created,fill_expires
		FROM secrets WHERE fill_token_hash=?`, hashToken(token)).
		Scan(&row.ID, &row.Name, &row.Kind, &row.Description, &row.Note, &row.Status, &row.Expires, &row.Created, &fillExpires)
	if err != nil || row.Status != "pendiente" || fillExpires <= time.Now().Unix() {
		a.cleanupExpiredFill()
		return secretRow{}, 0, false
	}
	return row, fillExpires, true
}

// fillSecret guarda el valor desde la URL: un solo uso ATOMICO.
// Primero se reclama el token con un UPDATE condicional (solo una
// peticion concurrente lo consigue; las demas ven enlace no valido)
// y despues se guarda. Si guardar falla (nombre en uso...), el
// token se restaura para poder corregir y reintentar.
func (a *app) fillSecret(token, name, value string) (secretRow, error) {
	row, fillExpires, ok := a.secretByFillToken(token)
	if !ok {
		return secretRow{}, fmt.Errorf("enlace no valido o expirado")
	}
	if !validSecretName(name) {
		return secretRow{}, fmt.Errorf("nombre invalido: usa letras, numeros y _ sin empezar por numero")
	}
	if value == "" {
		return secretRow{}, fmt.Errorf("el valor es obligatorio")
	}
	res, err := a.store.db.Exec(`UPDATE secrets SET fill_token_hash='',fill_expires=0
		WHERE id=? AND fill_token_hash=? AND status='pendiente' AND fill_expires>?`,
		row.ID, hashToken(token), time.Now().Unix())
	if err != nil {
		return secretRow{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return secretRow{}, fmt.Errorf("enlace no valido o expirado")
	}
	if err := a.saveSecretMode(row.ID, name, row.Kind, row.Description, value, nil, true); err != nil {
		// Restaurar el token: el enlace sigue vivo para reintentar.
		_, _ = a.store.db.Exec(`UPDATE secrets SET fill_token_hash=?,fill_expires=?
			WHERE id=? AND status='pendiente' AND fill_token_hash=''`,
			hashToken(token), fillExpires, row.ID)
		return secretRow{}, err
	}
	row.Name = name
	row.Status = "guardado"
	return row, nil
}

// fillBaseURL decide la base de la URL de llenado: APP_URL si esta
// configurada; si no, un tunel Gradio al puerto local (reutiliza uno
// activo al mismo puerto sin apropiarselo, o crea uno propio que se
// detendra al guardar/expirar).
func (a *app) fillBaseURL(secretID int64) (string, error) {
	base, tunnelID, err := a.acquirePublicBase(fmt.Sprintf("secreto-%d", secretID))
	if err != nil {
		return "", err
	}
	if tunnelID > 0 {
		_, _ = a.store.db.Exec(`UPDATE secrets SET fill_tunnel_id=? WHERE id=?`, tunnelID, secretID)
	}
	return base, nil
}

func (a *app) fillPage(w http.ResponseWriter, r *http.Request, status int, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(a.publicPage(r, "Secreto", body)))
}

func (a *app) fillSecretPage(w http.ResponseWriter, r *http.Request) {
	a.renderFill(w, r, "")
}

func (a *app) renderFill(w http.ResponseWriter, r *http.Request, errMsg string) {
	token := r.PathValue("token")
	row, fillExpires, ok := a.secretByFillToken(token)
	if !ok {
		a.fillPage(w, r, http.StatusGone, `<h2>`+iconLock+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se uso. Pide uno nuevo.</p>`)
		return
	}
	var b strings.Builder
	b.WriteString(`<h2>` + iconLock + ` Guardar secreto</h2>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	if row.Description != "" {
		b.WriteString(`<p class="muted">` + html.EscapeString(row.Description) + `</p>`)
	}
	if row.Note != "" {
		b.WriteString(`<p class="muted">Nota: ` + html.EscapeString(row.Note) + `</p>`)
	}
	exp := "sin expiracion"
	if row.Expires > 0 {
		exp = "expira " + time.Unix(row.Expires, 0).Format("2006-01-02 15:04")
	}
	b.WriteString(`<p class="muted">Tipo: ` + html.EscapeString(row.Kind) + ` · ` + exp +
		` · enlace valido hasta ` + time.Unix(fillExpires, 0).Format("15:04") + `</p>` +
		`<form method="post" action="/secrets/fill/` + html.EscapeString(token) + `">` +
		`<label>Nombre de variable</label><input name="name" value="` + html.EscapeString(row.Name) + `" required>` +
		`<label>Valor</label><input name="value" type="password" autocomplete="off" required autofocus>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">` + iconKey + `Guardar</button></form>`)
	a.fillPage(w, r, http.StatusOK, b.String())
}

func (a *app) fillSecretSubmit(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	if _, _, ok := a.secretByFillToken(token); !ok {
		a.fillPage(w, r, http.StatusGone, `<h2>`+iconLock+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se uso. Pide uno nuevo.</p>`)
		return
	}
	if _, err := a.fillSecret(token, strings.TrimSpace(r.FormValue("name")), r.FormValue("value")); err != nil {
		a.renderFill(w, r, err.Error())
		return
	}
	a.fillPage(w, r, http.StatusOK, `<h2>`+iconLock+` Guardado</h2><p class="muted">El secreto quedo guardado cifrado. Ya puedes cerrar esta pagina.</p>`)
}

func (a *app) toolSecretRequest(raw json.RawMessage) (string, bool) {
	var args struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		Kind        string `json:"kind"`
		TTLHours    int    `json:"ttl_hours"`
		Note        string `json:"note"`
		Nota        string `json:"nota"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Name == "" {
		return "name es obligatorio", true
	}
	if args.Kind == "" {
		args.Kind = "temporal"
	}
	if args.Note == "" {
		args.Note = args.Nota
	}
	row, err := a.createSecretRequest(args.Name, args.Description, args.Kind, args.TTLHours, args.Note)
	if err != nil {
		return err.Error(), true
	}
	token, fillExpires, err := a.issueFillToken(row.ID)
	if err != nil {
		return err.Error(), true
	}
	base, err := a.fillBaseURL(row.ID)
	if err != nil {
		return err.Error() + " (la solicitud quedo pendiente en el panel /secrets)", true
	}
	url := base + "/secrets/fill/" + token
	out, _ := json.Marshal(map[string]any{
		"id": row.ID, "name": row.Name, "kind": row.Kind, "note": row.Note,
		"url": url, "estado": "pendiente", "expires": row.Expires,
		"fill_expires": fillExpires,
		"mensaje": "Dale esta URL al usuario para que pegue el valor sin iniciar sesion; " +
			"expira en 30 minutos y es de un solo uso. No veras el valor; " +
			"usalo despues con shell y env_secrets:[\"" + row.Name + "\"].",
	})
	return string(out), false
}

func (a *app) toolSecretList() (string, bool) {
	out, _ := json.Marshal(a.listSecrets())
	return string(out), false
}

func (a *app) toolSecretNote(raw json.RawMessage) (string, bool) {
	var args struct {
		Name string  `json:"name"`
		Note *string `json:"note"`
		Nota *string `json:"nota"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Name == "" {
		return "name es obligatorio", true
	}
	note := args.Note
	if note == nil {
		note = args.Nota
	}
	if note == nil {
		return "note es obligatorio (vacio para borrar la nota)", true
	}
	row, err := a.setSecretNote(args.Name, *note)
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(row)
	return string(out), false
}

func (a *app) toolSecretDelete(raw json.RawMessage) (string, bool) {
	var args struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Name == "" {
		return "name es obligatorio", true
	}
	if !a.deleteSecret(args.Name) {
		return "secreto no existe: " + args.Name, true
	}
	return "secreto eliminado: " + args.Name, false
}
