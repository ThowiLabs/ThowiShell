package main

// EXPERIMENTAL (sin commit): speedtest en dos modos que comparten
// la misma ventana/gauge (componente en assets/speedtest.js):
//   - enlace:   navegador <-> este servidor (LAN o tunel).
//   - internet: este servidor <-> Cloudflare (salida real de la
//     instancia), progreso en vivo por SSE.
// Endpoints POST con sesion y CSRF (requireAuth), acotados en
// tiempo y bytes, UNA prueba a la vez en todo el servidor (no por
// sesion: varias sesiones no multiplican el consumo) y con
// cooldown entre pruebas. El modo internet
// solo habla con el endpoint publico fijo de Cloudflare: el cliente
// no puede pasar URLs (sin SSRF).

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"html"
	"io"
	mrand "math/rand/v2"
	"net/http"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	speedMaxSeconds = 8
	speedMaxBytes   = 256 << 20 // 256 MiB por fase
	speedChunk      = 64 << 10
)

// Limite global del speedtest: una sola fase de transferencia en
// todo el servidor a la vez (antes era por sesion y N sesiones
// saturaban N veces el enlace/cuota) y cooldown al terminar: el
// modo internet consume ancho de banda real de la instancia, asi
// que espera mas entre pruebas; el modo enlace permite encadenar
// las fases de una misma prueba (descarga y luego subida) pero no
// repetir pruebas en bucle. Son variables para bajarlas en tests.
var (
	speedInternetCooldown = 60 * time.Second
	speedLinkCooldown     = 10 * time.Second
	// Ventana en la que descarga+subida cuentan como la misma
	// prueba de enlace y no les aplica el cooldown entre si.
	speedLinkPhaseWindow = 30 * time.Second
)

type speedGate struct {
	sync.Mutex
	busy          bool
	cooldownUntil time.Time // no empezar otra prueba hasta aqui
	lastLinkPhase time.Time // ultima fase de enlace terminada
}

var speedGlobal speedGate

// speedAcquire reserva el speedtest global. internet=true para el
// modo contra Cloudflare. Devuelve release y, si no hay hueco, la
// espera restante para el Retry-After.
func speedAcquire(internet bool) (func(), time.Duration, bool) {
	now := time.Now()
	speedGlobal.Lock()
	defer speedGlobal.Unlock()
	if speedGlobal.busy {
		return nil, 5 * time.Second, false
	}
	if now.Before(speedGlobal.cooldownUntil) {
		// Excepcion: encadenar la otra fase de la misma prueba de
		// enlace (descarga -> subida) dentro de su ventana.
		sameLinkTest := !internet && !speedGlobal.lastLinkPhase.IsZero() &&
			now.Sub(speedGlobal.lastLinkPhase) <= speedLinkPhaseWindow
		if !sameLinkTest {
			return nil, time.Until(speedGlobal.cooldownUntil), false
		}
	}
	speedGlobal.busy = true
	return func() {
		speedGlobal.Lock()
		speedGlobal.busy = false
		if internet {
			speedGlobal.cooldownUntil = time.Now().Add(speedInternetCooldown)
			speedGlobal.lastLinkPhase = time.Time{}
		} else {
			speedGlobal.cooldownUntil = time.Now().Add(speedLinkCooldown)
			speedGlobal.lastLinkPhase = time.Now()
		}
		speedGlobal.Unlock()
	}, 0, true
}

// speedAcquireHTTP reserva o responde 429 con Retry-After.
func speedAcquireHTTP(w http.ResponseWriter, internet bool) (func(), bool) {
	release, wait, ok := speedAcquire(internet)
	if !ok {
		secs := int(wait.Seconds()) + 1
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		http.Error(w, "speedtest ocupado o en espera: reintenta en "+strconv.Itoa(secs)+" s", http.StatusTooManyRequests)
		return nil, false
	}
	return release, true
}

// speedResetGate deja la puerta como nueva (tests).
func speedResetGate() {
	speedGlobal.Lock()
	speedGlobal.busy = false
	speedGlobal.cooldownUntil = time.Time{}
	speedGlobal.lastLinkPhase = time.Time{}
	speedGlobal.Unlock()
}

