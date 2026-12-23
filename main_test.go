package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArgon2id(t *testing.T) {
	h := hashPassword("secreto")
	if !strings.HasPrefix(h, "$argon2id$") || !verifyPassword("secreto", h) || verifyPassword("otro", h) {
		t.Fatalf("argon2id no verifica: %s", h)
	}
}

func TestConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, ".env")
	_ = os.WriteFile(env, []byte("USER=delenv\nPASS=passenv\nPORT=9001\n"), 0o600)
	t.Setenv("USER", "root") // USER ambiente no debe pisar el .env
	cfg, err := loadConfig([]string{"-env", env})
	if err != nil || cfg.User != "delenv" || cfg.Port != 9001 {
		t.Fatalf("desde .env: %+v %v", cfg, err)
	}
	t.Setenv("PORT", "9002")
	cfg, _ = loadConfig([]string{"-env", env, "-port", "9003"})
	if cfg.Port != 9003 {
		t.Fatalf("argumento debe ganar: %+v", cfg)
	}
	cfg, _ = loadConfig([]string{"-env", filepath.Join(dir, "nope")})
	if cfg.Port != 9002 {
		t.Fatalf("entorno debe ganar al defecto: %+v", cfg)
	}
}

func testApp(t *testing.T) (*app, *httptest.Server) {
	t.Helper()
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.upsertAdmin("admin", "secreto"); err != nil {
		t.Fatal(err)
	}
	auto, _ := parseProxyTrust("auto")
	a := &app{cfg: config{Port: 8080, TrustProxy: "auto"}, store: st, limit: newLoginLimiter(st, auto)}
	a.term = newTermManager(st, t.TempDir(), t.TempDir(), "", 7)
	srv := httptest.NewServer(a.routes())
	t.Cleanup(srv.Close)
	return a, srv
}

func loginClient(t *testing.T, srv *httptest.Server) *http.Client {
	t.Helper()
	jar, _ := cookiejar.New(nil)
	c := &http.Client{Jar: jar}
	resp, err := c.PostForm(srv.URL+"/login", url.Values{"user": {"admin"}, "pass": {"secreto"}})
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %v %v", resp, err)
	}
	resp.Body.Close()
	return c
}

func TestLoginYTerminalAuth(t *testing.T) {
	_, srv := testApp(t)
	resp, _ := http.Get(srv.URL + "/")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Entrar") {
		t.Fatal("sin sesion debe ir al login")
	}
	c := loginClient(t, srv)
	// Tras login, la raiz es el Dashboard (ya no la terminal).
	resp, _ = c.Get(srv.URL + "/")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "<h1>Dashboard</h1>") ||
		!strings.Contains(string(body), `id="t-clientes"`) ||
		!strings.Contains(string(body), "dashboard.js?v=") ||
		!strings.Contains(string(body), "app.css?v=") ||
		!strings.Contains(string(body), "app.js?v=") ||
		strings.Contains(string(body), "<style>") {
		t.Fatal("la pagina principal debe ser el dashboard")
	}
	resp, _ = c.Get(srv.URL + "/terminal")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `id="term" data-csrf=`) ||
		!strings.Contains(string(body), "terminal.js?v=") {
		t.Fatal("/terminal debe montar la terminal")
	}
}

