package main

// Atajos: tarjetas con un comando guardado (nombre, comando, cwd,
// icono, descripcion y nota) que el agente crea por MCP
// (shortcut_create/list/update/delete) y Yahir crea, edita y borra
// en el panel /shortcuts (boton + modal, confirmacion Material al
// borrar). El comando se ve en la tarjeta antes de ejecutar.
//   - Consola: abre la terminal web en una sesion efimera atada al
//     atajo lanzando el comando; al cerrar esa pestana se mata la
//     sesion y su arbol, o sea el comando se detiene.
//   - Segundo plano: lo arranca como proceso en segundo plano
//     (processes.go), visible y detenible en Procesos.
// Por MCP tambien se inicia (shortcut_start: segundo plano por
// defecto o consola efimera), se leen sus logs (shortcut_logs, la
// ultima corrida) y se detiene (shortcut_stop), reutilizando
// Procesos y las sesiones efimeras de terminal.
// Solo admin autenticado en el panel y conexiones MCP autorizadas,
// igual que el resto: aqui no hay permisos nuevos.

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const iconShortcut = `<svg viewBox="0 0 24 24"><path d="M13 2 4 14h6l-1 8 9-12h-6z"/></svg>`
const iconFolder = `<svg viewBox="0 0 24 24"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2z"/></svg>`

// Iconos elegibles de tarjeta: clave estable -> SVG del kit.
var shortcutIcons = map[string]string{
	"rayo":     iconShortcut,
	"terminal": iconTerm,
	"play":     iconPlay,
	"globo":    iconGlobe,
	"llave":    iconKey,
	"proceso":  iconProcess,
	"descarga": iconDownload,
	"carpeta":  iconFolder,
}

var shortcutIconOrder = []string{
	"rayo", "terminal", "play", "globo", "llave", "proceso", "descarga", "carpeta",
}

type shortcut struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Command     string `json:"command"`
	Cwd         string `json:"cwd,omitempty"`
	Icon        string `json:"icon"`
	Description string `json:"description,omitempty"`
	Note        string `json:"note,omitempty"`
	Created     int64  `json:"created"`
}

func cleanShortcut(s shortcut) (shortcut, error) {
	s.Name = strings.TrimSpace(s.Name)
	s.Command = strings.TrimSpace(s.Command)
	s.Cwd = strings.TrimSpace(s.Cwd)
	s.Icon = strings.TrimSpace(s.Icon)
	s.Description = strings.TrimSpace(s.Description)
	s.Note = strings.TrimSpace(s.Note)
	if s.Name == "" {
		return s, fmt.Errorf("el nombre es obligatorio")
	}
	if len([]rune(s.Name)) > 80 {
		return s, fmt.Errorf("el nombre supera 80 caracteres")
	}
	if s.Command == "" {
		return s, fmt.Errorf("el comando es obligatorio")
	}
	if len(s.Command) > 2000 {
		return s, fmt.Errorf("el comando supera 2000 caracteres")
	}
	if s.Icon == "" {
		s.Icon = "rayo"
	}
	if _, ok := shortcutIcons[s.Icon]; !ok {
		return s, fmt.Errorf("icono no valido: usa uno de %s", strings.Join(shortcutIconOrder, ", "))
	}
	if len([]rune(s.Description)) > 500 || len([]rune(s.Note)) > 500 {
		return s, fmt.Errorf("la descripcion y la nota admiten 500 caracteres")
	}
	return s, nil
}