// speedParams acota segundos y MiB pedidos por el cliente.
func speedParams(r *http.Request) (time.Duration, int64) {
	seg, _ := strconv.Atoi(r.URL.Query().Get("seg"))
	if seg <= 0 || seg > speedMaxSeconds {
		seg = 6
	}
	mb, _ := strconv.Atoi(r.URL.Query().Get("mb"))
	max := int64(speedMaxBytes)
	if mb > 0 && int64(mb)<<20 < max {
		max = int64(mb) << 20
	}
	return time.Duration(seg) * time.Second, max
}

func speedNoStore(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}

// speedPing: respuesta minima para medir latencia y jitter.
func (a *app) speedPing(w http.ResponseWriter, r *http.Request) {
	speedNoStore(w)
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(`{"ok":true}`))
}

// speedDownload sirve datos incompresibles (aleatorios) hasta que
// el cliente corta, vence el tiempo o se llega al tope de bytes.
func (a *app) speedDownload(w http.ResponseWriter, r *http.Request) {
	release, ok := speedAcquireHTTP(w, false)
	if !ok {
		return
	}
	defer release()
	dur, max := speedParams(r)
	// Un lector lento no retiene la fase (ni el hueco global) mas
	// alla de su duracion: deadline de escritura por respuesta.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(dur + 2*time.Second))
	speedNoStore(w)
	w.Header().Set("Content-Type", "application/octet-stream")
	flusher, _ := w.(http.Flusher)
	var seed [32]byte
	_, _ = rand.Read(seed[:])
	rng := mrand.New(mrand.NewChaCha8(seed))
	buf := make([]byte, speedChunk)
	deadline := time.Now().Add(dur)
	var sent int64
	for sent < max && time.Now().Before(deadline) {
		if r.Context().Err() != nil {
			return
		}
		n := int64(len(buf))
		if sent+n > max {
			n = max - sent
		}
		for i := int64(0); i+8 <= n; i += 8 {
			binary.LittleEndian.PutUint64(buf[i:], rng.Uint64())
		}
		if _, err := w.Write(buf[:n]); err != nil {
			return
		}
		sent += n
		if flusher != nil {
			flusher.Flush()
		}
	}
}

// speedUpload descarta lo recibido y reporta bytes y segundos.
func (a *app) speedUpload(w http.ResponseWriter, r *http.Request) {
	release, ok := speedAcquireHTTP(w, false)
	if !ok {
		return
	}
	defer release()
	dur, max := speedParams(r)
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(dur + 2*time.Second))
	start := time.Now()
	n, _ := io.Copy(io.Discard, io.LimitReader(r.Body, max))
	speedNoStore(w)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"bytes":    n,
		"segundos": time.Since(start).Seconds(),
	})
}

