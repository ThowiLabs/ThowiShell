package main

import (
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/http"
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
		"resource_name":            "ThowiShell",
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

func (a *app) oauthRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ClientName   string   `json:"client_name"`
		RedirectURIs []string `json:"redirect_uris"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil || len(req.RedirectURIs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_client_metadata"})
		return
	}
	for _, uri := range req.RedirectURIs {
		if !validRedirectURI(uri) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_redirect_uri"})
			return
		}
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
	})
}

type oauthClient struct {
	ID   string
	Name string
	URIs []string
}

func (a *app) loadClient(id string) (oauthClient, bool) {
	var c oauthClient
	var uris string
	err := a.store.db.QueryRow(`SELECT client_id,name,redirect_uris FROM oauth_clients WHERE client_id=?`, id).
		Scan(&c.ID, &c.Name, &uris)
	if err != nil {
		return c, false
	}
	_ = json.Unmarshal([]byte(uris), &c.URIs)
	return c, true
}

// validateAuthorize comprueba cliente, redirect exacto y PKCE.
func (a *app) validateAuthorize(r *http.Request) (oauthClient, string) {
	q := r.URL.Query()
	if r.Method == http.MethodPost {
		q = r.Form
	}
	client, ok := a.loadClient(q.Get("client_id"))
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
	client, errMsg := a.validateAuthorize(r)
	if errMsg != "" {
		http.Error(w, errMsg, http.StatusBadRequest)
		return
	}
	if !a.loggedIn(r) {
		http.Redirect(w, r, "/login?next="+url.QueryEscape(r.URL.RequestURI()), http.StatusSeeOther)
		return
	}
	q := r.URL.Query()
	name := client.Name
	if name == "" {
		name = client.ID
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	hidden := ""
	for _, k := range []string{"client_id", "redirect_uri", "response_type", "code_challenge", "code_challenge_method", "state", "scope", "resource"} {
		hidden += `<input type="hidden" name="` + k + `" value="` + html.EscapeString(q.Get(k)) + `">`
	}
	body := pageHead("Autorizar") + `<div class="login"><h1>ThowiShell</h1><div class="card">` +
		`<h2>Autorizar a ` + html.EscapeString(name) + `</h2>` +
		`<p class="muted">Tendra acceso total a esta maquina como root: terminal, archivos y comandos.</p>` +
		`<form method="post" action="/oauth/authorize">` + hidden +
		`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
		`<button class="btn" name="decision" value="allow" type="submit" style="width:100%;justify-content:center;margin-bottom:10px">Autorizar</button>` +
		`<button class="btn ghost" name="decision" value="deny" type="submit" style="width:100%;justify-content:center">Denegar</button>` +
		`</form></div></div></body></html>`
	_, _ = w.Write([]byte(body))
}

func (a *app) oauthAuthorize(w http.ResponseWriter, r *http.Request) {
	if !a.loggedIn(r) {
		http.Error(w, "no autorizado", http.StatusUnauthorized)
		return
	}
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
	code := randToken(32)
	_, err := a.store.db.Exec(`INSERT INTO oauth_codes(code_hash,client_id,redirect_uri,challenge,expires) VALUES(?,?,?,?,?)`,
		hashToken(code), client.ID, redirect, r.Form.Get("code_challenge"), time.Now().Add(5*time.Minute).Unix())
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	params.Set("code", code)
	u.RawQuery = params.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

func (a *app) issueTokens(w http.ResponseWriter, clientID string) {
	access := "ts_" + randToken(32)
	refresh := "tsr_" + randToken(32)
	now := time.Now()
	_, err1 := a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken(access), "access", clientID, now.Add(time.Hour).Unix())
	_, err2 := a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires) VALUES(?,?,?,?)`,
		hashToken(refresh), "refresh", clientID, now.Add(30*24*time.Hour).Unix())
	if err1 != nil || err2 != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "server_error"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": 3600,
		"refresh_token": refresh, "scope": "root",
	})
}

func (a *app) oauthToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_request"})
		return
	}
	switch r.Form.Get("grant_type") {
	case "authorization_code":
		code := r.Form.Get("code")
		var clientID, redirect, challenge string
		var expires int64
		err := a.store.db.QueryRow(`SELECT client_id,redirect_uri,challenge,expires FROM oauth_codes WHERE code_hash=?`,
			hashToken(code)).Scan(&clientID, &redirect, &challenge, &expires)
		if err == sql.ErrNoRows || time.Now().Unix() > expires {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		// El codigo es de un solo uso, falle o no la comprobacion.
		_, _ = a.store.db.Exec(`DELETE FROM oauth_codes WHERE code_hash=?`, hashToken(code))
		verifier := r.Form.Get("code_verifier")
		sum := sha256.Sum256([]byte(verifier))
		got := base64.RawURLEncoding.EncodeToString(sum[:])
		if clientID != r.Form.Get("client_id") || redirect != r.Form.Get("redirect_uri") || got != challenge {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		a.issueTokens(w, clientID)
	case "refresh_token":
		tok := r.Form.Get("refresh_token")
		var clientID string
		var expires int64
		err := a.store.db.QueryRow(`SELECT client_id,expires FROM oauth_tokens WHERE token_hash=? AND kind='refresh'`,
			hashToken(tok)).Scan(&clientID, &expires)
		if err == sql.ErrNoRows || time.Now().Unix() > expires {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		if cid := r.Form.Get("client_id"); cid != "" && cid != clientID {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant"})
			return
		}
		_, _ = a.store.db.Exec(`DELETE FROM oauth_tokens WHERE token_hash=?`, hashToken(tok)) // rotacion
		a.issueTokens(w, clientID)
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