func (a *app) listShortcuts() []shortcut {
	rows, err := a.store.db.Query(
		`SELECT id,name,command,cwd,icon,description,note,created FROM shortcuts ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []shortcut{}
	for rows.Next() {
		var s shortcut
		if err := rows.Scan(&s.ID, &s.Name, &s.Command, &s.Cwd, &s.Icon,
			&s.Description, &s.Note, &s.Created); err == nil {
			out = append(out, s)
		}
	}
	return out
}

func (a *app) shortcutByID(id int64) (shortcut, error) {
	var s shortcut
	err := a.store.db.QueryRow(
		`SELECT id,name,command,cwd,icon,description,note,created FROM shortcuts WHERE id=?`, id).
		Scan(&s.ID, &s.Name, &s.Command, &s.Cwd, &s.Icon, &s.Description, &s.Note, &s.Created)
	if err != nil {
		return s, fmt.Errorf("atajo %d no existe", id)
	}
	return s, nil
}

func (a *app) createShortcut(s shortcut) (shortcut, error) {
	s, err := cleanShortcut(s)
	if err != nil {
		return s, err
	}
	s.Created = time.Now().Unix()
	res, err := a.store.db.Exec(
		`INSERT INTO shortcuts(name,command,cwd,icon,description,note,created) VALUES(?,?,?,?,?,?,?)`,
		s.Name, s.Command, s.Cwd, s.Icon, s.Description, s.Note, s.Created)
	if err != nil {
		return s, err
	}
	s.ID, _ = res.LastInsertId()
	return s, nil
}

func (a *app) updateShortcut(s shortcut) (shortcut, error) {
	s, err := cleanShortcut(s)
	if err != nil {
		return s, err
	}
	res, err := a.store.db.Exec(
		`UPDATE shortcuts SET name=?,command=?,cwd=?,icon=?,description=?,note=? WHERE id=?`,
		s.Name, s.Command, s.Cwd, s.Icon, s.Description, s.Note, s.ID)
	if err != nil {
		return s, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s, fmt.Errorf("atajo %d no existe", s.ID)
	}
	return a.shortcutByID(s.ID)
}

func (a *app) deleteShortcut(id int64) bool {
	res, err := a.store.db.Exec(`DELETE FROM shortcuts WHERE id=?`, id)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// runShortcutConsole crea la sesion efimera de terminal y lanza el
// comando en su shell. Devuelve el id de sesion para /terminal.
func (a *app) runShortcutConsole(s shortcut) (string, error) {
	if a.term == nil {
		return "", fmt.Errorf("terminal no disponible")
	}
	sess, err := a.term.createEphemeral(s.Name, s.Cwd, s.ID)
	if err != nil {
		return "", err
	}
	if err := a.term.sendInput(sess, s.Command+"\r"); err != nil {
		a.term.killSession(sess)
		return "", err
	}
	return sess.id, nil
}

// --- Panel /shortcuts ---

func shortcutFormFields(csrf, action string, s shortcut, submitLabel string) string {
	var icons strings.Builder
	for _, key := range shortcutIconOrder {
		sel := ""
		if s.Icon == key {
			sel = " selected"
		}
		icons.WriteString(`<option value="` + key + `"` + sel + `>` + key + `</option>`)
	}
	return `<form method="post" action="` + action + `">` + csrf +
		`<label>Nombre</label><input name="name" value="` + html.EscapeString(s.Name) + `" maxlength="80" required>` +
		`<label>Comando</label><input name="command" value="` + html.EscapeString(s.Command) + `" placeholder="python3 servidor.py" required>` +
		`<label>Carpeta (opcional)</label><input name="cwd" value="` + html.EscapeString(s.Cwd) + `">` +
		`<label>Icono</label><select name="icon">` + icons.String() + `</select>` +
		`<label>Descripción</label><input name="description" value="` + html.EscapeString(s.Description) + `" maxlength="500">` +
		`<label>Nota</label><input name="note" value="` + html.EscapeString(s.Note) + `" maxlength="500">` +
		`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">` + iconCheck + submitLabel + `</button></div></form>`
}

func (a *app) shortcutsPage(w http.ResponseWriter, r *http.Request) {
	a.renderShortcuts(w, r, "", "")
}

// openModal: modal a reabrir tras error, con los valores enviados.
func (a *app) renderShortcuts(w http.ResponseWriter, r *http.Request, errMsg, openModal string) {
	shortcuts := a.listShortcuts()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	csrf := `<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">`
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Atajos") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Atajos</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-atajo-nuevo">` + iconPlus + `Nuevo atajo</button></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	formVal := func(s shortcut) shortcut {
		if openModal == "" {
			return s
		}
		return shortcut{ID: s.ID, Name: r.FormValue("name"), Command: r.FormValue("command"),
			Cwd: r.FormValue("cwd"), Icon: r.FormValue("icon"),
			Description: r.FormValue("description"), Note: r.FormValue("note")}
	}
	nuevo := shortcut{Icon: "rayo"}
	if openModal == "modal-atajo-nuevo" {
		nuevo = formVal(nuevo)
	}
	b.WriteString(modalHTML("modal-atajo-nuevo", "Nuevo atajo", openModal == "modal-atajo-nuevo",
		shortcutFormFields(csrf, "/shortcuts", nuevo, "Crear atajo")))
	if len(shortcuts) == 0 {
		b.WriteString(`<div class="card muted">Sin atajos todavia.</div>`)
	} else {
		b.WriteString(`<div class="shortcuts-grid">`)
		for _, s := range shortcuts {
			icon := shortcutIcons[s.Icon]
			if icon == "" {
				icon = iconShortcut
			}
			editID := "modal-atajo-" + strconv.FormatInt(s.ID, 10)
			b.WriteString(`<div class="card shortcut"><div class="shortcut-head">` +
				`<span class="total-icon">` + icon + `</span><strong>` + html.EscapeString(s.Name) + `</strong></div>`)
			if s.Description != "" {
				b.WriteString(`<p class="muted">` + html.EscapeString(s.Description) + `</p>`)
			}
			b.WriteString(`<pre class="shortcut-command"><code>` + html.EscapeString(s.Command) + `</code></pre>`)
			if s.Cwd != "" {
				b.WriteString(`<p class="muted">` + iconFolder + ` ` + html.EscapeString(s.Cwd) + `</p>`)
			}
			if s.Note != "" {
				b.WriteString(`<p class="muted">Nota: ` + html.EscapeString(s.Note) + `</p>`)
			}
			idStr := strconv.FormatInt(s.ID, 10)
			b.WriteString(`<div class="shortcut-actions">` +
				`<form method="post" action="/shortcuts/` + idStr + `/console">` + csrf +
				`<button class="btn" type="submit" title="Abrir consola con el comando; al cerrarla se detiene">` +
				iconTerm + `Consola</button></form>` +
				`<form method="post" action="/shortcuts/` + idStr + `/background">` + csrf +
				`<button class="btn ghost" type="submit" title="Ejecutar en segundo plano como proceso">` +
				iconPlay + `Segundo plano</button></form>` +
				`<button class="btn ghost" type="button" title="Editar atajo" aria-label="Editar atajo ` +
				html.EscapeString(s.Name) + `" data-open-modal="` + editID + `">` + iconPencil + `</button>` +
				confirmButton("/shortcuts/"+idStr+"/delete",
					"Eliminar atajo", "Se eliminara el atajo «"+s.Name+"». El comando no se ejecutara ni se borrara nada mas.",
					"Eliminar", iconTrash, "danger") +
				`</div></div>`)
			vals := s
			if openModal == editID {
				vals = formVal(s)
			}
			b.WriteString(modalHTML(editID, "Editar atajo", openModal == editID,
				shortcutFormFields(csrf, "/shortcuts/"+idStr+"/edit", vals, "Guardar")))
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func shortcutFromForm(r *http.Request) shortcut {
	return shortcut{Name: r.FormValue("name"), Command: r.FormValue("command"),
		Cwd: r.FormValue("cwd"), Icon: r.FormValue("icon"),
		Description: r.FormValue("description"), Note: r.FormValue("note")}
}

func (a *app) createShortcutHandler(w http.ResponseWriter, r *http.Request) {
	if _, err := a.createShortcut(shortcutFromForm(r)); err != nil {
		a.renderShortcuts(w, r, err.Error(), "modal-atajo-nuevo")
		return
	}
	http.Redirect(w, r, "/shortcuts", http.StatusSeeOther)
}

func (a *app) editShortcutHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s := shortcutFromForm(r)
	s.ID = id
	if _, err := a.updateShortcut(s); err != nil {
		a.renderShortcuts(w, r, err.Error(), "modal-atajo-"+strconv.FormatInt(id, 10))
		return
	}
	http.Redirect(w, r, "/shortcuts", http.StatusSeeOther)
}

func (a *app) deleteShortcutHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.deleteShortcut(id)
	http.Redirect(w, r, "/shortcuts", http.StatusSeeOther)
}

func (a *app) consoleShortcutHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s, err := a.shortcutByID(id)
	if err != nil {
		a.renderShortcuts(w, r, err.Error(), "")
		return
	}
	sessID, err := a.runShortcutConsole(s)
	if err != nil {
		a.renderShortcuts(w, r, err.Error(), "")
		return
	}
	http.Redirect(w, r, "/terminal?sesion="+sessID, http.StatusSeeOther)
}

func (a *app) backgroundShortcutHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	s, err := a.shortcutByID(id)
	if err != nil {
		a.renderShortcuts(w, r, err.Error(), "")
		return
	}
	p, err := a.procs.start(s.Name, s.Command, s.Cwd, baseEnv(false), nil, false, "")
	if err != nil {
		a.renderShortcuts(w, r, err.Error(), "")
		return
	}
	a.procs.tagShortcut(p, s.ID)
	http.Redirect(w, r, "/processes", http.StatusSeeOther)
}

