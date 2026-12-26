// Modulo Salas: chat y memoria compartida por proyecto entre los
// agentes conectados por MCP y el usuario en el panel.
//
// Cada sala es un proyecto: los agentes se registran con el nombre
// que ellos ponen (editor, investigador...: solo una etiqueta, sin
// roles ni permisos, todos con control total), hablan en el chat,
// dejan preguntas pendientes para un participante o para el usuario
// y guardan hechos en una memoria clave/valor versionada
// (decision/, estado/, enlace/, hallazgo/, tarea/...). Las salas
// solo se crean desde el panel; por MCP hay siete herramientas
// room_* (room_help devuelve la guia para agentes, la misma del
// boton cerebro del panel; room_clear vacia el chat: cualquier
// agente puede hacerlo, sin roles ni permisos).
//
// Identidad: el nucleo pasa a cada llamada solo el client_id de la
// conexion OAuth (o token:<id> para un token Bearer estatico). El
// nombre y la nota privados de la conexion nunca salen por MCP: los
// demas agentes ven nombre declarado + client_id. Solo el panel del
// usuario muestra nombre y nota junto a ellos (api.ConnectionLabeler).
package rooms

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/ThowiLabs/thowishell/modules/api"
)

const (
	iconRooms    = `<svg viewBox="0 0 24 24"><path d="M21 11.5a8.5 8.5 0 0 1-8.5 8.5c-1.5 0-3-.4-4.2-1.1L3 20l1.1-5.3A8.5 8.5 0 1 1 21 11.5z"/></svg>`
	iconPlus     = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconTrash    = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
	iconPause    = `<svg viewBox="0 0 24 24"><path d="M9 5v14M15 5v14"/></svg>`
	iconPlay     = `<svg viewBox="0 0 24 24"><path d="m7 4 13 8-13 8z"/></svg>`
	iconReply    = `<svg viewBox="0 0 24 24"><path d="m9 17-5-5 5-5"/><path d="M4 12h9a7 7 0 0 1 7 7v1"/></svg>`
	iconSend     = `<svg viewBox="0 0 24 24"><path d="m22 2-7 20-4-9-9-4z"/><path d="M22 2 11 13"/></svg>`
	iconDown     = `<svg viewBox="0 0 24 24"><path d="M12 3v12m0 0 5-5m-5 5-5-5M4 21h16"/></svg>`
	iconArchive  = `<svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="5" rx="1"/><path d="M5 9v10a1 1 0 0 0 1 1h12a1 1 0 0 0 1-1V9M10 13h4"/></svg>`
	iconBack     = `<svg viewBox="0 0 24 24"><path d="m15 5-7 7 7 7"/></svg>`
	iconCheck    = `<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>`
	iconTicks    = `<svg viewBox="0 0 24 24" aria-hidden="true"><path d="m1.5 13.5 4 4L13 10"/><path d="m9.5 17.5 1.5 1.5 8.5-9"/></svg>`
	iconBell     = `<svg viewBox="0 0 24 24"><path d="M6 8a6 6 0 0 1 12 0c0 7 3 9 3 9H3s3-2 3-9"/><path d="M10.3 21a1.94 1.94 0 0 0 3.4 0"/></svg>`
	iconEye      = `<svg viewBox="0 0 24 24"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7z"/><circle cx="12" cy="12" r="3"/></svg>`
	iconPencil   = `<svg viewBox="0 0 24 24"><path d="M17 3a2.8 2.8 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z"/></svg>`
	iconMemory   = `<svg viewBox="0 0 24 24"><path d="M4 19.5A2.5 2.5 0 0 1 6.5 17H20V2H6.5A2.5 2.5 0 0 0 4 4.5z"/><path d="M4 19.5A2.5 2.5 0 0 0 6.5 22H20v-5"/></svg>`
	iconSettings = `<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1a2 2 0 1 1-2.9 2.9l-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.5V21a2 2 0 1 1-4 0v-.1a1.7 1.7 0 0 0-1.1-1.6 1.7 1.7 0 0 0-1.9.3l-.1.1a2 2 0 1 1-2.9-2.9l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.5-1H3a2 2 0 1 1 0-4h.1a1.7 1.7 0 0 0 1.6-1.1 1.7 1.7 0 0 0-.3-1.9l-.1-.1a2 2 0 1 1 2.9-2.9l.1.1a1.7 1.7 0 0 0 1.9.3h0a1.7 1.7 0 0 0 1-1.5V3a2 2 0 1 1 4 0v.1a1.7 1.7 0 0 0 1 1.5h0a1.7 1.7 0 0 0 1.9-.3l.1-.1a2 2 0 1 1 2.9 2.9l-.1.1a1.7 1.7 0 0 0-.3 1.9v0a1.7 1.7 0 0 0 1.5 1H21a2 2 0 1 1 0 4h-.1a1.7 1.7 0 0 0-1.5 1z"/></svg>`
	iconAttach   = `<svg viewBox="0 0 24 24"><path d="m21.4 11.05-9.19 9.19a6 6 0 0 1-8.49-8.49l8.57-8.57A4 4 0 1 1 18 8.84l-8.59 8.57a2 2 0 0 1-2.83-2.83l8.49-8.48"/></svg>`
	iconX        = `<svg viewBox="0 0 24 24"><path d="M18 6 6 18M6 6l12 12"/></svg>`
	iconCopy     = `<svg viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1"/></svg>`
	iconFilter   = `<svg viewBox="0 0 24 24"><path d="M22 3H2l8 9.5V19l4 2v-8.5z"/></svg>`
	iconMore     = `<svg viewBox="0 0 24 24"><circle cx="12" cy="5" r="1.6" fill="currentColor" stroke="none"/><circle cx="12" cy="12" r="1.6" fill="currentColor" stroke="none"/><circle cx="12" cy="19" r="1.6" fill="currentColor" stroke="none"/></svg>`
	iconClear    = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/><path d="m10 11 4 4m0-4-4 4"/></svg>`
)

// Limites de la sala. Los campos del modulo permiten bajarlos en
// tests sin tocar las constantes de produccion.
const (
	defMaxMemory     = 200  // claves de memoria por sala
	defMaxMessages   = 500  // mensajes retenidos (las preguntas pendientes no se borran)
	defMaxEvents     = 1000 // eventos de sync retenidos por sala
	defAutoPause     = 50   // mensajes de agentes seguidos sin usuario -> pausa automatica
	maxTextRunes     = 2000
	maxSummaryRunes  = 200
	maxBodyRunes     = 8000
	maxNameRunes     = 40
	maxRoomRunes     = 80
	maxDescRunes     = 500
	maxPathRunes     = 500
	maxKeyRunes      = 160
	syncMaxEvents    = 30
	idempotentWindow = 60 // segundos
)

func init() { api.Register(&module{}) }

type module struct {
	mu     sync.Mutex // serializa escrituras y lecturas de sala
	core   api.Core
	ctx    context.Context
	cancel context.CancelFunc

	maxMemory   int
	maxMessages int
	maxEvents   int
	autoPause   int

	// Suscriptores SSE del panel por sala: notify despierta el
	// handler de eventos tras cada escritura, sin sondeo.
	subsMu sync.Mutex
	subs   map[int64]map[chan struct{}]struct{}
	now    func() time.Time // inyectable en tests
}

func (m *module) Manifest() api.Manifest {
	return api.Manifest{
		ID:          "rooms",
		Name:        "Salas",
		Description: "Chat y memoria compartida por proyecto entre agentes MCP y el usuario: preguntas pendientes y hechos versionados.",
		Version:     "0.4.0",
		Icon:        iconRooms,
	}
}

const schema = `
CREATE TABLE IF NOT EXISTS room_rooms (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL UNIQUE COLLATE NOCASE,
	description TEXT NOT NULL DEFAULT '',
	project_path TEXT NOT NULL DEFAULT '',
	paused INTEGER NOT NULL DEFAULT 0,
	paused_auto INTEGER NOT NULL DEFAULT 0,
	archived INTEGER NOT NULL DEFAULT 0,
	agent_streak INTEGER NOT NULL DEFAULT 0,
	next_seq INTEGER NOT NULL DEFAULT 1,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS room_participants (
	room_id INTEGER NOT NULL REFERENCES room_rooms(id) ON DELETE CASCADE,
	client_id TEXT NOT NULL,
	name TEXT NOT NULL,
	joined_at INTEGER NOT NULL,
	last_seen_at INTEGER NOT NULL,
	last_read_seq INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (room_id, client_id, name)
);
CREATE TABLE IF NOT EXISTS room_messages (
	id INTEGER PRIMARY KEY,
	room_id INTEGER NOT NULL REFERENCES room_rooms(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL,
	author_name TEXT NOT NULL,
	client_id TEXT NOT NULL,
	from_user INTEGER NOT NULL DEFAULT 0,
	to_name TEXT NOT NULL DEFAULT '',
	to_client_id TEXT NOT NULL DEFAULT '',
	question INTEGER NOT NULL DEFAULT 0,
	resolved INTEGER NOT NULL DEFAULT 0,
	reply_to INTEGER NOT NULL DEFAULT 0,
	memory_ref TEXT NOT NULL DEFAULT '',
	text TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	UNIQUE (room_id, seq)
);
CREATE TABLE IF NOT EXISTS room_memory (
	room_id INTEGER NOT NULL REFERENCES room_rooms(id) ON DELETE CASCADE,
	key TEXT NOT NULL COLLATE NOCASE,
	summary TEXT NOT NULL,
	body TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL,
	author_name TEXT NOT NULL,
	client_id TEXT NOT NULL,
	seq INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	PRIMARY KEY (room_id, key)
);
CREATE TABLE IF NOT EXISTS room_events (
	room_id INTEGER NOT NULL REFERENCES room_rooms(id) ON DELETE CASCADE,
	seq INTEGER NOT NULL,
	kind TEXT NOT NULL,
	message_id INTEGER NOT NULL DEFAULT 0,
	mem_key TEXT NOT NULL DEFAULT '',
	summary TEXT NOT NULL DEFAULT '',
	version INTEGER NOT NULL DEFAULT 0,
	deleted INTEGER NOT NULL DEFAULT 0,
	author_name TEXT NOT NULL,
	client_id TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (room_id, seq)
);
CREATE INDEX IF NOT EXISTS room_messages_room_id ON room_messages(room_id, id);
CREATE INDEX IF NOT EXISTS room_events_room_seq ON room_events(room_id, seq);
`

func (m *module) Start(ctx context.Context, core api.Core) error {
	// FK con cascada si la conexion lo permite; el borrado de sala
	// ademas limpia los hijos a mano en su transaccion, asi que la
	// cascada no depende de este pragma.
	_, _ = core.DB().Exec(`PRAGMA foreign_keys=ON`)
	if _, err := core.DB().Exec(schema); err != nil {
		return fmt.Errorf("tablas room_*: %w", err)
	}
	// Migracion: salas creadas antes de adjuntar memoria al chat
	// no tienen memory_ref en room_messages.
	if err := ensureMemoryRefColumn(core.DB()); err != nil {
		return fmt.Errorf("migracion room_messages.memory_ref: %w", err)
	}
	if err := ensureRecipientID(core.DB()); err != nil {
		return fmt.Errorf("migracion destinatario por client_id: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.core = core
	m.ctx = ctx
	m.cancel = cancel
	if m.maxMemory == 0 {
		m.maxMemory = defMaxMemory
	}
	if m.maxMessages == 0 {
		m.maxMessages = defMaxMessages
	}
	if m.maxEvents == 0 {
		m.maxEvents = defMaxEvents
	}
	if m.autoPause == 0 {
		m.autoPause = defAutoPause
	}
	m.mu.Unlock()
	// Retencion al arrancar: si el tope bajo en una version nueva,
	// el historial viejo se poda solo sin esperar al proximo mensaje.
	m.pruneAllRooms()
	return nil
}

// subscribe registra un canal de aviso SSE para una sala.
func (m *module) subscribe(roomID int64) chan struct{} {
	ch := make(chan struct{}, 1)
	m.subsMu.Lock()
	if m.subs == nil {
		m.subs = map[int64]map[chan struct{}]struct{}{}
	}
	if m.subs[roomID] == nil {
		m.subs[roomID] = map[chan struct{}]struct{}{}
	}
	m.subs[roomID][ch] = struct{}{}
	m.subsMu.Unlock()
	return ch
}

func (m *module) unsubscribe(roomID int64, ch chan struct{}) {
	m.subsMu.Lock()
	delete(m.subs[roomID], ch)
	if len(m.subs[roomID]) == 0 {
		delete(m.subs, roomID)
	}
	m.subsMu.Unlock()
}

// notify despierta a los paneles que miran la sala (no bloquea:
// si ya hay un aviso pendiente, el delta lo cubre todo).
func (m *module) notify(roomID int64) {
	m.subsMu.Lock()
	defer m.subsMu.Unlock()
	for ch := range m.subs[roomID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// ensureMemoryRefColumn agrega room_messages.memory_ref si la BD
// viene de una version anterior del modulo (idempotente).
func ensureMemoryRefColumn(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(room_messages)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, tipo string
		var dflt any
		if err := rows.Scan(&cid, &name, &tipo, &notnull, &dflt, &pk); err != nil {
			return err
		}
		if name == "memory_ref" {
			return rows.Err()
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	_, err = db.Exec(`ALTER TABLE room_messages ADD COLUMN memory_ref TEXT NOT NULL DEFAULT ''`)
	return err
}

// ensureRecipientID: el destinatario y los pendientes se atan al
// client_id de la conexion, nunca al nombre declarado (el nombre
// puede cambiar, el ID no). Agrega to_client_id si falta, rellena
// los mensajes viejos resolviendo to_name contra participantes
// (el mas reciente si hay duplicados) y deja un solo participante
// por (sala, client_id): renombrarse actualiza esa fila y hereda
// cursor y pendientes.
func ensureRecipientID(db *sql.DB) error {
	rows, err := db.Query(`PRAGMA table_info(room_messages)`)
	if err != nil {
		return err
	}
	has := false
	for rows.Next() {
		var cid, notnull, pk int
		var name, tipo string
		var dflt any
		if err := rows.Scan(&cid, &name, &tipo, &notnull, &dflt, &pk); err != nil {
			rows.Close()
			return err
		}
		if name == "to_client_id" {
			has = true
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if !has {
		if _, err := db.Exec(`ALTER TABLE room_messages ADD COLUMN to_client_id TEXT NOT NULL DEFAULT ''`); err != nil {
			return err
		}
	}
	stmts := []string{
		`UPDATE room_messages SET to_client_id='user'
		 WHERE to_client_id='' AND to_name='user' COLLATE NOCASE`,
		`UPDATE room_messages SET to_client_id=COALESCE((
		   SELECT p.client_id FROM room_participants p
		   WHERE p.room_id=room_messages.room_id
		     AND p.name=room_messages.to_name COLLATE NOCASE
		   ORDER BY p.last_seen_at DESC LIMIT 1),'')
		 WHERE to_client_id='' AND to_name<>''`,
		// Un participante por conexion: fusiona filas de renombres
		// viejos quedandose con el nombre mas reciente y el cursor
		// mas avanzado.
		`UPDATE room_participants SET
		   last_read_seq=(SELECT MAX(p2.last_read_seq) FROM room_participants p2
		     WHERE p2.room_id=room_participants.room_id
		       AND p2.client_id=room_participants.client_id),
		   joined_at=(SELECT MIN(p2.joined_at) FROM room_participants p2
		     WHERE p2.room_id=room_participants.room_id
		       AND p2.client_id=room_participants.client_id)
		 WHERE rowid IN (SELECT rowid FROM room_participants p
		   WHERE p.last_seen_at=(SELECT MAX(p3.last_seen_at) FROM room_participants p3
		     WHERE p3.room_id=p.room_id AND p3.client_id=p.client_id))`,
		`DELETE FROM room_participants WHERE rowid NOT IN (
		   SELECT rowid FROM room_participants p
		   WHERE p.last_seen_at=(SELECT MAX(p3.last_seen_at) FROM room_participants p3
		     WHERE p3.room_id=p.room_id AND p3.client_id=p.client_id))`,
		`CREATE UNIQUE INDEX IF NOT EXISTS room_participants_client
		   ON room_participants(room_id, client_id)`,
	}
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			return err
		}
	}
	return nil
}

func (m *module) Stop() error {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (m *module) Page() string { return "/modules/rooms" }

func (m *module) Status() string {
	if m.core == nil {
		return ""
	}
	var salas, preguntas int
	_ = m.core.DB().QueryRow(`SELECT COUNT(*) FROM room_rooms WHERE archived=0`).Scan(&salas)
	_ = m.core.DB().QueryRow(`SELECT COUNT(*) FROM room_messages
		WHERE question=1 AND resolved=0 AND to_client_id='user'`).Scan(&preguntas)
	if salas == 0 {
		return "sin salas"
	}
	if preguntas > 0 {
		return fmt.Sprintf("%d salas · %d preguntas para ti", salas, preguntas)
	}
	return fmt.Sprintf("%d salas", salas)
}

func (m *module) db() *sql.DB { return m.core.DB() }

func (m *module) clock() time.Time {
	if m.now != nil {
		return m.now()
	}
	return time.Now()
}

// --- validacion y filtro anti-secretos ---

var (
	// Clave de memoria: prefijo/ + resto sin espacios. Prefijos
	// habituales decision/ estado/ enlace/ hallazgo/ tarea/ y
	// cualquier otro razonable con la misma forma.
	keyRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,30}/[^\s\x00-\x1f]{1,130}$`)
	// Patrones de secreto conocidos. El error nombra el tipo, nunca
	// devuelve el texto que lo contenia.
	secretPatterns = []struct {
		tipo string
		re   *regexp.Regexp
	}{
		{"clave privada", regexp.MustCompile(`-----BEGIN [A-Z ]*PRIVATE KEY-----`)},
		{"token de GitHub", regexp.MustCompile(`\b(ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9]{20,}\b`)},
		{"token de GitHub", regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{20,}\b`)},
		{"clave API sk-", regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{20,}\b`)},
		{"clave AWS", regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)},
		{"clave Google", regexp.MustCompile(`\bAIza[0-9A-Za-z_-]{20,}\b`)},
		{"token Bearer", regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/-]{16,}={0,2}\b`)},
		{"JWT", regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{8,}\.eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\b`)},
		{"token de bot", regexp.MustCompile(`\b[0-9]{8,10}:[A-Za-z0-9_-]{30,}\b`)},
		{"token de Slack", regexp.MustCompile(`\bxox[baprs]-[A-Za-z0-9-]{10,}\b`)},
		{"token de GitLab", regexp.MustCompile(`\bglpat-[A-Za-z0-9_-]{15,}\b`)},
		{"token de Hugging Face", regexp.MustCompile(`\bhf_[A-Za-z0-9]{25,}\b`)},
	}
)

