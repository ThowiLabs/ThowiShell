// Modulo Telegram: enviar mensajes y archivos a un chat emparejado.
//
// El token del bot vive como secreto permanente TELEGRAM_BOT_TOKEN
// (se pega en el panel o se pide con secret_request; nunca se ve).
// El emparejamiento: el panel genera un codigo de 6 digitos (10 min)
// y el usuario manda "/pair 123456" al bot; el chat queda guardado
// en la tabla telegram_state y es el destino de telegram_send y
// telegram_send_file. Un hilo en segundo plano hace long polling de
// getUpdates (sin webhook ni puertos): escucha el /pair y guarda
// solo lo entrante del chat emparejado en el historial
// telegram_messages, igual que lo saliente; otros remitentes se
// ignoran en silencio. Ese historial se puede leer sin login con la URL de
// consulta con token, generable desde el panel o por MCP con
// telegram_messages_url (ver messages.go).
package telegram

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/thowishell/modules/api"
)

const (
	secretName  = "TELEGRAM_BOT_TOKEN"
	pairTTL     = 10 * time.Minute
	pairMaxTry  = 5        // intentos de /pair por codigo antes de invalidarlo
	maxFileSize = 50 << 20 // limite de la Bot API para bots
	icon        = `<svg viewBox="0 0 24 24"><path d="m22 2-7 20-4-9-9-4Z"/><path d="M22 2 11 13"/></svg>`
)

func init() {
	api.Register(&module{apiBase: "https://api.telegram.org", client: &http.Client{Timeout: 35 * time.Second}})
}

type module struct {
	mu      sync.Mutex
	core    api.Core
	cancel  context.CancelFunc
	apiBase string
	client  *http.Client
	botName string // cache de getMe para el panel
	limite  *limitadorConsulta
}

func (m *module) Manifest() api.Manifest {
	return api.Manifest{
		ID:          "telegram",
		Name:        "Telegram",
		Description: "Envia mensajes y archivos a tu chat de Telegram emparejado y guarda el historial entrante y saliente.",
		Version:     "0.3.0",
		Icon:        icon,
	}
}

