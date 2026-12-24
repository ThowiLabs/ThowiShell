package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Enlaces publicos con token, mismo patron que secretos: URL con
// APP_URL si esta configurada; si no, tunel Gradio (reutiliza uno
// activo al puerto sin apropiarselo, o crea uno propio que se detiene
// al terminar/expirar). Tres usos:
//   - request_upload: subir UN archivo sin login (token un solo uso).
//   - question: responder una pregunta sin login (token un solo uso).
//   - download_create: descargar un archivo (<=2 GB), descargas
//     ilimitadas hasta expirar (max 24 h), revocable, con panel.
//
// El token de descarga se guarda cifrado con clave derivada de
// secrets.key (separada de la BD, TS-20) para que el panel logueado
// pueda copiar la URL; en BD tambien va su hash para resolver la
// ruta publica. download_list por MCP no devuelve token ni URL.
// El enlace queda ligado al contenido creado (sha256 + inode +
// mtime, TS-14): si el archivo cambia, se reemplaza o pasa a ser
// symlink a otro, la descarga se rechaza.

const (
	linkTokenTTL   = 30 * time.Minute
	uploadMaxBytes = 2 << 30 // 2 GiB, streaming a disco
	downloadMax    = 2 << 30 // 2 GiB por archivo
)

// Cuotas de subida: como mucho 2 subidas a la vez en todo el
// servidor (disco temporal acotado a 2x2 GiB aunque haya muchos
// tokens) y como mucho 20 enlaces de subida pendientes a la vez.
// Variables para poder bajarlas en tests.
var (
	uploadMaxConcurrent = 2
	uploadMaxPending    = 20
)

var (
	uploadMu       sync.Mutex
	uploadInFlight int
)

func uploadAcquire() bool {
	uploadMu.Lock()
	defer uploadMu.Unlock()
	if uploadInFlight >= uploadMaxConcurrent {
		return false
	}
	uploadInFlight++
	return true
}

func uploadRelease() {
	uploadMu.Lock()
	uploadInFlight--
	uploadMu.Unlock()
}

func sha256Of(b []byte) []byte { sum := sha256.Sum256(b); return sum[:] }

// ownedTunnelIDs: tuneles propiedad de un enlace temporal (secreto,
// subida, pregunta o descarga). Su dueno los detendra al terminar o
// expirar, asi que nadie mas debe apoyarse en su URL.
func (a *app) ownedTunnelIDs() map[int64]bool {
	owned := map[int64]bool{}
	for _, q := range []string{
		`SELECT fill_tunnel_id FROM secrets WHERE fill_tunnel_id>0`,
		`SELECT tunnel_id FROM uploads WHERE tunnel_id>0`,
		`SELECT tunnel_id FROM questions WHERE tunnel_id>0`,
		`SELECT tunnel_id FROM downloads WHERE tunnel_id>0`,
	} {
		rows, err := a.store.db.Query(q)
		if err != nil {
			continue
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err == nil {
				owned[id] = true
			}
		}
		rows.Close()
	}
	return owned
}

// reusablePublicBase devuelve la base publica sin crear nada: APP_URL
// si esta configurada; si no, un tunel activo al puerto propio que no
// sea de un enlace temporal; si no hay, el origen del request. La usan
// los modulos (api.Core.PublicBase) para URLs largas que el usuario
// genera desde el panel, donde crear un tunel propio dejaria un tunel
// huerfano que nadie detiene al revocar.
func (a *app) reusablePublicBase(r *http.Request) string {
	if a.cfg.AppURL != "" {
		return a.cfg.AppURL
	}
	owned := a.ownedTunnelIDs()
	for _, t := range a.tm().list() {
		if t.Port == a.cfg.Port && t.Status == "activo" && t.URL != "" && !owned[t.ID] && !a.tunnelRemoving(t.ID) {
			return strings.TrimSuffix(t.URL, "/")
		}
	}
	return a.origin(r)
}

// acquirePublicBase devuelve la base publica y el id del tunel propio
// creado (0 si APP_URL o tunel reutilizado: ese no se detiene).
func (a *app) acquirePublicBase(name string) (string, int64, error) {
	if a.cfg.AppURL != "" {
		return a.cfg.AppURL, 0, nil
	}
	owned := a.ownedTunnelIDs()
	for _, t := range a.tm().list() {
		if t.Port == a.cfg.Port && t.Status == "activo" && t.URL != "" && !owned[t.ID] && !a.tunnelRemoving(t.ID) {
			return strings.TrimSuffix(t.URL, "/"), 0, nil
		}
	}
	t, err := a.tm().create(name, a.cfg.Port)
	if err != nil {
		return "", 0, fmt.Errorf("no se pudo crear el tunel temporal: %v", err)
	}
	return strings.TrimSuffix(t.URL, "/"), t.ID, nil
}