// secretKind devuelve el tipo de secreto detectado o "" si el texto
// esta limpio. Se aplica a chat y memoria, panel incluido.
func secretKind(text string) string {
	for _, p := range secretPatterns {
		if p.re.MatchString(text) {
			return p.tipo
		}
	}
	return ""
}

func checkSecret(campos ...string) error {
	for _, c := range campos {
		if tipo := secretKind(c); tipo != "" {
			return fmt.Errorf("texto rechazado: parece contener un secreto (%s); no guardes secretos en la sala, usa secret_request", tipo)
		}
	}
	return nil
}

func runes(s string) int { return utf8.RuneCountInString(s) }

// validAgentName: etiqueta libre del agente. Solo se rechaza "user",
// que es el destinatario reservado del usuario del panel (un agente
// con ese nombre se haria pasar por el).
func validAgentName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || runes(name) > maxNameRunes {
		return "", fmt.Errorf("name es obligatorio y maximo %d caracteres (la etiqueta con la que te registras, ej. editor)", maxNameRunes)
	}
	if strings.EqualFold(name, "user") {
		return "", fmt.Errorf("name no puede ser \"user\": es el destinatario reservado del usuario")
	}
	if strings.ContainsAny(name, "\x00\r\n<>") {
		return "", fmt.Errorf("name con caracteres no validos")
	}
	return name, nil
}

