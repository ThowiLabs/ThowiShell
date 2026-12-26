package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// Taste: preferencias del usuario (estilo, herramientas, reglas) que
// los agentes aplican sin que se las repita, tipo CommandCode pero
// adaptado a MCP. Dos niveles: global en SQLite (panel) y proyecto
// en .thowishell/taste.md (markdown editable a mano y versionable;
// si se borra el proyecto, se va con el). El proyecto gana en
// conflicto. No se inyecta en cada llamada: la obligacion de
// consultarlo va en la descripcion de las herramientas clave.

const tasteObligation = " TASTE OBLIGATORIO: antes de tu primera edicion en un proyecto llama taste_get con su ruta y aplica esas preferencias; si el usuario corrige tu estilo, guardalo con taste_learn."

const (
	tasteMaxPref  = 500   // caracteres por preferencia
	tasteMaxTotal = 65536 // bytes del taste.md / global
	tasteMaxCount = 200
)

const iconTaste = `<svg viewBox="0 0 24 24"><path d="M12 3l1.8 4.6L18 9l-4.2 1.4L12 15l-1.8-4.6L6 9l4.2-1.4z"/><path d="M19 15l.9 2.1L22 18l-2.1.9L19 21l-.9-2.1L16 18l2.1-.9z"/></svg>`

type tastePref struct {
	ID     int64  `json:"id"`
	Text   string `json:"text"`
	Date   string `json:"date,omitempty"`
	Source string `json:"source,omitempty"`
	Scope  string `json:"scope"`
}

// normalizeTaste para deduplicar: minusculas, sin acentos ni
// puntuacion, espacios colapsados.
func normalizeTaste(s string) string {
	var b strings.Builder
	lastSpace := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch r {
		case 'á', 'à', 'ä', 'â':
			r = 'a'
		case 'é', 'è', 'ë', 'ê':
			r = 'e'
		case 'í', 'ì', 'ï', 'î':
			r = 'i'
		case 'ó', 'ò', 'ö', 'ô':
			r = 'o'
		case 'ú', 'ù', 'ü', 'û':
			r = 'u'
		case 'ñ':
			r = 'n'
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
			lastSpace = false
		} else if !lastSpace {
			b.WriteByte(' ')
			lastSpace = true
		}
	}
	return strings.TrimSpace(b.String())
}

// searchTaste filtra por palabras clave: sin acentos ni
// mayusculas (normalizeTaste) y con varias palabras todas deben
// coincidir como subcadena del texto. Conserva el orden recibido
// (proyecto antes que global en el combinado).
func searchTaste(prefs []tastePref, query string) []tastePref {
	words := strings.Fields(normalizeTaste(query))
	if len(words) == 0 {
		return prefs
	}
	out := []tastePref{}
	for _, p := range prefs {
		hay := normalizeTaste(p.Text)
		ok := true
		for _, w := range words {
			if !strings.Contains(hay, w) {
				ok = false
				break
			}
		}
		if ok {
			out = append(out, p)
		}
	}
	return out
}

func cleanTasteText(s string) (string, error) {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return "", errors.New("preference es obligatoria")
	}
	if len([]rune(s)) > tasteMaxPref {
		return "", fmt.Errorf("preference demasiado larga (maximo %d caracteres)", tasteMaxPref)
	}
	return s, nil
}

// --- Global (SQLite) ---

