package main

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
)

var csrfRe = regexp.MustCompile(`name="_csrf" value="([^"]+)"`)

func accountCSRF(t *testing.T, c *http.Client, srv *httptest.Server) string {
	t.Helper()
	resp, err := c.Get(srv.URL + "/account")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Cambiar contrasena") ||
		!strings.Contains(string(body), "data-confirm-submit") {
		t.Fatalf("pagina Cuenta: %d %s", resp.StatusCode, body)
	}
	m := csrfRe.FindSubmatch(body)
	if m == nil {
		t.Fatal("sin csrf en Cuenta")
	}
	return string(m[1])
}

func postPassword(t *testing.T, c *http.Client, srv *httptest.Server, csrf, current, nueva, repeat string) (int, string) {
	t.Helper()
	resp, err := c.PostForm(srv.URL+"/account/password", url.Values{
		"_csrf": {csrf}, "current": {current}, "new": {nueva}, "repeat": {repeat},
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return resp.StatusCode, string(body)
}

func TestCambiarContrasena(t *testing.T) {
	a, srv := testApp(t)
	c := loginClient(t, srv)
	otro := loginClient(t, srv) // segunda sesion: debe cerrarse
	if err := a.saveSecret(0, "PERM_PRUEBA", "permanente", "", "valor-secreto"); err != nil {
		t.Fatal(err)
	}
	// Viejo de contrasena sin migrar: el cambio lo migra.
	insertLegacyPermanente(t, a, "PERM_VIEJO", "secreto", "valor-viejo")
	csrf := accountCSRF(t, c, srv)

	if code, body := postPassword(t, c, srv, csrf, "mala", "nueva-clave-1", "nueva-clave-1"); code != http.StatusUnauthorized ||
		!strings.Contains(body, "actual no es correcta") || !strings.Contains(body, "data-modal-open") {
		t.Fatalf("actual incorrecta: %d %s", code, body)
	}
	if code, body := postPassword(t, c, srv, csrf, "secreto", "nueva-clave-1", "otra-clave-22"); code != http.StatusBadRequest ||
		!strings.Contains(body, "no coinciden") {
		t.Fatalf("repeticion distinta: %d %s", code, body)
	}
	if code, body := postPassword(t, c, srv, csrf, "secreto", "corta", "corta"); code != http.StatusBadRequest {
		t.Fatalf("nueva corta: %d %s", code, body)
	}
	if code, body := postPassword(t, c, srv, csrf, "secreto", "nueva-clave-1", "nueva-clave-1"); code != http.StatusOK ||
		!strings.Contains(body, "Contrasena cambiada") {
		t.Fatalf("cambio correcto: %d %s", code, body)
	}
	// La sesion actual sigue; la otra quedo cerrada.
	resp, _ := otro.Get(srv.URL + "/account")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Entrar") {
		t.Fatal("la otra sesion debe estar cerrada")
	}
	// Login: la vieja no, la nueva si.
	jar, _ := cookiejar.New(nil)
	nuevo := &http.Client{Jar: jar}
	resp, _ = nuevo.PostForm(srv.URL+"/login", url.Values{"user": {"admin"}, "pass": {"secreto"}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("login con la vieja debe fallar: %d", resp.StatusCode)
	}
	resp, _ = nuevo.PostForm(srv.URL+"/login", url.Values{"user": {"admin"}, "pass": {"nueva-clave-1"}})
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Dashboard") {
		t.Fatalf("login con la nueva: %d", resp.StatusCode)
	}
	// Permanentes ya no dependen de la contrasena: sin clave en
	// memoria siguen usables, y el viejo quedo migrado en el cambio.
	a.secretsMu.Lock()
	a.permKey = nil
	a.secretsMu.Unlock()
	b := &app{cfg: a.cfg, store: a.store}
	if v, err := b.secretValue("PERM_PRUEBA"); err != nil || v != "valor-secreto" {
		t.Fatalf("secreto tras cambio sin login: %q %v", v, err)
	}
	if v, err := b.secretValue("PERM_VIEJO"); err != nil || v != "valor-viejo" {
		t.Fatalf("viejo migrado en el cambio: %q %v", v, err)
	}
}
