package main

// Tuneles multiproveedor: publican un puerto local con URL publica
// de Gradio (gradio.live, cliente FRP nativo en gradio.go) o de
// Cloudflare (trycloudflare.com, quick tunnel en cloudflared.go).
// El modo auto prueba la salud de cada proveedor, elige el sano y
// si el arranque falla prueba el otro; el proveedor que queda es
// el concreto que se guarda en la fila (provider), nunca "auto".
// Persistencia: la fila vive en SQLite; al reiniciar ThowiShell
// los tuneles marcados activos se relanzan solos. Gradio recupera
// la misma URL (la deriva del nombre de proxy guardado);
// cloudflared da una URL nueva en cada arranque. Detener conserva
// la fila para reactivar; eliminar la borra.
//
// Seguridad: la URL publica NO lleva la proteccion del panel: quien
// la tenga entra al servicio publicado tal cual, y el trafico HTTP
// pasa en claro por el relay del proveedor (Gradio/Hugging Face o
// Cloudflare), que puede leerlo y modificarlo (el TLS es solo
// hasta el relay). Por eso los
// puertos sensibles se deniegan y los tuneles nuevos caducan por
// defecto (TUNNEL_TTL_HOURS, 24 h; 0 = sin caducidad, solo si se
// pide expresamente).

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Proveedores de tunel. "auto" solo es un modo de creacion: la
// fila guarda siempre el proveedor concreto que arranco.
const (
	providerGradio      = "gradio"
	providerCloudflared = "cloudflared"
	providerAuto        = "auto"
)

// normalizeTunnelProvider valida un proveedor pedido (o guardado):
// vacio = gradio (compatibilidad con filas y clientes viejos) y
// "cloudflare" es alias de "cloudflared" (nombre en ThowiLabs-MCP).
func normalizeTunnelProvider(raw string, allowAuto bool) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", providerGradio:
		return providerGradio, nil
	case providerCloudflared, "cloudflare":
		return providerCloudflared, nil
	case providerAuto:
		if allowAuto {
			return providerAuto, nil
		}
	}
	if allowAuto {
		return "", fmt.Errorf("proveedor de tunel invalido: %q (auto, gradio o cloudflared)", raw)
	}
	return "", fmt.Errorf("proveedor de tunel invalido: %q (gradio o cloudflared)", raw)
}

func providerLabel(provider string) string {
	if provider == providerCloudflared {
		return "Cloudflared"
	}
	return "Gradio"
}

// tunnelOptions: ajustes avanzados de un tunel, para apps que
// exigen un Host concreto, origen HTTPS local o cabeceras fijas.
// Se aplican con un proxy HTTP local (solo loopback) entre el
// proveedor y el servicio, igual para Gradio y cloudflared (a
// cloudflared ademas se le pasan --http-host-header y
// --no-tls-verify). Sin ajustes no hay proxy: el trafico va
// directo como siempre, tambien para servicios no HTTP.
type tunnelOptions struct {
	HTTPHostHeader string
	OriginHTTPS    bool
	NoTLSVerify    bool // implica OriginHTTPS
	ExtraHeaders   map[string]string
}

func (o tunnelOptions) active() bool {
	return o.HTTPHostHeader != "" || o.OriginHTTPS || o.NoTLSVerify || len(o.ExtraHeaders) > 0
}

func (t tunnelRow) options() tunnelOptions {
	return tunnelOptions{HTTPHostHeader: t.HTTPHostHeader, OriginHTTPS: t.OriginHTTPS,
		NoTLSVerify: t.NoTLSVerify, ExtraHeaders: t.ExtraHeaders}
}

var (
	tunnelHostHeaderRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)
	tunnelHeaderNameRe = regexp.MustCompile(`^[!#$%&'*+.^_` + "`" + `|~0-9A-Za-z-]+$`)
)

// Cabeceras que nunca se fijan a mano: hop-by-hop, las que
// gestiona el proxy (Host va en su campo, X-Forwarded-* se
// calculan) o que romperian el framing de la peticion.
var tunnelHeaderDenied = map[string]bool{
	"host": true, "connection": true, "keep-alive": true,
	"proxy-connection": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true,
	"content-length": true, "proxy-authorization": true,
	"x-forwarded-for": true, "x-forwarded-host": true,
	"x-forwarded-proto": true, "x-forwarded-port": true,
	"cf-connecting-ip": true,
}

const (
	tunnelMaxExtraHeaders    = 20
	tunnelMaxHeaderValueLen  = 1024
	tunnelMaxExtraHeadersLen = 8192
)

// validateTunnelOptions normaliza y valida los ajustes. Falla
// cerrado: cualquier valor raro se rechaza antes de guardar.
func validateTunnelOptions(o tunnelOptions) (tunnelOptions, error) {
	o.HTTPHostHeader = strings.TrimSpace(o.HTTPHostHeader)
	if o.HTTPHostHeader != "" {
		if len(o.HTTPHostHeader) > 255 || !tunnelHostHeaderRe.MatchString(o.HTTPHostHeader) {
			return o, fmt.Errorf("http_host_header invalido: %q (solo host o host:puerto, sin esquema ni ruta)", o.HTTPHostHeader)
		}
		if _, port, err := net.SplitHostPort(o.HTTPHostHeader); err == nil {
			if n, _ := strconv.Atoi(port); n < 1 || n > 65535 {
				return o, fmt.Errorf("http_host_header invalido: puerto fuera de rango en %q", o.HTTPHostHeader)
			}
		}
	}
	if o.NoTLSVerify {
		o.OriginHTTPS = true // no verificar TLS solo tiene sentido en HTTPS
	}
	if len(o.ExtraHeaders) > tunnelMaxExtraHeaders {
		return o, fmt.Errorf("extra_headers: maximo %d cabeceras", tunnelMaxExtraHeaders)
	}
	total := 0
	clean := map[string]string{}
	for name, value := range o.ExtraHeaders {
		name = strings.TrimSpace(name)
		value = strings.TrimSpace(value)
		if !tunnelHeaderNameRe.MatchString(name) {
			return o, fmt.Errorf("extra_headers: nombre de cabecera invalido: %q", name)
		}
		if tunnelHeaderDenied[strings.ToLower(name)] {
			return o, fmt.Errorf("extra_headers: la cabecera %s no se puede fijar (la gestiona el tunel; el Host va en http_host_header)", name)
		}
		if strings.ContainsAny(value, "\r\n\x00") || len(value) > tunnelMaxHeaderValueLen {
			return o, fmt.Errorf("extra_headers: valor invalido para %s (sin saltos de linea, maximo %d caracteres)", name, tunnelMaxHeaderValueLen)
		}
		canon := http.CanonicalHeaderKey(name)
		if _, dup := clean[canon]; dup {
			return o, fmt.Errorf("extra_headers: cabecera repetida: %s", canon)
		}
		total += len(canon) + len(value)
		clean[canon] = value
	}
	if total > tunnelMaxExtraHeadersLen {
		return o, fmt.Errorf("extra_headers: demasiado grandes (maximo %d caracteres en total)", tunnelMaxExtraHeadersLen)
	}
	if len(clean) == 0 {
		clean = nil
	}
	o.ExtraHeaders = clean
	return o, nil
}

