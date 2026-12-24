package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TS-01: la reserva cuenta la concurrencia contra el tope.
func TestReservaLoginConcurrencia(t *testing.T) {
	l, _ := testLimiter(t)
	ip, user := "198.51.100.7", "admin"
	for i := 0; i < loginMaxUserIP; i++ {
		if _, blocked := l.reserve(ip, user); blocked {
			t.Fatalf("reserva %d no debe bloquear", i+1)
		}
	}
	if retry, blocked := l.reserve(ip, user); !blocked || retry <= 0 {
		t.Fatalf("la rafaga debe bloquear al pasar el tope: %v %v", retry, blocked)
	}
	// Al terminar en fallo quedan registrados y el bloqueo persiste.
	var d time.Duration
	for i := 0; i < loginMaxUserIP; i++ {
		d = l.finishFail(ip, user)
	}
	if d != time.Minute {
		t.Fatalf("5 fallos deben bloquear 1m, dio %v", d)
	}
	if _, blocked := l.reserve(ip, user); !blocked {
		t.Fatal("tras los fallos debe seguir bloqueado")
	}
}

// TS-01: contador por cuenta, rotar IP no lo anula.
func TestRateLimitPorCuenta(t *testing.T) {
	l, _ := testLimiter(t)
	for i := 0; i < loginMaxAccount; i++ {
		l.recordFail(fmt.Sprintf("198.51.100.%d", i+1), "admin")
	}
	if _, blocked := l.retryAfter("203.0.113.99", "admin"); !blocked {
		t.Fatal("30 fallos de la cuenta deben bloquear desde cualquier IP")
	}
	if _, blocked := l.retryAfter("203.0.113.99", "otro"); blocked {
		t.Fatal("otra cuenta no hereda el bloqueo")
	}
}

// TS-01: semaforo de Argon2 acota la concurrencia.
func TestSemaforoArgon(t *testing.T) {
	var releases []func()
	for i := 0; i < cap(argonSem); i++ {
		rel, ok := acquireArgon(0)
		if !ok {
			t.Fatalf("hueco %d debe entrar", i)
		}
		releases = append(releases, rel)
	}
	if _, ok := acquireArgon(20 * time.Millisecond); ok {
		t.Fatal("sin hueco debe devolver ocupado")
	}
	releases[0]()
	rel, ok := acquireArgon(time.Second)
	if !ok {
		t.Fatal("al liberar debe entrar")
	}
	rel()
	for _, r := range releases[1:] {
		r()
	}
}

// TS-02: en auto solo loopback es proxy; la LAN no suplanta.
func TestProxyAutoSoloLoopback(t *testing.T) {
	auto, _ := parseProxyTrust("auto")
	l := &loginLimiter{trust: auto}
	casos := []struct{ remote, want string }{
		{"192.168.1.50:5000", "192.168.1.50"}, // LAN con CF falsificado
		{"172.17.0.1:5000", "172.17.0.1"},     // contenedor sin declarar
		{"10.0.0.5:5000", "10.0.0.5"},
		{"127.0.0.1:5000", "198.51.100.8"}, // cloudflared en loopback
		{"[::1]:5000", "198.51.100.8"},
	}
	for _, c := range casos {
		r := reqFrom(c.remote, map[string]string{"CF-Connecting-IP": "198.51.100.8"})
		if got := l.clientIP(r); got != c.want {
			t.Errorf("%s: clientIP=%s, quiero %s", c.remote, got, c.want)
		}
	}
	// CIDR exacto: /32 confia solo en ese proxy; /0 se rechaza.
	lista, err := parseProxyTrust("192.168.1.10/32")
	if err != nil {
		t.Fatal(err)
	}
	l = &loginLimiter{trust: lista}
	h := map[string]string{"X-Forwarded-For": "198.51.100.7"}
	if got := l.clientIP(reqFrom("192.168.1.10:5000", h)); got != "198.51.100.7" {
		t.Errorf("proxy exacto: %s", got)
	}
	if got := l.clientIP(reqFrom("192.168.1.11:5000", h)); got != "192.168.1.11" {
		t.Errorf("vecino del proxy no es confiable: %s", got)
	}
	if _, err := parseProxyTrust("0.0.0.0/0"); err == nil {
		t.Error("0.0.0.0/0 debe rechazarse")
	}
}

