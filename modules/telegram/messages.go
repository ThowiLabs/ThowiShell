package telegram

// Historial de mensajes y URL de consulta.
//
// Todo lo que entra por el long polling y todo lo que sale por
// telegram_send / telegram_send_file (y las respuestas automaticas
// del bot) queda en la tabla propia telegram_messages. Retencion:
// al guardar uno nuevo se borran los viejos que pasen del limite
// (defecto los ultimos 500; configurable en el panel o con
// TELEGRAM_HISTORY_LIMIT en .env, 0 = sin limite) y el historial se
// puede vaciar a mano desde el panel o con telegram_messages_clear.
// De la multimedia solo van file_id y metadatos, nunca el archivo
// (ver files.go). El codigo de /pair se guarda enmascarado, nunca
// en claro.
//
// La URL de consulta se genera desde el panel o por MCP con
// telegram_messages_url: un token largo
// (32 bytes aleatorios) que se muestra una sola vez; en BD solo va
// su hash SHA-256. GET /modules/telegram/messages?token=... no pide
// login y devuelve el historial en JSON para que un hook o un agente
// externo lo lea con cursor (after) y responda por telegram_send
// ignorando lo suyo (direction="out" / from_bot=true). Sin token
// valido responde 404 y hay limite de peticiones y de fallos por IP.

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	claveHashConsulta      = "query_token_hash"
	claveFechaConsulta     = "query_token_created"
	claveExpiraConsulta    = "query_token_expires"
	ttlConsultaDefectoDias = 30
	ttlConsultaMaxDias     = 3650
	claveLimiteHist        = "history_limit"
	limiteMaxConsulta      = 500 // mensajes por respuesta, como maximo
	limiteHistDefecto      = 500 // mensajes conservados si no se configura
	limiteHistMaximo       = 100000

	// Limite por IP del endpoint publico: peticiones totales por
	// minuto (un hook que consulta cada pocos segundos va sobrado) y
	// fallos de token antes de bloquear un rato.
	maxPeticionesConsulta = 300
	ventanaPeticiones     = time.Minute
	maxFallosConsulta     = 30
	ventanaFallos         = 10 * time.Minute
	bloqueoConsulta       = 15 * time.Minute
	maxIPsConsulta        = 4096 // tope del mapa por IP (TS-26)
	maxGlobalConsulta     = 3000 // peticiones/min entre todas las IP

	iconCopiar    = `<svg viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg>`
	iconEnlace    = `<svg viewBox="0 0 24 24"><path d="M10 14a5 5 0 0 0 7.07 0l2.83-2.83a5 5 0 0 0-7.07-7.07L11 5.93"/><path d="M14 10a5 5 0 0 0-7.07 0L4.1 12.83a5 5 0 0 0 7.07 7.07L13 18.07"/></svg>`
	iconRegenerar = `<svg viewBox="0 0 24 24"><path d="M21 12a9 9 0 1 1-2.64-6.36"/><path d="M21 3v6h-6"/></svg>`
	iconRevocar   = `<svg viewBox="0 0 24 24"><path d="M18.36 6.64a9 9 0 1 1-12.72 0"/><path d="M12 2v10"/></svg>`
)

// mensajeGuardado es una fila del historial y su forma en JSON.
// Direction es "in" (lo mando el usuario) u "out" (lo mando el bot);
// FromBot repite lo mismo en booleano para que un agente ignore lo
// suyo sin pensar. Date es la fecha de Telegram (unix) y CreatedAt
// cuando se guardo aqui (unix).
type mensajeGuardado struct {
	ID        int64  `json:"id"`
	UpdateID  int64  `json:"update_id"`
	MessageID int64  `json:"message_id"`
	ChatID    int64  `json:"chat_id"`
	ChatName  string `json:"chat_name"`
	Direction string `json:"direction"`
	FromBot   bool   `json:"from_bot"`
	FromID    int64  `json:"from_id"`
	FromName  string `json:"from_name"`
	Text      string `json:"text"`
	Type      string `json:"type"`
	FileID    string `json:"file_id,omitempty"`
	FileName  string `json:"file_name,omitempty"`
	FileSize  int64  `json:"file_size,omitempty"`
	MimeType  string `json:"mime_type,omitempty"`
	Date      int64  `json:"date"`
	CreatedAt int64  `json:"created_at"`
}

