package skills

// Administrador de archivos de una skill: arbol en el panel,
// crear/editar/renombrar/borrar archivos y carpetas, subir
// archivos, vista previa Markdown segura e importar/exportar la
// skill como zip. Todo pasa por las mismas reglas del catalogo:
// sin symlinks, sin salir de la carpeta de la skill (os.Root),
// topes de 512 archivos / 16 MiB por skill / 1 MiB de SKILL.md y
// frontmatter valido al tocar SKILL.md o importar un zip. Las
// rutas viven bajo /modules/skills: sesion y CSRF los exige el
// nucleo igual que al resto del panel.

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

//go:embed skills.js
var skillsJS []byte

const (
	maxEditable   = 1 << 20  // editor y vista previa: texto hasta 1 MiB
	maxCuerpoZip  = 18 << 20 // zip comprimido + holgura multipart
	iconCarpeta   = `<svg viewBox="0 0 24 24"><path d="M3 7a2 2 0 0 1 2-2h4l2 2h8a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/></svg>`
	iconArchivo   = `<svg viewBox="0 0 24 24"><path d="M6 2h8l4 4v16H6Z"/><path d="M14 2v4h4"/></svg>`
	iconSubir     = `<svg viewBox="0 0 24 24"><path d="M12 16V4m0 0 4 4m-4-4L8 8"/><path d="M4 16v4h16v-4"/></svg>`
	iconDescargar = `<svg viewBox="0 0 24 24"><path d="M12 4v12m0 0 4-4m-4 4-4-4"/><path d="M4 16v4h16v-4"/></svg>`
	iconOjo       = `<svg viewBox="0 0 24 24"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>`
	iconRenombrar = `<svg viewBox="0 0 24 24"><path d="M4 20h4L19.5 8.5a2.1 2.1 0 0 0-3-3L5 17Z"/><path d="m13.5 6.5 3 3"/></svg>`
)

// --- validacion de rutas dentro de la skill ---

var reservadosWindows = map[string]bool{
	"con": true, "prn": true, "aux": true, "nul": true,
	"com1": true, "com2": true, "com3": true, "com4": true, "com5": true,
	"com6": true, "com7": true, "com8": true, "com9": true,
	"lpt1": true, "lpt2": true, "lpt3": true, "lpt4": true, "lpt5": true,
	"lpt6": true, "lpt7": true, "lpt8": true, "lpt9": true,
}

// validaRuta limpia y valida una ruta relativa con / dentro de la
// skill. Rechaza absolutas, .., segmentos vacios, caracteres no
// validos en Windows y nombres reservados. raiz=true permite ""
// (la carpeta de la skill, para destino de subida).
func validaRuta(rel string, raiz bool) (string, error) {
	if rel != strings.TrimSpace(rel) {
		return "", fmt.Errorf("ruta no valida: %s", rel)
	}
	if rel == "" {
		if raiz {
			return "", nil
		}
		return "", fmt.Errorf("ruta vacia")
	}
	if len(rel) > 512 || strings.Contains(rel, "\\") {
		return "", fmt.Errorf("ruta no valida: %s", rel)
	}
	for _, parte := range strings.Split(rel, "/") {
		if parte == "" || parte == "." || parte == ".." || len(parte) > 255 ||
			strings.HasSuffix(parte, ".") || strings.HasSuffix(parte, " ") {
			return "", fmt.Errorf("ruta no valida: %s", rel)
		}
		for _, c := range parte {
			if c < 0x20 || strings.ContainsRune(`<>:"|?*`, c) {
				return "", fmt.Errorf("ruta no valida: %s", rel)
			}
		}
		base := strings.ToLower(strings.SplitN(parte, ".", 2)[0])
		if reservadosWindows[base] {
			return "", fmt.Errorf("nombre reservado: %s", parte)
		}
	}
	return rel, nil
}

// abrirRaiz abre la carpeta de la skill como os.Root: ninguna
// operacion puede salir de ella aunque haya symlinks dentro.
func (m *module) abrirRaiz(nombre string) (*os.Root, error) {
	if !validaNombre(nombre) {
		return nil, fmt.Errorf("nombre de skill no valido")
	}
	dir := filepath.Join(m.root, nombre)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode()&fs.ModeSymlink != 0 {
		return nil, fmt.Errorf("skill no encontrada: %s", nombre)
	}
	return os.OpenRoot(dir)
}

// sinSymlinks comprueba que ningun componente existente de rel sea
// symlink (os.Root dejaria seguir los internos; aqui se rechazan
// todos, igual que en el catalogo). Devuelve la info final si existe.
func sinSymlinks(root *os.Root, rel string) (os.FileInfo, error) {
	partes := strings.Split(rel, "/")
	for i := range partes {
		prefijo := filepath.FromSlash(strings.Join(partes[:i+1], "/"))
		info, err := root.Lstat(prefijo)
		if err != nil {
			if os.IsNotExist(err) {
				return nil, nil // aun no existe: lo de abajo tampoco
			}
			return nil, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink no permitido: %s", strings.Join(partes[:i+1], "/"))
		}
		if i < len(partes)-1 && !info.IsDir() {
			return nil, fmt.Errorf("no es carpeta: %s", strings.Join(partes[:i+1], "/"))
		}
		if i == len(partes)-1 {
			return info, nil
		}
	}
	return nil, nil
}