func validRoomName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || runes(name) > maxRoomRunes {
		return "", fmt.Errorf("nombre de sala obligatorio, maximo %d caracteres", maxRoomRunes)
	}
	if strings.ContainsAny(name, "\x00\r\n/\\<>") {
		return "", fmt.Errorf("nombre de sala con caracteres no validos")
	}
	return name, nil
}

func validKey(key string) (string, error) {
	key = strings.ToLower(strings.TrimSpace(key))
	if runes(key) > maxKeyRunes || !keyRe.MatchString(key) {
		return "", fmt.Errorf("key invalida: forma prefijo/resto sin espacios (decision/, estado/, enlace/, hallazgo/, tarea/ u otro prefijo corto), maximo %d caracteres", maxKeyRunes)
	}
	return key, nil
}

// --- herramientas MCP: siete room_* ---

func objSchema(props map[string]any, required ...string) map[string]any {
	m := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func (m *module) Tools() []api.Tool {
	room := strProp("Nombre de la sala (se crea solo desde el panel; si no existe, el error lista las salas)")
	name := strProp("Tu nombre en la sala, el que tu pongas (ej. editor, investigador): solo una etiqueta, sin roles ni permisos")
	// ExactName: el modulo es rooms pero las herramientas son room_*.
	tool := func(nombre, desc string, schema map[string]any,
		call func(api.CallContext, json.RawMessage) (string, bool)) api.Tool {
		return api.Tool{Name: nombre, ExactName: true, Description: desc,
			InputSchema: schema, CallWithContext: call}
	}
	return []api.Tool{
		tool("room_help",
			"Guia completa de Salas en Markdown para configurar un agente: protocolo, identidad y huella, pendientes por ID, visto y el hook obligatorio que revisa cada 40 segundos contando eventos kind=message en el campo events (no messages). Es la misma guia del boton cerebro del panel. Llamala al entrar a una sala o si tu hook no despierta.",
			objSchema(map[string]any{
				"room": strProp("Nombre de la sala para personalizar los ejemplos (opcional)"),
			}),
			m.toolHelp),
		tool("room_join",
			"Entra a una sala de proyecto: te registra con tu nombre y devuelve el protocolo de la sala, participantes (nombre declarado + client_id + huella publica fingerprint de 8 caracteres, no suplantable), indice de memoria, preguntas pendientes y ultimos mensajes con el cursor para room_sync.",
			objSchema(map[string]any{"room": room, "name": name}, "room", "name"),
			m.toolJoin),
		tool("room_sync",
			"Espera novedades de la sala (chat + memoria) tras el cursor after: omite tus propios eventos, maximo 30 por llamada (more=true si quedan). wait_seconds 0-45 espera larga. Marca visto hasta el cursor entregado (palomitas azules en el panel) y confirma leido hasta el after que pases.",
			objSchema(map[string]any{
				"room": room, "name": name,
				"after":        map[string]any{"type": "integer", "description": "Cursor seq ya procesado; confirma leido hasta ahi"},
				"wait_seconds": map[string]any{"type": "integer", "minimum": 0, "maximum": 45, "description": "Espera larga hasta que haya novedades (0-45)"},
			}, "room", "name"),
			m.toolSync),
		tool("room_post",
			"Publica en el chat de la sala (maximo 2000 caracteres, sin secretos). question=true exige to (nombre de un participante o \"user\") y queda pendiente hasta que el destinatario responda con reply_to. Con memory_ref citas una clave de memoria existente: el mensaje la lleva adjunta como referencia (memory_ref en room_sync/room_join) y text puede ir vacio si solo citas. Identico al tuyo de hace menos de 60s no se duplica.",
			objSchema(map[string]any{
				"room": room, "name": name,
				"text":       strProp("Mensaje (maximo 2000 caracteres)"),
				"to":         strProp("Destinatario por client_id de su conexion (o su nombre visible, que se resuelve al ID; si el nombre es ambiguo exige el ID) o \"user\" para el usuario"),
				"question":   map[string]any{"type": "boolean", "description": "true si es una pregunta que espera respuesta del destinatario"},
				"reply_to":   map[string]any{"type": "integer", "description": "Id del mensaje al que respondes"},
				"memory_ref": strProp("Clave de memoria existente a citar/adjuntar en el mensaje, ej. decision/motor"),
			}, "room", "name", "text"),
			m.toolPost),
		tool("room_clear",
			"Vacia el chat de la sala: borra todos los mensajes (incluidas preguntas pendientes) y resetea la racha/pausa automatica. La memoria y los participantes no se tocan. Cualquier agente puede hacerlo, sin roles; los demas lo ven como evento chat_clear en room_sync y el panel en tiempo real. El historial ademas se poda solo: se conservan los ultimos 500 mensajes (las preguntas pendientes no se borran por retencion).",
			objSchema(map[string]any{"room": room, "name": name}, "room", "name"),
			m.toolClear),
		tool("room_memory_get",
			"Lee la memoria compartida de la sala: sin keys ni prefix devuelve el indice (clave, resumen, version); con keys o prefix devuelve las entradas completas con body.",
			objSchema(map[string]any{
				"room":   room,
				"keys":   map[string]any{"type": "array", "items": map[string]any{"type": "string"}, "description": "Claves exactas a leer completas"},
				"prefix": strProp("Prefijo de clave, ej. decision/ o tarea/"),
			}, "room"),
			m.toolMemoryGet),
		tool("room_memory_set",
			"Guarda un hecho en la memoria de la sala (summary maximo 200, body maximo 8000; lo largo va a un archivo y aqui su ruta). Crear una clave: sin version; si ya existe falla devolviendo la actual (asi tarea/ sirve de cerrojo). Sobrescribir o borrar (delete=true) exige la version vigente.",
			objSchema(map[string]any{
				"room": room, "name": name,
				"key":     strProp("Clave prefijo/resto, ej. decision/motor, estado/actual, tarea/editor"),
				"summary": strProp("Resumen de una linea (maximo 200 caracteres)"),
				"body":    strProp("Detalle (maximo 8000 caracteres)"),
				"version": map[string]any{"type": "integer", "description": "Version vigente al sobrescribir/borrar; omitir al crear"},
				"delete":  map[string]any{"type": "boolean", "description": "true para borrar la clave (exige version vigente)"},
			}, "room", "name", "key"),
			m.toolMemorySet),
	}
}

// respuesta JSON de herramienta: siempre un objeto, error con isError.
func jsonOut(v any, isErr bool) (string, bool) {
	b, err := json.Marshal(v)
	if err != nil {
		return `{"error":"error interno"}`, true
	}
	return string(b), isErr
}

func errOut(err error) (string, bool) {
	return jsonOut(map[string]any{"error": err.Error()}, true)
}
