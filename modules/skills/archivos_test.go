package skills

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postForm(t *testing.T, h http.HandlerFunc, ruta string, valores url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", ruta, strings.NewReader(valores.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func existe(t *testing.T, ruta string) bool {
	t.Helper()
	_, err := os.Lstat(ruta)
	return err == nil
}

func TestArchivosCrearEditarRenombrarBorrar(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	base := filepath.Join(m.root, "demo")

	// Crear carpeta y archivo dentro, editarlo.
	rec := postForm(t, m.crearCarpeta, "/modules/skills/dir/create",
		url.Values{"name": {"demo"}, "path": {"references"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("crear carpeta: %s", loc)
	}
	rec = postForm(t, m.crearArchivo, "/modules/skills/file/create",
		url.Values{"name": {"demo"}, "path": {"references/guia.md"}, "content": {"# Guia\n"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("crear archivo: %s", loc)
	}
	// Duplicado y traversal fuera.
	rec = postForm(t, m.crearArchivo, "/modules/skills/file/create",
		url.Values{"name": {"demo"}, "path": {"references/guia.md"}, "content": {"x"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatal("crear duplicado aceptado")
	}
	rec = postForm(t, m.crearArchivo, "/modules/skills/file/create",
		url.Values{"name": {"demo"}, "path": {"../fuera.txt"}, "content": {"x"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") || existe(t, filepath.Join(m.root, "fuera.txt")) {
		t.Fatal("traversal aceptado")
	}
	// Editar y leer por el endpoint del editor.
	rec = postForm(t, m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"references/guia.md"}, "content": {"# Guia v2\n"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("editar: %s", loc)
	}
	req := httptest.NewRequest("GET", "/modules/skills/file?name=demo&path=references/guia.md", nil)
	rec = httptest.NewRecorder()
	m.leerArchivo(rec, req)
	if !strings.Contains(rec.Body.String(), "Guia v2") || !strings.Contains(rec.Body.String(), `"editable":true`) {
		t.Fatalf("leer archivo: %s", rec.Body.String())
	}
	// Renombrar archivo y carpeta.
	rec = postForm(t, m.renombrar(false), "/modules/skills/file/rename",
		url.Values{"name": {"demo"}, "path": {"references/guia.md"}, "new_path": {"references/manual.md"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("renombrar archivo: %s", loc)
	}
	rec = postForm(t, m.renombrar(true), "/modules/skills/dir/rename",
		url.Values{"name": {"demo"}, "path": {"references"}, "new_path": {"docs"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("renombrar carpeta: %s", loc)
	}
	if !existe(t, filepath.Join(base, "docs", "manual.md")) {
		t.Fatal("renombrado no llego a disco")
	}
	// SKILL.md no se renombra ni se borra.
	rec = postForm(t, m.renombrar(false), "/modules/skills/file/rename",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"}, "new_path": {"OTRO.md"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatal("renombrar SKILL.md aceptado")
	}
	rec = postForm(t, m.borrarEntrada(false), "/modules/skills/file/delete",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") || !existe(t, filepath.Join(base, "SKILL.md")) {
		t.Fatal("borrar SKILL.md aceptado")
	}
	// Borrar archivo y carpeta con contenido.
	rec = postForm(t, m.borrarEntrada(false), "/modules/skills/file/delete",
		url.Values{"name": {"demo"}, "path": {"scripts/revisar.sh"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("borrar archivo: %s", loc)
	}
	rec = postForm(t, m.borrarEntrada(true), "/modules/skills/dir/delete",
		url.Values{"name": {"demo"}, "path": {"docs"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") || existe(t, filepath.Join(base, "docs")) {
		t.Fatalf("borrar carpeta: %s", loc)
	}
}

func TestEditarSkillMDValidaFrontmatter(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	original, _ := os.ReadFile(filepath.Join(m.root, "demo", "SKILL.md"))
	// name distinto: rechazado y el archivo queda intacto.
	rec := postForm(t, m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"},
			"content": {"---\nname: otra\ndescription: X\n---\n\n# Hola\n"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatal("frontmatter con name distinto aceptado")
	}
	despues, _ := os.ReadFile(filepath.Join(m.root, "demo", "SKILL.md"))
	if string(despues) != string(original) {
		t.Fatal("SKILL.md cambio pese al rechazo")
	}
	// Sin description: rechazado. Valido: guardado.
	rec = postForm(t, m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"},
			"content": {"---\nname: demo\n---\n\n# Hola\n"}})
	if !strings.Contains(rec.Header().Get("Location"), "error=") {
		t.Fatal("frontmatter sin description aceptado")
	}
	rec = postForm(t, m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"},
			"content": {"---\nname: demo\ndescription: Nueva\nuser-invocable: true\n---\n\n# Hola\n"}})
	if loc := rec.Header().Get("Location"); strings.Contains(loc, "error=") {
		t.Fatalf("editar SKILL.md valido: %s", loc)
	}
	if s := m.cargar("demo"); s.err != "" || s.descripcion != "Nueva" {
		t.Fatalf("skill tras editar: %+v", s)
	}
}

func TestSubirArchivo(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	if err := m.guardarSubida("demo", "assets", "logo.bin", []byte{0, 1, 2}, false); err != nil {
		t.Fatal(err)
	}
	if err := m.guardarSubida("demo", "assets", "logo.bin", []byte{3}, false); err == nil {
		t.Fatal("subida duplicada sin reemplazar aceptada")
	}
	if err := m.guardarSubida("demo", "assets", "logo.bin", []byte{0, 3}, true); err != nil {
		t.Fatal(err)
	}
	if err := m.guardarSubida("demo", "../fuera", "x.txt", []byte("x"), false); err == nil {
		t.Fatal("subida con traversal aceptada")
	}
	// Binario no editable por el editor.
	req := httptest.NewRequest("GET", "/modules/skills/file?name=demo&path=assets/logo.bin", nil)
	rec := httptest.NewRecorder()
	m.leerArchivo(rec, req)
	if !strings.Contains(rec.Body.String(), `"editable":false`) {
		t.Fatalf("binario editable: %s", rec.Body.String())
	}
}

func zipDePrueba(t *testing.T, entradas map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for nombre, contenido := range entradas {
		w, err := zw.Create(nombre)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(contenido)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestZipIdaYVuelta(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	// Carpeta vacia y referencia: deben viajar en el zip.
	if err := os.MkdirAll(filepath.Join(m.root, "demo", "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(m.root, "demo", "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m.root, "demo", "references", "guia.md"), []byte("# Guia\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	datos, err := m.exportarZip("demo")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(m.root, "demo")); err != nil {
		t.Fatal(err)
	}
	nombre, err := m.importarZip(datos)
	if err != nil || nombre != "demo" {
		t.Fatalf("importar: %s %v", nombre, err)
	}
	s := m.cargar("demo")
	if s.err != "" || len(s.archivos) != 3 {
		t.Fatalf("skill reimportada: %+v", s)
	}
	if !existe(t, filepath.Join(m.root, "demo", "assets")) {
		t.Fatal("carpeta vacia perdida en el zip")
	}
	// Reimportar encima: rechazado sin pisar.
	if _, err := m.importarZip(datos); err == nil {
		t.Fatal("importar sobre skill existente aceptado")
	}
	// Zip con SKILL.md en la raiz tambien vale.
	raiz := zipDePrueba(t, map[string]string{
		"SKILL.md":          "---\nname: plana\ndescription: Plana\n---\n\n# Plana\n",
		"scripts/correr.sh": "echo ok\n",
	})
	if nombre, err := m.importarZip(raiz); err != nil || nombre != "plana" {
		t.Fatalf("importar plana: %s %v", nombre, err)
	}
}

func TestZipRechazos(t *testing.T) {
	m := moduloPrueba(t)
	skillMD := "---\nname: mala\ndescription: Mala\n---\n\n# Mala\n"
	casos := map[string]map[string]string{
		"zip slip":        {"mala/SKILL.md": skillMD, "mala/../../fuera.txt": "x"},
		"absoluta":        {"mala/SKILL.md": skillMD, "/etc/passwd": "x"},
		"sin skill":       {"mala/otro.txt": "x"},
		"dos raices":      {"mala/SKILL.md": skillMD, "otra/x.txt": "x"},
		"frontmatter mal": {"mala/SKILL.md": "# sin frontmatter\n"},
		"name invalido":   {"mala/SKILL.md": "---\nname: Mala\ndescription: X\n---\n"},
	}
	for caso, entradas := range casos {
		if _, err := m.importarZip(zipDePrueba(t, entradas)); err == nil {
			t.Fatalf("%s aceptado", caso)
		}
		if existe(t, filepath.Join(m.root, "mala")) || existe(t, filepath.Join(m.root, "fuera.txt")) {
			t.Fatalf("%s dejo archivos en disco", caso)
		}
	}
	// Symlink dentro del zip.
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("mala/SKILL.md")
	_, _ = w.Write([]byte(skillMD))
	cabecera := &zip.FileHeader{Name: "mala/enlace"}
	cabecera.SetMode(0o777 | fs.ModeSymlink)
	w, _ = zw.CreateHeader(cabecera)
	_, _ = w.Write([]byte("/etc/passwd"))
	_ = zw.Close()
	if _, err := m.importarZip(buf.Bytes()); err == nil {
		t.Fatal("zip con symlink aceptado")
	}
	if existe(t, filepath.Join(m.root, "mala")) {
		t.Fatal("zip con symlink dejo la skill en disco")
	}
	// Duplicado con distinto caso (Windows).
	dup := zipDePrueba(t, map[string]string{
		"mala/SKILL.md": skillMD, "mala/Guia.md": "a", "mala/guia.md": "b",
	})
	if _, err := m.importarZip(dup); err == nil {
		t.Fatal("zip con duplicado de caso aceptado")
	}
}

func TestPreviewEscapaHTML(t *testing.T) {
	html := renderMarkdown("# Titulo\n\n<script>alert(1)</script>\n\n" +
		"<img src=x onerror=alert(1)>\n\n" +
		"[malo](javascript:alert(1)) y [bueno](https://example.com) y **negrita**\n\n" +
		"```\n<b>codigo</b>\n```\n")
	for _, prohibido := range []string{"<script>", "<img", "javascript:", "<b>codigo</b>"} {
		if strings.Contains(html, prohibido) {
			t.Fatalf("preview contiene %q: %s", prohibido, html)
		}
	}
	for _, esperado := range []string{"<h1>Titulo</h1>", "&lt;script&gt;", `href="https://example.com"`, "<strong>negrita</strong>", "&lt;b&gt;codigo&lt;/b&gt;"} {
		if !strings.Contains(html, esperado) {
			t.Fatalf("preview sin %q: %s", esperado, html)
		}
	}
	// El frontmatter no se muestra.
	html = renderMarkdown("---\nname: demo\ndescription: X\n---\n\n# Cuerpo\n")
	if strings.Contains(html, "description") || !strings.Contains(html, "<h1>Cuerpo</h1>") {
		t.Fatalf("preview con frontmatter: %s", html)
	}
	// Endpoint POST con contenido sin guardar.
	m := moduloPrueba(t)
	rec := postForm(t, m.vistaPrevia, "/modules/skills/preview",
		url.Values{"content": {"<svg onload=alert(1)>"}})
	if strings.Contains(rec.Body.String(), "<svg") {
		t.Fatalf("preview POST sin escapar: %s", rec.Body.String())
	}
}

func TestArbolEnPanel(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	// Pagina Skills: solo tarjeta con descripcion y botones, sin arbol.
	rec := httptest.NewRecorder()
	m.page(rec, httptest.NewRequest("GET", "/modules/skills", nil))
	cuerpo := rec.Body.String()
	for _, esperado := range []string{
		"/modules/skills/explorer?name=demo", "/modules/skills/download?name=demo",
		"modal-skill-importar", "Importar zip", "data-confirm-action",
		// Tarjetas fijas y descarga solo icono con tooltip/aria.
		"skill-grid", "skill-card", "skill-desc", "skill-meta",
		`class="btn ghost skill-download"`, `title="Descargar zip"`,
		`aria-label="Descargar zip de demo"`,
	} {
		if !strings.Contains(cuerpo, esperado) {
			t.Fatalf("panel sin %q", esperado)
		}
	}
	if strings.Contains(cuerpo, "data-skill-open") || strings.Contains(cuerpo, "skill-tree") {
		t.Fatal("panel Skills sigue mostrando el arbol")
	}
	if strings.Contains(cuerpo, ">Zip<") {
		t.Fatal("boton de descarga sigue diciendo Zip")
	}
	// Explorador dedicado: arbol completo.
	rec = httptest.NewRecorder()
	m.paginaExplorador(rec, httptest.NewRequest("GET", "/modules/skills/explorer?name=demo", nil))
	cuerpo = rec.Body.String()
	for _, esperado := range []string{
		"skill-explorer", "scripts", "revisar.sh", "SKILL.md",
		"modal-skill-archivo", "/modules/skills/skills.js",
		// Nombre clicable y modal unico Visualizar/Editar.
		"data-skill-open", "skill-file-open", `aria-label="Visualizar SKILL.md"`,
		`data-skill-tab="ver"`, "Visualizar", `data-skill-tab="editar"`, "Editar",
		"skill-file-view", "skill-file-edit", "skill-file-save", "Guardar",
		`class="btn ghost skill-download"`, `title="Descargar zip"`,
		"data-confirm-action",
	} {
		if !strings.Contains(cuerpo, esperado) {
			t.Fatalf("explorador sin %q", esperado)
		}
	}
	if strings.Contains(cuerpo, "confirm(") {
		t.Fatal("explorador usa confirm() nativo")
	}
	for _, prohibido := range []string{"data-skill-edit", "data-skill-preview", ">Zip<"} {
		if strings.Contains(cuerpo, prohibido) {
			t.Fatalf("explorador sigue con %q", prohibido)
		}
	}
}

// Guardar desde el modal va por fetch (Accept JSON): responde JSON
// sin redirect para quedarse en el modal con la base actualizada;
// el error tambien es JSON y no toca el archivo.
func TestGuardarArchivoJSON(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "demo")
	postJSON := func(h http.HandlerFunc, ruta string, valores url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", ruta, strings.NewReader(valores.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		h(rec, req)
		return rec
	}
	rec := postJSON(m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"scripts/revisar.sh"}, "content": {"echo v2\n"}})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) ||
		rec.Header().Get("Location") != "" {
		t.Fatalf("guardar JSON: %d %s loc=%s", rec.Code, rec.Body.String(), rec.Header().Get("Location"))
	}
	datos, _ := os.ReadFile(filepath.Join(m.root, "demo", "scripts", "revisar.sh"))
	if string(datos) != "echo v2\n" {
		t.Fatalf("contenido guardado: %q", datos)
	}
	rec = postJSON(m.crearArchivo, "/modules/skills/file/create",
		url.Values{"name": {"demo"}, "path": {"references/guia.md"}, "content": {"# Guia\n"}})
	if rec.Code != http.StatusOK || !existe(t, filepath.Join(m.root, "demo", "references", "guia.md")) {
		t.Fatalf("crear JSON: %d %s", rec.Code, rec.Body.String())
	}
	rec = postJSON(m.actualizarArchivo, "/modules/skills/file/update",
		url.Values{"name": {"demo"}, "path": {"SKILL.md"}, "content": {"sin frontmatter"}})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"error"`) {
		t.Fatalf("error JSON: %d %s", rec.Code, rec.Body.String())
	}
}

// El JS del modal: pestanas, base tras guardar y confirmacion
// Material al cerrar con cambios (X/Cancelar/clic fuera/Escape),
// nunca confirm() nativo.
func TestSkillsJSModalUnico(t *testing.T) {
	js := string(skillsJS)
	for _, esperado := range []string{
		"data-skill-open", "data-skill-tab", "d.reason||'','ver')",
		"hayCambios", "estado.base=contenido()", "estado.baseRuta=rutaActual()",
		"pedirConfirmacionCerrar", "confirm-dialog", "Cerrar sin guardar",
		"data-close-modal", "'Escape'", "intentarCerrarArchivo",
		"'Accept':'application/json'",
	} {
		if !strings.Contains(js, esperado) {
			t.Fatalf("skills.js sin %q", esperado)
		}
	}
	if strings.Contains(js, "window.confirm(") || strings.Contains(js, "data-skill-edit") ||
		strings.Contains(js, "data-skill-preview") {
		t.Fatal("skills.js sigue con confirm nativo o acciones separadas")
	}
}

func TestValidaRuta(t *testing.T) {
	for _, mala := range []string{"", "/abs", "../x", "a/../b", "a//b", "a/./b",
		`a\b`, "CON.txt", "a/b:c", "a/b.", "a/b ", "a/<b>"} {
		if _, err := validaRuta(mala, false); err == nil {
			t.Fatalf("ruta aceptada: %q", mala)
		}
	}
	for _, buena := range []string{"SKILL.md", "scripts/revisar.sh", "references/guia-1.md", ".gitignore"} {
		if _, err := validaRuta(buena, false); err != nil {
			t.Fatalf("ruta rechazada: %q (%v)", buena, err)
		}
	}
}