// speedtestModalHTML: ventana limpia tipo speedtest: una columna,
// el circulo GO como unico control y metadatos debajo. El JS vive
// en assets/speedtest.js y el CSS en assets/app.css.
func (a *app) speedtestModalHTML(r *http.Request) string {
	esc := html.EscapeString
	phase := func(id, label, unit string) string {
		return `<div class="st-phase" data-phase="` + id + `"><span>` + label + `</span>` +
			`<strong class="st-val" data-phase="` + id + `">—</strong><small>` + unit + `</small></div>`
	}
	return `<div class="backdrop" id="speedtest-modal" role="dialog" aria-modal="true" aria-label="Speedtest">` +
		`<div class="dialog st-dialog">` +
		`<button class="icon-btn st-close" type="button" data-close-modal aria-label="Cerrar">` + iconX + `</button>` +
		`<div class="st" id="speedtest" data-state="idle" data-csrf="` + esc(a.csrfToken(r)) + `" data-app-name="` + esc(a.appName()) + `">` +
		`<div class="st-phases">` +
		phase("ping", "Ping", "ms") + phase("down", "Descarga", "Mbps") + phase("up", "Subida", "Mbps") +
		`</div>` +
		`<div class="st-stage">` +
		`<svg class="st-gauge" viewBox="0 0 300 300" role="img" aria-label="Medidor de velocidad">` +
		`<defs><linearGradient id="st-grad-down" x1="0" y1="1" x2="1" y2="0">` +
		`<stop offset="0" class="st-stop-cian"/><stop offset="1" class="st-stop-azul"/></linearGradient>` +
		`<linearGradient id="st-grad-up" x1="0" y1="1" x2="1" y2="0">` +
		`<stop offset="0" class="st-stop-morado"/><stop offset="1" class="st-stop-rosa"/></linearGradient></defs>` +
		`<circle class="st-track" cx="150" cy="150" r="140"/>` +
		`<circle class="st-arc" cx="150" cy="150" r="140"/>` +
		`<circle class="st-dot" cx="150" cy="10" r="5"/>` +
		`<g class="st-ticks"></g></svg>` +
		`<button class="st-go" type="button" aria-label="Iniciar prueba"><span>GO</span></button>` +
		`<button class="st-center" type="button" aria-label="Cancelar prueba">` +
		`<span class="st-label"></span>` +
		`<span class="st-num">0</span><span class="st-unit">Mbps</span>` +
		`</button>` +
		`<button class="st-again" type="button" aria-label="Repetir prueba">` +
		`<svg viewBox="0 0 24 24"><path d="M20 12a8 8 0 1 1-2.3-5.6"/><path d="M20 3v4h-4"/></svg>` +
		`<span>Repetir</span></button>` +
		`</div>` +
		`<p class="st-hint">Toca el medidor para cancelar</p>` +
		`<p class="st-error" role="alert"></p>` +
		`<div class="st-modes" role="group" aria-label="Modo de prueba">` +
		`<button class="st-mode active" type="button" data-mode="enlace" title="Mi enlace" aria-label="Mi enlace"><svg viewBox="0 0 24 24" aria-hidden="true"><path d="M10 14a5 5 0 0 0 7.1 0l2.4-2.4a5 5 0 0 0-7.1-7.1L11 5.9"/><path d="M14 10a5 5 0 0 0-7.1 0L4.5 12.4a5 5 0 0 0 7.1 7.1L13 18.1"/></svg></button>` +
		`<span class="st-mode-sep" aria-hidden="true"><svg viewBox="0 0 24 24"><path d="M7 4 3 8l4 4"/><path d="M3 8h14"/><path d="m17 20 4-4-4-4"/><path d="M21 16H7"/></svg></span>` +
		`<button class="st-mode" type="button" data-mode="internet" title="Internet" aria-label="Internet"><svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3a15 15 0 0 1 0 18"/><path d="M12 3a15 15 0 0 0 0 18"/></svg></button></div>` +
		`<div class="st-meta">` +
		`<div class="st-meta-side"><span class="st-meta-icon"><svg viewBox="0 0 24 24"><circle cx="12" cy="8" r="4"/><path d="M4 21c1.5-4 5-6 8-6s6.5 2 8 6"/></svg></span>` +
		`<span><small class="st-meta-left-label">Tu conexion</small><strong class="st-meta-left-val">` + esc(a.limit.clientIP(r)) + `</strong></span></div>` +
		`<div class="st-meta-side right"><span><small class="st-meta-right-label">Servidor</small><strong class="st-meta-right-val">` + esc(a.appName()) + ` · ` + esc(r.Host) + `</strong></span>` +
		`<span class="st-meta-icon"><svg viewBox="0 0 24 24"><rect x="3" y="4" width="18" height="7" rx="2"/><rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 7.5h.01M7 16.5h.01"/></svg></span></div>` +
		`</div>` +
		`<p class="st-note">Mide el enlace entre tu navegador y este servidor (LAN o tunel), no tu conexion a internet.</p>` +
		`</div></div></div>`
}

// --- Modo internet: este servidor <-> Cloudflare. ---

// Endpoint publico fijo, sin cuenta ni API key. Es variable solo
// para poder apuntar a un servidor falso en tests; el cliente
// nunca puede cambiarlo.
var speedCFBaseURL = "https://speed.cloudflare.com"

// Duracion de cada fase de descarga/subida a internet.
var speedInternetPhase = 5 * time.Second

const (
	speedCFWorkers   = 4          // flujos en paralelo
	speedCFDownBytes = 25_000_000 // maximo que acepta __down
	speedCFUpBytes   = 10_000_000 // por peticion de subida
)

type speedEvent struct {
	Phase  string  `json:"phase"`
	Ms     float64 `json:"ms"`
	Mbps   float64 `json:"mbps"`
	Ping   float64 `json:"ping"`
	Down   float64 `json:"down"`
	Up     float64 `json:"up"`
	Server string  `json:"server,omitempty"`
	Error  string  `json:"error,omitempty"`
}