// --- MCP ---

type shortcutArgs struct {
	ID          int64   `json:"id"`
	Name        *string `json:"name"`
	Command     *string `json:"command"`
	Cwd         *string `json:"cwd"`
	Icon        *string `json:"icon"`
	Description *string `json:"description"`
	Note        *string `json:"note"`
	Nota        *string `json:"nota"`
}

func (args shortcutArgs) apply(s shortcut) shortcut {
	if args.Name != nil {
		s.Name = *args.Name
	}
	if args.Command != nil {
		s.Command = *args.Command
	}
	if args.Cwd != nil {
		s.Cwd = *args.Cwd
	}
	if args.Icon != nil {
		s.Icon = *args.Icon
	}
	if args.Description != nil {
		s.Description = *args.Description
	}
	if args.Note != nil {
		s.Note = *args.Note
	} else if args.Nota != nil {
		s.Note = *args.Nota
	}
	return s
}

func (a *app) toolShortcutCreate(raw json.RawMessage) (string, bool) {
	var args shortcutArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "argumentos invalidos", true
	}
	s, err := a.createShortcut(args.apply(shortcut{}))
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(s)
	return string(out), false
}

func (a *app) toolShortcutList() (string, bool) {
	out, _ := json.Marshal(a.listShortcuts())
	return string(out), false
}

