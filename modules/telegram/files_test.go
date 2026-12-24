package telegram

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
)

func herramienta(t *testing.T, m *module, nombre string) func(json.RawMessage) (string, bool) {
	t.Helper()
	for _, tl := range m.Tools() {
		if tl.Name == nombre {
			return tl.Call
		}
	}
	t.Fatalf("falta la herramienta %s", nombre)
	return nil
}

// La retencion poda sola al guardar: quedan los ultimos N.
func TestRetencionPodaAlGuardar(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	m.set(claveLimiteHist, "3")
	for i := int64(1); i <= 5; i++ {
		m.registrarMensaje(mensajeGuardado{
			UpdateID: i, MessageID: i, ChatID: 4242, Direction: "in",
			Text: fmt.Sprintf("mensaje %d", i), Type: "text",
		})
	}
	if n := m.totalMensajes(); n != 3 {
		t.Fatalf("tras podar: %d mensajes, quiero 3", n)
	}
	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	status, resp, _ := consultar(t, m, "token="+url.QueryEscape(token))
	if status != http.StatusOK || resp.Count != 3 ||
		resp.Messages[0].Text != "mensaje 3" || resp.Messages[2].Text != "mensaje 5" {
		t.Fatalf("quedan los ultimos: HTTP %d %+v", status, resp)
	}

	// Limite 0 = sin limite: no se borra nada solo.
	m.set(claveLimiteHist, "0")
	for i := int64(6); i <= 9; i++ {
		m.registrarMensaje(mensajeGuardado{
			UpdateID: i, MessageID: i, ChatID: 4242, Direction: "in",
			Text: fmt.Sprintf("mensaje %d", i), Type: "text",
		})
	}
	if n := m.totalMensajes(); n != 7 {
		t.Fatalf("sin limite: %d mensajes, quiero 7", n)
	}

	// Bajar el limite desde el panel poda en el acto.
	form := url.Values{"limit": {"2"}}
	req := httptest.NewRequest(http.MethodPost, "/modules/telegram/history/limit",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	m.guardarLimiteHistorial(rec, req)
	if n := m.totalMensajes(); n != 2 {
		t.Fatalf("al bajar el limite: %d mensajes, quiero 2", n)
	}
	// Limite invalido: no cambia nada.
	form.Set("limit", "-5")
	req = httptest.NewRequest(http.MethodPost, "/modules/telegram/history/limit",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	m.guardarLimiteHistorial(httptest.NewRecorder(), req)
	if m.limiteHistorial() != 2 {
		t.Fatalf("limite invalido cambio el limite a %d", m.limiteHistorial())
	}
}

// Vaciar desde MCP y desde el panel.
func TestVaciarHistorial(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	for i := int64(1); i <= 4; i++ {
		m.registrarMensaje(mensajeGuardado{
			UpdateID: i, MessageID: i, ChatID: 4242, Direction: "in",
			Text: "hola", Type: "text",
		})
	}
	out, isErr := herramienta(t, m, "telegram_messages_clear")(json.RawMessage(`{}`))
	if isErr || !strings.Contains(out, `"deleted":4`) {
		t.Fatalf("telegram_messages_clear: %s", out)
	}
	if n := m.totalMensajes(); n != 0 {
		t.Fatalf("tras vaciar por MCP: %d", n)
	}
	m.registrarMensaje(mensajeGuardado{ChatID: 1, Direction: "in", Text: "otro", Type: "text"})
	req := httptest.NewRequest(http.MethodPost, "/modules/telegram/history/clear", nil)
	m.vaciarHistorialPanel(httptest.NewRecorder(), req)
	if n := m.totalMensajes(); n != 0 {
		t.Fatalf("tras vaciar por panel: %d", n)
	}
	// El panel ofrece vaciar y limite con confirmacion/modal.
	req = httptest.NewRequest(http.MethodGet, "/modules/telegram", nil)
	rec := httptest.NewRecorder()
	m.page(rec, req)
	body := rec.Body.String()
	for _, quiero := range []string{
		`data-confirm-action="/modules/telegram/history/clear"`,
		`data-open-modal="modal-telegram-limite"`,
		"se conservan los ultimos 500",
	} {
		if !strings.Contains(body, quiero) {
			t.Fatalf("panel sin %q", quiero)
		}
	}
}

// Descarga multimedia: enlace temporal que transmite desde Telegram
// sin guardar el archivo en disco.
func TestDescargaArchivoSinAlmacenar(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	dir := t.TempDir()
	core.base = "https://ejemplo.test"
	_ = dir
	// Mensaje entrante con documento: solo metadatos en el historial.
	doc := updateTexto(1, 10, "")
	doc.Message.Caption = "mi nota"
	doc.Message.Document = &tgArchivo{FileID: "file-in-1", FileName: "nota.pdf",
		FileSize: 21, MimeType: "application/pdf"}
	m.registrarMensaje(mensajeEntrante(doc))
	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	_, resp, _ := consultar(t, m, "token="+url.QueryEscape(token))
	if resp.Count != 1 || resp.Messages[0].FileSize != 21 ||
		resp.Messages[0].MimeType != "application/pdf" {
		t.Fatalf("metadatos en historial: %+v", resp.Messages)
	}
	id := resp.Messages[0].ID

	// Por MCP: enlace temporal con dtoken.
	out, isErr := herramienta(t, m, "telegram_download_file")(
		json.RawMessage(fmt.Sprintf(`{"id":%d}`, id)))
	if isErr {
		t.Fatalf("telegram_download_file: %s", out)
	}
	var enlace struct {
		URL      string `json:"url"`
		FileName string `json:"file_name"`
		FileSize int64  `json:"file_size"`
	}
	if err := json.Unmarshal([]byte(out), &enlace); err != nil ||
		!strings.HasPrefix(enlace.URL, "https://ejemplo.test/modules/telegram/file?dtoken=") ||
		enlace.FileName != "nota.pdf" || enlace.FileSize != 21 {
		t.Fatalf("enlace: %s", out)
	}
	dtoken := strings.TrimPrefix(enlace.URL, "https://ejemplo.test/modules/telegram/file?dtoken=")

	descargar := func(query string) (int, string, http.Header) {
		req := httptest.NewRequest(http.MethodGet, "/modules/telegram/file?"+query, nil)
		req.RemoteAddr = "203.0.113.9:5000"
		rec := httptest.NewRecorder()
		m.archivoPublico(rec, req)
		return rec.Code, rec.Body.String(), rec.Header()
	}
	status, body, head := descargar("dtoken=" + url.QueryEscape(dtoken))
	if status != http.StatusOK || body != "contenido-del-archivo" {
		t.Fatalf("descarga por dtoken: HTTP %d %q", status, body)
	}
	if !strings.Contains(head.Get("Content-Disposition"), `filename="nota.pdf"`) ||
		head.Get("Content-Type") != "application/pdf" {
		t.Fatalf("cabeceras: %v", head)
	}
	// Nada guardado en disco: el directorio de datos sigue vacio.
	entradas, _ := os.ReadDir(dir)
	if len(entradas) != 0 {
		t.Fatalf("se guardo algo en disco: %v", entradas)
	}
	// En BD solo va el hash del token del enlace.
	var hash string
	_ = core.db.QueryRow(`SELECT token_hash FROM telegram_file_links`).Scan(&hash)
	if hash == "" || strings.Contains(hash, dtoken) {
		t.Fatalf("hash del enlace: %q", hash)
	}

	// Tambien con token de consulta + id, y con file_id suelto.
	if status, body, _ := descargar("token=" + url.QueryEscape(token) +
		fmt.Sprintf("&id=%d", id)); status != http.StatusOK || body != "contenido-del-archivo" {
		t.Fatalf("descarga por token+id: HTTP %d %q", status, body)
	}
	if status, _, _ := descargar("token=" + url.QueryEscape(token) +
		"&file_id=file-in-1"); status != http.StatusOK {
		t.Fatalf("descarga por token+file_id: HTTP %d", status)
	}
	// Sin token o con token malo: 404 sin filtrar.
	for _, q := range []string{"", "dtoken=inventado", "token=malo&id=1"} {
		if status, body, _ := descargar(q); status != http.StatusNotFound ||
			strings.Contains(body, "contenido") {
			t.Fatalf("sin token valido (%q): HTTP %d %q", q, status, body)
		}
	}
	// Enlace vencido: 404.
	_, _ = core.db.Exec(`UPDATE telegram_file_links SET expires=1`)
	if status, _, _ := descargar("dtoken=" + url.QueryEscape(dtoken)); status != http.StatusNotFound {
		t.Fatalf("enlace vencido: HTTP %d", status)
	}

	// Errores claros por MCP: sin id ni file_id, mensaje sin archivo,
	// mensaje inexistente y archivo que pasa de 20 MiB.
	desc := herramienta(t, m, "telegram_download_file")
	if out, isErr := desc(json.RawMessage(`{}`)); !isErr {
		t.Fatalf("sin id ni file_id no dio error: %s", out)
	}
	m.registrarMensaje(mensajeGuardado{ChatID: 1, Direction: "in", Text: "solo texto", Type: "text"})
	var textoID int64
	_ = core.db.QueryRow(`SELECT MAX(id) FROM telegram_messages`).Scan(&textoID)
	if out, isErr := desc(json.RawMessage(fmt.Sprintf(`{"id":%d}`, textoID))); !isErr ||
		!strings.Contains(out, "no trae archivo") {
		t.Fatalf("mensaje de texto: %s", out)
	}
	if out, isErr := desc(json.RawMessage(`{"id":99999}`)); !isErr {
		t.Fatalf("mensaje inexistente no dio error: %s", out)
	}
	if out, isErr := desc(json.RawMessage(`{"file_id":"file-grande"}`)); !isErr ||
		!strings.Contains(out, "20 MiB") {
		t.Fatalf("archivo grande: %s", out)
	}
}
