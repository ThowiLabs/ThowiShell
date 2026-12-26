package main

// Pagina Conexiones: administra las conexiones OAuth autorizadas.
// Cada conexion tiene un nombre puesto por el usuario al autorizar
// (connection_name en la pantalla de autorizacion), editable aqui;
// eliminar revoca sus tokens de inmediato y la conexion desaparece
// de la lista (el cliente registrado se conserva para que, si
// vuelve a conectar, pase otra vez por la autorizacion con nombre).

import (
	"encoding/json"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const iconPencil = `<svg viewBox="0 0 24 24"><path d="M17 3a2.8 2.8 0 1 1 4 4L7.5 20.5 2 22l1.5-5.5Z"/></svg>`
const iconConn = `<svg viewBox="0 0 24 24"><path d="M10 14a5 5 0 0 0 7.5.5l3-3a5 5 0 0 0-7-7l-1.7 1.7"/><path d="M14 10a5 5 0 0 0-7.5-.5l-3 3a5 5 0 0 0 7 7l1.7-1.7"/></svg>`

const connNameMax = 80

// validConnName: nombre de conexion obligatorio y acotado.
func validConnName(name string) bool {
	return name != "" && utf8.RuneCountInString(name) <= connNameMax
}

type oauthConnection struct {
	ClientID   string
	Name       string // nombre de la conexion (puesto por el usuario)
	ClientName string // nombre original del cliente registrado
	Authorized int64
	LastUsed   int64
	Active     bool   // algun token (access o refresh) vigente
	Note       string // nota opcional, se muestra como chip junto al nombre
}

const connNoteMax = 80

// parseNote: nota opcional unica de la conexion. Se muestra como
// chip junto al nombre en Conexiones, pero no es una etiqueta:
// es un solo texto libre (con comas si el usuario quiere).
func parseNote(raw string) (string, bool) {
	note := strings.TrimSpace(raw)
	if utf8.RuneCountInString(note) > connNoteMax || strings.ContainsAny(note, "<>") {
		return "", false
	}
	return note, true
}

// decodeNote lee la nota guardada; las filas de la version anterior
// guardaban etiquetas como JSON (["a","b"]) y se unen en una nota.
func decodeNote(raw string) string {
	var old []string
	if json.Unmarshal([]byte(raw), &old) == nil {
		return strings.Join(old, ", ")
	}
	return strings.TrimSpace(raw)
}

func (a *app) listConnections() []oauthConnection {
	rows, err := a.store.db.Query(`
		SELECT c.client_id, c.conn_name, COALESCE(c.name,''), c.authorized, COALESCE(c.note,''),
			COALESCE((SELECT MAX(last_used) FROM oauth_tokens t
				WHERE t.client_id=c.client_id AND t.kind='access'),0),
			EXISTS(SELECT 1 FROM oauth_tokens t
				WHERE t.client_id=c.client_id AND t.expires>?)
		FROM oauth_clients c WHERE c.authorized>0
		ORDER BY c.authorized DESC`, time.Now().Unix())
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []oauthConnection
	for rows.Next() {
		var c oauthConnection
		var active int
		var noteRaw string
		if err := rows.Scan(&c.ClientID, &c.Name, &c.ClientName, &c.Authorized, &noteRaw, &c.LastUsed, &active); err != nil {
			return out
		}
		c.Active = active > 0
		c.Note = decodeNote(noteRaw)
		if c.Name == "" {
			c.Name = c.ClientName
		}
		if c.Name == "" {
			c.Name = c.ClientID
		}
		out = append(out, c)
	}
	return out
}

func fmtFecha(unix int64) string {
	if unix <= 0 {
		return "—"
	}
	return time.Unix(unix, 0).Format("2006-01-02 15:04")
}

func (a *app) connectionsPage(w http.ResponseWriter, r *http.Request) {
	a.renderConnections(w, r, "", "", "", "", http.StatusOK)
}

// renderConnections: errMsg/openClient/openName reabren el modal de
// renombrar con el error y el valor conservado tras un envio invalido.
func (a *app) renderConnections(w http.ResponseWriter, r *http.Request, errMsg, openClient, openName, openNote string, status int) {
	conns := a.listConnections()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Conexiones") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Conexiones</h1></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	if len(conns) == 0 {
		b.WriteString(`<div class="card muted">Sin conexiones OAuth todavia.</div>`)
	} else {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Cliente</th><th>Autorizada</th><th>Ultimo uso</th><th>Estado</th><th></th></tr>`)
		for i, c := range conns {
			estado := "Vencida"
			if c.Active {
				estado = "Activa"
			}
			cliente := c.ClientName
			if cliente == "" {
				cliente = "—"
			}
			modalID := "modal-conn-" + strconv.Itoa(i)
			chip := ""
			if c.Note != "" {
				chip = `<span class="note-chip"><span class="chip">` + html.EscapeString(c.Note) + `</span></span>`
			}
			b.WriteString(`<tr><td>` + html.EscapeString(c.Name) + chip + `</td><td>` +
				html.EscapeString(cliente) + `</td><td>` + fmtFecha(c.Authorized) +
				`</td><td>` + fmtFecha(c.LastUsed) + `</td><td>` + estado + `</td>` +
				`<td style="text-align:right;white-space:nowrap">` +
				`<button class="btn ghost" type="button" title="Editar nombre" aria-label="Editar nombre de ` +
				html.EscapeString(c.Name) + `" data-open-modal="` + modalID + `">` + iconPencil + `</button> ` +
				`<button class="btn danger" type="button" title="Eliminar conexion" aria-label="Eliminar conexion ` +
				html.EscapeString(c.Name) + `"` +
				` data-confirm-action="/connections/revoke"` +
				` data-confirm-client="` + html.EscapeString(c.ClientID) + `"` +
				` data-confirm-title="Eliminar conexion"` +
				` data-confirm-text="Se eliminara la conexion «` + html.EscapeString(c.Name) +
				`» y sus tokens dejaran de funcionar de inmediato. Si vuelve a conectar, tendra que autorizarse de nuevo."` +
				` data-confirm-label="Eliminar">` + iconTrash + `</button></td></tr>`)
			// Modal de renombrar: formulario solo tras boton, nunca inline.
			value := c.Name
			noteValue := c.Note
			open := false
			if openClient == c.ClientID {
				value, noteValue, open = openName, openNote, true
			}
			b.WriteString(modalHTML(modalID, "Editar conexion", open,
				`<form method="post" action="/connections/rename">`+
					`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
					`<input type="hidden" name="client_id" value="`+html.EscapeString(c.ClientID)+`">`+
					`<label>Nombre de la conexion</label>`+
					`<input name="name" value="`+html.EscapeString(value)+`" maxlength="80" required>`+
					`<label>Nota (opcional)</label>`+
					`<input name="note" value="`+html.EscapeString(noteValue)+`" placeholder="Ej. cuenta del trabajo" maxlength="80">`+
					`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
					`<button class="btn" type="submit">`+iconCheck+`Guardar</button></div></form>`))
		}
		b.WriteString(`</table></div>`)
	}
	b.WriteString(`</main></body></html>`)
	w.WriteHeader(status)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) renameConnection(w http.ResponseWriter, r *http.Request) {
	clientID := r.FormValue("client_id")
	name := strings.TrimSpace(r.FormValue("name"))
	noteRaw := r.FormValue("note")
	if _, present := r.Form["note"]; !present {
		noteRaw = r.FormValue("tags") // formularios viejos
	}
	note, ok := parseNote(noteRaw)
	if !validConnName(name) {
		a.renderConnections(w, r, "El nombre no puede estar vacio ni pasar de 80 caracteres.", clientID, name, noteRaw, http.StatusBadRequest)
		return
	}
	if !ok {
		a.renderConnections(w, r, "Nota invalida: maximo 80 caracteres.", clientID, name, noteRaw, http.StatusBadRequest)
		return
	}
	_, _ = a.store.db.Exec(`UPDATE oauth_clients SET conn_name=?, note=? WHERE client_id=? AND authorized>0`, name, note, clientID)
	http.Redirect(w, r, "/connections", http.StatusSeeOther)
}

// revokeConnection elimina la conexion: borra access/refresh tokens
// y codigos pendientes, y la marca no autorizada, todo en una
// transaccion. Sin ella, un canje de codigo/refresh en carrera
// podia emitir tokens despues del borrado y resucitar la conexion;
// ahora el canje verifica authorized dentro de su transaccion y
// una de las dos gana entera. El registro del cliente queda para
// que una reconexion pase por autorizacion.
func (a *app) revokeConnection(w http.ResponseWriter, r *http.Request) {
	clientID := r.FormValue("client_id")
	if clientID != "" {
		tx, err := a.store.db.Begin()
		if err == nil {
			defer tx.Rollback()
			_, err1 := tx.Exec(`DELETE FROM oauth_tokens WHERE client_id=?`, clientID)
			_, err2 := tx.Exec(`DELETE FROM oauth_codes WHERE client_id=?`, clientID)
			_, err3 := tx.Exec(`UPDATE oauth_clients SET authorized=0 WHERE client_id=?`, clientID)
			if err1 == nil && err2 == nil && err3 == nil {
				_ = tx.Commit()
			}
		}
	}
	http.Redirect(w, r, "/connections", http.StatusSeeOther)
}
