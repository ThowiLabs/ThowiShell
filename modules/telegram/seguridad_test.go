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
	"time"
)

func updateChat(id, chatID int64, texto string) update {
	return update{UpdateID: id, Message: &tgMensaje{
		MessageID: id, Date: 1700000000 + id, Text: texto,
		Chat: tgChat{ID: chatID, Username: "alguien"},
		From: &tgUser{ID: chatID, Username: "alguien"},
	}}
}

// TS-24: desconocidos ni historial ni respuesta; solo el chat
// emparejado entra. Pairing con limite de intentos por codigo.
func TestSoloChatEmparejadoYPairIntentos(t *testing.T) {
	m, _, falsa := moduloDePrueba(t)
	ctx := context.Background()
	// Spam de desconocidos y /start: silencio total.
	for i := int64(1); i <= 5; i++ {
		m.handleUpdate(ctx, updateChat(i, 9999, "spam"))
	}
	m.handleUpdate(ctx, updateChat(6, 9999, "/start"))
	if n := m.totalMensajes(); n != 0 {
		t.Fatalf("desconocidos en historial: %d", n)
	}
	if len(falsa.mensajes) != 0 {
		t.Fatalf("respuestas a desconocidos: %v", falsa.mensajes)
	}
	// Intentos fallidos queman el codigo al llegar al limite.
	code, err := m.newPairCodeValue()
	if err != nil {
		t.Fatal(err)
	}
	malo := "000000"
	if code == malo {
		malo = "111111"
	}
	for i := 0; i < pairMaxTry; i++ {
		m.handleUpdate(ctx, updateChat(int64(10+i), 9999, "/pair "+malo))
	}
	if len(falsa.mensajes) != 0 {
		t.Fatalf("respuesta a /pair fallido: %v", falsa.mensajes)
	}
	m.handleUpdate(ctx, updateChat(20, 4242, "/pair "+code))
	if _, _, ok := m.pairedChat(); ok {
		t.Fatal("codigo quemado emparejo")
	}
	// Codigo nuevo: empareja; despues solo ese chat entra.
	code, err = m.newPairCodeValue()
	if err != nil {
		t.Fatal(err)
	}
	m.handleUpdate(ctx, updateChat(21, 4242, "/pair "+code))
	if id, _, ok := m.pairedChat(); !ok || id != 4242 {
		t.Fatal("no emparejo con codigo nuevo")
	}
	antes := m.totalMensajes()
	m.handleUpdate(ctx, updateChat(22, 9999, "spam tras emparejar"))
	m.handleUpdate(ctx, updateChat(23, 4242, "hola legitimo"))
	if n := m.totalMensajes(); n != antes+1 {
		t.Fatalf("historial tras emparejar: %d, quiero %d", n, antes+1)
	}
}

// TS-25: TTL por defecto 30 dias, configurable, caducado = 404,
// Bearer vale, migracion suave del token viejo.
func TestConsultaTTL(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	token, expires, err := m.generarTokenConsultaConTTL(-1)
	if err != nil {
		t.Fatal(err)
	}
	esperado := time.Now().Add(30 * 24 * time.Hour).Unix()
	if expires < esperado-3600 || expires > esperado+3600 {
		t.Fatalf("TTL defecto: expira %d, quiero ~%d", expires, esperado)
	}
	if !m.tokenConsultaValido(token) {
		t.Fatal("token recien generado no vale")
	}
	// Caducado: no vale y el endpoint da 404.
	m.set(claveExpiraConsulta, fmt.Sprint(time.Now().Add(-time.Hour).Unix()))
	if m.tokenConsultaValido(token) {
		t.Fatal("token caducado vale")
	}
	if status, _, _ := consultar(t, m, "token="+url.QueryEscape(token)); status != http.StatusNotFound {
		t.Fatalf("caducado: HTTP %d", status)
	}
	if _, _, activa := m.consultaInfo(); activa {
		t.Fatal("caducado sigue activo en el panel")
	}
	// ttl_days=0 explicito: sin caducidad.
	token, expires, err = m.generarTokenConsultaConTTL(0)
	if err != nil || expires != 0 || !m.tokenConsultaValido(token) {
		t.Fatalf("sin caducidad: %d %v", expires, err)
	}
	// Env cambia el defecto.
	t.Setenv("TELEGRAM_QUERY_TTL_DAYS", "7")
	_, expires, err = m.generarTokenConsultaConTTL(-1)
	esperado = time.Now().Add(7 * 24 * time.Hour).Unix()
	if err != nil || expires < esperado-3600 || expires > esperado+3600 {
		t.Fatalf("TTL env: %d %v", expires, err)
	}
	// Migracion: hash viejo sin caducidad recibe TTL desde ahora.
	m.set(claveExpiraConsulta, "")
	m.migrarCaducidadConsulta()
	if v := m.get(claveExpiraConsulta); v == "" || v == "0" {
		t.Fatalf("migracion sin caducidad: %q", v)
	}
	// Por MCP: ttl_days y expires/token en la respuesta.
	out, isErr := herramienta(t, m, "telegram_messages_url")(json.RawMessage(`{"ttl_days":90}`))
	if isErr {
		t.Fatalf("telegram_messages_url ttl: %s", out)
	}
	var resp struct {
		URL     string `json:"url"`
		Token   string `json:"token"`
		Expires int64  `json:"expires"`
	}
	if err := json.Unmarshal([]byte(out), &resp); err != nil || resp.Token == "" || resp.Expires == 0 {
		t.Fatalf("respuesta MCP: %s", out)
	}
	if out, isErr := herramienta(t, m, "telegram_messages_url")(json.RawMessage(`{"ttl_days":-1}`)); !isErr {
		t.Fatalf("ttl_days negativo aceptado: %s", out)
	}
}

