package rooms

// Panel de Salas: explorador a todo el ancho con tarjetas de altura
// fija y crear con boton + modal. Cada sala tiene paginas especiales
// separadas, sin pestanas: Chat (/modules/rooms/chat, burbujas tipo
// WhatsApp con Material 3), Memoria (/modules/rooms/memory) y
// Ajustes (/modules/rooms/settings), con navegacion por botones con
// icono entre ellas. La ruta vieja /modules/rooms/room?tab=...
// redirige a la pagina que toca. Todo texto de agentes o del usuario
// se escapa siempre (texto plano con saltos de linea, nunca HTML
// inyectado). Aqui si se ve el nombre y la nota privados de cada
// conexion junto al nombre declarado y su client_id; por MCP eso
// nunca sale.

import (
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"html"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/ThowiLabs/thowishell/modules/api"
)

//go:embed rooms.js
var jsRooms []byte

//go:embed rooms.css
var cssRooms []byte

func esc(s string) string { return html.EscapeString(s) }

func (m *module) Routes() []api.Route {
	return []api.Route{
		{Method: "GET", Path: "/modules/rooms", Handler: m.pageExplorer},
		{Method: "GET", Path: "/modules/rooms/chat", Handler: m.pageChat},
		{Method: "GET", Path: "/modules/rooms/memory", Handler: m.pageMemory},
		{Method: "GET", Path: "/modules/rooms/settings", Handler: m.pageSettings},
		// Ruta anterior con pestanas: redirige a la pagina especial.
		{Method: "GET", Path: "/modules/rooms/room", Handler: m.pageRoomLegacy},
		{Method: "GET", Path: "/modules/rooms/rooms.js", Handler: m.serveJS},
		{Method: "GET", Path: "/modules/rooms/rooms.css", Handler: m.serveCSS},
		{Method: "GET", Path: "/modules/rooms/state", Handler: m.panelState},
		{Method: "GET", Path: "/modules/rooms/events", Handler: m.panelEvents},
		{Method: "GET", Path: "/modules/rooms/export", Handler: m.panelExport},
		{Method: "POST", Path: "/modules/rooms/create", Handler: m.panelCreate},
		{Method: "POST", Path: "/modules/rooms/post", Handler: m.panelPost},
		{Method: "POST", Path: "/modules/rooms/message/delete", Handler: m.panelDeleteMessage},
		{Method: "POST", Path: "/modules/rooms/chat/clear", Handler: m.panelClearChat},
		{Method: "POST", Path: "/modules/rooms/pause", Handler: m.panelPause},
		{Method: "POST", Path: "/modules/rooms/memory/create", Handler: m.panelMemoryCreate},
		{Method: "POST", Path: "/modules/rooms/memory/save", Handler: m.panelMemorySave},
		{Method: "POST", Path: "/modules/rooms/memory/delete", Handler: m.panelMemoryDelete},
		{Method: "POST", Path: "/modules/rooms/settings", Handler: m.panelSettings},
		{Method: "POST", Path: "/modules/rooms/archive", Handler: m.panelArchive},
		{Method: "POST", Path: "/modules/rooms/delete", Handler: m.panelDeleteRoom},
	}
}

func (m *module) serveJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(jsRooms)
}

func (m *module) serveCSS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/css; charset=utf-8")
	_, _ = w.Write(cssRooms)
}

func assetsTag() string {
	// Version por contenido: sin esto el navegador puede quedarse
	// con el CSS/JS anterior tras recompilar el binario.
	h := fnv.New32a()
	_, _ = h.Write(cssRooms)
	_, _ = h.Write(jsRooms)
	v := strconv.FormatUint(uint64(h.Sum32()), 36)
	return `<link rel="stylesheet" href="/modules/rooms/rooms.css?v=` + v + `">` +
		`<script src="/modules/rooms/rooms.js?v=` + v + `" defer></script>`
}

func fmtTime(unix int64) string {
	if unix <= 0 {
		return "—"
	}
	return time.Unix(unix, 0).Format("2006-01-02 15:04")
}

func fmtClock(unix int64) string {
	if unix <= 0 {
		return ""
	}
	return time.Unix(unix, 0).Format("15:04")
}

// fmtDay: separador de dia del chat (Hoy / Ayer / fecha).
func fmtDay(unix int64) string {
	t := time.Unix(unix, 0)
	hoy := time.Now()
	dia := func(x time.Time) string { return x.Format("2006-01-02") }
	switch dia(t) {
	case dia(hoy):
		return "Hoy"
	case dia(hoy.AddDate(0, 0, -1)):
		return "Ayer"
	}
	return t.Format("2006-01-02")
}

// Paginas especiales de una sala (sin pestanas).
func chatURL(id int64) string {
	return "/modules/rooms/chat?id=" + strconv.FormatInt(id, 10)
}
func memoryURL(id int64) string {
	return "/modules/rooms/memory?id=" + strconv.FormatInt(id, 10)
}
func settingsURL(id int64) string {
	return "/modules/rooms/settings?id=" + strconv.FormatInt(id, 10)
}
func memoryKeyURL(id int64, key string) string {
	return memoryURL(id) + "&key=" + url.QueryEscape(key)
}
func chatRefURL(id int64, key string) string {
	return chatURL(id) + "&ref=" + url.QueryEscape(key)
}

func redirectTo(w http.ResponseWriter, r *http.Request, base string, okMsg, errMsg string) {
	q := url.Values{}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	if errMsg != "" {
		q.Set("err", errMsg)
	}
	dest := base
	if len(q) > 0 {
		sep := "?"
		if strings.Contains(base, "?") {
			sep = "&"
		}
		dest += sep + q.Encode()
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

// pageRoomLegacy: enlaces viejos con ?tab= van a su pagina especial.
func (m *module) pageRoomLegacy(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, _ := strconv.ParseInt(q.Get("id"), 10, 64)
	var dest string
	switch q.Get("tab") {
	case "memoria":
		dest = memoryURL(id)
		if k := q.Get("key"); k != "" {
			dest += "&key=" + url.QueryEscape(k)
		}
		if p := q.Get("prefix"); p != "" {
			dest += "&prefix=" + url.QueryEscape(p)
		}
	case "ajustes":
		dest = settingsURL(id)
	default:
		dest = chatURL(id)
		if q.Get("pending") == "1" {
			dest += "&pending=1"
		}
	}
	redirectTo(w, r, dest, q.Get("ok"), q.Get("err"))
}

// etiquetaConexion: nombre declarado + nombre/nota privados de la
// conexion + client_id, solo para el panel.
func (m *module) authorLabel(name, clientID string, fromUser bool) string {
	if fromUser {
		return `<strong>Usuario</strong> <span class="badge ok">tu</span>`
	}
	connName, connNote := m.connLabel(clientID)
	b := `<strong title="` + esc(clientID) + `">` + esc(name) + `</strong>`
	if fp := fingerprint(clientID); fp != "" {
		b += ` <span class="room-fingerprint" title="Huella pública de su conexión: sale de su ID, no se puede copiar cambiando el nombre">` + fp + `</span>`
	}
	if connName != "" {
		b += ` <span class="muted">(` + esc(connName) + `)</span>`
	}
	if connNote != "" {
		b += `<span class="note-chip"><span class="chip">` + esc(connNote) + `</span></span>`
	}
	return b
}

func badges(r room) string {
	b := ""
	if r.Archived {
		b += `<span class="badge">Archivada</span> `
	}
	if r.Paused {
		b += `<span class="badge">Pausada</span> `
	} else if r.PausedAuto {
		b += `<span class="badge">Pausa automática</span> `
	}
	return b
}

// copyKeyButton: copiar la clave, solo icono con tooltip; rooms.js
// muestra la palomita temporal al copiar.
func copyKeyButton(key string) string {
	return `<button class="icon-btn room-copy" type="button" data-room-copy="` + esc(key) +
		`" title="Copiar clave" aria-label="Copiar clave ` + esc(key) + `">` + iconCopy + `</button>`
}

func alerts(okMsg, errMsg string) string {
	b := ""
	if okMsg != "" {
		b += `<div class="ok">` + esc(okMsg) + `</div>`
	}
	if errMsg != "" {
		b += `<div class="err">` + esc(errMsg) + `</div>`
	}
	return b
}

// colorClase: color estable por autor para avatar y nombre, como en
// un chat de grupo (clases room-c0..c5 en rooms.css, solo tokens).
func colorClase(name, clientID string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(name) + "|" + clientID))
	return "room-c" + strconv.Itoa(int(h.Sum32()%6))
}

func inicial(name string) string {
	for _, c := range strings.TrimSpace(name) {
		return esc(string(unicode.ToUpper(c)))
	}
	return "?"
}

