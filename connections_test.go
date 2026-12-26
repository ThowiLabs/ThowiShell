package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func extractCSRF(body string) string {
	i := strings.Index(body, `name="_csrf" value="`)
	if i < 0 {
		return ""
	}
	rest := body[i+len(`name="_csrf" value="`):]
	return rest[:strings.Index(rest, `"`)]
}

func registerClient(t *testing.T, srv *httptest.Server, name string) string {
	t.Helper()
	reg, _ := json.Marshal(map[string]any{
		"client_name": name, "redirect_uris": []string{"http://127.0.0.1:9999/callback"}})
	resp, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(string(reg)))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %v %v", resp, err)
	}
	defer resp.Body.Close()
	var client map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&client)
	return client["client_id"].(string)
}

// authorizeFlow recorre autorizar (con nombre) + token y devuelve
// access y refresh. connName vacio simula enviar sin nombre.
func authorizeFlow(t *testing.T, srv *httptest.Server, c *http.Client, clientID, connName string) (string, string, int) {
	t.Helper()
	verifier := "verificador-de-prueba-0123456789-abcdefghij"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	authURL := srv.URL + "/oauth/authorize?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"}, "scope": {"root"},
	}.Encode()
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	noFollow := &http.Client{Jar: c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noFollow.PostForm(srv.URL+"/oauth/authorize", url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"},
		"decision": {"allow"}, "_csrf": {extractCSRF(string(body))},
		"connection_name": {connName},
	})
	if err != nil {
		t.Fatal(err)
	}
	loc := resp.Header.Get("Location")
	status := resp.StatusCode
	resp.Body.Close()
	u, _ := url.Parse(loc)
	code := u.Query().Get("code")
	if code == "" {
		return "", "", status
	}
	resp, err = http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"authorization_code"}, "code": {code}, "client_id": {clientID},
		"redirect_uri": {"http://127.0.0.1:9999/callback"}, "code_verifier": {verifier},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tokens map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tokens)
	access, _ := tokens["access_token"].(string)
	refresh, _ := tokens["refresh_token"].(string)
	return access, refresh, status
}

