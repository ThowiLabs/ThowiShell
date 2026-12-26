package rooms

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/thowishell/modules/api"
	_ "modernc.org/sqlite"
)

// coreFalso implementa api.Core + api.ConnectionLabeler con BD
// temporal. La etiqueta privada de client-editor es nombre/nota que
// nunca deben salir por MCP y si verse en el panel.
type coreFalso struct{ db *sql.DB }

func (c *coreFalso) DB() *sql.DB     { return c.db }
func (c *coreFalso) DataDir() string { return "" }
func (c *coreFalso) ClientIP(r *http.Request) string {
	return "127.0.0.1"
}
func (c *coreFalso) PublicBase(r *http.Request) string { return "http://" + r.Host }
func (c *coreFalso) EnsurePublicBase(name string) (string, error) {
	return "https://ejemplo.test", nil
}
func (c *coreFalso) Secret(name string) (string, error) { return "", fmt.Errorf("no") }
func (c *coreFalso) SaveSecret(name, description, note, value string) error {
	return nil
}
func (c *coreFalso) DeleteSecret(name string) bool { return true }
func (c *coreFalso) GuardianAlerts() []string      { return nil }
func (c *coreFalso) StartProcess(name, command, cwd string) (int64, int, error) {
	return 0, 0, fmt.Errorf("no")
}
func (c *coreFalso) StopProcess(id int64, force bool) error { return nil }
func (c *coreFalso) CSRFToken(r *http.Request) string       { return "csrf" }
func (c *coreFalso) RenderPage(w http.ResponseWriter, r *http.Request, title, body string) {
	_, _ = w.Write([]byte(body))
}
func (c *coreFalso) Modal(id, title string, open bool, body string) string {
	abierto := ""
	if open {
		abierto = " data-modal-open"
	}
	return `<div id="` + id + `"` + abierto + `>` + body + `</div>`
}
func (c *coreFalso) ConfirmButton(action, title, text, label, icon, class string) string {
	return `<button data-confirm-action="` + action + `" data-confirm-label="` + label + `">` + label + `</button>`
}
func (c *coreFalso) Logf(format string, args ...any) {}
func (c *coreFalso) ConnectionLabel(clientID string) (string, string, bool) {
	if clientID == "client-editor" {
		return "Conexion Privada Editor", "nota-secreta-editor", true
	}
	return "", "", false
}

