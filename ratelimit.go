package main

import (
	"database/sql"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"
)

// Rate limit de login persistente (SQLite): sobrevive a reinicios.
// Dos contadores por intento fallido:
//   - IP+usuario: 5 fallos en 15 min bloquea (fuerza bruta a una cuenta).
//   - IP sola: 20 fallos en 15 min bloquea (credential stuffing).
// El bloqueo crece por nivel: 1, 5, 15 y 60 minutos maximo. Nunca es
// permanente. Un login correcto limpia ambos contadores de esa IP.
// El nivel se olvida tras 24 h sin fallos; los registros viejos se
// limpian a los 7 dias.

const (
	loginWindow      = 15 * time.Minute
	loginMaxUserIP   = 5
	loginMaxIP       = 20
	loginLevelMemory = 24 * time.Hour
	loginRecordTTL   = 7 * 24 * time.Hour
)

var loginBlockSteps = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

type loginLimiter struct {
	db    *sql.DB
	trust proxyTrust
	now   func() time.Time
	mu    sync.Mutex
}

func newLoginLimiter(st *store, trust proxyTrust) *loginLimiter {
	l := &loginLimiter{trust: trust, now: time.Now}
	if st != nil {
		l.db = st.db
	}
	return l
}

func loginKeys(ip, user string) (ipKey, userKey string) {
	user = strings.ToLower(strings.TrimSpace(user))
	if len(user) > 128 {
		user = user[:128]
	}
	return "ip:" + ip, "ipuser:" + ip + "|" + user
}

// retryAfter dice si ip/usuario esta bloqueado y cuanto falta.
func (l *loginLimiter) retryAfter(ip, user string) (time.Duration, bool) {
	if l == nil || l.db == nil {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	ipKey, userKey := loginKeys(ip, user)
	var worst time.Duration
	for _, key := range []string{ipKey, userKey} {
		var blockedUntil int64
		err := l.db.QueryRow(`SELECT blocked_until FROM login_attempts WHERE key=?`, key).Scan(&blockedUntil)
		if err != nil {
			if err != sql.ErrNoRows {
				log.Printf("rate limit login: %v", err)
			}
			continue
		}
		if d := time.Unix(blockedUntil, 0).Sub(now); d > worst {
			worst = d
		}
	}
	return worst, worst > 0
}

// recordFail suma un fallo a ambos contadores. Si este fallo dispara
// un bloqueo devuelve su duracion; si no, 0.
func (l *loginLimiter) recordFail(ip, user string) time.Duration {
	if l == nil || l.db == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	_, _ = l.db.Exec(`DELETE FROM login_attempts WHERE updated < ?`, now.Add(-loginRecordTTL).Unix())
	ipKey, userKey := loginKeys(ip, user)
	var blocked time.Duration
	for _, kc := range []struct {
		key string
		max int
	}{{userKey, loginMaxUserIP}, {ipKey, loginMaxIP}} {
		if d := l.failKey(kc.key, kc.max, now); d > blocked {
			blocked = d
		}
	}
	return blocked
}

func (l *loginLimiter) failKey(key string, max int, now time.Time) time.Duration {
	var fails, level int
	var windowStart, blockedUntil, updated int64
	err := l.db.QueryRow(`SELECT fails,window_start,blocked_until,level,updated
		FROM login_attempts WHERE key=?`, key).
		Scan(&fails, &windowStart, &blockedUntil, &level, &updated)
	if err != nil && err != sql.ErrNoRows {
		log.Printf("rate limit login: %v", err)
		return 0
	}
	if blockedUntil > now.Unix() {
		return 0 // ya bloqueado: no se extiende
	}
	if updated > 0 && now.Sub(time.Unix(updated, 0)) > loginLevelMemory {
		level = 0 // el historial se olvida tras 24 h tranquilo
	}
	if windowStart == 0 || now.Sub(time.Unix(windowStart, 0)) > loginWindow {
		fails, windowStart = 0, now.Unix()
	}
	fails++
	var blocked time.Duration
	if fails >= max {
		step := level
		if step >= len(loginBlockSteps) {
			step = len(loginBlockSteps) - 1
		}
		blocked = loginBlockSteps[step]
		level++
		blockedUntil = now.Add(blocked).Unix()
		fails, windowStart = 0, now.Unix()
	}
	_, err = l.db.Exec(`INSERT INTO login_attempts(key,fails,window_start,blocked_until,level,updated)
		VALUES(?,?,?,?,?,?)
		ON CONFLICT(key) DO UPDATE SET fails=excluded.fails,
			window_start=excluded.window_start, blocked_until=excluded.blocked_until,
			level=excluded.level, updated=excluded.updated`,
		key, fails, windowStart, blockedUntil, level, now.Unix())
	if err != nil {
		log.Printf("rate limit login: %v", err)
		return 0
	}
	return blocked
}

// recordSuccess limpia los contadores de esa IP tras entrar bien.
func (l *loginLimiter) recordSuccess(ip, user string) {
	if l == nil || l.db == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	ipKey, userKey := loginKeys(ip, user)
	_, _ = l.db.Exec(`DELETE FROM login_attempts WHERE key IN (?,?)`, ipKey, userKey)
}

// --- IP real y deteccion de proxy ---

// proxyTrust decide de quien se aceptan cabeceras de proxy
// (X-Forwarded-For, X-Real-IP, Forwarded, CF-Connecting-IP):
//   - auto (defecto): solo si la conexion viene de loopback o red
//     privada (tunel Gradio, Caddy/nginx en la misma maquina o LAN,
//     contenedor). Una conexion directa de IP publica NO puede
//     falsificar su IP con cabeceras.
//   - siempre: confiar siempre (solo si el puerto no es alcanzable
//     sin pasar por el proxy).
//   - nunca: ignorar cabeceras, usar siempre la IP de la conexion.
//   - lista de IP/CIDR separados por comas: solo esos proxies.
type proxyTrust struct {
	mode string
	nets []netip.Prefix
}

func parseProxyTrust(s string) (proxyTrust, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	switch s {
	case "", "auto":
		return proxyTrust{mode: "auto"}, nil
	case "siempre", "always", "true", "1", "si":
		return proxyTrust{mode: "siempre"}, nil
	case "nunca", "never", "false", "0", "no":
		return proxyTrust{mode: "nunca"}, nil
	}
	t := proxyTrust{mode: "lista"}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			t.nets = append(t.nets, p.Masked())
			continue
		}
		if a, err := netip.ParseAddr(part); err == nil {
			t.nets = append(t.nets, netip.PrefixFrom(a, a.BitLen()))
			continue
		}
		return proxyTrust{}, fmt.Errorf("TRUST_PROXY invalido: %q (usa auto, siempre, nunca o IP/CIDR separados por comas)", part)
	}
	if len(t.nets) == 0 {
		return proxyTrust{}, fmt.Errorf("TRUST_PROXY invalido: %q", s)
	}
	return t, nil
}