func (a *app) toolShortcutUpdate(raw json.RawMessage) (string, bool) {
	var args shortcutArgs
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	s, err := a.shortcutByID(args.ID)
	if err != nil {
		return err.Error(), true
	}
	s, err = a.updateShortcut(args.apply(s))
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(s)
	return string(out), false
}

func (a *app) toolShortcutDelete(raw json.RawMessage) (string, bool) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	if !a.deleteShortcut(args.ID) {
		return fmt.Sprintf("atajo %d no existe", args.ID), true
	}
	return fmt.Sprintf("atajo %d eliminado", args.ID), false
}

// --- MCP: iniciar, logs y detener la ultima corrida ---

type shortcutRunArgs struct {
	ID        int64  `json:"id"`
	Mode      string `json:"mode"`
	Offset    *int64 `json:"offset"`
	Tail      int    `json:"tail"`
	Force     bool   `json:"force"`
	ProcessID int64  `json:"process_id"`
	SessionID string `json:"session_id"`
}

// latestShortcutRun devuelve la corrida mas reciente del atajo: el
// proceso en segundo plano o la consola efimera, lo que haya
// arrancado despues. Solo uno de los dos viene no nulo.
func (a *app) latestShortcutRun(id int64) (*bgProcess, *termSession) {
	var proc *bgProcess
	if a.procs != nil {
		for _, p := range a.procs.list() {
			p.mu.Lock()
			ok := p.ShortcutID == id
			p.mu.Unlock()
			if ok && (proc == nil || p.Started >= proc.Started) {
				proc = p
			}
		}
	}
	var sess *termSession
	if a.term != nil {
		for _, s := range a.term.list() {
			s.mu.Lock()
			ok := s.efimera && s.atajoID == id
			creada := s.created
			s.mu.Unlock()
			if !ok {
				continue
			}
			if sess == nil {
				sess = s
				continue
			}
			sess.mu.Lock()
			antes := sess.created
			sess.mu.Unlock()
			if !creada.Before(antes) {
				sess = s
			}
		}
	}
	if proc != nil && sess != nil {
		sess.mu.Lock()
		creada := sess.created.Unix()
		sess.mu.Unlock()
		if creada > proc.Started {
			return nil, sess
		}
		return proc, nil
	}
	return proc, sess
}

