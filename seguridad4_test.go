package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TS-22: la trama de autenticacion del ayudante es pequena; una
// cabecera que anuncia 1 MiB se rechaza sin asignar ese buffer.
func TestTermAuthFramePequena(t *testing.T) {
	var head [5]byte
	head[0] = 'A'
	binary.BigEndian.PutUint32(head[1:], 1<<20)
	if _, _, err := readTermFrameMax(bytes.NewReader(head[:]), termAuthFrameMax); err == nil {
		t.Fatal("trama auth enorme aceptada")
	}
	// La trama normal sigue admitiendo entrada grande.
	var buf bytes.Buffer
	payload := bytes.Repeat([]byte("x"), 100<<10)
	if err := writeTermFrame(&buf, 'I', payload); err != nil {
		t.Fatal(err)
	}
	tipo, got, err := readTermFrame(&buf)
	if err != nil || tipo != 'I' || len(got) != len(payload) {
		t.Fatalf("trama normal: %q %d %v", tipo, len(got), err)
	}
}

type ptyBloqueante struct {
	mu      sync.Mutex
	killed  bool
	release chan struct{}
	once    sync.Once
}

func (p *ptyBloqueante) Read(b []byte) (int, error) { <-p.release; return 0, os.ErrClosed }
func (p *ptyBloqueante) Write(b []byte) (int, error) {
	<-p.release // el programa no lee su stdin: escritura atascada
	return len(b), nil
}
func (p *ptyBloqueante) Resize(cols, rows int) error { return nil }
func (p *ptyBloqueante) Pid() int                    { return 4242 }
func (p *ptyBloqueante) Wait() error                 { <-p.release; return nil }
func (p *ptyBloqueante) Kill() error {
	p.mu.Lock()
	p.killed = true
	p.mu.Unlock()
	p.once.Do(func() { close(p.release) })
	return nil
}
func (p *ptyBloqueante) Close() error { return nil }
func (p *ptyBloqueante) finish()      {}

// TS-23: con la entrada atascada en el PTY, la trama K se procesa
// igual (cola async) y mata la sesion.
func TestTermHelperKillConEntradaBloqueada(t *testing.T) {
	proc := &ptyBloqueante{release: make(chan struct{})}
	exited := make(chan struct{}, 1)
	h := &termHelper{proc: proc, token: "token-de-prueba", cols: 80, rows: 24,
		preAuth: make(chan struct{}, termMaxPreAuth), inputQ: make(chan []byte, 128),
		lastClient: time.Now(), lastOutput: time.Now(),
		exitFn: func() { exited <- struct{}{} }}
	go h.inputPump()
	server, client := net.Pipe()
	h.preAuth <- struct{}{}
	go h.serve(server)
	defer client.Close()
	// Autenticar y leer el hola.
	go func() { _ = writeTermFrame(client, 'A', []byte("token-de-prueba")) }()
	_ = client.SetReadDeadline(time.Now().Add(5 * time.Second))
	tipo, _, err := readTermFrame(client)
	if err != nil || tipo != 'H' {
		t.Fatalf("hola: %q %v", tipo, err)
	}
	// Entrada que se atasca en el PTY y despues K: K debe llegar.
	go func() {
		_ = writeTermFrame(client, 'I', []byte("entrada que nadie lee"))
		_ = writeTermFrame(client, 'K', nil)
	}()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		t.Fatal("K no se proceso con la entrada bloqueada")
	}
	proc.mu.Lock()
	defer proc.mu.Unlock()
	if !proc.killed {
		t.Fatal("K no mato el proceso")
	}
}

// TS-22: tope de flujos SSE por sesion.
func TestTermSSETope(t *testing.T) {
	m := &termManager{all: map[string]*termSession{}}
	s := &termSession{id: "s1", estado: termViva, sse: termMaxSSESession,
		subs: map[chan termChunk]struct{}{}, done: make(chan struct{}),
		inputSeq: map[string]int64{}}
	m.all[s.id] = s
	req := httptest.NewRequest(http.MethodGet, "/terminal/sesiones/s1/flujo", nil)
	req.SetPathValue("id", "s1")
	rec := httptest.NewRecorder()
	m.stream(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("SSE sin hueco: HTTP %d", rec.Code)
	}
}