// roomHead: cabecera compacta de una sala en una sola fila (40px):
// volver, avatar chico, titulo + subtitulo en la misma linea y solo
// lo esencial a la derecha (visible: estado/preguntas en Chat y el
// boton de la otra pagina principal, Memoria o Chat). Todo lo
// secundario va en el menu desplegable de tres puntos (menu: en
// Chat sonido, pausa y vaciar), junto a la ayuda de agentes y la
// pagina secundaria, para una vista limpia sin segunda barra.
func roomHead(rm room, pagina, titulo, subtitulo, visible, menu string) string {
	volver, volverLabel := "/modules/rooms", "Volver a Salas"
	if pagina != "chat" {
		volver, volverLabel = chatURL(rm.ID), "Volver al chat"
	}
	var b strings.Builder
	b.WriteString(`<div class="room-head room-head-` + pagina + `">` +
		`<a class="icon-btn room-head-back" href="` + volver + `" title="` + volverLabel +
		`" aria-label="` + volverLabel + `">` + iconBack + `</a>` +
		`<span class="room-avatar ` + colorClase(rm.Name, "") + `" aria-hidden="true">` + inicial(rm.Name) + `</span>` +
		`<span class="room-head-id"><strong>` + esc(titulo) + `</strong>`)
	if subtitulo != "" {
		b.WriteString(`<small class="room-head-sub" id="room-subtitle" title="` + esc(subtitulo) + `">` + esc(subtitulo) + `</small>`)
	}
	b.WriteString(`</span>`)
	if pagina != "chat" {
		b.WriteString(badges(rm))
	}
	if rm.PendingForUser > 0 && pagina != "chat" {
		b.WriteString(`<a class="badge ok room-head-pending" href="` + chatURL(rm.ID) +
			`&pending=1" title="Preguntas para ti">` + strconv.Itoa(rm.PendingForUser) + ` para ti</a>`)
	}
	b.WriteString(`<span class="room-head-actions" id="room-head-actions">` + visible)
	if pagina == "chat" {
		b.WriteString(`<a class="btn ghost room-head-btn" href="` + memoryURL(rm.ID) + `" title="Memoria de la sala">` +
			iconMemory + `Memoria</a>`)
	} else {
		b.WriteString(`<a class="btn ghost room-head-btn" href="` + chatURL(rm.ID) + `" title="Chat de la sala">` +
			iconRooms + `Chat</a>`)
	}
	// Menu de tres puntos: ayuda, pagina secundaria y acciones
	// secundarias de la pagina (menu), con etiqueta visible.
	b.WriteString(`<span class="room-menu-wrap">` +
		`<button class="icon-btn" type="button" data-room-menu-btn aria-haspopup="menu" aria-expanded="false" title="Mas opciones" aria-label="Mas opciones">` + iconMore + `</button>` +
		`<span class="room-menu" role="menu" hidden>` + helpMenuItem())
	if pagina == "ajustes" {
		b.WriteString(menuItem(memoryURL(rm.ID), iconMemory, "Memoria"))
	} else {
		b.WriteString(menuItem(settingsURL(rm.ID), iconSettings, "Ajustes de la sala"))
	}
	b.WriteString(menu + `</span></span></span></div>`)
	return b.String()
}

// menuItem: enlace del menu desplegable, icono + etiqueta.
func menuItem(href, icon, label string) string {
	return `<a class="room-menu-item" role="menuitem" href="` + href + `">` +
		`<span class="room-menu-ico">` + icon + `</span>` + label + `</a>`
}

// helpButton: boton cerebro, solo icono con tooltip; abre el
// modal con la guia Markdown para pegar a un agente. Queda en el
// explorador; en la cabecera de sala va como item del menu.
func helpButton() string {
	return `<button class="icon-btn" type="button" data-open-modal="modal-room-help" title="Ayuda para agentes: guia Markdown para pegar" aria-label="Ayuda para agentes">` + iconBrain + `</button>`
}

// helpMenuItem: la misma ayuda, etiquetada dentro del menu.
func helpMenuItem() string {
	return `<button class="room-menu-item" type="button" role="menuitem" data-open-modal="modal-room-help" title="Ayuda para agentes: guia Markdown para pegar" aria-label="Ayuda para agentes">` +
		`<span class="room-menu-ico">` + iconBrain + `</span>Ayuda para agentes</button>`
}

// helpModal: la guia de helpMarkdown (misma fuente que room_help)
// en un modal a todo el ancho, con copiar en un clic (palomita
// temporal, rooms.js). Va fuera de la cabecera sticky para que el
// backdrop no quede atrapado por su backdrop-filter.
func (m *module) helpModal(roomName string) string {
	body := `<pre class="room-help-text" id="room-help-text" tabindex="0">` +
		esc(helpMarkdown(roomName)) + `</pre>` +
		`<div class="dialog-actions">` +
		`<button class="btn text" type="button" data-close-modal>Cerrar</button>` +
		`<button class="btn room-copy" type="button" data-room-copy-target="room-help-text" title="Copiar guia" aria-label="Copiar guia">` +
		iconCopy + `Copiar guia</button></div>`
	return m.core.Modal("modal-room-help", "Ayuda para agentes", false, body)
}

// chatHeadTools: controles del chat repartidos entre la cabecera
// y su menu. Visible: punto de estado (activa/pausada) y filtro de
// preguntas para ti con contador. Menu: sonido, pausa/reanudar y
// vaciar chat (confirmacion Material), etiquetados. rooms.js los
// opera por AJAX/SSE sin recargar la pagina.
func (m *module) chatHeadTools(rm room, csrf string, pendingMine bool) (visible, menu string) {
	var v, b strings.Builder
	estadoSala, estadoClase := "Sala activa", "room-state-on"
	if rm.Paused || rm.PausedAuto {
		estadoSala, estadoClase = "Sala pausada", "room-state-paused"
	}
	v.WriteString(`<span class="room-state ` + estadoClase + `" id="room-state" title="` + estadoSala +
		`" role="status" aria-label="` + estadoSala + `"><span aria-hidden="true"></span></span>`)
	if pendingMine {
		v.WriteString(`<a class="icon-btn" href="` + chatURL(rm.ID) + `" title="Ver todo el chat" aria-label="Ver todo el chat">` + iconRooms + `</a>`)
	} else {
		hidden := ""
		if rm.PendingForUser == 0 {
			hidden = ` hidden`
		}
		v.WriteString(`<a class="icon-btn room-tools-pending" id="room-pending-link" href="` + chatURL(rm.ID) +
			`&pending=1" title="Preguntas para ti" aria-label="Preguntas para ti"` + hidden + `>` +
			iconFilter + `<span class="room-tools-count" id="room-pending-count">` +
			strconv.Itoa(rm.PendingForUser) + `</span></a>`)
	}
	b.WriteString(`<span class="room-menu-sep" aria-hidden="true"></span>`)
	b.WriteString(`<button class="room-menu-item" type="button" role="menuitem" id="room-sound-btn" title="Sonido al llegar mensajes" aria-label="Sonido al llegar mensajes" aria-pressed="true">` +
		`<span class="room-menu-ico">` + iconBell + `</span>Sonido` +
		`<span class="room-menu-state" id="room-sound-state">Activado</span></button>`)
	pausada := rm.Paused || rm.PausedAuto
	valor, icono, titulo, etiqueta := "1", iconPause, "Pausar la sala: los agentes no podrán publicar", "Pausar sala"
	if pausada {
		valor, icono, titulo, etiqueta = "0", iconPlay, "Reanudar la sala: los agentes podrán publicar", "Reanudar sala"
	}
	b.WriteString(`<form method="post" class="room-pause-form" id="room-pause-form" action="/modules/rooms/pause?room_id=` +
		strconv.FormatInt(rm.ID, 10) + `&paused=` + valor + `">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<button class="room-menu-item" type="submit" role="menuitem" id="room-pause-btn" title="` + titulo +
		`" aria-label="` + titulo + `"><span class="room-menu-ico">` + icono +
		`</span><span class="room-menu-label">` + etiqueta + `</span></button></form>`)
	// Vaciar: mismo dialogo Material generico (data-confirm-*), con
	// etiqueta visible dentro del menu en vez de solo icono.
	b.WriteString(`<span class="room-menu-sep" aria-hidden="true"></span>` +
		`<button class="room-menu-item danger" type="button" role="menuitem" title="Vaciar chat" aria-label="Vaciar chat"` +
		` data-confirm-action="/modules/rooms/chat/clear?room_id=` + strconv.FormatInt(rm.ID, 10) + `"` +
		` data-confirm-title="Vaciar chat"` +
		` data-confirm-text="Se borraran todos los mensajes de ` + esc(rm.Name) + `, incluidas las preguntas pendientes. La memoria no se toca. No se puede recuperar."` +
		` data-confirm-label="Vaciar chat" data-confirm-class="danger">` +
		`<span class="room-menu-ico">` + iconClear + `</span>Vaciar chat</button>`)
	return v.String(), b.String()
}

func pollTag(m *module, rm room) string {
	return pollTagPending(m, rm, false)
}

func pollTagPending(m *module, rm room, pendingMine bool) string {
	pending := "0"
	if pendingMine {
		pending = "1"
	}
	return `<div id="room-poll" data-room-id="` + strconv.FormatInt(rm.ID, 10) +
		`" data-seq="` + strconv.FormatInt(m.currentSeq(rm.ID), 10) +
		`" data-pending="` + pending + `" hidden></div>`
}

// --- explorador ---

