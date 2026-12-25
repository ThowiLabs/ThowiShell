// Modulo Skills: catalogo de Agent Skills en data/skills/<nombre>/SKILL.md.
//
// Se sirve por el estandar io.modelcontextprotocol/skills (SEP-2640):
// skills/list y skills/get devuelven metadatos y manifiesto con
// SHA-256, el contenido viaja por resources/read con URIs skill://.
// Como respaldo para clientes sin el estandar, herramientas
// list_skills y skill_read. Los scripts adjuntos son archivos mas de
// la carpeta: se sirven como recursos con su digest, nunca se
// ejecutan aqui. Activar/desactivar por skill se guarda en
// skills_state; una skill desactivada desaparece del catalogo MCP.
package skills

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io/fs"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/ThowiLabs/thowishell/modules/api"
)

const (
	maxArchivos   = 512
	maxTotalBytes = 16 << 20
	maxSkillBytes = 1 << 20
	icon          = `<svg viewBox="0 0 24 24"><path d="M12 3v3M12 18v3M3 12h3M18 12h3M5.6 5.6l2.1 2.1M16.3 16.3l2.1 2.1M18.4 5.6l-2.1 2.1M7.7 16.3l-2.1 2.1"/><circle cx="12" cy="12" r="3"/></svg>`
	iconPlus      = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconPencil    = `<svg viewBox="0 0 24 24"><path d="M17 3a2.8 2.8 0 1 1 4 4L8 20l-5 1 1-5Z"/></svg>`
	iconTrash     = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
)

var reNombre = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)

func init() { api.Register(&module{}) }

type module struct {
	mu   sync.Mutex
	core api.Core
	root string
}

func (m *module) Manifest() api.Manifest {
	return api.Manifest{ID: "skills", Name: "Skills",
		Description: "Catalogo de Agent Skills servido por MCP, con arbol de archivos, editor, vista previa e importar/exportar zip.",
		Version:     "0.2.0", Icon: icon}
}

func (m *module) Start(ctx context.Context, core api.Core) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.core = core
	m.root = filepath.Join(core.DataDir(), "skills")
	if err := os.MkdirAll(m.root, 0o755); err != nil {
		return fmt.Errorf("carpeta de skills: %w", err)
	}
	_, err := core.DB().Exec(`CREATE TABLE IF NOT EXISTS skills_state (name TEXT PRIMARY KEY, enabled INTEGER NOT NULL DEFAULT 1)`)
	return err
}

func (m *module) Stop() error  { return nil }
func (m *module) Page() string { return "/modules/skills" }

func (m *module) Status() string {
	activas, total := 0, 0
	for _, s := range m.escanear() {
		total++
		if s.habilitada {
			activas++
		}
	}
	return fmt.Sprintf("%d de %d activas", activas, total)
}

// --- catalogo en disco ---

type archivo struct {
	rel    string // ruta con / dentro de la skill
	uri    string
	size   int64
	digest string
}

type skill struct {
	nombre      string
	descripcion string
	frontmatter map[string]any
	cuerpo      string
	archivos    []archivo
	habilitada  bool
	err         string
}

func validaNombre(n string) bool { return len(n) <= 64 && reNombre.MatchString(n) }

// parseFrontmatter: YAML simple clave: valor entre --- al inicio.
func parseFrontmatter(texto string) (map[string]any, string, error) {
	texto = strings.ReplaceAll(texto, "\r\n", "\n")
	if !strings.HasPrefix(texto, "---\n") {
		return nil, "", fmt.Errorf("SKILL.md sin frontmatter YAML")
	}
	rest := texto[4:]
	fin := strings.Index(rest, "\n---\n")
	var bloque, cuerpo string
	if fin >= 0 {
		bloque, cuerpo = rest[:fin], rest[fin+5:]
	} else if strings.HasSuffix(rest, "\n---") {
		bloque = rest[:len(rest)-4]
	} else {
		return nil, "", fmt.Errorf("frontmatter sin cierre ---")
	}
	fm := map[string]any{}
	for _, linea := range strings.Split(bloque, "\n") {
		linea = strings.TrimSpace(linea)
		if linea == "" || strings.HasPrefix(linea, "#") {
			continue
		}
		clave, valor, ok := strings.Cut(linea, ":")
		if !ok {
			continue
		}
		valor = strings.TrimSpace(valor)
		valor = strings.Trim(valor, `"'`)
		fm[strings.TrimSpace(clave)] = valor
	}
	return fm, cuerpo, nil
}