func nuevoModulo(t *testing.T) *module {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "rooms.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	m := &module{}
	if err := m.Start(context.Background(), &coreFalso{db: db}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	return m
}

func call(t *testing.T, m *module, clientID, tool, args string) (map[string]any, bool, string) {
	t.Helper()
	for _, tl := range m.Tools() {
		if tl.Name == tool {
			out, isErr := tl.CallWithContext(api.CallContext{ClientID: clientID}, json.RawMessage(args))
			var decoded map[string]any
			if err := json.Unmarshal([]byte(out), &decoded); err != nil {
				t.Fatalf("%s no devolvio JSON: %s", tool, out)
			}
			return decoded, isErr, out
		}
	}
	t.Fatalf("herramienta %s no existe", tool)
	return nil, false, ""
}

func crearSala(t *testing.T, m *module, name string) room {
	t.Helper()
	rm, err := m.createRoom(name, "Proyecto de prueba", "/workdir/prueba")
	if err != nil {
		t.Fatal(err)
	}
	return rm
}

func TestExactamenteSieteHerramientas(t *testing.T) {
	m := nuevoModulo(t)
	tools := m.Tools()
	want := []string{"room_help", "room_join", "room_sync", "room_post", "room_clear", "room_memory_get", "room_memory_set"}
	if len(tools) != len(want) {
		t.Fatalf("herramientas: %d, quiero %d", len(tools), len(want))
	}
	for i, tl := range tools {
		if tl.Name != want[i] || !tl.ExactName || tl.CallWithContext == nil {
			t.Fatalf("herramienta %d: %+v", i, tl.Name)
		}
	}
	if m.Manifest().ID != "rooms" || m.Page() != "/modules/rooms" {
		t.Fatalf("manifest/pagina: %+v %s", m.Manifest(), m.Page())
	}
}

func TestJoinSyncCursorYNoFiltrarConexion(t *testing.T) {
	m := nuevoModulo(t)
	crearSala(t, m, "proyecto")

	// Sala inexistente: error que lista las salas, y no la crea.
	out, isErr, _ := call(t, m, "client-editor", "room_join", `{"room":"nope","name":"editor"}`)
	if !isErr || !strings.Contains(out["error"].(string), "proyecto") {
		t.Fatalf("join a sala inexistente: %v", out)
	}
	if rooms, _ := m.listRooms(); len(rooms) != 1 {
		t.Fatalf("join creo una sala: %v", rooms)
	}

	join, isErr, raw := call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	if isErr {
		t.Fatalf("join editor: %s", raw)
	}
	if !strings.Contains(join["protocol"].(string), "from_user") ||
		!strings.Contains(join["protocol"].(string), "tarea/") {
		t.Fatalf("protocolo incompleto: %v", join["protocol"])
	}
	// Ni nombre ni nota privados de la conexion salen por MCP.
	if strings.Contains(raw, "Conexion Privada") || strings.Contains(raw, "nota-secreta") {
		t.Fatalf("join filtro la etiqueta privada: %s", raw)
	}
	if !strings.Contains(raw, "client-editor") {
		t.Fatalf("join sin client_id: %s", raw)
	}
	cursor := int64(join["cursor"].(float64))

	// Otro agente publica; el editor lo ve en sync tras su cursor.
	call(t, m, "client-inv", "room_join", `{"room":"proyecto","name":"investigador"}`)
	post, isErr, raw := call(t, m, "client-inv", "room_post",
		`{"room":"proyecto","name":"investigador","text":"hallazgo uno"}`)
	if isErr {
		t.Fatalf("post investigador: %s", raw)
	}
	msgSeq := int64(post["message"].(map[string]any)["seq"].(float64))

	syncOut, isErr, raw := call(t, m, "client-editor", "room_sync",
		fmt.Sprintf(`{"room":"proyecto","name":"editor","after":%d}`, cursor))
	if isErr || len(syncOut["events"].([]any)) != 1 {
		t.Fatalf("sync editor: %s", raw)
	}
	if int64(syncOut["cursor"].(float64)) != msgSeq || syncOut["more"] != false {
		t.Fatalf("cursor sync: %v", syncOut)
	}
	if strings.Contains(raw, "Conexion Privada") || strings.Contains(raw, "nota-secreta") {
		t.Fatalf("sync filtro la etiqueta privada: %s", raw)
	}

	// Lo propio se omite y el cursor salta sobre ello.
	call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"respuesta mia"}`)
	syncOut, _, raw = call(t, m, "client-editor", "room_sync",
		fmt.Sprintf(`{"room":"proyecto","name":"editor","after":%d}`, msgSeq))
	if len(syncOut["events"].([]any)) != 0 {
		t.Fatalf("sync devolvio lo propio: %s", raw)
	}
	ownCursor := int64(syncOut["cursor"].(float64))
	if ownCursor <= msgSeq {
		t.Fatalf("cursor no salto lo propio: %d <= %d", ownCursor, msgSeq)
	}

	// Visto: sync marca leido hasta el cursor entregado (incluido
	// lo propio que salto), sin esperar otro after.
	parts, _ := m.participants(1)
	for _, p := range parts {
		if p.Name == "editor" && p.LastReadSeq != ownCursor {
			t.Fatalf("last_read editor=%d, quiero %d (visto al entregar sync)", p.LastReadSeq, ownCursor)
		}
	}
	syncOut, _, _ = call(t, m, "client-editor", "room_sync",
		`{"room":"proyecto","name":"editor"}`)
	if len(syncOut["events"].([]any)) != 0 {
		t.Fatalf("sync sin after repitio eventos: %v", syncOut)
	}
}

func TestSyncMoreYEsperaLarga(t *testing.T) {
	m := nuevoModulo(t)
	crearSala(t, m, "proyecto")
	call(t, m, "client-a", "room_join", `{"room":"proyecto","name":"a"}`)
	for i := 0; i < 35; i++ {
		_, isErr, raw := call(t, m, "client-b", "room_post",
			fmt.Sprintf(`{"room":"proyecto","name":"b","text":"mensaje %d"}`, i))
		if isErr {
			t.Fatalf("post %d: %s", i, raw)
		}
	}
	out, _, _ := call(t, m, "client-a", "room_sync",
		`{"room":"proyecto","name":"a","after":0}`)
	if len(out["events"].([]any)) != 30 || out["more"] != true {
		t.Fatalf("sync more: eventos=%d more=%v", len(out["events"].([]any)), out["more"])
	}
	cursor := int64(out["cursor"].(float64))
	out, _, _ = call(t, m, "client-a", "room_sync",
		fmt.Sprintf(`{"room":"proyecto","name":"a","after":%d}`, cursor))
	if len(out["events"].([]any)) != 5 || out["more"] != false {
		t.Fatalf("sync resto: eventos=%d more=%v", len(out["events"].([]any)), out["more"])
	}
	// Espera larga: despierta cuando llega un mensaje.
	cursor = int64(out["cursor"].(float64))
	go func() {
		time.Sleep(300 * time.Millisecond)
		_, _, _ = call(t, m, "client-b", "room_post",
			`{"room":"proyecto","name":"b","text":"despierta"}`)
	}()
	start := time.Now()
	out, _, _ = call(t, m, "client-a", "room_sync",
		fmt.Sprintf(`{"room":"proyecto","name":"a","after":%d,"wait_seconds":10}`, cursor))
	if len(out["events"].([]any)) != 1 || time.Since(start) > 5*time.Second {
		t.Fatalf("espera larga: %v en %v", out, time.Since(start))
	}
}

func TestPreguntaPendienteEIdempotente(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	call(t, m, "client-inv", "room_join", `{"room":"proyecto","name":"investigador"}`)

	// Pregunta sin destinatario: error.
	_, isErr, _ := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿que motor?","question":true}`)
	if !isErr {
		t.Fatal("pregunta sin to aceptada")
	}
	// Destinatario que no es participante: error.
	_, isErr, _ = call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿que motor?","question":true,"to":"fantasma"}`)
	if !isErr {
		t.Fatal("pregunta a fantasma aceptada")
	}
	post, isErr, raw := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿que motor usamos?","question":true,"to":"investigador"}`)
	if isErr {
		t.Fatalf("pregunta: %s", raw)
	}
	qID := int64(post["message"].(map[string]any)["id"].(float64))
	if post["message"].(map[string]any)["pending"] != true {
		t.Fatalf("pregunta no pendiente: %s", raw)
	}
	// Idempotente: identico en 60s no duplica.
	dup, _, _ := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿que motor usamos?","question":true,"to":"investigador"}`)
	if dup["duplicate"] != true || int64(dup["message"].(map[string]any)["id"].(float64)) != qID {
		t.Fatalf("duplicado no idempotente: %v", dup)
	}
	// Join del destinatario la ve pendiente para el.
	join, _, _ := call(t, m, "client-inv", "room_join", `{"room":"proyecto","name":"investigador"}`)
	if len(join["pending_for_you"].([]any)) != 1 {
		t.Fatalf("pending_for_you: %v", join["pending_for_you"])
	}
	// Respuesta de un tercero no resuelve; la del destinatario si.
	otro, _, _ := call(t, m, "client-editor", "room_post",
		fmt.Sprintf(`{"room":"proyecto","name":"editor","text":"yo mismo","reply_to":%d}`, qID))
	if otro["resolved"] == true {
		t.Fatal("tercero resolvio la pregunta")
	}
	pend, _ := m.pendingQuestions(rm.ID, "client-inv")
	if len(pend) != 1 {
		t.Fatalf("pendientes tras tercero: %d", len(pend))
	}
	resp, _, _ := call(t, m, "client-inv", "room_post",
		fmt.Sprintf(`{"room":"proyecto","name":"investigador","text":"el de siempre","reply_to":%d}`, qID))
	if resp["resolved"] != true {
		t.Fatalf("respuesta del destinatario no resolvio: %v", resp)
	}
	pend, _ = m.pendingQuestions(rm.ID, "")
	if len(pend) != 0 {
		t.Fatalf("pendientes tras respuesta: %d", len(pend))
	}
	// Pregunta al usuario: cuenta para el panel y el usuario resuelve.
	post, _, _ = call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿borro la rama?","question":true,"to":"user"}`)
	qUser := int64(post["message"].(map[string]any)["id"].(float64))
	fresh, _ := m.roomByID(rm.ID)
	if fresh.PendingForUser != 1 {
		t.Fatalf("pending_for_user=%d", fresh.PendingForUser)
	}
	if _, err := m.postMessage(fresh, "user", "user", "si, borrala", "editor", false, qUser, "", true); err != nil {
		t.Fatal(err)
	}
	pend, _ = m.pendingQuestions(rm.ID, "user")
	if len(pend) != 0 {
		t.Fatalf("pregunta al usuario sigue pendiente: %d", len(pend))
	}
}