func (m *module) pageExplorer(w http.ResponseWriter, r *http.Request) {
	m.renderExplorer(w, r, r.URL.Query().Get("ok"), r.URL.Query().Get("err"), "", "", "", false)
}

func (m *module) renderExplorer(w http.ResponseWriter, r *http.Request, okMsg, errMsg, name, description, projectPath string, openModal bool) {
	csrf := m.core.CSRFToken(r)
	rooms, _ := m.listRooms()
	var b strings.Builder
	b.WriteString(assetsTag())
	b.WriteString(`<div class="page-head"><h1>Salas</h1><span class="room-head-actions">` +
		helpButton() +
		`<button class="btn" type="button" data-open-modal="modal-room-create">` + iconPlus + `Nueva sala</button></span></div>`)
	b.WriteString(alerts(okMsg, errMsg))
	if len(rooms) == 0 {
		b.WriteString(`<div class="card muted">Sin salas todavía.</div>`)
	} else {
		b.WriteString(`<div class="modules-grid room-grid">`)
		for _, rm := range rooms {
			b.WriteString(`<div class="card module-card room-card">`)
			b.WriteString(`<a class="module-open" href="` + chatURL(rm.ID) + `">` +
				`<span class="room-avatar ` + colorClase(rm.Name, "") + `" aria-hidden="true">` + inicial(rm.Name) + `</span>` +
				`<span class="module-head"><strong>` + esc(rm.Name) + `</strong>` +
				`<small class="muted">` + fmtTime(rm.UpdatedAt) + `</small></span>`)
			if rm.PendingForUser > 0 {
				b.WriteString(`<span class="badge ok" title="Preguntas para ti">` +
					strconv.Itoa(rm.PendingForUser) + ` para ti</span>`)
			}
			b.WriteString(`</a>`)
			if bb := badges(rm); bb != "" {
				b.WriteString(`<p>` + bb + `</p>`)
			}
			desc := rm.Description
			if desc == "" {
				desc = "Sin descripción."
			}
			b.WriteString(`<p class="muted room-desc">` + esc(desc) + `</p>`)
			claves := "claves"
			if rm.MemoryCount == 1 {
				claves = "clave"
			}
			meta := fmt.Sprintf("%d participantes · %d %s", rm.Participants, rm.MemoryCount, claves)
			if rm.ProjectPath != "" {
				meta += " · " + rm.ProjectPath
			}
			b.WriteString(`<p class="muted room-meta" title="` + esc(meta) + `">` + esc(meta) + `</p>`)
			b.WriteString(`<div class="dialog-actions module-actions">` +
				`<a class="btn ghost" href="` + memoryURL(rm.ID) + `" title="Memoria de la sala">` + iconMemory + `Memoria</a>` +
				`<a class="icon-btn" href="` + chatURL(rm.ID) + `" title="Abrir chat" aria-label="Abrir chat de ` + esc(rm.Name) + `">` + iconRooms + `</a></div>`)
			b.WriteString(`</div>`)
		}
		b.WriteString(`</div>`)
	}
	// Crear sala: boton + modal a todo el ancho, nunca inline.
	b.WriteString(m.core.Modal("modal-room-create", "Nueva sala", openModal,
		`<form method="post" action="/modules/rooms/create">`+
			`<input type="hidden" name="_csrf" value="`+csrf+`">`+
			`<label>Nombre</label><input name="name" value="`+esc(name)+`" maxlength="80" placeholder="Ej. thowishell" autocomplete="off" required>`+
			`<label>Descripción</label><input name="description" value="`+esc(description)+`" maxlength="500" placeholder="Proyecto y objetivo de la sala">`+
			`<label>Ruta del proyecto</label><input name="project_path" value="`+esc(projectPath)+`" maxlength="500" placeholder="/workdir/thowishell" autocomplete="off">`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear sala</button></div></form>`))
	b.WriteString(m.helpModal(""))
	m.core.RenderPage(w, r, "Salas", b.String())
}

func (m *module) panelCreate(w http.ResponseWriter, r *http.Request) {
	rm, err := m.createRoom(r.FormValue("name"), r.FormValue("description"), r.FormValue("project_path"))
	if err != nil {
		m.renderExplorer(w, r, "", err.Error(), r.FormValue("name"),
			r.FormValue("description"), r.FormValue("project_path"), true)
		return
	}
	redirectTo(w, r, chatURL(rm.ID), "Sala creada.", "")
}

// --- pagina Chat ---

func (m *module) pageChat(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	csrf := m.core.CSRFToken(r)
	parts, _ := m.participants(rm.ID)
	pendingMine := r.URL.Query().Get("pending") == "1"
	var msgs []message
	if pendingMine {
		msgs, _ = m.pendingQuestions(rm.ID, "user")
	} else {
		msgs, _ = m.lastMessages(rm.ID, 100)
	}
	index, _ := m.memoryIndex(rm.ID)
	memByKey := map[string]memoryEntry{}
	for _, e := range index {
		memByKey[strings.ToLower(e.Key)] = e
	}
	byID := map[int64]message{}
	for _, msg := range msgs {
		byID[msg.ID] = msg
	}

	// Subtitulo: participantes, como en un grupo de WhatsApp.
	nombres := make([]string, 0, len(parts))
	seenName := map[string]bool{}
	for _, p := range parts {
		if !seenName[strings.ToLower(p.Name)] {
			seenName[strings.ToLower(p.Name)] = true
			nombres = append(nombres, p.Name)
		}
	}
	sub := strings.Join(nombres, ", ")
	if sub == "" {
		sub = rm.Description
	}
	if rm.ProjectPath != "" {
		if sub != "" {
			sub += " · "
		}
		sub += rm.ProjectPath
	}

	var b strings.Builder
	b.WriteString(assetsTag())
	visible, menu := m.chatHeadTools(rm, csrf, pendingMine)
	b.WriteString(roomHead(rm, "chat", rm.Name, sub, visible, menu))
	b.WriteString(alerts(r.URL.Query().Get("ok"), r.URL.Query().Get("err")))
	if rm.PausedAuto && !rm.Paused {
		b.WriteString(`<div class="err">Pausa automática · ` + strconv.Itoa(m.autoPause) +
			` mensajes sin ti</div>`)
	}

	b.WriteString(`<div class="room-shell">`)
	// Mensajes: burbujas, texto plano escapado siempre.
	b.WriteString(`<div class="room-chat" id="room-chat">`)
	if len(msgs) == 0 {
		if pendingMine {
			b.WriteString(`<div class="room-empty">` + iconRooms + `<strong>Sin preguntas para ti</strong><span>Cuando un agente te pregunte algo, aparecerá aquí.</span></div>`)
		} else {
			b.WriteString(`<div class="room-empty">` + iconRooms + `<strong>Sin mensajes todavía</strong><span>Escribe el primero o espera a que un agente entre a la sala.</span></div>`)
		}
	}
	prevDay := ""
	var prev *message
	for i := range msgs {
		msg := msgs[i]
		if dia := fmtDay(msg.CreatedAt); dia != prevDay {
			b.WriteString(`<div class="room-day"><span>` + esc(dia) + `</span></div>`)
			prevDay = dia
			prev = nil
		}
		// Agrupado: mismo autor seguido = sin avatar ni nombre.
		agrupado := prev != nil && prev.FromUser == msg.FromUser &&
			strings.EqualFold(prev.Author, msg.Author) && prev.ClientID == msg.ClientID
		m.renderBubble(&b, rm, msg, agrupado, byID, memByKey, parts)
		prev = &msgs[i]
	}
	b.WriteString(`</div>`)

	b.WriteString(`<button class="room-new-pill" id="room-new-pill" type="button" hidden>Nuevos mensajes</button>` +
		`<div class="room-live-error" id="room-live-error" role="alert" hidden></div>`)
	// Composer inline abajo (excepcion del chat): adjuntar memoria,
	// escribir y enviar, como WhatsApp.
	if rm.Archived {
		b.WriteString(`<div class="room-archived muted">Sala archivada</div>`)
	} else {
		// Cita preseleccionada desde Memoria (?ref=clave).
		refKey, refSummary := "", ""
		if ref := r.URL.Query().Get("ref"); ref != "" {
			if e, ok := memByKey[strings.ToLower(ref)]; ok {
				refKey, refSummary = e.Key, e.Summary
			}
		}
		// Participantes para las sugerencias @ (nombre declarado +
		// nombre/nota privados, solo panel), embebidos para que el
		// autocompletado funcione antes del primer delta SSE; el JS
		// los refresca con cada delta.
		panelParts := make([]panelParticipant, 0, len(parts))
		seenPart := map[string]bool{}
		for _, pt := range parts {
			if seenPart[pt.ClientID] {
				continue
			}
			seenPart[pt.ClientID] = true
			pp := panelParticipant{Name: pt.Name, ClientID: pt.ClientID,
				Fingerprint: fingerprint(pt.ClientID), LastReadSeq: pt.LastReadSeq,
				Color: colorClase(pt.Name, pt.ClientID)}
			pp.ConnName, pp.ConnNote = m.connLabel(pt.ClientID)
			for _, c := range strings.TrimSpace(pt.Name) {
				pp.Initial = string(unicode.ToUpper(c))
				break
			}
			panelParts = append(panelParts, pp)
		}
		partsJSON, _ := json.Marshal(panelParts)
		b.WriteString(`<form class="room-composer" method="post" action="/modules/rooms/post" id="room-composer" data-participants="` + esc(string(partsJSON)) + `">` +
			`<input type="hidden" name="_csrf" value="` + csrf + `">` +
			`<input type="hidden" name="room_id" value="` + strconv.FormatInt(rm.ID, 10) + `">` +
			`<input type="hidden" name="reply_to" id="room-reply-to" value="">` +
			`<input type="hidden" name="to" id="room-to" value="">` +
			`<input type="hidden" name="memory_ref" id="room-memory-ref" value="` + esc(refKey) + `">` +
			`<div class="room-mentions" id="room-mentions" role="listbox" aria-label="Participantes" hidden></div>` +
			`<div id="room-reply-chip" class="room-composer-chip" hidden></div>`)
		if refKey != "" {
			b.WriteString(`<div id="room-ref-chip" class="room-composer-chip room-ref-chip">` + iconMemory +
				`<span class="room-ref-chip-text"><code>` + esc(refKey) + `</code> ` + esc(refSummary) + `</span>` +
				`<button class="icon-btn small" type="button" id="room-ref-remove" title="Quitar referencia" aria-label="Quitar referencia">` + iconX + `</button></div>`)
		} else {
			b.WriteString(`<div id="room-ref-chip" class="room-composer-chip room-ref-chip" hidden></div>`)
		}
		// Sin selector de destinatario: se escribe @ en el texto y
		// el panel sugiere participantes (rooms.js); sin @, para
		// todos. La mencion queda visible en el mensaje.
		b.WriteString(`<div class="room-composer-row">` +
			`<button class="icon-btn room-attach" type="button" data-open-modal="modal-room-attach" title="Adjuntar nota de memoria" aria-label="Adjuntar nota de memoria">` + iconAttach + `</button>` +
			`<textarea name="text" id="room-text" rows="1" maxlength="2000" placeholder="Escribe un mensaje · @ para mencionar" aria-label="Mensaje" aria-autocomplete="list" aria-controls="room-mentions" aria-expanded="false"></textarea>` +
			`<button class="room-send" type="submit" title="Enviar" aria-label="Enviar">` + iconSend + `</button></div></form>`)
		// Selector de nota a adjuntar: modal a todo el ancho con
		// buscador; clic en una clave la cita en el mensaje.
		var pick strings.Builder
		if len(index) == 0 {
			pick.WriteString(`<p class="muted">Sin claves de memoria todavía.</p>` +
				`<div class="dialog-actions"><a class="btn ghost" href="` + memoryURL(rm.ID) + `">` +
				iconMemory + `Memoria</a></div>`)
		} else {
			pick.WriteString(`<input id="room-attach-search" placeholder="Buscar clave o resumen" autocomplete="off" aria-label="Buscar clave">` +
				`<div class="room-attach-list" id="room-attach-list">`)
			for _, e := range index {
				pick.WriteString(`<button class="room-attach-item" type="button" data-key="` + esc(e.Key) +
					`" data-summary="` + esc(e.Summary) + `">` + iconMemory +
					`<span class="room-attach-id"><code>` + esc(e.Key) + `</code>` +
					`<small class="muted">` + esc(e.Summary) + `</small></span>` +
					`<span class="badge">v` + strconv.FormatInt(e.Version, 10) + `</span></button>`)
			}
			pick.WriteString(`</div>`)
		}
		b.WriteString(m.core.Modal("modal-room-attach", "Adjuntar nota de memoria", false, pick.String()))
	}
	b.WriteString(`</div>`)
	b.WriteString(m.helpModal(rm.Name))
	b.WriteString(pollTagPending(m, rm, pendingMine))
	m.core.RenderPage(w, r, "Salas", b.String())
}