// TS-28: HOST valido/invalido y cookie Secure solo con https.
func TestHostYCookieSecure(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, ".env")
	_ = os.WriteFile(env, []byte("USER=a\nPASS=b\n"), 0o600)
	cfg, err := loadConfig([]string{"-env", env, "-host", "127.0.0.1"})
	if err != nil || cfg.Host != "127.0.0.1" {
		t.Fatalf("HOST loopback: %+v %v", cfg, err)
	}
	for _, malo := range []string{"http://127.0.0.1", "127.0.0.1:8080", "a b", "host/con"} {
		if _, err := loadConfig([]string{"-env", env, "-host", malo}); err == nil {
			t.Fatalf("HOST %q aceptado", malo)
		}
	}
	auto, _ := parseProxyTrust("auto")
	a := &app{cfg: config{}, limit: newLoginLimiter(nil, auto)}
	lan := httptest.NewRequest(http.MethodGet, "http://192.168.1.5:8080/", nil)
	lan.RemoteAddr = "192.168.1.9:5000"
	lan.Header.Set("X-Forwarded-Proto", "https")
	if a.secureCookie(lan) {
		t.Fatal("LAN sin proxy confiable no debe dar Secure por cabecera")
	}
	proxy := httptest.NewRequest(http.MethodGet, "http://interno/", nil)
	proxy.RemoteAddr = "127.0.0.1:5000"
	proxy.Header.Set("X-Forwarded-Proto", "https")
	if !a.secureCookie(proxy) {
		t.Fatal("proxy loopback https debe dar Secure")
	}
	a.cfg.AppURL = "https://shell.example.com"
	if !a.secureCookie(lan) {
		t.Fatal("APP_URL https debe dar Secure")
	}
}

// env_secrets redactado en salida shell y en logs de proceso,
// tambien partido entre lecturas.
func TestRedactSecrets(t *testing.T) {
	if got := redactSecrets("token=valor-super-secreto ok", []string{"valor-super-secreto"}); strings.Contains(got, "valor-super") || !strings.Contains(got, "***") {
		t.Fatalf("redact: %q", got)
	}
	r := newStreamRedactor([]string{"valor-super-secreto"})
	out := string(r.write([]byte("antes valor-super-")))
	out += string(r.write([]byte("secreto despues")))
	out += string(r.flush())
	if strings.Contains(out, "valor-super") || !strings.Contains(out, "antes *** despues") {
		t.Fatalf("stream redact partido: %q", out)
	}
}

func TestShellRedactaEnvSecrets(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell POSIX")
	}
	a := testSecretsApp(t)
	if err := a.saveSecret(0, "MI_TOKEN", "permanente", "", "valor-super-secreto"); err != nil {
		t.Fatal(err)
	}
	content, isErr := a.callToolInner("shell", json.RawMessage(
		`{"command":"printf %s \"$MI_TOKEN\"","env_secrets":["MI_TOKEN"]}`), "")
	if isErr {
		t.Fatalf("shell: %v", content)
	}
	texto := content[0]["text"].(string)
	if strings.Contains(texto, "valor-super-secreto") || !strings.Contains(texto, "***") {
		t.Fatalf("salida shell filtra env_secret: %q", texto)
	}
}

func TestProcessLogsRedacta(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell POSIX")
	}
	a := procTestApp(t)
	p, err := a.procs.start("eco", "echo valor-super-secreto", "", baseEnv(false), nil, false, "",
		[]string{"valor-super-secreto"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(10 * time.Second):
		t.Fatal("proceso no termino")
	}
	data, _, _, _ := p.logs.tail(4096)
	if strings.Contains(string(data), "valor-super-secreto") {
		t.Fatalf("logs filtran secreto: %q", data)
	}
}