func (a *app) toolShortcutStart(raw json.RawMessage) (string, bool) {
	var args shortcutRunArgs
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	s, err := a.shortcutByID(args.ID)
	if err != nil {
		return err.Error(), true
	}
	mode := strings.ToLower(strings.TrimSpace(args.Mode))
	if mode == "" {
		mode = "background"
	}
	switch mode {
	case "background", "segundo_plano", "fondo":
		p, err := a.procs.start(s.Name, s.Command, s.Cwd, baseEnv(false), nil, false, "")
		if err != nil {
			return err.Error(), true
		}
		a.procs.tagShortcut(p, s.ID)
		out, _ := json.Marshal(map[string]any{
			"shortcut_id": s.ID, "nombre": s.Name, "mode": "background",
			"process_id": p.ID, "pid": p.PID, "estado": "corriendo",
			"comando": s.Command,
			"nota":    "Lee su salida con shortcut_logs {id} y detenlo con shortcut_stop {id}.",
		})
		return string(out), false
	case "console", "consola":
		sessID, err := a.runShortcutConsole(s)
		if err != nil {
			return err.Error(), true
		}
		out, _ := json.Marshal(map[string]any{
			"shortcut_id": s.ID, "nombre": s.Name, "mode": "console",
			"session_id": sessID, "estado": "corriendo",
			"terminal": "/terminal?sesion=" + sessID,
			"comando":  s.Command,
			"nota":     "Consola efimera: lee su salida con shortcut_logs {id} y detenla con shortcut_stop {id}.",
		})
		return string(out), false
	default:
		return "mode debe ser background (defecto) o console", true
	}
}

