package main

// Tests de la tanda 2 de la auditoria: TS-05, TS-06, TS-09,
// TS-10, TS-11, TS-12, TS-19, TS-29 y bajas (fill atomico,
// og:url sin token).

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func sessionCookieValue(t *testing.T, c *http.Client, srv *httptest.Server) string {
	t.Helper()
	u, _ := url.Parse(srv.URL)
	for _, ck := range c.Jar.Cookies(u) {
		if ck.Name == sessionCookie {
			return ck.Value
		}
	}
	t.Fatal("sin cookie de sesion")
	return ""
}

// TS-05: cambiar la contrasena revoca sesiones, OAuth y MCP y rota
// la sesion actual, con aviso en la UI.
func TestCambioContrasenaRevocaTodo(t *testing.T) {
	a, srv := testApp(t)
	c := loginClient(t, srv)
	otro := loginClient(t, srv)
	clientID := registerClient(t, srv, "Cliente")
	access, refresh, _ := authorizeFlow(t, srv, c, clientID, "Conexion")
	if access == "" || !a.store.validBearer(access) {
		t.Fatal("access token deberia valer antes del cambio")
	}
	mcpTok, err := a.store.createMCPToken("panel")
	if err != nil {
		t.Fatal(err)
	}
	// Codigo OAuth pendiente tambien debe morir.
	_, _ = a.store.db.Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,challenge,expires) VALUES(?,?,?,?,?)`,
		hashToken("codigo-pendiente"), clientID, "http://127.0.0.1:9999/callback", "x", time.Now().Add(time.Hour).Unix())
	cookieVieja := sessionCookieValue(t, c, srv)

	csrf := accountCSRF(t, c, srv)
	resp, _ := c.Get(srv.URL + "/account")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "se revocan todas las conexiones OAuth y tokens MCP") {
		t.Fatal("la UI debe avisar de la revocacion")
	}
	code, bodyStr := postPassword(t, c, srv, csrf, "secreto", "nueva-clave-2", "nueva-clave-2")
	if code != http.StatusOK || !strings.Contains(bodyStr, "se revocaron las conexiones OAuth") {
		t.Fatalf("cambio: %d %s", code, bodyStr)
	}
	if a.store.validBearer(access) {
		t.Fatal("access token OAuth sigue vivo tras el cambio")
	}
	if a.store.validBearer(mcpTok) {
		t.Fatal("token MCP sigue vivo tras el cambio")
	}
	resp, _ = http.PostForm(srv.URL+"/oauth/token", url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "client_id": {clientID}})
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("refresh tras el cambio: %d", resp.StatusCode)
	}
	var authorized, codes int
	_ = a.store.db.QueryRow(`SELECT authorized FROM oauth_clients WHERE client_id=?`, clientID).Scan(&authorized)
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM oauth_codes`).Scan(&codes)
	if authorized != 0 || codes != 0 {
		t.Fatalf("authorized=%d codes=%d, esperado 0/0", authorized, codes)
	}
	// Sesion actual rotada: cookie nueva, la vieja ya no vale, y la
	// sesion sigue funcionando con la nueva.
	cookieNueva := sessionCookieValue(t, c, srv)
	if cookieNueva == cookieVieja {
		t.Fatal("la cookie de sesion no se roto")
	}
	if a.store.sessionUser(cookieVieja) {
		t.Fatal("la cookie vieja sigue valiendo")
	}
	resp, _ = c.Get(srv.URL + "/account")
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sesion rotada no funciona: %d", resp.StatusCode)
	}
	resp, _ = otro.Get(srv.URL + "/account")
	body, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "Entrar") {
		t.Fatal("la otra sesion debe estar cerrada")
	}
}