// parseExtraHeadersText lee las cabeceras del panel: una por
// linea, "Nombre: valor". Lineas vacias se ignoran.
func parseExtraHeadersText(text string) (map[string]string, error) {
	out := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, ok := strings.Cut(line, ":")
		if !ok || strings.TrimSpace(name) == "" {
			return nil, fmt.Errorf("cabecera invalida: %q (formato Nombre: valor, una por linea)", line)
		}
		out[strings.TrimSpace(name)] = strings.TrimSpace(value)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}

// startTunnelOriginProxy levanta el proxy local de ajustes
// avanzados: escucha solo en loopback en un puerto efimero y
// reenvia al servicio local aplicando Host, cabeceras extra,
// X-Forwarded-* y TLS de origen. Devuelve la direccion local a
// la que debe apuntar el proveedor y una funcion de cierre.
func startTunnelOriginProxy(row tunnelRow) (string, func(), error) {
	opts, err := validateTunnelOptions(row.options())
	if err != nil {
		return "", nil, err
	}
	scheme := "http"
	if opts.OriginHTTPS {
		scheme = "https"
	}
	target := &url.URL{Scheme: scheme, Host: net.JoinHostPort("127.0.0.1", strconv.Itoa(row.Port))}
	transport := &http.Transport{
		Proxy:               nil,
		DialContext:         (&net.Dialer{Timeout: 8 * time.Second}).DialContext,
		TLSHandshakeTimeout: 8 * time.Second,
	}
	if opts.OriginHTTPS {
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if opts.NoTLSVerify {
			tlsCfg.InsecureSkipVerify = true // pedido expresamente en ajustes avanzados
		}
		if host := opts.HTTPHostHeader; host != "" {
			if h, _, err := net.SplitHostPort(host); err == nil {
				host = h
			}
			tlsCfg.ServerName = host
		}
		transport.TLSClientConfig = tlsCfg
	}
	proxy := &httputil.ReverseProxy{
		FlushInterval: -1, // SSE en vivo, sin buffer
		Transport:     transport,
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.SetURL(target)
			origHost := pr.In.Host
			if opts.HTTPHostHeader != "" {
				pr.Out.Host = opts.HTTPHostHeader
			} else {
				pr.Out.Host = origHost
			}
			for name, value := range opts.ExtraHeaders {
				pr.Out.Header.Set(name, value)
			}
			if origHost != "" && pr.Out.Header.Get("X-Forwarded-Host") == "" {
				// cloudflared ya manda el host publico aqui; el
				// Host entrante puede venir reescrito por el.
				pr.Out.Header.Set("X-Forwarded-Host", origHost)
			}
			if pr.Out.Header.Get("X-Forwarded-Proto") == "" {
				pr.Out.Header.Set("X-Forwarded-Proto", "https") // la URL publica siempre es https
			}
			if ip, _, err := net.SplitHostPort(pr.In.RemoteAddr); err == nil && ip != "127.0.0.1" && ip != "::1" {
				pr.Out.Header.Set("X-Forwarded-For", ip)
			}
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			http.Error(w, "servicio local no responde", http.StatusBadGateway)
		},
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}
	srv := &http.Server{Handler: proxy, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 120 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return ln.Addr().String(), func() { _ = srv.Close() }, nil
}

type tunnelRow struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Provider string `json:"provider"`
	// Ajustes avanzados persistidos (ver tunnelOptions). Las
	// cabeceras extra no salen en JSON: pueden llevar secretos.
	HTTPHostHeader string            `json:"http_host_header,omitempty"`
	OriginHTTPS    bool              `json:"origin_https,omitempty"`
	NoTLSVerify    bool              `json:"no_tls_verify,omitempty"`
	ExtraHeaders   map[string]string `json:"-"`
	Proxy          string            `json:"-"`
	URL            string            `json:"url"`
	Desired        bool              `json:"-"`
	Created        int64             `json:"created"`
	Expires        int64             `json:"expires"` // 0 = sin caducidad
	Status         string            `json:"status"`
	Error          string            `json:"error,omitempty"`
	// LastCheck: ultima sonda de la URL publica (unix, 0 = aun no).
	LastCheck int64 `json:"last_check,omitempty"`
}

// sensitiveTunnelPorts: servicios que nunca deben salir a internet
// por un tunel sin auth anadida (SSH, bases de datos, Docker,
// escritorio remoto, paneles de administracion...). El puerto
// propio de ThowiShell se exceptua: su panel ya pide login.
var sensitiveTunnelPorts = map[int]string{
	21: "FTP", 22: "SSH", 23: "Telnet", 25: "SMTP", 53: "DNS",
	111: "RPC", 135: "RPC Windows", 139: "NetBIOS", 389: "LDAP",
	445: "SMB", 465: "SMTPS", 587: "SMTP", 636: "LDAPS",
	993: "IMAPS", 995: "POP3S", 1080: "proxy SOCKS",
	1433: "SQL Server", 1521: "Oracle", 2049: "NFS",
	2375: "Docker sin TLS", 2376: "Docker", 3306: "MySQL",
	3389: "RDP", 5432: "PostgreSQL", 5900: "VNC",
	5985: "WinRM", 5986: "WinRM TLS", 6379: "Redis",
	7001: "WebLogic", 8009: "AJP", 9000: "panel/admin",
	9090: "panel/admin", 9200: "Elasticsearch",
	11211: "memcached", 15672: "RabbitMQ admin",
	27017: "MongoDB",
}

// tunnelPortDenied devuelve el motivo si el puerto es sensible.
func (m *tunnelManager) tunnelPortDenied(port int) string {
	if port == m.ownPort && port != 0 {
		return ""
	}
	if svc, ok := sensitiveTunnelPorts[port]; ok {
		return svc
	}
	return ""
}

const tunnelMaxTTLHours = 24 * 30 // tope de caducidad configurable