func (m *module) crearTablaMensajes() error {
	_, err := m.core.DB().Exec(`CREATE TABLE IF NOT EXISTS telegram_messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		update_id INTEGER NOT NULL DEFAULT 0,
		message_id INTEGER NOT NULL DEFAULT 0,
		chat_id INTEGER NOT NULL DEFAULT 0,
		chat_name TEXT NOT NULL DEFAULT '',
		direction TEXT NOT NULL CHECK(direction IN ('in','out')),
		from_bot INTEGER NOT NULL DEFAULT 0,
		from_id INTEGER NOT NULL DEFAULT 0,
		from_name TEXT NOT NULL DEFAULT '',
		text TEXT NOT NULL DEFAULT '',
		type TEXT NOT NULL DEFAULT 'text',
		file_id TEXT NOT NULL DEFAULT '',
		file_name TEXT NOT NULL DEFAULT '',
		file_size INTEGER NOT NULL DEFAULT 0,
		mime_type TEXT NOT NULL DEFAULT '',
		date INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL DEFAULT 0);
		CREATE UNIQUE INDEX IF NOT EXISTS telegram_messages_update
			ON telegram_messages(update_id) WHERE update_id>0`)
	if err != nil {
		return err
	}
	// Columnas anadidas despues: en BD viejas no existen todavia.
	for _, col := range []string{
		`ALTER TABLE telegram_messages ADD COLUMN file_size INTEGER NOT NULL DEFAULT 0`,
		`ALTER TABLE telegram_messages ADD COLUMN mime_type TEXT NOT NULL DEFAULT ''`,
	} {
		_, _ = m.core.DB().Exec(col) // si ya existe, error ignorado
	}
	return nil
}

// limiteHistorial: cuantos mensajes se conservan. Manda lo guardado
// en el panel; si no, TELEGRAM_HISTORY_LIMIT de .env; si no, 500.
// 0 = sin limite (no se borra nada solo).
func (m *module) limiteHistorial() int {
	if v := m.get(claveLimiteHist); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	if v := os.Getenv("TELEGRAM_HISTORY_LIMIT"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 {
			return n
		}
	}
	return limiteHistDefecto
}

// podarHistorial borra los mensajes viejos que pasen del limite,
// quedandose con los ultimos. Se llama tras guardar uno nuevo y al
// arrancar (para limpiar historiales de antes de la retencion).
func (m *module) podarHistorial() {
	limite := m.limiteHistorial()
	if limite <= 0 || m.core == nil {
		return
	}
	if _, err := m.core.DB().Exec(`DELETE FROM telegram_messages
		WHERE id NOT IN (SELECT id FROM telegram_messages ORDER BY id DESC LIMIT ?)`,
		limite); err != nil {
		m.core.Logf("telegram: podar historial: %v", err)
	}
}