func asegurarPadres(root *os.Root, rel string) error {
	padre := path.Dir(rel)
	if padre == "." {
		return nil
	}
	if _, err := sinSymlinks(root, padre); err != nil {
		return err
	}
	return root.MkdirAll(filepath.FromSlash(padre), 0o755)
}

// escribirEnRaiz escribe atomico: temporal en la misma carpeta y
// rename encima.
func escribirEnRaiz(root *os.Root, rel string, datos []byte) error {
	if err := asegurarPadres(root, rel); err != nil {
		return err
	}
	var sufijo [6]byte
	_, _ = rand.Read(sufijo[:])
	tmp := rel + ".tmp-" + hex.EncodeToString(sufijo[:])
	f, err := root.OpenFile(filepath.FromSlash(tmp), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err = f.Write(datos); err == nil {
		err = f.Close()
	} else {
		_ = f.Close()
	}
	if err != nil {
		_ = root.Remove(filepath.FromSlash(tmp))
		return err
	}
	if err := root.Rename(filepath.FromSlash(tmp), filepath.FromSlash(rel)); err != nil {
		_ = root.Remove(filepath.FromSlash(tmp))
		return err
	}
	return nil
}

// estadoDisco cuenta archivos regulares y bytes de la skill sin
// leer contenidos. Los symlinks no cuentan (la skill ya es
// invalida hasta borrarlos, y borrarlos debe seguir permitido).
func (m *module) estadoDisco(nombre string) (int, int64, error) {
	dir := filepath.Join(m.root, nombre)
	archivos, total := 0, int64(0)
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Type()&fs.ModeSymlink != 0 || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		archivos++
		total += fi.Size()
		return nil
	})
	return archivos, total, err
}

func (m *module) comprobarTopes(nombre string, deltaArchivos int, deltaBytes int64) error {
	archivos, total, err := m.estadoDisco(nombre)
	if err != nil {
		return err
	}
	if archivos+deltaArchivos > maxArchivos {
		return fmt.Errorf("la skill supera %d archivos", maxArchivos)
	}
	if total+deltaBytes > maxTotalBytes {
		return fmt.Errorf("la skill supera 16 MiB")
	}
	return nil
}

func validarSkillMD(nombre string, datos []byte) error {
	if len(datos) > maxSkillBytes {
		return fmt.Errorf("SKILL.md supera 1 MiB")
	}
	fm, _, err := parseFrontmatter(string(datos))
	if err != nil {
		return err
	}
	if fm["name"] != nombre {
		return fmt.Errorf("frontmatter name debe ser %s", nombre)
	}
	if desc, _ := fm["description"].(string); strings.TrimSpace(desc) == "" {
		return fmt.Errorf("frontmatter sin description")
	}
	return nil
}

func esMarkdown(rel string) bool {
	return strings.HasSuffix(strings.ToLower(rel), ".md")
}

func esTexto(datos []byte) bool {
	return utf8.Valid(datos) && !bytes.ContainsRune(datos, 0)
}

// --- arbol para el panel ---

type nodo struct {
	rel, nombre string
	dir, enlace bool
	size        int64
	hijos       []*nodo
}

func (m *module) listarArbol(nombre string) (*nodo, error) {
	raiz := &nodo{dir: true}
	var bajar func(dir string, n *nodo) error
	bajar = func(dir string, n *nodo) error {
		entradas, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, e := range entradas {
			hijo := &nodo{nombre: e.Name(), rel: e.Name()}
			if n.rel != "" {
				hijo.rel = n.rel + "/" + e.Name()
			}
			switch {
			case e.Type()&fs.ModeSymlink != 0:
				hijo.enlace = true
			case e.IsDir():
				hijo.dir = true
				if err := bajar(filepath.Join(dir, e.Name()), hijo); err != nil {
					return err
				}
			default:
				if fi, err := e.Info(); err == nil {
					hijo.size = fi.Size()
				}
			}
			n.hijos = append(n.hijos, hijo)
		}
		sort.Slice(n.hijos, func(i, j int) bool {
			if n.hijos[i].dir != n.hijos[j].dir {
				return n.hijos[i].dir
			}
			return strings.ToLower(n.hijos[i].nombre) < strings.ToLower(n.hijos[j].nombre)
		})
		return nil
	}
	return raiz, bajar(filepath.Join(m.root, nombre), raiz)
}

func tamanoLegible(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprint(n, " B")
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KiB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MiB", float64(n)/(1024*1024))
	}
}

func botonIcono(icono, titulo, attrs string) string {
	return `<button class="icon-btn small" type="button" title="` + esc(titulo) +
		`" aria-label="` + esc(titulo) + `" ` + attrs + `>` + icono + `</button>`
}

