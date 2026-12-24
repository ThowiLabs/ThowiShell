package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const sessionCookie = "thowishell_session"

func (a *app) sessionToken(r *http.Request) string {
	c, err := r.Cookie(sessionCookie)
	if err != nil {
		return ""
	}
	return c.Value
}

func (a *app) loggedIn(r *http.Request) bool {
	tok := a.sessionToken(r)
	return tok != "" && a.store.sessionUser(tok)
}

// csrfToken deriva de la sesion con la APP_KEY: no se guarda nada extra.
func (a *app) csrfToken(r *http.Request) string {
	key, _ := a.store.appKey()
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("csrf:" + a.sessionToken(r)))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (a *app) validCSRF(r *http.Request) bool {
	got := r.Header.Get("X-CSRF-TOKEN")
	if got == "" {
		got = r.FormValue("_csrf")
	}
	return got != "" && hmac.Equal([]byte(got), []byte(a.csrfToken(r)))
}

// validOrigin compara solo el host del Origin con el host esperado
// (APP_URL si esta definida, si no el Host del request). El esquema
// no se compara: tras un proxy o en LAN el navegador puede mandar
// https y el servidor derivar http, y eso no es un ataque; el CSRF
// sigue exigido aparte. Algunos navegadores mandan Origin: null
// en POST de formularios; se acepta porque el CSRF manda.
func (a *app) validOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" || origin == "null" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		log.Printf("origen rechazado %q (host %q)", origin, r.Host)
		return false
	}
	expected := r.Host
	if a.cfg.AppURL != "" {
		if au, err := url.Parse(a.cfg.AppURL); err == nil && au.Host != "" {
			expected = au.Host
		}
	}
	if !strings.EqualFold(u.Host, expected) {
		log.Printf("origen rechazado %q (esperado %q)", origin, expected)
		return false
	}
	return true
}

// requireAuth protege el panel y la terminal. Los POST exigen CSRF y,
// si viene Origin, que coincida con el origen publico.
func (a *app) requireAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !a.loggedIn(r) {
			if strings.HasPrefix(r.URL.Path, "/terminal/") {
				http.Error(w, "no autorizado", http.StatusUnauthorized)
				return
			}
			next := r.URL.RequestURI()
			http.Redirect(w, r, "/login?next="+url.QueryEscape(next), http.StatusSeeOther)
			return
		}
		if r.Method == http.MethodPost {
			if !a.validOrigin(r) {
				http.Error(w, "origen no valido", http.StatusForbidden)
				return
			}
			if !a.validCSRF(r) {
				http.Error(w, "csrf no valido", http.StatusForbidden)
				return
			}
		}
		next(w, r)
	}
}

func (a *app) loginPage(w http.ResponseWriter, r *http.Request) {
	if a.loggedIn(r) {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	a.renderLogin(w, r, r.URL.Query().Get("next"), "")
}

func (a *app) login(w http.ResponseWriter, r *http.Request) {
	// Login CSRF: un formulario de otro sitio manda Origin ajeno.
	if !a.validOrigin(r) {
		http.Error(w, "origen no valido", http.StatusForbidden)
		return
	}
	// Nada de multipart aqui: FormValue lo volcaria a disco temporal
	// sin limite. Cuerpo pequeno y solo urlencoded.
	if strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "multipart/") {
		http.Error(w, "formato no valido", http.StatusBadRequest)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "formato no valido", http.StatusBadRequest)
		return
	}
	user := r.FormValue("user")
	pass := r.FormValue("pass")
	next := safeNext(r.FormValue("next"))
	ip := a.limit.clientIP(r)
	// Reservar antes de verificar: la concurrencia cuenta contra el
	// tope y una rafaga no se cuela antes de registrar fallos.
	if retry, blocked := a.limit.reserve(ip, user); blocked {
		a.loginBlocked(w, r, next, retry)
		return
	}
	id, ok, busy := a.store.checkLogin(user, pass)
	if busy {
		a.limit.release(ip, user)
		a.loginBlocked(w, r, next, 5*time.Second)
		return
	}
	if !ok {
		if d := a.limit.finishFail(ip, user); d > 0 {
			log.Printf("login bloqueado ip=%s usuario=%q duracion=%s", ip, user, d)
			a.loginBlocked(w, r, next, d)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		a.renderLogin(w, r, next, "Usuario o contrasena incorrectos.")
		return
	}
	a.limit.finishSuccess(ip, user)
	a.unlockSecrets(pass) // migra permanentes viejos una ultima vez
	tok, err := a.store.createSession(id)
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: tok, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Secure: a.secureCookie(r), MaxAge: 7 * 24 * 3600,
	})
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// loginBlocked responde 429 con Retry-After, sin revelar si el
// usuario existe. El login de OAuth pasa por este mismo handler.
func (a *app) loginBlocked(w http.ResponseWriter, r *http.Request, next string, retry time.Duration) {
	secs := int(retry.Seconds()) + 1
	w.Header().Set("Retry-After", fmt.Sprint(secs))
	w.WriteHeader(http.StatusTooManyRequests)
	espera := fmt.Sprintf("%d segundos", secs)
	if secs >= 120 {
		espera = fmt.Sprintf("%d minutos", (secs+59)/60)
	} else if secs >= 60 {
		espera = "1 minuto"
	}
	a.renderLogin(w, r, next, "Demasiados intentos. Espera "+espera+" e intentalo de nuevo.")
}

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	a.store.deleteSession(a.sessionToken(r))
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: a.secureCookie(r)})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// safeNext solo permite rutas locales. Rechaza //host y /\\host (el
// navegador trata la barra invertida como barra: open redirect), y
// cualquier control o espacio que pueda disfrazar el destino.
func safeNext(next string) string {
	if next == "" || next[0] != '/' || strings.ContainsAny(next, "\\ \t\r\n") {
		return "/"
	}
	if len(next) > 1 && next[1] == '/' {
		return "/"
	}
	if u, err := url.Parse(next); err != nil || u.Scheme != "" || u.Host != "" {
		return "/"
	}
	return next
}