// seenInfo: visto de un mensaje propio segun el cursor de
// lectura de cada participante (room_sync lo avanza al entregar).
// Dirigido a un agente: azul cuando ese agente lo vio. Para
// todos: azul cuando al menos uno lo vio; el tooltip dice quien
// lo vio y quien falta, con su huella.
func seenInfo(msg message, parts []participant) (bool, string) {
	etiqueta := func(p participant) string {
		if fp := fingerprint(p.ClientID); fp != "" {
			return p.Name + " · " + fp
		}
		return p.Name
	}
	if msg.ToClientID != "" && msg.ToClientID != "user" {
		for _, p := range parts {
			if p.ClientID == msg.ToClientID {
				if p.LastReadSeq >= msg.Seq {
					return true, "Visto por " + etiqueta(p)
				}
				return false, "Enviado · aún no lo ve " + etiqueta(p)
			}
		}
		return false, "Enviado · el destinatario aún no entra a la sala"
	}
	var vistos, faltan []string
	for _, p := range parts {
		if p.LastReadSeq >= msg.Seq {
			vistos = append(vistos, etiqueta(p))
		} else {
			faltan = append(faltan, etiqueta(p))
		}
	}
	switch {
	case len(parts) == 0:
		return false, "Enviado · sin agentes en la sala todavía"
	case len(vistos) == 0:
		return false, "Enviado · aún no lo ve nadie (" + strings.Join(faltan, ", ") + ")"
	case len(faltan) == 0:
		return true, "Visto por todos: " + strings.Join(vistos, ", ")
	default:
		return true, "Visto por " + strings.Join(vistos, ", ") +
			" · falta " + strings.Join(faltan, ", ")
	}
}

func ticksHTML(msg message, parts []participant) string {
	seen, title := seenInfo(msg, parts)
	clase := "room-ticks"
	if seen {
		clase += " room-ticks-seen"
	}
	return `<span class="` + clase + `" title="` + esc(title) +
		`" aria-label="` + esc(title) + `">` + iconTicks + `</span>`
}

// renderBubble: una burbuja. Propias (usuario) a la derecha en
// contenedor primario; ajenas a la izquierda con avatar y nombre.
func (m *module) renderBubble(b *strings.Builder, rm room, msg message, agrupado bool, byID map[int64]message, memByKey map[string]memoryEntry, parts []participant) {
	lado := "room-msg-other"
	if msg.FromUser {
		lado = "room-msg-own"
	}
	if agrupado {
		lado += " room-msg-grouped"
	}
	b.WriteString(`<div class="room-msg ` + lado + `" id="msg-` + strconv.FormatInt(msg.ID, 10) +
		`" data-msg-id="` + strconv.FormatInt(msg.ID, 10) +
		`" data-seq="` + strconv.FormatInt(msg.Seq, 10) +
		`" data-author="` + esc(msg.Author) + `" data-client="` + esc(msg.ClientID) +
		`" data-to-client="` + esc(msg.ToClientID) +
		`" data-from-user="` + strconv.FormatBool(msg.FromUser) +
		`" data-day="` + esc(fmtDay(msg.CreatedAt)) + `">`)
	if !msg.FromUser {
		if agrupado {
			b.WriteString(`<span class="room-msg-avatar room-msg-avatar-empty" aria-hidden="true"></span>`)
		} else {
			b.WriteString(`<span class="room-msg-avatar ` + colorClase(msg.Author, msg.ClientID) +
				`" aria-hidden="true">` + inicial(msg.Author) + `</span>`)
		}
	}
	b.WriteString(`<div class="room-bubble">`)
	if !msg.FromUser && !agrupado {
		b.WriteString(`<div class="room-msg-author ` + colorClase(msg.Author, msg.ClientID) + `">` +
			m.authorLabel(msg.Author, msg.ClientID, false) + `</div>`)
	}
	// Cita del mensaje respondido, si esta en la pagina.
	if msg.ReplyTo > 0 {
		if orig, ok := byID[msg.ReplyTo]; ok {
			autor := orig.Author
			if orig.FromUser {
				autor = "Usuario"
			}
			b.WriteString(`<a class="room-quote" href="#msg-` + strconv.FormatInt(orig.ID, 10) + `">` +
				`<strong>` + esc(autor) + `</strong><span>` + esc(orig.Text) + `</span></a>`)
		} else {
			b.WriteString(`<div class="room-quote"><span>Respuesta a #` +
				strconv.FormatInt(msg.ReplyTo, 10) + `</span></div>`)
		}
	}
	// Nota de memoria adjunta: tarjeta enlazada a su pagina.
	if msg.MemoryRef != "" {
		resumen := "La clave ya no existe"
		if e, ok := memByKey[strings.ToLower(msg.MemoryRef)]; ok {
			resumen = e.Summary
		}
		b.WriteString(`<a class="room-ref" href="` + memoryKeyURL(rm.ID, msg.MemoryRef) +
			`" title="Abrir en Memoria">` + iconMemory +
			`<span class="room-ref-id"><code>` + esc(msg.MemoryRef) + `</code>` +
			`<small>` + esc(resumen) + `</small></span></a>`)
	}
	if msg.Text != "" {
		b.WriteString(`<div class="room-msg-text">` + esc(msg.Text) + `</div>`)
	}
	// Meta dentro de la burbuja, abajo a la derecha como WhatsApp.
	b.WriteString(`<div class="room-msg-meta">`)
	if msg.To != "" {
		dest := msg.To
		if strings.EqualFold(dest, "user") {
			dest = "ti"
		}
		b.WriteString(`<span>para ` + esc(dest) + `</span>`)
	}
	if msg.Question && msg.Pending {
		b.WriteString(`<span class="badge ok">Pregunta pendiente</span>`)
	} else if msg.Question {
		b.WriteString(`<span class="badge">Pregunta resuelta</span>`)
	}
	b.WriteString(`<span title="` + fmtTime(msg.CreatedAt) + `">` + fmtClock(msg.CreatedAt) + `</span>`)
	if msg.FromUser {
		b.WriteString(ticksHTML(msg, parts))
	}
	b.WriteString(`</div>`)
	b.WriteString(`</div>`)
	// Acciones al pasar el mouse / con foco (siempre en tactil).
	autor := msg.Author
	if msg.FromUser {
		autor = "user"
	}
	b.WriteString(`<span class="room-msg-actions">` +
		`<button class="icon-btn small room-reply" type="button" title="Responder" aria-label="Responder a ` +
		esc(autor) + `" data-reply-to="` + strconv.FormatInt(msg.ID, 10) +
		`" data-reply-author="` + esc(autor) + `" data-reply-client="` + esc(msg.ClientID) + `">` + iconReply + `</button>` +
		m.core.ConfirmButton(
			"/modules/rooms/message/delete?room_id="+strconv.FormatInt(rm.ID, 10)+
				"&message_id="+strconv.FormatInt(msg.ID, 10),
			"Borrar mensaje",
			"Se borrara el mensaje #"+strconv.FormatInt(msg.ID, 10)+" de "+autor+". No se puede recuperar.",
			"Borrar", iconTrash, "danger") +
		`</span></div>`)
}

