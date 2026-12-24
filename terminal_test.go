package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReplayOffsets(t *testing.T) {
	s := &termSession{buffer: []byte("0123456789"), total: 100}
	data, start, total, truncado := s.replayLocked(-1)
	if string(data) != "0123456789" || start != 90 || total != 100 || truncado {
		t.Fatalf("replay completo: %q %d %d %v", data, start, total, truncado)
	}
	data, start, _, truncado = s.replayLocked(95)
	if string(data) != "56789" || start != 95 || truncado {
		t.Fatalf("replay desde offset: %q %d %v", data, start, truncado)
	}
	data, start, _, truncado = s.replayLocked(50)
	if string(data) != "0123456789" || start != 90 || !truncado {
		t.Fatalf("replay truncado: %q %d %v", data, start, truncado)
	}
	data, _, _, _ = s.replayLocked(100)
	if len(data) != 0 {
		t.Fatalf("replay al dia: %q", data)
	}
}

// termTestManager crea un gestor con SQLite y datos desechables,
// como una instancia real pero en t.TempDir.
func termTestManager(t *testing.T) (*termManager, *store, string) {
	t.Helper()
	dir := t.TempDir()
	st, err := openStore(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := newTermManager(st, dir, dir, "", 7)
	return m, st, dir
}

func termPost(t *testing.T, h http.HandlerFunc, path, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func waitBuffer(t *testing.T, s *termSession, want string) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := string(s.buffer)
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Fatalf("buffer sin %q: %q", want, string(s.buffer))
}

func sendInput(t *testing.T, m *termManager, id string, seq int64, data string) *httptest.ResponseRecorder {
	t.Helper()
	body, _ := json.Marshal(map[string]any{
		"cliente": "prueba", "seq": seq,
		"data": base64.StdEncoding.EncodeToString([]byte(data)),
	})
	return termPost(t, m.input, "/terminal/sesiones/"+id+"/entrada", id, string(body))
}

// La sesion sobrevive a la desconexion: misma shell, variable y cwd,
// y la entrada reenviada con la misma secuencia no se duplica.
// Reenganchar con el mismo id no crea otra sesion ni otro proceso.
func TestTerminalResumeYDedupe(t *testing.T) {
	m, _, _ := termTestManager(t)
	rec := termPost(t, m.createOrResume, "/terminal/sesiones", "", `{"cols":80,"rows":24}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("crear: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		ID      string `json:"id"`
		Resumed bool   `json:"resumed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("crear json: %v %s", err, rec.Body)
	}
	s := m.get(created.ID)
	if s == nil {
		t.Fatal("sesion no registrada")
	}
	defer m.killSession(s)
	pid := s.info().PID
	if pid <= 0 {
		t.Fatal("sin pid de shell")
	}

	if rec := sendInput(t, m, created.ID, 1, "export MARCA=sobrevive; cd /tmp\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d %s", rec.Code, rec.Body)
	}
	waitBuffer(t, s, "MARCA=sobrevive")

	rec = sendInput(t, m, created.ID, 1, "echo DUPLICADO\n")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicado") {
		t.Fatalf("duplicado: %d %s", rec.Code, rec.Body)
	}
	// Reanudar dos veces con el mismo id: misma sesion, mismo pid.
	for i := 0; i < 2; i++ {
		rec = termPost(t, m.createOrResume, "/terminal/sesiones", "",
			`{"id":"`+created.ID+`","cols":100,"rows":30}`)
		var resumed struct {
			ID      string `json:"id"`
			Resumed bool   `json:"resumed"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resumed); err != nil ||
			!resumed.Resumed || resumed.ID != created.ID {
			t.Fatalf("reanudar: %v %s", err, rec.Body)
		}
	}
	if len(m.list()) != 1 || s.info().PID != pid {
		t.Fatalf("reenganche duplico: sesiones=%d pid=%d (antes %d)",
			len(m.list()), s.info().PID, pid)
	}
	if rec := sendInput(t, m, created.ID, 2, "echo \"valor=$MARCA dir=$PWD\"\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada 2: %d", rec.Code)
	}
	waitBuffer(t, s, "valor=sobrevive dir=/tmp")
	s.mu.Lock()
	buf := string(s.buffer)
	s.mu.Unlock()
	if strings.Contains(buf, "\r\nDUPLICADO") {
		t.Fatalf("la entrada duplicada se ejecuto: %q", buf)
	}
}

// Pestanas persistentes: nombre, orden, scrollback y la misma shell
// sobreviven a reiniciar el proceso principal (el ayudante sigue).
func TestPestanasSobrevivenReinicio(t *testing.T) {
	m, st, dir := termTestManager(t)
	una, err := m.create("trabajo", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	dos, err := m.create("", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if rec := sendInput(t, m, una.id, 1, "export MARCA=persistente; echo listo-$MARCA\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d", rec.Code)
	}
	waitBuffer(t, una, "listo-persistente")
	// Renombrar y reordenar quedan en SQLite.
	rec := termPost(t, m.rename, "/terminal/sesiones/"+dos.id+"/renombrar", dos.id,
		`{"nombre":"segunda"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("renombrar: %d %s", rec.Code, rec.Body)
	}
	req := httptest.NewRequest("POST", "/terminal/sesiones/orden",
		strings.NewReader(`{"orden":["`+dos.id+`","`+una.id+`"]}`))
	rec2 := httptest.NewRecorder()
	m.reorder(rec2, req)
	if rec2.Code != http.StatusOK {
		t.Fatalf("orden: %d", rec2.Code)
	}
	pidUna := una.info().PID
	m.persist(una)
	m.persist(dos)

	// Reinicio del principal: suelta enlaces, las shells siguen.
	m.shutdown()
	m2 := newTermManager(st, dir, dir, "", 7)
	defer func() {
		for _, s := range m2.list() {
			m2.killSession(s)
		}
	}()
	lista := m2.list()
	if len(lista) != 2 {
		t.Fatalf("pestanas tras reinicio: %d", len(lista))
	}
	if lista[0].id != dos.id || lista[0].info().Nombre != "segunda" ||
		lista[1].id != una.id || lista[1].info().Nombre != "trabajo" {
		t.Fatalf("orden/nombres tras reinicio: %+v / %+v",
			lista[0].info(), lista[1].info())
	}
	s := m2.get(una.id)
	if s.info().Estado != termViva || s.info().PID != pidUna {
		t.Fatalf("la shell no sobrevivio: estado=%s pid=%d (antes %d)",
			s.info().Estado, s.info().PID, pidUna)
	}
	waitBuffer(t, s, "listo-persistente")
	if rec := sendInput(t, m2, una.id, 2, "echo sigue-$MARCA\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada tras reinicio: %d", rec.Code)
	}
	waitBuffer(t, s, "sigue-persistente")
}