// reconcileOwnedTunnels retira tuneles temporales de enlaces que
// ya no tienen dueno: filas secreto-N/subida-N/pregunta-N/
// descarga-N cuyo enlace se borro, expiro o completo sin retirar
// el tunel (p. ej. borrados viejos del panel). Un tunel con dueno
// vivo (ownedTunnelIDs) no se toca, y los tuneles del usuario con
// cualquier otro nombre tampoco. Se llama cada minuto y al
// arrancar via la limpieza periodica de main.
func (a *app) reconcileOwnedTunnels() {
	owned := a.ownedTunnelIDs()
	rows, err := a.store.listTunnels()
	if err != nil {
		return
	}
	for _, t := range rows {
		// Gracia de 2 min: entre crear el tunel y registrar su
		// dueno hay una ventana en la que parece huerfano.
		if owned[t.ID] || a.tunnelRemoving(t.ID) || t.Created > time.Now().Unix()-120 {
			continue
		}
		if isLinkTunnelName(t.Name) {
			a.scheduleTunnelRemove(t.ID)
		}
	}
}

// isLinkTunnelName: nombre que acquirePublicBase da a los tuneles
// propios de un enlace temporal (prefijo + id numerico).
func isLinkTunnelName(name string) bool {
	for _, prefix := range []string{"secreto-", "subida-", "pregunta-", "descarga-"} {
		if strings.HasPrefix(name, prefix) {
			rest := name[len(prefix):]
			if rest == "" {
				return false
			}
			for _, c := range rest {
				if c < '0' || c > '9' {
					return false
				}
			}
			return true
		}
	}
	return false
}

func (a *app) linkPage(w http.ResponseWriter, r *http.Request, status int, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(a.publicPage(r, title, body)))
}

const iconUpload = `<svg viewBox="0 0 24 24"><path d="M12 16V4m0 0 4 4m-4-4L8 8"/><path d="M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3"/></svg>`
const iconDownload = `<svg viewBox="0 0 24 24"><path d="M12 4v12m0 0 4-4m-4 4-4-4"/><path d="M4 16v3a1 1 0 0 0 1 1h14a1 1 0 0 0 1-1v-3"/></svg>`
const iconQuestion = `<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M9.5 9a2.5 2.5 0 1 1 3.4 2.3c-.6.3-.9.8-.9 1.7"/><path d="M12 17h.01"/></svg>`
const iconCopy = `<svg viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg>`

// cleanupExpiredLinks invalida subidas/preguntas vencidas y detiene
// tuneles propios de enlaces vencidos (incluidas descargas).
func (a *app) cleanupExpiredLinks() {
	now := time.Now().Unix()
	for _, table := range []string{"uploads", "questions"} {
		rows, err := a.store.db.Query(`SELECT id,tunnel_id FROM `+table+
			` WHERE status='pendiente' AND expires>0 AND expires<=?`, now)
		if err != nil {
			continue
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
			_, _ = a.store.db.Exec(`UPDATE `+table+` SET status='expirado',token_hash='',tunnel_id=0 WHERE id=?`, it.id)
			a.scheduleTunnelRemove(it.tunnel)
		}
	}
	// Subidas reclamadas y atascadas (proceso muerto a mitad): si
	// caducaron hace mas de una hora, se dan por expiradas y fuera
	// su tunel. Una subida en curso legitima no se toca.
	rows2, err2 := a.store.db.Query(`SELECT id,tunnel_id FROM uploads
		WHERE status='subiendo' AND expires>0 AND expires<=?`, now-3600)
	if err2 == nil {
		type item struct{ id, tunnel int64 }
		var items []item
		for rows2.Next() {
			var it item
			if err := rows2.Scan(&it.id, &it.tunnel); err == nil {
				items = append(items, it)
			}
		}
		rows2.Close()
		for _, it := range items {
			_, _ = a.store.db.Exec(`UPDATE uploads SET status='expirado',token_hash='',tunnel_id=0 WHERE id=? AND status='subiendo'`, it.id)
			a.scheduleTunnelRemove(it.tunnel)
		}
	}
	// Descargas vencidas: fuera su tunel propio; la fila queda como
	// historial con estado derivado por fecha.
	rows, err := a.store.db.Query(`SELECT id,tunnel_id FROM downloads WHERE tunnel_id>0 AND expires<=?`, now)
	if err == nil {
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
			_, _ = a.store.db.Exec(`UPDATE downloads SET tunnel_id=0 WHERE id=?`, it.id)
			a.scheduleTunnelRemove(it.tunnel)
		}
	}
}