func TestConexionesOAuthConNombre(t *testing.T) {
	a, srv := testApp(t)
	c := loginClient(t, srv)
	clientID := registerClient(t, srv, "ChatGPT")

	// La pantalla de autorizar pide nombre prellenado con el cliente.
	verifier := "verificador-de-prueba-0123456789-abcdefghij"
	sum := sha256.Sum256([]byte(verifier))
	authURL := srv.URL + "/oauth/authorize?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"},
	}.Encode()
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `name="connection_name" value="ChatGPT"`) {
		t.Fatal("autorizar debe pedir nombre prellenado con el cliente")
	}

	// Sin nombre no autoriza.
	if access, _, status := authorizeFlow(t, srv, c, clientID, "  "); access != "" || status != http.StatusBadRequest {
		t.Fatalf("sin nombre debe rechazar: access=%q status=%d", access, status)
	}

	// Con nombre personalizado: flujo completo y aparece en Conexiones.
	access, refresh, _ := authorizeFlow(t, srv, c, clientID, "ChatGPT de Yahir")
	if access == "" || !a.store.validBearer(access) {
		t.Fatal("access token debe validar")
	}
	resp, err = c.Get(srv.URL + "/connections")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"<h1>Conexiones</h1>", "ChatGPT de Yahir", "ChatGPT", "Activa", "data-confirm-client="} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("Conexiones debe contener %q", want)
		}
	}
	csrf := extractCSRF(string(body))

	// Renombrar desde el panel.
	resp, err = c.PostForm(srv.URL+"/connections/rename", url.Values{
		"_csrf": {csrf}, "client_id": {clientID}, "name": {"Mi ChatGPT"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	resp, err = c.Get(srv.URL + "/connections")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Mi ChatGPT") {
		t.Fatal("renombrar debe reflejarse")
	}
	csrf = extractCSRF(string(body))

	// Eliminar revoca access y refresh de inmediato.
	resp, err = c.PostForm(srv.URL+"/connections/revoke", url.Values{
		"_csrf": {csrf}, "client_id": {clientID}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if a.store.validBearer(access) {
		t.Fatal("access token revocado no debe validar")
	}
	resp, err = http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		t.Fatal("refresh revocado no debe emitir tokens")
	}
	resp, err = c.Get(srv.URL + "/connections")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if strings.Contains(string(body), "Mi ChatGPT") || !strings.Contains(string(body), "Sin conexiones") {
		t.Fatal("la conexion eliminada debe desaparecer de la lista")
	}

	// Reconectar pide nombre otra vez, prellenado con el anterior.
	resp, err = c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `name="connection_name" value="Mi ChatGPT"`) {
		t.Fatal("al reconectar debe pedir nombre prellenado con el anterior")
	}
	access2, _, _ := authorizeFlow(t, srv, c, clientID, "ChatGPT otra vez")
	if access2 == "" || !a.store.validBearer(access2) {
		t.Fatal("reconectar con nombre debe funcionar")
	}
}

func TestMigracionConexionesBDVieja(t *testing.T) {
	path := filepath.Join(t.TempDir(), "vieja.db")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	_, err = db.Exec(`
CREATE TABLE oauth_clients (client_id TEXT PRIMARY KEY, name TEXT, redirect_uris TEXT NOT NULL, created INTEGER NOT NULL);
CREATE TABLE oauth_tokens (token_hash TEXT PRIMARY KEY, kind TEXT NOT NULL, client_id TEXT NOT NULL, expires INTEGER NOT NULL);
INSERT INTO oauth_clients VALUES('cliente-viejo','Muse','["https://example.com/cb"]',` +
		itoa(now-1000) + `);
INSERT INTO oauth_tokens VALUES('` + hashToken("token-viejo") + `','access','cliente-viejo',` + itoa(now+3600) + `);`)
	if err != nil {
		t.Fatal(err)
	}
	db.Close()

	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	a := &app{store: st}
	conns := a.listConnections()
	if len(conns) != 1 || conns[0].Name != "Muse" || !conns[0].Active {
		t.Fatalf("migracion debe conservar la conexion viva: %+v", conns)
	}
	if !st.validBearer("token-viejo") {
		t.Fatal("el token de la BD vieja debe seguir valido tras migrar")
	}
}

func TestNotaConexion(t *testing.T) {
	note, ok := parseNote("  cuenta del trabajo, pruebas  ")
	if !ok || note != "cuenta del trabajo, pruebas" {
		t.Fatalf("parseNote: %q %v", note, ok)
	}
	if _, ok := parseNote(strings.Repeat("x", 81)); ok {
		t.Fatal("nota larga debe fallar")
	}
	if got := decodeNote(`["trabajo","pruebas"]`); got != "trabajo, pruebas" {
		t.Fatalf("nota vieja JSON: %q", got)
	}
	a, srv := testApp(t)
	c := loginClient(t, srv)
	clientID := registerClient(t, srv, "Muse")
	if access, _, _ := authorizeFlow(t, srv, c, clientID, "Mi Muse"); access == "" {
		t.Fatal("autorizar")
	}
	resp, _ := c.Get(srv.URL + "/connections")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	csrf := extractCSRF(string(body))
	resp, _ = c.PostForm(srv.URL+"/connections/rename", url.Values{"_csrf": {csrf}, "client_id": {clientID}, "name": {"Mi Muse"}, "note": {"cuenta del trabajo"}})
	resp.Body.Close()
	conns := a.listConnections()
	if len(conns) != 1 || conns[0].Note != "cuenta del trabajo" {
		t.Fatalf("nota guardada: %+v", conns)
	}
	resp, _ = c.Get(srv.URL + "/connections?note=inexistente")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Mi Muse") {
		t.Fatal("chip de nota debe mostrarse sin filtrar")
	}
	if strings.Contains(string(body), "/connections?note=") {
		t.Fatal("chip de nota no debe ser enlace de filtro")
	}
}

func TestAutorizarConNotaYChipJuntoAlNombre(t *testing.T) {
	_, srv := testApp(t)
	c := loginClient(t, srv)
	clientID := registerClient(t, srv, "ClienteNota")
	verifier := "verificador-de-prueba-0123456789-abcdefghij"
	sum := sha256.Sum256([]byte(verifier))
	challenge := base64.RawURLEncoding.EncodeToString(sum[:])
	authURL := srv.URL + "/oauth/authorize?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"}, "scope": {"root"},
	}.Encode()
	resp, err := c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), `name="connection_note"`) || !strings.Contains(string(body), "Nota (opcional)") {
		t.Fatal("autorizar debe pedir nota opcional")
	}
	if strings.Contains(string(body), "Etiquetas") {
		t.Fatal("autorizar no debe hablar de etiquetas")
	}
	noFollow := &http.Client{Jar: c.Jar, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err = noFollow.PostForm(srv.URL+"/oauth/authorize", url.Values{
		"client_id": {clientID}, "redirect_uri": {"http://127.0.0.1:9999/callback"},
		"response_type": {"code"}, "code_challenge": {challenge},
		"code_challenge_method": {"S256"}, "state": {"xyz"}, "scope": {"root"},
		"decision": {"allow"}, "_csrf": {extractCSRF(string(body))},
		"connection_name": {"Cliente con nota"}, "connection_note": {"cuenta del trabajo"},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("autorizar con nota: status %d", resp.StatusCode)
	}
	resp, err = c.Get(srv.URL + "/connections")
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	if !strings.Contains(html, `Cliente con nota<span class="note-chip"><span class="chip">cuenta del trabajo</span></span>`) {
		t.Fatal("la nota debe salir junto al nombre como chip, no abajo")
	}
	if strings.Contains(html, "/connections?note=") || strings.Contains(html, "/connections?tag=") || strings.Contains(html, "tag-filter") {
		t.Fatal("la nota es solo visual: sin enlace ni filtro")
	}
}
