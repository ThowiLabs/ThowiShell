package main

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"
)

type store struct {
	db  *sql.DB
	dir string // directorio de datos (BD y clave de secretos)
}

const schema = `
CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS users (id INTEGER PRIMARY KEY, username TEXT UNIQUE NOT NULL, pass_hash TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS sessions (token_hash TEXT PRIMARY KEY, user_id INTEGER NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS mcp_tokens (id INTEGER PRIMARY KEY, name TEXT NOT NULL, token_hash TEXT UNIQUE NOT NULL, created INTEGER NOT NULL, last_used INTEGER);
CREATE TABLE IF NOT EXISTS oauth_clients (client_id TEXT PRIMARY KEY, name TEXT, redirect_uris TEXT NOT NULL, created INTEGER NOT NULL, conn_name TEXT NOT NULL DEFAULT '', authorized INTEGER NOT NULL DEFAULT 0, note TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS oauth_codes (code_hash TEXT PRIMARY KEY, client_id TEXT NOT NULL, redirect_uri TEXT NOT NULL, challenge TEXT NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS oauth_tokens (token_hash TEXT PRIMARY KEY, kind TEXT NOT NULL, client_id TEXT NOT NULL, expires INTEGER NOT NULL, last_used INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS secrets (id INTEGER PRIMARY KEY, name TEXT UNIQUE NOT NULL, kind TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', ciphertext TEXT NOT NULL DEFAULT '', nonce TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, expires INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL, note TEXT NOT NULL DEFAULT '', fill_token_hash TEXT NOT NULL DEFAULT '', fill_expires INTEGER NOT NULL DEFAULT 0, fill_tunnel_id INTEGER NOT NULL DEFAULT 0, wrapped INTEGER NOT NULL DEFAULT 0, key_version INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS uploads (id INTEGER PRIMARY KEY, path TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, expires INTEGER NOT NULL, created INTEGER NOT NULL, tunnel_id INTEGER NOT NULL DEFAULT 0, size INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS questions (id INTEGER PRIMARY KEY, question TEXT NOT NULL, options TEXT NOT NULL DEFAULT '[]', answer TEXT NOT NULL DEFAULT '', token_hash TEXT NOT NULL DEFAULT '', status TEXT NOT NULL, expires INTEGER NOT NULL, created INTEGER NOT NULL, answered INTEGER NOT NULL DEFAULT 0, tunnel_id INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS downloads (id INTEGER PRIMARY KEY, path TEXT NOT NULL, name TEXT NOT NULL, size INTEGER NOT NULL, token_hash TEXT NOT NULL, token_enc TEXT NOT NULL DEFAULT '', nonce TEXT NOT NULL DEFAULT '', base_url TEXT NOT NULL DEFAULT '', expires INTEGER NOT NULL, downloads INTEGER NOT NULL DEFAULT 0, revoked INTEGER NOT NULL DEFAULT 0, tunnel_id INTEGER NOT NULL DEFAULT 0, created INTEGER NOT NULL, content_hash TEXT NOT NULL DEFAULT '', file_id TEXT NOT NULL DEFAULT '', mtime_ns INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS login_attempts (key TEXT PRIMARY KEY, fails INTEGER NOT NULL DEFAULT 0, window_start INTEGER NOT NULL DEFAULT 0, blocked_until INTEGER NOT NULL DEFAULT 0, level INTEGER NOT NULL DEFAULT 0, updated INTEGER NOT NULL DEFAULT 0);
CREATE TABLE IF NOT EXISTS processes (id INTEGER PRIMARY KEY, name TEXT NOT NULL, command TEXT NOT NULL, cwd TEXT NOT NULL DEFAULT '', pid INTEGER NOT NULL DEFAULT 0, status TEXT NOT NULL, exit_code INTEGER, started INTEGER NOT NULL, ended INTEGER NOT NULL DEFAULT 0, elevated INTEGER NOT NULL DEFAULT 0, shortcut_id INTEGER NOT NULL DEFAULT 0, proc_start TEXT NOT NULL DEFAULT '', boot_id TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS taste_global (id INTEGER PRIMARY KEY, text TEXT NOT NULL, created INTEGER NOT NULL, source TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS term_sessions (id TEXT PRIMARY KEY, name TEXT NOT NULL, orden INTEGER NOT NULL DEFAULT 0, cwd TEXT NOT NULL DEFAULT '', estado TEXT NOT NULL DEFAULT 'viva', created INTEGER NOT NULL, last_activity INTEGER NOT NULL, last_client INTEGER NOT NULL, scrollback BLOB, total INTEGER NOT NULL DEFAULT 0, offset_base INTEGER NOT NULL DEFAULT 0, helper_addr TEXT NOT NULL DEFAULT '', helper_token TEXT NOT NULL DEFAULT '', shell_pid INTEGER NOT NULL DEFAULT 0, cols INTEGER NOT NULL DEFAULT 100, rows INTEGER NOT NULL DEFAULT 30, grupo TEXT NOT NULL DEFAULT '', panel INTEGER NOT NULL DEFAULT 0, division TEXT NOT NULL DEFAULT '', ratio REAL NOT NULL DEFAULT 0.5);
CREATE TABLE IF NOT EXISTS shortcuts (id INTEGER PRIMARY KEY, name TEXT NOT NULL, command TEXT NOT NULL, cwd TEXT NOT NULL DEFAULT '', icon TEXT NOT NULL DEFAULT 'rayo', description TEXT NOT NULL DEFAULT '', note TEXT NOT NULL DEFAULT '', created INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS tunnels (id INTEGER PRIMARY KEY, name TEXT NOT NULL, port INTEGER NOT NULL, proxy TEXT NOT NULL, url TEXT NOT NULL DEFAULT '', desired INTEGER NOT NULL DEFAULT 1, created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, provider TEXT NOT NULL DEFAULT 'gradio', http_host_header TEXT NOT NULL DEFAULT '', origin_https INTEGER NOT NULL DEFAULT 0, no_tls_verify INTEGER NOT NULL DEFAULT 0, extra_headers TEXT NOT NULL DEFAULT '');
`

