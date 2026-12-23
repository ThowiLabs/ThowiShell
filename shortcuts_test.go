package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestAtajosCRUDMCP(t *testing.T) {
	a := testSecretsApp(t)
	out, isErr := a.toolShortcutCreate(json.RawMessage(
		`{"name":"Servidor","command":"python3 servidor.py","cwd":"/srv/app","icon":"play","description":"API local","note":"puerto 8000"}`))
	if isErr || !strings.Contains(out, `"name":"Servidor"`) {
		t.Fatalf("crear: %s", out)
	}
	var creado shortcut
	if err := json.Unmarshal([]byte(out), &creado); err != nil || creado.ID == 0 {
		t.Fatalf("creado: %+v %v", creado, err)
	}
	out, _ = a.toolShortcutList()
	if !strings.Contains(out, "python3 servidor.py") || !strings.Contains(out, "puerto 8000") {
		t.Fatalf("listar: %s", out)
	}
	// Update parcial: solo la nota; el resto se conserva.
	out, isErr = a.toolShortcutUpdate(json.RawMessage(
		`{"id":` + idJSON(creado.ID) + `,"note":"puerto 9000"}`))
	if isErr {
		t.Fatalf("actualizar: %s", out)
	}
	got, err := a.shortcutByID(creado.ID)
	if err != nil || got.Note != "puerto 9000" || got.Command != "python3 servidor.py" {
		t.Fatalf("tras update: %+v %v", got, err)
	}
	// Validaciones.
	if _, isErr := a.toolShortcutCreate(json.RawMessage(`{"name":"X"}`)); !isErr {
		t.Fatal("sin comando debe fallar")
	}
	if _, isErr := a.toolShortcutCreate(json.RawMessage(
		`{"name":"X","command":"ls","icon":"inventado"}`)); !isErr {
		t.Fatal("icono inventado debe fallar")
	}
	out, isErr = a.toolShortcutDelete(json.RawMessage(`{"id":` + idJSON(creado.ID) + `}`))
	if isErr || len(a.listShortcuts()) != 0 {
		t.Fatalf("borrar: %s", out)
	}
	if _, isErr := a.toolShortcutDelete(json.RawMessage(`{"id":9999}`)); !isErr {
		t.Fatal("borrar inexistente debe fallar")
	}
}

func idJSON(id int64) string {
	b, _ := json.Marshal(id)
	return string(b)
}

func TestAtajosPanel(t *testing.T) {
	a, srv := testApp(t)
	if _, err := a.createShortcut(shortcut{Name: "Logs", Command: "tail -f app.log",
		Cwd: "/srv", Icon: "terminal", Description: "Log en vivo", Note: "ctrl+c para salir"}); err != nil {
		t.Fatal(err)
	}
	// Sin login: al login.
	resp, err := http.Get(srv.URL + "/shortcuts")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Entrar") {
		t.Fatal("sin login debe pedir entrar")
	}
	c := loginClient(t, srv)
	resp, err = c.Get(srv.URL + "/shortcuts")
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("panel atajos: %v %v", resp, err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, want := range []string{"Atajos", "Logs", "tail -f app.log", "Consola",
		"Segundo plano", "modal-atajo-nuevo", "data-confirm-action=\"/shortcuts/",
		"ctrl+c para salir", "/shortcuts"} {
		if !strings.Contains(html, want) {
			t.Fatalf("panel sin %q", want)
		}
	}
	if strings.Contains(html, "confirm(") {
		t.Fatal("nunca confirm() nativo")
	}
}

func TestAtajoConsolaEfimera(t *testing.T) {
	m, st, dir := termTestManager(t)
	a := &app{cfg: config{DataDir: dir}, store: st, term: m}
	s, err := a.createShortcut(shortcut{Name: "Saludo", Command: "echo hola-atajo", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := a.runShortcutConsole(s)
	if err != nil {
		t.Fatal(err)
	}
	sess := m.get(sessID)
	if sess == nil {
		t.Fatal("la sesion efimera debe existir")
	}
	waitBuffer(t, sess, "hola-atajo")
	info := sess.info()
	if !info.Efimera || info.Atajo != s.ID {
		t.Fatalf("info efimera: %+v", info)
	}
	// No persiste: sin fila en SQLite.
	var n int
	_ = st.db.QueryRow(`SELECT COUNT(*) FROM term_sessions WHERE id=?`, sessID).Scan(&n)
	if n != 0 {
		t.Fatal("la efimera no debe persistir en SQLite")
	}
	// Cerrar la consola mata la sesion (y su arbol/comando).
	m.killSession(sess)
	if m.get(sessID) != nil {
		t.Fatal("al cerrar debe desaparecer")
	}
}

func TestAtajoSegundoPlano(t *testing.T) {
	a := testSecretsApp(t)
	a.procs = newProcManager(a)
	s, err := a.createShortcut(shortcut{Name: "Eco", Command: "echo fondo-atajo"})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/shortcuts/1/background", nil)
	req.SetPathValue("id", idJSON(s.ID))
	rec := httptest.NewRecorder()
	a.backgroundShortcutHandler(rec, req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/processes" {
		t.Fatalf("redirige a procesos: %d %s", rec.Code, rec.Header().Get("Location"))
	}
	procs := a.procs.list()
	if len(procs) != 1 || procs[0].Name != "Eco" {
		t.Fatalf("proceso del atajo: %+v", procs)
	}
	_, _ = a.procs.stop(procs[0].ID, true)
}