func isLocalOrPrivate(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() {
		return true
	}
	// CGNAT 100.64.0.0/10: tuneles y redes de contenedores.
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{100, 64, 0, 0}), 10).Contains(a)
}

func (t proxyTrust) trusted(a netip.Addr) bool {
	a = a.Unmap()
	switch t.mode {
	case "siempre":
		return true
	case "nunca":
		return false
	case "lista":
		for _, n := range t.nets {
			if n.Contains(a) {
				return true
			}
		}
		return false
	default: // auto
		return isLocalOrPrivate(a)
	}
}

func remoteAddr(r *http.Request) (netip.Addr, bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	a, err := netip.ParseAddr(strings.Trim(host, "[]"))
	return a.Unmap(), err == nil
}

// trustedRemote: la conexion directa viene de un proxy confiable.
func (l *loginLimiter) trustedRemote(r *http.Request) bool {
	if l == nil {
		return false
	}
	a, ok := remoteAddr(r)
	return ok && l.trust.trusted(a)
}

// clientIP devuelve la IP real del cliente segun la confianza en
// proxies. Sin proxy confiable es la IP de la conexion, digan lo que
// digan las cabeceras.
func (l *loginLimiter) clientIP(r *http.Request) string {
	remote, ok := remoteAddr(r)
	if !ok {
		return r.RemoteAddr
	}
	if l == nil || !l.trust.trusted(remote) {
		return remote.String()
	}
	if ip, ok := forwardedClientIP(r, l.trust); ok {
		return ip.String()
	}
	return remote.String()
}

func parseIPValue(s string) (netip.Addr, bool) {
	s = strings.Trim(strings.TrimSpace(s), "\"")
	if host, _, err := net.SplitHostPort(s); err == nil {
		s = host
	}
	s = strings.Trim(s, "[]")
	if i := strings.IndexByte(s, '%'); i >= 0 { // zona IPv6
		s = s[:i]
	}
	a, err := netip.ParseAddr(s)
	return a.Unmap(), err == nil
}

func forwardedClientIP(r *http.Request, trust proxyTrust) (netip.Addr, bool) {
	// Cloudflare pone la IP real aqui; solo vale tras proxy confiable.
	if a, ok := parseIPValue(r.Header.Get("CF-Connecting-IP")); ok {
		return a, true
	}
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		var chain []netip.Addr
		for _, part := range strings.Split(xff, ",") {
			if a, ok := parseIPValue(part); ok {
				chain = append(chain, a)
			}
		}
		if len(chain) > 0 {
			// De derecha a izquierda: el primer salto que no es un
			// proxy confiable es el cliente. Asi un cliente que
			// inyecta entradas falsas a la izquierda no se esconde.
			for i := len(chain) - 1; i >= 0; i-- {
				if !trust.trusted(chain[i]) {
					return chain[i], true
				}
			}
			return chain[0], true
		}
	}
	if a, ok := parseIPValue(r.Header.Get("X-Real-IP")); ok {
		return a, true
	}
	// Forwarded: for=1.2.3.4, for="[::1]"
	for _, part := range strings.Split(r.Header.Get("Forwarded"), ",") {
		for _, kv := range strings.Split(part, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
			if ok && strings.EqualFold(k, "for") {
				if a, ok := parseIPValue(v); ok {
					return a, true
				}
			}
		}
	}
	return netip.Addr{}, false
}