// --- chat en tiempo real: AJAX + SSE por seq ---
//
// El panel no recarga por mensaje: enviar, borrar, vaciar y pausar
// van por fetch (JSON), y las novedades de agentes llegan por SSE
// (GET /modules/rooms/events) despertado por notify tras cada
// escritura, sin sondeo. Si SSE no abre (proxy que bufferiza), el
// JS cae a sondeo ligero del delta por seq en /state?after=.

func wantsJSON(r *http.Request) bool {
	return r.Header.Get("X-Requested-With") == "fetch" ||
		strings.Contains(r.Header.Get("Accept"), "application/json")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// panelMessage: mensaje enriquecido para pintar la burbuja en JS
// con textContent (nunca innerHTML con texto del agente): etiqueta
// privada de la conexion (solo panel), color, inicial, hora, dia,
// cita respondida y resumen de la nota adjunta.
type panelMessage struct {
	message
	ConnName      string `json:"conn_name,omitempty"`
	ConnNote      string `json:"conn_note,omitempty"`
	Color         string `json:"color"`
	Initial       string `json:"initial"`
	Clock         string `json:"clock"`
	Day           string `json:"day"`
	QuoteAuthor   string `json:"quote_author,omitempty"`
	QuoteText     string `json:"quote_text,omitempty"`
	MemorySummary string `json:"memory_summary,omitempty"`
}

func (m *module) enrichMessage(rm room, msg message) panelMessage {
	if msg.Fingerprint == "" {
		msg.Fingerprint = fingerprint(msg.ClientID)
	}
	pm := panelMessage{message: msg, Color: colorClase(msg.Author, msg.ClientID),
		Clock: fmtClock(msg.CreatedAt), Day: fmtDay(msg.CreatedAt)}
	for _, c := range strings.TrimSpace(msg.Author) {
		pm.Initial = string(unicode.ToUpper(c))
		break
	}
	if pm.Initial == "" {
		pm.Initial = "?"
	}
	if !msg.FromUser {
		pm.ConnName, pm.ConnNote = m.connLabel(msg.ClientID)
	}
	if msg.ReplyTo > 0 {
		var author, text string
		var fromUser int
		err := m.db().QueryRow(`SELECT author_name,text,from_user FROM room_messages
			WHERE room_id=? AND id=?`, rm.ID, msg.ReplyTo).Scan(&author, &text, &fromUser)
		if err == nil {
			if fromUser > 0 {
				author = "Usuario"
			}
			pm.QuoteAuthor, pm.QuoteText = author, text
		}
	}
	if msg.MemoryRef != "" {
		pm.MemorySummary = "La clave ya no existe"
		if e, ok, _ := m.memoryGet(rm.ID, msg.MemoryRef); ok {
			pm.MemorySummary = e.Summary
		}
	}
	return pm
}

type panelParticipant struct {
	Name        string `json:"name"`
	ClientID    string `json:"client_id"`
	Fingerprint string `json:"fingerprint,omitempty"`
	LastReadSeq int64  `json:"last_read_seq,omitempty"`
	ConnName    string `json:"conn_name,omitempty"`
	ConnNote    string `json:"conn_note,omitempty"`
	Color       string `json:"color,omitempty"`
	Initial     string `json:"initial,omitempty"`
}

// panelDelta es el paquete en tiempo real: solo lo que cambio tras
// el cursor after (mensajes nuevos, borrados, vaciado, memoria,
// participantes y estado). reset=true si el cliente se quedo tan
// atras que el delta ya no es fiable y debe recargar una vez.
type panelDelta struct {
	Seq            int64              `json:"seq"`
	Reset          bool               `json:"reset,omitempty"`
	Messages       []panelMessage     `json:"messages"`
	Deleted        []int64            `json:"deleted"`
	Cleared        bool               `json:"cleared,omitempty"`
	Resolved       []int64            `json:"resolved"`
	MemoryChanged  bool               `json:"memory_changed,omitempty"`
	MemoryIndex    []memoryEntry      `json:"memory_index,omitempty"`
	Participants   []panelParticipant `json:"participants"`
	PendingForUser int                `json:"pending_for_user"`
	Paused         bool               `json:"paused"`
	PausedAuto     bool               `json:"paused_auto"`
	Archived       bool               `json:"archived"`
}

func (m *module) delta(rm room, after int64) (panelDelta, error) {
	fresh, err := m.roomByID(rm.ID)
	if err != nil {
		return panelDelta{}, err
	}
	d := panelDelta{Seq: m.currentSeq(rm.ID), Messages: []panelMessage{},
		Deleted: []int64{}, Resolved: []int64{},
		PendingForUser: fresh.PendingForUser,
		Paused:         fresh.Paused || fresh.PausedAuto, PausedAuto: fresh.PausedAuto,
		Archived: fresh.Archived}
	parts, _ := m.participants(rm.ID)
	d.Participants = make([]panelParticipant, 0, len(parts))
	for _, pt := range parts {
		pp := panelParticipant{Name: pt.Name, ClientID: pt.ClientID,
			Fingerprint: fingerprint(pt.ClientID), LastReadSeq: pt.LastReadSeq,
			Color: colorClase(pt.Name, pt.ClientID)}
		pp.ConnName, pp.ConnNote = m.connLabel(pt.ClientID)
		for _, c := range strings.TrimSpace(pt.Name) {
			pp.Initial = string(unicode.ToUpper(c))
			break
		}
		d.Participants = append(d.Participants, pp)
	}
	if after < 0 {
		after = 0
	}
	if after >= d.Seq {
		return d, nil
	}
	rows, err := m.db().Query(`SELECT seq,kind,message_id FROM room_events
		WHERE room_id=? AND seq>? ORDER BY seq LIMIT 201`, rm.ID, after)
	if err != nil {
		return d, err
	}
	type ev struct {
		seq, msgID int64
		kind       string
	}
	var evs []ev
	for rows.Next() {
		var e ev
		if err := rows.Scan(&e.seq, &e.kind, &e.msgID); err != nil {
			rows.Close()
			return d, err
		}
		evs = append(evs, e)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return d, err
	}
	// Hueco (eventos podados) o rafaga enorme: recarga unica.
	if len(evs) > 200 || (len(evs) > 0 && evs[0].seq > after+1) {
		d.Reset = true
		return d, nil
	}
	for _, e := range evs {
		switch e.kind {
		case "message":
			var msg message
			var fromUser, question, resolved int
			err := m.db().QueryRow(`SELECT `+messageCols+` FROM room_messages WHERE id=?`, e.msgID).
				Scan(&msg.ID, &msg.Seq, &msg.Author, &msg.ClientID, &fromUser, &msg.To, &msg.ToClientID,
					&question, &resolved, &msg.ReplyTo, &msg.MemoryRef, &msg.Text, &msg.CreatedAt)
			if err != nil {
				continue // borrado o podado entre medias
			}
			msg.FromUser, msg.Question = fromUser > 0, question > 0
			msg.Pending = msg.Question && resolved == 0
			d.Messages = append(d.Messages, m.enrichMessage(fresh, msg))
			if msg.ReplyTo > 0 {
				var q, res int
				if err := m.db().QueryRow(`SELECT question,resolved FROM room_messages
					WHERE room_id=? AND id=?`, rm.ID, msg.ReplyTo).Scan(&q, &res); err == nil &&
					q > 0 && res > 0 {
					d.Resolved = append(d.Resolved, msg.ReplyTo)
				}
			}
		case "message_delete":
			d.Deleted = append(d.Deleted, e.msgID)
		case "chat_clear":
			d.Cleared = true
			d.Messages = []panelMessage{}
			d.Deleted = []int64{}
		case "memory", "memory_delete":
			d.MemoryChanged = true
		}
	}
	if d.MemoryChanged {
		d.MemoryIndex, _ = m.memoryIndex(rm.ID)
		if d.MemoryIndex == nil {
			d.MemoryIndex = []memoryEntry{}
		}
	}
	return d, nil
}

// panelEvents: SSE del chat. Manda el delta inicial tras after (o
// Last-Event-ID al reconectar) y luego un delta por cada escritura
// en la sala, con heartbeat para proxies. Sin sondeo en el cliente.
func (m *module) panelEvents(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming no disponible", http.StatusInternalServerError)
		return
	}
	after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
	if last := r.Header.Get("Last-Event-ID"); last != "" {
		if n, err := strconv.ParseInt(last, 10, 64); err == nil {
			after = n
		}
	}
	ch := m.subscribe(rm.ID)
	defer m.unsubscribe(rm.ID, ch)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	send := func() bool {
		d, err := m.delta(rm, after)
		if err != nil {
			return false
		}
		b, err := json.Marshal(d)
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "id: %d\nevent: room\ndata: %s\n\n", d.Seq, b); err != nil {
			return false
		}
		flusher.Flush()
		after = d.Seq
		return true
	}
	if !send() {
		return
	}
	heartbeat := time.NewTicker(25 * time.Second)
	defer heartbeat.Stop()
	ctx := m.ctx
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ctx.Done():
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, "event: ping\ndata: {}\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-ch:
			// Coalesce rafagas: espera un instante y manda un
			// solo delta con todo lo acumulado.
			time.Sleep(40 * time.Millisecond)
			for {
				select {
				case <-ch:
					continue
				default:
				}
				break
			}
			if !send() {
				return
			}
		}
	}
}