func uriArchivo(nombre, rel string) string {
	partes := strings.Split(rel, "/")
	for i, p := range partes {
		partes[i] = url.PathEscape(p)
	}
	return "skill://" + nombre + "/" + strings.Join(partes, "/")
}

// cargar lee una skill del disco validando nombre, frontmatter,
// symlinks y topes. Los errores quedan en s.err para el panel.
func (m *module) cargar(nombre string) skill {
	s := skill{nombre: nombre, habilitada: m.habilitada(nombre)}
	dir := filepath.Join(m.root, nombre)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		s.err = "carpeta no valida"
		return s
	}
	datos, err := leerRegular(filepath.Join(dir, "SKILL.md"), maxSkillBytes)
	if err != nil {
		s.err = "falta SKILL.md o supera 1 MiB"
		return s
	}
	fm, cuerpo, err := parseFrontmatter(string(datos))
	if err != nil {
		s.err = err.Error()
		return s
	}
	if fm["name"] != nombre {
		s.err = "frontmatter name no coincide con la carpeta"
		return s
	}
	desc, _ := fm["description"].(string)
	if strings.TrimSpace(desc) == "" {
		s.err = "frontmatter sin description"
		return s
	}
	s.frontmatter, s.descripcion, s.cuerpo = fm, desc, cuerpo
	var total int64
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink no permitido: %s", d.Name())
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("archivo no regular: %s", d.Name())
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		total += fi.Size()
		if len(s.archivos) >= maxArchivos || total > maxTotalBytes {
			return fmt.Errorf("skill supera %d archivos o 16 MiB", maxArchivos)
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		contenido, err := leerRegular(p, maxTotalBytes)
		if err != nil {
			return err
		}
		suma := sha256.Sum256(contenido)
		s.archivos = append(s.archivos, archivo{rel: rel, uri: uriArchivo(nombre, rel),
			size: fi.Size(), digest: "sha256:" + hex.EncodeToString(suma[:])})
		return nil
	})
	if err != nil {
		s.err = err.Error()
		s.archivos = nil
		return s
	}
	sort.Slice(s.archivos, func(i, j int) bool { return s.archivos[i].rel < s.archivos[j].rel })
	return s
}

func leerRegular(p string, max int64) ([]byte, error) {
	fi, err := os.Lstat(p)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > max {
		return nil, fmt.Errorf("archivo no valido o demasiado grande")
	}
	return os.ReadFile(p)
}

func (m *module) escanear() []skill {
	entradas, err := os.ReadDir(m.root)
	if err != nil {
		return nil
	}
	var out []skill
	for _, e := range entradas {
		if !e.IsDir() || !validaNombre(e.Name()) {
			continue
		}
		out = append(out, m.cargar(e.Name()))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].nombre < out[j].nombre })
	return out
}

// activas: validas y habilitadas, las que ve MCP.
func (m *module) activas() []skill {
	var out []skill
	for _, s := range m.escanear() {
		if s.err == "" && s.habilitada {
			out = append(out, s)
		}
	}
	return out
}

func (m *module) habilitada(nombre string) bool {
	var v int
	err := m.core.DB().QueryRow(`SELECT enabled FROM skills_state WHERE name=?`, nombre).Scan(&v)
	return err != nil || v == 1
}

func (m *module) entrada(s skill) map[string]any {
	recursos := make([]map[string]any, 0, len(s.archivos))
	for _, a := range s.archivos {
		recursos = append(recursos, map[string]any{"uri": a.uri, "digest": a.digest, "size": a.size})
	}
	return map[string]any{
		"uri":         uriArchivo(s.nombre, "SKILL.md"),
		"frontmatter": s.frontmatter,
		"resources":   recursos,
	}
}

