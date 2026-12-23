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
		b.WriteString(`<div class="ok">Contrasena cambiada. Las demas sesiones del panel se cerraron.</div>`)
	}
	b.WriteString(`<div class="card"><h2>` + html.EscapeString(user) + `</h2>` +
		`<p class="muted">Al cambiar la contrasena se cierran las demas sesiones del panel. ` +
		`Los secretos permanentes se re-cifran con la nueva contrasena en el mismo acto; ` +
		`si alguno no se puede descifrar con la actual, el cambio se cancela para no perderlo.</p>` +
		`<button class="btn" type="button" data-open-modal="modal-password">` + iconKey + `Cambiar contrasena</button></div>`)
	form := `<form method="post" action="/account/password" data-confirm-submit` +
		` data-confirm-title="Cambiar contrasena"` +
		` data-confirm-text="Se cambiara tu contrasena y se cerraran las demas sesiones del panel. Los secretos permanentes se re-cifraran con la nueva contrasena; si alguno no se puede descifrar con la actual, el cambio se cancela."` +
		` data-confirm-label="Cambiar" data-confirm-class="">` +
		`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">`
	if errMsg != "" {
		form += `<div class="err">` + html.EscapeString(errMsg) + `</div>`
	}
	form += `<label>Contrasena actual</label><input name="current" type="password" autocomplete="current-password" required>` +
		`<label>Nueva contrasena</label><input name="new" type="password" autocomplete="new-password" minlength="8" required>` +
		`<label>Repetir nueva contrasena</label><input name="repeat" type="password" autocomplete="new-password" minlength="8" required>` +
		`<p class="muted">Minimo 8 caracteres. Los secretos permanentes se re-cifran con la nueva; ` +
		`si alguno no se puede descifrar con la actual, el cambio se cancela para no perderlo.</p>` +
		`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">` + iconCheck + `Cambiar contrasena</button></div></form>`
	b.WriteString(modalHTML("modal-password", "Cambiar contrasena", errMsg != "", form))
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

// changePassword verifica la actual (con el rate limit de login),
// valida la nueva, re-cifra los secretos permanentes y cierra las
// demas sesiones. La sesion actual sigue viva.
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
	if retry, blocked := a.limit.retryAfter(ip, user); blocked {
		secs := int(retry.Seconds()) + 1
		w.Header().Set("Retry-After", fmt.Sprint(secs))
		w.WriteHeader(http.StatusTooManyRequests)
		a.renderAccount(w, r, "Demasiados intentos. Espera e intentalo de nuevo.", false)
		return
	}
	fail := func(status int, msg string) {
		w.WriteHeader(status)
		a.renderAccount(w, r, msg, false)
	}
	if _, ok := a.store.checkLogin(user, current); !ok {
		if d := a.limit.recordFail(ip, user); d > 0 {
			log.Printf("cambio de contrasena bloqueado ip=%s usuario=%q duracion=%s", ip, user, d)
		}
		fail(http.StatusUnauthorized, "La contrasena actual no es correcta.")
		return
	}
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
	// Re-cifrado de permanentes: descifrar con la clave de la actual
	// y cifrar con la de la nueva, todo antes de tocar la BD. Los
	// envueltos (wrapped, llenados por URL sin login) no dependen de
	// la contrasena y se re-cifran en el proximo login.
	oldKey, err := a.derivePermKey(current)
	if err != nil {
		fail(http.StatusInternalServerError, "Error interno al preparar el cambio.")
		return
	}
	newKey, err := a.derivePermKey(nueva)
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
		WHERE kind='permanente' AND wrapped=0 AND status='guardado'`)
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
		if _, err := tx.Exec(`UPDATE secrets SET ciphertext=?,nonce=? WHERE id=?`, rc.ct, rc.nonce, rc.id); err != nil {
			fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
			return
		}
	}
	// Cerrar las demas sesiones; la actual sigue.
	if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id=? AND token_hash<>?`,
		userID, hashToken(a.sessionToken(r))); err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	if err := tx.Commit(); err != nil {
		fail(http.StatusInternalServerError, "Error interno al aplicar el cambio.")
		return
	}
	a.limit.recordSuccess(ip, user)
	a.secretsMu.Lock()
	a.permKey = newKey
	a.secretsMu.Unlock()
	log.Printf("contrasena cambiada usuario=%q secretos_recifrados=%d", user, len(recifrados))
	http.Redirect(w, r, "/account?ok=1", http.StatusSeeOther)
}
