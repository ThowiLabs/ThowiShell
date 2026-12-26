package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
)

// OAuth 2.1 minimo para clientes MCP: descubrimiento, registro dinamico,
// authorization code con PKCE S256 y refresh con rotacion. Scope nominal
// unico "root": sin niveles, permiso absoluto tras autorizar.

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *app) protectedResource(w http.ResponseWriter, r *http.Request) {
	origin := a.origin(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 origin + "/mcp",
		"authorization_servers":    []string{origin},
		"scopes_supported":         []string{"root"},
		"bearer_methods_supported": []string{"header"},
		"resource_name":            a.appName(),
	})
}

func (a *app) authServerMetadata(w http.ResponseWriter, r *http.Request) {
	origin := a.origin(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                origin,
		"authorization_endpoint":                origin + "/oauth/authorize",
		"token_endpoint":                        origin + "/oauth/token",
		"registration_endpoint":                 origin + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      []string{"root", "offline_access"},
		"client_id_metadata_document_supported": true,
	})
}

func validRedirectURI(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" {
		return true
	}
	// http solo en loopback (clientes locales tipo Muse / Codex).
	host := u.Hostname()
	return u.Scheme == "http" && (host == "localhost" || host == "127.0.0.1" || host == "::1")
}

// Limites del registro dinamico y de CIMD: sin ellos, un anonimo
// llena oauth_clients hasta agotar el disco.
const (
	oauthRegisterPerIP   = 20                 // registros/hora por IP
	oauthRegisterGlobal  = 100                // registros/hora en total
	oauthCIMDPerIP       = 10                 // descargas CIMD/min por IP
	oauthCIMDGlobal      = 60                 // descargas CIMD/min en total
	oauthMaxUnauthorized = 500                // clientes sin autorizar a la vez
	oauthClientTTL       = 7 * 24 * time.Hour // sin autorizar, caduca
	oauthMaxRedirectURIs = 10
	oauthMaxNameLen      = 200
	oauthMaxURILen       = 2048
)

// oauthRateAllow: ventana deslizante en memoria por clave (kind+IP y
// kind+global). Al reiniciar se olvida, pero la cota de clientes sin
// autorizar y su caducidad acotan la BD igual.
func (a *app) oauthRateAllow(kind, ip string, perIP, global int, window time.Duration) bool {
	now := time.Now()
	a.oauthMu.Lock()
	defer a.oauthMu.Unlock()
	if a.oauthHits == nil {
		a.oauthHits = map[string][]time.Time{}
	}
	allow := true
	for _, kc := range []struct {
		key   string
		limit int
	}{{kind + ":" + ip, perIP}, {kind + ":global", global}} {
		hits := a.oauthHits[kc.key][:0]
		for _, t := range a.oauthHits[kc.key] {
			if now.Sub(t) < window {
				hits = append(hits, t)
			}
		}
		if len(hits) >= kc.limit {
			allow = false
		}
		a.oauthHits[kc.key] = hits
	}
	if !allow {
		return false
	}
	a.oauthHits[kind+":"+ip] = append(a.oauthHits[kind+":"+ip], now)
	a.oauthHits[kind+":global"] = append(a.oauthHits[kind+":global"], now)
	// Poda ocasional de claves viejas para que el mapa no crezca.
	if len(a.oauthHits) > 4096 {
		for k, hits := range a.oauthHits {
			if len(hits) == 0 || now.Sub(hits[len(hits)-1]) >= window {
				delete(a.oauthHits, k)
			}
		}
	}
	return true
}

// cleanupOAuthClients borra clientes nunca autorizados ya caducados
// (registro dinamico o CIMD) y codigos/tokens vencidos. Los
// autorizados no caducan nunca por esta via.
func (a *app) cleanupOAuthClients() {
	now := time.Now().Unix()
	_, _ = a.store.db.Exec(`DELETE FROM oauth_clients WHERE authorized=0 AND created<?`,
		now-int64(oauthClientTTL.Seconds()))
	_, _ = a.store.db.Exec(`DELETE FROM oauth_codes WHERE expires<?`, now)
	_, _ = a.store.db.Exec(`DELETE FROM oauth_tokens WHERE expires<?`, now)
}

// oauthQuotaOK: hueco para un cliente nuevo sin autorizar.
func (a *app) oauthQuotaOK() bool {
	a.cleanupOAuthClients()
	var n int
	if err := a.store.db.QueryRow(
		`SELECT COUNT(*) FROM oauth_clients WHERE authorized=0`).Scan(&n); err != nil {
		return false
	}
	return n < oauthMaxUnauthorized
}