// --- estandar MCP ---

func (m *module) Capabilities() map[string]any {
	return map[string]any{
		"resources": map[string]any{},
		"extensions": map[string]any{
			"io.modelcontextprotocol/skills": map[string]any{"directoryRead": true},
		},
	}
}

func (m *module) MCPMethods() []api.MCPMethod {
	return []api.MCPMethod{
		{Name: "skills/list", Call: m.mcpList},
		{Name: "skills/get", Call: m.mcpGet},
		{Name: "resources/list", Call: m.mcpResourcesList},
		{Name: "resources/read", Call: m.mcpResourcesRead},
		{Name: "resources/directory/read", Call: m.mcpDirectoryRead},
	}
}

func resultado(extra map[string]any) map[string]any {
	extra["resultType"] = "complete"
	extra["ttlMs"] = 300000
	extra["cacheScope"] = "private"
	return extra
}

func (m *module) mcpList(json.RawMessage) (any, *api.RPCError) {
	lista := []map[string]any{}
	for _, s := range m.activas() {
		lista = append(lista, m.entrada(s))
	}
	return resultado(map[string]any{"skills": lista}), nil
}

func (m *module) mcpGet(params json.RawMessage) (any, *api.RPCError) {
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(params, &p)
	for _, s := range m.activas() {
		if uriArchivo(s.nombre, "SKILL.md") == p.URI {
			return resultado(map[string]any{"skill": m.entrada(s)}), nil
		}
	}
	return nil, &api.RPCError{Code: -32602, Message: "skill no encontrada: " + p.URI}
}

func mimeDe(rel string) string {
	if rel == "SKILL.md" || strings.HasSuffix(rel, ".md") {
		return "text/markdown"
	}
	if t := mime.TypeByExtension(path.Ext(rel)); t != "" {
		return t
	}
	return "text/plain"
}

func (m *module) mcpResourcesList(json.RawMessage) (any, *api.RPCError) {
	lista := []map[string]any{}
	for _, s := range m.activas() {
		for _, a := range s.archivos {
			item := map[string]any{"uri": a.uri, "name": a.rel, "mimeType": mimeDe(a.rel), "size": a.size}
			if a.rel == "SKILL.md" {
				item["name"] = s.nombre
				item["description"] = s.descripcion
			}
			lista = append(lista, item)
		}
	}
	return resultado(map[string]any{"resources": lista}), nil
}

// resolverURI convierte skill://<nombre>/<ruta> en ruta segura en disco.
func (m *module) resolverURI(uri string) (skill, string, string, error) {
	rest, ok := strings.CutPrefix(uri, "skill://")
	if !ok {
		return skill{}, "", "", fmt.Errorf("URI no es skill://")
	}
	nombre, rel, _ := strings.Cut(rest, "/")
	if !validaNombre(nombre) {
		return skill{}, "", "", fmt.Errorf("nombre de skill no valido")
	}
	s := m.cargar(nombre)
	if s.err != "" || !s.habilitada {
		return skill{}, "", "", fmt.Errorf("skill no encontrada")
	}
	if rel == "" {
		return s, "", "", nil
	}
	dec, err := url.PathUnescape(rel)
	if err != nil {
		return skill{}, "", "", err
	}
	limpia := path.Clean("/" + dec)
	rel = strings.TrimPrefix(limpia, "/")
	for _, a := range s.archivos {
		if a.rel == rel {
			return s, rel, filepath.Join(m.root, nombre, filepath.FromSlash(rel)), nil
		}
	}
	// Directorio dentro de la skill (para directory/read).
	prefijo := rel + "/"
	for _, a := range s.archivos {
		if strings.HasPrefix(a.rel, prefijo) {
			return s, rel, "", nil
		}
	}
	return skill{}, "", "", fmt.Errorf("recurso no encontrado")
}