// vaciarHistorial borra todo el historial y dice cuantos habia.
func (m *module) vaciarHistorial() (int64, error) {
	res, err := m.core.DB().Exec(`DELETE FROM telegram_messages`)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// registrarMensaje guarda una fila. Un entrante repetido (mismo
// update_id si el polling reintenta) se ignora por el indice unico.
// Si la BD falla se anota en el log pero no se tumba el envio ni el
// emparejamiento: el mensaje ya llego o ya salio.
func (m *module) registrarMensaje(msg mensajeGuardado) {
	if m.core == nil {
		return
	}
	ahora := time.Now().Unix()
	if msg.Date == 0 {
		msg.Date = ahora
	}
	if msg.CreatedAt == 0 {
		msg.CreatedAt = ahora
	}
	if msg.Type == "" {
		msg.Type = "text"
	}
	fromBot := 0
	if msg.FromBot {
		fromBot = 1
	}
	_, err := m.core.DB().Exec(`INSERT OR IGNORE INTO telegram_messages
		(update_id,message_id,chat_id,chat_name,direction,from_bot,from_id,from_name,
		 text,type,file_id,file_name,file_size,mime_type,date,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		msg.UpdateID, msg.MessageID, msg.ChatID, msg.ChatName, msg.Direction, fromBot,
		msg.FromID, msg.FromName, msg.Text, msg.Type, msg.FileID, msg.FileName,
		msg.FileSize, msg.MimeType, msg.Date, msg.CreatedAt)
	if err != nil {
		m.core.Logf("telegram: guardar mensaje: %v", err)
		return
	}
	m.podarHistorial()
}

func (m *module) totalMensajes() int64 {
	var n int64
	_ = m.core.DB().QueryRow(`SELECT COUNT(*) FROM telegram_messages`).Scan(&n)
	return n
}

// enmascararPair oculta el codigo de emparejamiento en el historial:
// "/pair 123456" queda como "/pair ******".
func enmascararPair(text string) string {
	trim := strings.TrimSpace(text)
	campos := strings.Fields(trim)
	if len(campos) == 0 {
		return text
	}
	if campos[0] == "/pair" || strings.HasPrefix(campos[0], "/pair@") {
		return "/pair ******"
	}
	return text
}

// nombreChat: como se muestra un chat en el historial.
func nombreChat(chat tgChat) string {
	if chat.Username != "" {
		return "@" + chat.Username
	}
	if chat.Title != "" {
		return chat.Title
	}
	return chat.FirstName
}

func nombreUsuario(u *tgUser) string {
	if u == nil {
		return ""
	}
	if u.Username != "" {
		return "@" + u.Username
	}
	return u.FirstName
}

// mensajeEntrante convierte un update del polling en fila de
// historial: texto o caption, tipo segun el adjunto y su file_id.
func mensajeEntrante(u update) mensajeGuardado {
	msg := u.Message
	texto := msg.Text
	if texto == "" {
		texto = msg.Caption
	}
	salida := mensajeGuardado{
		UpdateID:  u.UpdateID,
		MessageID: msg.MessageID,
		ChatID:    msg.Chat.ID,
		ChatName:  nombreChat(msg.Chat),
		Direction: "in",
		Text:      enmascararPair(texto),
		Type:      "text",
		Date:      msg.Date,
	}
	if msg.From != nil {
		salida.FromID = msg.From.ID
		salida.FromBot = msg.From.IsBot
		salida.FromName = nombreUsuario(msg.From)
	}
	archivo := func(tipo string, a *tgArchivo) {
		salida.Type, salida.FileID, salida.FileName = tipo, a.FileID, a.FileName
		salida.FileSize, salida.MimeType = a.FileSize, a.MimeType
	}
	switch {
	case msg.Document != nil:
		archivo("document", msg.Document)
	case len(msg.Photo) > 0:
		foto := msg.Photo[len(msg.Photo)-1]
		salida.Type, salida.FileID, salida.FileSize = "photo", foto.FileID, foto.FileSize
	case msg.Voice != nil:
		archivo("voice", msg.Voice)
	case msg.Audio != nil:
		archivo("audio", msg.Audio)
	case msg.Video != nil:
		archivo("video", msg.Video)
	case msg.Animation != nil:
		archivo("animation", msg.Animation)
	case msg.Sticker != nil:
		archivo("sticker", msg.Sticker)
	case texto == "":
		salida.Type = "otro"
	}
	return salida
}

// registrarSaliente guarda lo que el bot acaba de enviar.
func (m *module) registrarSaliente(chatID, messageID int64, texto, tipo, fileID, fileName string) {
	chatName := ""
	if id, name, ok := m.pairedChat(); ok && id == chatID {
		chatName = name
	}
	fromName := ""
	m.mu.Lock()
	if m.botName != "" {
		fromName = "@" + m.botName
	}
	m.mu.Unlock()
	m.registrarMensaje(mensajeGuardado{
		MessageID: messageID,
		ChatID:    chatID,
		ChatName:  chatName,
		Direction: "out",
		FromBot:   true,
		FromName:  fromName,
		Text:      texto,
		Type:      tipo,
		FileID:    fileID,
		FileName:  fileName,
	})
}

// --- token de consulta ---

// ttlConsultaDias: defecto del token de consulta. Manda
// TELEGRAM_QUERY_TTL_DAYS si es valido (0 = sin caducidad); si no,
// 30 dias. Un hook tiene un mes para renovar regenerando.
func ttlConsultaDias() int {
	if v := os.Getenv("TELEGRAM_QUERY_TTL_DAYS"); v != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(v)); err == nil && n >= 0 && n <= ttlConsultaMaxDias {
			return n
		}
	}
	return ttlConsultaDefectoDias
}

// generarTokenConsulta crea un token nuevo con el TTL por defecto
// (pisa el anterior: el viejo deja de valer en el acto).
func (m *module) generarTokenConsulta() (string, error) {
	token, _, err := m.generarTokenConsultaConTTL(-1)
	return token, err
}

// generarTokenConsultaConTTL: dias<0 = defecto, 0 = sin caducidad
// (solo si se pide expresamente), >0 = esos dias. Devuelve el
// token en claro (solo se muestra esta vez; en BD va su hash) y
// su caducidad unix (0 = sin caducidad).
func (m *module) generarTokenConsultaConTTL(dias int) (string, int64, error) {
	if dias < 0 {
		dias = ttlConsultaDias()
	}
	if dias > ttlConsultaMaxDias {
		return "", 0, fmt.Errorf("ttl_days maximo %d", ttlConsultaMaxDias)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", 0, err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	ahora := time.Now()
	var expires int64
	if dias > 0 {
		expires = ahora.Add(time.Duration(dias) * 24 * time.Hour).Unix()
	}
	m.set(claveHashConsulta, hex.EncodeToString(sum[:]))
	m.set(claveFechaConsulta, strconv.FormatInt(ahora.Unix(), 10))
	m.set(claveExpiraConsulta, strconv.FormatInt(expires, 10))
	return token, expires, nil
}

// migrarCaducidadConsulta: tokens de antes del TTL no mueren al
// actualizar; se les da el TTL por defecto desde ahora para que
// el hook siga vivo y haya margen de renovar.
func (m *module) migrarCaducidadConsulta() {
	if m.get(claveHashConsulta) == "" || m.get(claveExpiraConsulta) != "" {
		return
	}
	var expires int64
	if dias := ttlConsultaDias(); dias > 0 {
		expires = time.Now().Add(time.Duration(dias) * 24 * time.Hour).Unix()
	}
	m.set(claveExpiraConsulta, strconv.FormatInt(expires, 10))
}

// consultaInfo: creada, caducidad (0 = sin caducidad) y si sigue
// activa (hay token y no caduco).
func (m *module) consultaInfo() (int64, int64, bool) {
	if m.get(claveHashConsulta) == "" {
		return 0, 0, false
	}
	creada, _ := strconv.ParseInt(m.get(claveFechaConsulta), 10, 64)
	expires, _ := strconv.ParseInt(m.get(claveExpiraConsulta), 10, 64)
	if expires > 0 && time.Now().Unix() > expires {
		return creada, expires, false
	}
	return creada, expires, true
}

func (m *module) consultaActiva() (int64, bool) {
	creada, _, activa := m.consultaInfo()
	return creada, activa
}

// tokenConsultaValido compara el hash del token recibido con el
// guardado en tiempo constante y exige que no haya caducado.
// Sin URL generada, nunca vale.
func (m *module) tokenConsultaValido(token string) bool {
	sum := sha256.Sum256([]byte(token))
	guardado, err := hex.DecodeString(m.get(claveHashConsulta))
	if err != nil || len(guardado) != len(sum) || token == "" {
		_ = subtle.ConstantTimeCompare(sum[:], make([]byte, len(sum)))
		return false
	}
	if subtle.ConstantTimeCompare(sum[:], guardado) != 1 {
		return false
	}
	expires, _ := strconv.ParseInt(m.get(claveExpiraConsulta), 10, 64)
	return expires == 0 || time.Now().Unix() <= expires
}

// --- limite por IP ---

type registroIP struct {
	peticiones     []time.Time
	fallos         []time.Time
	bloqueadoHasta time.Time
}

type limitadorConsulta struct {
	mu     sync.Mutex
	porIP  map[string]*registroIP
	global []time.Time
	ahora  func() time.Time
}

func (m *module) limitador() *limitadorConsulta {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.limite == nil {
		m.limite = &limitadorConsulta{porIP: map[string]*registroIP{}, ahora: time.Now}
	}
	return m.limite
}

func podar(ts []time.Time, desde time.Time) []time.Time {
	i := 0
	for i < len(ts) && !ts[i].After(desde) {
		i++
	}
	return ts[i:]
}

// registroPara devuelve el registro de la IP sin que el mapa
// crezca sin tope (TS-26): con el mapa lleno se podan las IPs
// inactivas y, si aun asi no hay hueco, las IPs nuevas comparten
// un registro desborde (cuentan juntas, no se les regala limite).
func (l *limitadorConsulta) registroPara(ip string, ahora time.Time) *registroIP {
	if r := l.porIP[ip]; r != nil {
		return r
	}
	if len(l.porIP) >= maxIPsConsulta {
		for k, r := range l.porIP {
			if k == "__desborde__" {
				continue
			}
			if ahora.After(r.bloqueadoHasta) &&
				len(podar(r.peticiones, ahora.Add(-ventanaPeticiones))) == 0 &&
				len(podar(r.fallos, ahora.Add(-ventanaFallos))) == 0 {
				delete(l.porIP, k)
			}
		}
	}
	if len(l.porIP) >= maxIPsConsulta {
		ip = "__desborde__"
		if r := l.porIP[ip]; r != nil {
			return r
		}
	}
	r := &registroIP{}
	l.porIP[ip] = r
	return r
}

// permitir cuenta la peticion y dice si puede seguir; si no, cuanto
// esperar. Bloqueo por fallos, techo por IP y techo global.
func (l *limitadorConsulta) permitir(ip string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ahora := l.ahora()
	l.global = podar(l.global, ahora.Add(-ventanaPeticiones))
	if len(l.global) >= maxGlobalConsulta {
		return l.global[0].Add(ventanaPeticiones).Sub(ahora), false
	}
	r := l.registroPara(ip, ahora)
	if ahora.Before(r.bloqueadoHasta) {
		return r.bloqueadoHasta.Sub(ahora), false
	}
	r.peticiones = podar(r.peticiones, ahora.Add(-ventanaPeticiones))
	if len(r.peticiones) >= maxPeticionesConsulta {
		return r.peticiones[0].Add(ventanaPeticiones).Sub(ahora), false
	}
	r.peticiones = append(r.peticiones, ahora)
	l.global = append(l.global, ahora)
	return 0, true
}

func (l *limitadorConsulta) registrarFallo(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	ahora := l.ahora()
	r := l.registroPara(ip, ahora)
	r.fallos = append(podar(r.fallos, ahora.Add(-ventanaFallos)), ahora)
	if len(r.fallos) >= maxFallosConsulta {
		r.bloqueadoHasta = ahora.Add(bloqueoConsulta)
		r.fallos = nil
	}
}

func (l *limitadorConsulta) registrarExito(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.porIP[ip]; r != nil {
		r.fallos = nil
	} else if r := l.porIP["__desborde__"]; r != nil && len(l.porIP) >= maxIPsConsulta {
		r.fallos = nil
	}
}

// ipCliente: IP real segun TRUST_PROXY del nucleo (TS-26, mismo
// criterio que el login, TS-02): las cabeceras de proxy solo se
// leen si la conexion directa viene de un proxy confiable
// (auto = loopback; lista = proxies exactos). Antes bastaba un
// par privado para falsificar la IP con CF-Connecting-IP/XFF y
// evadir el limite. Sin nucleo, manda la IP de la conexion.
func (m *module) ipCliente(r *http.Request) string {
	if m.core != nil {
		return m.core.ClientIP(r)
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return strings.Trim(host, "[]")
}

// --- endpoint publico de consulta ---

type respuestaConsulta struct {
	Messages   []mensajeGuardado `json:"messages"`
	NextCursor int64             `json:"next_cursor"`
	HasMore    bool              `json:"has_more"`
	Count      int               `json:"count"`
}

const columnasMensaje = `id,update_id,message_id,chat_id,chat_name,direction,from_bot,
	from_id,from_name,text,type,file_id,file_name,file_size,mime_type,date,created_at`

func escanearMensajes(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]mensajeGuardado, error) {
	out := []mensajeGuardado{}
	for rows.Next() {
		var msg mensajeGuardado
		var fromBot int
		if err := rows.Scan(&msg.ID, &msg.UpdateID, &msg.MessageID, &msg.ChatID,
			&msg.ChatName, &msg.Direction, &fromBot, &msg.FromID, &msg.FromName,
			&msg.Text, &msg.Type, &msg.FileID, &msg.FileName, &msg.FileSize,
			&msg.MimeType, &msg.Date, &msg.CreatedAt); err != nil {
			return nil, err
		}
		msg.FromBot = fromBot != 0
		out = append(out, msg)
	}
	return out, rows.Err()
}

// mensajesPublicos: GET /modules/telegram/messages?token=...
// Sin after devuelve los ultimos `limit` (defecto y maximo 500) en
// orden cronologico; con after=<cursor> devuelve los siguientes a
// ese cursor, tambien en orden, para que un hook guarde next_cursor
// y no pierda ni repita mensajes. Sin token valido: 404.
func (m *module) mensajesPublicos(w http.ResponseWriter, r *http.Request) {
	ip := m.ipCliente(r)
	lim := m.limitador()
	if espera, ok := lim.permitir(ip); !ok {
		segundos := int(espera.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(segundos))
		http.Error(w, "demasiadas peticiones", http.StatusTooManyRequests)
		return
	}
	token := r.URL.Query().Get("token")
	if token == "" {
		if resto, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
			token = strings.TrimSpace(resto)
		}
	}
	if !m.tokenConsultaValido(token) {
		lim.registrarFallo(ip)
		http.NotFound(w, r)
		return
	}
	lim.registrarExito(ip)

	q := r.URL.Query()
	limit := limiteMaxConsulta
	if s := q.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			errorConsulta(w, "limit debe ser un entero entre 1 y 500")
			return
		}
		if n < limit {
			limit = n
		}
	}
	var mensajes []mensajeGuardado
	var nextCursor int64
	hasMore := false
	if q.Has("after") {
		after, err := strconv.ParseInt(q.Get("after"), 10, 64)
		if err != nil || after < 0 {
			errorConsulta(w, "after debe ser el cursor (next_cursor) de la respuesta anterior")
			return
		}
		rows, err := m.core.DB().Query(`SELECT `+columnasMensaje+` FROM telegram_messages
			WHERE id>? ORDER BY id ASC LIMIT ?`, after, limit+1)
		if err != nil {
			errorConsulta(w, "no se pudo leer el historial")
			return
		}
		mensajes, err = escanearMensajes(rows)
		rows.Close()
		if err != nil {
			errorConsulta(w, "no se pudo leer el historial")
			return
		}
		if len(mensajes) > limit {
			hasMore = true
			mensajes = mensajes[:limit]
		}
		nextCursor = after
		if len(mensajes) > 0 {
			nextCursor = mensajes[len(mensajes)-1].ID
		}
	} else {
		rows, err := m.core.DB().Query(`SELECT `+columnasMensaje+` FROM telegram_messages
			ORDER BY id DESC LIMIT ?`, limit)
		if err != nil {
			errorConsulta(w, "no se pudo leer el historial")
			return
		}
		mensajes, err = escanearMensajes(rows)
		rows.Close()
		if err != nil {
			errorConsulta(w, "no se pudo leer el historial")
			return
		}
		for i, j := 0, len(mensajes)-1; i < j; i, j = i+1, j-1 {
			mensajes[i], mensajes[j] = mensajes[j], mensajes[i]
		}
		if len(mensajes) > 0 {
			nextCursor = mensajes[len(mensajes)-1].ID
		}
	}
	if mensajes == nil {
		mensajes = []mensajeGuardado{}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(respuestaConsulta{
		Messages: mensajes, NextCursor: nextCursor, HasMore: hasMore, Count: len(mensajes),
	})
}

func errorConsulta(w http.ResponseWriter, texto string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusBadRequest)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": texto})
}

// --- panel: tarjeta y acciones de la URL de consulta ---

func (m *module) tarjetaConsulta(csrf string) string {
	creada, expira, activa := m.consultaInfo()
	var b strings.Builder
	b.WriteString(`<div class="card"><h2>Historial y URL de consulta</h2>`)
	limite := m.limiteHistorial()
	retencion := "sin limite"
	if limite > 0 {
		retencion = "se conservan los ultimos " + strconv.Itoa(limite)
	}
	b.WriteString(`<p class="muted">Se guarda lo que entra y sale por el bot (` +
		strconv.FormatInt(m.totalMensajes(), 10) +
		` mensajes, ` + retencion + `; al llegar uno nuevo se borran los viejos que sobren). De la multimedia solo se guarda el file_id, nunca el archivo. La URL de consulta deja leer ese historial en JSON sin login, para un hook o agente externo; el token solo se muestra al generarla, caduca a los ` + strconv.Itoa(ttlConsultaDias()) + ` dias (TELEGRAM_QUERY_TTL_DAYS) y tambien vale en cabecera Authorization: Bearer.</p>`)
	if activa {
		fecha := ""
		if creada > 0 {
			fecha = ` <span class="muted">desde el ` + time.Unix(creada, 0).Format("2006-01-02 15:04") + `</span>`
		}
		if expira > 0 {
			fecha += ` <span class="muted">caduca el ` + time.Unix(expira, 0).Format("2006-01-02") + `</span>`
		} else {
			fecha += ` <span class="muted">sin caducidad</span>`
		}
		b.WriteString(`<p><span class="badge ok">URL activa</span>` + fecha + `</p>`)
	} else if expira > 0 {
		b.WriteString(`<p><span class="badge">URL caducada</span> <span class="muted">el ` +
			time.Unix(expira, 0).Format("2006-01-02") + `; genera otra para renovar el hook</span></p>`)
	} else {
		b.WriteString(`<p><span class="badge">Sin URL</span></p>`)
	}
	b.WriteString(`<div class="dialog-actions" style="justify-content:flex-start">`)
	if !activa {
		b.WriteString(`<form method="post" action="/modules/telegram/query" style="display:inline">` +
			`<input type="hidden" name="_csrf" value="` + csrf + `">` +
			`<button class="btn" type="submit">` + iconEnlace + `Generar URL</button></form>`)
	} else {
		b.WriteString(m.core.ConfirmButton("/modules/telegram/query",
			"Regenerar URL de consulta",
			"La URL actual dejara de valer en el acto y se mostrara una nueva una sola vez. Quien use la anterior (hook o agente) tendra que actualizarla.",
			"Regenerar URL", iconRegenerar, "ghost"))
		b.WriteString(m.core.ConfirmButton("/modules/telegram/query/revoke",
			"Revocar URL de consulta",
			"La URL dejara de responder y nadie podra leer el historial hasta generar otra. El historial guardado no se borra.",
			"Revocar URL", iconRevocar, "danger"))
	}
	b.WriteString(`<button class="btn ghost" type="button" data-open-modal="modal-telegram-limite">` +
		iconRegenerar + `Limite del historial</button>`)
	b.WriteString(m.core.ConfirmButton("/modules/telegram/history/clear",
		"Vaciar historial de Telegram",
		"Se borraran todos los mensajes guardados del historial. La URL de consulta y el emparejamiento no se tocan. No se puede deshacer.",
		"Vaciar historial", iconRevocar, "danger"))
	b.WriteString(`</div>`)
	b.WriteString(m.core.Modal("modal-telegram-limite", "Limite del historial", false,
		`<form method="post" action="/modules/telegram/history/limit">`+
			`<input type="hidden" name="_csrf" value="`+csrf+`">`+
			`<label>Mensajes que se conservan (0 = sin limite)</label>`+
			`<input name="limit" type="number" min="0" max="`+strconv.Itoa(limiteHistMaximo)+
			`" value="`+strconv.Itoa(limite)+`" required>`+
			`<p class="muted">Al guardar, los mensajes viejos que pasen del limite se borran en el acto.</p>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">Guardar limite</button></div></form>`))
	b.WriteString(`</div>`)
	return b.String()
}