func (m *module) Start(ctx context.Context, core api.Core) error {
	if _, err := core.DB().Exec(`CREATE TABLE IF NOT EXISTS telegram_state (key TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return fmt.Errorf("tabla telegram_state: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.core = core
	m.cancel = cancel
	m.mu.Unlock()
	if err := m.crearTablaMensajes(); err != nil {
		return fmt.Errorf("tabla telegram_messages: %w", err)
	}
	if err := m.crearTablaEnlacesArchivo(); err != nil {
		return fmt.Errorf("tabla telegram_file_links: %w", err)
	}
	m.migrarCaducidadConsulta() // token viejo: TTL desde ahora, sin romper el hook
	m.podarHistorial()          // limpia historiales de antes de la retencion
	go m.poll(ctx)
	return nil
}

func (m *module) Stop() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	return nil
}

func (m *module) Page() string { return "/modules/telegram" }

func (m *module) Routes() []api.Route {
	return []api.Route{
		{Method: "GET", Path: "/modules/telegram", Handler: m.page},
		{Method: "POST", Path: "/modules/telegram/token", Handler: m.saveToken},
		{Method: "POST", Path: "/modules/telegram/token/delete", Handler: m.deleteToken},
		{Method: "POST", Path: "/modules/telegram/pair", Handler: m.newPairCode},
		{Method: "POST", Path: "/modules/telegram/unpair", Handler: m.unpair},
		{Method: "POST", Path: "/modules/telegram/query", Handler: m.generarConsulta},
		{Method: "POST", Path: "/modules/telegram/query/revoke", Handler: m.revocarConsulta},
		{Method: "POST", Path: "/modules/telegram/history/limit", Handler: m.guardarLimiteHistorial},
		{Method: "POST", Path: "/modules/telegram/history/clear", Handler: m.vaciarHistorialPanel},
		// Publica sin sesion: la protege su token (hash en BD, 404 si
		// no vale, limite por IP). Ver messages.go.
		{Method: "GET", Path: "/modules/telegram/messages", Public: true, Handler: m.mensajesPublicos},
		// Publica sin sesion: dtoken temporal o token de consulta.
		// Transmite la multimedia desde Telegram sin almacenarla.
		{Method: "GET", Path: "/modules/telegram/file", Public: true, Handler: m.archivoPublico},
	}
}

func (m *module) Tools() []api.Tool {
	str := map[string]any{"type": "string"}
	return []api.Tool{
		{Name: "telegram_send",
			Description: "Envia un mensaje de texto al chat de Telegram emparejado (modulo Telegram). Usalo para avisar al usuario de algo importante, responderle por Telegram o cuando te pida mandarle algo por Telegram. Lo enviado y lo que el usuario escriba al bot queda en el historial del modulo. Si falta el token del bot o el emparejamiento, el error dice que falta: no lo inventes, pide al usuario que lo configure en el panel Modulos > Telegram.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"text": str}, "required": []string{"text"}},
			Call:        m.toolSend},
		{Name: "telegram_send_file",
			Description: "Envia un archivo (hasta 50 MiB) al chat de Telegram emparejado como documento, con caption opcional. Usalo para entregarle al usuario un archivo por Telegram cuando te lo pida.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"path": str, "caption": str}, "required": []string{"path"}},
			Call:        m.toolSendFile},
		{Name: "telegram_messages_url",
			Description: "Genera o regenera la URL de consulta del historial de Telegram y devuelve la URL completa con token (GET sin login, JSON con los ultimos 500 mensajes, parametros after=<cursor> y limit hasta 500; direction in/out y from_bot para ignorar lo que mando el bot). El token caduca a los 30 dias por defecto (ttl_days para cambiarlo, 0 = sin caducidad solo si se pide expresamente; TELEGRAM_QUERY_TTL_DAYS cambia el defecto) y tambien vale en cabecera Authorization: Bearer sin ponerlo en la URL. Usala para montar un hook que lea lo que el usuario escribe al bot y responda con telegram_send. Generar pisa la URL anterior: la vieja deja de valer en el acto. Con action=revoke la revoca sin generar otra. La URL es secreta: no la publiques ni la compartas fuera de tu hook. base opcional fuerza la base (ej. tu dominio); si no, usa APP_URL, un tunel activo o crea uno.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"action":   map[string]any{"type": "string", "enum": []string{"generate", "revoke"}},
				"base":     str,
				"ttl_days": map[string]any{"type": "integer"}}},
			Call: m.toolMessagesURL},
		{Name: "telegram_messages_clear",
			Description: "Vacia el historial de mensajes de Telegram guardado en ThowiShell y dice cuantos borro. El historial se poda solo segun la retencion (defecto ultimos 500, configurable en el panel Modulos > Telegram); usa esto solo si el usuario pide borrarlo todo o para empezar de cero. No toca el emparejamiento ni la URL de consulta.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Call:        m.toolMessagesClear},
		{Name: "telegram_download_file",
			Description: "Descarga la multimedia que mandaron al bot (foto, documento, audio, video, voz) sin que ThowiShell la almacene: pasa id (el id del mensaje en el historial de la URL de consulta) o file_id, y devuelve un enlace temporal de 1 hora; al abrirlo, ThowiShell pide el archivo a Telegram en ese momento (getFile) y lo transmite tal cual, sin guardarlo en disco. Descarga ese enlace con curl o tu cliente HTTP. Limite de la Bot API: 20 MiB por archivo. base opcional fuerza la base del enlace.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"id":      map[string]any{"type": "integer"},
				"file_id": str,
				"base":    str}},
			Call: m.toolDownloadFile},
	}
}

func (m *module) Status() string {
	if _, err := m.token(); err != nil {
		return "sin token"
	}
	if _, name, ok := m.pairedChat(); ok {
		if name != "" {
			return "emparejado con " + name
		}
		return "emparejado"
	}
	return "sin emparejar"
}

// --- estado persistido ---

func (m *module) get(key string) string {
	var v string
	_ = m.core.DB().QueryRow(`SELECT value FROM telegram_state WHERE key=?`, key).Scan(&v)
	return v
}

func (m *module) set(key, value string) {
	_, _ = m.core.DB().Exec(`INSERT INTO telegram_state(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
}

func (m *module) token() (string, error) {
	tok, err := m.core.Secret(secretName)
	if err != nil || strings.TrimSpace(tok) == "" {
		return "", fmt.Errorf("falta el token del bot de Telegram: pegalo en el panel Modulos > Telegram (crea el bot con @BotFather) o pidelo con secret_request %s", secretName)
	}
	return strings.TrimSpace(tok), nil
}

func (m *module) pairedChat() (int64, string, bool) {
	id, err := strconv.ParseInt(m.get("chat_id"), 10, 64)
	if err != nil || id == 0 {
		return 0, "", false
	}
	return id, m.get("chat_name"), true
}

// --- Bot API ---

type apiResponse struct {
	OK          bool            `json:"ok"`
	Description string          `json:"description"`
	Result      json.RawMessage `json:"result"`
}

// reBotToken caza el token en URLs de la Bot API (bot<token>/metodo
// y file/bot<token>/ruta) dentro de errores de red: http.Client los
// incluye tal cual y acabarian en logs y salidas MCP.
var reBotToken = regexp.MustCompile(`bot[^/\s"']+`)

// sinToken redacta el token del bot de un texto de error.
func sinToken(texto, tok string) string {
	if tok != "" {
		texto = strings.ReplaceAll(texto, tok, "***")
	}
	return reBotToken.ReplaceAllString(texto, "bot***")
}

func errSinToken(err error, tok string) error {
	return fmt.Errorf("%s", sinToken(err.Error(), tok))
}

func (m *module) call(ctx context.Context, method string, payload any, out any) error {
	tok, err := m.token()
	if err != nil {
		return err
	}
	body, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		m.apiBase+"/bot"+tok+"/"+method, bytes.NewReader(body))
	if err != nil {
		return errSinToken(err, tok)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return fmt.Errorf("Telegram no responde: %s", sinToken(err.Error(), tok))
	}
	defer resp.Body.Close()
	return decodeAPI(resp, out)
}

func decodeAPI(resp *http.Response, out any) error {
	var ar apiResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&ar); err != nil {
		return fmt.Errorf("respuesta de Telegram ilegible (HTTP %d)", resp.StatusCode)
	}
	if !ar.OK {
		desc := ar.Description
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("Telegram: %s", desc)
	}
	if out != nil {
		return json.Unmarshal(ar.Result, out)
	}
	return nil
}