func TestMemoriaVersionCerrojoYBorrado(t *testing.T) {
	m := nuevoModulo(t)
	crearSala(t, m, "proyecto")

	// Cerrojo de tarea: el primero crea, el segundo sin version falla
	// y recibe la entrada actual.
	out, isErr, raw := call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"tarea/motor","summary":"editor toma el motor"}`)
	if isErr {
		t.Fatalf("crear tarea: %s", raw)
	}
	if out["entry"].(map[string]any)["version"].(float64) != 1 {
		t.Fatalf("version inicial: %s", raw)
	}
	out, isErr, raw = call(t, m, "client-inv", "room_memory_set",
		`{"room":"proyecto","name":"investigador","key":"tarea/motor","summary":"yo tambien"}`)
	if !isErr || out["current"] == nil ||
		out["current"].(map[string]any)["author"] != "editor" {
		t.Fatalf("cerrojo de tarea: %s", raw)
	}
	// Sobrescribir con version vieja: conflicto con la actual.
	_, isErr, _ = call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"tarea/motor","summary":"avance","version":7}`)
	if !isErr {
		t.Fatal("version vieja aceptada")
	}
	out, isErr, raw = call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"tarea/motor","summary":"avance","body":"detalle","version":1}`)
	if isErr || out["entry"].(map[string]any)["version"].(float64) != 2 {
		t.Fatalf("sobrescribir: %s", raw)
	}
	// Leer por keys y por prefijo; indice sin argumentos.
	out, _, _ = call(t, m, "client-inv", "room_memory_get",
		`{"room":"proyecto","keys":["tarea/motor","decision/nope"]}`)
	if len(out["entries"].([]any)) != 1 || len(out["missing"].([]any)) != 1 {
		t.Fatalf("memory_get keys: %v", out)
	}
	if out["entries"].([]any)[0].(map[string]any)["body"] != "detalle" {
		t.Fatalf("memory_get sin body: %v", out)
	}
	out, _, _ = call(t, m, "client-inv", "room_memory_get", `{"room":"proyecto"}`)
	if len(out["index"].([]any)) != 1 {
		t.Fatalf("indice: %v", out)
	}
	out, _, _ = call(t, m, "client-inv", "room_memory_get",
		`{"room":"proyecto","prefix":"tarea/"}`)
	if len(out["entries"].([]any)) != 1 {
		t.Fatalf("memory_get prefix: %v", out)
	}
	// Borrar exige version vigente; borrada se puede recrear.
	_, isErr, _ = call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"tarea/motor","delete":true,"version":1}`)
	if !isErr {
		t.Fatal("borrado con version vieja aceptado")
	}
	_, isErr, raw = call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"tarea/motor","delete":true,"version":2}`)
	if isErr {
		t.Fatalf("borrar: %s", raw)
	}
	// El borrado llega por sync como memory_delete.
	syncOut, _, _ := call(t, m, "client-inv", "room_sync",
		`{"room":"proyecto","name":"investigador","after":0}`)
	kinds := map[string]bool{}
	for _, e := range syncOut["events"].([]any) {
		kinds[e.(map[string]any)["kind"].(string)] = true
	}
	if !kinds["memory"] || !kinds["memory_delete"] {
		t.Fatalf("eventos de memoria en sync: %v", kinds)
	}
	out, isErr, raw = call(t, m, "client-inv", "room_memory_set",
		`{"room":"proyecto","name":"investigador","key":"tarea/motor","summary":"ahora yo"}`)
	if isErr || out["entry"].(map[string]any)["version"].(float64) != 1 {
		t.Fatalf("recrear tras borrar: %s", raw)
	}
	// Limites y forma de clave.
	for _, args := range []string{
		`{"room":"proyecto","name":"editor","key":"sinprefijo","summary":"x"}`,
		`{"room":"proyecto","name":"editor","key":"decision/x","summary":"` + strings.Repeat("a", 201) + `"}`,
		`{"room":"proyecto","name":"editor","key":"decision/x","summary":"x","body":"` + strings.Repeat("a", 8001) + `"}`,
	} {
		if _, isErr, _ := call(t, m, "client-editor", "room_memory_set", args); !isErr {
			t.Fatalf("limite no aplicado: %.60s", args)
		}
	}
}

func TestPausaAutoManualYUsuario(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	for i := 0; i < defAutoPause; i++ {
		_, isErr, raw := call(t, m, "client-a", "room_post",
			fmt.Sprintf(`{"room":"proyecto","name":"a","text":"mensaje %d"}`, i))
		if isErr {
			t.Fatalf("post %d: %s", i, raw)
		}
	}
	fresh, _ := m.roomByID(rm.ID)
	if !fresh.PausedAuto {
		t.Fatal("sin pausa automatica tras 50 mensajes de agentes")
	}
	_, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"uno mas"}`)
	if !isErr {
		t.Fatal("post aceptado en pausa automatica")
	}
	// El usuario escribe: resetea la racha y quita la pausa automatica.
	if _, err := m.postMessage(fresh, "user", "user", "sigan", "", false, 0, "", true); err != nil {
		t.Fatal(err)
	}
	fresh, _ = m.roomByID(rm.ID)
	if fresh.PausedAuto || fresh.AgentStreak != 0 {
		t.Fatalf("usuario no reseteo: %+v", fresh)
	}
	if _, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"de nuevo"}`); isErr {
		t.Fatal("post rechazado tras mensaje del usuario")
	}
	// Pausa manual: el mensaje del usuario no la quita; reanudar si.
	if err := m.setPaused(rm.ID, true); err != nil {
		t.Fatal(err)
	}
	fresh, _ = m.roomByID(rm.ID)
	if _, err := m.postMessage(fresh, "user", "user", "yo si puedo", "", false, 0, "", true); err != nil {
		t.Fatal(err)
	}
	if _, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿puedo?"}`); !isErr {
		t.Fatal("post aceptado en pausa manual")
	}
	if err := m.setPaused(rm.ID, false); err != nil {
		t.Fatal(err)
	}
	if _, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"ahora si"}`); isErr {
		t.Fatal("post rechazado tras reanudar")
	}
}

func TestAntiSecretos(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	secretos := []string{
		"token ghp_1234567890abcdefghij1234567890abcd aqui",
		"github_pat_11ABCDEFG0aBcDeFgHiJkL_mNoPqRsTuVwXyZ",
		"clave sk-proj-1234567890abcdefghijklmnopqrstuv",
		"AKIAIOSFODNN7EXAMPLE",
		"AIzaSyA1234567890abcdefghijklmnopqrstu",
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"Authorization: Bearer abcdef1234567890ABCDEF1234567890",
		"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcDEF1234567890xyz",
		"bot 123456789:AAEabcdefghijklmnopqrstuvwxyz1234567890",
	}
	for _, s := range secretos {
		args, _ := json.Marshal(map[string]any{
			"room": "proyecto", "name": "editor", "text": s})
		_, isErr, raw := call(t, m, "client-editor", "room_post", string(args))
		if !isErr {
			t.Fatalf("secreto aceptado en chat: %s", s)
		}
		if strings.Contains(raw, s) {
			t.Fatalf("el error devuelve el secreto: %s", raw)
		}
		args, _ = json.Marshal(map[string]any{
			"room": "proyecto", "name": "editor", "key": "hallazgo/x",
			"summary": "resumen", "body": s})
		if _, isErr, _ := call(t, m, "client-editor", "room_memory_set", string(args)); !isErr {
			t.Fatalf("secreto aceptado en memoria: %s", s)
		}
	}
	msgs, _ := m.lastMessages(rm.ID, 10)
	index, _ := m.memoryIndex(rm.ID)
	if len(msgs) != 0 || len(index) != 0 {
		t.Fatalf("quedo algo guardado: %d mensajes, %d claves", len(msgs), len(index))
	}
	// Texto normal con palabras parecidas pasa.
	if _, isErr, raw := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"el bearer del diseno y la clave del motor van en decision/"}`); isErr {
		t.Fatalf("texto normal rechazado: %s", raw)
	}
}