// guardarLimiteHistorial: POST del modal de limite. Al bajarlo, la
// poda se aplica en el acto.
func (m *module) guardarLimiteHistorial(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.Atoi(strings.TrimSpace(r.FormValue("limit")))
	if err != nil || n < 0 || n > limiteHistMaximo {
		m.redirect(w, r, "", "El limite debe ser un entero entre 0 (sin limite) y "+
			strconv.Itoa(limiteHistMaximo)+".")
		return
	}
	m.set(claveLimiteHist, strconv.Itoa(n))
	m.podarHistorial()
	if n == 0 {
		m.redirect(w, r, "Historial sin limite: ya no se borra nada solo.", "")
		return
	}
	m.redirect(w, r, "Se conservan los ultimos "+strconv.Itoa(n)+" mensajes.", "")
}

func (m *module) vaciarHistorialPanel(w http.ResponseWriter, r *http.Request) {
	n, err := m.vaciarHistorial()
	if err != nil {
		m.redirect(w, r, "", "No se pudo vaciar: "+err.Error())
		return
	}
	m.redirect(w, r, "Historial vaciado ("+strconv.FormatInt(n, 10)+" mensajes borrados).", "")
}

// toolMessagesClear es telegram_messages_clear: vacia el historial.
func (m *module) toolMessagesClear(raw json.RawMessage) (string, bool) {
	n, err := m.vaciarHistorial()
	if err != nil {
		return "no se pudo vaciar el historial: " + err.Error(), true
	}
	out, _ := json.Marshal(map[string]any{"ok": true, "deleted": n,
		"nota": "Historial de Telegram vaciado. Los mensajes nuevos se seguiran guardando con la retencion configurada."})
	return string(out), false
}