func (m *module) sendMessage(ctx context.Context, chatID int64, text string) (int64, error) {
	var res struct {
		MessageID int64 `json:"message_id"`
	}
	err := m.call(ctx, "sendMessage", map[string]any{"chat_id": chatID, "text": text}, &res)
	if err == nil {
		m.registrarSaliente(chatID, res.MessageID, text, "text", "", "")
	}
	return res.MessageID, err
}

// destino resuelve token + chat o devuelve el error claro de que falta.
func (m *module) destino() (int64, error) {
	if _, err := m.token(); err != nil {
		return 0, err
	}
	chatID, _, ok := m.pairedChat()
	if !ok {
		return 0, fmt.Errorf("Telegram sin emparejar: genera el codigo en el panel Modulos > Telegram y manda /pair CODIGO al bot")
	}
	return chatID, nil
}

func (m *module) toolSend(raw json.RawMessage) (string, bool) {
	var args struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Text) == "" {
		return "text es obligatorio", true
	}
	chatID, err := m.destino()
	if err != nil {
		return err.Error(), true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Telegram corta en 4096 caracteres por mensaje: trocea.
	runes := []rune(args.Text)
	var lastID int64
	for len(runes) > 0 {
		n := 4096
		if len(runes) < n {
			n = len(runes)
		}
		id, err := m.sendMessage(ctx, chatID, string(runes[:n]))
		if err != nil {
			return err.Error(), true
		}
		lastID = id
		runes = runes[n:]
	}
	out, _ := json.Marshal(map[string]any{"ok": true, "chat_id": chatID, "message_id": lastID})
	return string(out), false
}