func TestTopesMemoriaYRetencion(t *testing.T) {
	m := nuevoModulo(t)
	m.maxMemory = 2
	m.maxMessages = 3
	rm := crearSala(t, m, "proyecto")
	for _, key := range []string{"decision/a", "decision/b"} {
		if _, isErr, raw := call(t, m, "client-a", "room_memory_set",
			fmt.Sprintf(`{"room":"proyecto","name":"a","key":%q,"summary":"x"}`, key)); isErr {
			t.Fatalf("crear %s: %s", key, raw)
		}
	}
	if _, isErr, _ := call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"decision/c","summary":"x"}`); !isErr {
		t.Fatal("tope de memoria no aplicado")
	}
	// Actualizar una existente si cabe.
	if _, isErr, _ := call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"decision/a","summary":"y","version":1}`); isErr {
		t.Fatal("actualizar con tope lleno rechazado")
	}
	// Retencion: la pregunta pendiente no se borra aunque sobren.
	call(t, m, "client-b", "room_join", `{"room":"proyecto","name":"b"}`)
	call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿pendiente?","question":true,"to":"b"}`)
	for i := 0; i < 5; i++ {
		call(t, m, "client-a", "room_post",
			fmt.Sprintf(`{"room":"proyecto","name":"a","text":"relleno %d"}`, i))
	}
	pend, _ := m.pendingQuestions(rm.ID, "client-b")
	if len(pend) != 1 {
		t.Fatalf("la retencion borro la pregunta pendiente: %d", len(pend))
	}
	msgs, _ := m.lastMessages(rm.ID, 50)
	if len(msgs) > m.maxMessages+1 {
		t.Fatalf("retencion: %d mensajes", len(msgs))
	}
}

func TestBorradoCascadaYArchivada(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-a", "room_join", `{"room":"proyecto","name":"a"}`)
	call(t, m, "client-a", "room_post", `{"room":"proyecto","name":"a","text":"hola"}`)
	call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"estado/actual","summary":"x"}`)
	// Archivada: agentes leen pero no publican ni guardan.
	if err := m.setArchived(rm.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿hola?"}`); !isErr {
		t.Fatal("post en sala archivada aceptado")
	}
	if _, isErr, _ := call(t, m, "client-a", "room_memory_get", `{"room":"proyecto"}`); isErr {
		t.Fatal("lectura en sala archivada rechazada")
	}
	if err := m.deleteRoom(rm.ID); err != nil {
		t.Fatal(err)
	}
	for _, tabla := range []string{"room_rooms", "room_participants", "room_messages", "room_memory", "room_events"} {
		var n int
		if err := m.db().QueryRow(`SELECT COUNT(*) FROM ` + tabla).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Fatalf("%s quedo con %d filas tras borrar la sala", tabla, n)
		}
	}
}