func (a *app) tasteGlobal() []tastePref {
	rows, err := a.store.db.Query(`SELECT id,text,created,source FROM taste_global ORDER BY id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []tastePref
	for rows.Next() {
		var p tastePref
		var created int64
		if err := rows.Scan(&p.ID, &p.Text, &created, &p.Source); err == nil {
			p.Scope = "global"
			p.Date = time.Unix(created, 0).Format("2006-01-02")
			out = append(out, p)
		}
	}
	return out
}

func (a *app) tasteLearnGlobal(text, source string) (tastePref, bool, error) {
	for _, p := range a.tasteGlobal() {
		if normalizeTaste(p.Text) == normalizeTaste(text) {
			return p, false, nil // ya existia: no duplicar
		}
	}
	if len(a.tasteGlobal()) >= tasteMaxCount {
		return tastePref{}, false, fmt.Errorf("taste global lleno (maximo %d preferencias)", tasteMaxCount)
	}
	res, err := a.store.db.Exec(`INSERT INTO taste_global(text,created,source) VALUES(?,?,?)`,
		text, time.Now().Unix(), source)
	if err != nil {
		return tastePref{}, false, err
	}
	id, _ := res.LastInsertId()
	return tastePref{ID: id, Text: text, Date: time.Now().Format("2006-01-02"), Source: source, Scope: "global"}, true, nil
}

// --- Proyecto (.thowishell/taste.md) ---

// tasteProjectDir valida la ruta: debe ser un directorio existente.
// Devuelve la ruta absoluta limpia.
func tasteProjectDir(project string) (string, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return "", errors.New("project es obligatorio para scope=project")
	}
	abs, err := filepath.Abs(project)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("proyecto no existe: %s", abs)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("project no es un directorio: %s", abs)
	}
	return abs, nil
}

func tasteFilePath(project string) string {
	return filepath.Join(project, ".thowishell", "taste.md")
}

// parseTasteMD tolerante a edicion manual: lineas "- texto",
// "- [2026-01-02] texto (via ChatGPT)", "* texto". Ignora
// encabezados y lineas vacias.
func parseTasteMD(data string) []tastePref {
	var out []tastePref
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
			line = strings.TrimSpace(line[2:])
		} else {
			continue
		}
		p := tastePref{Scope: "project"}
		if strings.HasPrefix(line, "[") {
			if end := strings.Index(line, "]"); end > 0 {
				p.Date = strings.TrimSpace(line[1:end])
				line = strings.TrimSpace(line[end+1:])
			}
		}
		if i := strings.LastIndex(line, " (via "); i > 0 && strings.HasSuffix(line, ")") {
			p.Source = strings.TrimSpace(line[i+6 : len(line)-1])
			line = strings.TrimSpace(line[:i])
		}
		p.Text = line
		if p.Text != "" {
			p.ID = int64(len(out) + 1)
			out = append(out, p)
		}
	}
	return out
}

func renderTasteMD(prefs []tastePref) string {
	var b strings.Builder
	b.WriteString("# Taste del proyecto\n\nPreferencias del usuario para este proyecto. ThowiShell las entrega a los agentes con taste_get; edita a mano si quieres.\n\n")
	for _, p := range prefs {
		b.WriteString("- ")
		if p.Date != "" {
			b.WriteString("[" + p.Date + "] ")
		}
		b.WriteString(p.Text)
		if p.Source != "" {
			b.WriteString(" (via " + p.Source + ")")
		}
		b.WriteString("\n")
	}
	return b.String()
}

func tasteProjectPrefs(project string) []tastePref {
	data, err := readRegularLimited(tasteFilePath(project), tasteMaxTotal)
	if err != nil {
		return nil
	}
	return parseTasteMD(string(data))
}

// writeTasteProject escribe solo dentro de .thowishell/ del
// proyecto, rechazando symlinks que apunten fuera.
func writeTasteProject(project string, prefs []tastePref) error {
	dir := filepath.Join(project, ".thowishell")
	if info, err := os.Lstat(dir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return errors.New(".thowishell no es un directorio real (symlink rechazado)")
		}
	} else if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	path := tasteFilePath(project)
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return errors.New("taste.md es un symlink (rechazado)")
	}
	content := renderTasteMD(prefs)
	if len(content) > tasteMaxTotal {
		return fmt.Errorf("taste del proyecto demasiado grande (maximo %d bytes)", tasteMaxTotal)
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

func tasteLearnProject(project, text, source string) (tastePref, bool, error) {
	prefs := tasteProjectPrefs(project)
	for _, p := range prefs {
		if normalizeTaste(p.Text) == normalizeTaste(text) {
			return p, false, nil
		}
	}
	if len(prefs) >= tasteMaxCount {
		return tastePref{}, false, fmt.Errorf("taste del proyecto lleno (maximo %d preferencias)", tasteMaxCount)
	}
	p := tastePref{ID: int64(len(prefs) + 1), Text: text,
		Date: time.Now().Format("2006-01-02"), Source: source, Scope: "project"}
	if err := writeTasteProject(project, append(prefs, p)); err != nil {
		return tastePref{}, false, err
	}
	return p, true, nil
}

// tasteReferences: archivos de reglas que ya viven en el proyecto.
// Se devuelve la referencia (y extracto corto si es pequeno) para
// que el agente los lea con read, sin volcar archivos enormes.
func tasteReferences(project string) []map[string]any {
	var out []map[string]any
	for _, rel := range []string{"AGENTS.md", "DESIGN.md", filepath.Join(".commandcode", "taste", "taste.md")} {
		path := filepath.Join(project, rel)
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		ref := map[string]any{"path": path, "bytes": info.Size(),
			"nota": "reglas del proyecto: leelo con read antes de editar"}
		if info.Mode().IsRegular() && info.Size() <= 4096 {
			if data, err := readRegularLimited(path, 4096); err == nil {
				ref["contenido"] = string(data)
			}
		} else {
			ref["nota"] = "reglas del proyecto (grande): leelo con read por secciones antes de editar"
		}
		out = append(out, ref)
	}
	return out
}

// --- Herramientas MCP ---

type tasteArgs struct {
	Project    string `json:"project"`
	Query      string `json:"query"`
	Preference string `json:"preference"`
	Scope      string `json:"scope"`
	ID         int64  `json:"id"`
	Text       string `json:"text"`
}

func (a *app) toolTasteGet(raw json.RawMessage) (string, bool) {
	var args tasteArgs
	_ = json.Unmarshal(raw, &args)
	global := a.tasteGlobal()
	var project []tastePref
	var refs []map[string]any
	projectPath := ""
	if strings.TrimSpace(args.Project) != "" {
		abs, err := tasteProjectDir(args.Project)
		if err != nil {
			return err.Error(), true
		}
		projectPath = abs
		project = tasteProjectPrefs(abs)
		refs = tasteReferences(abs)
	}
	if global == nil {
		global = []tastePref{}
	}
	if project == nil {
		project = []tastePref{}
	}
	combined := append(append([]tastePref{}, project...), global...)
	result := map[string]any{
		"project":       projectPath,
		"global":        global,
		"project_taste": project,
		"combined":      combined,
		"references":    refs,
		"nota":          "Aplica estas preferencias; el taste del proyecto gana sobre el global en conflicto. Si el usuario corrige tu estilo, guardalo con taste_learn.",
	}
	if q := strings.TrimSpace(args.Query); q != "" {
		// Busqueda: solo coincidencias, sin referencias, para no
		// leer todo el taste cuando solo se busca algo concreto.
		global = searchTaste(global, q)
		project = searchTaste(project, q)
		combined = searchTaste(combined, q)
		result["global"] = global
		result["project_taste"] = project
		result["combined"] = combined
		result["references"] = []map[string]any{}
		result["query"] = q
		result["total"] = len(combined)
		result["nota"] = "Coincidencias de la busqueda en el taste (todas las palabras deben coincidir, sin acentos ni mayusculas); el proyecto gana en conflicto. Sin query, taste_get devuelve todo."
	}
	out, _ := json.Marshal(result)
	return string(out), false
}

func (a *app) toolTasteLearn(raw json.RawMessage, source string) (string, bool) {
	var args tasteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "argumentos invalidos", true
	}
	text, err := cleanTasteText(args.Preference)
	if err != nil {
		return err.Error(), true
	}
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope == "" {
		scope = "project"
	}
	var p tastePref
	var created bool
	switch scope {
	case "global":
		p, created, err = a.tasteLearnGlobal(text, source)
	case "project":
		var abs string
		abs, err = tasteProjectDir(args.Project)
		if err == nil {
			p, created, err = tasteLearnProject(abs, text, source)
		}
	default:
		return "scope debe ser global o project", true
	}
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(map[string]any{"guardada": created, "ya_existia": !created, "preferencia": p})
	return string(out), false
}

func (a *app) toolTasteForget(raw json.RawMessage) (string, bool) {
	var args tasteArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return "argumentos invalidos", true
	}
	scope := strings.ToLower(strings.TrimSpace(args.Scope))
	if scope == "" {
		scope = "project"
	}
	match := func(p tastePref) bool {
		if args.ID > 0 && p.ID == args.ID {
			return true
		}
		t := strings.TrimSpace(args.Text)
		return t != "" && (normalizeTaste(p.Text) == normalizeTaste(t) ||
			strings.Contains(normalizeTaste(p.Text), normalizeTaste(t)))
	}
	switch scope {
	case "global":
		for _, p := range a.tasteGlobal() {
			if match(p) {
				_, err := a.store.db.Exec(`DELETE FROM taste_global WHERE id=?`, p.ID)
				if err != nil {
					return err.Error(), true
				}
				out, _ := json.Marshal(map[string]any{"eliminada": p})
				return string(out), false
			}
		}
		return "preferencia global no encontrada", true
	case "project":
		abs, err := tasteProjectDir(args.Project)
		if err != nil {
			return err.Error(), true
		}
		prefs := tasteProjectPrefs(abs)
		for i, p := range prefs {
			if match(p) {
				rest := append(append([]tastePref{}, prefs[:i]...), prefs[i+1:]...)
				if err := writeTasteProject(abs, rest); err != nil {
					return err.Error(), true
				}
				out, _ := json.Marshal(map[string]any{"eliminada": p})
				return string(out), false
			}
		}
		return "preferencia del proyecto no encontrada", true
	default:
		return "scope debe ser global o project", true
	}
}

// bearerIdentity: nombre de la conexion que llama (token del panel
// u OAuth con nombre), para registrar el origen del aprendizaje.
func (s *store) bearerIdentity(tok string) string {
	h := hashToken(tok)
	var name string
	if err := s.db.QueryRow(`SELECT name FROM mcp_tokens WHERE token_hash=?`, h).Scan(&name); err == nil && name != "" {
		return name
	}
	if err := s.db.QueryRow(`SELECT c.conn_name FROM oauth_tokens t
		JOIN oauth_clients c ON c.client_id=t.client_id
		WHERE t.token_hash=? AND t.kind='access'`, h).Scan(&name); err == nil && name != "" {
		return name
	}
	return ""
}

// bearerClientID: identificador publico de la conexion que llama,
// para las herramientas de modulo (api.CallContext). OAuth: su
// client_id. Token Bearer estatico: "token:<id>". Nunca el nombre
// ni la nota privados de la conexion.
func (s *store) bearerClientID(tok string) string {
	h := hashToken(tok)
	var clientID string
	if err := s.db.QueryRow(`SELECT client_id FROM oauth_tokens
		WHERE token_hash=? AND kind='access'`, h).Scan(&clientID); err == nil && clientID != "" {
		return clientID
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM mcp_tokens WHERE token_hash=?`, h).Scan(&id); err == nil {
		return "token:" + strconv.FormatInt(id, 10)
	}
	return "token"
}