func validClientMetadata(name string, uris []string) bool {
	if len(name) > oauthMaxNameLen || len(uris) == 0 || len(uris) > oauthMaxRedirectURIs {
		return false
	}
	for _, uri := range uris {
		if len(uri) > oauthMaxURILen || !validRedirectURI(uri) {
			return false
		}
	}
	return true
}

func (a *app) oauthRegister(w http.ResponseWriter, r *http.Request) {
	if !a.oauthRateAllow("register", a.limit.clientIP(r),
		oauthRegisterPerIP, oauthRegisterGlobal, time.Hour) {
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil ||
		!validClientMetadata(req.ClientName, req.RedirectURIs) {
		log.Printf("oauth register rechazado: metadata invalida")
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	if !a.oauthQuotaOK() {
		w.Header().Set("Retry-After", "3600")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "rate_limited"})
		return
	}
	id := "tsc_" + randToken(24)
	uris, _ := json.Marshal(req.RedirectURIs)
	if _, err := a.store.db.Exec(`INSERT INTO oauth_clients(client_id,name,redirect_uris,created) VALUES(?,?,?,?)`,
		id, req.ClientName, string(uris), time.Now().Unix()); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  id,
		"client_name":                req.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"scope":                      "root offline_access",
		"client_id_issued_at":        time.Now().Unix(),
	})
}

type oauthClient struct {
	ID         string
	Name       string
	ConnName   string // nombre de la conexion puesto por el usuario
	Note       string // nota opcional puesta al autorizar
	Authorized int64
	URIs       []string
}

func (a *app) loadClient(id string) (oauthClient, bool) {
	var c oauthClient
	var uris string
	err := a.store.db.QueryRow(`SELECT client_id,COALESCE(name,''),conn_name,COALESCE(note,''),authorized,redirect_uris FROM oauth_clients WHERE client_id=?`, id).
		Scan(&c.ID, &c.Name, &c.ConnName, &c.Note, &c.Authorized, &uris)
	if err != nil {
		return c, false
	}
	_ = json.Unmarshal([]byte(uris), &c.URIs)
	return c, true
}

// isPublicIP: solo IPs globales de verdad. Fuera loopback, privadas,
// CGNAT, link-local, multicast, documentacion y reservadas: un CIMD
// no debe poder apuntar a servicios internos (SSRF).
func isPublicIP(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() ||
		a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsUnspecified() {
		return false
	}
	for _, p := range []string{
		"0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24",
		"198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"240.0.0.0/4", "64:ff9b::/96", "100::/64", "2001:db8::/32",
		"fc00::/7", "fe80::/10",
	} {
		if netip.MustParsePrefix(p).Contains(a) {
			return false
		}
	}
	return true
}