func (m *module) toolSendFile(raw json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		Caption string `json:"caption"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Path) == "" {
		return "path es obligatorio", true
	}
	if len([]rune(args.Caption)) > 1024 {
		return "caption demasiado largo (max 1024 caracteres)", true
	}
	chatID, err := m.destino()
	if err != nil {
		return err.Error(), true
	}
	// Solo archivo regular con tope, abierto sin bloquear (un FIFO
	// colgaria) y transmitido en streaming: nunca todo a RAM ni
	// mas de 50 MiB aunque el archivo crezca tras el fstat.
	f, info, err := openRegularFile(args.Path, maxFileSize)
	if err != nil {
		return err.Error(), true
	}
	defer f.Close()
	_ = info
	tok, _ := m.token()
	pr, pw := io.Pipe()
	mw := multipart.NewWriter(pw)
	go func() {
		_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
		if args.Caption != "" {
			_ = mw.WriteField("caption", args.Caption)
		}
		part, err := mw.CreateFormFile("document", filepath.Base(args.Path))
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		n, err := io.Copy(part, io.LimitReader(f, maxFileSize+1))
		if err == nil && n > maxFileSize {
			err = fmt.Errorf("archivo supera 50 MiB")
		}
		if err != nil {
			_ = pw.CloseWithError(err)
			return
		}
		_ = mw.Close()
		_ = pw.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		m.apiBase+"/bot"+tok+"/sendDocument", pr)
	if err != nil {
		_ = pr.Close()
		return errSinToken(err, tok).Error(), true
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := m.client.Do(req)
	if err != nil {
		_ = pr.Close()
		return "Telegram no responde: " + sinToken(err.Error(), tok), true
	}
	defer resp.Body.Close()
	var res struct {
		MessageID int64 `json:"message_id"`
		Document  *struct {
			FileID   string `json:"file_id"`
			FileName string `json:"file_name"`
		} `json:"document"`
	}
	if err := decodeAPI(resp, &res); err != nil {
		return err.Error(), true
	}
	fileID, fileName := "", filepath.Base(args.Path)
	if res.Document != nil {
		fileID = res.Document.FileID
		if res.Document.FileName != "" {
			fileName = res.Document.FileName
		}
	}
	m.registrarSaliente(chatID, res.MessageID, args.Caption, "document", fileID, fileName)
	out, _ := json.Marshal(map[string]any{"ok": true, "chat_id": chatID, "message_id": res.MessageID, "archivo": filepath.Base(args.Path)})
	return string(out), false
}

// --- emparejamiento por long polling ---

type tgChat struct {
	ID        int64  `json:"id"`
	Type      string `json:"type"`
	Title     string `json:"title"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

type tgUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
}

type tgArchivo struct {
	FileID   string `json:"file_id"`
	FileName string `json:"file_name"`
	FileSize int64  `json:"file_size"`
	MimeType string `json:"mime_type"`
}

type tgMensaje struct {
	MessageID int64      `json:"message_id"`
	Date      int64      `json:"date"`
	Text      string     `json:"text"`
	Caption   string     `json:"caption"`
	Chat      tgChat     `json:"chat"`
	From      *tgUser    `json:"from"`
	Document  *tgArchivo `json:"document"`
	Photo     []struct {
		FileID   string `json:"file_id"`
		FileSize int64  `json:"file_size"`
	} `json:"photo"`
	Voice     *tgArchivo `json:"voice"`
	Audio     *tgArchivo `json:"audio"`
	Video     *tgArchivo `json:"video"`
	Animation *tgArchivo `json:"animation"`
	Sticker   *tgArchivo `json:"sticker"`
}

type update struct {
	UpdateID int64      `json:"update_id"`
	Message  *tgMensaje `json:"message"`
}