func TestPanelEtiquetaPrivadaYEscape(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"<script>alert(1)</script> ¿ok?","question":true,"to":"user"}`)
	call(t, m, "client-editor", "room_memory_set",
		`{"room":"proyecto","name":"editor","key":"decision/motor","summary":"<b>motor</b>","body":"<img src=x onerror=alert(1)>"}`)

	get := func(path string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		for _, route := range m.Routes() {
			if route.Method == "GET" && route.Path == req.URL.Path {
				route.Handler(rec, req)
				return rec.Body.String()
			}
		}
		t.Fatalf("ruta no encontrada: %s", path)
		return ""
	}
	// Explorador: tarjeta, contador de preguntas para ti, modal crear.
	explorer := get("/modules/rooms")
	for _, want := range []string{"room-card", "proyecto", "1 para ti", "modal-room-create", "Nueva sala"} {
		if !strings.Contains(explorer, want) {
			t.Fatalf("explorador sin %q", want)
		}
	}
	// Chat: panel si ve nombre+nota de la conexion, HTML escapado.
	chat := get(fmt.Sprintf("/modules/rooms/chat?id=%d", rm.ID))
	for _, want := range []string{"editor", "Conexion Privada Editor", "nota-secreta-editor",
		"client-editor", "Pregunta pendiente", "&lt;script&gt;", "room-composer", "Preguntas para ti", "room-head-actions", "Vaciar chat", "/modules/rooms/chat/clear", "room-pause-form", "room-new-pill",
		"room-bubble", "room-msg-other", "Memoria", "/modules/rooms/memory?id=", "/modules/rooms/settings?id=",
		"modal-room-attach", "room-attach-item", "decision/motor", "Adjuntar nota de memoria",
		"room-head-chat", "room-shell", "room-state", `title="Sala activa"`, "room-day", "room-mentions", "data-participants=", "@ para mencionar", "data-pending="} {
		if !strings.Contains(chat, want) {
			t.Fatalf("chat sin %q", want)
		}
	}
	if strings.Contains(chat, `name="question"`) {
		t.Fatal("el compositor sigue con checkbox Pregunta")
	}
	if strings.Contains(chat, "room-composer-opts") || strings.Contains(chat, "room-to-label") ||
		strings.Contains(chat, `<select name="to"`) {
		t.Fatal("el selector de destinatario sigue en el compositor; debe ser mencion @")
	}
	if strings.Contains(chat, "<script>alert") {
		t.Fatal("chat inyecto HTML del agente")
	}
	// Sin pestanas Chat/Memoria/Ajustes: son paginas separadas.
	if strings.Contains(chat, "room-strip") || strings.Contains(chat, "skill-tabs") || strings.Contains(chat, "tab=memoria") {
		t.Fatal("el chat sigue con pestanas")
	}
	// Ruta vieja con tab= redirige a la pagina especial.
	{
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", fmt.Sprintf("/modules/rooms/room?id=%d&tab=memoria&key=%s", rm.ID, url.QueryEscape("decision/motor")), nil)
		m.pageRoomLegacy(rec, req)
		loc := rec.Header().Get("Location")
		if rec.Code != http.StatusSeeOther || !strings.Contains(loc, "/modules/rooms/memory?id=") ||
			!strings.Contains(loc, "key=decision%2Fmotor") {
			t.Fatalf("legacy tab=memoria no redirige a Memoria: %d %s", rec.Code, loc)
		}
	}
	// Memoria: tarjetas, filtro, detalle ver/editar escapado.
	mem := get(fmt.Sprintf("/modules/rooms/memory?id=%d&key=%s",
		rm.ID, url.QueryEscape("decision/motor")))
	for _, want := range []string{"decision/motor", "modal-memory-create", "room-tab-ver",
		"room-tab-editar", "&lt;b&gt;motor&lt;/b&gt;", "&lt;img", "Visualizar", "Citar en el chat", "Copiar clave",
		"/modules/rooms/chat?id=", "ref=decision%2Fmotor"} {
		if !strings.Contains(mem, want) {
			t.Fatalf("memoria sin %q", want)
		}
	}
	if strings.Contains(mem, "<img src=x") {
		t.Fatal("memoria inyecto HTML del agente")
	}
	// Ajustes: descripcion, exportar, archivar, borrar.
	ajustes := get(fmt.Sprintf("/modules/rooms/settings?id=%d", rm.ID))
	for _, want := range []string{"project_path", "Exportar memoria", "Archivar", "Borrar sala", "Vaciar chat", "room_clear", "últimos",
		"/modules/rooms/chat?id=", "/modules/rooms/memory?id="} {
		if !strings.Contains(ajustes, want) {
			t.Fatalf("ajustes sin %q", want)
		}
	}
	// Export markdown.
	export := get(fmt.Sprintf("/modules/rooms/export?id=%d", rm.ID))
	if !strings.Contains(export, "## decision/motor") {
		t.Fatalf("export sin la clave: %s", export)
	}
	// El usuario responde desde el panel: from_user del servidor.
	form := url.Values{"room_id": {fmt.Sprint(rm.ID)}, "text": {"respuesta del usuario"},
		"to": {"editor"}, "reply_to": {"1"}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/modules/rooms/post", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	m.panelPost(rec, req)
	msgs, _ := m.lastMessages(rm.ID, 10)
	last := msgs[len(msgs)-1]
	if !last.FromUser || last.Author != "user" {
		t.Fatalf("mensaje del panel no es del usuario: %+v", last)
	}
	pend, _ := m.pendingQuestions(rm.ID, "user")
	if len(pend) != 0 {
		t.Fatalf("la respuesta del usuario no resolvio: %d", len(pend))
	}
	// Adjuntar nota desde el panel: la burbuja lleva la tarjeta
	// enlazada a Memoria y el mensaje guarda memory_ref.
	form = url.Values{"room_id": {fmt.Sprint(rm.ID)}, "text": {"mira esta decision"},
		"memory_ref": {"decision/motor"}}
	rec = httptest.NewRecorder()
	req = httptest.NewRequest("POST", "/modules/rooms/post", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	m.panelPost(rec, req)
	msgs, _ = m.lastMessages(rm.ID, 10)
	if last = msgs[len(msgs)-1]; last.MemoryRef != "decision/motor" || !last.FromUser {
		t.Fatalf("adjunto del panel no guardado: %+v", last)
	}
	chat = get(fmt.Sprintf("/modules/rooms/chat?id=%d", rm.ID))
	for _, want := range []string{"room-ref", "room-msg-own", "&lt;b&gt;motor&lt;/b&gt;",
		"/modules/rooms/memory?id="} {
		if !strings.Contains(chat, want) {
			t.Fatalf("chat con adjunto sin %q", want)
		}
	}
	if strings.Contains(chat, "<b>motor</b>") {
		t.Fatal("resumen de la nota adjunta inyecto HTML")
	}
}

// TestMemoryRefMCP: room_post con memory_ref (con y sin texto), la
// referencia viaja en room_sync y room_join; clave inexistente o
// invalida se rechaza sin publicar.
func TestMemoryRefMCP(t *testing.T) {
	m := nuevoModulo(t)
	crearSala(t, m, "proyecto")
	call(t, m, "client-a", "room_join", `{"room":"proyecto","name":"a"}`)
	call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"decision/motor","summary":"Motor propio"}`)
	out, isErr, _ := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"esto ya se decidio","memory_ref":"decision/motor"}`)
	if isErr {
		t.Fatalf("post con memory_ref rechazado: %v", out)
	}
	msg, _ := out["message"].(map[string]any)
	if msg["memory_ref"] != "decision/motor" {
		t.Fatalf("post sin memory_ref en la respuesta: %v", out)
	}
	// Solo la cita, sin texto.
	out, isErr, _ = call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"","memory_ref":"DECISION/MOTOR"}`)
	if isErr {
		t.Fatalf("cita sin texto rechazada: %v", out)
	}
	msg, _ = out["message"].(map[string]any)
	if msg["memory_ref"] != "decision/motor" {
		t.Fatalf("memory_ref no canonica: %v", msg)
	}
	// Otro agente ve la referencia al sincronizar.
	sync, isErr, raw := call(t, m, "client-b", "room_sync",
		`{"room":"proyecto","name":"b","after":0}`)
	if isErr || !strings.Contains(raw, `"memory_ref":"decision/motor"`) {
		t.Fatalf("room_sync sin la referencia: %v %s", sync, raw)
	}
	join, isErr, raw := call(t, m, "client-b", "room_join",
		`{"room":"proyecto","name":"b"}`)
	if isErr || !strings.Contains(raw, `"memory_ref":"decision/motor"`) {
		t.Fatalf("room_join sin la referencia: %v %s", join, raw)
	}
	// Inexistente e invalida: error y no se publica nada.
	for _, args := range []string{
		`{"room":"proyecto","name":"a","text":"x","memory_ref":"decision/no-esta"}`,
		`{"room":"proyecto","name":"a","text":"x","memory_ref":"sin-prefijo"}`,
		`{"room":"proyecto","name":"a","text":"","memory_ref":""}`,
	} {
		if _, isErr, _ := call(t, m, "client-a", "room_post", args); !isErr {
			t.Fatalf("post invalido aceptado: %s", args)
		}
	}
	msgs, _ := m.lastMessages(1, 10)
	if len(msgs) != 2 {
		t.Fatalf("mensajes tras rechazos: %d, quiero 2", len(msgs))
	}
}

// TestMigracionMemoryRef: una BD anterior sin la columna se migra
// al arrancar el modulo y el chat sigue funcionando.
func TestMigracionMemoryRef(t *testing.T) {
	m := nuevoModulo(t)
	if _, err := m.db().Exec(`ALTER TABLE room_messages DROP COLUMN memory_ref`); err != nil {
		t.Skipf("sqlite sin DROP COLUMN: %v", err)
	}
	if err := ensureMemoryRefColumn(m.db()); err != nil {
		t.Fatal(err)
	}
	if err := ensureMemoryRefColumn(m.db()); err != nil {
		t.Fatalf("migracion no idempotente: %v", err)
	}
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"estado/actual","summary":"ok"}`)
	if _, isErr, raw := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"va","memory_ref":"estado/actual"}`); isErr {
		t.Fatalf("post tras migracion: %s", raw)
	}
	_ = rm
}