// --- request_upload ---

func (a *app) toolRequestUpload(raw json.RawMessage) (string, bool) {
	var args struct {
		Path        string `json:"path"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return "path destino es obligatorio", true
	}
	a.cleanupExpiredLinks()
	var pendientes int
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM uploads WHERE status IN ('pendiente','subiendo') AND expires>?`,
		time.Now().Unix()).Scan(&pendientes)
	if pendientes >= uploadMaxPending {
		return fmt.Sprintf("demasiadas subidas pendientes (%d): espera a que caduquen o se completen", pendientes), true
	}
	token := randToken(32)
	expires := time.Now().Add(linkTokenTTL).Unix()
	res, err := a.store.db.Exec(`INSERT INTO uploads(path,description,token_hash,status,expires,created)
		VALUES(?,?,?,'pendiente',?,?)`, args.Path, args.Description, hashToken(token), expires, time.Now().Unix())
	if err != nil {
		return err.Error(), true
	}
	id, _ := res.LastInsertId()
	base, tunnelID, err := a.acquirePublicBase(fmt.Sprintf("subida-%d", id))
	if err != nil {
		return err.Error(), true
	}
	if tunnelID > 0 {
		_, _ = a.store.db.Exec(`UPDATE uploads SET tunnel_id=? WHERE id=?`, tunnelID, id)
	}
	out, _ := json.Marshal(map[string]any{
		"id": id, "path": args.Path, "url": base + "/upload/" + token,
		"estado": "pendiente", "expires": expires,
		"max_bytes": uploadMaxBytes,
		"mensaje":   "Dale esta URL al usuario para subir el archivo sin iniciar sesion; expira en 30 minutos, un solo uso, maximo 2 GiB.",
	})
	return string(out), false
}

type uploadRow struct {
	ID          int64
	Path        string
	Description string
	Status      string
	Expires     int64
	TunnelID    int64
}

func (a *app) uploadByToken(token string) (uploadRow, bool) {
	if token == "" {
		return uploadRow{}, false
	}
	var row uploadRow
	err := a.store.db.QueryRow(`SELECT id,path,description,status,expires,tunnel_id FROM uploads WHERE token_hash=?`,
		hashToken(token)).Scan(&row.ID, &row.Path, &row.Description, &row.Status, &row.Expires, &row.TunnelID)
	if err != nil || row.Status != "pendiente" || row.Expires <= time.Now().Unix() {
		a.cleanupExpiredLinks()
		return uploadRow{}, false
	}
	return row, true
}