func (m *module) accionesCarpeta(r *http.Request, skill string, n *nodo) string {
	base := `data-skill-name="` + esc(skill) + `" data-skill-dir="` + esc(n.rel) + `"`
	b := `<span class="skill-acciones">` +
		botonIcono(iconPlus, "Nuevo archivo", `data-skill-new-file `+base) +
		botonIcono(iconCarpeta, "Nueva carpeta", `data-skill-new-dir `+base) +
		botonIcono(iconSubir, "Subir archivo", `data-skill-upload `+base)
	if n.rel != "" {
		b += botonIcono(iconRenombrar, "Renombrar", `data-skill-rename data-skill-kind="dir" data-skill-name="`+esc(skill)+`" data-skill-path="`+esc(n.rel)+`"`) +
			m.core.ConfirmButton("/modules/skills/dir/delete?name="+url.QueryEscape(skill)+"&path="+url.QueryEscape(n.rel),
				"Borrar carpeta", "Se borra "+n.rel+" con todo su contenido.", "Borrar", iconTrash, "danger small")
	}
	return b + `</span>`
}

func (m *module) nodoHTML(r *http.Request, skill string, n *nodo) string {
	if n.dir {
		var b strings.Builder
		b.WriteString(`<details class="skill-dir"><summary><span class="skill-nombre">` + iconCarpeta + esc(n.nombre) + `</span>` +
			m.accionesCarpeta(r, skill, n) + `</summary><div class="skill-hijos">`)
		if len(n.hijos) == 0 {
			b.WriteString(`<p class="muted skill-vacia">Vacia</p>`)
		}
		for _, h := range n.hijos {
			b.WriteString(m.nodoHTML(r, skill, h))
		}
		return b.String() + `</div></details>`
	}
	b := `<div class="skill-fila">`
	if n.enlace {
		b += `<span class="skill-nombre">` + iconArchivo + esc(n.nombre) + `</span>`
	} else {
		// Clic en el nombre: modal unico Visualizar/Editar (skills.js).
		b += `<button class="skill-nombre skill-file-open" type="button" data-skill-open data-skill-name="` + esc(skill) +
			`" data-skill-path="` + esc(n.rel) + `" title="Visualizar" aria-label="Visualizar ` + esc(n.rel) + `">` +
			iconArchivo + esc(n.nombre) + `</button>`
	}
	if n.enlace {
		b += `<span class="badge">Symlink</span>`
	} else {
		b += `<span class="muted skill-size">` + tamanoLegible(n.size) + `</span>`
	}
	b += `<span class="skill-acciones">`
	if !n.enlace {
		base := `data-skill-name="` + esc(skill) + `" data-skill-path="` + esc(n.rel) + `"`
		if n.rel != "SKILL.md" {
			b += botonIcono(iconRenombrar, "Renombrar", `data-skill-rename data-skill-kind="file" `+base)
		}
	}
	if n.rel != "SKILL.md" {
		b += m.core.ConfirmButton("/modules/skills/file/delete?name="+url.QueryEscape(skill)+"&path="+url.QueryEscape(n.rel),
			"Borrar archivo", "Se borra "+n.rel+".", "Borrar", iconTrash, "danger small")
	}
	return b + `</span></div>`
}

// exploradorHTML: arbol a ancho completo en su pagina dedicada,
// nombres completos sin recortar.
func (m *module) exploradorHTML(r *http.Request, s skill) string {
	raiz, err := m.listarArbol(s.nombre)
	if err != nil {
		return `<div class="err">No se pudo leer la carpeta: ` + esc(err.Error()) + `</div>`
	}
	var b strings.Builder
	b.WriteString(`<div class="skill-toolbar">` + m.accionesCarpeta(r, s.nombre, raiz) + `</div>`)
	if len(raiz.hijos) == 0 {
		b.WriteString(`<p class="muted skill-vacia">Sin archivos.</p>`)
	}
	for _, h := range raiz.hijos {
		b.WriteString(m.nodoHTML(r, s.nombre, h))
	}
	return b.String()
}

func (m *module) paginaExplorador(w http.ResponseWriter, r *http.Request) {
	nombre := r.URL.Query().Get("name")
	if !validaNombre(nombre) {
		http.Redirect(w, r, "/modules/skills", http.StatusSeeOther)
		return
	}
	s := m.cargar(nombre)
	archivos, total, _ := m.estadoDisco(nombre)
	estado := `<span class="badge">Desactivada</span>`
	if s.err != "" {
		estado = `<span class="badge">Error</span>`
	} else if s.habilitada {
		estado = `<span class="badge ok">Activa</span>`
	}
	etiqueta := "Activar"
	if s.habilitada {
		etiqueta = "Desactivar"
	}
	var b strings.Builder
	b.WriteString(`<div class="page-head"><h1>` + esc(nombre) + `</h1><span class="skill-head-actions">` +
		`<a class="btn ghost" href="/modules/skills">Volver</a>` +
		`<form method="post" action="/modules/skills/skill/toggle" style="display:inline">` +
		`<input type="hidden" name="_csrf" value="` + m.core.CSRFToken(r) + `">` +
		`<input type="hidden" name="name" value="` + esc(nombre) + `">` +
		`<button class="btn ghost" type="submit">` + etiqueta + `</button></form>` +
		`<a class="btn ghost skill-download" href="/modules/skills/download?name=` + url.QueryEscape(nombre) +
		`" title="Descargar zip" aria-label="Descargar zip de ` + esc(nombre) + `">` + iconDescargar + `</a></span></div>`)
	if msg := r.URL.Query().Get("error"); msg != "" {
		b.WriteString(`<div class="err">` + esc(msg) + `</div>`)
	}
	if s.err != "" {
		b.WriteString(`<div class="err">` + esc(s.err) + `</div>`)
	} else {
		b.WriteString(`<p class="muted">` + esc(s.descripcion) + `</p>`)
	}
	b.WriteString(`<div class="card skill-explorer"><div class="skill-explorer-head">` + estado +
		`<span class="muted">` + fmt.Sprint(archivos) + ` archivos · ` + tamanoLegible(total) + `</span></div>`)
	b.WriteString(m.exploradorHTML(r, s))
	b.WriteString(`</div>`)
	b.WriteString(m.modalesArchivos(r))
	b.WriteString(`<script src="/modules/skills/skills.js"></script>`)
	m.core.RenderPage(w, r, nombre, b.String())
}