// TS-26: IP via nucleo (TRUST_PROXY) y limitador con tope de mapa
// y techo global.
func TestIPClienteYLimitadorTope(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	core.ip = "192.168.1.9" // lo que el nucleo decide (LAN, sin proxy)
	req := httptest.NewRequest(http.MethodGet, "/modules/telegram/messages", nil)
	req.RemoteAddr = "192.168.1.9:5000"
	req.Header.Set("CF-Connecting-IP", "203.0.113.99")
	req.Header.Set("X-Forwarded-For", "203.0.113.99")
	if got := m.ipCliente(req); got != "192.168.1.9" {
		t.Fatalf("ipCliente falsificada: %q", got)
	}
	// Mapa acotado: muchas IPs nuevas no lo hacen crecer sin fin.
	lim := &limitadorConsulta{porIP: map[string]*registroIP{}, ahora: time.Now}
	ahora := time.Now()
	for i := 0; i < maxIPsConsulta; i++ {
		lim.porIP[fmt.Sprintf("10.0.%d.%d", i/256, i%256)] = &registroIP{peticiones: []time.Time{ahora}}
	}
	for i := 0; i < 100; i++ {
		lim.permitir(fmt.Sprintf("198.51.100.%d", i))
	}
	if len(lim.porIP) > maxIPsConsulta+1 {
		t.Fatalf("mapa sin tope: %d IPs", len(lim.porIP))
	}
	// Techo global.
	lim2 := &limitadorConsulta{porIP: map[string]*registroIP{}, ahora: time.Now}
	for i := 0; i < maxGlobalConsulta; i++ {
		lim2.global = append(lim2.global, ahora)
	}
	if _, ok := lim2.permitir("203.0.113.1"); ok {
		t.Fatal("techo global no aplicado")
	}
}

// Revocacion al desemparejar y al borrar el token.
func TestRevocacionUnpairYDeleteToken(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	m.set("chat_id", "4242")
	m.set("chat_name", "@yahir")
	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.crearEnlaceArchivo("file-1", "nota.pdf", "application/pdf"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.newPairCodeValue(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/modules/telegram/unpair", nil)
	m.unpair(httptest.NewRecorder(), req)
	if m.tokenConsultaValido(token) {
		t.Fatal("token de consulta vivo tras desemparejar")
	}
	if m.get("pair_code") != "" {
		t.Fatal("codigo de pairing vivo tras desemparejar")
	}
	var enlaces int
	_ = core.db.QueryRow(`SELECT COUNT(*) FROM telegram_file_links`).Scan(&enlaces)
	if enlaces != 0 {
		t.Fatalf("enlaces vivos tras desemparejar: %d", enlaces)
	}
	// Borrar token: tambien desempareja y revoca.
	m.set("chat_id", "4242")
	token, err = m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/modules/telegram/token/delete", nil)
	m.deleteToken(httptest.NewRecorder(), req)
	if _, _, ok := m.pairedChat(); ok {
		t.Fatal("sigue emparejado tras borrar token")
	}
	if m.tokenConsultaValido(token) {
		t.Fatal("token de consulta vivo tras borrar token")
	}
	if core.secret != "" {
		t.Fatal("secreto no borrado")
	}
}

// telegram_send_file: solo regular con tope; alcance del token de
// consulta en archivos solo historial.
func TestSendFileRegularYAlcanceArchivo(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	m.set("chat_id", "4242")
	dir := t.TempDir()
	if out, isErr := m.toolSendFile(json.RawMessage(fmt.Sprintf(`{"path":%q}`, dir))); !isErr ||
		!strings.Contains(out, "regular") {
		t.Fatalf("directorio aceptado: %s", out)
	}
	grande := filepath.Join(dir, "grande.bin")
	f, err := os.Create(grande)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(maxFileSize + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	if out, isErr := m.toolSendFile(json.RawMessage(fmt.Sprintf(`{"path":%q}`, grande))); !isErr ||
		!strings.Contains(out, "50 MiB") {
		t.Fatalf("archivo grande aceptado: %s", out)
	}
	// file_id que no consta en el historial: 404 con token bueno.
	token, err := m.generarTokenConsulta()
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet,
		"/modules/telegram/file?token="+url.QueryEscape(token)+"&file_id=no-consta", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	rec := httptest.NewRecorder()
	m.archivoPublico(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("file_id fuera del historial: HTTP %d", rec.Code)
	}
	// Bearer tambien vale para archivos del historial.
	doc := updateTexto(1, 10, "")
	doc.Message.Document = &tgArchivo{FileID: "file-in-1", FileName: "nota.pdf"}
	m.registrarMensaje(mensajeEntrante(doc))
	req = httptest.NewRequest(http.MethodGet, "/modules/telegram/file?file_id=file-in-1", nil)
	req.RemoteAddr = "203.0.113.9:5000"
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	m.archivoPublico(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "contenido-del-archivo" {
		t.Fatalf("Bearer archivo: HTTP %d %q", rec.Code, rec.Body.String())
	}
}