// Apagon: el ayudante muere, la pestana queda restaurada con su
// historial y al abrirla arranca shell nueva en el mismo cwd con
// aviso claro.
func TestRestauracionTrasApagon(t *testing.T) {
	m, st, dir := termTestManager(t)
	s, err := m.create("apagon", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if rec := sendInput(t, m, s.id, 1, "cd /tmp; echo historial-antes-del-apagon\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d", rec.Code)
	}
	waitBuffer(t, s, "historial-antes-del-apagon")
	// El cwd se detecta por el estado del ayudante (tick de 1 s).
	deadline := time.Now().Add(10 * time.Second)
	for s.info().CWD != "/tmp" && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if s.info().CWD != "/tmp" {
		t.Fatalf("cwd no detectado: %q", s.info().CWD)
	}
	m.persist(s)

	// Apagon simulado: muere el ayudante sin borrar la sesion.
	s.mu.Lock()
	link := s.link
	s.mu.Unlock()
	_ = link.send('K', nil)
	link.close()
	m.shutdown()
	time.Sleep(300 * time.Millisecond)

	m2 := newTermManager(st, dir, dir, "", 7)
	s2 := m2.get(s.id)
	if s2 == nil {
		t.Fatal("la pestana no se restauro")
	}
	defer m2.killSession(s2)
	if s2.info().Estado != termRestaurada {
		t.Fatalf("estado tras apagon: %s", s2.info().Estado)
	}
	waitBuffer(t, s2, "historial-antes-del-apagon")
	if err := m2.ensureLive(s2, 80, 24); err != nil {
		t.Fatal(err)
	}
	if s2.info().Estado != termViva {
		t.Fatalf("estado al abrir restaurada: %s", s2.info().Estado)
	}
	waitBuffer(t, s2, "sesion restaurada")
	if rec := sendInput(t, m2, s2.id, 2, "echo dir=$PWD\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d", rec.Code)
	}
	waitBuffer(t, s2, "dir=/tmp")
}

