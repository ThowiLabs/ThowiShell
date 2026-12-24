package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// consultar llama al endpoint publico como lo haria un hook.
func consultar(t *testing.T, m *module, query string) (int, respuestaConsulta, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/modules/telegram/messages?"+query, nil)
	req.RemoteAddr = "203.0.113.9:5000"
	rec := httptest.NewRecorder()
	m.mensajesPublicos(rec, req)
	var resp respuestaConsulta
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	return rec.Code, resp, rec.Body.String()
}

func updateTexto(id, msgID int64, texto string) update {
	return update{UpdateID: id, Message: &tgMensaje{
		MessageID: msgID, Date: 1700000000 + id, Text: texto,
		Chat: tgChat{ID: 4242, Username: "yahir"},
		From: &tgUser{ID: 777, Username: "yahir"},
	}}
}

func TestHistorialEntranteYSaliente(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	ctx := context.Background()

	// Antes de emparejar, un desconocido no entra en el historial.
	m.handleUpdate(ctx, updateTexto(1, 10, "hola bot"))
	if n := m.totalMensajes(); n != 0 {
		t.Fatalf("desconocido en historial: %d mensajes", n)
	}
	code, err := m.newPairCodeValue()
	if err != nil {
		t.Fatal(err)
	}
	m.handleUpdate(ctx, updateTexto(2, 11, "/pair "+code))
	doc := updateTexto(3, 12, "")
	doc.Message.Caption = "mi nota"
	doc.Message.Document = &tgArchivo{FileID: "file-in-1", FileName: "nota.pdf"}
	m.handleUpdate(ctx, doc)
	// Ya emparejado, su texto si entra; repetido no duplica.
	m.handleUpdate(ctx, updateTexto(1, 10, "hola bot"))
	m.handleUpdate(ctx, updateTexto(1, 10, "hola bot"))

	// Salientes por las herramientas (ya emparejado por el /pair).
	if out, isErr := m.toolSend(json.RawMessage(`{"text":"respuesta del agente"}`)); isErr {
		t.Fatalf("telegram_send: %s", out)
	}
	path := filepath.Join(t.TempDir(), "informe.txt")
	_ = os.WriteFile(path, []byte("datos"), 0o600)
	if out, isErr := m.toolSendFile(json.RawMessage(fmt.Sprintf(`{"path":%q,"caption":"tu informe"}`, path))); isErr {
		t.Fatalf("telegram_send_file: %s", out)
	}

	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	status, resp, _ := consultar(t, m, "token="+url.QueryEscape(token))
	if status != http.StatusOK {
		t.Fatalf("consulta: HTTP %d", status)
	}
	// 3 entrantes + respuesta automatica del pairing + 2 salientes.
	if resp.Count != 6 || len(resp.Messages) != 6 {
		t.Fatalf("historial: %d mensajes: %+v", resp.Count, resp.Messages)
	}
	porTexto := map[string]mensajeGuardado{}
	for _, msg := range resp.Messages {
		porTexto[msg.Text] = msg
		if strings.Contains(msg.Text, code) {
			t.Fatalf("codigo /pair en claro en el historial: %+v", msg)
		}
	}
	if msg, ok := porTexto["hola bot"]; !ok || msg.Direction != "in" || msg.FromBot ||
		msg.UpdateID != 1 || msg.MessageID != 10 || msg.ChatID != 4242 || msg.FromName != "@yahir" {
		t.Fatalf("entrante: %+v", msg)
	}
	if msg, ok := porTexto["/pair ******"]; !ok || msg.Direction != "in" {
		t.Fatalf("/pair enmascarado: %+v (hay %v)", msg, porTexto)
	}
	if msg, ok := porTexto["mi nota"]; !ok || msg.Type != "document" ||
		msg.FileID != "file-in-1" || msg.FileName != "nota.pdf" || msg.Direction != "in" {
		t.Fatalf("documento entrante: %+v", msg)
	}
	if msg, ok := porTexto["respuesta del agente"]; !ok || msg.Direction != "out" || !msg.FromBot {
		t.Fatalf("saliente texto: %+v", msg)
	}
	if msg, ok := porTexto["tu informe"]; !ok || msg.Direction != "out" || !msg.FromBot ||
		msg.Type != "document" || msg.FileID != "file-doc-1" || msg.FileName != "informe.txt" {
		t.Fatalf("saliente archivo: %+v", msg)
	}
	if resp.NextCursor != resp.Messages[len(resp.Messages)-1].ID {
		t.Fatalf("next_cursor: %d", resp.NextCursor)
	}
}