// sqliteDSN construye la URI file: que acepta modernc.org/sqlite
// (SQLite URI filenames): file:///ruta/absoluta en Linux y
// file:///C:/ruta en Windows, con tres barras y la letra de unidad
// como parte de la ruta. Sin la barra inicial, url.URL produce
// file://C:/... y SQLite lee "C:" como autoridad de la URI
// ("invalid uri authority: C:").
func sqliteDSN(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return sqliteURI(filepath.ToSlash(abs))
}

// sqliteURI recibe una ruta absoluta con barras / (en Windows,
// C:/... o //servidor/recurso/... UNC) y devuelve la URI file:.
func sqliteURI(absSlash string) string {
	p := strings.ReplaceAll(absSlash, "\\", "/")
	u := url.URL{Scheme: "file"}
	if strings.HasPrefix(p, "//") { // UNC: el servidor es la autoridad
		rest := strings.TrimPrefix(p, "//")
		host, tail, _ := strings.Cut(rest, "/")
		u.Host = host
		u.Path = "/" + tail
	} else {
		if !strings.HasPrefix(p, "/") {
			p = "/" + p // C:/... -> /C:/... (tres barras al serializar)
		}
		u.Path = p
	}
	q := u.Query()
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	u.RawQuery = q.Encode()
	return u.String()
}

// secureDBFiles fuerza 0600 en la BD y sus -wal/-shm (TS-20). En
// Windows el chmod es casi cosmetico: la ACL la pone el instalador
// sobre data/ y aqui se intenta tambien via restrictDataACL.
func secureDBFiles(path string) {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		_ = os.Chmod(p, 0o600)
		restrictDataACL(p)
	}
}