func (m *module) mcpResourcesRead(params json.RawMessage) (any, *api.RPCError) {
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(params, &p)
	_, rel, ruta, err := m.resolverURI(p.URI)
	if err != nil || ruta == "" {
		return nil, &api.RPCError{Code: -32602, Message: "recurso no encontrado: " + p.URI}
	}
	datos, err := leerRegular(ruta, maxTotalBytes)
	if err != nil {
		return nil, &api.RPCError{Code: -32602, Message: err.Error()}
	}
	contenido := map[string]any{"uri": p.URI, "mimeType": mimeDe(rel)}
	if utf8.Valid(datos) {
		contenido["text"] = string(datos)
	} else {
		contenido["blob"] = base64.StdEncoding.EncodeToString(datos)
	}
	return resultado(map[string]any{"contents": []map[string]any{contenido}}), nil
}

func (m *module) mcpDirectoryRead(params json.RawMessage) (any, *api.RPCError) {
	var p struct {
		URI string `json:"uri"`
	}
	_ = json.Unmarshal(params, &p)
	s, rel, _, err := m.resolverURI(strings.TrimSuffix(p.URI, "/"))
	if err != nil {
		return nil, &api.RPCError{Code: -32602, Message: "directorio no encontrado: " + p.URI}
	}
	prefijo := ""
	if rel != "" {
		prefijo = rel + "/"
	}
	vistos := map[string]bool{}
	lista := []map[string]any{}
	for _, a := range s.archivos {
		if !strings.HasPrefix(a.rel, prefijo) {
			continue
		}
		resto := strings.TrimPrefix(a.rel, prefijo)
		hijo, _, esDir := strings.Cut(resto, "/")
		if vistos[hijo] {
			continue
		}
		vistos[hijo] = true
		uri := uriArchivo(s.nombre, prefijo+hijo)
		item := map[string]any{"uri": uri, "name": hijo}
		if esDir {
			item["mimeType"] = "inode/directory"
		} else {
			item["mimeType"] = mimeDe(hijo)
			item["size"] = a.size
		}
		lista = append(lista, item)
	}
	return resultado(map[string]any{"resources": lista}), nil
}

// --- respaldo list_skills / skill_read ---

func (m *module) Tools() []api.Tool {
	str := map[string]any{"type": "string"}
	return []api.Tool{
		{Name: "list_skills", ExactName: true,
			Description: "Lista las Agent Skills activas de ThowiShell (nombre, descripcion, uri skill:// y archivos con SHA-256). Si una skill encaja con la tarea, lee su SKILL.md completo con skill_read antes de editar o ejecutar. Respaldo del estandar io.modelcontextprotocol/skills para clientes que no lo soportan.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{}},
			Call:        m.toolList},
		{Name: "skill_read", ExactName: true,
			Description: "Lee el SKILL.md de una skill por nombre, o un archivo adjunto suyo (scripts, referencias) con path relativo, ej. scripts/revisar.sh. Los scripts se entregan como texto: revisalos antes de ejecutarlos.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{"name": str, "path": str}, "required": []string{"name"}},
			Call:        m.toolRead},
	}
}

func (m *module) toolList(json.RawMessage) (string, bool) {
	lista := []map[string]any{}
	for _, s := range m.activas() {
		lista = append(lista, m.entrada(s))
	}
	out, _ := json.Marshal(map[string]any{"skills": lista})
	return string(out), false
}

