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
// Tres contadores por intento fallido:
//   - IP+usuario: 5 fallos en 15 min bloquea (fuerza bruta a una cuenta).
//   - IP sola: 20 fallos en 15 min bloquea (credential stuffing).
//   - Cuenta sola: 30 fallos en 15 min bloquea venga de la IP que venga
//     (rotar IPs no anula el limite; el bloqueo nunca es permanente).
// Antes de verificar la contrasena el intento se RESERVA (reserve):
// los intentos en vuelo cuentan contra el tope, asi una rafaga en
// paralelo no pasa el bloqueo antes de registrar los fallos.
// El bloqueo crece por nivel: 1, 5, 15 y 60 minutos maximo. Nunca es
// permanente. Un login correcto limpia ambos contadores de esa IP.
// El nivel se olvida tras 24 h sin fallos; los registros viejos se
// limpian a los 7 dias.

const (
	loginWindow      = 15 * time.Minute
	loginMaxUserIP   = 5
	loginMaxIP       = 20
	loginMaxAccount  = 30
	loginLevelMemory = 24 * time.Hour
	loginRecordTTL   = 7 * 24 * time.Hour
)

var loginBlockSteps = []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour}

type loginLimiter struct {
	db       *sql.DB
	trust    proxyTrust
	now      func() time.Time
	mu       sync.Mutex
	inflight map[string]int // intentos reservados aun verificando
}

func newLoginLimiter(st *store, trust proxyTrust) *loginLimiter {
	l := &loginLimiter{trust: trust, now: time.Now}
	if st != nil {
		l.db = st.db
	}
	return l
}

func loginKeys(ip, user string) (ipKey, userKey, accountKey string) {
	user = strings.ToLower(strings.TrimSpace(user))
	if len(user) > 128 {
		user = user[:128]
	}
	return "ip:" + ip, "ipuser:" + ip + "|" + user, "user:" + user
}

// loginCounters: las tres claves con su tope, en orden de chequeo.
func loginCounters(ip, user string) []struct {
	key string
	max int
} {
	ipKey, userKey, accountKey := loginKeys(ip, user)
	return []struct {
		key string
		max int
	}{{userKey, loginMaxUserIP}, {ipKey, loginMaxIP}, {accountKey, loginMaxAccount}}
}