// TestPanelPreguntaInferida: sin checkbox, el panel marca pregunta
// solo si hay destinatario concreto y el texto termina en ?.
func TestPanelPreguntaInferida(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	post := func(text, to string) message {
		form := url.Values{"room_id": {fmt.Sprint(rm.ID)}, "text": {text}, "to": {to}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/modules/rooms/post", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		m.panelPost(rec, req)
		msgs, _ := m.lastMessages(rm.ID, 10)
		return msgs[len(msgs)-1]
	}
	if msg := post("¿seguimos con este motor?", "editor"); !msg.Question || !msg.Pending {
		t.Fatalf("con destinatario y ? no fue pregunta: %+v", msg)
	}
	if msg := post("¿y esto para todos?", ""); msg.Question {
		t.Fatalf("sin destinatario fue pregunta: %+v", msg)
	}
	if msg := post("esto es un aviso.", "editor"); msg.Question {
		t.Fatalf("sin ? fue pregunta: %+v", msg)
	}
	if msg := post("¿con espacios al final?  ", "editor"); !msg.Question {
		t.Fatalf("? con espacios no fue pregunta: %+v", msg)
	}
	out, isErr, _ := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"¿vale?","to":"user"}`)
	if isErr {
		t.Fatalf("room_post MCP rechazado: %v", out)
	}
	msgs, _ := m.lastMessages(rm.ID, 10)
	if msgs[len(msgs)-1].Question {
		t.Fatal("room_post MCP infirio pregunta sin question=true")
	}
}

// TestRoomClearMCPYPanel: cualquier agente vacia el chat con
// room_clear (memoria intacta), los demas lo ven como chat_clear
// en room_sync, y el panel lo hace por AJAX sin redirect.
// TestPanelMencionArroba: sin selector, el destinatario sale de la
// mencion @nombre del texto (visible en el mensaje); @todos, un @
// desconocido o un correo van para todos sin bloquear el envio.
func TestPanelMencionArroba(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	call(t, m, "client-rod", "room_join", `{"room":"proyecto","name":"rodolfo paz"}`)
	post := func(text string) message {
		form := url.Values{"room_id": {fmt.Sprint(rm.ID)}, "text": {text}}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("POST", "/modules/rooms/post", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		m.panelPost(rec, req)
		msgs, _ := m.lastMessages(rm.ID, 10)
		return msgs[len(msgs)-1]
	}
	if msg := post("@editor ¿seguimos?"); msg.To != "editor" || msg.ToClientID != "client-editor" || !msg.Question || !msg.Pending {
		t.Fatalf("@editor con ? no fue pregunta para editor: %+v", msg)
	}
	if msg := post("hola @EDITOR, aviso."); msg.To != "editor" || msg.Question {
		t.Fatalf("@EDITOR no resolvio al participante: %+v", msg)
	}
	if msg := post("@rodolfo paz ¿vale?"); msg.To != "rodolfo paz" || msg.ToClientID != "client-rod" || !msg.Question {
		t.Fatalf("nombre con espacio no resolvio: %+v", msg)
	}
	if msg := post("@todos ¿vale?"); msg.To != "" || msg.Question {
		t.Fatalf("@todos no fue para todos: %+v", msg)
	}
	if msg := post("@nadie ¿vale?"); msg.To != "" || msg.Question {
		t.Fatalf("@desconocido debio ser texto normal para todos: %+v", msg)
	}
	if msg := post("escribe a a@editor ¿vale?"); msg.To != "" || msg.Question {
		t.Fatalf("un correo no es mencion: %+v", msg)
	}
	if msg := post("@editor2 ¿vale?"); msg.To != "" || msg.Question {
		t.Fatalf("@editor2 no debe mencionar a editor: %+v", msg)
	}
	if msg := post("sin mencion ¿vale?"); msg.To != "" || msg.Question {
		t.Fatalf("sin @ no debe haber destinatario: %+v", msg)
	}
}

func TestRoomClearMCPYPanel(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-a", "room_join", `{"room":"proyecto","name":"a"}`)
	call(t, m, "client-b", "room_join", `{"room":"proyecto","name":"b"}`)
	call(t, m, "client-a", "room_memory_set",
		`{"room":"proyecto","name":"a","key":"estado/actual","summary":"x"}`)
	call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿pendiente?","question":true,"to":"user"}`)
	call(t, m, "client-b", "room_post", `{"room":"proyecto","name":"b","text":"hola"}`)
	joinB, _, _ := call(t, m, "client-b", "room_join", `{"room":"proyecto","name":"b"}`)
	cursorB := int64(joinB["cursor"].(float64))

	out, isErr, raw := call(t, m, "client-b", "room_clear", `{"room":"proyecto","name":"b"}`)
	if isErr || out["cleared"] != true || out["deleted_messages"] != float64(2) {
		t.Fatalf("room_clear: %v %s", out, raw)
	}
	msgs, _ := m.lastMessages(rm.ID, 10)
	if len(msgs) != 0 {
		t.Fatalf("chat no vaciado: %d mensajes", len(msgs))
	}
	if _, ok, _ := m.memoryGet(rm.ID, "estado/actual"); !ok {
		t.Fatal("room_clear borro la memoria")
	}
	// El otro agente ve chat_clear al sincronizar tras su cursor.
	sync, isErr, raw := call(t, m, "client-a", "room_sync",
		fmt.Sprintf(`{"room":"proyecto","name":"a","after":%d}`, cursorB))
	if isErr || !strings.Contains(raw, `"kind":"chat_clear"`) {
		t.Fatalf("room_sync sin chat_clear: %v %s", sync, raw)
	}
	// Panel por AJAX: JSON, sin redirect, y delta con cleared.
	call(t, m, "client-a", "room_post", `{"room":"proyecto","name":"a","text":"otro"}`)
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST",
		fmt.Sprintf("/modules/rooms/chat/clear?room_id=%d", rm.ID), nil)
	req.Header.Set("Accept", "application/json")
	m.panelClearChat(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"cleared":true`) {
		t.Fatalf("panelClearChat AJAX: %d %s", rec.Code, rec.Body.String())
	}
	msgs, _ = m.lastMessages(rm.ID, 10)
	if len(msgs) != 0 {
		t.Fatalf("panel no vacio: %d", len(msgs))
	}
	// Archivada: el agente no vacia, el panel si.
	call(t, m, "client-a", "room_post", `{"room":"proyecto","name":"a","text":"x"}`)
	if err := m.setArchived(rm.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, isErr, _ := call(t, m, "client-a", "room_clear", `{"room":"proyecto","name":"a"}`); !isErr {
		t.Fatal("room_clear en archivada aceptado")
	}
}

// TestDeltaYSSE: el delta por seq trae mensajes enriquecidos,
// borrados y vaciado; el SSE manda el delta inicial como evento.
func TestDeltaYSSE(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-editor", "room_join", `{"room":"proyecto","name":"editor"}`)
	seq0 := m.currentSeq(rm.ID)
	out, _, _ := call(t, m, "client-editor", "room_post",
		`{"room":"proyecto","name":"editor","text":"<b>hola</b> ¿ok?","question":true,"to":"user"}`)
	msgID := int64(out["message"].(map[string]any)["id"].(float64))

	d, err := m.delta(rm, seq0)
	if err != nil || len(d.Messages) != 1 || d.Messages[0].ID != msgID {
		t.Fatalf("delta mensajes: %+v %v", d, err)
	}
	if d.Messages[0].ConnNote != "nota-secreta-editor" || d.Messages[0].Clock == "" ||
		d.PendingForUser != 1 {
		t.Fatalf("delta sin enriquecer: %+v", d.Messages[0])
	}
	// Borrado: tombstone en el delta.
	seq1 := m.currentSeq(rm.ID)
	if err := m.deleteMessage(rm.ID, msgID); err != nil {
		t.Fatal(err)
	}
	d, _ = m.delta(rm, seq1)
	if len(d.Deleted) != 1 || d.Deleted[0] != msgID {
		t.Fatalf("delta borrado: %+v", d)
	}
	// SSE: primer evento con el delta y se cierra al cancelar.
	ctx, cancel := context.WithCancel(context.Background())
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("GET",
		fmt.Sprintf("/modules/rooms/events?id=%d&after=%d", rm.ID, seq1), nil).WithContext(ctx)
	done := make(chan struct{})
	go func() { m.panelEvents(rec, req); close(done) }()
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(rec.Body.String(), "event: room") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("SSE no cerro al cancelar")
	}
	body := rec.Body.String()
	if !strings.Contains(body, "event: room") || !strings.Contains(body, `"deleted"`) {
		t.Fatalf("SSE sin delta inicial: %s", body)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/event-stream") {
		t.Fatalf("SSE content-type: %s", ct)
	}
	// JS: EventSource + AJAX, y el chat no recarga por mensaje.
	js := string(jsRooms)
	for _, want := range []string{"EventSource", "/modules/rooms/events", "applyDelta",
		"room-new-pill", "data-temp", "/modules/rooms/chat/clear",
		"actualizarMencion", "destinoDesdeTexto", "window.scrollTo"} {
		if !strings.Contains(js, want) {
			t.Fatalf("rooms.js sin %q", want)
		}
	}
	if strings.Contains(js, "chatEl.scrollTo") || strings.Contains(js, "to.options") {
		t.Fatal("rooms.js sigue con scroll interno del chat o selector de destinatario")
	}
	// Una sola barra de scroll: la de la pagina. La lista no tiene
	// overflow propio ni altura fija; el compositor va sticky.
	css := string(cssRooms)
	for _, want := range []string{".room-composer{position:sticky", ".room-mentions{"} {
		if !strings.Contains(css, want) {
			t.Fatalf("rooms.css sin %q", want)
		}
	}
	if strings.Contains(css, ".room-chat{flex:1;min-height:0;overflow-y:auto") ||
		strings.Contains(css, ".room-shell{position:relative;display:flex;flex-direction:column;height:") {
		t.Fatal("rooms.css sigue con doble scroll (pagina + lista de mensajes)")
	}
}

// TestPanelPostAJAXYRetencion: enviar desde el panel por AJAX
// devuelve JSON con el mensaje (sin redirect) y la retencion por
// defecto conserva 500, podando tambien al arrancar.
func TestPanelPostAJAXYRetencion(t *testing.T) {
	if defMaxMessages != 500 {
		t.Fatalf("retencion por defecto: %d, quiero 500", defMaxMessages)
	}
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	form := url.Values{"room_id": {fmt.Sprint(rm.ID)}, "text": {"sin recargar"}}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/modules/rooms/post", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	m.panelPost(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"sin recargar"`) ||
		!strings.Contains(rec.Body.String(), `"delta"`) {
		t.Fatalf("panelPost AJAX: %d %s", rec.Code, rec.Body.String())
	}
	// Poda al arrancar/pruneAllRooms con tope bajo.
	m.maxMessages = 2
	for i := 0; i < 4; i++ {
		call(t, m, "client-a", "room_post",
			fmt.Sprintf(`{"room":"proyecto","name":"a","text":"relleno %d"}`, i))
	}
	msgs, _ := m.lastMessages(rm.ID, 10)
	if len(msgs) > 2 {
		t.Fatalf("retencion tras post: %d", len(msgs))
	}
}