func (m *module) toolRead(raw json.RawMessage) (string, bool) {
	var args struct {
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || !validaNombre(args.Name) {
		return "name no valido (minusculas, digitos y guiones)", true
	}
	rel := args.Path
	if rel == "" {
		rel = "SKILL.md"
	}
	uri := uriArchivo(args.Name, path.Clean("/" + rel)[1:])
	_, _, ruta, err := m.resolverURI(uri)
	if err != nil || ruta == "" {
		return "skill o archivo no encontrado", true
	}
	datos, err := leerRegular(ruta, maxTotalBytes)
	if err != nil {
		return err.Error(), true
	}
	return string(datos), false
}

// --- panel ---

func (m *module) Routes() []api.Route {
	return []api.Route{
		{Method: "GET", Path: "/modules/skills", Handler: m.page},
		{Method: "GET", Path: "/modules/skills/explorer", Handler: m.paginaExplorador},
		{Method: "POST", Path: "/modules/skills/create", Handler: m.crear},
		{Method: "POST", Path: "/modules/skills/update", Handler: m.actualizar},
		{Method: "POST", Path: "/modules/skills/skill/toggle", Handler: m.alternar},
		{Method: "POST", Path: "/modules/skills/delete", Handler: m.borrar},
		{Method: "GET", Path: "/modules/skills/skills.js", Handler: m.servirJS},
		{Method: "GET", Path: "/modules/skills/file", Handler: m.leerArchivo},
		{Method: "GET", Path: "/modules/skills/preview", Handler: m.vistaPrevia},
		{Method: "POST", Path: "/modules/skills/preview", Handler: m.vistaPrevia},
		{Method: "GET", Path: "/modules/skills/download", Handler: m.descargarZip},
		{Method: "POST", Path: "/modules/skills/file/create", Handler: m.crearArchivo},
		{Method: "POST", Path: "/modules/skills/file/update", Handler: m.actualizarArchivo},
		{Method: "POST", Path: "/modules/skills/file/rename", Handler: m.renombrar(false)},
		{Method: "POST", Path: "/modules/skills/file/delete", Handler: m.borrarEntrada(false)},
		{Method: "POST", Path: "/modules/skills/dir/create", Handler: m.crearCarpeta},
		{Method: "POST", Path: "/modules/skills/dir/rename", Handler: m.renombrar(true)},
		{Method: "POST", Path: "/modules/skills/dir/delete", Handler: m.borrarEntrada(true)},
		{Method: "POST", Path: "/modules/skills/upload", Handler: m.subirArchivo},
		{Method: "POST", Path: "/modules/skills/import", Handler: m.importar},
	}
}

func esc(s string) string { return html.EscapeString(s) }

func (m *module) formulario(r *http.Request, id, titulo, accion string, s skill, abrir bool) string {
	csrf := m.core.CSRFToken(r)
	nombreAttrs := ` required pattern="[a-z0-9]+(-[a-z0-9]+)*" maxlength="64"`
	if accion == "/modules/skills/update" {
		nombreAttrs = ` readonly`
	}
	body := `<form method="post" action="` + accion + `">` +
		`<input type="hidden" name="_csrf" value="` + csrf + `">` +
		`<label>Nombre<input name="name" value="` + esc(s.nombre) + `"` + nombreAttrs + ` placeholder="ej. revisar-codigo"></label>` +
		`<label>Descripcion<input name="description" value="` + esc(s.descripcion) + `" required maxlength="1024" placeholder="Cuando debe usarse esta skill"></label>` +
		`<label>Contenido (SKILL.md)<textarea name="body" rows="12" required placeholder="# Instrucciones...">` + esc(s.cuerpo) + `</textarea></label>` +
		`<details class="advanced"><summary>Avanzado</summary>` +
		`<label>Script adjunto (ruta)<input name="script_path" placeholder="scripts/revisar.sh"></label>` +
		`<label>Contenido del script<textarea name="script_body" rows="6"></textarea></label></details>` +
		`<div class="dialog-actions"><button class="btn ghost" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">Guardar</button></div></form>`
	return m.core.Modal(id, titulo, abrir, body)
}

func (m *module) page(w http.ResponseWriter, r *http.Request) {
	var b strings.Builder
	b.WriteString(`<div class="page-head"><h1>Skills</h1><span class="skill-head-actions">` +
		`<button class="btn ghost" type="button" data-open-modal="modal-skill-importar">` + iconSubir + `Importar zip</button>` +
		`<button class="btn" type="button" data-open-modal="modal-skill-nueva">` + iconPlus + `Nueva skill</button></span></div>`)
	if msg := r.URL.Query().Get("error"); msg != "" {
		b.WriteString(`<div class="err">` + esc(msg) + `</div>`)
	}
	todas := m.escanear()
	if len(todas) == 0 {
		b.WriteString(`<div class="card muted">Sin skills todavia. Crea la primera o importa un zip.</div>`)
	} else {
		b.WriteString(`<div class="modules-grid skill-grid">`)
		for _, s := range todas {
			estado := `<span class="badge">Desactivada</span>`
			if s.err != "" {
				estado = `<span class="badge">Error</span>`
			} else if s.habilitada {
				estado = `<span class="badge ok">Activa</span>`
			}
			b.WriteString(`<div class="card module-card skill-card"><div class="module-open"><span class="module-icon">` + icon +
				`</span><span class="module-head"><strong>` + esc(s.nombre) + `</strong></span>` + estado + `</div>`)
			// Descripcion truncada a altura fija y meta de una linea:
			// todas las tarjetas miden lo mismo, botones al fondo.
			if s.err != "" {
				b.WriteString(`<div class="err skill-desc">` + esc(s.err) + `</div>` +
					`<p class="muted skill-meta"><code>skill://` + esc(s.nombre) + `/SKILL.md</code></p>`)
			} else {
				b.WriteString(`<p class="muted module-desc skill-desc" title="` + esc(s.descripcion) + `">` + esc(s.descripcion) + `</p>` +
					`<p class="muted skill-meta"><code>skill://` + esc(s.nombre) + `/SKILL.md</code> · ` +
					fmt.Sprint(len(s.archivos)) + ` archivos</p>`)
			}
			b.WriteString(`<div class="dialog-actions module-actions">` +
				`<a class="btn ghost" href="/modules/skills/explorer?name=` + url.QueryEscape(s.nombre) + `">` + iconCarpeta + `Archivos</a>` +
				`<a class="btn ghost skill-download" href="/modules/skills/download?name=` + url.QueryEscape(s.nombre) +
				`" title="Descargar zip" aria-label="Descargar zip de ` + esc(s.nombre) + `">` + iconDescargar + `</a>` +
				m.core.ConfirmButton("/modules/skills/delete?name="+url.QueryEscape(s.nombre),
					"Borrar skill", "Se borra la carpeta de "+s.nombre+" con todos sus archivos.", "Borrar", iconTrash, "danger") +
				`</div></div>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(m.formulario(r, "modal-skill-nueva", "Nueva skill", "/modules/skills/create", skill{}, false))
	b.WriteString(m.modalesArchivos(r))
	b.WriteString(`<script src="/modules/skills/skills.js"></script>`)
	m.core.RenderPage(w, r, "Skills", b.String())
}

func (m *module) guardar(r *http.Request, crear bool) error {
	if err := r.ParseForm(); err != nil {
		return err
	}
	nombre := strings.TrimSpace(r.FormValue("name"))
	desc := strings.TrimSpace(r.FormValue("description"))
	cuerpo := r.FormValue("body")
	if !validaNombre(nombre) {
		return fmt.Errorf("nombre no valido: minusculas, digitos y guiones simples")
	}
	if desc == "" || len(desc) > 1024 || strings.ContainsAny(desc, "\r\n") {
		return fmt.Errorf("descripcion no valida")
	}
	if len(cuerpo) > maxSkillBytes {
		return fmt.Errorf("contenido supera 1 MiB")
	}
	dir := filepath.Join(m.root, nombre)
	if crear {
		if _, err := os.Lstat(dir); err == nil {
			return fmt.Errorf("ya existe una skill con ese nombre")
		}
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	contenido := "---\nname: " + nombre + "\ndescription: " + desc + "\n" +
		frontmatterExtra(dir) + "---\n\n" + strings.TrimLeft(cuerpo, "\n")
	if err := escribirAtomico(filepath.Join(dir, "SKILL.md"), []byte(contenido)); err != nil {
		return err
	}
	scriptPath := strings.TrimSpace(r.FormValue("script_path"))
	scriptBody := r.FormValue("script_body")
	if scriptPath != "" {
		if err := m.guardarAdjunto(dir, scriptPath, scriptBody); err != nil {
			return err
		}
	}
	if s := m.cargar(nombre); s.err != "" {
		return fmt.Errorf("%s", s.err)
	}
	return nil
}

// frontmatterExtra conserva las claves extra (user-invocable,
// model...) al editar desde el modal de descripcion: solo name y
// description se reescriben.
func frontmatterExtra(dir string) string {
	datos, err := leerRegular(filepath.Join(dir, "SKILL.md"), maxSkillBytes)
	if err != nil {
		return ""
	}
	texto := strings.ReplaceAll(string(datos), "\r\n", "\n")
	if !strings.HasPrefix(texto, "---\n") {
		return ""
	}
	rest := texto[4:]
	fin := strings.Index(rest, "\n---\n")
	if fin < 0 {
		return ""
	}
	var extra []string
	for _, linea := range strings.Split(rest[:fin], "\n") {
		clave, _, ok := strings.Cut(linea, ":")
		if ok && (strings.TrimSpace(clave) == "name" || strings.TrimSpace(clave) == "description") {
			continue
		}
		if strings.TrimSpace(linea) != "" {
			extra = append(extra, linea)
		}
	}
	if len(extra) == 0 {
		return ""
	}
	return strings.Join(extra, "\n") + "\n"
}

func (m *module) guardarAdjunto(dir, rel, cuerpo string) error {
	limpia := path.Clean("/" + rel)
	rel = strings.TrimPrefix(limpia, "/")
	if rel == "" || rel == "SKILL.md" || len(rel) > 200 {
		return fmt.Errorf("ruta de script no valida")
	}
	for _, parte := range strings.Split(rel, "/") {
		if parte == "" || parte == "." || parte == ".." || strings.HasPrefix(parte, ".") {
			return fmt.Errorf("ruta de script no valida")
		}
	}
	if len(cuerpo) > maxTotalBytes {
		return fmt.Errorf("script demasiado grande")
	}
	destino := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(destino), 0o755); err != nil {
		return err
	}
	if fi, err := os.Lstat(destino); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("ruta de script no valida")
	}
	return escribirAtomico(destino, []byte(cuerpo))
}

func escribirAtomico(destino string, datos []byte) error {
	tmp := destino + ".tmp"
	if err := os.WriteFile(tmp, datos, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, destino)
}

func (m *module) redirigir(w http.ResponseWriter, r *http.Request, err error) {
	destino := "/modules/skills"
	if err != nil {
		destino += "?error=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, destino, http.StatusSeeOther)
}

func (m *module) crear(w http.ResponseWriter, r *http.Request) {
	m.redirigir(w, r, m.guardar(r, true))
}
func (m *module) actualizar(w http.ResponseWriter, r *http.Request) {
	m.redirigir(w, r, m.guardar(r, false))
}

func (m *module) alternar(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	nombre := r.FormValue("name")
	if !validaNombre(nombre) {
		m.redirigir(w, r, fmt.Errorf("nombre no valido"))
		return
	}
	nuevo := 0
	if !m.habilitada(nombre) {
		nuevo = 1
	}
	_, err := m.core.DB().Exec(`INSERT INTO skills_state(name,enabled) VALUES(?,?)
		ON CONFLICT(name) DO UPDATE SET enabled=excluded.enabled`, nombre, nuevo)
	m.redirigir(w, r, err)
}

func (m *module) borrar(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	nombre := r.FormValue("name")
	if nombre == "" {
		nombre = r.URL.Query().Get("name")
	}
	if !validaNombre(nombre) {
		m.redirigir(w, r, fmt.Errorf("nombre no valido"))
		return
	}
	err := os.RemoveAll(filepath.Join(m.root, nombre))
	if err == nil {
		_, _ = m.core.DB().Exec(`DELETE FROM skills_state WHERE name=?`, nombre)
	}
	m.redirigir(w, r, err)
}