type liveTunnel struct {
	provider string // concreto: gradio|cloudflared
	cancel   context.CancelFunc
	done     chan struct{}
	mu       sync.Mutex
	url      string // URL viva; se limpia al desconectar la sesion
	// publicURL: ultima URL conocida, para sondarla aunque la
	// sesion interna siga viva (tunel zombi: Gradio perdio el
	// registro y la URL publica da su 404 propio).
	publicURL    string
	err          error
	estado       string // activo|verificando|recuperando|caido
	lastCheck    int64
	fallos       int // 404 de Gradio seguidos
	recuperadoEn []time.Time
	sessionStop  context.CancelFunc
	// recuperosSeguidos: re-registros sin sonda OK entre medias;
	// escala la pausa de desregistro. pausa: espera antes de
	// reconectar tras un re-registro por sonda.
	recuperosSeguidos int
	pausa             time.Duration
	sinLocal          bool // ultimo chequeo: puerto local caido
}

// Sonda de tuneles: cada minuto se pide la URL publica; dos 404 de
// Gradio seguidos re-registran solo ese tunel (cerrar la sesion FRP
// y reconectar con el mismo proxy recupera la misma URL). Tope de
// recuperaciones por hora para no martillar a Gradio.
var (
	tunnelProbeInterval = time.Minute
	tunnelProbeTimeout  = 10 * time.Second
)

const (
	tunnelProbeFallosMax    = 2
	tunnelRecoverMaxPerHour = 6
	// Marca del 404 propio de Gradio cuando no hay interfaz
	// registrada; un 404 del servicio local no la trae.
	gradio404Marker = "No interface is running"
)

type probeResult int

const (
	probeOK probeResult = iota
	// probeGradio404: el relay dice que el registro se perdio
	// (404 de Gradio o error de tunel de Cloudflare).
	probeGradio404
	probeSinRespuesta // red/timeout: no prueba nada, no cuenta
	// probeLocalCaido: el puerto local no responde; el relay
	// devuelve el mismo 404 de Gradio, pero re-registrar no
	// arregla un servicio local apagado.
	probeLocalCaido
)

// probeRegistroPerdido es el nombre generico de probeGradio404:
// el relay responde pero el tunel ya no esta registrado en el.
const probeRegistroPerdido = probeGradio404

// classifyProbe distingue el 404 de Gradio del 404 del servicio.
func classifyProbe(status int, body []byte) probeResult {
	return classifyProbeProvider(providerGradio, status, body)
}

// classifyProbeProvider clasifica la sonda segun el proveedor: un
// cloudflared NO se marca caido por la marca de Gradio (puede ser
// el propio servicio local devolviendola), y un gradio no se marca
// por errores de Cloudflare. En cloudflared el registro perdido
// se ve como 530 / error 1033 / 502-504 de la pagina de Cloudflare;
// cualquier respuesta del servicio local (404, 500...) es vivo.
func classifyProbeProvider(provider string, status int, body []byte) probeResult {
	if provider == providerCloudflared {
		text := strings.ToLower(string(body))
		if status == 530 || strings.Contains(text, "error 1033") {
			return probeRegistroPerdido
		}
		if (status == http.StatusBadGateway || status == http.StatusServiceUnavailable ||
			status == http.StatusGatewayTimeout) &&
			strings.Contains(text, "cloudflare") &&
			(strings.Contains(text, "tunnel") || strings.Contains(text, "bad gateway") ||
				strings.Contains(text, "error 10")) {
			return probeRegistroPerdido
		}
		return probeOK
	}
	if status == http.StatusNotFound && strings.Contains(string(body), gradio404Marker) {
		return probeGradio404
	}
	return probeOK
}

// probeTunnelURL pide una ruta centinela de la URL publica
// (sonda de Gradio; ver probeTunnelURLProvider).
func probeTunnelURL(ctx context.Context, publicURL string) probeResult {
	return probeTunnelURLProvider(ctx, providerGradio, publicURL)
}

func probeTunnelURLProvider(ctx context.Context, provider, publicURL string) probeResult {
	ctx, cancel := context.WithTimeout(ctx, tunnelProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		strings.TrimSuffix(publicURL, "/")+"/__thowishell_sonda__", nil)
	if err != nil {
		return probeSinRespuesta
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	res, err := client.Do(req)
	if err != nil {
		return probeSinRespuesta
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 8<<10))
	return classifyProbeProvider(provider, res.StatusCode, body)
}

// registrarSonda aplica el resultado y dice si toca re-registrar.
func (l *liveTunnel) registrarSonda(res probeResult, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lastCheck = now.Unix()
	switch res {
	case probeOK:
		l.fallos = 0
		l.recuperosSeguidos = 0
		l.sinLocal = false
		l.estado = "activo"
		return false
	case probeLocalCaido:
		l.fallos = 0
		l.sinLocal = true
		if l.estado != "caido" {
			l.estado = "verificando"
		}
		return false
	case probeSinRespuesta:
		if l.estado != "recuperando" && l.estado != "caido" {
			l.estado = "verificando"
		}
		return false
	}
	l.fallos++
	if l.fallos < tunnelProbeFallosMax {
		l.estado = "verificando"
		return false
	}
	corte := now.Add(-time.Hour)
	keep := l.recuperadoEn[:0]
	for _, t := range l.recuperadoEn {
		if t.After(corte) {
			keep = append(keep, t)
		}
	}
	l.recuperadoEn = keep
	if len(l.recuperadoEn) >= tunnelRecoverMaxPerHour {
		l.estado = "caido"
		l.fallos = 0
		return false
	}
	l.recuperadoEn = append(l.recuperadoEn, now)
	l.fallos = 0
	l.recuperosSeguidos++
	// Pausa de desregistro: reconectar al segundo con el mismo
	// proxy deja la URL en 404 (Gradio aun no solto el registro
	// viejo y el nuevo queda a su sombra); pausar/reanudar a
	// mano si funcionaba por ese hueco. Escala si no revive.
	if l.provider == providerCloudflared {
		// Sin registro que soltar: reiniciar ya da URL nueva.
		l.pausa = 2 * time.Second
	} else {
		l.pausa = 20 * time.Second << (l.recuperosSeguidos - 1)
		if l.pausa > 120*time.Second {
			l.pausa = 120 * time.Second
		}
	}
	l.estado = "recuperando"
	return true
}

// watch sonda la URL publica del tunel mientras viva.
// localReachable: el servicio publicado acepta conexiones.
func localReachable(port int) bool {
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return false
	}
	conn.Close()
	return true
}