// TS-06: el mismo codigo/refresh en paralelo solo emite una vez;
// sin autorizacion no se emite aunque queden filas.
func TestOAuthConsumoAtomico(t *testing.T) {
	a, srv := testApp(t)
	now := time.Now().Unix()
	_, _ = a.store.db.Exec(`INSERT INTO oauth_clients(client_id,name,redirect_uris,created,conn_name,authorized) VALUES('cli','C','[]',?,'C',?)`, now, now)
	verifier := "verificador-de-prueba-0123456789-abcdefghij"
	// Codigo con challenge real.
	challenge := pkceChallenge(verifier)
	_, _ = a.store.db.Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,challenge,expires) VALUES(?,?,?,?,?)`,
		hashToken("codigo-1"), "cli", "http://127.0.0.1:9999/callback", challenge, now+300)

	paralelo := func(form url.Values) int {
		var wg sync.WaitGroup
		codes := make(chan int, 8)
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				resp, err := http.PostForm(srv.URL+"/oauth/token", form)
				if err != nil {
					codes <- 0
					return
				}
				resp.Body.Close()
				codes <- resp.StatusCode
			}()
		}
		wg.Wait()
		close(codes)
		ok := 0
		for c := range codes {
			if c == http.StatusOK {
				ok++
			}
		}
		return ok
	}
	if ok := paralelo(url.Values{
		"grant_type": {"authorization_code"}, "code": {"codigo-1"}, "client_id": {"cli"},
		"redirect_uri": {"http://127.0.0.1:9999/callback"}, "code_verifier": {verifier},
	}); ok != 1 {
		t.Fatalf("codigo en paralelo: %d exitos, esperado 1", ok)
	}
	var n int
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM oauth_tokens WHERE client_id='cli'`).Scan(&n)
	if n != 2 {
		t.Fatalf("tokens emitidos: %d, esperado 2 (access+refresh)", n)
	}
	// Refresh en paralelo: tambien una sola vez.
	_, _ = a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken("refresh-1"), "refresh", "cli", now+3600)
	if ok := paralelo(url.Values{
		"grant_type": {"refresh_token"}, "refresh_token": {"refresh-1"}, "client_id": {"cli"},
	}); ok != 1 {
		t.Fatalf("refresh en paralelo: %d exitos, esperado 1", ok)
	}
	// Revocado pero con filas residuales: no resucita.
	_, _ = a.store.db.Exec(`UPDATE oauth_clients SET authorized=0 WHERE client_id='cli'`)
	_, _ = a.store.db.Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,challenge,expires) VALUES(?,?,?,?,?)`,
		hashToken("codigo-2"), "cli", "http://127.0.0.1:9999/callback", challenge, now+300)
	_, _ = a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken("refresh-2"), "refresh", "cli", now+3600)
	for _, form := range []url.Values{
		{"grant_type": {"authorization_code"}, "code": {"codigo-2"}, "client_id": {"cli"},
			"redirect_uri": {"http://127.0.0.1:9999/callback"}, "code_verifier": {verifier}},
		{"grant_type": {"refresh_token"}, "refresh_token": {"refresh-2"}, "client_id": {"cli"}},
	} {
		resp, _ := http.PostForm(srv.URL+"/oauth/token", form)
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("sin autorizacion no debe emitir: %d", resp.StatusCode)
		}
	}
	// Revocacion completa en una transaccion.
	_, _ = a.store.db.Exec(`UPDATE oauth_clients SET authorized=? WHERE client_id='cli'`, now)
	req := httptest.NewRequest("POST", "/connections/revoke", strings.NewReader("client_id=cli"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	a.revokeConnection(httptest.NewRecorder(), req)
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM oauth_tokens WHERE client_id='cli'`).Scan(&n)
	var authorized int
	_ = a.store.db.QueryRow(`SELECT authorized FROM oauth_clients WHERE client_id='cli'`).Scan(&authorized)
	if n != 0 || authorized != 0 {
		t.Fatalf("tras revocar: tokens=%d authorized=%d", n, authorized)
	}
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// TS-09: el consentimiento muestra destino, client_id y que el
// nombre no esta verificado.
func TestConsentimientoMuestraDestino(t *testing.T) {
	_, srv := testApp(t)
	c := loginClient(t, srv)
	reg, _ := json.Marshal(map[string]any{
		"client_name": "ChatGPT", "redirect_uris": []string{"https://atacante.example/callback"}})
	resp, err := http.Post(srv.URL+"/oauth/register", "application/json", strings.NewReader(string(reg)))
	if err != nil || resp.StatusCode != http.StatusCreated {
		t.Fatalf("register: %v %v", resp, err)
	}
	var client map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&client)
	resp.Body.Close()
	clientID := client["client_id"].(string)
	authURL := srv.URL + "/oauth/authorize?" + url.Values{
		"client_id": {clientID}, "redirect_uri": {"https://atacante.example/callback"},
		"response_type": {"code"}, "code_challenge": {"x"}, "code_challenge_method": {"S256"},
	}.Encode()
	resp, err = c.Get(authURL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"atacante.example", clientID, "no esta verificado"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("consentimiento sin %q", want)
		}
	}
}