func TestConsultaCursorYLimite(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	for i := int64(1); i <= 5; i++ {
		m.registrarMensaje(mensajeGuardado{
			UpdateID: i, MessageID: i, ChatID: 4242, Direction: "in",
			Text: fmt.Sprintf("mensaje %d", i), Type: "text",
		})
	}
	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	q := "token=" + url.QueryEscape(token)

	// Sin after: los ultimos `limit`, en orden cronologico.
	status, resp, _ := consultar(t, m, q+"&limit=2")
	if status != http.StatusOK || resp.Count != 2 ||
		resp.Messages[0].Text != "mensaje 4" || resp.Messages[1].Text != "mensaje 5" {
		t.Fatalf("ultimos 2: HTTP %d %+v", status, resp)
	}

	// Con after: siguientes al cursor, has_more y avance sin repetir.
	status, resp, _ = consultar(t, m, q+"&after=0&limit=2")
	if status != http.StatusOK || resp.Count != 2 || !resp.HasMore ||
		resp.Messages[0].Text != "mensaje 1" || resp.NextCursor != resp.Messages[1].ID {
		t.Fatalf("after=0: HTTP %d %+v", status, resp)
	}
	cursor := resp.NextCursor
	status, resp, _ = consultar(t, m, fmt.Sprintf("%s&after=%d&limit=2", q, cursor))
	if status != http.StatusOK || resp.Count != 2 || !resp.HasMore ||
		resp.Messages[0].Text != "mensaje 3" {
		t.Fatalf("after cursor: HTTP %d %+v", status, resp)
	}
	status, resp, _ = consultar(t, m, fmt.Sprintf("%s&after=%d&limit=500", q, resp.NextCursor))
	if status != http.StatusOK || resp.Count != 1 || resp.HasMore ||
		resp.Messages[0].Text != "mensaje 5" {
		t.Fatalf("ultima pagina: HTTP %d %+v", status, resp)
	}
	// Al dia: vacio y el cursor no retrocede.
	status, resp, _ = consultar(t, m, fmt.Sprintf("%s&after=%d", q, resp.NextCursor))
	if status != http.StatusOK || resp.Count != 0 || resp.NextCursor == 0 {
		t.Fatalf("al dia: HTTP %d %+v", status, resp)
	}
	// limit por encima de 500 se recorta a 500, no falla.
	status, resp, _ = consultar(t, m, q+"&limit=9999")
	if status != http.StatusOK || resp.Count != 5 {
		t.Fatalf("limit grande: HTTP %d %+v", status, resp)
	}
	// Parametros malos con token bueno: 400 claro.
	for _, mala := range []string{"&limit=0", "&limit=abc", "&after=-1", "&after=xyz"} {
		if status, _, _ := consultar(t, m, q+mala); status != http.StatusBadRequest {
			t.Fatalf("%s: HTTP %d, quiero 400", mala, status)
		}
	}
}

func TestConsultaTokenMaloRevocadoYRegenerado(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	m.registrarMensaje(mensajeGuardado{ChatID: 1, Direction: "in", Text: "secreto", Type: "text"})

	// Sin URL generada y con token inventado: 404, sin filtrar nada.
	for _, query := range []string{"", "token=", "token=inventado"} {
		status, _, body := consultar(t, m, query)
		if status != http.StatusNotFound || strings.Contains(body, "secreto") {
			t.Fatalf("sin token valido (%q): HTTP %d %q", query, status, body)
		}
	}

	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	if len(token) < 40 {
		t.Fatalf("token corto: %d caracteres", len(token))
	}
	// En BD solo va el hash, nunca el token.
	if guardado := m.get(claveHashConsulta); guardado == "" || strings.Contains(guardado, token) {
		t.Fatalf("hash guardado: %q", guardado)
	}
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(token)); status != http.StatusOK {
		t.Fatalf("token bueno: HTTP %d", status)
	}
	// Token bueno pero cambiado en un caracter: 404.
	otro := []byte(token)
	if otro[0] == 'A' {
		otro[0] = 'B'
	} else {
		otro[0] = 'A'
	}
	if status, _, _ := consultar(t, m, "token="+string(otro)); status != http.StatusNotFound {
		t.Fatalf("token cambiado: HTTP %d", status)
	}
	// Tambien vale por cabecera Bearer.
	req := httptest.NewRequest(http.MethodGet, "/modules/telegram/messages", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	m.mensajesPublicos(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Bearer: HTTP %d", rec.Code)
	}

	// Regenerar invalida el anterior en el acto.
	nuevo, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(token)); status != http.StatusNotFound {
		t.Fatalf("token viejo tras regenerar: HTTP %d", status)
	}
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(nuevo)); status != http.StatusOK {
		t.Fatalf("token nuevo: HTTP %d", status)
	}

	// Revocar desde el panel: 404 para todos.
	req = httptest.NewRequest(http.MethodPost, "/modules/telegram/query/revoke", nil)
	rec = httptest.NewRecorder()
	m.revocarConsulta(rec, req)
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(nuevo)); status != http.StatusNotFound {
		t.Fatalf("tras revocar: HTTP %d", status)
	}
	if _, activa := m.consultaActiva(); activa {
		t.Fatal("consulta sigue activa tras revocar")
	}
	_ = core
}