// --- Panel ---

func (a *app) tastePage(w http.ResponseWriter, r *http.Request) {
	a.renderTaste(w, r, "", r.URL.Query().Get("ok") == "1")
}

func (a *app) renderTaste(w http.ResponseWriter, r *http.Request, errMsg string, ok bool) {
	prefs := a.tasteGlobal()
	query := strings.TrimSpace(r.URL.Query().Get("q"))
	shown := searchTaste(prefs, query)
	editID, _ := strconv.ParseInt(r.URL.Query().Get("edit"), 10, 64)
	var editing *tastePref
	for i := range prefs {
		if prefs[i].ID == editID {
			editing = &prefs[i]
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Taste") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Taste</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-taste">` + iconPlus + `Agregar preferencia</button></div>`)
	if ok {
		b.WriteString(`<div class="ok">Taste global actualizado.</div>`)
	}
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	b.WriteString(`<div class="card"><h2>Global</h2>` +
		`<p class="muted">Preferencias que los agentes aplican en todo proyecto. El taste de cada proyecto vive en <code>.thowishell/taste.md</code> dentro del proyecto y gana en conflicto.</p>` +
		`<form class="search-form" method="get" action="/taste" role="search">` +
		`<input type="search" name="q" value="` + html.EscapeString(query) + `" placeholder="Buscar por palabras clave" aria-label="Buscar en el taste global">` +
		`<button class="btn" type="submit">Buscar</button></form>`)
	if query != "" {
		b.WriteString(`<p class="muted">` + strconv.Itoa(len(shown)) + ` de ` + strconv.Itoa(len(prefs)) +
			` preferencias coinciden con «` + html.EscapeString(query) + `». <a href="/taste">Ver todas</a></p>`)
	}
	if len(shown) > 0 {
		b.WriteString(`<table><tr><th>Preferencia</th><th>Fecha</th><th>Origen</th><th></th></tr>`)
		for _, p := range shown {
			b.WriteString(`<tr><td>` + html.EscapeString(p.Text) + `</td><td>` + html.EscapeString(p.Date) +
				`</td><td>` + html.EscapeString(p.Source) + `</td><td style="text-align:right;white-space:nowrap">` +
				`<a class="btn ghost" href="/taste?edit=` + strconv.FormatInt(p.ID, 10) + `" title="Editar">Editar</a> ` +
				confirmButton("/taste/delete/"+strconv.FormatInt(p.ID, 10),
					"Eliminar preferencia", "Se eliminara «"+p.Text+"» del taste global.",
					"Eliminar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table>`)
	} else if query != "" {
		b.WriteString(`<p class="muted">Ninguna preferencia coincide con la busqueda.</p>`)
	} else {
		b.WriteString(`<p class="muted">Sin preferencias globales todavia.</p>`)
	}
	b.WriteString(`</div>`)
	// Modal agregar.
	b.WriteString(modalHTML("modal-taste", "Agregar preferencia", false,
		`<form method="post" action="/taste">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<label>Preferencia</label><input name="preference" maxlength="500" placeholder="Ej. commits en espanol" required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Agregar</button></div></form>`))
	// Modal editar (abierto si ?edit=id).
	if editing != nil {
		b.WriteString(modalHTML("modal-taste-edit", "Editar preferencia", true,
			`<form method="post" action="/taste/edit/`+strconv.FormatInt(editing.ID, 10)+`">`+
				`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
				`<label>Preferencia</label><input name="preference" maxlength="500" value="`+html.EscapeString(editing.Text)+`" required>`+
				`<div class="dialog-actions"><a class="btn text" href="/taste">Cancelar</a>`+
				`<button class="btn" type="submit">`+iconCheck+`Guardar</button></div></form>`))
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) createTasteHandler(w http.ResponseWriter, r *http.Request) {
	text, err := cleanTasteText(r.FormValue("preference"))
	if err != nil {
		a.renderTaste(w, r, err.Error(), false)
		return
	}
	if _, _, err := a.tasteLearnGlobal(text, "panel"); err != nil {
		a.renderTaste(w, r, err.Error(), false)
		return
	}
	http.Redirect(w, r, "/taste?ok=1", http.StatusSeeOther)
}

func (a *app) editTasteHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	text, err := cleanTasteText(r.FormValue("preference"))
	if err != nil {
		a.renderTaste(w, r, err.Error(), false)
		return
	}
	for _, p := range a.tasteGlobal() {
		if p.ID != id && normalizeTaste(p.Text) == normalizeTaste(text) {
			a.renderTaste(w, r, "Esa preferencia ya existe en el taste global.", false)
			return
		}
	}
	if _, err := a.store.db.Exec(`UPDATE taste_global SET text=? WHERE id=?`, text, id); err != nil {
		a.renderTaste(w, r, "Error interno.", false)
		return
	}
	http.Redirect(w, r, "/taste?ok=1", http.StatusSeeOther)
}

func (a *app) deleteTasteHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, _ = a.store.db.Exec(`DELETE FROM taste_global WHERE id=?`, id)
	http.Redirect(w, r, "/taste?ok=1", http.StatusSeeOther)
}