// TS-10: puertos sensibles denegados, caducidad y aviso del relay.
func TestTunelesSensiblesYCaducidad(t *testing.T) {
	a, srv := testApp(t)
	m := a.tm()
	m.ownPort = 8080
	for _, port := range []int{22, 3306, 5432, 2375, 3389, 6379, 27017} {
		if _, err := m.createTTL("x", port, -1); err == nil || !strings.Contains(err.Error(), "denegado") {
			t.Fatalf("puerto %d deberia denegarse: %v", port, err)
		}
	}
	if rows := m.list(); len(rows) != 0 {
		t.Fatalf("no debio crear filas: %+v", rows)
	}
	if _, err := m.createTTL("x", 3000, tunnelMaxTTLHours+1); err == nil {
		t.Fatal("ttl fuera de rango debe fallar")
	}
	// Tunel viejo a puerto sensible: no relanza.
	id, _ := a.store.insertTunnel("viejo", 22, "proxy-viejo")
	row, _ := a.store.tunnelByID(id)
	if err := m.start(row, false); err == nil {
		t.Fatal("start a puerto sensible debe fallar")
	}
	// Caducado: no arranca, se marca caducado y desired=0.
	exp := time.Now().Add(-time.Hour).Unix()
	id2, _ := a.store.insertTunnelExpires("caducado", 3000, "proxy-cad", exp)
	row2, _ := a.store.tunnelByID(id2)
	if row2.Expires != exp {
		t.Fatalf("expires no persistio: %+v", row2)
	}
	if err := m.start(row2, false); err == nil || !strings.Contains(err.Error(), "caducado") {
		t.Fatalf("start caducado: %v", err)
	}
	if got := m.decorate(row2); got.Status != "caducado" {
		t.Fatalf("estado: %q", got.Status)
	}
	m.expireDue()
	row2, _ = a.store.tunnelByID(id2)
	if row2.Desired {
		t.Fatal("expireDue debe marcar desired=0")
	}
	// Config de caducidad.
	t.Setenv("TUNNEL_TTL_HOURS", "99999")
	if _, err := loadConfig([]string{"-env", filepath.Join(t.TempDir(), "nope")}); err == nil {
		t.Fatal("TUNNEL_TTL_HOURS invalido debe fallar")
	}
	t.Setenv("TUNNEL_TTL_HOURS", "0")
	cfg, err := loadConfig([]string{"-env", filepath.Join(t.TempDir(), "nope")})
	if err != nil || cfg.TunnelTTLHours != 0 {
		t.Fatalf("TUNNEL_TTL_HOURS=0: %+v %v", cfg, err)
	}
	// Aviso en el panel.
	c := loginClient(t, srv)
	resp, _ := c.Get(srv.URL + "/tunnels")
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{"relay de Gradio", "Caducidad", "Caduca", "sin caducidad"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("panel de tuneles sin %q", want)
		}
	}
}