// retryAfter dice si ip/usuario esta bloqueado y cuanto falta.
func (l *loginLimiter) retryAfter(ip, user string) (time.Duration, bool) {
	if l == nil || l.db == nil {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	var worst time.Duration
	for _, kc := range loginCounters(ip, user) {
		key := kc.key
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
	return l.recordFailLocked(ip, user)
}

// recordFailLocked: el llamador ya tiene l.mu.
func (l *loginLimiter) recordFailLocked(ip, user string) time.Duration {
	now := l.now()
	_, _ = l.db.Exec(`DELETE FROM login_attempts WHERE updated < ?`, now.Add(-loginRecordTTL).Unix())
	var blocked time.Duration
	for _, kc := range loginCounters(ip, user) {
		if d := l.failKey(kc.key, kc.max, now); d > blocked {
			blocked = d
		}
	}
	return blocked
}

// reserve aparta el intento ANTES de verificar la contrasena: si ya
// hay bloqueo vigente, o los fallos de la ventana mas los intentos en
// vuelo alcanzan el tope de algun contador, devuelve (espera, true)
// sin verificar nada. Si reserva, el llamador debe cerrar con
// finishFail, finishSuccess o release (error ajeno al intento).
func (l *loginLimiter) reserve(ip, user string) (time.Duration, bool) {
	if l == nil || l.db == nil {
		return 0, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	counters := loginCounters(ip, user)
	for _, kc := range counters {
		var fails int
		var windowStart, blockedUntil int64
		err := l.db.QueryRow(`SELECT fails,window_start,blocked_until FROM login_attempts WHERE key=?`, kc.key).
			Scan(&fails, &windowStart, &blockedUntil)
		if err != nil && err != sql.ErrNoRows {
			log.Printf("rate limit login: %v", err)
			continue
		}
		if d := time.Unix(blockedUntil, 0).Sub(now); d > 0 {
			return d, true
		}
		if windowStart == 0 || now.Sub(time.Unix(windowStart, 0)) > loginWindow {
			fails = 0
		}
		if fails+l.inflight[kc.key] >= kc.max {
			// Tope alcanzado entre fallos e intentos en vuelo: la
			// espera es corta si solo es concurrencia (al terminar
			// un intento se libera hueco); si son fallos, lo que
			// queda de ventana.
			retry := 5 * time.Second
			if fails >= kc.max && windowStart > 0 {
				if d := time.Unix(windowStart, 0).Add(loginWindow).Sub(now); d > retry {
					retry = d
				}
			}
			return retry, true
		}
	}
	if l.inflight == nil {
		l.inflight = map[string]int{}
	}
	for _, kc := range counters {
		l.inflight[kc.key]++
	}
	return 0, false
}

func (l *loginLimiter) unreserveLocked(ip, user string) {
	for _, kc := range loginCounters(ip, user) {
		if l.inflight[kc.key] > 0 {
			l.inflight[kc.key]--
		}
	}
}

// release cierra una reserva sin contar fallo ni exito (p. ej. el
// semaforo de Argon2 estaba lleno y no se llego a verificar).
func (l *loginLimiter) release(ip, user string) {
	if l == nil || l.db == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unreserveLocked(ip, user)
}

// finishFail cierra la reserva contando el fallo, todo bajo el mismo
// mutex: ningun intento nuevo puede colarse entre liberar y contar.
func (l *loginLimiter) finishFail(ip, user string) time.Duration {
	if l == nil || l.db == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unreserveLocked(ip, user)
	return l.recordFailLocked(ip, user)
}

// finishSuccess cierra la reserva y limpia los contadores.
func (l *loginLimiter) finishSuccess(ip, user string) {
	if l == nil || l.db == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.unreserveLocked(ip, user)
	l.recordSuccessLocked(ip, user)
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

// recordSuccess limpia los contadores tras entrar bien (quien sabe la
// contrasena no necesita seguir castigado por fallos ajenos).
func (l *loginLimiter) recordSuccess(ip, user string) {
	if l == nil || l.db == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recordSuccessLocked(ip, user)
}

func (l *loginLimiter) recordSuccessLocked(ip, user string) {
	ipKey, userKey, accountKey := loginKeys(ip, user)
	_, _ = l.db.Exec(`DELETE FROM login_attempts WHERE key IN (?,?,?)`, ipKey, userKey, accountKey)
}

// --- IP real y deteccion de proxy ---

// proxyTrust decide de quien se aceptan cabeceras de proxy
// (X-Forwarded-For, X-Real-IP, Forwarded, CF-Connecting-IP,
// X-Forwarded-Proto). Solo se leen si la conexion directa viene de un
// proxy confiable; el resto manda la IP de la conexion, digan lo que
// digan las cabeceras:
//   - auto (defecto): solo loopback (127.0.0.0/8 y ::1). Es el caso
//     cloudflared/Caddy/nginx/tunel en la misma maquina: el proxy
//     conecta desde loopback y la IP real viaja en la cabecera que el
//     proxy garantiza (CF-Connecting-IP tras Cloudflare, XFF tras
//     Caddy/nginx). Un cliente de la LAN o de internet conecta con su
//     IP real y NO puede suplantar otra con cabeceras.
//   - lista de IP/CIDR separados por comas: solo esos proxies exactos
//     (p. ej. el contenedor o la maquina del proxy en la LAN:
//     TRUST_PROXY=172.17.0.1 o TRUST_PROXY=192.168.1.10/32). Pon el
//     CIDR mas estrecho posible; una red ancha deja suplantar a
//     cualquiera dentro de ella.
//   - siempre: confiar siempre (solo si el puerto no es alcanzable
//     sin pasar por el proxy; si lo es, cualquiera falsifica su IP).
//   - nunca: ignorar cabeceras, usar siempre la IP de la conexion.
//
// El proxy confiable debe sobrescribir o borrar esas cabeceras en lo
// que reenvia (cloudflared y Caddy/nginx bien configurados lo hacen);
// si las deja pasar tal cual, el cliente puede inyectarlas a traves
// del proxy.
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
			if p.Bits() == 0 {
				return proxyTrust{}, fmt.Errorf("TRUST_PROXY invalido: %q confia en todo el mundo; usa siempre si eso es lo que quieres", part)
			}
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

// isLoopbackProxy: en modo auto solo el loopback es proxy confiable.
// Antes se confiaba en toda red privada y cualquier equipo de la LAN
// podia suplantar su IP (y anular el rate limit) con una cabecera.
func isLoopbackProxy(a netip.Addr) bool {
	return a.Unmap().IsLoopback()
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
	default: // auto: solo loopback
		return isLoopbackProxy(a)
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