func speedCFClient() *http.Client {
	return &http.Client{Transport: &http.Transport{
		MaxIdleConnsPerHost: speedCFWorkers * 2,
		ForceAttemptHTTP2:   true,
	}}
}

func speedCFRequest(ctx context.Context, method, path string, body io.Reader, length int64) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, speedCFBaseURL+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "ThowiShell/"+version)
	req.Header.Set("Cache-Control", "no-store")
	if length > 0 {
		req.ContentLength = length
	}
	return req, nil
}

// speedCFServer: nombre del servidor de prueba segun cabeceras de
// Cloudflare (colo y ciudad del cliente), ej. "Cloudflare · DFW".
func speedCFServer(h http.Header) string {
	colo := h.Get("colo")
	if colo == "" {
		colo = h.Get("cf-meta-colo")
	}
	if colo == "" {
		return "Cloudflare"
	}
	return "Cloudflare · " + colo
}

// speedInternet mide ping/descarga/subida de la instancia contra
// Cloudflare y manda el progreso en vivo por SSE.
func (a *app) speedInternet(w http.ResponseWriter, r *http.Request) {
	release, ok := speedAcquireHTTP(w, true)
	if !ok {
		return
	}
	defer release()
	speedNoStore(w)
	w.Header().Set("Cache-Control", "no-store, no-transform") // sin compresion: es SSE
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	flusher, _ := w.(http.Flusher)
	var mu sync.Mutex
	send := func(ev speedEvent) {
		b, _ := json.Marshal(ev)
		mu.Lock()
		_, _ = w.Write(append(append([]byte("data: "), b...), '\n', '\n'))
		mu.Unlock()
		if flusher != nil {
			flusher.Flush()
		}
	}
	ctx := r.Context()
	client := speedCFClient()
	fail := func(que string, err error) {
		if ctx.Err() != nil {
			return // cancelado por el cliente
		}
		send(speedEvent{Phase: "error",
			Error: "No se pudo medir " + que + " contra Cloudflare: " + err.Error()})
	}
	ping, server, err := speedCFPing(ctx, client, send)
	if err != nil {
		fail("el ping", err)
		return
	}
	down, srv, err := speedCFTransfer(ctx, client, false, send)
	if srv != "" {
		server = srv
	}
	if err != nil {
		fail("la descarga", err)
		return
	}
	up, srv, err := speedCFTransfer(ctx, client, true, send)
	if srv != "" {
		server = srv
	}
	if err != nil {
		fail("la subida", err)
		return
	}
	send(speedEvent{Phase: "done", Ping: ping, Down: down, Up: up, Server: server})
}

// speedCFPing: 9 muestras a __down?bytes=0, mediana sin la primera.
func speedCFPing(ctx context.Context, client *http.Client, send func(speedEvent)) (float64, string, error) {
	var samples []float64
	server := "Cloudflare"
	for i := 0; i < 9; i++ {
		req, err := speedCFRequest(ctx, http.MethodGet, "/__down?bytes=0", nil, 0)
		if err != nil {
			return 0, server, err
		}
		t0 := time.Now()
		resp, err := client.Do(req)
		if err != nil {
			return 0, server, err
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return 0, server, &speedCFError{resp.Status}
		}
		server = speedCFServer(resp.Header)
		ms := float64(time.Since(t0).Microseconds()) / 1000
		samples = append(samples, ms)
		// La primera muestra calienta DNS/TLS y sale altisima:
		// no se manda. Despues va la mediana corrida, que la
		// ventana muestra subiendo suave desde 0.
		if len(samples) > 1 {
			send(speedEvent{Phase: "ping", Ms: speedMedian(samples[1:]), Server: server})
		}
		select {
		case <-ctx.Done():
			return 0, server, ctx.Err()
		case <-time.After(70 * time.Millisecond):
		}
	}
	return speedMedian(samples[1:]), server, nil
}

// speedMedian: mediana de las muestras (sin tocar el original).
func speedMedian(samples []float64) float64 {
	b := append([]float64(nil), samples...)
	sort.Float64s(b)
	return b[len(b)/2]
}

