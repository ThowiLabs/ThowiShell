package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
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

func TestAtajoStartLogsStopMCP(t *testing.T) {
	a := testSecretsApp(t)
	a.procs = newProcManager(a)
	s, err := a.createShortcut(shortcut{Name: "EcoMCP",
		Command: "echo salida-atajo-mcp; sleep 30"})
	if err != nil {
		t.Fatal(err)
	}
	// Sin corridas: logs y stop lo dicen claro.
	if out, isErr := a.toolShortcutLogs(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `}`)); !isErr ||
		!strings.Contains(out, "shortcut_start") {
		t.Fatalf("logs sin corridas: %s", out)
	}
	out, isErr := a.toolShortcutStart(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `}`))
	if isErr || !strings.Contains(out, `"mode":"background"`) ||
		!strings.Contains(out, `"process_id"`) {
		t.Fatalf("start: %s", out)
	}
	// Logs de la ultima corrida, con offset para continuar.
	var salida string
	for i := 0; i < 50 && !strings.Contains(salida, "salida-atajo-mcp"); i++ {
		out, isErr = a.toolShortcutLogs(json.RawMessage(
			`{"id":` + idJSON(s.ID) + `}`))
		if isErr {
			t.Fatalf("logs: %s", out)
		}
		var logs struct {
			Salida string `json:"salida"`
			Hasta  int64  `json:"hasta"`
			Fuente string `json:"fuente"`
		}
		if err := json.Unmarshal([]byte(out), &logs); err != nil {
			t.Fatal(err)
		}
		salida = logs.Salida
		time.Sleep(100 * time.Millisecond)
		time.Sleep(100 * time.Millisecond)
		if logs.Fuente != "background" {
			t.Fatalf("fuente: %s", out)
		}
	}
	if !strings.Contains(salida, "salida-atajo-mcp") {
		t.Fatalf("salida sin el eco: %q", salida)
	}
	// El proceso quedo marcado con su atajo.
	procs := a.procs.list()
	if len(procs) != 1 || procs[0].ShortcutID != s.ID {
		t.Fatalf("shortcut_id en proceso: %+v", procs)
	}
	out, isErr = a.toolShortcutStop(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `,"force":true}`))
	if isErr || !strings.Contains(out, `"shortcut_id"`) {
		t.Fatalf("stop: %s", out)
	}
	// Mode invalido y atajo inexistente.
	if _, isErr := a.toolShortcutStart(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `,"mode":"inventado"}`)); !isErr {
		t.Fatal("mode inventado debe fallar")
	}
	if _, isErr := a.toolShortcutStart(json.RawMessage(`{"id":9999}`)); !isErr {
		t.Fatal("atajo inexistente debe fallar")
	}
}

func TestAtajoConsolaLogsStopMCP(t *testing.T) {
	m, st, dir := termTestManager(t)
	a := &app{cfg: config{DataDir: dir}, store: st, term: m, procs: newProcManager(&app{store: st})}
	a.procs.app = a
	s, err := a.createShortcut(shortcut{Name: "EcoConsola",
		Command: "echo salida-consola-mcp", Cwd: dir})
	if err != nil {
		t.Fatal(err)
	}
	out, isErr := a.toolShortcutStart(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `,"mode":"console"}`))
	if isErr || !strings.Contains(out, `"session_id"`) {
		t.Fatalf("start consola: %s", out)
	}
	var salida string
	for i := 0; i < 50 && !strings.Contains(salida, "salida-consola-mcp"); i++ {
		out, isErr = a.toolShortcutLogs(json.RawMessage(
			`{"id":` + idJSON(s.ID) + `}`))
		if isErr {
			t.Fatalf("logs consola: %s", out)
		}
		var logs struct {
			Salida string `json:"salida"`
			Fuente string `json:"fuente"`
		}
		if err := json.Unmarshal([]byte(out), &logs); err != nil {
			t.Fatal(err)
		}
		salida = logs.Salida
		time.Sleep(100 * time.Millisecond)
		if logs.Fuente != "console" {
			t.Fatalf("fuente consola: %s", out)
		}
	}
	if !strings.Contains(salida, "salida-consola-mcp") {
		t.Fatalf("salida consola sin el eco: %q", salida)
	}
	if strings.Contains(salida, "\x1b") {
		t.Fatalf("logs de consola con ANSI sin quitar: %q", salida)
	}
	out, isErr = a.toolShortcutStop(json.RawMessage(
		`{"id":` + idJSON(s.ID) + `}`))
	if isErr || !strings.Contains(out, `"detenida"`) {
		t.Fatalf("stop consola: %s", out)
	}
	if len(m.list()) != 0 {
		t.Fatal("la consola efimera debe desaparecer al detenerla")
	}
}

func TestStripANSI(t *testing.T) {
	in := "\x1b[31mrojo\x1b[0m\r\n\x1b]0;titulo\x07normal"
	if got := stripANSI(in); got != "rojo\nnormal" {
		t.Fatalf("stripANSI: %q", got)
	}
}

func TestAtajoConsolaMataArbol(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("solo Linux")
	}
	m, st, dir := termTestManager(t)
	a := &app{cfg: config{DataDir: dir}, store: st, term: m}
	// El comando lanza un hijo en su propio grupo (control de
	// trabajos) y espera: cerrar la consola debe matar a ambos.
	s, err := a.createShortcut(shortcut{Name: "Arbol", Cwd: dir,
		Command: "sh -c 'echo $$ > hijo.pid; exec sleep 300'"})
	if err != nil {
		t.Fatal(err)
	}
	sessID, err := a.runShortcutConsole(s)
	if err != nil {
		t.Fatal(err)
	}
	sess := m.get(sessID)
	pidFile := dir + "/hijo.pid"
	var hijo int
	for i := 0; i < 50 && hijo == 0; i++ {
		if data, err := os.ReadFile(pidFile); err == nil {
			hijo, _ = strconv.Atoi(strings.TrimSpace(string(data)))
		}
		if hijo == 0 {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if hijo == 0 || !pidAlive(hijo) {
		t.Fatalf("hijo no arranco: %d", hijo)
	}
	m.killSession(sess)
	for i := 0; i < 50 && pidAlive(hijo); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	if pidAlive(hijo) {
		t.Fatalf("el hijo %d sigue vivo tras cerrar la consola del atajo", hijo)
	}
}