// stripANSI quita secuencias de escape para que los logs de una
// consola se lean como texto plano.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) {
			switch s[i+1] {
			case '[': // CSI ... letra final
				i += 2
				for i < len(s) && !(s[i] >= 0x40 && s[i] <= 0x7e) {
					i++
				}
				continue
			case ']': // OSC ... BEL o ESC \
				i += 2
				for i < len(s) && s[i] != 0x07 && !(s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\') {
					i++
				}
				if i < len(s) && s[i] == 0x1b {
					i++
				}
				continue
			default:
				i++
				continue
			}
		}
		if s[i] != '\r' {
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

func (a *app) toolShortcutLogs(raw json.RawMessage) (string, bool) {
	var args shortcutRunArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "argumentos invalidos", true
	}
	var proc *bgProcess
	var sess *termSession
	switch {
	case args.ProcessID > 0:
		if a.procs != nil {
			proc = a.procs.get(args.ProcessID)
		}
		if proc == nil {
			return fmt.Sprintf("proceso %d no existe", args.ProcessID), true
		}
	case args.SessionID != "":
		if a.term != nil {
			sess = a.term.get(args.SessionID)
		}
		if sess == nil {
			return "sesion " + args.SessionID + " no existe", true
		}
	case args.ID > 0:
		if _, err := a.shortcutByID(args.ID); err != nil {
			return err.Error(), true
		}
		proc, sess = a.latestShortcutRun(args.ID)
		if proc == nil && sess == nil {
			return fmt.Sprintf("el atajo %d no tiene corridas todavia: inicialo con shortcut_start", args.ID), true
		}
	default:
		return "id es obligatorio", true
	}
	tail := args.Tail
	if tail <= 0 || tail > procLogChunk {
		tail = procLogChunk
	}
	if proc != nil {
		var data []byte
		var desde, hasta int64
		var truncado bool
		if args.Offset != nil {
			data, desde, hasta, truncado = proc.logs.read(*args.Offset, procLogChunk)
		} else {
			data, desde, hasta, truncado = proc.logs.tail(tail)
		}
		proc.mu.Lock()
		status, exit := proc.Status, proc.ExitCode
		proc.mu.Unlock()
		m := map[string]any{
			"shortcut_id": proc.ShortcutID, "fuente": "background",
			"process_id": proc.ID, "pid": proc.PID, "estado": status,
			"desde": desde, "hasta": hasta, "truncado": truncado,
			"salida": string(data),
		}
		if exit != nil {
			m["exit_code"] = *exit
		}
		out, _ := json.Marshal(m)
		return string(out), false
	}
	sess.mu.Lock()
	var data []byte
	var desde, hasta int64
	var truncado bool
	if args.Offset != nil {
		data, desde, hasta, truncado = sess.replayLocked(*args.Offset)
		if int64(len(data)) > procLogChunk {
			data = data[:procLogChunk]
			hasta = desde + procLogChunk
		}
	} else {
		inicio := sess.total - int64(tail)
		if inicio < 0 {
			inicio = 0
		}
		data, desde, hasta, truncado = sess.replayLocked(inicio)
	}
	estado, proceso, ocupado := sess.estado, sess.proceso, sess.ocupado
	sess.mu.Unlock()
	out, _ := json.Marshal(map[string]any{
		"shortcut_id": sess.atajoID, "fuente": "console",
		"session_id": sess.id, "estado": estado, "proceso": proceso,
		"ocupado": ocupado, "desde": desde, "hasta": hasta,
		"truncado": truncado, "salida": stripANSI(string(data)),
	})
	return string(out), false
}

func (a *app) toolShortcutStop(raw json.RawMessage) (string, bool) {
	var args shortcutRunArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "argumentos invalidos", true
	}
	var proc *bgProcess
	var sess *termSession
	switch {
	case args.ProcessID > 0:
		if a.procs != nil {
			proc = a.procs.get(args.ProcessID)
		}
		if proc == nil {
			return fmt.Sprintf("proceso %d no existe", args.ProcessID), true
		}
	case args.SessionID != "":
		if a.term != nil {
			sess = a.term.get(args.SessionID)
		}
		if sess == nil {
			return "sesion " + args.SessionID + " no existe", true
		}
	case args.ID > 0:
		if _, err := a.shortcutByID(args.ID); err != nil {
			return err.Error(), true
		}
		proc, sess = a.latestShortcutRun(args.ID)
		if proc == nil && sess == nil {
			return fmt.Sprintf("el atajo %d no tiene corridas que detener", args.ID), true
		}
	default:
		return "id es obligatorio", true
	}
	if proc != nil {
		view, err := a.procs.stop(proc.ID, args.Force)
		if err != nil {
			return err.Error(), true
		}
		view["shortcut_id"] = proc.ShortcutID
		view["fuente"] = "background"
		out, _ := json.Marshal(view)
		return string(out), false
	}
	a.term.killSession(sess)
	out, _ := json.Marshal(map[string]any{
		"shortcut_id": sess.atajoID, "fuente": "console",
		"session_id": sess.id, "estado": "detenida",
	})
	return string(out), false
}
