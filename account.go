package main

import (
	"fmt"
	"html"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"
)

const iconUser = `<svg viewBox="0 0 24 24"><circle cx="12" cy="8" r="4"/><path d="M4 21c0-4 3.6-6 8-6s8 2 8 6"/></svg>`

// sessionUserInfo devuelve id y usuario de la sesion del panel.
func (s *store) sessionUserInfo(tok string) (int64, string, bool) {
	var id int64
	var user string
	err := s.db.QueryRow(`SELECT u.id,u.username FROM sessions s
		JOIN users u ON u.id=s.user_id
		WHERE s.token_hash=? AND s.expires>?`, hashToken(tok), time.Now().Unix()).Scan(&id, &user)
	return id, user, err == nil
}

// accountPage: ajustes de la cuenta. El cambio de contrasena va en
// modal tras boton (nunca formulario inline) y pide confirmacion
// Material antes de enviar el POST (data-confirm-submit en app.js).
func (a *app) accountPage(w http.ResponseWriter, r *http.Request) {
	a.renderAccount(w, r, "", r.URL.Query().Get("ok") == "1")
}

func (a *app) renderAccount(w http.ResponseWriter, r *http.Request, errMsg string, ok bool) {
	_, user, _ := a.store.sessionUserInfo(a.sessionToken(r))
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Cuenta") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Cuenta</h1></div>`)
	if ok {
		b.WriteString(`<div class="ok">Contrasena cambiada. Se cerraron las demas sesiones, se revocaron las conexiones OAuth y los tokens MCP, y tu sesion actual se renovo. Los clientes MCP tendran que autorizarse de nuevo.</div>`)
	}
	b.WriteString(`<div class="card"><h2>` + html.EscapeString(user) + `</h2>` +
		`<p class="muted">Al cambiar la contrasena se cierran las demas sesiones del panel, ` +
		`se revocan todas las conexiones OAuth y tokens MCP (un token robado deja de valer) ` +
		`y tu sesion actual se renueva con una cookie nueva. Los clientes MCP tendran que autorizarse de nuevo. ` +
		`Los secretos permanentes ya no dependen de la contrasena; si queda alguno viejo sin migrar, ` +
		`se migra en el mismo acto y si no se puede descifrar con la actual, el cambio se cancela.</p>` +
		`<button class="btn" type="button" data-open-modal="modal-password">` + iconKey + `Cambiar contrasena</button></div>`)
	form := `<form method="post" action="/account/password" data-confirm-submit` +
		` data-confirm-title="Cambiar contrasena"` +
		` data-confirm-text="Se cambiara tu contrasena, se cerraran las demas sesiones, se revocaran todas las conexiones OAuth y tokens MCP y tu sesion se renovara. Los clientes MCP tendran que autorizarse de nuevo. Los secretos permanentes ya no dependen de la contrasena; los viejos sin migrar se migran en el mismo acto."` +
		` data-confirm-label="Cambiar" data-confirm-class="">` +
		`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">`
	if errMsg != "" {
		form += `<div class="err">` + html.EscapeString(errMsg) + `</div>`
	}
	form += `<label>Contrasena actual</label><input name="current" type="password" autocomplete="current-password" required>` +
		`<label>Nueva contrasena</label><input name="new" type="password" autocomplete="new-password" minlength="8" required>` +
		`<label>Repetir nueva contrasena</label><input name="repeat" type="password" autocomplete="new-password" minlength="8" required>` +
		`<p class="muted">Minimo 8 caracteres. Los secretos permanentes no dependen de la contrasena.</p>` +
		`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">` + iconCheck + `Cambiar contrasena</button></div></form>`
	b.WriteString(modalHTML("modal-password", "Cambiar contrasena", errMsg != "", form))
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

// changePassword verifica la actual (con el rate limit de login),
// valida la nueva, migra permanentes viejos si quedan y revoca TODO
// lo demas en la misma transaccion: las demas sesiones, las
// conexiones OAuth (tokens, codigos y autorizacion) y los tokens
// MCP del panel. La sesion actual se rota: cookie nueva y la vieja
// deja de valer, para que una cookie robada tampoco sobreviva.
func (a *app) changePassword(w http.ResponseWriter, r *http.Request) {
	userID, user, ok := a.store.sessionUserInfo(a.sessionToken(r))
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	current := r.FormValue("current")
	nueva := r.FormValue("new")
	repeat := r.FormValue("repeat")
	ip := a.limit.clientIP(r)
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		a.renderAccount(w, r, msg, false)
	}
	// Misma reserva que el login: concurrencia y cuenta cuentan.
	if retry, blocked := a.limit.reserve(ip, user); blocked {
		secs := int(retry.Seconds()) + 1
		w.Header().Set("Retry-After", fmt.Sprint(secs))
		w.WriteHeader(http.StatusTooManyRequests)
		a.renderAccount(w, r, "Demasiados intentos. Espera e intentalo de nuevo.", false)
		return
	}
	if _, ok, busy := a.store.checkLogin(user, current); busy {
		a.limit.release(ip, user)
		fail(http.StatusTooManyRequests, "Demasiados intentos. Espera e intentalo de nuevo.")
		return
	} else if !ok {
		if d := a.limit.finishFail(ip, user); d > 0 {
			log.Printf("cambio de contrasena bloqueado ip=%s usuario=%q duracion=%s", ip, user, d)
		}
		fail(http.StatusUnauthorized, "La contrasena actual no es correcta.")
		return
	}
	a.limit.finishSuccess(ip, user)
	if utf8.RuneCountInString(nueva) < 8 {
		fail(http.StatusBadRequest, "La nueva contrasena debe tener al menos 8 caracteres.")
		return
	}
	if nueva != repeat {
		fail(http.StatusBadRequest, "La nueva contrasena y su repeticion no coinciden.")
		return
	}
	if nueva == current {
		fail(http.StatusBadRequest, "La nueva contrasena debe ser distinta de la actual.")
		return
	}
	// Permanentes migrados no dependen de la contrasena: no se tocan.
	// Los viejos sin migrar se pasan a la clave del servidor aqui,
	// descifrando con la actual, todo antes de tocar la BD.
	a.migrateWrappedPermanentes()
	oldKey, err := a.derivePermKey(current)
	if err != nil {
		fail(http.StatusInternalServerError, "Error interno al preparar el cambio.")
		return
	}
	newKey, err := a.serverSecretKey()
	if err != nil {
		fail(http.StatusInternalServerError, "Error interno al preparar el cambio.")
		return
	}
	type recifrado struct {
		id        int64
		ct, nonce string
	}
	var recifrados []recifrado
	rows, err := a.store.db.Query(`SELECT id,name,ciphertext,nonce FROM secrets
		WHERE kind='permanente' AND wrapped=0 AND status='guardado' AND key_version<2`)
	if err != nil {
		fail(http.StatusInternalServerError, "Error interno al preparar el cambio.")
		return
	}
	type fila struct {
		id           int64
		name, ct, nn string
	}
	var filas []fila
	for rows.Next() {
		var f fila
		if err := rows.Scan(&f.id, &f.name, &f.ct, &f.nn); err == nil {
			filas = append(filas, f)
		}
	}
	rows.Close()
	for _, f := range filas {
		plain, err := decryptSecret(oldKey, f.ct, f.nn)
		if err != nil {
			fail(http.StatusConflict, "El secreto permanente «"+f.name+"» no se puede descifrar con la contrasena actual, asi que el cambio se cancelo para no perderlo. Eliminalo o vuelve a guardarlo y reintenta.")
			return
		}
		ct, nonce, err := encryptSecret(newKey, plain)
		if err != nil {
			fail(http.StatusInternalServerError, "Error interno al preparar el cambio.")
			return
		}
		recifrados = append(recifrados, recifrado{f.id, ct, nonce})
	}
	tx, err := a.store.db.Begin()
	if err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE users SET pass_hash=? WHERE id=?`, hashPassword(nueva), userID); err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	for _, rc := range recifrados {
		if _, err := tx.Exec(`UPDATE secrets SET ciphertext=?,nonce=?,wrapped=0,key_version=2 WHERE id=?`, rc.ct, rc.nonce, rc.id); err != nil {
			fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
			return
		}
	}
	// Revocar todo lo emitido antes del cambio y rotar la sesion
	// actual, atomico con el cambio de contrasena: si algo falla,
	// nada cambia. OAuth/MCP no cuelgan de user_id (cuenta unica):
	// se revoca todo.
	nuevaSesion := randToken(32)
	for _, q := range []string{
		`DELETE FROM sessions WHERE user_id=?`,
		`DELETE FROM oauth_tokens`,
		`DELETE FROM oauth_codes`,
		`UPDATE oauth_clients SET authorized=0`,
		`DELETE FROM mcp_tokens`,
	} {
		var err error
		if strings.Contains(q, "?") {
			_, err = tx.Exec(q, userID)
		} else {
			_, err = tx.Exec(q)
		}
		if err != nil {
			fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
			return
		}
	}
	if _, err := tx.Exec(`INSERT INTO sessions(token_hash,user_id,expires) VALUES(?,?,?)`,
		hashToken(nuevaSesion), userID, time.Now().Add(7*24*time.Hour).Unix()); err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	a.secretsMu.Lock()
	a.permKey = nil // ya no hace falta clave de contrasena
	a.secretsMu.Unlock()
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: nuevaSesion, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: a.secureCookie(r), MaxAge: 7 * 24 * 3600,
	})
	log.Printf("contrasena cambiada usuario=%q secretos_migrados=%d sesiones_oauth_mcp_revocados", user, len(recifrados))
	http.Redirect(w, r, "/account?ok=1", http.StatusSeeOther)
}