// TestDestinatarioPorClientID: pendientes y menciones van por ID de
// conexion, no por nombre. Renombrarse no pierde pendientes, el
// mismo nombre en dos conexiones es ambiguo por nombre pero exacto
// por client_id, y responder resuelve solo si eres ese client_id.
func TestDestinatarioPorClientID(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	call(t, m, "client-rod", "room_join", `{"room":"proyecto","name":"rodolfo"}`)
	// Pregunta por nombre (compatibilidad) se guarda por ID.
	post, isErr, raw := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿como va?","question":true,"to":"rodolfo"}`)
	if isErr {
		t.Fatalf("post pregunta: %s", raw)
	}
	msg := post["message"].(map[string]any)
	if msg["to_client_id"] != "client-rod" || msg["to"] != "rodolfo" {
		t.Fatalf("destinatario no resuelto a ID: %v", msg)
	}
	qID := int64(msg["id"].(float64))
	// Se renombra: mismo client_id, otro nombre. Pendiente intacta
	// en join y en sync, y un solo participante para esa conexion.
	join, _, _ := call(t, m, "client-rod", "room_join",
		`{"room":"proyecto","name":"Rodolfo Developer"}`)
	if len(join["pending_for_you"].([]any)) != 1 {
		t.Fatalf("renombrar perdio la pendiente: %v", join["pending_for_you"])
	}
	sync, _, _ := call(t, m, "client-rod", "room_sync",
		`{"room":"proyecto","name":"Rodolfo Developer"}`)
	if len(sync["pending_for_you"].([]any)) != 1 {
		t.Fatalf("sync tras renombrar sin pendiente: %v", sync["pending_for_you"])
	}
	parts, _ := m.participants(rm.ID)
	n := 0
	for _, p := range parts {
		if p.ClientID == "client-rod" {
			n++
			if p.Name != "Rodolfo Developer" {
				t.Fatalf("participante no renombrado: %+v", p)
			}
		}
	}
	if n != 1 {
		t.Fatalf("participantes de client-rod: %d, quiero 1", n)
	}
	// Otro con el nombre viejo no resuelve la pregunta; el ID si.
	otro, _, _ := call(t, m, "client-otro", "room_post",
		fmt.Sprintf(`{"room":"proyecto","name":"rodolfo","text":"yo","reply_to":%d}`, qID))
	if otro["resolved"] == true {
		t.Fatal("mismo nombre, otra conexion, resolvio la pregunta")
	}
	// Ahora hay dos "rodolfo" visibles? No: client-rod ya es
	// Rodolfo Developer y client-otro es rodolfo. Pregunta por ID
	// exacto a client-rod aunque su nombre ya no sea rodolfo.
	post2, isErr, raw := call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿y esto?","question":true,"to":"client-rod"}`)
	if isErr || post2["message"].(map[string]any)["to_client_id"] != "client-rod" {
		t.Fatalf("pregunta por client_id: %v %s", post2, raw)
	}
	pend, _ := m.pendingQuestions(rm.ID, "client-rod")
	if len(pend) != 2 {
		t.Fatalf("pendientes por ID: %d, quiero 2", len(pend))
	}
	resp, _, _ := call(t, m, "client-rod", "room_post",
		fmt.Sprintf(`{"room":"proyecto","name":"Rodolfo Developer","text":"va bien","reply_to":%d}`, qID))
	if resp["resolved"] != true {
		t.Fatalf("el destinatario por ID no resolvio: %v", resp)
	}
	// Nombre ambiguo: dos conexiones "editor" -> error pidiendo ID.
	call(t, m, "client-e1", "room_join", `{"room":"proyecto","name":"editor"}`)
	call(t, m, "client-e2", "room_join", `{"room":"proyecto","name":"editor"}`)
	_, isErr, raw = call(t, m, "client-a", "room_post",
		`{"room":"proyecto","name":"a","text":"¿quien?","question":true,"to":"editor"}`)
	if !isErr || !strings.Contains(raw, "client_id") {
		t.Fatalf("nombre ambiguo debio pedir client_id: %s", raw)
	}
	// Mencion @ en panel resuelve al client_id, no al nombre.
	if got := m.mentionRecipient(rm.ID, "@Rodolfo Developer ¿vale?"); got != "client-rod" {
		t.Fatalf("mencion no resolvio a ID: %q", got)
	}
}