// question: limites y respuesta atomica de un solo uso.
func TestQuestionLimitesYAtomica(t *testing.T) {
	a, _ := testApp(t)
	if _, isErr := a.toolQuestion(json.RawMessage(`{"question":"` + strings.Repeat("x", 2001) + `"}`)); !isErr {
		t.Fatal("question larga aceptada")
	}
	opts := make([]string, 11)
	for i := range opts {
		opts[i] = "opcion"
	}
	raw, _ := json.Marshal(map[string]any{"question": "vale?", "options": opts})
	if _, isErr := a.toolQuestion(raw); !isErr {
		t.Fatal("demasiadas options aceptadas")
	}
	// Fila directa y dos respuestas con el mismo token.
	token := "token-pregunta-prueba"
	_, err := a.store.db.Exec(`INSERT INTO questions(question,options,token_hash,status,expires,created)
		VALUES('vale?','[]',?,'pendiente',?,?)`, hashToken(token), time.Now().Add(time.Hour).Unix(), time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	responder := func(answer string) int {
		req := httptest.NewRequest(http.MethodPost, "/question/"+token,
			strings.NewReader("answer="+answer))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.SetPathValue("token", token)
		rec := httptest.NewRecorder()
		a.questionSubmit(rec, req)
		return rec.Code
	}
	if code := responder("primera"); code != http.StatusOK {
		t.Fatalf("primera respuesta: HTTP %d", code)
	}
	if code := responder("segunda"); code != http.StatusGone {
		t.Fatalf("segunda respuesta: HTTP %d, quiero 410", code)
	}
	var answer string
	_ = a.store.db.QueryRow(`SELECT answer FROM questions WHERE question='vale?'`).Scan(&answer)
	if answer != "primera" {
		t.Fatalf("respuesta pisada: %q", answer)
	}
}

// CI: actions por SHA y permisos minimos.
func TestWorkflowSHA(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(".github", "workflows", "build.yml"))
	if err != nil {
		t.Fatal(err)
	}
	uses := regexp.MustCompile(`uses: (\S+)`).FindAllStringSubmatch(string(data), -1)
	if len(uses) == 0 {
		t.Fatal("sin actions")
	}
	sha := regexp.MustCompile(`^actions/[a-z-]+@[0-9a-f]{40}$`)
	for _, u := range uses {
		if !sha.MatchString(u[1]) {
			t.Fatalf("action sin SHA: %s", u[1])
		}
	}
	for _, quiero := range []string{"persist-credentials: false", "permissions:", "contents: read", "contents: write"} {
		if !strings.Contains(string(data), quiero) {
			t.Fatalf("workflow sin %q", quiero)
		}
	}
}

// SSE tras proxy: no-transform para que el proxy no comprima (y
// bufferice) el flujo de la terminal. Verificado con cloudflared
// real: el quick tunnel bufferiza ~128 KiB (limitacion documentada
// de Cloudflare, no del servidor); con dominio propio el flujo debe
// llegar sin transformar.
func TestTermSSESinTransformar(t *testing.T) {
	s := &termSession{id: "s1", estado: termTerminada,
		subs: map[chan termChunk]struct{}{}, done: make(chan struct{}),
		inputSeq: map[string]int64{}}
	m := &termManager{all: map[string]*termSession{"s1": s}}
	req := httptest.NewRequest(http.MethodGet, "/terminal/sesiones/s1/flujo", nil)
	req.SetPathValue("id", "s1")
	rec := httptest.NewRecorder()
	m.stream(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("SSE: HTTP %d", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type %q", ct)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-transform") {
		t.Fatalf("Cache-Control sin no-transform: %q", cc)
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Fatal("falta X-Accel-Buffering: no")
	}
	if !strings.Contains(rec.Body.String(), "event: hola") {
		t.Fatalf("sin hola: %q", rec.Body.String())
	}
}