// mentionRecipient detecta la primera mencion @ valida del texto:
// @participante (nombre completo, sin importar mayusculas, el mas
// largo si uno es prefijo de otro) devuelve su client_id (la
// identidad real; si dos conexiones comparten nombre, la vista
// mas reciente); @todos o
// ninguna mencion valida devuelve "" (para todos). El @ debe ir al
// inicio o tras espacio/puntuacion de apertura, para no confundir
// un correo (a@b) con una mencion, y tras el nombre no puede seguir
// una letra/digito (asi @rodolfo2 no menciona a rodolfo).
func (m *module) mentionRecipient(roomID int64, text string) string {
	parts, _ := m.participants(roomID)
	// Un candidato por nombre visible: si dos conexiones lo usan,
	// el visto mas recientemente (la sugerencia @ del panel manda
	// el client_id exacto al elegir, esto es solo el respaldo).
	porNombre := map[string]participant{}
	for _, p := range parts {
		k := strings.ToLower(p.Name)
		if prev, ok := porNombre[k]; !ok || p.LastSeenAt > prev.LastSeenAt {
			porNombre[k] = p
		}
	}
	nombres := make([]string, 0, len(porNombre))
	for _, p := range porNombre {
		nombres = append(nombres, p.Name)
	}
	sort.Slice(nombres, func(i, j int) bool { return len(nombres[i]) > len(nombres[j]) })
	runesText := []rune(text)
	for i, c := range runesText {
		if c != '@' {
			continue
		}
		if i > 0 {
			prev := runesText[i-1]
			if unicode.IsLetter(prev) || unicode.IsDigit(prev) || prev == '@' || prev == '_' {
				continue
			}
		}
		resto := string(runesText[i+1:])
		if len(resto) >= 5 && strings.EqualFold(resto[:5], "todos") &&
			(len(resto) == 5 || !esLetraDigito([]rune(resto)[5])) {
			return ""
		}
		for _, nombre := range nombres {
			if len(resto) < len(nombre) || !strings.EqualFold(resto[:len(nombre)], nombre) {
				continue
			}
			despues := []rune(resto[len(nombre):])
			if len(despues) == 0 || !esLetraDigito(despues[0]) {
				return porNombre[strings.ToLower(nombre)].ClientID
			}
		}
	}
	return ""
}

func esLetraDigito(c rune) bool {
	return unicode.IsLetter(c) || unicode.IsDigit(c) || c == '_'
}

func (m *module) panelPost(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("room_id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	replyTo, _ := strconv.ParseInt(r.FormValue("reply_to"), 10, 64)
	// from_user lo fija el servidor: el formulario no puede fingirlo.
	// Sin checkbox: es pregunta si hay destinatario concreto y el
	// texto termina en ?. Por MCP room_post question sigue igual.
	text := r.FormValue("text")
	to := strings.TrimSpace(r.FormValue("to"))
	if to == "" {
		// Mencion @nombre en el texto = destinatario (la mencion se
		// conserva visible). @todos o un @ que no coincide con
		// ningun participante es texto normal para todos.
		to = m.mentionRecipient(rm.ID, text)
	}
	question := to != "" && strings.HasSuffix(strings.TrimSpace(text), "?")
	res, err := m.postMessage(rm, "user", "user", text,
		to, question, replyTo,
		r.FormValue("memory_ref"), true)
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		redirectTo(w, r, chatURL(id), "", err.Error())
		return
	}
	if wantsJSON(r) {
		desde := res.Message.Seq - 1
		if res.Duplicate {
			desde = res.Cursor
		}
		d, _ := m.delta(rm, desde)
		writeJSON(w, http.StatusOK, map[string]any{
			"message": m.enrichMessage(rm, res.Message), "seq": res.Cursor,
			"duplicate": res.Duplicate, "delta": d,
		})
		return
	}
	redirectTo(w, r, chatURL(id), "", "")
}