// modalesArchivos: un solo juego de modales para todas las skills;
// skills.js los rellena segun el boton pulsado (data-skill-*).
func (m *module) modalesArchivos(r *http.Request) string {
	csrf := `<input type="hidden" name="_csrf" value="` + m.core.CSRFToken(r) + `">`
	cancelar := `<div class="dialog-actions"><button class="btn ghost" type="button" data-close-modal>Cancelar</button>`
	// Modal unico estilo GitHub: pestanas Visualizar / Editar sobre
	// el mismo archivo; skills.js cambia de modo, guarda por fetch
	// y pide confirmacion Material al cerrar con cambios.
	archivo := `<form method="post" id="skill-file-form">` + csrf +
		`<input type="hidden" name="name" id="skill-file-name">` +
		`<div class="skill-tabs" role="tablist" aria-label="Archivo">` +
		`<button class="skill-tab activa" type="button" role="tab" id="skill-tab-ver" data-skill-tab="ver" aria-selected="true">` + iconOjo + `Visualizar</button>` +
		`<button class="skill-tab" type="button" role="tab" id="skill-tab-editar" data-skill-tab="editar" aria-selected="false">` + iconPencil + `Editar</button></div>` +
		`<div class="skill-preview skill-file-view" id="skill-file-view" role="tabpanel"></div>` +
		`<div id="skill-file-edit" role="tabpanel" hidden>` +
		`<label>Ruta<input name="path" id="skill-file-path" required maxlength="512" placeholder="references/guia.md"></label>` +
		`<label>Contenido<textarea name="content" id="skill-file-content" rows="16" class="skill-editor" spellcheck="false"></textarea></label></div>` +
		`<div class="err skill-error" id="skill-file-error" hidden></div>` +
		`<div class="ok skill-ok" id="skill-file-ok" hidden>Guardado</div>` +
		`<div class="dialog-actions">` +
		`<button class="btn ghost" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit" id="skill-file-save" hidden>Guardar</button></div></form>`
	carpeta := `<form method="post" action="/modules/skills/dir/create">` + csrf +
		`<input type="hidden" name="name" id="skill-dir-name">` +
		`<label>Ruta de la carpeta<input name="path" id="skill-dir-path" required maxlength="512" placeholder="references"></label>` +
		cancelar + `<button class="btn" type="submit">Crear</button></div></form>`
	renombrar := `<form method="post" id="skill-rename-form">` + csrf +
		`<input type="hidden" name="name" id="skill-rename-name">` +
		`<input type="hidden" name="path" id="skill-rename-path">` +
		`<label>Nueva ruta<input name="new_path" id="skill-rename-new" required maxlength="512"></label>` +
		cancelar + `<button class="btn" type="submit">Renombrar</button></div></form>`
	subir := `<form method="post" action="/modules/skills/upload" enctype="multipart/form-data" data-skill-upload-form>` + csrf +
		`<input type="hidden" name="name" id="skill-upload-name">` +
		`<label>Carpeta destino<input name="dir" id="skill-upload-dir" maxlength="512" placeholder="(raiz de la skill)"></label>` +
		`<label>Archivo<input type="file" name="file" required></label>` +
		`<label class="check-row"><input type="checkbox" name="replace" value="1"> Reemplazar si ya existe</label>` +
		`<div class="err skill-error" hidden></div>` +
		cancelar + `<button class="btn" type="submit">` + iconSubir + `Subir</button></div></form>`
	importar := `<form method="post" action="/modules/skills/import" enctype="multipart/form-data" data-skill-upload-form>` + csrf +
		`<label>Zip de la skill<input type="file" name="file" accept=".zip,application/zip" required></label>` +
		`<div class="err skill-error" hidden></div>` +
		cancelar + `<button class="btn" type="submit">` + iconSubir + `Importar</button></div></form>`
	vista := `<div class="skill-preview" id="skill-preview-body"></div>` // solo errores al abrir
	return m.core.Modal("modal-skill-archivo", "Archivo", false, archivo) +
		m.core.Modal("modal-skill-carpeta", "Nueva carpeta", false, carpeta) +
		m.core.Modal("modal-skill-renombrar", "Renombrar", false, renombrar) +
		m.core.Modal("modal-skill-subir", "Subir archivo", false, subir) +
		m.core.Modal("modal-skill-importar", "Importar skill", false, importar) +
		m.core.Modal("modal-skill-vista", "Vista previa", false, vista)
}

