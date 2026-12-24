package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func reqFrom(remote string, headers map[string]string) *http.Request {
	r := httptest.NewRequest("POST", "/login", nil)
	r.RemoteAddr = remote
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	return r
}

func TestClientIPProxy(t *testing.T) {
	auto, _ := parseProxyTrust("auto")
	l := &loginLimiter{trust: auto}
	cases := []struct {
		name    string
		remote  string
		headers map[string]string
		want    string
	}{
		{"directa publica ignora XFF falsificado", "203.0.113.9:5000",
			map[string]string{"X-Forwarded-For": "1.2.3.4"}, "203.0.113.9"},
		{"directa publica ignora CF falsificado", "203.0.113.9:5000",
			map[string]string{"CF-Connecting-IP": "1.2.3.4"}, "203.0.113.9"},
		{"proxy loopback usa XFF", "127.0.0.1:5000",
			map[string]string{"X-Forwarded-For": "198.51.100.7"}, "198.51.100.7"},
		{"privado sin declarar no es proxy", "172.17.0.1:5000",
			map[string]string{"X-Forwarded-For": "198.51.100.7"}, "172.17.0.1"},
		{"cadena: cliente inyectado a la izquierda no se esconde", "127.0.0.1:5000",
			map[string]string{"X-Forwarded-For": "1.1.1.1, 198.51.100.7"}, "198.51.100.7"},
		{"cloudflare tras proxy", "127.0.0.1:5000",
			map[string]string{"CF-Connecting-IP": "198.51.100.8", "X-Forwarded-For": "10.0.0.2"}, "198.51.100.8"},
		{"x-real-ip tras proxy loopback", "127.0.0.1:5000",
			map[string]string{"X-Real-IP": "198.51.100.9"}, "198.51.100.9"},
		{"LAN no suplanta con x-real-ip", "192.168.1.1:5000",
			map[string]string{"X-Real-IP": "198.51.100.9"}, "192.168.1.1"},
		{"forwarded tras proxy", "127.0.0.1:5000",
			map[string]string{"Forwarded": "for=198.51.100.10;proto=https"}, "198.51.100.10"},
		{"LAN directa sin cabeceras", "192.168.1.50:5000", nil, "192.168.1.50"},
		{"XFF invalido cae a la conexion", "127.0.0.1:5000",
			map[string]string{"X-Forwarded-For": "basura"}, "127.0.0.1"},
	}
	for _, c := range cases {
		if got := l.clientIP(reqFrom(c.remote, c.headers)); got != c.want {
			t.Errorf("%s: clientIP=%s, quiero %s", c.name, got, c.want)
		}
	}

	nunca, _ := parseProxyTrust("nunca")
	l = &loginLimiter{trust: nunca}
	if got := l.clientIP(reqFrom("127.0.0.1:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"})); got != "127.0.0.1" {
		t.Errorf("nunca: clientIP=%s", got)
	}
	siempre, _ := parseProxyTrust("siempre")
	l = &loginLimiter{trust: siempre}
	if got := l.clientIP(reqFrom("203.0.113.9:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"})); got != "198.51.100.7" {
		t.Errorf("siempre: clientIP=%s", got)
	}
	lista, err := parseProxyTrust("203.0.113.0/24, 198.51.100.1")
	if err != nil {
		t.Fatal(err)
	}
	l = &loginLimiter{trust: lista}
	if got := l.clientIP(reqFrom("203.0.113.9:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"})); got != "198.51.100.7" {
		t.Errorf("lista confiable: clientIP=%s", got)
	}
	if got := l.clientIP(reqFrom("192.0.2.9:5000", map[string]string{"X-Forwarded-For": "198.51.100.7"})); got != "192.0.2.9" {
		t.Errorf("lista no confiable: clientIP=%s", got)
	}
	if _, err := parseProxyTrust("cualquier-cosa"); err == nil {
		t.Error("TRUST_PROXY invalido debe dar error")
	}
}

func testLimiter(t *testing.T) (*loginLimiter, *time.Time) {
	t.Helper()
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	auto, _ := parseProxyTrust("auto")
	l := newLoginLimiter(st, auto)
	now := time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC)
	l.now = func() time.Time { return now }
	return l, &now
}