func (m *module) panelDeleteMessage(w http.ResponseWriter, r *http.Request) {
	roomID, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	messageID, _ := strconv.ParseInt(r.URL.Query().Get("message_id"), 10, 64)
	_ = m.deleteMessage(roomID, messageID)
	if wantsJSON(r) {
		rm, err := m.roomByID(roomID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		d, _ := m.delta(rm, m.currentSeq(roomID)-1)
		writeJSON(w, http.StatusOK, map[string]any{"deleted": messageID, "delta": d})
		return
	}
	redirectTo(w, r, chatURL(roomID), "Mensaje borrado.", "")
}

// panelClearChat: vaciar el chat desde el panel (confirmacion
// Material; por AJAX no recarga, el SSE avisa a los demas).
func (m *module) panelClearChat(w http.ResponseWriter, r *http.Request) {
	roomID, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	rm, err := m.roomByID(roomID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	borrados, seq, err := m.clearChat(rm, "user", "user", true)
	if err != nil {
		if wantsJSON(r) {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		redirectTo(w, r, chatURL(roomID), "", err.Error())
		return
	}
	if wantsJSON(r) {
		d, _ := m.delta(rm, seq-1)
		writeJSON(w, http.StatusOK, map[string]any{
			"cleared": true, "deleted_messages": borrados, "delta": d})
		return
	}
	redirectTo(w, r, chatURL(roomID), "Chat vaciado.", "")
}

func (m *module) panelPause(w http.ResponseWriter, r *http.Request) {
	roomID, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	paused := r.URL.Query().Get("paused") == "1"
	_ = m.setPaused(roomID, paused)
	if wantsJSON(r) {
		rm, err := m.roomByID(roomID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		d, _ := m.delta(rm, m.currentSeq(roomID))
		writeJSON(w, http.StatusOK, map[string]any{"paused": paused, "delta": d})
		return
	}
	msg := "Sala reanudada."
	if paused {
		msg = "Sala pausada: los agentes no pueden publicar."
	}
	redirectTo(w, r, chatURL(roomID), msg, "")
}

// panelState: con after devuelve el delta por seq (respaldo del
// SSE si un proxy lo bufferiza); sin after, el estado ligero que
// sondean Memoria/Ajustes.
func (m *module) panelState(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, ok := r.URL.Query()["after"]; ok {
		after, _ := strconv.ParseInt(r.URL.Query().Get("after"), 10, 64)
		d, err := m.delta(rm, after)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, d)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"seq": m.currentSeq(rm.ID), "pending_for_user": rm.PendingForUser,
		"paused": rm.Paused || rm.PausedAuto,
	})
}

// --- pagina Memoria ---

type memoryPageState struct {
	okMsg, errMsg string
	// clave abierta y conflicto de version (actual vs tuya)
	memKey       string
	memConflict  *memoryEntry
	memYours     *memorySetArgs
	memCreateErr string
	memCreate    *memorySetArgs
}

func prefixesOf(entries []memoryEntry) []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range entries {
		if i := strings.Index(e.Key, "/"); i > 0 {
			p := e.Key[:i+1]
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	sort.Strings(out)
	return out
}

func (m *module) pageMemory(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	st := memoryPageState{okMsg: r.URL.Query().Get("ok"), errMsg: r.URL.Query().Get("err"),
		memKey: r.URL.Query().Get("key")}
	m.renderMemoryPage(w, r, id, st)
}

func (m *module) renderMemoryPage(w http.ResponseWriter, r *http.Request, id int64, st memoryPageState) {
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	csrf := m.core.CSRFToken(r)
	entries, _ := m.memoryIndex(rm.ID)
	prefix := r.URL.Query().Get("prefix")

	var b strings.Builder
	b.WriteString(assetsTag())
	b.WriteString(roomHead(rm, "memoria", "Memoria", rm.Name, "", ""))
	b.WriteString(alerts(st.okMsg, st.errMsg))
	b.WriteString(`<div class="room-toolbar">` +
		`<button class="btn" type="button" data-open-modal="modal-memory-create">` + iconPlus + `Nueva clave</button>`)
	// Filtro por prefijo.
	b.WriteString(`<span class="room-prefixes"><a class="chip` +
		func() string {
			if prefix == "" {
				return " chip-activa"
			}
			return ""
		}() + `" href="` + memoryURL(rm.ID) + `">Todas</a>`)
	for _, p := range prefixesOf(entries) {
		activa := ""
		if strings.EqualFold(p, prefix) {
			activa = " chip-activa"
		}
		b.WriteString(` <a class="chip` + activa + `" href="` + memoryURL(rm.ID) +
			`&prefix=` + url.QueryEscape(p) + `">` + esc(p) + `</a>`)
	}
	b.WriteString(`</span></div>`)

	// Detalle ver/editar de la clave abierta.
	if st.memKey != "" {
		m.renderMemoryDetail(&b, rm, csrf, st)
	}

	var shown []memoryEntry
	for _, e := range entries {
		if prefix == "" || strings.HasPrefix(strings.ToLower(e.Key), strings.ToLower(prefix)) {
			shown = append(shown, e)
		}
	}
	if len(shown) == 0 {
		b.WriteString(`<div class="card muted">Sin claves de memoria` +
			func() string {
				if prefix != "" {
					return ` con prefijo ` + esc(prefix)
				}
				return ""
			}() + `.</div>`)
	} else {
		b.WriteString(`<div class="modules-grid room-grid">`)
		for _, e := range shown {
			b.WriteString(`<div class="card module-card room-card">` +
				`<a class="module-open" href="` + memoryKeyURL(rm.ID, e.Key) + `">` +
				`<span class="module-icon">` + iconMemory + `</span>` +
				`<span class="module-head"><strong><code>` + esc(e.Key) + `</code></strong>` +
				`<small class="muted">v` + strconv.FormatInt(e.Version, 10) + ` · ` + fmtTime(e.UpdatedAt) + `</small></span></a>` +
				`<p class="muted room-desc">` + esc(e.Summary) + `</p>` +
				`<p class="muted room-meta">` + m.authorLabel(e.Author, e.ClientID, e.ClientID == "user") + `</p>` +
				`<div class="dialog-actions module-actions">` +
				`<a class="icon-btn" href="` + chatRefURL(rm.ID, e.Key) +
				`" title="Citar en el chat" aria-label="Citar ` + esc(e.Key) + ` en el chat">` + iconAttach + `</a>` +
				copyKeyButton(e.Key) +
				`<a class="icon-btn" href="` + memoryKeyURL(rm.ID, e.Key) +
				`" title="Abrir clave" aria-label="Abrir ` + esc(e.Key) + `">` + iconEye + `</a></div>` +
				`</div>`)
		}
		b.WriteString(`</div>`)
	}

	// Nueva clave: boton + modal a todo el ancho.
	createKey, createSummary, createBody := "", "", ""
	openCreate := false
	if st.memCreate != nil {
		createKey, createSummary, createBody = st.memCreate.Key, st.memCreate.Summary, st.memCreate.Body
		openCreate = true
	}
	body := ""
	if st.memCreateErr != "" {
		body += `<div class="err">` + esc(st.memCreateErr) + `</div>`
	}
	body += `<form method="post" action="/modules/rooms/memory/create">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<input type="hidden" name="room_id" value="` + strconv.FormatInt(rm.ID, 10) + `">` +
		`<label>Clave</label><input name="key" value="` + esc(createKey) + `" maxlength="160" placeholder="decision/motor, estado/actual, tarea/editor" autocomplete="off" required>` +
		`<label>Resumen</label><input name="summary" value="` + esc(createSummary) + `" maxlength="200" required>` +
		`<label>Detalle</label><textarea name="body" rows="8" maxlength="8000">` + esc(createBody) + `</textarea>` +
		`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">` + iconPlus + `Crear clave</button></div></form>`
	b.WriteString(m.core.Modal("modal-memory-create", "Nueva clave", openCreate, body))
	b.WriteString(m.helpModal(rm.Name))
	b.WriteString(pollTag(m, rm))
	m.core.RenderPage(w, r, "Salas", b.String())
}

// renderMemoryDetail: pestanas Visualizar / Editar estilo GitHub,
// aviso si hay cambios sin guardar (rooms.js) y conflicto de version
// con la entrada actual y la tuya lado a lado.
func (m *module) renderMemoryDetail(b *strings.Builder, rm room, csrf string, st memoryPageState) {
	entry, ok, err := m.memoryGet(rm.ID, st.memKey)
	if err != nil || !ok {
		b.WriteString(`<div class="err">La clave ` + esc(st.memKey) + ` ya no existe.</div>`)
		return
	}
	summary, bodyText := entry.Summary, entry.Body
	if st.memYours != nil {
		summary, bodyText = st.memYours.Summary, st.memYours.Body
	}
	b.WriteString(`<div class="card room-memory-detail" id="room-memory-detail">`)
	b.WriteString(`<div class="room-toolbar"><strong><code>` + esc(entry.Key) + `</code></strong>` +
		`<span class="badge">v` + strconv.FormatInt(entry.Version, 10) + `</span>` +
		`<span class="muted">` + m.authorLabel(entry.Author, entry.ClientID, entry.ClientID == "user") +
		` · ` + fmtTime(entry.UpdatedAt) + `</span>` +
		`<span class="room-detail-actions">` + copyKeyButton(entry.Key) +
		`<a class="icon-btn" href="` + chatRefURL(rm.ID, entry.Key) +
		`" title="Citar en el chat" aria-label="Citar ` + esc(entry.Key) + ` en el chat">` + iconAttach + `</a>` +
		`<a class="icon-btn" href="` + memoryURL(rm.ID) + `" data-room-leave title="Cerrar" aria-label="Cerrar">` + iconX + `</a></span></div>`)
	if st.memConflict != nil {
		cur := st.memConflict
		b.WriteString(`<div class="err">Conflicto de versión: otro guardó antes (v` +
			strconv.FormatInt(cur.Version, 10) + ` de ` + esc(cur.Author) +
			`). Revisa la actual y la tuya; guardar de nuevo pisa con la versión vigente.</div>` +
			`<div class="room-conflict"><div><h3>Actual (v` + strconv.FormatInt(cur.Version, 10) + `)</h3>` +
			`<p><strong>` + esc(cur.Summary) + `</strong></p><div class="room-msg-text">` + esc(cur.Body) + `</div></div>` +
			`<div><h3>La tuya</h3><p><strong>` + esc(summary) + `</strong></p>` +
			`<div class="room-msg-text">` + esc(bodyText) + `</div></div></div>`)
	}
	// Pestanas Visualizar / Editar (solo dentro del detalle).
	b.WriteString(`<div class="skill-tabs" role="tablist">` +
		`<button class="skill-tab activa" type="button" id="room-tab-ver" role="tab" aria-selected="true">` + iconEye + `Visualizar</button>` +
		`<button class="skill-tab" type="button" id="room-tab-editar" role="tab" aria-selected="false">` + iconPencil + `Editar</button></div>`)
	// Visualizar: texto plano escapado, nunca HTML del agente.
	b.WriteString(`<div id="room-memory-view"><p><strong>` + esc(entry.Summary) + `</strong></p>` +
		`<div class="room-msg-text">` + esc(entry.Body) + `</div></div>`)
	// Editar: version vigente en el formulario; si otro guarda antes,
	// el servidor devuelve conflicto con ambas versiones.
	b.WriteString(`<form id="room-memory-edit" method="post" action="/modules/rooms/memory/save" hidden>` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<input type="hidden" name="room_id" value="` + strconv.FormatInt(rm.ID, 10) + `">` +
		`<input type="hidden" name="key" value="` + esc(entry.Key) + `">` +
		`<input type="hidden" name="version" value="` + strconv.FormatInt(entry.Version, 10) + `">` +
		`<label>Resumen</label><input name="summary" id="room-memory-summary" value="` + esc(summary) + `" maxlength="200" required>` +
		`<label>Detalle</label><textarea name="body" id="room-memory-body" rows="12" maxlength="8000">` + esc(bodyText) + `</textarea>` +
		`<div class="dialog-actions">` +
		m.core.ConfirmButton(
			"/modules/rooms/memory/delete?room_id="+strconv.FormatInt(rm.ID, 10)+
				"&key="+url.QueryEscape(entry.Key)+"&version="+strconv.FormatInt(entry.Version, 10),
			"Borrar clave",
			"Se borrara la clave "+entry.Key+" de la memoria de "+rm.Name+". No se puede recuperar.",
			"Borrar clave", iconTrash, "danger") +
		`<button class="btn" type="submit">` + iconCheck + `Guardar</button></div></form>`)
	b.WriteString(`</div>`)
}

func (m *module) panelMemoryCreate(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("room_id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	args := memorySetArgs{Key: r.FormValue("key"), Summary: r.FormValue("summary"),
		Body: r.FormValue("body")}
	_, err = m.memorySet(rm, "user", "user", args)
	if err != nil {
		st := memoryPageState{memCreate: &args, memCreateErr: err.Error()}
		var ce *conflictError
		if errors.As(err, &ce) {
			st.memCreateErr = ce.msg
		}
		m.renderMemoryPage(w, r, id, st)
		return
	}
	redirectTo(w, r, memoryURL(id), "Clave creada.", "")
}

func (m *module) panelMemorySave(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("room_id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version, _ := strconv.ParseInt(r.FormValue("version"), 10, 64)
	args := memorySetArgs{Key: r.FormValue("key"), Summary: r.FormValue("summary"),
		Body: r.FormValue("body"), Version: &version}
	_, err = m.memorySet(rm, "user", "user", args)
	if err != nil {
		st := memoryPageState{memKey: args.Key, errMsg: err.Error()}
		var ce *conflictError
		if errors.As(err, &ce) && ce.current != nil {
			st.memConflict = ce.current
			yours := args
			st.memYours = &yours
			st.errMsg = ""
		}
		m.renderMemoryPage(w, r, id, st)
		return
	}
	redirectTo(w, r, memoryKeyURL(id, args.Key), "Clave guardada.", "")
}

func (m *module) panelMemoryDelete(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	version, _ := strconv.ParseInt(r.URL.Query().Get("version"), 10, 64)
	_, err = m.memorySet(rm, "user", "user", memorySetArgs{
		Key: r.URL.Query().Get("key"), Version: &version, Delete: true})
	if err != nil {
		redirectTo(w, r, memoryURL(id), "", err.Error())
		return
	}
	redirectTo(w, r, memoryURL(id), "Clave borrada.", "")
}

// --- pagina Ajustes ---

func (m *module) pageSettings(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	csrf := m.core.CSRFToken(r)
	var b strings.Builder
	b.WriteString(assetsTag())
	b.WriteString(roomHead(rm, "ajustes", "Ajustes", rm.Name, "", ""))
	b.WriteString(alerts(r.URL.Query().Get("ok"), r.URL.Query().Get("err")))

	b.WriteString(`<div class="card"><h2>` + iconRooms + `Sala</h2>` +
		`<form method="post" action="/modules/rooms/settings">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<input type="hidden" name="room_id" value="` + strconv.FormatInt(rm.ID, 10) + `">` +
		`<label>Descripción</label><input name="description" value="` + esc(rm.Description) + `" maxlength="500">` +
		`<label>Ruta del proyecto</label><input name="project_path" value="` + esc(rm.ProjectPath) + `" maxlength="500" autocomplete="off">` +
		`<div class="dialog-actions"><button class="btn" type="submit">` + iconCheck + `Guardar</button></div></form></div>`)

	b.WriteString(`<div class="card"><h2>` + iconRooms + `Chat</h2>` +
		`<p class="muted">Se conservan los últimos ` + strconv.Itoa(m.maxMessages) +
		` mensajes: los viejos se borran solos (las preguntas pendientes no se borran por retención). Vaciar borra todo el chat, sin tocar la memoria. Cualquier agente también puede vaciarlo con room_clear.</p>` +
		`<div class="room-settings-actions">` +
		m.core.ConfirmButton(
			"/modules/rooms/chat/clear?room_id="+strconv.FormatInt(rm.ID, 10),
			"Vaciar chat",
			"Se borraran todos los mensajes de "+rm.Name+", incluidas las preguntas pendientes. La memoria no se toca. No se puede recuperar.",
			"Vaciar chat", iconClear, "danger") +
		`</div></div>`)

	// Participantes: nombre declarado + huella publica (no
	// suplantable) + visto hasta donde leyo cada uno.
	parts, _ := m.participants(rm.ID)
	b.WriteString(`<div class="card"><h2>` + iconRooms + `Participantes</h2>`)
	if len(parts) == 0 {
		b.WriteString(`<p class="muted">Ningún agente ha entrado todavía.</p>`)
	}
	for _, p := range parts {
		b.WriteString(`<p class="room-participant">` + m.authorLabel(p.Name, p.ClientID, false) +
			` <span class="muted">· última vez ` + fmtTime(p.LastSeenAt))
		if p.LastReadSeq > 0 {
			b.WriteString(` · visto hasta el mensaje #` + strconv.FormatInt(p.LastReadSeq, 10))
		} else {
			b.WriteString(` · aún no ha visto mensajes`)
		}
		b.WriteString(`</span></p>`)
	}
	b.WriteString(`<p class="muted">La huella de 8 caracteres sale del ID de conexión de cada agente: el nombre se puede copiar o cambiar, la huella no. Las palomitas del chat se ponen azules cuando el agente recibe el mensaje por room_sync, aunque aún no responda.</p></div>`)

	b.WriteString(`<div class="card"><h2>` + iconMemory + `Memoria</h2><div class="room-settings-actions">` +
		`<a class="icon-btn" href="/modules/rooms/export?id=` + strconv.FormatInt(rm.ID, 10) +
		`" title="Exportar memoria (.md)" aria-label="Exportar memoria (.md)">` + iconDown + `</a></div></div>`)

	b.WriteString(`<div class="card"><h2>` + iconArchive + `Archivo</h2><div class="room-settings-actions">`)
	if rm.Archived {
		b.WriteString(`<form method="post" action="/modules/rooms/archive?room_id=` +
			strconv.FormatInt(rm.ID, 10) + `&archived=0">` +
			`<input type="hidden" name="_csrf" value="` + csrf + `">` +
			`<button class="icon-btn" type="submit" title="Desarchivar" aria-label="Desarchivar sala">` + iconArchive + `</button></form>`)
	} else {
		b.WriteString(m.core.ConfirmButton(
			"/modules/rooms/archive?room_id="+strconv.FormatInt(rm.ID, 10)+"&archived=1",
			"Archivar sala",
			"La sala "+rm.Name+" quedara archivada: los agentes podran leerla pero no publicar ni guardar memoria. Puedes desarchivarla aqui.",
			"Archivar", iconArchive, "ghost"))
	}
	b.WriteString(m.core.ConfirmButton(
		"/modules/rooms/delete?room_id="+strconv.FormatInt(rm.ID, 10),
		"Borrar sala",
		"Se borrara la sala "+rm.Name+" con todo su chat, memoria y participantes. No se puede recuperar.",
		"Borrar sala", iconTrash, "danger"))
	b.WriteString(`</div></div>`)
	b.WriteString(m.helpModal(rm.Name))
	b.WriteString(pollTag(m, rm))
	m.core.RenderPage(w, r, "Salas", b.String())
}

func (m *module) panelSettings(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.FormValue("room_id"), 10, 64)
	if err := m.updateSettings(id, r.FormValue("description"), r.FormValue("project_path")); err != nil {
		redirectTo(w, r, settingsURL(id), "", err.Error())
		return
	}
	redirectTo(w, r, settingsURL(id), "Ajustes guardados.", "")
}

func (m *module) panelArchive(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	archived := r.URL.Query().Get("archived") == "1"
	_ = m.setArchived(id, archived)
	msg := "Sala desarchivada."
	if archived {
		msg = "Sala archivada."
	}
	redirectTo(w, r, settingsURL(id), msg, "")
}

func (m *module) panelDeleteRoom(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("room_id"), 10, 64)
	_ = m.deleteRoom(id)
	redirectTo(w, r, "/modules/rooms", "Sala borrada.", "")
}