// poll escucha getUpdates para el /pair y el historial. Sin token espera; los
// errores de red reintentan con pausa. Muere con el contexto.
func (m *module) poll(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		if _, err := m.token(); err != nil {
			if !sleepCtx(ctx, 10*time.Second) {
				return
			}
			continue
		}
		offset, _ := strconv.ParseInt(m.get("update_offset"), 10, 64)
		var updates []update
		pollCtx, cancel := context.WithTimeout(ctx, 35*time.Second)
		err := m.call(pollCtx, "getUpdates", map[string]any{
			"offset": offset, "timeout": 25, "allowed_updates": []string{"message"},
		}, &updates)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			m.core.Logf("telegram: getUpdates: %v", err)
			if !sleepCtx(ctx, 15*time.Second) {
				return
			}
			continue
		}
		for _, u := range updates {
			m.handleUpdate(ctx, u)
			m.set("update_offset", strconv.FormatInt(u.UpdateID+1, 10))
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// handleUpdate procesa un mensaje. Solo el chat emparejado entra
// en el historial y provoca respuestas (TS-24): cualquier otro
// remitente se ignora en silencio (ni historial, ni respuesta, ni
// expulsa mensajes legitimos de la retencion). Unica excepcion:
// /pair CODIGO mientras hay un codigo activo generado desde el
// panel, con limite de intentos por codigo; el fallo no responde
// (nada de spam de respuestas a desconocidos).
func (m *module) handleUpdate(ctx context.Context, u update) {
	if u.Message == nil {
		return
	}
	text := strings.TrimSpace(u.Message.Text)
	chat := u.Message.Chat
	if pairedID, _, paired := m.pairedChat(); paired && chat.ID == pairedID {
		m.registrarMensaje(mensajeEntrante(u))
		return
	}
	code, ok := strings.CutPrefix(text, "/pair ")
	if !ok {
		// Desconocido (incluido /start sin emparejar): silencio.
		return
	}
	code = strings.TrimSpace(code)
	want := m.get("pair_code")
	expires, _ := strconv.ParseInt(m.get("pair_expires"), 10, 64)
	if want == "" || time.Now().Unix() > expires {
		return
	}
	if subtle.ConstantTimeCompare([]byte(code), []byte(want)) != 1 {
		intentos, _ := strconv.Atoi(m.get("pair_attempts"))
		intentos++
		if intentos >= pairMaxTry {
			// Codigo quemado: hay que generar otro en el panel.
			m.set("pair_code", "")
			m.set("pair_expires", "0")
			m.set("pair_attempts", "0")
			m.core.Logf("telegram: codigo de emparejamiento invalidado tras %d intentos fallidos", intentos)
		} else {
			m.set("pair_attempts", strconv.Itoa(intentos))
		}
		return
	}
	name := nombreChat(chat)
	m.set("chat_id", strconv.FormatInt(chat.ID, 10))
	m.set("chat_name", name)
	m.set("pair_code", "")
	m.set("pair_expires", "0")
	m.set("pair_attempts", "0")
	// El /pair bueno si queda en el historial, enmascarado.
	m.registrarMensaje(mensajeEntrante(u))
	m.core.Logf("telegram: chat emparejado %s (%d)", name, chat.ID)
	_, _ = m.sendMessage(ctx, chat.ID, "Listo: este chat queda emparejado con ThowiShell. Aqui llegaran los mensajes del agente.")
}

// revocarAccesos apaga todo lo que daba acceso al historial o al
// chat: token de consulta, enlaces temporales de archivo y codigo
// de emparejamiento pendiente. Se llama al desemparejar y al
// borrar el token del bot; el historial guardado no se borra.
func (m *module) revocarAccesos() {
	m.revocarTokenConsulta()
	m.set("pair_code", "")
	m.set("pair_expires", "0")
	m.set("pair_attempts", "0")
	if m.core != nil {
		_, _ = m.core.DB().Exec(`DELETE FROM telegram_file_links`)
	}
}

// newPairCodeValue genera el codigo de 6 digitos y lo guarda.
func (m *module) newPairCodeValue() (string, error) {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	n := (int(b[0])<<16 | int(b[1])<<8 | int(b[2])) % 1000000
	code := fmt.Sprintf("%06d", n)
	m.set("pair_code", code)
	m.set("pair_expires", strconv.FormatInt(time.Now().Add(pairTTL).Unix(), 10))
	m.set("pair_attempts", "0")
	return code, nil
}

func (m *module) activePairCode() (string, int64) {
	code := m.get("pair_code")
	expires, _ := strconv.ParseInt(m.get("pair_expires"), 10, 64)
	if code == "" || time.Now().Unix() > expires {
		return "", 0
	}
	return code, expires
}

// botUsername confirma el token con getMe (cacheado para el panel).
func (m *module) botUsername() string {
	m.mu.Lock()
	cached := m.botName
	m.mu.Unlock()
	if cached != "" {
		return cached
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	var me struct {
		Username string `json:"username"`
	}
	if err := m.call(ctx, "getMe", map[string]any{}, &me); err != nil || me.Username == "" {
		return ""
	}
	m.mu.Lock()
	m.botName = me.Username
	m.mu.Unlock()
	return me.Username
}

// --- panel ---

func (m *module) page(w http.ResponseWriter, r *http.Request) {
	m.render(w, r, r.URL.Query().Get("ok"), r.URL.Query().Get("err"), "")
}

// render pinta el panel; consultaURL solo viene al generar o
// regenerar la URL de consulta, para mostrarla una sola vez en modal.
func (m *module) render(w http.ResponseWriter, r *http.Request, okMsg, errMsg, consultaURL string) {
	csrf := m.core.CSRFToken(r)
	var b strings.Builder
	b.WriteString(`<div class="page-head"><h1>Telegram</h1></div>`)
	if okMsg != "" {
		b.WriteString(`<div class="ok">` + html.EscapeString(okMsg) + `</div>`)
	}
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	_, tokenErr := m.token()
	chatID, chatName, paired := m.pairedChat()

	// Tarjeta del bot / token.
	b.WriteString(`<div class="card"><h2>Bot</h2>`)
	if tokenErr != nil {
		b.WriteString(`<p class="muted">Sin token. Crea un bot con <strong>@BotFather</strong> en Telegram y pega aqui su token; queda guardado como secreto cifrado ` + secretName + ` y nunca se muestra.</p>`)
	} else {
		bot := m.botUsername()
		if bot != "" {
			b.WriteString(`<p>Token guardado. Bot: <strong>@` + html.EscapeString(bot) + `</strong></p>`)
		} else {
			b.WriteString(`<p>Token guardado, pero Telegram no lo confirma (revisa que sea el de @BotFather).</p>`)
		}
	}
	b.WriteString(`<div class="dialog-actions" style="justify-content:flex-start">` +
		`<button class="btn" type="button" data-open-modal="modal-telegram-token">Guardar token</button>`)
	if tokenErr == nil {
		b.WriteString(m.core.ConfirmButton("/modules/telegram/token/delete",
			"Borrar token", "Se borrara el token del bot, se desemparejara el chat y se revocaran la URL de consulta y los enlaces de archivo.",
			"Borrar token", `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`, "danger"))
	}
	b.WriteString(`</div></div>`)
	b.WriteString(m.core.Modal("modal-telegram-token", "Token del bot", false,
		`<form method="post" action="/modules/telegram/token">`+
			`<input type="hidden" name="_csrf" value="`+csrf+`">`+
			`<label>Token de @BotFather</label><input name="token" type="password" autocomplete="off" placeholder="123456:ABC-..." required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">Guardar token</button></div></form>`))

	// Tarjeta de emparejamiento.
	b.WriteString(`<div class="card"><h2>Chat emparejado</h2>`)
	switch {
	case paired:
		label := chatName
		if label == "" {
			label = strconv.FormatInt(chatID, 10)
		}
		b.WriteString(`<p><span class="badge ok">Emparejado</span> ` + html.EscapeString(label) +
			` <span class="muted">(` + strconv.FormatInt(chatID, 10) + `)</span></p>` +
			`<p class="muted">Ahi llegan telegram_send y telegram_send_file.</p>`)
	case tokenErr != nil:
		b.WriteString(`<p class="muted">Primero guarda el token del bot.</p>`)
	default:
		if code, expires := m.activePairCode(); code != "" {
			bot := m.botUsername()
			dest := "tu bot"
			if bot != "" {
				dest = "@" + bot
			}
			b.WriteString(`<p>Manda este mensaje a <strong>` + html.EscapeString(dest) + `</strong> antes de las ` +
				time.Unix(expires, 0).Format("15:04") + `:</p><pre>/pair ` + code + `</pre>`)
		} else {
			b.WriteString(`<p class="muted">Genera un codigo y mandaselo al bot con /pair para emparejar este chat.</p>`)
		}
	}
	b.WriteString(`<div class="dialog-actions" style="justify-content:flex-start">`)
	if tokenErr == nil {
		b.WriteString(`<form method="post" action="/modules/telegram/pair" style="display:inline">` +
			`<input type="hidden" name="_csrf" value="` + csrf + `">` +
			`<button class="btn" type="submit">Generar codigo</button></form>`)
	}
	if paired {
		b.WriteString(m.core.ConfirmButton("/modules/telegram/unpair",
			"Desemparejar", "El agente ya no podra enviar a este chat y se revocaran la URL de consulta y los enlaces de archivo.",
			"Desemparejar", `<svg viewBox="0 0 24 24"><path d="M18.36 6.64a9 9 0 1 1-12.72 0"/><path d="M12 2v10"/></svg>`, "danger"))
	}
	b.WriteString(`</div></div>`)
	b.WriteString(m.tarjetaConsulta(csrf))
	b.WriteString(m.modalConsulta(consultaURL))
	m.core.RenderPage(w, r, "Telegram", b.String())
}

func (m *module) redirect(w http.ResponseWriter, r *http.Request, okMsg, errMsg string) {
	q := url.Values{}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	http.Redirect(w, r, "/modules/telegram?"+q.Encode(), http.StatusSeeOther)
}

func (m *module) saveToken(w http.ResponseWriter, r *http.Request) {
	tok := strings.TrimSpace(r.FormValue("token"))
	if tok == "" || !strings.Contains(tok, ":") {
		m.redirect(w, r, "", "Ese no parece un token de @BotFather (lleva un numero, dos puntos y una clave).")
		return
	}
	if err := m.core.SaveSecret(secretName, "Token del bot de Telegram (modulo Telegram)", "Bot de Telegram de ThowiShell", tok); err != nil {
		m.redirect(w, r, "", "No se pudo guardar: "+err.Error())
		return
	}
	m.mu.Lock()
	m.botName = ""
	m.mu.Unlock()
	if m.botUsername() == "" {
		m.redirect(w, r, "", "Token guardado, pero Telegram no lo confirma. Revisa que sea el token completo de @BotFather.")
		return
	}
	m.redirect(w, r, "Token guardado. Ahora genera el codigo de emparejamiento.", "")
}

func (m *module) deleteToken(w http.ResponseWriter, r *http.Request) {
	m.core.DeleteSecret(secretName)
	m.mu.Lock()
	m.botName = ""
	m.mu.Unlock()
	// Sin token no queda acceso vivo: fuera emparejamiento, URL de
	// consulta, enlaces de archivo y codigo pendiente.
	m.set("chat_id", "")
	m.set("chat_name", "")
	m.revocarAccesos()
	m.redirect(w, r, "Token borrado. Emparejamiento y URL de consulta revocados.", "")
}

func (m *module) newPairCode(w http.ResponseWriter, r *http.Request) {
	if _, err := m.token(); err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	if _, err := m.newPairCodeValue(); err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	m.redirect(w, r, "Codigo generado: mandaselo al bot con /pair.", "")
}

func (m *module) unpair(w http.ResponseWriter, r *http.Request) {
	m.set("chat_id", "")
	m.set("chat_name", "")
	m.revocarAccesos()
	m.redirect(w, r, "Chat desemparejado. URL de consulta y enlaces revocados.", "")
}