func TestConsultaLimitePorIP(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	if _, err := m.generarTokenConsulta(); err != nil {
		t.Fatal(err)
	}
	// Fallos seguidos desde una IP: al llegar al maximo, 429 aunque
	// despues acierte; otra IP no se ve afectada.
	for i := 0; i < maxFallosConsulta; i++ {
		if status, _, _ := consultar(t, m, "token=malo"); status != http.StatusNotFound {
			t.Fatalf("fallo %d: HTTP %d", i, status)
		}
	}
	if status, _, _ := consultar(t, m, "token=malo"); status != http.StatusTooManyRequests {
		t.Fatalf("bloqueada: HTTP %d, quiero 429", status)
	}
	req := httptest.NewRequest(http.MethodGet, "/modules/telegram/messages?token=malo", nil)
	req.RemoteAddr = "198.51.100.7:5000"
	rec := httptest.NewRecorder()
	m.mensajesPublicos(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("otra IP: HTTP %d, quiero 404", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "" {
		t.Fatal("Retry-After sin bloqueo")
	}
}

func TestPanelGeneraURLUnaSolaVez(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	core.base = "https://ejemplo.gradio.live"

	// Generar: el modal abierto trae la URL completa con copiar.
	req := httptest.NewRequest(http.MethodPost, "/modules/telegram/query", nil)
	req.Host = "192.168.10.233:8080"
	rec := httptest.NewRecorder()
	m.generarConsulta(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "https://ejemplo.gradio.live/modules/telegram/messages?token=") {
		t.Fatalf("URL generada no aparece: %s", body)
	}
	if !strings.Contains(body, `data-modal-open`) || !strings.Contains(body, `data-copy="https://ejemplo.gradio.live/`) {
		t.Fatalf("modal con copiar: %s", body)
	}
	// Extraer el token mostrado para comprobar que no reaparece.
	inicio := strings.Index(body, "?token=") + len("?token=")
	fin := inicio
	for fin < len(body) && body[fin] != '"' && body[fin] != '<' {
		fin++
	}
	token := body[inicio:fin]
	if len(token) < 40 {
		t.Fatalf("token del panel: %q", token)
	}

	// La pagina normal ya no lo muestra; ofrece regenerar y revocar
	// con confirmacion.
	req = httptest.NewRequest(http.MethodGet, "/modules/telegram", nil)
	rec = httptest.NewRecorder()
	m.page(rec, req)
	body = rec.Body.String()
	if strings.Contains(body, token) {
		t.Fatal("el token reaparece en el panel")
	}
	for _, quiero := range []string{
		`data-confirm-action="/modules/telegram/query"`,
		`data-confirm-action="/modules/telegram/query/revoke"`,
		"URL activa",
	} {
		if !strings.Contains(body, quiero) {
			t.Fatalf("panel sin %q", quiero)
		}
	}
	// Y la URL mostrada funciona en el endpoint.
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(token)); status != http.StatusOK {
		t.Fatalf("URL del panel: HTTP %d", status)
	}
}

// El cliente MCP genera, regenera y revoca la URL sin panel.
func TestMessagesURLPorMCP(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	var tool *struct {
		Call func(json.RawMessage) (string, bool)
	}
	for _, tl := range m.Tools() {
		if tl.Name == "telegram_messages_url" {
			tool = &struct {
				Call func(json.RawMessage) (string, bool)
			}{tl.Call}
		}
	}
	if tool == nil {
		t.Fatal("falta la herramienta telegram_messages_url")
	}
	generar := func(args string) string {
		out, isErr := tool.Call(json.RawMessage(args))
		if isErr {
			t.Fatalf("telegram_messages_url %s: %s", args, out)
		}
		var resp struct {
			URL string `json:"url"`
		}
		if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.URL == "" {
			t.Fatalf("respuesta sin url: %s", out)
		}
		return resp.URL
	}
	url1 := generar(`{}`)
	if !strings.HasPrefix(url1, "https://ejemplo.test/modules/telegram/messages?token=") {
		t.Fatalf("url no completa: %s", url1)
	}
	token1 := strings.TrimPrefix(url1, "https://ejemplo.test/modules/telegram/messages?token=")
	if status, _, _ := consultar(t, m, "token="+token1); status != http.StatusOK {
		t.Fatalf("url generada por MCP no responde: %d", status)
	}
	// Regenerar con base propia pisa la anterior.
	url2 := generar(`{"base":"https://mi.dominio/"}`)
	if !strings.HasPrefix(url2, "https://mi.dominio/modules/telegram/messages?token=") {
		t.Fatalf("base propia no respetada: %s", url2)
	}
	if status, _, _ := consultar(t, m, "token="+token1); status != http.StatusNotFound {
		t.Fatalf("url vieja sigue viva tras regenerar: %d", status)
	}
	token2 := strings.TrimPrefix(url2, "https://mi.dominio/modules/telegram/messages?token=")
	if out, isErr := tool.Call(json.RawMessage(`{"action":"revoke"}`)); isErr {
		t.Fatalf("revoke: %s", out)
	}
	if status, _, _ := consultar(t, m, "token="+token2); status != http.StatusNotFound {
		t.Fatalf("url revocada sigue viva: %d", status)
	}
	if _, isErr := tool.Call(json.RawMessage(`{"action":"otra"}`)); !isErr {
		t.Fatal("action invalida no dio error")
	}
}