func (m *module) servirJS(w http.ResponseWriter, r *http.Request) {
	suma := sha256.Sum256(skillsJS)
	etag := `"` + hex.EncodeToString(suma[:8]) + `"`
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, must-revalidate")
	if r.Header.Get("If-None-Match") == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(skillsJS)
}

// --- handlers de archivos ---

func (m *module) redirigirSkill(w http.ResponseWriter, r *http.Request, nombre string, err error) {
	destino := "/modules/skills"
	if nombre != "" {
		destino += "/explorer?name=" + url.QueryEscape(nombre)
		if err != nil {
			destino += "&error=" + url.QueryEscape(err.Error())
		}
	} else if err != nil {
		destino += "?error=" + url.QueryEscape(err.Error())
	}
	http.Redirect(w, r, destino, http.StatusSeeOther)
}

// destinoArchivo valida nombre+path del formulario y abre la raiz.
func (m *module) destinoArchivo(r *http.Request) (string, string, *os.Root, error) {
	_ = r.ParseForm()
	nombre := r.FormValue("name")
	rel, err := validaRuta(r.FormValue("path"), false)
	if err != nil {
		return "", "", nil, err
	}
	root, err := m.abrirRaiz(nombre)
	return nombre, rel, root, err
}

// responderArchivo: el modal guarda por fetch (Accept JSON) y se
// queda abierto con la base actualizada; sin JS, redirect clasico.
func (m *module) responderArchivo(w http.ResponseWriter, r *http.Request, nombre, rel string, err error) {
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		if err != nil {
			responderJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}
		responderJSON(w, http.StatusOK, map[string]any{"ok": true, "name": nombre, "path": rel})
		return
	}
	m.redirigirSkill(w, r, nombre, err)
}

func (m *module) crearArchivo(w http.ResponseWriter, r *http.Request) {
	nombre, rel, root, err := m.destinoArchivo(r)
	if err == nil {
		defer root.Close()
		contenido := r.FormValue("content")
		err = m.crearArchivoEn(nombre, root, rel, []byte(contenido))
	}
	m.responderArchivo(w, r, nombre, rel, err)
}

func (m *module) crearArchivoEn(nombre string, root *os.Root, rel string, datos []byte) error {
	if len(datos) > maxEditable {
		return fmt.Errorf("contenido supera 1 MiB; sube el archivo en su lugar")
	}
	if rel == "SKILL.md" {
		if err := validarSkillMD(nombre, datos); err != nil {
			return err
		}
	}
	info, err := sinSymlinks(root, rel)
	if err != nil {
		return err
	}
	if info != nil {
		return fmt.Errorf("ya existe: %s", rel)
	}
	if err := m.comprobarTopes(nombre, 1, int64(len(datos))); err != nil {
		return err
	}
	return escribirEnRaiz(root, rel, datos)
}

func (m *module) actualizarArchivo(w http.ResponseWriter, r *http.Request) {
	nombre, rel, root, err := m.destinoArchivo(r)
	if err == nil {
		defer root.Close()
		err = m.actualizarArchivoEn(nombre, root, rel, []byte(r.FormValue("content")))
	}
	m.responderArchivo(w, r, nombre, rel, err)
}

func (m *module) actualizarArchivoEn(nombre string, root *os.Root, rel string, datos []byte) error {
	if len(datos) > maxEditable {
		return fmt.Errorf("contenido supera 1 MiB")
	}
	if rel == "SKILL.md" {
		if err := validarSkillMD(nombre, datos); err != nil {
			return err
		}
	}
	info, err := sinSymlinks(root, rel)
	if err != nil {
		return err
	}
	if info == nil || !info.Mode().IsRegular() {
		return fmt.Errorf("archivo no encontrado: %s", rel)
	}
	if err := m.comprobarTopes(nombre, 0, int64(len(datos))-info.Size()); err != nil {
		return err
	}
	return escribirEnRaiz(root, rel, datos)
}

func (m *module) crearCarpeta(w http.ResponseWriter, r *http.Request) {
	nombre, rel, root, err := m.destinoArchivo(r)
	if err == nil {
		defer root.Close()
		var info os.FileInfo
		if info, err = sinSymlinks(root, rel); err == nil {
			if info != nil {
				err = fmt.Errorf("ya existe: %s", rel)
			} else if err = asegurarPadres(root, rel); err == nil {
				err = root.Mkdir(filepath.FromSlash(rel), 0o755)
			}
		}
	}
	m.redirigirSkill(w, r, nombre, err)
}

// renombrar sirve para archivo y carpeta (esDir distingue el error
// si el tipo no coincide).
func (m *module) renombrar(esDir bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		nombre, rel, root, err := m.destinoArchivo(r)
		if err == nil {
			defer root.Close()
			var nueva string
			if nueva, err = validaRuta(r.FormValue("new_path"), false); err == nil {
				err = renombrarEn(root, rel, nueva, esDir)
			}
		}
		m.redirigirSkill(w, r, nombre, err)
	}
}