// modalConsulta muestra la URL recien generada, una sola vez, con
// boton de copiar (palomita temporal del panel).
func (m *module) modalConsulta(urlConsulta string) string {
	if urlConsulta == "" {
		return ""
	}
	return m.core.Modal("modal-telegram-consulta", "URL de consulta", true,
		`<label>URL con token (se muestra una sola vez)</label>`+
			`<input readonly value="`+html.EscapeString(urlConsulta)+`">`+
			`<p class="muted">Guardala ahora: no se volvera a mostrar. Quien la tenga puede leer el historial completo de Telegram hasta que caduque (30 dias por defecto) o la revoques.</p>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cerrar</button>`+
			`<button class="btn" type="button" title="Copiar URL" aria-label="Copiar URL" data-copy="`+
			html.EscapeString(urlConsulta)+`">`+iconCopiar+`Copiar URL</button></div>`)
}

// generarConsulta genera o regenera el token y pinta el panel con el
// modal de la URL. Nunca redirige con el token en la URL: saldria en
// el historial del navegador y en logs.
func (m *module) generarConsulta(w http.ResponseWriter, r *http.Request) {
	token, err := m.generarTokenConsulta()
	if err != nil {
		m.render(w, r, "", "No se pudo generar la URL: "+err.Error(), "")
		return
	}
	base := strings.TrimSuffix(m.core.PublicBase(r), "/")
	urlConsulta := base + "/modules/telegram/messages?token=" + token
	m.render(w, r, "URL de consulta generada. Copiala ahora: no se volvera a mostrar.", "", urlConsulta)
}