// TS-11: semaforo de work conns y corte por inactividad.
func TestWorkConnsLimiteEInactividad(t *testing.T) {
	sem := make(chan struct{}, 2)
	r1, ok1 := tryAcquireWork(sem)
	_, ok2 := tryAcquireWork(sem)
	_, ok3 := tryAcquireWork(sem)
	if !ok1 || !ok2 || ok3 {
		t.Fatalf("semaforo: %v %v %v", ok1, ok2, ok3)
	}
	r1()
	if _, ok := tryAcquireWork(sem); !ok {
		t.Fatal("tras liberar debe haber hueco")
	}
	if maxWorkConns <= 0 || maxWorkConns > 256 {
		t.Fatalf("maxWorkConns fuera de rango: %d", maxWorkConns)
	}

	oldTTL, oldCheck := workIdleTTL, workIdleCheckPeriod
	workIdleTTL, workIdleCheckPeriod = 150*time.Millisecond, 20*time.Millisecond
	defer func() { workIdleTTL, workIdleCheckPeriod = oldTTL, oldCheck }()
	local, localPeer := net.Pipe()
	remote, remotePeer := net.Pipe()
	done := make(chan struct{})
	go func() {
		joinWithIdleTimeout(local, remote, remote)
		close(done)
	}()
	// Pasan datos en ambos sentidos.
	go func() { _, _ = localPeer.Write([]byte("hola")) }()
	buf := make([]byte, 4)
	_ = remotePeer.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := io.ReadFull(remotePeer, buf); err != nil || string(buf) != "hola" {
		t.Fatalf("datos: %q %v", buf, err)
	}
	// Sin actividad, se corta solo.
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("la conexion inactiva no se corto")
	}
	localPeer.Close()
	remotePeer.Close()
}

// TS-12: limite global y cooldown del speedtest.
func TestSpeedtestLimiteGlobalCooldown(t *testing.T) {
	speedResetGate()
	defer speedResetGate()
	release, _, ok := speedAcquire(true)
	if !ok {
		t.Fatal("primera reserva debe pasar")
	}
	if _, wait, ok := speedAcquire(false); ok || wait <= 0 {
		t.Fatal("segunda prueba en paralelo debe rechazarse (global, no por sesion)")
	}
	// HTTP: 429 con Retry-After mientras esta ocupado.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/speedtest/download?seg=1&mb=1", nil)
	(&app{}).speedDownload(rec, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("ocupado: %d retry=%q", rec.Code, rec.Header().Get("Retry-After"))
	}
	release()
	// Cooldown tras internet: ni enlace ni internet hasta que pase.
	if _, _, ok := speedAcquire(false); ok {
		t.Fatal("cooldown de internet debe bloquear el enlace")
	}
	if _, _, ok := speedAcquire(true); ok {
		t.Fatal("cooldown de internet debe bloquear otra de internet")
	}
	speedResetGate()
	// Enlace: descarga y subida de la misma prueba encadenan, pero
	// internet espera al cooldown de enlace.
	release, _, ok = speedAcquire(false)
	if !ok {
		t.Fatal("enlace debe pasar tras reset")
	}
	release()
	release2, _, ok := speedAcquire(false)
	if !ok {
		t.Fatal("segunda fase de la misma prueba de enlace debe pasar")
	}
	release2()
	if _, _, ok := speedAcquire(true); ok {
		t.Fatal("internet debe esperar el cooldown de enlace")
	}
}