func renombrarEn(root *os.Root, rel, nueva string, esDir bool) error {
	if rel == "SKILL.md" || nueva == "SKILL.md" {
		return fmt.Errorf("SKILL.md no se renombra")
	}
	if rel == nueva {
		return fmt.Errorf("la ruta nueva es la misma")
	}
	if esDir && strings.HasPrefix(nueva, rel+"/") {
		return fmt.Errorf("no se puede mover una carpeta dentro de si misma")
	}
	info, err := sinSymlinks(root, rel)
	if err != nil {
		return err
	}
	if info == nil || info.IsDir() != esDir {
		return fmt.Errorf("no encontrado: %s", rel)
	}
	destino, err := sinSymlinks(root, nueva)
	if err != nil {
		return err
	}
	if destino != nil {
		return fmt.Errorf("ya existe: %s", nueva)
	}
	if err := asegurarPadres(root, nueva); err != nil {
		return err
	}
	return root.Rename(filepath.FromSlash(rel), filepath.FromSlash(nueva))
}

func (m *module) borrarEntrada(esDir bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		nombre, rel, root, err := m.destinoArchivo(r)
		if err == nil {
			defer root.Close()
			err = borrarEn(root, rel, esDir)
		}
		m.redirigirSkill(w, r, nombre, err)
	}
}

func borrarEn(root *os.Root, rel string, esDir bool) error {
	if rel == "SKILL.md" {
		return fmt.Errorf("SKILL.md no se borra; borra la skill completa")
	}
	// El enlace final si se puede borrar (Remove no sigue symlinks);
	// los componentes padre no pueden ser symlink.
	padre := path.Dir(rel)
	if padre != "." {
		if _, err := sinSymlinks(root, padre); err != nil {
			return err
		}
	}
	info, err := root.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return fmt.Errorf("no encontrado: %s", rel)
	}
	if info.Mode()&fs.ModeSymlink == 0 && info.IsDir() != esDir {
		return fmt.Errorf("tipo no coincide: %s", rel)
	}
	if esDir && info.IsDir() {
		return root.RemoveAll(filepath.FromSlash(rel))
	}
	return root.Remove(filepath.FromSlash(rel))
}

// leerArchivo: JSON para el editor. Binario o >1 MiB no editable.
func (m *module) leerArchivo(w http.ResponseWriter, r *http.Request) {
	nombre := r.URL.Query().Get("name")
	rel, err := validaRuta(r.URL.Query().Get("path"), false)
	var root *os.Root
	if err == nil {
		root, err = m.abrirRaiz(nombre)
	}
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	defer root.Close()
	info, err := sinSymlinks(root, rel)
	if err != nil || info == nil || !info.Mode().IsRegular() {
		http.Error(w, "archivo no encontrado", http.StatusNotFound)
		return
	}
	respuesta := map[string]any{"name": nombre, "path": rel, "size": info.Size(),
		"markdown": esMarkdown(rel), "editable": false, "content": ""}
	if info.Size() > maxEditable {
		respuesta["reason"] = "Supera 1 MiB: no se edita en el panel."
	} else if datos, err := root.ReadFile(filepath.FromSlash(rel)); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	} else if !esTexto(datos) {
		respuesta["reason"] = "Archivo binario: no se edita en el panel."
	} else {
		respuesta["editable"] = true
		respuesta["content"] = string(datos)
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(respuesta)
}

// vistaPrevia: GET de un .md guardado o POST con content sin guardar.
func (m *module) vistaPrevia(w http.ResponseWriter, r *http.Request) {
	var texto string
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		texto = r.FormValue("content")
		if len(texto) > maxEditable {
			http.Error(w, "contenido supera 1 MiB", http.StatusRequestEntityTooLarge)
			return
		}
	} else {
		nombre := r.URL.Query().Get("name")
		rel, err := validaRuta(r.URL.Query().Get("path"), false)
		if err != nil || !esMarkdown(rel) {
			http.Error(w, "solo Markdown", http.StatusBadRequest)
			return
		}
		root, err := m.abrirRaiz(nombre)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		defer root.Close()
		info, err := sinSymlinks(root, rel)
		if err != nil || info == nil || !info.Mode().IsRegular() || info.Size() > maxEditable {
			http.Error(w, "archivo no encontrado o supera 1 MiB", http.StatusNotFound)
			return
		}
		datos, err := root.ReadFile(filepath.FromSlash(rel))
		if err != nil || !esTexto(datos) {
			http.Error(w, "no es texto", http.StatusBadRequest)
			return
		}
		texto = string(datos)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.WriteString(w, renderMarkdown(texto))
}

// --- subir archivo e importar/exportar zip ---

func responderJSON(w http.ResponseWriter, status int, datos map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(datos)
}