func TestDashboardTotales(t *testing.T) {
	a, srv := testApp(t)
	tok, err := a.store.createMCPToken("prueba")
	if err != nil {
		t.Fatal(err)
	}
	if !a.store.validBearer(tok) {
		t.Fatal("token recien creado debe validar y registrar uso")
	}
	// Cliente OAuth con access token vigente y usado.
	now := time.Now().Unix()
	_, _ = a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken("oauth-prueba"), "access", "cliente-1", now+3600)
	if !a.store.validBearer("oauth-prueba") {
		t.Fatal("access token OAuth debe validar")
	}
	_, _ = a.store.db.Exec(`INSERT INTO processes(name,command,pid,status,started) VALUES('p','sleep 5',123,'corriendo',?)`, now)
	_, _ = a.store.db.Exec(`INSERT INTO tunnels(name,port,proxy,desired,created) VALUES('t',9999,'x',0,?)`, now)
	c := loginClient(t, srv)
	resp, err := c.Get(srv.URL + "/dashboard.json")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var d struct {
		Totales dashboardTotals `json:"totales"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&d); err != nil {
		t.Fatal(err)
	}
	tot := d.Totales
	if tot.Tokens != 1 || tot.TokensActivos != 1 || tot.Tuneles != 1 || tot.TunelesActivos != 0 ||
		tot.Procesos != 1 || tot.ProcesosCorriendo != 1 || tot.Clientes != 2 || tot.ClientesAutorizados != 2 {
		t.Fatalf("totales inesperados: %+v", tot)
	}
}

func mcpCall(t *testing.T, srv *httptest.Server, token, method string, params any) map[string]any {
	t.Helper()
	payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(string(payload)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return out
}

func TestMCPConToken(t *testing.T) {
	a, srv := testApp(t)
	tok, err := a.store.createMCPToken("test")
	if err != nil {
		t.Fatal(err)
	}
	out := mcpCall(t, srv, tok, "tools/list", nil)
	tools := out["result"].(map[string]any)["tools"].([]any)
	if len(tools) != 38 {
		t.Fatalf("esperaba 38 herramientas: %v", out)
	}
	out = mcpCall(t, srv, tok, "tools/call", map[string]any{
		"name": "shell", "arguments": map[string]any{"command": "echo hola-thowishell"}})
	text := out["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "hola-thowishell") {
		t.Fatalf("shell: %q", text)
	}
	// Token invalido: 401.
	req, _ := http.NewRequest("POST", srv.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	req.Header.Set("Authorization", "Bearer malo")
	resp, _ := http.DefaultClient.Do(req)
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("token malo debe dar 401, dio %d", resp.StatusCode)
	}
}

func TestOAuthPKCE(t *testing.T) {
	_, srv := testApp(t)
	// Registro dinamico.
	reg, _ := json.Marshal(map[string]any{
		"client_name": "test", "redirect_uris": []string{"http://127.0.0.1:9999/callback"}})
	resp, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(string(reg)))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %v %v", resp, err)
	}
	var client map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&client)
	resp.Body.Close()
	clientID := client["client_id"].(string)

	verifier := "verificador-de-prueba-0123456789-abcdefghij"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	c := loginClient(t, srv)
	authURL := srv.URL + "/oauth/authorize?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"}, "scope": {"root"},
	}.Encode()
	resp, _ = c.Get(authURL)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Autorizar") {
		t.Fatal("debe mostrar consentimiento")
	}
	// Extrae el CSRF del formulario y aprueba sin seguir el redirect.
	csrf := ""
	if i := strings.Index(string(body), `name="_csrf" value="`); i >= 0 {
		rest := string(body)[i+len(`name="_csrf" value="`):]
		csrf = rest[:strings.Index(rest, `"`)]
	}
	noFollow := &http.Client{Jar: c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, _ = noFollow.PostForm(srv.URL+"/oauth/authorize", url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"},
		"decision": {"allow"}, "_csrf": {csrf}, "connection_name": {"Conexion de prueba"},
	})
	loc := resp.Header.Get("Location")
	resp.Body.Close()
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	if code == "" || u.Query().Get("state") != "xyz" {
		t.Fatalf("redirect sin code/state: %s", loc)
	}
	resp, _ = http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {"http://127.0.0.1:9999/callback"}, "code_verifier": {verifier},
	})
	var tokens map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tokens)
	resp.Body.Close()
	access, _ := tokens["access_token"].(string)
	if access == "" {
		t.Fatalf("sin access_token: %v", tokens)
	}
	out := mcpCall(t, srv, access, "ping", nil)
	if out["result"] == nil {
		t.Fatalf("ping con token OAuth: %v", out)
	}
	_ = time.Now
}