// secureDataDir fuerza 0700 en el directorio de datos (TS-20).
func secureDataDir(dir string) error {
	if err := ensureDirNoSymlink(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	restrictDataACL(dir)
	return nil
}

func openStore(path string) (*store, error) {
	// Crear la BD con 0600 antes de que SQLite la abra: si nace con
	// el umask por defecto puede quedar legible por otros usuarios.
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close()
	}
	secureDBFiles(path)
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(schema); err != nil {
		return nil, err
	}
	// Columnas anadidas despues: en BD viejas no existen aun.
	_, _ = db.Exec("ALTER TABLE oauth_tokens ADD COLUMN last_used INTEGER NOT NULL DEFAULT 0") // BD viejas
	// Nombre de conexion y fecha de autorizacion por cliente OAuth.
	_, _ = db.Exec("ALTER TABLE oauth_clients ADD COLUMN conn_name TEXT NOT NULL DEFAULT ''")
	_, _ = db.Exec("ALTER TABLE oauth_clients ADD COLUMN authorized INTEGER NOT NULL DEFAULT 0")
	_, _ = db.Exec("ALTER TABLE oauth_clients ADD COLUMN tags TEXT NOT NULL DEFAULT ''") // version anterior: etiquetas
	_, _ = db.Exec("ALTER TABLE oauth_clients ADD COLUMN note TEXT NOT NULL DEFAULT ''")
	// La nota reemplaza a las etiquetas: se copia lo guardado (JSON
	// o texto) a note y se vacia tags para no resucitarlo al reiniciar.
	_, _ = db.Exec(`UPDATE oauth_clients SET note=tags, tags='' WHERE tags<>''`)
	// Conexiones vivas de BD viejas: nombre por defecto = nombre del
	// cliente y autorizada desde su registro, sin perder tokens.
	_, _ = db.Exec(`UPDATE oauth_clients SET conn_name=COALESCE(name,'') WHERE conn_name=''`)
	_, _ = db.Exec(`UPDATE oauth_clients SET authorized=created WHERE authorized=0 AND EXISTS(SELECT 1 FROM oauth_tokens WHERE client_id=oauth_clients.client_id)`)
	for _, col := range []string{
		"grupo TEXT NOT NULL DEFAULT ''",
		"panel INTEGER NOT NULL DEFAULT 0",
		"division TEXT NOT NULL DEFAULT ''",
		"ratio REAL NOT NULL DEFAULT 0.5",
	} {
		_, _ = db.Exec("ALTER TABLE term_sessions ADD COLUMN " + col)
	}
	for _, col := range []string{
		"fill_token_hash TEXT NOT NULL DEFAULT ''",
		"fill_expires INTEGER NOT NULL DEFAULT 0",
		"fill_tunnel_id INTEGER NOT NULL DEFAULT 0",
		"wrapped INTEGER NOT NULL DEFAULT 0",
		"key_version INTEGER NOT NULL DEFAULT 0",
		"note TEXT NOT NULL DEFAULT ''",
	} {
		_, _ = db.Exec("ALTER TABLE secrets ADD COLUMN " + col) // error si ya existe
	}
	_, _ = db.Exec("ALTER TABLE processes ADD COLUMN shortcut_id INTEGER NOT NULL DEFAULT 0")
	// Identidad del proceso adoptado (TS-13): starttime + boot-id.
	_, _ = db.Exec("ALTER TABLE processes ADD COLUMN proc_start TEXT NOT NULL DEFAULT ''")
	_, _ = db.Exec("ALTER TABLE processes ADD COLUMN boot_id TEXT NOT NULL DEFAULT ''")
	// Descarga ligada al contenido (TS-14).
	for _, col := range []string{
		"content_hash TEXT NOT NULL DEFAULT ''",
		"file_id TEXT NOT NULL DEFAULT ''",
		"mtime_ns INTEGER NOT NULL DEFAULT 0",
	} {
		_, _ = db.Exec("ALTER TABLE downloads ADD COLUMN " + col)
	}
	// Caducidad de tuneles: las filas viejas quedan sin caducidad
	// (expires=0) y se muestran como tales; las nuevas caducan.
	_, _ = db.Exec("ALTER TABLE tunnels ADD COLUMN expires INTEGER NOT NULL DEFAULT 0")
	// Proveedor del tunel: las filas viejas son Gradio (defecto) y
	// siguen funcionando tras reiniciar; el alias cloudflare de
	// ThowiLabs-MCP se normaliza a cloudflared.
	_, _ = db.Exec("ALTER TABLE tunnels ADD COLUMN provider TEXT NOT NULL DEFAULT 'gradio'")
	_, _ = db.Exec(`UPDATE tunnels SET provider='gradio' WHERE provider IS NULL OR provider=''`)
	_, _ = db.Exec(`UPDATE tunnels SET provider='cloudflared' WHERE provider='cloudflare'`)
	// Ajustes avanzados del tunel (host header, origen HTTPS,
	// no verificar TLS y cabeceras extra JSON): filas viejas
	// quedan sin ajustes.
	for _, col := range []string{
		"http_host_header TEXT NOT NULL DEFAULT ''",
		"origin_https INTEGER NOT NULL DEFAULT 0",
		"no_tls_verify INTEGER NOT NULL DEFAULT 0",
		"extra_headers TEXT NOT NULL DEFAULT ''",
	} {
		_, _ = db.Exec("ALTER TABLE tunnels ADD COLUMN " + col)
	}
	secureDBFiles(path) // el -wal/-shm nacen al ejecutar el esquema
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	return &store{db: db, dir: filepath.Dir(abs)}, nil
}

