package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

const sessionCookie = "thowishell_session"

// rateLimiter simple en memoria: 10 fallos en 5 minutos por IP+usuario.
type rateLimiter struct {
	mu   sync.Mutex
	hits map[string][]time.Time
}

func newRateLimiter() *rateLimiter { return &rateLimiter{hits: map[string][]time.Time{}} }

func (l *rateLimiter) blocked(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cut := time.Now().Add(-5 * time.Minute)
	keep := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if t.After(cut) {
			keep = append(keep, t)
		}
	}
	l.hits[key] = keep
	return len(keep) >= 10
}

func (l *rateLimiter) fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.hits[key] = append(l.hits[key], time.Now())
}

func clientIP(r *http.Request) string {
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		return strings.TrimSpace(strings.Split(xff, ",")[0])
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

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
			http.Redirect(w, r, "/login?next="+next, http.StatusSeeOther)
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
	user := r.FormValue("user")
	pass := r.FormValue("pass")
	next := safeNext(r.FormValue("next"))
	key := clientIP(r) + "|" + user
	if a.limit.blocked(key) {
		w.WriteHeader(http.StatusTooManyRequests)
		a.renderLogin(w, r, next, "Demasiados intentos. Espera unos minutos.")
		return
	}
	id, ok := a.store.checkLogin(user, pass)
	if !ok {
		a.limit.fail(key)
		w.WriteHeader(http.StatusUnauthorized)
		a.renderLogin(w, r, next, "Usuario o contrasena incorrectos.")
		return
	}
	a.unlockSecrets(pass) // clave de secretos permanentes, solo en memoria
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

func (a *app) logout(w http.ResponseWriter, r *http.Request) {
	a.store.deleteSession(a.sessionToken(r))
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", MaxAge: -1, HttpOnly: true})
	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

// safeNext solo permite rutas locales.
func safeNext(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	return next
}
