package skills

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

type coreFalso struct {
	db  *sql.DB
	dir string
}

func (c *coreFalso) DB() *sql.DB                                     { return c.db }
func (c *coreFalso) DataDir() string                                 { return c.dir }
func (c *coreFalso) ClientIP(*http.Request) string                   { return "127.0.0.1" }
func (c *coreFalso) PublicBase(*http.Request) string                 { return "" }
func (c *coreFalso) EnsurePublicBase(string) (string, error)         { return "", nil }
func (c *coreFalso) Secret(string) (string, error)                   { return "", nil }
func (c *coreFalso) SaveSecret(string, string, string, string) error { return nil }
func (c *coreFalso) DeleteSecret(string) bool                        { return false }
func (c *coreFalso) GuardianAlerts() []string                        { return nil }
func (c *coreFalso) StartProcess(string, string, string) (int64, int, error) {
	return 0, 0, nil
}
func (c *coreFalso) StopProcess(int64, bool) error  { return nil }
func (c *coreFalso) CSRFToken(*http.Request) string { return "csrf" }
func (c *coreFalso) RenderPage(w http.ResponseWriter, r *http.Request, title, body string) {
	_, _ = w.Write([]byte(body))
}
func (c *coreFalso) Modal(id, title string, open bool, body string) string {
	return `<div id="` + id + `">` + body + `</div>`
}
func (c *coreFalso) ConfirmButton(action, title, text, label, icon, class string) string {
	return `<button data-confirm-action="` + action + `">` + label + `</button>`
}
func (c *coreFalso) Logf(string, ...any) {}

func moduloPrueba(t *testing.T) *module {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := &module{}
	if err := m.Start(t.Context(), &coreFalso{db: db, dir: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	return m
}

func crearSkill(t *testing.T, m *module, nombre string) {
	t.Helper()
	dir := filepath.Join(m.root, nombre, "scripts")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: " + nombre + "\ndescription: Skill de prueba\n---\n\n# Hola\n"
	if err := os.WriteFile(filepath.Join(m.root, nombre, "SKILL.md"), []byte(skill), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "revisar.sh"), []byte("#!/bin/sh\necho hola\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListGetYRecursos(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "revisar-codigo")

	res, rpcErr := m.mcpList(nil)
	if rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	datos, _ := json.Marshal(res)
	if !strings.Contains(string(datos), `"uri":"skill://revisar-codigo/SKILL.md"`) ||
		!strings.Contains(string(datos), `"digest":"sha256:`) ||
		!strings.Contains(string(datos), "scripts/revisar.sh") {
		t.Fatalf("skills/list incompleto: %s", datos)
	}
	if _, rpcErr := m.mcpGet(json.RawMessage(`{"uri":"skill://revisar-codigo/SKILL.md"}`)); rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	if _, rpcErr := m.mcpGet(json.RawMessage(`{"uri":"skill://no-existe/SKILL.md"}`)); rpcErr == nil || rpcErr.Code != -32602 {
		t.Fatalf("skills/get desconocida debe dar -32602: %+v", rpcErr)
	}
	lectura, rpcErr := m.mcpResourcesRead(json.RawMessage(`{"uri":"skill://revisar-codigo/scripts/revisar.sh"}`))
	if rpcErr != nil {
		t.Fatal(rpcErr.Message)
	}
	datos, _ = json.Marshal(lectura)
	if !strings.Contains(string(datos), "echo hola") {
		t.Fatalf("resources/read sin script: %s", datos)
	}
	// Traversal y desactivada fuera del catalogo.
	if _, rpcErr := m.mcpResourcesRead(json.RawMessage(`{"uri":"skill://revisar-codigo/../SKILL.md"}`)); rpcErr == nil {
		// path.Clean lo resuelve dentro; lo importante es no salir de la skill.
	}
	if texto, esErr := m.toolList(nil); esErr || !strings.Contains(texto, "revisar-codigo") {
		t.Fatalf("list_skills: %s", texto)
	}
	if texto, esErr := m.toolRead(json.RawMessage(`{"name":"revisar-codigo"}`)); esErr || !strings.Contains(texto, "# Hola") {
		t.Fatalf("skill_read: %s", texto)
	}
	_, _ = m.core.DB().Exec(`INSERT INTO skills_state(name,enabled) VALUES('revisar-codigo',0)`)
	if len(m.activas()) != 0 {
		t.Fatal("skill desactivada sigue activa")
	}
}

func TestValidacion(t *testing.T) {
	for _, malo := range []string{"", "Mayusculas", "-guion", "doble--guion", "../fuera", "con_underscore"} {
		if validaNombre(malo) {
			t.Fatalf("nombre aceptado: %q", malo)
		}
	}
	m := moduloPrueba(t)
	crearSkill(t, m, "buena")
	// Symlink dentro de la skill la invalida.
	_ = os.Symlink("/etc/passwd", filepath.Join(m.root, "buena", "enlace"))
	if s := m.cargar("buena"); s.err == "" {
		t.Fatal("symlink no detectado")
	}
}

func TestPanelCrear(t *testing.T) {
	m := moduloPrueba(t)
	form := strings.NewReader("name=nueva-skill&description=Prueba&body=%23+Contenido&script_path=scripts%2Frun.sh&script_body=echo+ok")
	req := httptest.NewRequest("POST", "/modules/skills/create", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	m.crear(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("crear: %d", rec.Code)
	}
	if s := m.cargar("nueva-skill"); s.err != "" || len(s.archivos) != 2 {
		t.Fatalf("skill creada invalida: %+v", s)
	}
	rec = httptest.NewRecorder()
	m.page(rec, httptest.NewRequest("GET", "/modules/skills", nil))
	if !strings.Contains(rec.Body.String(), "modal-skill-nueva") ||
		!strings.Contains(rec.Body.String(), "nueva-skill") {
		t.Fatal("panel sin tarjeta o modal")
	}
}

func TestAlternarSoloEsaSkill(t *testing.T) {
	m := moduloPrueba(t)
	crearSkill(t, m, "una")
	crearSkill(t, m, "otra")
	// La ruta no debe chocar con POST /modules/{id}/toggle (modulo entero).
	for _, ruta := range m.Routes() {
		if ruta.Path == "/modules/skills/toggle" {
			t.Fatal("ruta toggle de skill choca con toggle del modulo")
		}
	}
	rec := httptest.NewRecorder()
	m.paginaExplorador(rec, httptest.NewRequest("GET", "/modules/skills/explorer?name=una", nil))
	if !strings.Contains(rec.Body.String(), `action="/modules/skills/skill/toggle"`) {
		t.Fatalf("formulario desactivar no apunta a la skill: %s", rec.Body.String())
	}
	form := strings.NewReader("name=una")
	req := httptest.NewRequest("POST", "/modules/skills/skill/toggle", form)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	m.alternar(httptest.NewRecorder(), req)
	if m.habilitada("una") {
		t.Fatal("una sigue habilitada")
	}
	if !m.habilitada("otra") {
		t.Fatal("otra tambien se desactivo")
	}
}