func (s *store) Close() error { return s.db.Close() }

func randToken(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func hashToken(t string) string {
	sum := sha256.Sum256([]byte(t))
	return hex.EncodeToString(sum[:])
}

// appKey se genera en el primer arranque y queda persistida en la DB.
// Solo queda para descifrar datos viejos (temporales y tokens de
// descarga anteriores a TS-20, que migran a la clave separada).
func (s *store) appKey() ([]byte, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key='app_key'`).Scan(&v)
	if err == sql.ErrNoRows {
		v = randToken(32)
		if _, err := s.db.Exec(`INSERT INTO settings(key,value) VALUES('app_key',?)`, v); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return []byte(v), nil
}

// Semaforo global de Argon2: cada verificacion cuesta ~19 MiB y CPU;
// sin tope, una rafaga de logins en paralelo agota RAM/CPU sin auth.
// Maximo 3 a la vez (~57 MiB); el resto espera un poco o se rechaza.
var argonSem = make(chan struct{}, 3)

// acquireArgon espera hasta maxWait por un hueco. Sin hueco devuelve
// ok=false: el llamador responde 429 sin contar fallo.
func acquireArgon(maxWait time.Duration) (release func(), ok bool) {
	if maxWait <= 0 {
		select {
		case argonSem <- struct{}{}:
			return func() { <-argonSem }, true
		default:
			return nil, false
		}
	}
	t := time.NewTimer(maxWait)
	defer t.Stop()
	select {
	case argonSem <- struct{}{}:
		return func() { <-argonSem }, true
	case <-t.C:
		return nil, false
	}
}

// argonIDKey corre Argon2 bajo el semaforo, esperando lo que haga
// falta (hash al crear/cambiar contrasena: no es superficie anonima).
func argonIDKey(pass, salt []byte, t, m uint32, par uint8, keyLen uint32) []byte {
	argonSem <- struct{}{}
	defer func() { <-argonSem }()
	return argon2.IDKey(pass, salt, t, m, par, keyLen)
}

// Argon2id con parametros OWASP (m=19 MiB, t=2, p=1), formato PHC simple.
func hashPassword(pass string) string {
	salt := make([]byte, 16)
	_, _ = rand.Read(salt)
	key := argonIDKey([]byte(pass), salt, 2, 19*1024, 1, 32)
	return fmt.Sprintf("$argon2id$v=19$m=19456,t=2,p=1$%s$%s",
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key))
}

func verifyPassword(pass, encoded string) bool {
	argonSem <- struct{}{}
	defer func() { <-argonSem }()
	return verifyPasswordLocked(pass, encoded)
}

// verifyPasswordLocked: el llamador ya tiene hueco del semaforo.
func verifyPasswordLocked(pass, encoded string) bool {
	parts := splitDollar(encoded)
	if len(parts) != 6 || parts[1] != "argon2id" {
		return false
	}
	var m, t uint32
	var par uint8
	if _, err := fmt.Sscanf(parts[3], "m=%d,t=%d,p=%d", &m, &t, &par); err != nil {
		return false
	}
	salt, err1 := base64.RawStdEncoding.DecodeString(parts[4])
	want, err2 := base64.RawStdEncoding.DecodeString(parts[5])
	if err1 != nil || err2 != nil || len(want) == 0 {
		return false
	}
	got := argon2.IDKey([]byte(pass), salt, t, m, par, uint32(len(want)))
	return subtleEqual(got, want)
}

func splitDollar(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '$' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

func subtleEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}
	return diff == 0
}

// upsertAdmin crea el admin solo si no existe: USER/PASS de arranque
// son la creacion inicial, no un reset. Si pisaran el hash en cada
// arranque, el cambio de contrasena desde el panel se desharia al
// reiniciar.
func (s *store) upsertAdmin(user, pass string) error {
	_, err := s.db.Exec(`INSERT INTO users(username,pass_hash) VALUES(?,?)
		ON CONFLICT(username) DO NOTHING`, user, hashPassword(pass))
	return err
}

func (s *store) hasAdmin() bool {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	return n > 0
}

// checkLogin verifica credenciales bajo el semaforo de Argon2.
// busy=true: no hubo hueco en 3 s y NO se verifico nada (responder
// 429 sin contar fallo). El hash falso iguala el tiempo si el
// usuario no existe.
func (s *store) checkLogin(user, pass string) (id int64, ok bool, busy bool) {
	release, got := acquireArgon(3 * time.Second)
	if !got {
		return 0, false, true
	}
	defer release()
	var hash string
	if err := s.db.QueryRow(`SELECT id,pass_hash FROM users WHERE username=?`, user).Scan(&id, &hash); err != nil {
		verifyPasswordLocked(pass, dummyHash)
		return 0, false, false
	}
	if !verifyPasswordLocked(pass, hash) {
		return 0, false, false
	}
	return id, true, false
}

var dummyHash = hashPassword("thowishell-dummy")

func (s *store) createSession(userID int64) (string, error) {
	tok := randToken(32)
	_, err := s.db.Exec(`INSERT INTO sessions(token_hash,user_id,expires) VALUES(?,?,?)`,
		hashToken(tok), userID, time.Now().Add(7*24*time.Hour).Unix())
	return tok, err
}

func (s *store) sessionUser(tok string) bool {
	var exp int64
	if err := s.db.QueryRow(`SELECT expires FROM sessions WHERE token_hash=?`, hashToken(tok)).Scan(&exp); err != nil {
		return false
	}
	return time.Now().Unix() < exp
}

func (s *store) deleteSession(tok string) {
	_, _ = s.db.Exec(`DELETE FROM sessions WHERE token_hash=?`, hashToken(tok))
}

type mcpToken struct {
	ID       int64
	Name     string
	Created  int64
	LastUsed sql.NullInt64
}

func (s *store) createMCPToken(name string) (string, error) {
	tok := "ts_" + randToken(32)
	_, err := s.db.Exec(`INSERT INTO mcp_tokens(name,token_hash,created) VALUES(?,?,?)`,
		name, hashToken(tok), time.Now().Unix())
	return tok, err
}

func (s *store) listMCPTokens() ([]mcpToken, error) {
	rows, err := s.db.Query(`SELECT id,name,created,last_used FROM mcp_tokens ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []mcpToken
	for rows.Next() {
		var t mcpToken
		if err := rows.Scan(&t.ID, &t.Name, &t.Created, &t.LastUsed); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) revokeMCPToken(id int64) {
	_, _ = s.db.Exec(`DELETE FROM mcp_tokens WHERE id=?`, id)
}

// validBearer acepta tokens del panel y access tokens OAuth. Sin scopes:
// cualquier token valido da permiso absoluto.
func (s *store) validBearer(tok string) bool {
	h := hashToken(tok)
	res, err := s.db.Exec(`UPDATE mcp_tokens SET last_used=? WHERE token_hash=?`, time.Now().Unix(), h)
	if err == nil {
		if n, _ := res.RowsAffected(); n > 0 {
			return true
		}
	}
	// Access token OAuth: registra el ultimo uso (clientes conectados
	// del dashboard) solo si sigue vigente.
	res, err = s.db.Exec(`UPDATE oauth_tokens SET last_used=? WHERE token_hash=? AND kind='access' AND expires>?`,
		time.Now().Unix(), h, time.Now().Unix())
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}