func TestLoginRateLimitBloqueoProgresivo(t *testing.T) {
	l, now := testLimiter(t)
	ip, user := "198.51.100.7", "admin"
	for i := 1; i < loginMaxUserIP; i++ {
		if d := l.recordFail(ip, user); d != 0 {
			t.Fatalf("fallo %d no debe bloquear aun: %v", i, d)
		}
	}
	if d := l.recordFail(ip, user); d != time.Minute {
		t.Fatalf("5o fallo debe bloquear 1m, dio %v", d)
	}
	if retry, blocked := l.retryAfter(ip, user); !blocked || retry <= 0 || retry > time.Minute {
		t.Fatalf("debe estar bloqueado <=1m: %v %v", retry, blocked)
	}
	// Otro usuario desde la misma IP aun no esta bloqueado por IP+usuario.
	if _, blocked := l.retryAfter(ip, "otro"); blocked {
		t.Fatal("otro usuario no debe heredar el bloqueo IP+usuario")
	}
	// Expira el bloqueo y el siguiente nivel es 5 minutos.
	*now = now.Add(61 * time.Second)
	if _, blocked := l.retryAfter(ip, user); blocked {
		t.Fatal("el bloqueo debe expirar")
	}
	var d time.Duration
	for i := 0; i < loginMaxUserIP; i++ {
		d = l.recordFail(ip, user)
	}
	if d != 5*time.Minute {
		t.Fatalf("segundo bloqueo debe ser 5m, dio %v", d)
	}
	// Exito limpia contadores y nivel.
	l.recordSuccess(ip, user)
	if _, blocked := l.retryAfter(ip, user); blocked {
		t.Fatal("exito debe limpiar el bloqueo")
	}
	for i := 0; i < loginMaxUserIP; i++ {
		d = l.recordFail(ip, user)
	}
	if d != time.Minute {
		t.Fatalf("tras exito el nivel vuelve a 1m, dio %v", d)
	}
}

func TestLoginRateLimitPorIP(t *testing.T) {
	l, _ := testLimiter(t)
	ip := "198.51.100.20"
	var d time.Duration
	// 20 fallos repartidos entre usuarios: bloquea la IP entera.
	for i := 0; i < loginMaxIP; i++ {
		d = l.recordFail(ip, "usuario"+string(rune('a'+i%5)))
	}
	if d != time.Minute {
		t.Fatalf("20 fallos por IP deben bloquear 1m, dio %v", d)
	}
	if _, blocked := l.retryAfter(ip, "cualquiera"); !blocked {
		t.Fatal("la IP bloqueada debe aplicar a cualquier usuario")
	}
}

func TestLogin429YRetryAfter(t *testing.T) {
	_, srv := testApp(t)
	var last *http.Response
	for i := 0; i < loginMaxUserIP; i++ {
		resp, err := http.PostForm(srv.URL+"/login", url.Values{"user": {"admin"}, "pass": {"mal"}})
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		last = resp
	}
	if last.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("tras %d fallos quiero 429, dio %d", loginMaxUserIP, last.StatusCode)
	}
	if last.Header.Get("Retry-After") == "" {
		t.Fatal("429 debe llevar Retry-After")
	}
	// Ni con la contrasena buena se entra durante el bloqueo.
	resp, err := http.PostForm(srv.URL+"/login", url.Values{"user": {"admin"}, "pass": {"secreto"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("bloqueado debe seguir 429, dio %d", resp.StatusCode)
	}
}

func TestLogoutPideConfirmacion(t *testing.T) {
	_, srv := testApp(t)
	c := loginClient(t, srv)
	resp, err := c.Get(srv.URL + "/tokens")
	if err != nil {
		t.Fatal(err)
	}
	body := make([]byte, 1<<20)
	n, _ := resp.Body.Read(body)
	resp.Body.Close()
	html := string(body[:n])
	for _, want := range []string{`data-confirm-action="/logout"`, "Cerrar sesion", "confirm-dialog", `id="userMenuToggle"`, `id="userMenu"`, `href="/account"`} {
		if !strings.Contains(html, want) {
			t.Errorf("panel sin %q", want)
		}
	}
	if strings.Contains(html, `<a href="/account"><svg`) && strings.Count(html, `href="/account"`) != 1 {
		t.Error("Cuenta debe estar solo en el dropdown de usuario")
	}
	if strings.Contains(html, "confirm(") {
		t.Error("no debe usar confirm() nativo")
	}
}