// TestHuellaYVisto: la huella publica (8 hex del client_id) no
// cambia al renombrarse ni se puede copiar usando el mismo nombre
// desde otra conexion; room_sync marca visto hasta el cursor
// entregado y seenInfo pinta azul solo para quien ya lo recibio.
func TestHuellaYVisto(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")

	fp := fingerprint("client-rod")
	if len(fp) != 8 || fp != fingerprint("client-rod") || fp == fingerprint("client-otro") {
		t.Fatalf("huella inestable o colisiona: %q", fp)
	}
	if fingerprint("user") != "" || fingerprint("") != "" {
		t.Fatal("el usuario no debe tener huella")
	}

	join, _, raw := call(t, m, "client-rod", "room_join",
		`{"room":"proyecto","name":"rodolfo"}`)
	if join["you"].(map[string]any)["fingerprint"] != fp {
		t.Fatalf("join sin huella propia: %s", raw)
	}
	// Otro con el mismo nombre: huella distinta.
	join2, _, _ := call(t, m, "client-otro", "room_join",
		`{"room":"proyecto","name":"rodolfo"}`)
	if join2["you"].(map[string]any)["fingerprint"] == fp {
		t.Fatal("suplantar el nombre copio la huella")
	}
	// Renombrarse no cambia la huella.
	call(t, m, "client-rod", "room_join",
		`{"room":"proyecto","name":"Rodolfo Developer"}`)
	parts, _ := m.participants(rm.ID)
	for _, p := range parts {
		if p.ClientID == "client-rod" && (p.Fingerprint != fp || p.Name != "Rodolfo Developer") {
			t.Fatalf("renombre cambio huella: %+v", p)
		}
	}

	// Mensaje del usuario dirigido a client-rod: gris hasta que
	// su room_sync lo recibe, azul despues aunque no responda.
	res, err := m.postMessage(rm, "user", "user", "@Rodolfo Developer ¿va?",
		"client-rod", true, 0, "", true)
	if err != nil {
		t.Fatal(err)
	}
	msg := res.Message
	parts, _ = m.participants(rm.ID)
	if seen, _ := seenInfo(msg, parts); seen {
		t.Fatal("visto antes de que el agente sincronizara")
	}
	call(t, m, "client-rod", "room_sync",
		`{"room":"proyecto","name":"Rodolfo Developer","after":0}`)
	parts, _ = m.participants(rm.ID)
	seen, title := seenInfo(msg, parts)
	if !seen || !strings.Contains(title, fp) {
		t.Fatalf("sin visto tras sync: %v %q", seen, title)
	}
	if html := ticksHTML(msg, parts); !strings.Contains(html, "room-ticks-seen") {
		t.Fatalf("palomitas no azules: %s", html)
	}
	// Para todos: azul si al menos uno lo vio, tooltip con quien falta.
	broadcast := message{Seq: msg.Seq, FromUser: true}
	seen, title = seenInfo(broadcast, parts)
	if !seen || !strings.Contains(title, "falta") {
		t.Fatalf("broadcast visto: %v %q", seen, title)
	}
	// El panel delta trae huella y last_read_seq por participante.
	d, err := m.delta(rm, m.currentSeq(rm.ID))
	if err != nil || len(d.Participants) != 2 {
		t.Fatalf("delta participantes: %+v %v", d.Participants, err)
	}
	for _, want := range []string{"room-ticks-seen", "roomSumarNoLeidos",
		"document.title", "roomBeep", "rooms-sound"} {
		if !strings.Contains(string(jsRooms), want) {
			t.Fatalf("rooms.js sin %s", want)
		}
	}
	if !strings.Contains(string(cssRooms), ".room-ticks-seen") ||
		!strings.Contains(string(cssRooms), ".room-fingerprint") {
		t.Fatal("rooms.css sin palomitas azules ni huella")
	}
	for _, pp := range d.Participants {
		if pp.Fingerprint != fingerprint(pp.ClientID) {
			t.Fatalf("delta sin huella: %+v", pp)
		}
		if pp.ClientID == "client-rod" && pp.LastReadSeq < msg.Seq {
			t.Fatalf("delta sin last_read_seq: %+v", pp)
		}
	}
}

// TestCabeceraCompactaMenuTresPuntos: en la cabecera solo queda lo
// esencial (estado, preguntas, Memoria/Chat y tres puntos); lo
// secundario (ayuda, ajustes, sonido, pausa, vaciar) va etiquetado
// dentro del menu desplegable, en Chat, Memoria y Ajustes.
func TestCabeceraCompactaMenuTresPuntos(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")
	get := func(path string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		for _, route := range m.Routes() {
			if route.Method == "GET" && route.Path == req.URL.Path {
				route.Handler(rec, req)
				return rec.Body.String()
			}
		}
		t.Fatalf("ruta no encontrada: %s", path)
		return ""
	}
	chat := get(fmt.Sprintf("/modules/rooms/chat?id=%d", rm.ID))
	menu := strings.Index(chat, `class="room-menu"`)
	if menu < 0 || !strings.Contains(chat, "data-room-menu-btn") ||
		!strings.Contains(chat, `aria-haspopup="menu"`) {
		t.Fatal("chat sin menu de tres puntos")
	}
	// Esencial visible antes del menu; secundario dentro.
	for _, want := range []string{"room-state", "Memoria"} {
		if i := strings.Index(chat, want); i < 0 || i > menu {
			t.Fatalf("%q debe quedar visible antes del menu", want)
		}
	}
	for _, want := range []string{"Ayuda para agentes", "Ajustes de la sala",
		`id="room-sound-btn"`, "Sonido", `id="room-sound-state"`,
		`id="room-pause-btn"`, "Pausar sala", "Vaciar chat",
		`data-confirm-action="/modules/rooms/chat/clear`} {
		if i := strings.Index(chat, want); i < menu {
			t.Fatalf("%q debe ir dentro del menu", want)
		}
	}
	// Memoria y Ajustes: Chat visible, resto en el menu.
	for _, pagina := range []string{"memory", "settings"} {
		html := get(fmt.Sprintf("/modules/rooms/%s?id=%d", pagina, rm.ID))
		if !strings.Contains(html, "data-room-menu-btn") ||
			!strings.Contains(html, "Ayuda para agentes") {
			t.Fatalf("%s sin menu de tres puntos con ayuda", pagina)
		}
	}
	// CSS/JS: cabecera de 40px, menu flotante y cierre con Esc.
	if !strings.Contains(string(cssRooms), "min-height:40px") ||
		!strings.Contains(string(cssRooms), ".room-menu{position:absolute") ||
		!strings.Contains(string(jsRooms), "data-room-menu-btn") ||
		!strings.Contains(string(jsRooms), "roomCerrarMenus") {
		t.Fatal("assets sin cabecera compacta/menu")
	}
}