// panelExport: memoria completa como Markdown descargable.
func (m *module) panelExport(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.URL.Query().Get("id"), 10, 64)
	rm, err := m.roomByID(id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	index, _ := m.memoryIndex(rm.ID)
	var b strings.Builder
	b.WriteString("# Memoria de la sala " + rm.Name + "\n\n")
	if rm.Description != "" {
		b.WriteString(rm.Description + "\n\n")
	}
	if rm.ProjectPath != "" {
		b.WriteString("Proyecto: `" + rm.ProjectPath + "`\n\n")
	}
	for _, e := range index {
		full, ok, _ := m.memoryGet(rm.ID, e.Key)
		if !ok {
			continue
		}
		b.WriteString("## " + full.Key + "\n\n")
		b.WriteString(full.Summary + "\n\n")
		if strings.TrimSpace(full.Body) != "" {
			b.WriteString(full.Body + "\n\n")
		}
		b.WriteString(fmt.Sprintf("_v%d · %s · %s_\n\n", full.Version, full.Author, fmtTime(full.UpdatedAt)))
	}
	nombre := strings.Map(func(c rune) rune {
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '-' || c == '_' {
			return c
		}
		return '-'
	}, rm.Name)
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", `attachment; filename="sala-`+nombre+`-memoria.md"`)
	_, _ = w.Write([]byte(b.String()))
}