func (m *module) revocarTokenConsulta() {
	m.set(claveHashConsulta, "")
	m.set(claveFechaConsulta, "0")
	m.set(claveExpiraConsulta, "0")
}

func (m *module) revocarConsulta(w http.ResponseWriter, r *http.Request) {
	m.revocarTokenConsulta()
	m.redirect(w, r, "URL de consulta revocada.", "")
}

// toolMessagesURL es telegram_messages_url: el cliente MCP genera,
// regenera o revoca la URL de consulta sin pasar por el panel.
// Devuelve la URL completa una sola vez (en BD solo va el hash).
func (m *module) toolMessagesURL(raw json.RawMessage) (string, bool) {
	var args struct {
		Action  string `json:"action"`
		Base    string `json:"base"`
		TTLDays *int   `json:"ttl_days"`
	}
	_ = json.Unmarshal(raw, &args)
	if args.Action == "revoke" {
		m.revocarTokenConsulta()
		out, _ := json.Marshal(map[string]any{"ok": true, "revoked": true,
			"nota": "URL de consulta revocada: ya no responde. Genera otra con telegram_messages_url."})
		return string(out), false
	}
	if args.Action != "" && args.Action != "generate" {
		return "action debe ser generate o revoke", true
	}
	base := strings.TrimSuffix(strings.TrimSpace(args.Base), "/")
	if base == "" {
		var err error
		base, err = m.core.EnsurePublicBase("telegram-consulta")
		if err != nil {
			return "no se pudo obtener una base publica para la URL: " + err.Error() +
				". Pasa base con tu dominio o configura APP_URL.", true
		}
		base = strings.TrimSuffix(base, "/")
	}
	dias := -1
	if args.TTLDays != nil {
		dias = *args.TTLDays
		if dias < 0 || dias > ttlConsultaMaxDias {
			return "ttl_days debe ser 0 (sin caducidad) o un entero de dias hasta " + strconv.Itoa(ttlConsultaMaxDias), true
		}
	}
	token, expires, err := m.generarTokenConsultaConTTL(dias)
	if err != nil {
		return "no se pudo generar la URL: " + err.Error(), true
	}
	nota := "URL secreta, se muestra una sola vez y pisa la anterior. " +
		"GET devuelve JSON con los ultimos 500; usa after=<next_cursor> para solo nuevos " +
		"e ignora direction=out/from_bot para no responderte a ti mismo. " +
		"El token tambien vale en cabecera Authorization: Bearer (sin token en la URL). " +
		"Revocala con telegram_messages_url action=revoke."
	if expires > 0 {
		nota += " Caduca el " + time.Unix(expires, 0).Format("2006-01-02") + ": regenera antes para renovar el hook."
	} else {
		nota += " Sin caducidad (ttl_days=0)."
	}
	out, _ := json.Marshal(map[string]any{
		"ok":      true,
		"url":     base + "/modules/telegram/messages?token=" + token,
		"token":   token,
		"expires": expires,
		"nota":    nota,
	})
	return string(out), false
}