// Expiracion: sin cliente ni actividad pasado el TTL, la sesion se
// mata y se borra de SQLite.
func TestExpiracionSesiones(t *testing.T) {
	m, st, _ := termTestManager(t)
	s, err := m.create("vieja", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	m.ttl = 100 * time.Millisecond
	s.mu.Lock()
	s.lastClient = time.Now().Add(-time.Hour)
	s.lastActivity = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	deadline := time.Now().Add(10 * time.Second)
	for m.get(s.id) != nil && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if m.get(s.id) != nil {
		t.Fatal("la sesion expirada sigue viva")
	}
	var n int
	if err := st.db.QueryRow(`SELECT COUNT(*) FROM term_sessions WHERE id=?`, s.id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("fila no borrada: n=%d err=%v", n, err)
	}
}

// Regresion: el cliente no debe adelantar el offset a h.total al
// recibir el hola, porque el replay llega despues y el manejador de
// data lo descartaria como duplicado. Y las pestanas no deben vivir
// en sessionStorage (fantasmas al recargar): manda el servidor.
// El replay historico no debe reenviar consultas a la terminal:
// xterm las responderia otra vez y la respuesta entraria como
// tecleo (el "]11;rgb:..." en el input al recargar con un CLI
// agentico). Colores, titulo, modos y texto se conservan.
func TestReplaySinConsultas(t *testing.T) {
	casos := []struct{ nombre, in, want string }{
		{"osc11 bel", "a\x1b]11;?\x07b", "ab"},
		{"osc11 st", "a\x1b]11;?\x1b\\b", "ab"},
		{"osc10", "\x1b]10;?\x07x", "x"},
		{"osc4 paleta", "\x1b]4;1;?\x07x", "x"},
		{"osc52", "\x1b]52;c;?\x07x", "x"},
		{"osc11 fijar color", "\x1b]11;rgb:14/12/18\x07x", "\x1b]11;rgb:14/12/18\x07x"},
		{"osc titulo", "\x1b]0;hola\x07x", "\x1b]0;hola\x07x"},
		{"osc hipervinculo", "\x1b]8;;https://e.example/?a=b\x1b\\x\x1b]8;;\x1b\\", "\x1b]8;;https://e.example/?a=b\x1b\\x\x1b]8;;\x1b\\"},
		{"da1", "\x1b[cx", "x"},
		{"da2", "\x1b[>cx", "x"},
		{"dsr cursor", "\x1b[6nx", "x"},
		{"color scheme", "\x1b[?996nx", "x"},
		{"decrqm", "\x1b[?2026$px", "x"},
		{"kitty query", "\x1b[?ux", "x"},
		{"kitty push", "\x1b[>1ux", "\x1b[>1ux"},
		{"xtversion", "\x1b[>qx", "x"},
		{"xtwinops reporte", "\x1b[18tx", "x"},
		{"xtwinops titulo pila", "\x1b[22;0tx", "\x1b[22;0tx"},
		{"decrqss", "\x1bP$q\"px\x1b\\y", "y"},
		{"xtgettcap", "\x1bP+q544e\x1b\\y", "y"},
		{"sixel", "\x1bPq#0;2;0;0;0\x1b\\y", "\x1bPq#0;2;0;0;0\x1b\\y"},
		{"apc graphics query", "\x1b_Ga=q,i=1\x1b\\y", "y"},
		{"apc graphics imagen", "\x1b_Ga=T,i=1;AAAA\x1b\\y", "\x1b_Ga=T,i=1;AAAA\x1b\\y"},
		{"apc imagen con a=q en base64", "\x1b_Ga=T,i=1;xxa=qyy\x1b\\y", "\x1b_Ga=T,i=1;xxa=qyy\x1b\\y"},
		{"decid", "\x1bZx", "x"},
		{"enq", "a\x05b", "ab"},
		{"alt screen y paste", "\x1b[?1049h\x1b[?2004hx", "\x1b[?1049h\x1b[?2004hx"},
		{"color sgr", "\x1b[38;2;1;2;3mx", "\x1b[38;2;1;2;3mx"},
		{"cursor estilo", "\x1b[5 qx", "\x1b[5 qx"},
		{"charset", "\x1b(Bx", "\x1b(Bx"},
		{"osc incompleta al final", "a\x1b]11;?", "a\x1b]11;?"},
		{"csi incompleta al final", "a\x1b[?2026$", "a\x1b[?2026$"},
		{"texto utf8", "hola \xc3\xb1 \xe2\x94\x80", "hola \xc3\xb1 \xe2\x94\x80"},
		{"sin escapes", "hola", "hola"},
	}
	for _, c := range casos {
		if got := string(sinConsultasReplay([]byte(c.in))); got != c.want {
			t.Errorf("%s: %q, quiero %q", c.nombre, got, c.want)
		}
	}
}

// Repro del bug: un programa emite OSC 11 y DA; al recargar (flujo
// sin desde, replay historico) esas consultas no deben volver, o
// xterm responde y la respuesta se teclea en el programa.
func TestReplayHistoricoNoReenviaConsultas(t *testing.T) {
	m, _, _ := termTestManager(t)
	s, err := m.create("", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer m.killSession(s)
	if rec := sendInput(t, m, s.id, 1,
		"printf '\\033]11;?\\007\\033[cMARCA-OSC\\n'\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d", rec.Code)
	}
	waitBuffer(t, s, "MARCA-OSC")
	s.mu.Lock()
	enBuffer := string(s.buffer)
	s.mu.Unlock()
	if !strings.Contains(enBuffer, "\x1b]11;?\x07") {
		t.Fatalf("el programa no emitio la consulta OSC 11: %q", enBuffer)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // el replay se manda igual; luego el flujo se cierra
	req := httptest.NewRequest("GET", "/terminal/sesiones/"+s.id+"/flujo", nil)
	req = req.WithContext(ctx)
	req.SetPathValue("id", s.id)
	rec := httptest.NewRecorder()
	m.stream(rec, req)
	var replay []byte
	for _, linea := range strings.Split(rec.Body.String(), "\n") {
		if strings.HasPrefix(linea, "data: ") && len(linea) > 100 {
			if b, err := base64.StdEncoding.DecodeString(linea[6:]); err == nil {
				replay = append(replay, b...)
			}
		}
	}
	if !strings.Contains(string(replay), "MARCA-OSC") {
		t.Fatalf("replay sin la salida del programa: %q", replay)
	}
	if strings.Contains(string(replay), "\x1b]11;?") ||
		strings.Contains(string(replay), "\x1b[c") {
		t.Fatalf("el replay historico reenvia consultas: %q", replay)
	}
}

func TestTerminalJS(t *testing.T) {
	if bytes.Contains(terminalJS, []byte("offset = h.total")) {
		t.Fatal("terminal.js adelanta el offset a h.total y descarta el replay")
	}
	if !bytes.Contains(terminalJS, []byte("tab.offset = h.desde")) {
		t.Fatal("terminal.js no deja el offset en el inicio del replay")
	}
	if bytes.Contains(terminalJS, []byte("sessionStorage")) {
		t.Fatal("terminal.js usa sessionStorage: las pestanas deben venir del servidor")
	}
	for _, atajo := range []string{"Ctrl+Shift+T", "Ctrl+Tab", "Alt+1..9", "F2"} {
		if !bytes.Contains(terminalJS, []byte(atajo)) {
			t.Fatalf("terminal.js no documenta el atajo %s", atajo)
		}
	}
	// Grupo tipo Windows 11: la pestana dividida muestra ambos
	// nombres con icono, la X de un panel quita el grupo sin cerrar
	// y la X del grupo confirma nombrando ambas antes de matarlas.
	for _, marca := range []string{
		"join(' | ')", "term-tab-grupo-icono", "Quitar grupo",
		"Cerrar grupo", "Cerrar ambas", "Renombrar panel",
		"grupo ? 'Cerrar grupo'", "term-quitar-grupo",
		"Quitar grupo (las terminales quedan como pestañas)",
		"closest('.term-panel-x",
	} {
		if !bytes.Contains(terminalJS, []byte(marca)) {
			t.Fatalf("terminal.js no implementa el grupo: falta %q", marca)
		}
	}
	if bytes.Contains(terminalJS, []byte("Devolver a pestana")) {
		t.Fatal("terminal.js sigue llamando devolver a quitar el grupo")
	}
	if !bytes.Contains(appCSS, []byte(".term-tab.grupo")) {
		t.Fatal("app.css no da ancho extra a la pestana grupo")
	}
	// La X del panel siempre visible, nunca solo al pasar la mano:
	// oculta en reposo no se encuentra y parecia que no hacia nada.
	if bytes.Contains(appCSS, []byte(".term-pane:hover .term-panel-x")) {
		t.Fatal("app.css esconde la X del panel hasta el hover")
	}
}

// Dividir una pestana crea el segundo panel en el mismo grupo, la
// proporcion se guarda, todo sobrevive a un reinicio del gestor y
// cerrar un panel deja el otro como pestana simple.
func TestDivisionPaneles(t *testing.T) {
	m, st, dir := termTestManager(t)
	s, err := m.create("Principal", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	rec := termPost(t, m.dividir, "/terminal/sesiones/x/dividir", s.id,
		`{"direccion":"v","cols":40,"rows":24}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("dividir: %d %s", rec.Code, rec.Body)
	}
	var info termInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.Grupo != s.id || info.Panel != 1 || info.Division != "v" {
		t.Fatalf("panel nuevo mal agrupado: %+v", info)
	}
	if info.Nombre == "" || info.Nombre == "Principal" {
		t.Fatalf("panel nuevo sin nombre propio: %+v", info)
	}
	// Dividir otra vez solo cambia la direccion, sin sesion nueva.
	rec = termPost(t, m.dividir, "/terminal/sesiones/x/dividir", s.id,
		`{"direccion":"h","cols":80,"rows":12}`)
	if rec.Code != http.StatusOK || len(m.list()) != 2 {
		t.Fatalf("redividir debe reutilizar: %d sesiones=%d", rec.Code, len(m.list()))
	}
	rec = termPost(t, m.division, "/terminal/sesiones/x/division", s.id, `{"ratio":0.3}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("division ratio: %d", rec.Code)
	}
	rec = termPost(t, m.division, "/terminal/sesiones/x/division", s.id, `{"ratio":0.99}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("ratio fuera de rango debe fallar: %d", rec.Code)
	}
	// Reinicio del gestor: division y proporcion intactas.
	m.shutdown()
	m2 := newTermManager(st, dir, dir, "", 7)
	if len(m2.list()) != 2 {
		t.Fatalf("tras reinicio sesiones=%d", len(m2.list()))
	}
	for _, o := range m2.list() {
		inf := o.info()
		if inf.Grupo != s.id || inf.Division != "h" || inf.Ratio != 0.3 {
			t.Fatalf("division no sobrevivio: %+v", inf)
		}
	}
	// Desdividir devuelve el panel como pestana propia, justo
	// despues, sin matar su shell (mismo pid).
	pidPanel := m2.get(info.ID).info().PID
	rec = termPost(t, m2.desdividir, "/terminal/sesiones/x/desdividir", info.ID, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("desdividir: %d %s", rec.Code, rec.Body)
	}
	var devuelta termInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &devuelta); err != nil {
		t.Fatal(err)
	}
	if devuelta.Grupo != devuelta.ID || devuelta.Panel != 0 ||
		devuelta.Division != "" || devuelta.Orden != 1 ||
		devuelta.PID != pidPanel || devuelta.Nombre != info.Nombre {
		t.Fatalf("panel devuelto mal: %+v (pid antes %d)", devuelta, pidPanel)
	}
	if len(m2.list()) != 2 {
		t.Fatalf("desdividir mato una sesion: quedan %d", len(m2.list()))
	}
	hermano := m2.get(s.id).info()
	if hermano.Grupo != hermano.ID || hermano.Panel != 0 ||
		hermano.Division != "" || hermano.Orden != 0 {
		t.Fatalf("hermano no quedo simple: %+v", hermano)
	}
	// Desdividir una pestana simple es no-op.
	rec = termPost(t, m2.desdividir, "/terminal/sesiones/x/desdividir", info.ID, `{}`)
	if rec.Code != http.StatusOK || len(m2.list()) != 2 {
		t.Fatalf("desdividir simple: %d sesiones=%d", rec.Code, len(m2.list()))
	}
	// Cerrar permanente un panel deja el otro simple a todo el espacio.
	m2.killSession(m2.get(info.ID))
	restantes := m2.list()
	if len(restantes) != 1 {
		t.Fatalf("quedan %d sesiones", len(restantes))
	}
	inf := restantes[0].info()
	if inf.Grupo != inf.ID || inf.Panel != 0 || inf.Division != "" {
		t.Fatalf("superviviente no quedo simple: %+v", inf)
	}
	m2.shutdown()
}

// Dividir con una sesion existente: pasa a ser el panel 1 sin
// crear otra ni matar su shell; desdividir la devuelve a pestana.
// Una sesion ya dividida no es elegible como segundo panel.
func TestDividirConExistente(t *testing.T) {
	m, _, _ := termTestManager(t)
	una, err := m.create("Una", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	dos, err := m.create("Dos", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	tres, err := m.create("Tres", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	defer m.shutdown()
	pidDos := dos.info().PID
	body := `{"direccion":"v","cols":40,"rows":24,"sesion_id":"` + dos.id + `"}`
	rec := termPost(t, m.dividir, "/terminal/sesiones/x/dividir", una.id, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("dividir con existente: %d %s", rec.Code, rec.Body)
	}
	var info termInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &info); err != nil {
		t.Fatal(err)
	}
	if info.ID != dos.id || info.Grupo != una.id || info.Panel != 1 ||
		info.Division != "v" || info.PID != pidDos || info.Nombre != "Dos" {
		t.Fatalf("existente mal agrupada: %+v (pid antes %d)", info, pidDos)
	}
	if len(m.list()) != 3 {
		t.Fatalf("dividir con existente creo otra sesion: %d", len(m.list()))
	}
	if got := una.info(); got.Division != "v" || got.Grupo != una.id {
		t.Fatalf("panel 0 sin division: %+v", got)
	}
	// Ya dividida: otra existente no entra; la misma solo cambia direccion.
	body = `{"direccion":"h","sesion_id":"` + tres.id + `"}`
	rec = termPost(t, m.dividir, "/terminal/sesiones/x/dividir", una.id, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("dividir ya dividida con otra: %d %s", rec.Code, rec.Body)
	}
	// Una sesion dividida no es elegible para otra pestana.
	body = `{"direccion":"v","sesion_id":"` + dos.id + `"}`
	rec = termPost(t, m.dividir, "/terminal/sesiones/x/dividir", tres.id, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("elegir sesion dividida: %d %s", rec.Code, rec.Body)
	}
	// Inexistente y ella misma tampoco.
	rec = termPost(t, m.dividir, "/terminal/sesiones/x/dividir", tres.id,
		`{"direccion":"v","sesion_id":"noexiste"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("elegir inexistente: %d", rec.Code)
	}
	body = `{"direccion":"v","sesion_id":"` + tres.id + `"}`
	rec = termPost(t, m.dividir, "/terminal/sesiones/x/dividir", tres.id, body)
	if rec.Code != http.StatusConflict {
		t.Fatalf("elegirse a si misma: %d", rec.Code)
	}
	// Desdividir la devuelve a pestana, mismo pid, y Tres queda despues.
	rec = termPost(t, m.desdividir, "/terminal/sesiones/x/desdividir", dos.id, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("desdividir: %d %s", rec.Code, rec.Body)
	}
	if got := dos.info(); got.Grupo != got.ID || got.Panel != 0 ||
		got.Division != "" || got.PID != pidDos || got.Orden != 1 {
		t.Fatalf("devuelta mal: %+v (pid antes %d)", got, pidDos)
	}
	if got := tres.info(); got.Orden != 2 || got.Division != "" {
		t.Fatalf("tercera pestana desplazada: %+v", got)
	}
}

// Nombres unicos: crear, dividir y renombrar nunca duplican, y los
// duplicados viejos en SQLite se renombran al cargar.
func TestNombresUnicos(t *testing.T) {
	m, st, dir := termTestManager(t)
	una, err := m.create("", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	dos, err := m.create("", 80, 24)
	if err != nil {
		t.Fatal(err)
	}
	if una.info().Nombre != "Terminal 1" || dos.info().Nombre != "Terminal 2" {
		t.Fatalf("nombres al crear: %q %q", una.info().Nombre, dos.info().Nombre)
	}
	rec := termPost(t, m.dividir, "/terminal/sesiones/x/dividir", una.id,
		`{"direccion":"v","cols":40,"rows":24}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("dividir: %d %s", rec.Code, rec.Body)
	}
	var panel termInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &panel); err != nil {
		t.Fatal(err)
	}
	if panel.Nombre != "Terminal 3" {
		t.Fatalf("nombre del panel dividido: %q", panel.Nombre)
	}
	// Renombrar a un nombre ocupado lo deja unico, no duplicado.
	rec = termPost(t, m.rename, "/terminal/sesiones/x/renombrar", dos.id,
		`{"nombre":"Terminal 1"}`)
	var renombrada termInfo
	if err := json.Unmarshal(rec.Body.Bytes(), &renombrada); err != nil {
		t.Fatal(err)
	}
	if renombrada.Nombre == "Terminal 1" || renombrada.Nombre == panel.Nombre {
		t.Fatalf("renombrar duplico: %q", renombrada.Nombre)
	}
	// Duplicado viejo en la base: al cargar se renombra solo.
	dos.mu.Lock()
	dos.nombre = una.info().Nombre
	dos.dirty = true
	dos.mu.Unlock()
	m.persist(dos)
	m.shutdown()
	m2 := newTermManager(st, dir, dir, "", 7)
	defer func() {
		for _, s := range m2.list() {
			m2.killSession(s)
		}
	}()
	// Desdividir el panel 0: las pestanas quedan en orden visual
	// (panel 0 primero) y ninguna sesion muere.
	rec = termPost(t, m2.desdividir, "/terminal/sesiones/x/desdividir", una.id, `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("desdividir panel 0: %d %s", rec.Code, rec.Body)
	}
	if got := m2.get(una.id).info(); got.Orden != 0 || got.Grupo != got.ID {
		t.Fatalf("panel 0 devuelto: %+v", got)
	}
	if got := m2.get(panel.ID).info(); got.Orden != 1 || got.Grupo != got.ID {
		t.Fatalf("hermano tras desdividir panel 0: %+v", got)
	}
	if got := m2.get(dos.id).info(); got.Orden != 2 {
		t.Fatalf("tercera pestana desplazada: %+v", got)
	}
	vistos := map[string]bool{}
	for _, s := range m2.list() {
		n := s.info().Nombre
		if n == "" || vistos[n] {
			t.Fatalf("nombre duplicado tras cargar: %q en %v", n, vistos)
		}
		vistos[n] = true
	}
	if len(vistos) != 3 {
		t.Fatalf("sesiones tras cargar: %d", len(vistos))
	}
}