// TS-19: borrar secreto retira su tunel; reconciliacion de
// huerfanos sin tocar duenos vivos ni tuneles del usuario.
func TestBorrarSecretoRetiraTunelYReconciliacion(t *testing.T) {
	a, _ := testApp(t)
	old := time.Now().Unix() - 3600
	mkTunnel := func(name string, created int64) int64 {
		id, err := a.store.insertTunnel(name, 8080, "proxy-"+name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = a.store.db.Exec(`UPDATE tunnels SET created=? WHERE id=?`, created, id)
		return id
	}
	// Secreto pendiente con tunel propio, borrado desde el panel.
	tunSecreto := mkTunnel("secreto-1", old)
	res, _ := a.store.db.Exec(`INSERT INTO secrets(name,kind,status,created,fill_tunnel_id) VALUES('BORRAME','temporal','pendiente',?,?)`, old, tunSecreto)
	secretID, _ := res.LastInsertId()
	req := httptest.NewRequest("POST", fmt.Sprintf("/secrets/delete/%d", secretID), nil)
	req.SetPathValue("id", fmt.Sprint(secretID))
	a.deleteSecretHandler(httptest.NewRecorder(), req)
	// Huerfano de subida, tunel del usuario, dueno vivo y reciente.
	tunHuerfano := mkTunnel("subida-99", old)
	tunUsuario := mkTunnel("mi-servicio", old)
	tunDueno := mkTunnel("secreto-2", old)
	_, _ = a.store.db.Exec(`INSERT INTO secrets(name,kind,status,created,fill_tunnel_id) VALUES('VIVO','temporal','pendiente',?,?)`, old, tunDueno)
	tunReciente := mkTunnel("pregunta-7", time.Now().Unix())
	// Temporal vencido con tunel: purge tambien lo retira.
	tunPurge := mkTunnel("secreto-3", old)
	_, _ = a.store.db.Exec(`INSERT INTO secrets(name,kind,status,created,expires,fill_tunnel_id) VALUES('VENCIDO','temporal','guardado',?,?,?)`,
		old, time.Now().Unix()-10, tunPurge)
	a.purgeExpiredSecrets()
	a.reconcileOwnedTunnels()

	deadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(deadline) {
		if _, err1 := a.store.tunnelByID(tunSecreto); err1 != nil {
			if _, err2 := a.store.tunnelByID(tunHuerfano); err2 != nil {
				if _, err3 := a.store.tunnelByID(tunPurge); err3 != nil {
					break
				}
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	for id, nombre := range map[int64]string{tunSecreto: "borrado panel", tunHuerfano: "huerfano", tunPurge: "purge"} {
		if _, err := a.store.tunnelByID(id); err == nil {
			t.Fatalf("tunel %s (%d) sigue existiendo", nombre, id)
		}
	}
	for id, nombre := range map[int64]string{tunUsuario: "usuario", tunDueno: "dueno vivo", tunReciente: "reciente"} {
		if _, err := a.store.tunnelByID(id); err != nil {
			t.Fatalf("tunel %s (%d) no debio retirarse", nombre, id)
		}
	}
	var n int
	_ = a.store.db.QueryRow(`SELECT COUNT(*) FROM secrets WHERE name='BORRAME'`).Scan(&n)
	if n != 0 {
		t.Fatal("el secreto debio borrarse")
	}
}

// TS-29: reclamo atomico de subida, cuota de concurrencia y de
// pendientes; el token no se quema con 429 ni con error.
func TestUploadAtomicoYCuotas(t *testing.T) {
	a, base := testAppURL(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "subido.txt")
	raw, _ := json.Marshal(map[string]string{"path": dest, "description": "prueba"})
	out, isErr := a.toolRequestUpload(raw)
	if isErr {
		t.Fatal(out)
	}
	var up struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(out), &up)
	token := up.URL[strings.LastIndex(up.URL, "/")+1:]

	// Reclamo en paralelo: solo uno.
	var wg sync.WaitGroup
	claims := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, ok := a.claimUpload(token)
			claims <- ok
		}()
	}
	wg.Wait()
	close(claims)
	ganadores := 0
	var row uploadRow
	for ok := range claims {
		if ok {
			ganadores++
		}
	}
	if ganadores != 1 {
		t.Fatalf("reclamos ganadores: %d", ganadores)
	}
	row, _ = a.uploadByToken(token) // ya reclamado: no resuelve
	_ = row
	// Restaurar y subir de verdad dos veces en paralelo por HTTP.
	_, _ = a.store.db.Exec(`UPDATE uploads SET status='pendiente',token_hash=? WHERE path=?`, hashToken(token), dest)
	subir := func(contenido string) int {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		part, _ := mw.CreateFormFile("file", "x.txt")
		_, _ = part.Write([]byte(contenido))
		mw.Close()
		resp, err := http.Post(base+"/upload/"+token, mw.FormDataContentType(), &buf)
		if err != nil {
			return 0
		}
		resp.Body.Close()
		return resp.StatusCode
	}
	codes := make(chan int, 2)
	go func() { codes <- subir("uno") }()
	go func() { codes <- subir("dos") }()
	c1, c2 := <-codes, <-codes
	if !((c1 == 200 && c2 == http.StatusGone) || (c2 == 200 && c1 == http.StatusGone)) {
		t.Fatalf("subida paralela mismo token: %d y %d", c1, c2)
	}
	if data, _ := os.ReadFile(dest); string(data) != "uno" && string(data) != "dos" {
		t.Fatalf("contenido: %q", data)
	}

	// Cuota de concurrencia: 429 sin quemar el token.
	raw, _ = json.Marshal(map[string]string{"path": filepath.Join(dir, "otro.txt")})
	out, isErr = a.toolRequestUpload(raw)
	if isErr {
		t.Fatal(out)
	}
	_ = json.Unmarshal([]byte(out), &up)
	oldMax := uploadMaxConcurrent
	uploadMaxConcurrent = 0
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile("file", "x.txt")
	_, _ = part.Write([]byte("x"))
	mw.Close()
	resp, err := http.Post(up.URL, mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	uploadMaxConcurrent = oldMax
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("sin cuota debe dar 429: %d", resp.StatusCode)
	}
	resp, err = http.Get(up.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("el token no debio quemarse con el 429: %d", resp.StatusCode)
	}

	// Cuota de pendientes.
	oldPending := uploadMaxPending
	uploadMaxPending = 1
	defer func() { uploadMaxPending = oldPending }()
	raw, _ = json.Marshal(map[string]string{"path": filepath.Join(dir, "tercero.txt")})
	if _, isErr := a.toolRequestUpload(raw); !isErr {
		t.Fatal("con la cuota de pendientes llena debe rechazar")
	}
}

// Baja: fill de secreto un solo uso atomico; si guardar falla por
// nombre en uso, el enlace se restaura.
func TestFillAtomico(t *testing.T) {
	a, _ := testApp(t)
	row, err := a.createSecretRequest("MI_SECRETO", "", "temporal", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := a.issueFillToken(row.ID)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	oks := make(chan bool, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := a.fillSecret(token, "MI_SECRETO", "valor")
			oks <- err == nil
		}()
	}
	wg.Wait()
	close(oks)
	ganadores := 0
	for ok := range oks {
		if ok {
			ganadores++
		}
	}
	if ganadores != 1 {
		t.Fatalf("fill en paralelo: %d ganadores", ganadores)
	}
	if v, err := a.secretValue("MI_SECRETO"); err != nil || v != "valor" {
		t.Fatalf("secreto: %q %v", v, err)
	}
	// Nombre en uso: falla y el enlace sigue vivo.
	if err := a.saveSecret(0, "OCUPADO", "temporal", "", "x"); err != nil {
		t.Fatal(err)
	}
	row2, err := a.createSecretRequest("OTRO", "", "temporal", 1, "")
	if err != nil {
		t.Fatal(err)
	}
	token2, _, _ := a.issueFillToken(row2.ID)
	if _, err := a.fillSecret(token2, "OCUPADO", "y"); err == nil {
		t.Fatal("nombre ocupado debe fallar")
	}
	if _, err := a.fillSecret(token2, "OTRO", "y"); err != nil {
		t.Fatalf("tras el fallo el enlace debe seguir vivo: %v", err)
	}
}

// Baja: og:url sin token en paginas de enlace publico.
func TestOGUrlSinToken(t *testing.T) {
	a, _ := testApp(t)
	a.cfg.AppURL = "https://shell.example"
	for _, path := range []string{"/secrets/fill/TOKEN123", "/upload/TOKEN123", "/question/TOKEN123", "/download/TOKEN123"} {
		req := httptest.NewRequest("GET", path, nil)
		head := a.pageHead(req, "Secreto")
		if strings.Contains(head, "TOKEN123") {
			t.Fatalf("og:url filtra el token en %s", path)
		}
		if !strings.Contains(head, `property="og:url" content="https://shell.example/"`) {
			t.Fatalf("og:url inesperada en %s", path)
		}
	}
}