func (a *app) uploadPage(w http.ResponseWriter, r *http.Request) {
	row, ok := a.uploadByToken(r.PathValue("token"))
	if !ok {
		a.linkPage(w, r, http.StatusGone, "Subida", `<h2>`+iconUpload+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se uso. Pide uno nuevo.</p>`)
		return
	}
	body := `<h2>` + iconUpload + ` Subir archivo</h2>`
	if row.Description != "" {
		body += `<p class="muted">` + html.EscapeString(row.Description) + `</p>`
	}
	body += `<p class="muted">Destino: <code>` + html.EscapeString(row.Path) + `</code> · maximo 2 GiB · enlace valido hasta ` +
		time.Unix(row.Expires, 0).Format("15:04") + `</p>` +
		`<form method="post" enctype="multipart/form-data" action="/upload/` + html.EscapeString(r.PathValue("token")) + `">` +
		`<label>Archivo</label><input type="file" name="file" required>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">` + iconUpload + `Subir</button></form>`
	a.linkPage(w, r, http.StatusOK, "Subida", body)
}

// claimUpload reclama el token de subida de forma atomica: un solo
// UPDATE condicional pasa pendiente->subiendo y quema el token.
// De N subidas en paralelo con el mismo enlace solo una reclama;
// las demas reciben enlace no valido (antes todas pasaban y el
// ultimo rename ganaba, con N temporales de 2 GiB en disco). La
// caducidad se revalida en el propio reclamo.
func (a *app) claimUpload(token string) (uploadRow, bool) {
	if token == "" {
		return uploadRow{}, false
	}
	var row uploadRow
	err := a.store.db.QueryRow(`UPDATE uploads SET status='subiendo',token_hash=''
		WHERE token_hash=? AND status='pendiente' AND expires>?
		RETURNING id,path,description,expires,tunnel_id`,
		hashToken(token), time.Now().Unix()).
		Scan(&row.ID, &row.Path, &row.Description, &row.Expires, &row.TunnelID)
	if err != nil {
		a.cleanupExpiredLinks()
		return uploadRow{}, false
	}
	row.Status = "subiendo"
	return row, true
}

// restoreUpload devuelve el enlace a pendiente tras un fallo de
// recepcion, si aun no caduco, para poder reintentar la subida.
func (a *app) restoreUpload(row uploadRow, token string) {
	_, _ = a.store.db.Exec(`UPDATE uploads SET status='pendiente',token_hash=?
		WHERE id=? AND status='subiendo' AND expires>?`,
		hashToken(token), row.ID, time.Now().Unix())
}

func (a *app) uploadSubmit(w http.ResponseWriter, r *http.Request) {
	// Cuota global primero: si ya hay subidas en curso, 429 sin
	// quemar el token.
	if !uploadAcquire() {
		w.Header().Set("Retry-After", "30")
		a.linkPage(w, r, http.StatusTooManyRequests, "Subida", `<h2>`+iconUpload+` Ocupado</h2><p class="muted">Ya hay subidas en curso. Espera un poco y reintenta con el mismo enlace.</p>`)
		return
	}
	defer uploadRelease()
	token := r.PathValue("token")
	row, ok := a.claimUpload(token)
	if !ok {
		a.linkPage(w, r, http.StatusGone, "Subida", `<h2>`+iconUpload+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se uso. Pide uno nuevo.</p>`)
		return
	}
	// Tope total del multipart: archivo (2 GiB) mas holgura de
	// cabeceras; sin el, partes extra llenan disco antes del archivo.
	r.Body = http.MaxBytesReader(w, r.Body, uploadMaxBytes+(1<<20))
	size, err := a.receiveUpload(r, row.Path)
	if err != nil {
		a.restoreUpload(row, token)
		a.linkPage(w, r, http.StatusBadRequest, "Subida", `<h2>`+iconUpload+` Error</h2><div class="err">`+html.EscapeString(err.Error())+`</div>`)
		return
	}
	_, _ = a.store.db.Exec(`UPDATE uploads SET status='guardado',token_hash='',size=?,tunnel_id=0 WHERE id=? AND status='subiendo'`, size, row.ID)
	a.scheduleTunnelRemove(row.TunnelID)
	a.linkPage(w, r, http.StatusOK, "Subida", `<h2>`+iconUpload+` Guardado</h2><p class="muted">Archivo guardado en <code>`+
		html.EscapeString(row.Path)+`</code> (`+strconv.FormatInt(size, 10)+` bytes). Ya puedes cerrar esta pagina.</p>`)
}

// receiveUpload guarda el multipart en streaming (sin cargar en RAM):
// temporal en el mismo directorio y rename al final.
func (a *app) receiveUpload(r *http.Request, dest string) (int64, error) {
	mr, err := r.MultipartReader()
	if err != nil {
		return 0, fmt.Errorf("se esperaba multipart/form-data")
	}
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			return 0, fmt.Errorf("no vino ningun archivo")
		}
		if err != nil {
			return 0, err
		}
		if part.FormName() != "file" {
			continue
		}
		dir := filepath.Dir(dest)
		if dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return 0, err
			}
		} else {
			dir = "."
		}
		tmp, err := os.CreateTemp(dir, ".subida-*")
		if err != nil {
			return 0, err
		}
		tmpName := tmp.Name()
		size, err := io.Copy(tmp, io.LimitReader(part, uploadMaxBytes+1))
		closeErr := tmp.Close()
		if err != nil || closeErr != nil {
			os.Remove(tmpName)
			if err != nil {
				return 0, err
			}
			return 0, closeErr
		}
		if size > uploadMaxBytes {
			os.Remove(tmpName)
			return 0, fmt.Errorf("archivo supera el limite de 2 GiB")
		}
		if err := os.Chmod(tmpName, 0o644); err != nil {
			os.Remove(tmpName)
			return 0, err
		}
		if err := os.Rename(tmpName, dest); err != nil {
			os.Remove(tmpName)
			return 0, err
		}
		return size, nil
	}
}

// --- question ---

const (
	questionMaxLen  = 2000 // pregunta y respuesta
	questionMaxOpts = 10
	questionOptLen  = 200
)

func (a *app) toolQuestion(raw json.RawMessage) (string, bool) {
	var args struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Question) == "" {
		return "question es obligatoria", true
	}
	if len(args.Question) > questionMaxLen {
		return "question demasiado larga (max 2000 caracteres)", true
	}
	if len(args.Options) > questionMaxOpts {
		return "demasiadas options (max 10)", true
	}
	for _, opt := range args.Options {
		if len(opt) > questionOptLen {
			return "option demasiado larga (max 200 caracteres)", true
		}
	}
	a.cleanupExpiredLinks()
	options, _ := json.Marshal(args.Options)
	token := randToken(32)
	expires := time.Now().Add(linkTokenTTL).Unix()
	res, err := a.store.db.Exec(`INSERT INTO questions(question,options,token_hash,status,expires,created)
		VALUES(?,?,?,'pendiente',?,?)`, args.Question, string(options), hashToken(token), expires, time.Now().Unix())
	if err != nil {
		return err.Error(), true
	}
	id, _ := res.LastInsertId()
	base, tunnelID, err := a.acquirePublicBase(fmt.Sprintf("pregunta-%d", id))
	if err != nil {
		return err.Error(), true
	}
	if tunnelID > 0 {
		_, _ = a.store.db.Exec(`UPDATE questions SET tunnel_id=? WHERE id=?`, tunnelID, id)
	}
	out, _ := json.Marshal(map[string]any{
		"id": id, "url": base + "/question/" + token,
		"estado": "pendiente", "expires": expires,
		"mensaje": "Dale esta URL al usuario para responder sin iniciar sesion (30 min, un solo uso). Consulta la respuesta con question_result y este id.",
	})
	return string(out), false
}

func (a *app) toolQuestionResult(raw json.RawMessage) (string, bool) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	a.cleanupExpiredLinks()
	var question, status, answer string
	var expires, answered int64
	err := a.store.db.QueryRow(`SELECT question,status,answer,expires,answered FROM questions WHERE id=?`, args.ID).
		Scan(&question, &status, &answer, &expires, &answered)
	if err == sql.ErrNoRows {
		return fmt.Sprintf("pregunta %d no existe", args.ID), true
	}
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(map[string]any{
		"id": args.ID, "question": question, "estado": status,
		"respuesta": answer, "expires": expires, "answered": answered,
	})
	return string(out), false
}

type questionRow struct {
	ID       int64
	Question string
	Options  []string
	Status   string
	Expires  int64
	TunnelID int64
}

func (a *app) questionByToken(token string) (questionRow, bool) {
	if token == "" {
		return questionRow{}, false
	}
	var row questionRow
	var options string
	err := a.store.db.QueryRow(`SELECT id,question,options,status,expires,tunnel_id FROM questions WHERE token_hash=?`,
		hashToken(token)).Scan(&row.ID, &row.Question, &options, &row.Status, &row.Expires, &row.TunnelID)
	if err != nil || row.Status != "pendiente" || row.Expires <= time.Now().Unix() {
		a.cleanupExpiredLinks()
		return questionRow{}, false
	}
	_ = json.Unmarshal([]byte(options), &row.Options)
	return row, true
}

func (a *app) questionPage(w http.ResponseWriter, r *http.Request) {
	row, ok := a.questionByToken(r.PathValue("token"))
	if !ok {
		a.linkPage(w, r, http.StatusGone, "Pregunta", `<h2>`+iconQuestion+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se respondio. Pide uno nuevo.</p>`)
		return
	}
	var b strings.Builder
	b.WriteString(`<h2>` + iconQuestion + ` Pregunta</h2><p>` + html.EscapeString(row.Question) + `</p>`)
	action := `/question/` + html.EscapeString(r.PathValue("token"))
	for _, opt := range row.Options {
		b.WriteString(`<form method="post" action="` + action + `" style="margin-bottom:10px">` +
			`<input type="hidden" name="answer" value="` + html.EscapeString(opt) + `">` +
			`<button class="btn ghost" type="submit" style="width:100%;justify-content:center">` + html.EscapeString(opt) + `</button></form>`)
	}
	b.WriteString(`<form method="post" action="` + action + `">` +
		`<label>Respuesta</label><input name="answer" maxlength="2000" required autofocus>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">Responder</button></form>` +
		`<p class="muted">Enlace valido hasta ` + time.Unix(row.Expires, 0).Format("15:04") + `</p>`)
	a.linkPage(w, r, http.StatusOK, "Pregunta", b.String())
}

func (a *app) questionSubmit(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	row, ok := a.questionByToken(r.PathValue("token"))
	if !ok {
		a.linkPage(w, r, http.StatusGone, "Pregunta", `<h2>`+iconQuestion+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se respondio. Pide uno nuevo.</p>`)
		return
	}
	answer := strings.TrimSpace(r.FormValue("answer"))
	if answer == "" || len(answer) > questionMaxLen {
		a.questionPage(w, r)
		return
	}
	// Respuesta atomica de un solo uso: solo gana quien pasa de
	// pendiente a respondido con el token aun vigente; una
	// carrera con el mismo enlace no pisa la primera respuesta.
	res, err := a.store.db.Exec(`UPDATE questions SET status='respondido',answer=?,answered=?,token_hash='',tunnel_id=0
		WHERE id=? AND status='pendiente' AND token_hash=? AND expires>?`,
		answer, time.Now().Unix(), row.ID, hashToken(r.PathValue("token")), time.Now().Unix())
	if err != nil {
		a.linkPage(w, r, http.StatusInternalServerError, "Pregunta", `<h2>`+iconQuestion+` Error</h2><p class="muted">No se pudo guardar la respuesta.</p>`)
		return
	}
	if n, _ := res.RowsAffected(); n != 1 {
		a.linkPage(w, r, http.StatusGone, "Pregunta", `<h2>`+iconQuestion+` Enlace no valido</h2><p class="muted">Este enlace expiro o ya se respondio. Pide uno nuevo.</p>`)
		return
	}
	a.scheduleTunnelRemove(row.TunnelID)
	a.linkPage(w, r, http.StatusOK, "Pregunta", `<h2>`+iconQuestion+` Gracias</h2><p class="muted">Respuesta guardada. Ya puedes cerrar esta pagina.</p>`)
}

// --- descargas ---

type downloadRow struct {
	ID        int64  `json:"id"`
	Path      string `json:"path"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Expires   int64  `json:"expires"`
	Downloads int64  `json:"downloads"`
	Status    string `json:"status"`
	Created   int64  `json:"created"`
	baseURL   string
	tokenEnc  string
	nonce     string
	tunnelID  int64
	revoked   bool
	hash      string
	fileID    string
	mtimeNs   int64
}

// downloadTokenKey deriva de secrets.key (TS-20), no de la APP_KEY
// que vive en la misma BD que el token cifrado.
func (a *app) downloadTokenKey() ([]byte, error) {
	serverKey, err := a.serverSecretKey()
	if err != nil {
		return nil, err
	}
	return sha256Of(append([]byte("thowishell-descarga-token-v2:"), serverKey...)), nil
}

func (a *app) legacyDownloadTokenKey() ([]byte, error) {
	appKey, err := a.store.appKey()
	if err != nil {
		return nil, err
	}
	return sha256Of(append([]byte("thowishell-descarga-token:"), appKey...)), nil
}

func (a *app) createDownload(path string, ttlHours int) (downloadRow, string, error) {
	a.cleanupExpiredLinks()
	// Resolver symlinks una vez y ligar el enlace a ese contenido:
	// abrir el destino real, exigir regular y hashearlo (TS-14).
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return downloadRow{}, "", err
	}
	abs, err := filepath.Abs(resolved)
	if err != nil {
		abs = resolved
	}
	f, info, err := openRegular(abs, downloadMax)
	if err != nil {
		return downloadRow{}, "", err
	}
	hash, size, err := hashOpenedFile(f, downloadMax)
	fid := fileIdentity(f)
	mtimeNs := info.ModTime().UnixNano()
	f.Close()
	if err != nil {
		return downloadRow{}, "", err
	}
	token := randToken(32)
	key, err := a.downloadTokenKey()
	if err != nil {
		return downloadRow{}, "", err
	}
	enc, nonce, err := encryptSecret(key, token)
	if err != nil {
		return downloadRow{}, "", err
	}
	expires := time.Now().Add(time.Duration(clampTTL(ttlHours)) * time.Hour).Unix()
	res, err := a.store.db.Exec(`INSERT INTO downloads(path,name,size,token_hash,token_enc,nonce,expires,created,content_hash,file_id,mtime_ns)
		VALUES(?,?,?,?,?,?,?,?,?,?,?)`, abs, filepath.Base(abs), size, hashToken(token), enc, nonce, expires, time.Now().Unix(), hash, fid, mtimeNs)
	if err != nil {
		return downloadRow{}, "", err
	}
	id, _ := res.LastInsertId()
	base, tunnelID, err := a.acquirePublicBase(fmt.Sprintf("descarga-%d", id))
	if err != nil {
		_, _ = a.store.db.Exec(`DELETE FROM downloads WHERE id=?`, id)
		return downloadRow{}, "", err
	}
	_, _ = a.store.db.Exec(`UPDATE downloads SET base_url=?,tunnel_id=? WHERE id=?`, base, tunnelID, id)
	row := downloadRow{ID: id, Path: abs, Name: filepath.Base(abs), Size: size,
		Expires: expires, Status: "activo", Created: time.Now().Unix(), baseURL: base,
		hash: hash, fileID: fid, mtimeNs: mtimeNs}
	return row, base + "/download/" + token, nil
}

func (a *app) listDownloads() []downloadRow {
	a.cleanupExpiredLinks()
	rows, err := a.store.db.Query(`SELECT id,path,name,size,expires,downloads,revoked,created,base_url,token_enc,nonce,tunnel_id
		FROM downloads ORDER BY id DESC`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []downloadRow{}
	now := time.Now().Unix()
	for rows.Next() {
		var d downloadRow
		var revoked int
		if err := rows.Scan(&d.ID, &d.Path, &d.Name, &d.Size, &d.Expires, &d.Downloads,
			&revoked, &d.Created, &d.baseURL, &d.tokenEnc, &d.nonce, &d.tunnelID); err != nil {
			continue
		}
		d.revoked = revoked == 1
		switch {
		case d.revoked:
			d.Status = "revocado"
		case d.Expires <= now:
			d.Status = "expirado"
		default:
			d.Status = "activo"
		}
		out = append(out, d)
	}
	return out
}

// downloadURL reconstruye la URL solo para el panel logueado.
func (a *app) downloadURL(d downloadRow) string {
	key, err := a.downloadTokenKey()
	if err != nil {
		return ""
	}
	token, err := decryptSecret(key, d.tokenEnc, d.nonce)
	if err != nil {
		// Enlaces anteriores a TS-20: clave vieja derivada de APP_KEY.
		if legacy, lerr := a.legacyDownloadTokenKey(); lerr == nil {
			token, err = decryptSecret(legacy, d.tokenEnc, d.nonce)
		}
	}
	if err != nil || d.baseURL == "" {
		return ""
	}
	return d.baseURL + "/download/" + token
}

func (a *app) revokeDownload(id int64) bool {
	var tunnelID int64
	err := a.store.db.QueryRow(`SELECT tunnel_id FROM downloads WHERE id=?`, id).Scan(&tunnelID)
	if err != nil {
		return false
	}
	_, _ = a.store.db.Exec(`UPDATE downloads SET revoked=1,tunnel_id=0 WHERE id=?`, id)
	a.scheduleTunnelRemove(tunnelID)
	return true
}

func (a *app) toolDownloadCreate(raw json.RawMessage) (string, bool) {
	var args struct {
		Path     string `json:"path"`
		TTLHours int    `json:"ttl_hours"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return "path es obligatorio", true
	}
	row, url, err := a.createDownload(args.Path, args.TTLHours)
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(map[string]any{
		"id": row.ID, "name": row.Name, "path": row.Path, "size": row.Size,
		"url": url, "expires": row.Expires, "estado": "activo",
		"mensaje": "Enlace de descarga valido hasta expirar (descargas ilimitadas, no muere al descargar). Administralo con download_list/download_revoke o en el panel Descargas.",
	})
	return string(out), false
}

func (a *app) toolDownloadList() (string, bool) {
	rows := a.listDownloads()
	// Sin token ni URL por MCP: la URL solo sale al crear y en el panel.
	out, _ := json.Marshal(rows)
	return string(out), false
}

func (a *app) toolDownloadRevoke(raw json.RawMessage) (string, bool) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	if !a.revokeDownload(args.ID) {
		return fmt.Sprintf("descarga %d no existe", args.ID), true
	}
	return fmt.Sprintf("descarga %d revocada", args.ID), false
}

// downloadServe: ruta publica. Descargas ilimitadas hasta expirar o
// revocar; Range via ServeContent para reanudar. Antes de servir se
// verifica que el archivo sigue siendo el ligado al crear el enlace
// (regular, tamano, inode, mtime y sha256 del contenido, TS-14):
// reemplazo, symlink a otro archivo o edicion => 410. Enlaces
// viejos sin hash (anteriores a TS-14) ya no sirven: crear uno nuevo.
func (a *app) downloadServe(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	var id int64
	var path, name, hash, fid string
	var expires, size, mtimeNs int64
	var revoked int
	err := a.store.db.QueryRow(`SELECT id,path,name,expires,revoked,size,content_hash,file_id,mtime_ns FROM downloads WHERE token_hash=?`,
		hashToken(token)).Scan(&id, &path, &name, &expires, &revoked, &size, &hash, &fid, &mtimeNs)
	gone := func(msg string) {
		a.linkPage(w, r, http.StatusGone, "Descarga", `<h2>`+iconDownload+` Enlace no valido</h2><p class="muted">`+msg+`</p>`)
	}
	if err != nil || revoked == 1 || expires <= time.Now().Unix() {
		a.cleanupExpiredLinks()
		gone("Este enlace expiro o fue revocado. Pide uno nuevo.")
		return
	}
	if hash == "" || size < 0 || size > downloadMax {
		gone("Este enlace es anterior a la verificacion de contenido. Pide uno nuevo.")
		return
	}
	// No seguir un symlink plantado despues: la ruta guardada ya era
	// la real; si ahora es symlink, el contenido no es el ligado.
	if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
		gone("El archivo ya no esta disponible.")
		return
	}
	f, info, err := openRegular(path, downloadMax)
	if err != nil {
		gone("El archivo ya no esta disponible.")
		return
	}
	defer f.Close()
	if info.Size() != size || info.ModTime().UnixNano() != mtimeNs ||
		(fid != "" && fileIdentity(f) != fid) {
		gone("El archivo cambio desde que se creo el enlace. Pide uno nuevo.")
		return
	}
	gotHash, gotSize, err := hashOpenedFile(f, downloadMax)
	if err != nil || gotHash != hash || gotSize != size {
		gone("El archivo cambio desde que se creo el enlace. Pide uno nuevo.")
		return
	}
	_, _ = a.store.db.Exec(`UPDATE downloads SET downloads=downloads+1 WHERE id=?`, id)
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(name, `"`, "")+`"`)
	w.Header().Set("Cache-Control", "no-store")
	// Servir como mucho los bytes ligados, aunque el archivo creciera
	// entre la verificacion y el envio.
	http.ServeContent(w, r, name, info.ModTime(), io.NewSectionReader(f, 0, size))
}

// --- panel Descargas ---

func (a *app) downloadsPage(w http.ResponseWriter, r *http.Request) {
	a.renderDownloads(w, r, "", "", false)
}

func (a *app) renderDownloads(w http.ResponseWriter, r *http.Request, errMsg, okMsg string, openCreate bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Descargas") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Descargas</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-descarga">` + iconPlus + `Crear enlace</button></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	if okMsg != "" {
		b.WriteString(`<div class="ok">` + okMsg + `</div>`)
	}
	csrf := `<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">`
	ttlVal := r.FormValue("ttl_hours")
	if ttlVal == "" {
		ttlVal = "24"
	}
	b.WriteString(modalHTML("modal-descarga", "Crear enlace", openCreate,
		`<form method="post" action="/downloads">`+csrf+
			`<label>Ruta del archivo (max 2 GiB)</label><input name="path" placeholder="/workdir/archivo.zip" value="`+html.EscapeString(r.FormValue("path"))+`" required>`+
			`<label>Horas de validez (1-24)</label><input name="ttl_hours" type="number" min="1" max="24" value="`+html.EscapeString(ttlVal)+`">`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear enlace</button></div></form>`))
	rows := a.listDownloads()
	if len(rows) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Archivo</th><th>Tamano</th><th>Expira</th><th>Descargas</th><th>Estado</th><th></th></tr>`)
		for _, d := range rows {
			url := a.downloadURL(d)
			copyBtn := ""
			if url != "" && d.Status == "activo" {
				copyBtn = `<button class="btn ghost" type="button" title="Copiar URL" aria-label="Copiar URL" data-copy="` +
					html.EscapeString(url) + `">` + iconCopy + `</button> `
			}
			b.WriteString(`<tr><td><code>` + html.EscapeString(d.Name) + `</code><br><span class="muted">` + html.EscapeString(d.Path) + `</span></td>` +
				`<td>` + strconv.FormatInt(d.Size, 10) + `</td>` +
				`<td>` + time.Unix(d.Expires, 0).Format("2006-01-02 15:04") + `</td>` +
				`<td>` + strconv.FormatInt(d.Downloads, 10) + `</td>` +
				`<td>` + html.EscapeString(d.Status) + `</td>` +
				`<td style="text-align:right;white-space:nowrap">` + copyBtn +
				confirmButton("/downloads/revoke/"+strconv.FormatInt(d.ID, 10),
					"Revocar enlace", "Se revocara el enlace de \u00ab"+d.Name+"\u00bb y ya no se podra descargar.",
					"Revocar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table></div>`)
	} else {
		b.WriteString(`<div class="card muted">Sin enlaces todavia.</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) createDownloadHandler(w http.ResponseWriter, r *http.Request) {
	ttl, _ := strconv.Atoi(r.FormValue("ttl_hours"))
	_, url, err := a.createDownload(strings.TrimSpace(r.FormValue("path")), ttl)
	if err != nil {
		a.renderDownloads(w, r, err.Error(), "", true)
		return
	}
	a.renderDownloads(w, r, "", `Enlace creado: <code>`+html.EscapeString(url)+`</code>`, false)
}

func (a *app) revokeDownloadHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.revokeDownload(id)
	http.Redirect(w, r, "/downloads", http.StatusSeeOther)
}