// Bajas login: open redirect con barra invertida y similares.
func TestSafeNext(t *testing.T) {
	for in, want := range map[string]string{
		"":                                  "/",
		"/":                                 "/",
		"/terminal":                         "/terminal",
		"/oauth/authorize?client_id=x":      "/oauth/authorize?client_id=x",
		"//evil.com":                        "/",
		"/\\evil.com":                       "/",
		"\\evil.com":                        "/",
		"https://evil.com":                  "/",
		"evil.com":                          "/",
		"/ok\r\nLocation: https://evil.com": "/",
	} {
		if got := safeNext(in); got != want {
			t.Errorf("safeNext(%q)=%q, quiero %q", in, got, want)
		}
	}
}

// TS-08 + login CSRF: multipart, cuerpo enorme y Origin ajeno fuera.
func TestLoginRechazos(t *testing.T) {
	_, srv := testApp(t)
	// Multipart: 400 sin tocar disco.
	resp, err := http.Post(srv.URL+"/login", "multipart/form-data; boundary=x",
		strings.NewReader("--x\r\nContent-Disposition: form-data; name=\"user\"\r\n\r\nadmin\r\n--x--\r\n"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("multipart quiero 400, dio %d", resp.StatusCode)
	}
	// Cuerpo enorme: 400.
	resp, err = http.PostForm(srv.URL+"/login", url.Values{
		"user": {"admin"}, "pass": {strings.Repeat("x", 64<<10)}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("cuerpo enorme quiero 400, dio %d", resp.StatusCode)
	}
	// Origin de otro sitio (login CSRF): 403.
	req, _ := http.NewRequest("POST", srv.URL+"/login",
		strings.NewReader("user=admin&pass=secreto"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "https://evil.example")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("origin ajeno quiero 403, dio %d", resp.StatusCode)
	}
}

// TS-04: IPs no publicas y URLs CIMD peligrosas se rechazan sin salir.
func TestCIMDAntiSSRF(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2606:4700:4700::1111": true,
		"127.0.0.1": false, "10.0.0.1": false, "172.16.0.1": false,
		"192.168.1.1": false, "100.64.0.1": false, "169.254.1.1": false,
		"192.0.2.1": false, "198.51.100.1": false, "203.0.113.1": false,
		"0.0.0.0": false, "::1": false, "fe80::1": false, "fd00::1": false,
		"::ffff:127.0.0.1": false,
	} {
		if got := isPublicIP(netip.MustParseAddr(ip)); got != want {
			t.Errorf("isPublicIP(%s)=%v, quiero %v", ip, got, want)
		}
	}
	ctx := context.Background()
	for _, id := range []string{
		"https://127.0.0.1/meta.json",
		"https://10.0.0.5/meta.json",
		"https://[::1]/meta.json",
		"https://example.com:8443/meta.json",
		"https://user@example.com/meta.json",
		"http://example.com/meta.json",
	} {
		if _, err := fetchCIMD(ctx, id); err == nil {
			t.Errorf("fetchCIMD(%s) debe fallar", id)
		}
	}
	// localhost resuelve a loopback: el dial lo corta (anti-rebinding).
	if _, err := cimdDial(ctx, "tcp", "localhost:443"); err == nil {
		t.Error("cimdDial a localhost debe fallar")
	}
}

// TS-04: sin sesion, authorize va al login antes de descargar CIMD.
func TestAuthorizeLoginAntesDeCIMD(t *testing.T) {
	_, srv := testApp(t)
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	u := srv.URL + "/oauth/authorize?client_id=" +
		url.QueryEscape("https://127.0.0.1/meta.json") +
		"&redirect_uri=" + url.QueryEscape("https://example.com/cb") +
		"&response_type=code&code_challenge=x&code_challenge_method=S256"
	resp, err := c.Get(u)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther ||
		!strings.HasPrefix(resp.Header.Get("Location"), "/login?next=") {
		t.Fatalf("quiero redirect a login, dio %d %q",
			resp.StatusCode, resp.Header.Get("Location"))
	}
}

// TS-07: tasa de registro, cota y caducidad de no autorizados.
func TestOAuthRegistroLimites(t *testing.T) {
	a, srv := testApp(t)
	// Tasa por IP.
	for i := 0; i < oauthRegisterPerIP; i++ {
		if !a.oauthRateAllow("register", "198.51.100.1",
			oauthRegisterPerIP, oauthRegisterGlobal, time.Hour) {
			t.Fatalf("registro %d debe pasar", i+1)
		}
	}
	if a.oauthRateAllow("register", "198.51.100.1",
		oauthRegisterPerIP, oauthRegisterGlobal, time.Hour) {
		t.Fatal("pasada la tasa debe rechazar")
	}
	// Caducidad: no autorizado viejo fuera, autorizado viejo se queda.
	old := time.Now().Add(-oauthClientTTL - time.Hour).Unix()
	_, _ = a.store.db.Exec(`INSERT INTO oauth_clients(client_id,name,redirect_uris,created,authorized)
		VALUES('viejo-sin','x','[]',?,0),('viejo-con','x','[]',?,?)`, old, old, old)
	a.cleanupOAuthClients()
	if _, ok := a.loadClient("viejo-sin"); ok {
		t.Error("cliente sin autorizar caducado debe borrarse")
	}
	if _, ok := a.loadClient("viejo-con"); !ok {
		t.Error("cliente autorizado no debe borrarse")
	}
	// Cota de no autorizados: registro responde 429.
	now := time.Now().Unix()
	for i := 0; i < oauthMaxUnauthorized; i++ {
		_, _ = a.store.db.Exec(`INSERT INTO oauth_clients(client_id,name,redirect_uris,created)
			VALUES(?,?,?,?)`, fmt.Sprintf("relleno-%d", i), "x", "[]", now)
	}
	resp, err := http.Post(srv.URL+"/oauth/register", "application/json",
		strings.NewReader(`{"client_name":"x","redirect_uris":["https://example.com/cb"]}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("cota llena quiero 429, dio %d", resp.StatusCode)
	}
	// Metadata abusiva: demasiadas URIs.
	if validClientMetadata("x", make([]string, oauthMaxRedirectURIs+1)) {
		t.Error("demasiadas redirect_uris debe ser invalido")
	}
	if validClientMetadata(strings.Repeat("x", oauthMaxNameLen+1),
		[]string{"https://example.com/cb"}) {
		t.Error("nombre enorme debe ser invalido")
	}
}

// TS-30: CSP con nonce que casa con el script inline, anti-frame y
// HSTS solo en https.
func TestCabecerasSeguridad(t *testing.T) {
	a, srv := testApp(t)
	resp, err := http.Get(srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csp := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'self'", "frame-ancestors 'none'",
		"object-src 'none'", "script-src 'self' 'nonce-",
		"style-src 'self' 'unsafe-inline'"} { // xterm inyecta <style> con colores ANSI
		if !strings.Contains(csp, want) {
			t.Errorf("CSP sin %q: %s", want, csp)
		}
	}
	nonce := strings.Split(strings.Split(csp, "'nonce-")[1], "'")[0]
	if !strings.Contains(string(body), `<script nonce="`+nonce+`">`) {
		t.Error("el script del tema debe llevar el nonce de la CSP")
	}
	if resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Error("falta X-Frame-Options DENY")
	}
	if resp.Header.Get("Strict-Transport-Security") != "" {
		t.Error("HSTS no debe ir en http")
	}
	// Con APP_URL https si va HSTS.
	a.cfg.AppURL = "https://shell.example.com"
	req := httptest.NewRequest("GET", "/login", nil)
	req.Host = "shell.example.com"
	rec := httptest.NewRecorder()
	a.routes().ServeHTTP(rec, req)
	if rec.Header().Get("Strict-Transport-Security") == "" {
		t.Error("HSTS debe ir con APP_URL https")
	}
}