// leerSubida lee el multipart con tope. skills.js manda el CSRF en
// cabecera X-CSRF-TOKEN para que el nucleo no parsee el cuerpo
// antes de este limite.
func leerSubida(w http.ResponseWriter, r *http.Request) (string, []byte, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxCuerpoZip)
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return "", nil, fmt.Errorf("subida no valida o demasiado grande")
	}
	archivo, cabecera, err := r.FormFile("file")
	if err != nil {
		return "", nil, fmt.Errorf("falta el archivo")
	}
	defer archivo.Close()
	datos, err := io.ReadAll(io.LimitReader(archivo, maxTotalBytes+1))
	if err != nil {
		return "", nil, err
	}
	if len(datos) > maxTotalBytes {
		return "", nil, fmt.Errorf("archivo supera 16 MiB")
	}
	nombre := strings.ReplaceAll(cabecera.Filename, "\\", "/")
	return path.Base(nombre), datos, nil
}

func (m *module) subirArchivo(w http.ResponseWriter, r *http.Request) {
	nombreArchivo, datos, err := leerSubida(w, r)
	if err == nil {
		defer r.MultipartForm.RemoveAll()
		err = m.guardarSubida(r.FormValue("name"), r.FormValue("dir"),
			nombreArchivo, datos, r.FormValue("replace") == "1")
	}
	if err != nil {
		responderJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	responderJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (m *module) guardarSubida(nombre, dir, nombreArchivo string, datos []byte, reemplazar bool) error {
	dir, err := validaRuta(dir, true)
	if err != nil {
		return err
	}
	rel := nombreArchivo
	if dir != "" {
		rel = dir + "/" + nombreArchivo
	}
	if rel, err = validaRuta(rel, false); err != nil {
		return err
	}
	root, err := m.abrirRaiz(nombre)
	if err != nil {
		return err
	}
	defer root.Close()
	if rel == "SKILL.md" {
		if err := validarSkillMD(nombre, datos); err != nil {
			return err
		}
	}
	info, err := sinSymlinks(root, rel)
	if err != nil {
		return err
	}
	deltaArchivos, deltaBytes := 1, int64(len(datos))
	if info != nil {
		if !reemplazar || !info.Mode().IsRegular() {
			return fmt.Errorf("ya existe: %s", rel)
		}
		deltaArchivos, deltaBytes = 0, int64(len(datos))-info.Size()
	}
	if err := m.comprobarTopes(nombre, deltaArchivos, deltaBytes); err != nil {
		return err
	}
	return escribirEnRaiz(root, rel, datos)
}

// exportarZip arma el zip en memoria (la skill cabe en 16 MiB) con
// carpeta raiz <nombre>/, incluidas carpetas vacias. Symlink o
// archivo no regular: se rechaza entero.
func (m *module) exportarZip(nombre string) ([]byte, error) {
	root, err := m.abrirRaiz(nombre)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	type entrada struct {
		rel   string
		dir   bool
		datos []byte
	}
	var entradas []entrada
	var total int64
	archivos := 0
	dir := filepath.Join(m.root, nombre)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return fmt.Errorf("symlink no permitido: %s", rel)
		}
		if d.IsDir() {
			entradas = append(entradas, entrada{rel: rel, dir: true})
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("archivo no regular: %s", rel)
		}
		datos, err := root.ReadFile(filepath.FromSlash(rel))
		if err != nil {
			return err
		}
		archivos++
		total += int64(len(datos))
		if archivos > maxArchivos || total > maxTotalBytes {
			return fmt.Errorf("la skill supera %d archivos o 16 MiB", maxArchivos)
		}
		entradas = append(entradas, entrada{rel: rel, datos: datos})
		return nil
	})
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entradas {
		nombreZip := nombre + "/" + e.rel
		if e.dir {
			nombreZip += "/"
		}
		cabecera := &zip.FileHeader{Name: nombreZip, Method: zip.Deflate}
		cabecera.SetMode(0o644)
		if e.dir {
			cabecera.SetMode(0o755 | fs.ModeDir)
		}
		escritor, err := zw.CreateHeader(cabecera)
		if err != nil {
			return nil, err
		}
		if _, err := escritor.Write(e.datos); err != nil {
			return nil, err
		}
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (m *module) descargarZip(w http.ResponseWriter, r *http.Request) {
	nombre := r.URL.Query().Get("name")
	datos, err := m.exportarZip(nombre)
	if err != nil {
		m.redirigirSkill(w, r, "", err)
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+nombre+`.zip"`)
	_, _ = w.Write(datos)
}

func (m *module) importar(w http.ResponseWriter, r *http.Request) {
	_, datos, err := leerSubida(w, r)
	nombre := ""
	if err == nil {
		defer r.MultipartForm.RemoveAll()
		nombre, err = m.importarZip(datos)
	}
	if err != nil {
		responderJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	responderJSON(w, http.StatusOK, map[string]any{"ok": true, "name": nombre})
}

// importarZip valida el zip entero en memoria antes de tocar disco:
// zip slip, symlinks, duplicados, topes y frontmatter. Acepta
// SKILL.md en la raiz o dentro de una unica carpeta raiz. Escribe
// en carpeta temporal y renombra al final; si la skill ya existe
// no pisa nada.
func (m *module) importarZip(datos []byte) (string, error) {
	lector, err := zip.NewReader(bytes.NewReader(datos), int64(len(datos)))
	if err != nil {
		return "", fmt.Errorf("zip no valido")
	}
	if len(lector.File) > maxArchivos*2 {
		return "", fmt.Errorf("zip con demasiadas entradas")
	}
	type entrada struct {
		rel   string
		dir   bool
		datos []byte
	}
	var entradas []entrada
	vistos := map[string]bool{}
	var total int64
	archivos := 0
	for _, f := range lector.File {
		nombreZip := f.Name
		for strings.HasPrefix(nombreZip, "./") {
			nombreZip = nombreZip[2:]
		}
		if strings.Contains(nombreZip, "\\") || strings.HasPrefix(nombreZip, "/") {
			return "", fmt.Errorf("ruta no valida en el zip: %s", nombreZip)
		}
		esDir := strings.HasSuffix(nombreZip, "/")
		rel := strings.TrimSuffix(nombreZip, "/")
		if rel == "" || rel == "." || rel == "__MACOSX" ||
			strings.HasPrefix(rel, "__MACOSX/") || path.Base(rel) == ".DS_Store" {
			continue
		}
		if _, err := validaRuta(rel, false); err != nil {
			return "", fmt.Errorf("ruta no valida en el zip: %s", nombreZip)
		}
		clave := strings.ToLower(rel)
		if vistos[clave] {
			return "", fmt.Errorf("entrada duplicada en el zip: %s", rel)
		}
		vistos[clave] = true
		modo := f.Mode()
		if modo&fs.ModeSymlink != 0 {
			return "", fmt.Errorf("symlink no permitido en el zip: %s", rel)
		}
		if esDir {
			entradas = append(entradas, entrada{rel: rel, dir: true})
			continue
		}
		if !modo.IsRegular() {
			return "", fmt.Errorf("entrada no regular en el zip: %s", rel)
		}
		archivos++
		if archivos > maxArchivos {
			return "", fmt.Errorf("zip supera %d archivos", maxArchivos)
		}
		if f.UncompressedSize64 > maxTotalBytes {
			return "", fmt.Errorf("archivo del zip supera 16 MiB: %s", rel)
		}
		rc, err := f.Open()
		if err != nil {
			return "", fmt.Errorf("zip no valido: %s", rel)
		}
		contenido, err := io.ReadAll(io.LimitReader(rc, maxTotalBytes+1))
		_ = rc.Close()
		if err != nil {
			return "", fmt.Errorf("zip no valido: %s", rel)
		}
		total += int64(len(contenido))
		if total > maxTotalBytes {
			return "", fmt.Errorf("la skill del zip supera 16 MiB")
		}
		entradas = append(entradas, entrada{rel: rel, datos: contenido})
	}
	// Prefijo: SKILL.md en raiz o en una unica carpeta raiz.
	prefijo := ""
	var skillMD []byte
	for _, e := range entradas {
		if e.rel == "SKILL.md" && !e.dir {
			skillMD = e.datos
		}
	}
	if skillMD == nil {
		raices := map[string]bool{}
		for _, e := range entradas {
			raiz, _, _ := strings.Cut(e.rel, "/")
			raices[raiz] = true
			if strings.HasSuffix(e.rel, "/SKILL.md") && strings.Count(e.rel, "/") == 1 {
				prefijo = raiz + "/"
				skillMD = e.datos
			}
		}
		if skillMD == nil || len(raices) != 1 {
			return "", fmt.Errorf("el zip no trae SKILL.md en la raiz ni en una unica carpeta")
		}
	}
	fm, _, err := parseFrontmatter(string(skillMD))
	if err != nil {
		return "", err
	}
	nombre, _ := fm["name"].(string)
	if !validaNombre(nombre) {
		return "", fmt.Errorf("frontmatter name no valido: %s", nombre)
	}
	if err := validarSkillMD(nombre, skillMD); err != nil {
		return "", err
	}
	destino := filepath.Join(m.root, nombre)
	if _, err := os.Lstat(destino); err == nil {
		return "", fmt.Errorf("ya existe una skill llamada %s; borrala antes de importar", nombre)
	}
	var sufijo [6]byte
	_, _ = rand.Read(sufijo[:])
	temporal := filepath.Join(m.root, ".import-"+hex.EncodeToString(sufijo[:]))
	if err := os.MkdirAll(temporal, 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(temporal)
	root, err := os.OpenRoot(temporal)
	if err != nil {
		return "", err
	}
	for _, e := range entradas {
		rel := strings.TrimPrefix(e.rel, prefijo)
		if rel == "" {
			continue
		}
		if _, err := validaRuta(rel, false); err != nil {
			root.Close()
			return "", err
		}
		if e.dir {
			if err := root.MkdirAll(filepath.FromSlash(rel), 0o755); err != nil {
				root.Close()
				return "", err
			}
			continue
		}
		if err := escribirEnRaiz(root, rel, e.datos); err != nil {
			root.Close()
			return "", err
		}
	}
	root.Close()
	if err := os.Rename(temporal, destino); err != nil {
		return "", err
	}
	if s := m.cargar(nombre); s.err != "" {
		_ = os.RemoveAll(destino)
		return "", fmt.Errorf("skill importada invalida: %s", s.err)
	}
	return nombre, nil
}