// speedLiveMbps: Mbps en vivo conservador. El denominador nunca
// baja de 1.5 s, asi la cifra arranca cerca de 0 y sube hacia el
// promedio real sin el pico inicial de los buffers. Nunca supera
// el promedio acumulado medido hasta ese momento.
func speedLiveMbps(bytes int64, elapsedSec float64) float64 {
	if elapsedSec < 1.5 {
		elapsedSec = 1.5
	}
	return float64(bytes) * 8 / elapsedSec / 1e6
}

type speedCFError struct{ status string }

func (e *speedCFError) Error() string { return "Cloudflare respondio " + e.status }

// speedCountReader cuenta bytes al pasar (subida) o al leerse.
type speedCountReader struct {
	r io.Reader
	n *atomic.Int64
}

func (c speedCountReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n.Add(int64(n))
	return n, err
}

// speedCycleReader repite un bloque aleatorio hasta agotar length.
type speedCycleReader struct {
	buf  []byte
	left int64
	pos  int
}

func (c *speedCycleReader) Read(p []byte) (int, error) {
	if c.left <= 0 {
		return 0, io.EOF
	}
	n := 0
	for n < len(p) && int64(n) < c.left {
		m := copy(p[n:], c.buf[c.pos:])
		c.pos = (c.pos + m) % len(c.buf)
		n += m
	}
	c.left -= int64(n)
	return n, nil
}

// speedCFTransfer corre una fase (descarga o subida) con varios
// flujos en paralelo durante speedInternetPhase, emitiendo el
// Mbps en vivo. Acotada tambien por speedMaxBytes.
func speedCFTransfer(ctx context.Context, client *http.Client, upload bool, send func(speedEvent)) (float64, string, error) {
	phase := "down"
	if upload {
		phase = "up"
	}
	ctx, cancel := context.WithTimeout(ctx, speedInternetPhase)
	defer cancel()
	var total atomic.Int64
	var server atomic.Value
	server.Store("")
	var firstErr atomic.Value
	var wg sync.WaitGroup
	chunk := make([]byte, speedChunk)
	_, _ = rand.Read(chunk)
	worker := func() {
		defer wg.Done()
		for ctx.Err() == nil && total.Load() < speedMaxBytes {
			var req *http.Request
			var err error
			if upload {
				body := speedCountReader{
					r: &speedCycleReader{buf: chunk, left: speedCFUpBytes},
					n: &total,
				}
				req, err = speedCFRequest(ctx, http.MethodPost, "/__up", body, speedCFUpBytes)
			} else {
				req, err = speedCFRequest(ctx, http.MethodGet,
					"/__down?bytes="+strconv.Itoa(speedCFDownBytes), nil, 0)
			}
			if err != nil {
				firstErr.Store(err)
				return
			}
			resp, err := client.Do(req)
			if err != nil {
				if ctx.Err() == nil {
					firstErr.Store(err)
				}
				return
			}
			server.Store(speedCFServer(resp.Header))
			if resp.StatusCode != http.StatusOK {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				firstErr.Store(&speedCFError{resp.Status})
				return
			}
			if upload {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
			} else {
				// Tope por respuesta ademas del global: un servidor
				// que mande mas de lo pedido no se lee entero.
				_, _ = io.Copy(io.Discard, speedCountReader{r: io.LimitReader(resp.Body, speedCFDownBytes+1), n: &total})
			}
			resp.Body.Close()
		}
	}
	start := time.Now()
	for i := 0; i < speedCFWorkers; i++ {
		wg.Add(1)
		go worker()
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
loop:
	for {
		select {
		case <-done:
			break loop
		case <-tick.C:
			el := time.Since(start).Seconds()
			if el > 0.15 {
				send(speedEvent{Phase: phase,
					Mbps:   speedLiveMbps(total.Load(), el),
					Server: server.Load().(string)})
			}
			if total.Load() >= speedMaxBytes {
				cancel()
			}
		}
	}
	el := time.Since(start).Seconds()
	if el > speedInternetPhase.Seconds() {
		el = speedInternetPhase.Seconds()
	}
	bytes := total.Load()
	if bytes == 0 {
		if err, ok := firstErr.Load().(error); ok && err != nil {
			return 0, server.Load().(string), err
		}
		return 0, server.Load().(string), &speedCFError{"sin datos"}
	}
	mbps := float64(bytes) * 8 / el / 1e6
	send(speedEvent{Phase: phase, Mbps: mbps, Server: server.Load().(string)})
	return mbps, server.Load().(string), nil
}