// cimdDial resuelve el host una vez, exige que TODAS sus IPs sean
// publicas y marca la IP directamente (anti DNS-rebinding: no hay
// segunda resolucion entre comprobar y conectar). El TLS sigue
// validando contra el nombre original via ServerName del transporte.
func cimdDial(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	var ips []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		ips = []netip.Addr{ip}
	} else {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		for _, ia := range addrs {
			if ip, ok := netip.AddrFromSlice(ia.IP); ok {
				ips = append(ips, ip)
			}
		}
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("cimd: %s no resuelve", host)
	}
	for _, ip := range ips {
		if !isPublicIP(ip) {
			return nil, fmt.Errorf("cimd: %s resuelve a IP no publica", host)
		}
	}
	d := net.Dialer{Timeout: 3 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := d.DialContext(ctx, network,
			net.JoinHostPort(ip.Unmap().String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	return nil, lastErr
}

// fetchCIMD descarga el documento sin seguir redirects (un 3xx a red
// interna era el SSRF), con IP fijada y limites de tiempo y tamano.
func fetchCIMD(ctx context.Context, id string) ([]byte, error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return nil, fmt.Errorf("cimd: URL no valida")
	}
	if port := u.Port(); port != "" && port != "443" {
		return nil, fmt.Errorf("cimd: puerto no permitido")
	}
	if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !isPublicIP(ip) {
		return nil, fmt.Errorf("cimd: IP no publica")
	}
	tr := &http.Transport{
		DialContext:           cimdDial,
		TLSClientConfig:       &tls.Config{ServerName: u.Hostname(), MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   3 * time.Second,
		ResponseHeaderTimeout: 4 * time.Second,
		DisableKeepAlives:     true,
	}
	client := &http.Client{
		Transport: tr,
		Timeout:   5 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse // sin redirects
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("cimd: respondio %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<10))
}

// loadCIMD resuelve un client_id que es una URL https de documento de
// metadata (Client ID Metadata Document, MCP 2025-11-25): lo descarga
// con fetchCIMD (anti-SSRF), comprueba que declara ese mismo
// client_id y cachea el cliente. Solo se llama con sesion iniciada
// (oauthAuthorizePage pide login antes) y con tasa por IP/global.
func (a *app) loadCIMD(r *http.Request, id string) (oauthClient, bool) {
	if !a.oauthRateAllow("cimd", a.limit.clientIP(r),
		oauthCIMDPerIP, oauthCIMDGlobal, time.Minute) {
		log.Printf("oauth cimd: tasa superada para %q", id)
		return oauthClient{}, false
	}
	// Semaforo de descargas en vuelo (no bloquear: rechazar).
	a.oauthMu.Lock()
	if a.cimdInflight >= 4 {
		a.oauthMu.Unlock()
		return oauthClient{}, false
	}
	a.cimdInflight++
	a.oauthMu.Unlock()
	defer func() {
		a.oauthMu.Lock()
		a.cimdInflight--
		a.oauthMu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	body, err := fetchCIMD(ctx, id)
	if err != nil {
		log.Printf("oauth cimd: descarga fallo %q: %v", id, err)
		return oauthClient{}, false
	}
	var doc struct {
		ClientID     string   `json:"client_id"`
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if json.Unmarshal(body, &doc) != nil || doc.ClientID != id ||
		!validClientMetadata(doc.ClientName, doc.RedirectURIs) {
		log.Printf("oauth cimd: documento invalido en %q", id)
		return oauthClient{}, false
	}
	if _, known := a.loadClient(id); !known && !a.oauthQuotaOK() {
		return oauthClient{}, false
	}
	uris, _ := json.Marshal(doc.RedirectURIs)
	// Upsert sin pisar conn_name/authorized/created de una conexion ya
	// autorizada (INSERT OR REPLACE los borraria).
	_, _ = a.store.db.Exec(`INSERT INTO oauth_clients(client_id,name,redirect_uris,created) VALUES(?,?,?,?) ON CONFLICT(client_id) DO UPDATE SET name=excluded.name, redirect_uris=excluded.redirect_uris`,
		id, doc.ClientName, string(uris), time.Now().Unix())
	if c, ok := a.loadClient(id); ok {
		return c, true
	}
	return oauthClient{ID: id, Name: doc.ClientName, URIs: doc.RedirectURIs}, true
}

// validateAuthorize comprueba cliente, redirect exacto y PKCE.
func (a *app) validateAuthorize(r *http.Request) (oauthClient, string) {
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		q = r.Form
	}
	client, ok := a.loadClient(q.Get("client_id"))
	if !ok {
		client, ok = a.loadCIMD(r, q.Get("client_id"))
	}
	if !ok {
		return client, "cliente no registrado"
	}
	redirect := q.Get("redirect_uri")
	found := false
	for _, u := range client.URIs {
		if u == redirect {
			found = true
		}
	}
	if !found {
		return client, "redirect_uri no registrada"
	}
	if q.Get("response_type") != "code" {
		return client, "response_type debe ser code"
	}
	if q.Get("code_challenge") == "" || q.Get("code_challenge_method") != "S256" {
		return client, "PKCE S256 obligatorio"
	}
	return client, ""
}

func (a *app) oauthAuthorizePage(w http.ResponseWriter, r *http.Request) {
	// Login primero: validar puede descargar un CIMD y eso no se hace
	// para anonimos. Tras entrar, el next vuelve aqui y sigue igual.
	if !a.loggedIn(r) {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	client, errMsg := a.validateAuthorize(r)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}
	a.renderAuthorize(w, r, client, r.URL.Query(), "", http.StatusOK)
}

// renderAuthorize: tarjeta centrada tipo login con el nombre de la
// conexion editable (prellenado con el ya guardado o el del cliente)
// y los botones Autorizar/Denegar. values conserva los parametros
// OAuth al re-renderizar tras un nombre invalido.
//
// El nombre del cliente lo declara el propio cliente (registro
// dinamico o su documento CIMD): NO esta verificado y cualquiera
// puede llamarse como otro. Por eso la pantalla muestra tambien a
// donde ira el codigo (host del redirect_uri) y el client_id, que
// es lo que hay que comprobar antes de dar acceso total.
func (a *app) renderAuthorize(w http.ResponseWriter, r *http.Request, client oauthClient, values url.Values, errMsg string, status int) {
	name := client.Name
	if name == "" {
		name = client.ID
	}
	redirectHost := ""
	if u, err := url.Parse(values.Get("redirect_uri")); err == nil {
		redirectHost = u.Host
	}
	if redirectHost == "" {
		redirectHost = values.Get("redirect_uri")
	}
	connName := values.Get("connection_name")
	if connName == "" && errMsg == "" {
		connName = client.ConnName
		if connName == "" {
			connName = client.Name
		}
	}
	noteValue := values.Get("connection_note")
	if noteValue == "" {
		noteValue = values.Get("connection_tags") // formularios viejos
	}
	if noteValue == "" && errMsg == "" {
		noteValue = decodeNote(client.Note)
	}
	hidden := ""
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope", "resource"} {
		hidden += `<input type="hidden" name="` + k + `" value="` + html.EscapeString(values.Get(k)) + `">`
	}
	errHTML := ""
	if errMsg != "" {
		errHTML = `<div class="err">` + html.EscapeString(errMsg) + `</div>`
	}
	body := a.publicPage(r, "Autorizar",
		`<h2>Autorizar a `+html.EscapeString(name)+`</h2>`+
			`<p class="muted">Tendra acceso total a esta maquina con los privilegios del proceso: terminal, archivos y comandos.</p>`+
			`<p class="muted">El nombre «`+html.EscapeString(name)+`» lo declara el cliente y <strong>no esta verificado</strong>: `+
			`cualquiera puede registrarse con el nombre de otro. Comprueba el destino antes de autorizar.</p>`+
			`<p class="muted">El codigo de acceso se enviara a: <strong>`+html.EscapeString(redirectHost)+`</strong><br>`+
			`client_id: <code>`+html.EscapeString(client.ID)+`</code></p>`+
			errHTML+
			`<form method="post" action="/oauth/authorize">`+hidden+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<label>Nombre de la conexion</label>`+
			`<input name="connection_name" value="`+html.EscapeString(connName)+`" placeholder="Ej. Muse en mi PC" maxlength="80" required autofocus>`+
			`<label>Nota (opcional)</label>`+
			`<input name="connection_note" value="`+html.EscapeString(noteValue)+`" placeholder="Ej. cuenta del trabajo" maxlength="80">`+
			`<button class="btn" name="decision" value="allow" type="submit" style="width:100%;justify-content:center;margin-bottom:10px">`+iconCheck+`Autorizar</button>`+
			`<button class="btn ghost" name="decision" value="deny" type="submit" style="width:100%;justify-content:center" formnovalidate>`+iconX+`Denegar</button>`+
			`</form>`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

func (a *app) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if !a.loggedIn(r) {
		http.Error(w, "no autorizado", http.StatusUnauthorized)
		return
	}
	if !a.validOrigin(r) {
		http.Error(w, "origen no valido", http.StatusForbidden)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil || !a.validCSRF(r) {
		http.Error(w, "csrf no valido", http.StatusForbidden)
		return
	}
	client, errMsg := a.validateAuthorize(r)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}
	redirect := r.Form.Get("redirect_uri")
	u, _ := url.Parse(redirect)
	params := u.Query()
	if state := r.Form.Get("state"); state != "" {
		params.Set("state", state)
	}
	if r.Form.Get("decision") != "allow" {
		params.Set("error", "access_denied")
		u.RawQuery = params.Encode()
		http.Redirect(w, r, u.String(), http.StatusSeeOther)
		return
	}
	// Nombre de la conexion obligatorio: identifica esta conexion en
	// el panel. Si el cliente se reconecta, se actualiza el nombre.
	connName := strings.TrimSpace(r.Form.Get("connection_name"))
	if !validConnName(connName) {
		a.renderAuthorize(w, r, client, r.Form,
			"Ponle un nombre a la conexion (maximo 80 caracteres).", http.StatusBadRequest)
		return
	}
	noteRaw := r.Form.Get("connection_note")
	if _, present := r.Form["connection_note"]; !present {
		noteRaw = r.Form.Get("connection_tags")
	}
	note, ok := parseNote(noteRaw)
	if !ok {
		a.renderAuthorize(w, r, client, r.Form,
			"Nota invalida: maximo 80 caracteres.", http.StatusBadRequest)
		return
	}
	// Marcar autorizado y emitir el codigo en una transaccion: una
	// revocacion concurrente no puede dejar codigo vivo de una
	// conexion ya revocada (o revoca despues y lo borra, o el
	// usuario autorizo despues de revocar y es una conexion nueva).
	code := randToken(32)
	tx, err := a.store.db.Begin()
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE oauth_clients SET conn_name=?, note=?, authorized=? WHERE client_id=?`,
		connName, note, time.Now().Unix(), client.ID)
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		http.Error(w, "cliente no registrado", http.StatusBadRequest)
		return
	}
	if _, err := tx.Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,challenge,expires) VALUES(?,?,?,?,?)`,
		hashToken(code), client.ID, redirect, r.Form.Get("code_challenge"), time.Now().Add(5*time.Minute).Unix()); err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	if err := tx.Commit(); err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	params.Set("code", code)
	u.RawQuery = params.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// issueTokensTx inserta access+refresh dentro de la transaccion del
// llamador, solo si el cliente sigue autorizado en ese instante: una
// revocacion (o cambio de contrasena) concurrente no puede resucitar
// tokens despues de borrarlos. Devuelve ok=false si ya no esta
// autorizado.
func issueTokensTx(tx *sql.Tx, clientID string) (access, refresh string, ok bool, err error) {
	var authorized int64
	if err := tx.QueryRow(`SELECT authorized FROM oauth_clients WHERE client_id=?`, clientID).Scan(&authorized); err != nil {
		if err == sql.ErrNoRows {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	if authorized <= 0 {
		return "", "", false, nil
	}
	access = "ts_" + randToken(32)
	refresh = "tsr_" + randToken(32)
	now := time.Now()
	if _, err := tx.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken(access), "access", clientID, now.Add(time.Hour).Unix()); err != nil {
		return "", "", false, err
	}
	if _, err := tx.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken(refresh), "refresh", clientID, now.Add(30*24*time.Hour).Unix()); err != nil {
		return "", "", false, err
	}
	return access, refresh, true, nil
}

func writeTokens(w http.ResponseWriter, access, refresh string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": 3600,
		"refresh_token": refresh, "scope": "root",
	})
}

// oauthToken consume el codigo/refresh y emite los tokens en UNA
// transaccion. El consumo es un DELETE ... RETURNING: de N peticiones
// en paralelo con el mismo codigo/refresh solo una obtiene la fila y
// las demas reciben invalid_grant (antes todas leian, todas borraban
// y todas emitian: duplicacion de tokens). La emision verifica
// ademas que el cliente sigue autorizado dentro de la misma
// transaccion, asi revocar en carrera no resucita la conexion.
func (a *app) oauthToken(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	invalid := func() {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		tx, err := a.store.db.Begin()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		defer tx.Rollback()
		// Un solo uso atomico, falle o no la comprobacion posterior:
		// quien no obtiene la fila ya no tiene codigo.
		var clientID, redirect, challenge string
		var expires int64
		err = tx.QueryRow(`DELETE FROM oauth_codes WHERE code_hash=? RETURNING client_id,redirect_uri,challenge,expires`,
			hashToken(r.Form.Get("code"))).Scan(&clientID, &redirect, &challenge, &expires)
		if err != nil || time.Now().Unix() > expires {
			_ = tx.Commit() // el borrado de un codigo vencido tambien vale
			invalid()
			return
		}
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		got := base64.RawURLEncoding.EncodeToString(sum[:])
		if clientID != r.Form.Get("client_id") || redirect != r.Form.Get("redirect_uri") || got != challenge {
			_ = tx.Commit() // codigo consumido aunque no valga
			invalid()
			return
		}
		access, refresh, ok, err := issueTokensTx(tx, clientID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		if !ok {
			_ = tx.Commit()
			invalid()
			return
		}
		if err := tx.Commit(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		writeTokens(w, access, refresh)
	case "refresh_token":
		tx, err := a.store.db.Begin()
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		defer tx.Rollback()
		// Rotacion atomica: solo una peticion se lleva el refresh.
		var clientID string
		var expires int64
		err = tx.QueryRow(`DELETE FROM oauth_tokens WHERE token_hash=? AND kind='refresh' RETURNING client_id,expires`,
			hashToken(r.Form.Get("refresh_token"))).Scan(&clientID, &expires)
		if err != nil || time.Now().Unix() > expires {
			_ = tx.Commit()
			invalid()
			return
		}
		if cid := r.Form.Get("client_id"); cid != "" && cid != clientID {
			_ = tx.Commit() // refresh consumido aunque el cliente no case
			invalid()
			return
		}
		access, refresh, ok, err := issueTokensTx(tx, clientID)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		if !ok {
			_ = tx.Commit()
			invalid()
			return
		}
		if err := tx.Commit(); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
			return
		}
		writeTokens(w, access, refresh)
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return ""
}