func (m *tunnelManager) watch(ctx context.Context, row tunnelRow, live *liveTunnel) {
	for {
		live.mu.Lock()
		estado := live.estado
		live.mu.Unlock()
		espera := tunnelProbeInterval
		if estado == "recuperando" {
			espera = 15 * time.Second // confirmar pronto si revivio
		}
		var now time.Time
		select {
		case <-ctx.Done():
			return
		case now = <-time.After(espera):
		}
		live.mu.Lock()
		url, sinLocal := live.publicURL, live.sinLocal
		live.mu.Unlock()
		if url == "" {
			continue
		}
		if !localReachable(row.Port) {
			if !sinLocal {
				log.Printf("tunel %d (puerto %d): servicio local caido, la sonda no re-registra", row.ID, row.Port)
			}
			live.registrarSonda(probeLocalCaido, now)
			continue
		}
		res := probeTunnelURLProvider(ctx, row.Provider, url)
		if live.registrarSonda(res, now) {
			live.mu.Lock()
			stop, pausa := live.sessionStop, live.pausa
			live.mu.Unlock()
			if row.Provider == providerCloudflared {
				log.Printf("tunel %d (puerto %d): la URL publica de Cloudflare no responde, reiniciando cloudflared (URL nueva)", row.ID, row.Port)
			} else {
				log.Printf("tunel %d (puerto %d): la URL publica da 404 de Gradio, re-registrando tras %s de desregistro", row.ID, row.Port, pausa)
			}
			if stop != nil {
				stop() // loop espera la pausa y reconecta
			}
		}
	}
}

type tunnelManager struct {
	store *store
	mu    sync.Mutex
	live  map[int64]*liveTunnel
	// ownPort: puerto de ThowiShell (exceptuado de sensibles).
	// defaultTTL: caducidad de tuneles nuevos sin ttl explicito
	// (0 = sin caducidad). Lo fija la config; 24 h por defecto.
	ownPort    int
	defaultTTL time.Duration
	// cloudflaredBin: CLOUDFLARED_BIN opcional (vacio = PATH o
	// copia gestionada verificada en data/bin).
	cloudflaredBin string
	// sessionFn/autoOrderFn: inyectables en tests para no tocar
	// la red; nil = sesiones y sonda de salud reales.
	sessionFn   func(ctx context.Context, row tunnelRow, local string, onURL func(string)) error
	autoOrderFn func(ctx context.Context) []string
}

func newTunnelManager(st *store) *tunnelManager {
	return &tunnelManager{store: st, live: map[int64]*liveTunnel{}, defaultTTL: 24 * time.Hour}
}

func (a *app) tm() *tunnelManager {
	if a.tunnels == nil {
		a.tunnels = newTunnelManager(a.store)
		a.tunnels.ownPort = a.cfg.Port
		a.tunnels.cloudflaredBin = a.cfg.CloudflaredBin
		// Solo un valor positivo pisa el defecto: el 0 explicito
		// (sin caducidad) lo aplica main al crear el manager, y
		// un cfg sin cargar (tests) conserva las 24 h.
		if a.cfg.TunnelTTLHours > 0 {
			a.tunnels.defaultTTL = time.Duration(a.cfg.TunnelTTLHours) * time.Hour
		}
	}
	return a.tunnels
}

// --- persistencia ---

func (s *store) insertTunnel(name string, port int, proxy string) (int64, error) {
	return s.insertTunnelExpires(name, port, proxy, 0)
}

func (s *store) insertTunnelExpires(name string, port int, proxy string, expires int64) (int64, error) {
	return s.insertTunnelProvider(name, port, proxy, expires, providerGradio)
}

func (s *store) insertTunnelProvider(name string, port int, proxy string, expires int64, provider string) (int64, error) {
	return s.insertTunnelProviderOpts(name, port, proxy, expires, provider, tunnelOptions{})
}

