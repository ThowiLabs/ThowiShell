package telegram

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	_ "modernc.org/sqlite"
)

// coreFalso implementa api.Core con BD en memoria y secreto fijo.
type coreFalso struct {
	db     *sql.DB
	secret string
	base   string
	ip     string // ClientIP forzada; vacio = IP de la conexion
}

func (c *coreFalso) DB() *sql.DB { return c.db }
func (c *coreFalso) ClientIP(r *http.Request) string {
	if c.ip != "" {
		return c.ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}
func (c *coreFalso) DataDir() string { return "" }
func (c *coreFalso) PublicBase(r *http.Request) string {
	if c.base != "" {
		return c.base
	}
	return "http://" + r.Host
}
func (c *coreFalso) EnsurePublicBase(name string) (string, error) {
	if c.base != "" {
		return c.base, nil
	}
	return "https://ejemplo.test", nil
}
func (c *coreFalso) Secret(name string) (string, error) {
	if c.secret == "" {
		return "", fmt.Errorf("secreto %s no existe", name)
	}
	return c.secret, nil
}
func (c *coreFalso) SaveSecret(name, description, note, value string) error {
	c.secret = value
	return nil
}
func (c *coreFalso) DeleteSecret(name string) bool { c.secret = ""; return true }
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

// apiFalsa simula la Bot API y graba lo enviado.
type apiFalsa struct {
	mensajes  []map[string]any
	archivos  []string
	updates   []update
	siguiente int64
}

func (a *apiFalsa) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Descarga de archivo: /file/bot<token>/documents/nota.pdf
		if strings.Contains(r.URL.Path, "/file/bot") {
			w.Header().Set("Content-Type", "application/pdf")
			fmt.Fprint(w, "contenido-del-archivo")
			return
		}
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		a.siguiente++
		switch method {
		case "sendMessage":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			a.mensajes = append(a.mensajes, body)
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d}}`, a.siguiente)
		case "sendDocument":
			_ = r.ParseMultipartForm(1 << 20)
			f, fh, err := r.FormFile("document")
			if err != nil {
				fmt.Fprint(w, `{"ok":false,"description":"sin documento"}`)
				return
			}
			data, _ := io.ReadAll(f)
			a.archivos = append(a.archivos, fh.Filename+":"+string(data))
			fmt.Fprintf(w, `{"ok":true,"result":{"message_id":%d,"document":{"file_id":"file-doc-1","file_name":%q}}}`, a.siguiente, fh.Filename)
		case "getUpdates":
			out, _ := json.Marshal(a.updates)
			a.updates = nil
			fmt.Fprintf(w, `{"ok":true,"result":%s}`, out)
		case "getFile":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["file_id"] == "file-grande" {
				fmt.Fprint(w, `{"ok":true,"result":{"file_id":"file-grande","file_size":30000000,"file_path":"documents/grande.bin"}}`)
				return
			}
			fmt.Fprintf(w, `{"ok":true,"result":{"file_id":%q,"file_size":21,"file_path":"documents/nota.pdf"}}`, body["file_id"])
		case "getMe":
			fmt.Fprint(w, `{"ok":true,"result":{"username":"thowishell_bot"}}`)
		default:
			fmt.Fprint(w, `{"ok":false,"description":"metodo desconocido"}`)
		}
	})
}

func moduloDePrueba(t *testing.T) (*module, *coreFalso, *apiFalsa) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })
	falsa := &apiFalsa{}
	srv := httptest.NewServer(falsa.handler())
	t.Cleanup(srv.Close)
	core := &coreFalso{db: db, secret: "123:token-de-prueba"}
	m := &module{apiBase: srv.URL, client: srv.Client()}
	if err := m.Start(context.Background(), core); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	return m, core, falsa
}

func TestPairingYEnvio(t *testing.T) {
	m, _, falsa := moduloDePrueba(t)

	// Sin emparejar, enviar avisa claro.
	out, isErr := m.toolSend(json.RawMessage(`{"text":"hola"}`))
	if !isErr || !strings.Contains(out, "sin emparejar") {
		t.Fatalf("sin pairing: %q", out)
	}

	// Codigo malo no empareja; el bueno si.
	code, err := m.newPairCodeValue()
	if err != nil || len(code) != 6 {
		t.Fatalf("codigo: %q %v", code, err)
	}
	mkUpdate := func(text string) update {
		return update{UpdateID: 1, Message: &tgMensaje{
			MessageID: 10, Text: text,
			Chat: tgChat{ID: 4242, Username: "yahir"},
			From: &tgUser{ID: 777, Username: "yahir"},
		}}
	}
	m.handleUpdate(context.Background(), mkUpdate("/pair 000000"))
	if _, _, ok := m.pairedChat(); ok && code != "000000" {
		t.Fatal("codigo malo emparejo")
	}
	m.handleUpdate(context.Background(), mkUpdate("/pair "+code))
	chatID, name, ok := m.pairedChat()
	if !ok || chatID != 4242 || name != "@yahir" {
		t.Fatalf("emparejado: %d %q %v", chatID, name, ok)
	}
	if m.Status() != "emparejado con @yahir" {
		t.Fatalf("status: %q", m.Status())
	}

	// Enviar mensaje llega a la API falsa al chat emparejado.
	out, isErr = m.toolSend(json.RawMessage(`{"text":"hola desde ThowiShell"}`))
	if isErr {
		t.Fatalf("telegram_send: %s", out)
	}
	last := falsa.mensajes[len(falsa.mensajes)-1]
	if last["chat_id"].(float64) != 4242 || last["text"] != "hola desde ThowiShell" {
		t.Fatalf("mensaje enviado: %v", last)
	}

	// Enviar archivo tambien.
	path := filepath.Join(t.TempDir(), "nota.txt")
	_ = os.WriteFile(path, []byte("contenido"), 0o600)
	out, isErr = m.toolSendFile(json.RawMessage(fmt.Sprintf(`{"path":%q,"caption":"tu nota"}`, path)))
	if isErr {
		t.Fatalf("telegram_send_file: %s", out)
	}
	if len(falsa.archivos) != 1 || falsa.archivos[0] != "nota.txt:contenido" {
		t.Fatalf("archivo enviado: %v", falsa.archivos)
	}
}

func TestSinTokenAvisaClaro(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	core.secret = ""
	out, isErr := m.toolSend(json.RawMessage(`{"text":"hola"}`))
	if !isErr || !strings.Contains(out, "TELEGRAM_BOT_TOKEN") {
		t.Fatalf("sin token: %q", out)
	}
	if m.Status() != "sin token" {
		t.Fatalf("status sin token: %q", m.Status())
	}
}

// Los errores de red de http.Client incluyen la URL completa con el
// token del bot; nunca deben llegar a logs ni a salidas MCP.
func TestErroresSinToken(t *testing.T) {
	m, core, _ := moduloDePrueba(t)
	core.secret = "999:SECRETO-que-no-debe-salir"
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // puerto cerrado: el error trae la URL con el token
	m.apiBase = url
	m.client = &http.Client{}
	var out any
	err := m.call(context.Background(), "getUpdates", map[string]any{}, &out)
	if err == nil {
		t.Fatal("sin error con servidor cerrado")
	}
	if strings.Contains(err.Error(), "SECRETO") || strings.Contains(err.Error(), core.secret) {
		t.Fatalf("el error filtra el token: %v", err)
	}
	if !strings.Contains(err.Error(), "bot***") {
		t.Fatalf("el error no redacta bot<token>: %v", err)
	}
	if _, err := m.abrirArchivo(context.Background(), archivoTelegram{FilePath: "documents/x.pdf"}); err == nil ||
		strings.Contains(err.Error(), "SECRETO") {
		t.Fatalf("abrirArchivo filtra el token: %v", err)
	}
	if got := sinToken("Post https://api.telegram.org/bot999:SECRETO/getUpdates: EOF", ""); strings.Contains(got, "SECRETO") {
		t.Fatalf("sinToken sin tok: %q", got)
	}
	if got := sinToken("token 999:SECRETO suelto", "999:SECRETO"); strings.Contains(got, "SECRETO") {
		t.Fatalf("sinToken con tok: %q", got)
	}
}