func (s *store) insertTunnelProviderOpts(name string, port int, proxy string, expires int64, provider string, opts tunnelOptions) (int64, error) {
	provider, err := normalizeTunnelProvider(provider, false)
	if err != nil {
		return 0, err
	}
	opts, err = validateTunnelOptions(opts)
	if err != nil {
		return 0, err
	}
	headersJSON := ""
	if len(opts.ExtraHeaders) > 0 {
		raw, _ := json.Marshal(opts.ExtraHeaders)
		headersJSON = string(raw)
	}
	res, err := s.db.Exec(`INSERT INTO tunnels(name,port,proxy,desired,created,expires,provider,http_host_header,origin_https,no_tls_verify,extra_headers) VALUES(?,?,?,1,?,?,?,?,?,?,?)`,
		name, port, proxy, time.Now().Unix(), expires, provider, opts.HTTPHostHeader, boolInt(opts.OriginHTTPS), boolInt(opts.NoTLSVerify), headersJSON)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *store) listTunnels() ([]tunnelRow, error) {
	rows, err := s.db.Query(`SELECT id,name,port,COALESCE(NULLIF(provider,''),'gradio'),proxy,url,desired,created,expires,COALESCE(http_host_header,''),COALESCE(origin_https,0),COALESCE(no_tls_verify,0),COALESCE(extra_headers,'') FROM tunnels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tunnelRow
	for rows.Next() {
		var t tunnelRow
		var desired, originHTTPS, noTLS int
		var headersJSON string
		if err := rows.Scan(&t.ID, &t.Name, &t.Port, &t.Provider, &t.Proxy, &t.URL, &desired, &t.Created, &t.Expires, &t.HTTPHostHeader, &originHTTPS, &noTLS, &headersJSON); err != nil {
			return nil, err
		}
		t.Desired = desired == 1
		t.OriginHTTPS, t.NoTLSVerify = originHTTPS == 1, noTLS == 1
		if headersJSON != "" {
			_ = json.Unmarshal([]byte(headersJSON), &t.ExtraHeaders)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) tunnelByID(id int64) (tunnelRow, error) {
	var t tunnelRow
	var desired int
	var originHTTPS, noTLS int
	var headersJSON string
	err := s.db.QueryRow(`SELECT id,name,port,COALESCE(NULLIF(provider,''),'gradio'),proxy,url,desired,created,expires,COALESCE(http_host_header,''),COALESCE(origin_https,0),COALESCE(no_tls_verify,0),COALESCE(extra_headers,'') FROM tunnels WHERE id=?`, id).
		Scan(&t.ID, &t.Name, &t.Port, &t.Provider, &t.Proxy, &t.URL, &desired, &t.Created, &t.Expires, &t.HTTPHostHeader, &originHTTPS, &noTLS, &headersJSON)
	t.Desired = desired == 1
	t.OriginHTTPS, t.NoTLSVerify = originHTTPS == 1, noTLS == 1
	if headersJSON != "" {
		_ = json.Unmarshal([]byte(headersJSON), &t.ExtraHeaders)
	}
	return t, err
}

func (s *store) setTunnelDesired(id int64, on bool) {
	v := 0
	if on {
		v = 1
	}
	_, _ = s.db.Exec(`UPDATE tunnels SET desired=? WHERE id=?`, v, id)
}

func (s *store) setTunnelProvider(id int64, provider string) {
	if p, err := normalizeTunnelProvider(provider, false); err == nil {
		_, _ = s.db.Exec(`UPDATE tunnels SET provider=? WHERE id=?`, p, id)
	}
}

func (s *store) setTunnelURL(id int64, url string) {
	_, _ = s.db.Exec(`UPDATE tunnels SET url=? WHERE id=?`, url, id)
}

func (s *store) deleteTunnel(id int64) {
	_, _ = s.db.Exec(`DELETE FROM tunnels WHERE id=?`, id)
}

// --- ciclo de vida ---

func checkLocalPort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("puerto invalido: %d", port)
	}
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), 2*time.Second)
	if err != nil {
		return fmt.Errorf("el puerto local %d no responde: levanta primero el servicio", port)
	}
	conn.Close()
	return nil
}

// create crea un tunel Gradio con la caducidad por defecto. Es la
// via de los tuneles temporales internos (secreto/subida/descarga):
// URL estable derivada del proxy, como hasta ahora.
func (m *tunnelManager) create(name string, port int) (tunnelRow, error) {
	return m.createTTL(name, port, -1)
}

// createTTL crea un tunel Gradio (compatibilidad: sin proveedor
// pedido, el comportamiento es el de siempre).
func (m *tunnelManager) createTTL(name string, port, ttlHours int) (tunnelRow, error) {
	return m.createProvider(name, port, ttlHours, providerGradio)
}

// autoOrder decide el orden de prueba del modo auto sondeando la
// salud de cada proveedor sin crear nada: Gradio sano = su API
// entrega servidor FRP; cloudflared sano = binario disponible o
// descargable para esta plataforma. Empate o ambos mal: Gradio
// primero (URL estable al reiniciar y SSE para la terminal; el
// quick tunnel de Cloudflare cambia de URL y no fluye SSE). El
// segundo queda siempre como fallback si el arranque del primero
// falla, aunque la sonda lo diera por sano o por caido.
func (m *tunnelManager) autoOrder(ctx context.Context) []string {
	if m.autoOrderFn != nil {
		return m.autoOrderFn(ctx)
	}
	gradioSano := false
	gctx, cancel := context.WithTimeout(ctx, 6*time.Second)
	if _, err := fetchGradioServer(gctx); err == nil {
		gradioSano = true
	}
	cancel()
	cfSano := cloudflaredDisponible(m.cloudflaredBin, m.store.dir)
	if cfSano && !gradioSano {
		return []string{providerCloudflared, providerGradio}
	}
	return []string{providerGradio, providerCloudflared}
}

// createProvider valida el puerto (sensible = denegado, local =
// debe responder), guarda la fila con su caducidad y espera la URL
// publica. provider: gradio, cloudflared o auto (prueba el
// proveedor sano y, si el arranque falla, el otro; la fila guarda
// el concreto que arranco). ttlHours: -1 = defecto de la config,
// 0 = sin caducidad (solo explicito), >0 = horas (tope
// tunnelMaxTTLHours). Si todo falla, la fila queda detenida con
// el ultimo proveedor probado para poder reactivarla.
func (m *tunnelManager) createProvider(name string, port, ttlHours int, provider string) (tunnelRow, error) {
	return m.createProviderOpts(name, port, ttlHours, provider, tunnelOptions{})
}

func (m *tunnelManager) createProviderOpts(name string, port, ttlHours int, provider string, opts tunnelOptions) (tunnelRow, error) {
	var err error
	opts, err = validateTunnelOptions(opts)
	if err != nil {
		return tunnelRow{}, err
	}
	provider, err = normalizeTunnelProvider(provider, true)
	if err != nil {
		return tunnelRow{}, err
	}
	if svc := m.tunnelPortDenied(port); svc != "" {
		return tunnelRow{}, fmt.Errorf("puerto %d (%s) denegado: es un servicio sensible y el tunel lo expondria a internet sin autenticacion anadida, con el trafico legible por el relay del proveedor", port, svc)
	}
	if ttlHours < -1 || ttlHours > tunnelMaxTTLHours {
		return tunnelRow{}, fmt.Errorf("ttl_hours fuera de rango (0-%d, 0 = sin caducidad)", tunnelMaxTTLHours)
	}
	if err := checkLocalPort(port); err != nil {
		return tunnelRow{}, err
	}
	proxy, err := randomProxyName()
	if err != nil {
		return tunnelRow{}, err
	}
	if strings.TrimSpace(name) == "" {
		name = fmt.Sprintf("puerto %d", port)
	}
	ttl := m.defaultTTL
	if ttlHours >= 0 {
		ttl = time.Duration(ttlHours) * time.Hour
	}
	var expires int64
	if ttl > 0 {
		expires = time.Now().Add(ttl).Unix()
	}
	attempts := []string{provider}
	if provider == providerAuto {
		attempts = m.autoOrder(context.Background())
	}
	id, err := m.store.insertTunnelProviderOpts(name, port, proxy, expires, attempts[0], opts)
	if err != nil {
		return tunnelRow{}, err
	}
	row, _ := m.store.tunnelByID(id)
	var errs []string
	var lastErr error
	for i, p := range attempts {
		if i > 0 {
			m.store.setTunnelProvider(id, p)
			m.store.setTunnelURL(id, "")
			row.Provider, row.URL = p, ""
		}
		if err := m.start(row, true); err != nil {
			lastErr = err
			errs = append(errs, fmt.Sprintf("%s: %v", p, err))
			continue
		}
		row, _ = m.store.tunnelByID(id)
		return m.decorate(row), nil
	}
	m.store.setTunnelDesired(id, false)
	row, _ = m.store.tunnelByID(id)
	row = m.decorate(row)
	if len(attempts) == 1 {
		row.Error = lastErr.Error()
		return row, lastErr
	}
	joined := strings.Join(errs, "; ")
	row.Error = joined
	return row, fmt.Errorf("auto: ningun proveedor arranco (%s)", joined)
}

// createProviders crea un tunel por proveedor pedido al mismo
// puerto, como respaldo entre si (cada uno su fila y su URL).
// Duplicados se colapsan; "auto" cuenta como un tunel mas. Si al
// menos uno arranca devuelve todas las filas (las fallidas quedan
// detenidas con su error) sin error; si fallan todos, error.
func (m *tunnelManager) createProviders(name string, port, ttlHours int, providers []string) ([]tunnelRow, error) {
	return m.createProvidersOpts(name, port, ttlHours, providers, tunnelOptions{})
}

func (m *tunnelManager) createProvidersOpts(name string, port, ttlHours int, providers []string, opts tunnelOptions) ([]tunnelRow, error) {
	if _, err := validateTunnelOptions(opts); err != nil {
		return nil, err
	}
	if len(providers) == 0 {
		return nil, errors.New("providers vacio: pide al menos un proveedor (auto, gradio o cloudflared)")
	}
	seen := map[string]bool{}
	var wanted []string
	for _, raw := range providers {
		p, err := normalizeTunnelProvider(raw, true)
		if err != nil {
			return nil, err
		}
		if !seen[p] {
			seen[p] = true
			wanted = append(wanted, p)
		}
	}
	rows := make([]tunnelRow, 0, len(wanted))
	var errs []string
	ok := 0
	for _, p := range wanted {
		row, err := m.createProviderOpts(name, port, ttlHours, p, opts)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: %v", p, err))
			if row.ID != 0 {
				if row.Error == "" {
					row.Error = err.Error()
				}
				rows = append(rows, row)
			}
			continue
		}
		ok++
		rows = append(rows, row)
	}
	if ok == 0 {
		return rows, fmt.Errorf("ningun proveedor arranco (%s)", strings.Join(errs, "; "))
	}
	return rows, nil
}

// start lanza (o relanza) el tunel. Con wait espera la primera URL o el
// primer error; sin wait reintenta en segundo plano con backoff.
func (m *tunnelManager) start(row tunnelRow, wait bool) error {
	provider, err := normalizeTunnelProvider(row.Provider, false)
	if err != nil {
		m.store.setTunnelDesired(row.ID, false)
		return err
	}
	row.Provider = provider
	if svc := m.tunnelPortDenied(row.Port); svc != "" {
		m.store.setTunnelDesired(row.ID, false)
		return fmt.Errorf("puerto %d (%s) denegado: servicio sensible, no se expone por tunel", row.Port, svc)
	}
	if row.Expires > 0 && row.Expires <= time.Now().Unix() {
		m.store.setTunnelDesired(row.ID, false)
		return errors.New("tunel caducado: eliminalo y crea uno nuevo si lo sigues necesitando")
	}
	m.mu.Lock()
	if _, ok := m.live[row.ID]; ok {
		m.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	if row.Expires > 0 {
		// Al caducar, el contexto corta la sesion y loop marca el
		// tunel detenido (desired=0): no resucita al reiniciar.
		ctx, cancel = context.WithDeadline(context.Background(), time.Unix(row.Expires, 0))
	}
	live := &liveTunnel{provider: provider, cancel: cancel, done: make(chan struct{})}
	m.live[row.ID] = live
	m.mu.Unlock()
	m.store.setTunnelDesired(row.ID, true)
	ready := make(chan string, 1)
	firstErr := make(chan error, 1)
	go m.loop(ctx, row, live, ready, firstErr)
	go m.watch(ctx, row, live)
	if !wait {
		return nil
	}
	// cloudflared puede tardar mas la primera vez (descarga
	// verificada del binario si no esta en el PATH).
	waitFor := 45 * time.Second
	if provider == providerCloudflared {
		waitFor = 120 * time.Second
	}
	select {
	case <-ready:
		return nil
	case err := <-firstErr:
		m.stop(row.ID, false)
		return err
	case <-time.After(waitFor):
		m.stop(row.ID, false)
		return fmt.Errorf("timeout esperando la URL de %s (%s)", providerLabel(provider), waitFor)
	}
}

// runSession despacha la sesion segun el proveedor de la fila.
func (m *tunnelManager) runSession(ctx context.Context, row tunnelRow, local string, onURL func(string)) error {
	if m.sessionFn != nil {
		return m.sessionFn(ctx, row, local, onURL)
	}
	if row.Provider == providerCloudflared {
		return cloudflaredSessionOpts(ctx, m.cloudflaredBin, m.store.dir, local, row.options(), onURL)
	}
	srv, err := fetchGradioServer(ctx)
	if err != nil {
		return err
	}
	return gradioSession(ctx, srv, local, row.Proxy, onURL)
}

// loop mantiene la sesion del proveedor y reconecta con backoff.
// Gradio reutiliza el nombre de proxy y recupera la misma URL tras
// un corte; cloudflared da una URL nueva en cada reconexion (la
// fila se actualiza en onURL).
func (m *tunnelManager) loop(ctx context.Context, row tunnelRow, live *liveTunnel, ready chan<- string, firstErr chan<- error) {
	defer close(live.done)
	defer func() {
		// Salida por caducidad (no por stop, que ya quito el live):
		// fuera del mapa y desired=0 para que no relance al arrancar.
		if row.Expires > 0 && time.Now().Unix() >= row.Expires {
			m.store.setTunnelDesired(row.ID, false)
			log.Printf("tunel %d (puerto %d) caducado y detenido", row.ID, row.Port)
		}
		m.mu.Lock()
		if m.live[row.ID] == live {
			delete(m.live, row.ID)
		}
		m.mu.Unlock()
	}()
	local := net.JoinHostPort("127.0.0.1", strconv.Itoa(row.Port))
	if row.options().active() {
		// Ajustes avanzados: el proveedor apunta al proxy local
		// y este aplica Host/cabeceras/TLS hacia el servicio.
		proxyAddr, closeProxy, err := startTunnelOriginProxy(row)
		if err != nil {
			m.store.setTunnelDesired(row.ID, false)
			select {
			case firstErr <- err:
			default:
			}
			return
		}
		defer closeProxy()
		local = proxyAddr
	}
	delay := time.Second
	for attempt := 0; ctx.Err() == nil; attempt++ {
		sctx, sstop := context.WithCancel(ctx)
		live.mu.Lock()
		live.sessionStop = sstop
		live.mu.Unlock()
		err := m.runSession(sctx, row, local, func(url string) {
			live.mu.Lock()
			live.url, live.publicURL, live.err = url, url, nil
			if live.estado != "recuperando" && live.estado != "caido" {
				live.estado = "activo"
			}
			live.mu.Unlock()
			delay = time.Second
			m.store.setTunnelURL(row.ID, url)
			select {
			case ready <- url:
			default:
			}
		})
		sstop()
		if ctx.Err() != nil {
			return
		}
		live.mu.Lock()
		live.url = "" // desconectado: la URL ya no es viva
		if live.estado != "recuperando" && live.estado != "caido" {
			live.err = err
		}
		if live.pausa > 0 {
			delay = live.pausa
			live.pausa = 0
		}
		live.mu.Unlock()
		if attempt == 0 {
			select {
			case firstErr <- err:
			default:
			}
		}
		log.Printf("tunel %d (%s, puerto %d) desconectado: %v; reintentando en %s", row.ID, row.Provider, row.Port, err, delay)
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		if delay < 30*time.Second {
			delay *= 2
		}
	}
}

// stop cancela el tunel y espera a que la sesion termine. keepDesired
// distingue el cierre de la app (conserva el deseo para relanzar al
// arrancar) de una detencion pedida por el usuario.
func (m *tunnelManager) stop(id int64, keepDesired bool) {
	if !keepDesired {
		m.store.setTunnelDesired(id, false)
	}
	m.mu.Lock()
	live := m.live[id]
	delete(m.live, id)
	m.mu.Unlock()
	if live == nil {
		return
	}
	live.cancel()
	select {
	case <-live.done:
	case <-time.After(5 * time.Second):
		log.Printf("tunel %d no termino en 5s", id)
	}
}

func (m *tunnelManager) remove(id int64) {
	m.stop(id, false)
	m.store.deleteTunnel(id)
}

// expireDue detiene los tuneles vivos ya caducados (red de
// seguridad si el contexto no corto la sesion). Se llama cada
// minuto desde main.
func (m *tunnelManager) expireDue() {
	rows, err := m.store.listTunnels()
	if err != nil {
		return
	}
	now := time.Now().Unix()
	for _, row := range rows {
		if row.Expires > 0 && row.Expires <= now {
			m.stop(row.ID, false)
		}
	}
}

// relaunch relanza al arrancar los tuneles marcados activos.
func (m *tunnelManager) relaunch() {
	rows, err := m.store.listTunnels()
	if err != nil {
		return
	}
	for _, row := range rows {
		if row.Desired {
			_ = m.start(row, false)
		}
	}
}

// closeAll detiene las sesiones sin tocar el deseo persistido.
func (m *tunnelManager) closeAll() {
	m.mu.Lock()
	ids := make([]int64, 0, len(m.live))
	for id := range m.live {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.stop(id, true)
	}
}

func (m *tunnelManager) decorate(row tunnelRow) tunnelRow {
	if p, err := normalizeTunnelProvider(row.Provider, false); err == nil {
		row.Provider = p
	}
	if row.Expires > 0 && row.Expires <= time.Now().Unix() {
		row.Status = "caducado"
		return row
	}
	m.mu.Lock()
	live := m.live[row.ID]
	m.mu.Unlock()
	if live == nil {
		row.Status = "detenido"
		return row
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	row.LastCheck = live.lastCheck
	if live.url != "" {
		row.URL = live.url
	}
	switch live.estado {
	case "activo", "verificando", "recuperando", "caido":
		row.Status = live.estado
	default:
		if live.url != "" {
			row.Status = "activo"
		} else {
			row.Status = "conectando"
		}
	}
	if live.err != nil {
		row.Error = live.err.Error()
		if live.url == "" && row.Status == "conectando" {
			row.Status = "reintentando"
		}
	}
	return row
}

func (m *tunnelManager) list() []tunnelRow {
	rows, _ := m.store.listTunnels()
	for i := range rows {
		rows[i] = m.decorate(rows[i])
	}
	if rows == nil {
		rows = []tunnelRow{}
	}
	return rows
}

// --- panel ---

const (
	iconGlobe = `<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="10"/><path d="M2 12h20M12 2a15 15 0 0 1 0 20 15 15 0 0 1 0-20z"/></svg>`
	iconPlay  = `<svg viewBox="0 0 24 24"><path d="m6 4 14 8-14 8z"/></svg>`
	iconStop  = `<svg viewBox="0 0 24 24"><rect x="6" y="6" width="12" height="12" rx="2"/></svg>`
)

func (a *app) tunnelsPage(w http.ResponseWriter, r *http.Request) {
	a.renderTunnels(w, r, "", false)
}

func (a *app) renderTunnels(w http.ResponseWriter, r *http.Request, errMsg string, openCreate bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Tuneles") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Tuneles</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-tunel">` + iconPlus + `Crear tunel</button></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	b.WriteString(`<div class="card muted">La URL publica no lleva la proteccion del panel: quien la tenga entra al servicio publicado tal cual. ` +
		`El trafico HTTP pasa en claro por el relay de Gradio/Hugging Face o de Cloudflare, que puede leerlo y modificarlo. ` +
		`No publiques servicios sin su propia autenticacion; los puertos sensibles (SSH, bases de datos, Docker...) estan denegados y los tuneles caducan.</div>`)
	b.WriteString(modalHTML("modal-tunel", "Crear tunel", openCreate,
		`<form method="post" action="/tunnels">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<p class="muted">Quien tenga la URL entrara al servicio sin pasar por el login, y el relay del proveedor puede leer el trafico HTTP. Solo servicios con su propia autenticacion.</p>`+
			`<label>Puerto local</label><input name="port" type="number" min="1" max="65535" placeholder="3000" value="`+html.EscapeString(r.FormValue("port"))+`" required>`+
			`<label>Nombre</label><input name="name" placeholder="opcional" value="`+html.EscapeString(r.FormValue("name"))+`">`+
			`<label>Proveedor</label><select name="provider">`+
			`<option value="auto"`+selectedAttr(r.FormValue("provider"), "auto")+`>Auto (elige el sano)</option>`+
			`<option value="gradio"`+selectedAttr(r.FormValue("provider"), "gradio")+`>Gradio</option>`+
			`<option value="cloudflared"`+selectedAttr(r.FormValue("provider"), "cloudflared")+`>Cloudflared</option></select>`+
			`<label>Caducidad</label><select name="ttl_hours">`+
			`<option value="">Por defecto (`+a.tunnelDefaultTTLLabel()+`)</option>`+
			`<option value="1">1 hora</option><option value="6">6 horas</option>`+
			`<option value="24">24 horas</option><option value="72">3 dias</option>`+
			`<option value="168">7 dias</option><option value="720">30 dias</option>`+
			`<option value="0">Sin caducidad (no recomendado)</option></select>`+
			advancedTunnelFields(r)+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear tunel</button></div></form>`))
	tunnels := a.tm().list()
	if len(tunnels) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Puerto</th><th>Proveedor</th><th>URL publica</th><th>Estado</th><th>Verificado</th><th>Caduca</th><th></th></tr>`)
		for _, t := range tunnels {
			urlCell := "—"
			if t.URL != "" {
				urlCell = `<a href="` + html.EscapeString(t.URL) + `" target="_blank" rel="noreferrer">` + html.EscapeString(t.URL) + `</a>`
			}
			status := t.Status
			if t.Error != "" && t.Status != "activo" {
				status += ": " + t.Error
			}
			action := "stop"
			actionIcon, actionTitle := iconStop, "Detener"
			if t.Status == "detenido" || t.Status == "caducado" {
				action, actionIcon, actionTitle = "start", iconPlay, "Activar"
			}
			id := strconv.FormatInt(t.ID, 10)
			actionBtn := `<form method="post" action="/tunnels/` + id + `/` + action + `" style="display:inline;margin:0">` +
				`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
				`<button class="btn ghost" type="submit" title="` + actionTitle + `">` + actionIcon + `</button></form> `
			if action == "stop" {
				actionBtn = confirmButton("/tunnels/"+id+"/stop", "Detener tunel",
					"Se detendra el tunel \u00ab"+t.Name+"\u00bb y su URL dejara de responder. Podras reactivarlo despues.",
					"Detener", iconStop, "ghost") + " "
			}
			caduca := "sin caducidad"
			if t.Expires > 0 {
				caduca = fmtFecha(t.Expires)
			}
			verificado := "—"
			if t.LastCheck > 0 {
				verificado = time.Unix(t.LastCheck, 0).Format("15:04:05")
			}
			b.WriteString(`<tr><td>` + html.EscapeString(t.Name) + `</td><td>` + strconv.Itoa(t.Port) +
				`</td><td>` + providerLabel(t.Provider) + `</td><td>` + urlCell + `</td><td>` + html.EscapeString(status) + `</td><td>` + verificado + `</td><td>` + caduca + `</td>` +
				`<td style="text-align:right;white-space:nowrap">` + actionBtn +
				confirmButton("/tunnels/"+id+"/delete", "Eliminar tunel",
					"Se eliminara el tunel \u00ab"+t.Name+"\u00bb y su URL dejara de responder. No se puede recuperar.",
					"Eliminar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table></div>`)
	} else {
		b.WriteString(`<div class="card muted">Sin tuneles todavia.</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

// selectedAttr marca la opcion elegida del select de proveedor
// (auto por defecto y tras un error de creacion).
func selectedAttr(current, value string) string {
	if current == "" {
		current = providerAuto
	}
	if current == value {
		return " selected"
	}
	return ""
}

// tunnelDefaultTTLLabel: texto de la caducidad por defecto.
func (a *app) tunnelDefaultTTLLabel() string {
	ttl := a.tm().defaultTTL
	if ttl <= 0 {
		return "sin caducidad"
	}
	return strconv.Itoa(int(ttl.Hours())) + " h"
}

// advancedTunnelFields: seccion expandible "Avanzado" del modal
// de crear tunel (host header, origen HTTPS, no verificar TLS y
// cabeceras extra). Cerrada por defecto; si el formulario vuelve
// con error y traia valores, se abre sola.
func advancedTunnelFields(r *http.Request) string {
	host := r.FormValue("http_host_header")
	headers := r.FormValue("extra_headers")
	httpsChecked, noTLSChecked, open := "", "", ""
	if r.FormValue("origin_https") != "" {
		httpsChecked = " checked"
	}
	if r.FormValue("no_tls_verify") != "" {
		noTLSChecked = " checked"
	}
	if host != "" || headers != "" || httpsChecked != "" || noTLSChecked != "" {
		open = " open"
	}
	return `<details class="advanced"` + open + `><summary>Avanzado</summary>` +
		`<label>Host header</label><input name="http_host_header" placeholder="ej. miapp.local" value="` + html.EscapeString(host) + `">` +
		`<label class="check-row"><input type="checkbox" name="origin_https" value="1"` + httpsChecked + `>Origen HTTPS</label>` +
		`<label class="check-row"><input type="checkbox" name="no_tls_verify" value="1"` + noTLSChecked + `>No verificar TLS del origen</label>` +
		`<label>Cabeceras extra</label><textarea name="extra_headers" placeholder="Nombre: valor (una por linea)">` + html.EscapeString(headers) + `</textarea>` +
		`</details>`
}

func (a *app) createTunnel(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		a.renderTunnels(w, r, "Puerto invalido.", true)
		return
	}
	ttlHours := -1
	if v := strings.TrimSpace(r.FormValue("ttl_hours")); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			a.renderTunnels(w, r, "Caducidad invalida.", true)
			return
		}
		ttlHours = n
	}
	provider := strings.TrimSpace(r.FormValue("provider"))
	if provider == "" {
		provider = providerAuto
	}
	headers, err := parseExtraHeadersText(r.FormValue("extra_headers"))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		a.renderTunnels(w, r, err.Error(), true)
		return
	}
	opts := tunnelOptions{
		HTTPHostHeader: strings.TrimSpace(r.FormValue("http_host_header")),
		OriginHTTPS:    r.FormValue("origin_https") != "",
		NoTLSVerify:    r.FormValue("no_tls_verify") != "",
		ExtraHeaders:   headers,
	}
	if _, err := a.tm().createProviderOpts(strings.TrimSpace(r.FormValue("name")), port, ttlHours, provider, opts); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		a.renderTunnels(w, r, err.Error(), true)
		return
	}
	http.Redirect(w, r, "/tunnels", http.StatusSeeOther)
}

func (a *app) tunnelAction(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	switch r.PathValue("action") {
	case "start":
		row, err := a.store.tunnelByID(id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		if err := a.tm().start(row, true); err != nil {
			a.store.setTunnelDesired(id, false)
			w.WriteHeader(http.StatusBadGateway)
			a.renderTunnels(w, r, err.Error(), false)
			return
		}
	case "stop":
		a.tm().stop(id, false)
	case "delete":
		a.tm().remove(id)
	default:
		http.NotFound(w, r)
		return
	}
	http.Redirect(w, r, "/tunnels", http.StatusSeeOther)
}
