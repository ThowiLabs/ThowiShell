package main

// Tuneles Gradio: publican un puerto local con URL gradio.live.
// Persistencia: la fila vive en SQLite con el nombre de proxy, asi al
// reiniciar ThowiShell los tuneles marcados activos se relanzan solos y
// recuperan la misma URL (el servidor la deriva del nombre de proxy).
// Detener conserva la fila para reactivar; eliminar la borra.
//
// Seguridad: la URL publica NO lleva la proteccion del panel: quien
// la tenga entra al servicio publicado tal cual, y el trafico HTTP
// pasa en claro por el relay de Gradio/Hugging Face, que puede
// leerlo y modificarlo (el TLS es solo hasta el relay). Por eso los
// puertos sensibles se deniegan y los tuneles nuevos caducan por
// defecto (TUNNEL_TTL_HOURS, 24 h; 0 = sin caducidad, solo si se
// pide expresamente).

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

type tunnelRow struct {
	ID      int64  `json:"id"`
	Name    string `json:"name"`
	Port    int    `json:"port"`
	Proxy   string `json:"-"`
	URL     string `json:"url"`
	Desired bool   `json:"-"`
	Created int64  `json:"created"`
	Expires int64  `json:"expires"` // 0 = sin caducidad
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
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
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	url    string // URL viva; se limpia al desconectar la sesion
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
	probeGradio404
	probeSinRespuesta // red/timeout: no prueba nada, no cuenta
	// probeLocalCaido: el puerto local no responde; el relay
	// devuelve el mismo 404 de Gradio, pero re-registrar no
	// arregla un servicio local apagado.
	probeLocalCaido
)

// classifyProbe distingue el 404 de Gradio del 404 del servicio.
func classifyProbe(status int, body []byte) probeResult {
	if status == http.StatusNotFound && strings.Contains(string(body), gradio404Marker) {
		return probeGradio404
	}
	return probeOK
}

// probeTunnelURL pide una ruta centinela de la URL publica.
func probeTunnelURL(ctx context.Context, publicURL string) probeResult {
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
	return classifyProbe(res.StatusCode, body)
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
	l.pausa = 20 * time.Second << (l.recuperosSeguidos - 1)
	if l.pausa > 120*time.Second {
		l.pausa = 120 * time.Second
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
		res := probeTunnelURL(ctx, url)
		if live.registrarSonda(res, now) {
			live.mu.Lock()
			stop, pausa := live.sessionStop, live.pausa
			live.mu.Unlock()
			log.Printf("tunel %d (puerto %d): la URL publica da 404 de Gradio, re-registrando tras %s de desregistro", row.ID, row.Port, pausa)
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
}

func newTunnelManager(st *store) *tunnelManager {
	return &tunnelManager{store: st, live: map[int64]*liveTunnel{}, defaultTTL: 24 * time.Hour}
}

func (a *app) tm() *tunnelManager {
	if a.tunnels == nil {
		a.tunnels = newTunnelManager(a.store)
		a.tunnels.ownPort = a.cfg.Port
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
	res, err := s.db.Exec(`INSERT INTO tunnels(name,port,proxy,desired,created,expires) VALUES(?,?,?,1,?,?)`,
		name, port, proxy, time.Now().Unix(), expires)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *store) listTunnels() ([]tunnelRow, error) {
	rows, err := s.db.Query(`SELECT id,name,port,proxy,url,desired,created,expires FROM tunnels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tunnelRow
	for rows.Next() {
		var t tunnelRow
		var desired int
		if err := rows.Scan(&t.ID, &t.Name, &t.Port, &t.Proxy, &t.URL, &desired, &t.Created, &t.Expires); err != nil {
			return nil, err
		}
		t.Desired = desired == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *store) tunnelByID(id int64) (tunnelRow, error) {
	var t tunnelRow
	var desired int
	err := s.db.QueryRow(`SELECT id,name,port,proxy,url,desired,created,expires FROM tunnels WHERE id=?`, id).
		Scan(&t.ID, &t.Name, &t.Port, &t.Proxy, &t.URL, &desired, &t.Created, &t.Expires)
	t.Desired = desired == 1
	return t, err
}

func (s *store) setTunnelDesired(id int64, on bool) {
	v := 0
	if on {
		v = 1
	}
	_, _ = s.db.Exec(`UPDATE tunnels SET desired=? WHERE id=?`, v, id)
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

// create crea con la caducidad por defecto de la config.
func (m *tunnelManager) create(name string, port int) (tunnelRow, error) {
	return m.createTTL(name, port, -1)
}

// createTTL valida el puerto (sensible = denegado, local = debe
// responder), guarda la fila con su caducidad y espera la URL
// publica. ttlHours: -1 = defecto de la config, 0 = sin caducidad
// (solo explicito), >0 = horas (tope tunnelMaxTTLHours). Si Gradio
// falla, la fila queda detenida para poder reactivarla.
func (m *tunnelManager) createTTL(name string, port, ttlHours int) (tunnelRow, error) {
	if svc := m.tunnelPortDenied(port); svc != "" {
		return tunnelRow{}, fmt.Errorf("puerto %d (%s) denegado: es un servicio sensible y el tunel lo expondria a internet sin autenticacion anadida, con el trafico legible por el relay de Gradio", port, svc)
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
	id, err := m.store.insertTunnelExpires(name, port, proxy, expires)
	if err != nil {
		return tunnelRow{}, err
	}
	row, _ := m.store.tunnelByID(id)
	if err := m.start(row, true); err != nil {
		m.store.setTunnelDesired(id, false)
		row.Desired = false
		return row, err
	}
	return m.decorate(row), nil
}

// start lanza (o relanza) el tunel. Con wait espera la primera URL o el
// primer error; sin wait reintenta en segundo plano con backoff.
func (m *tunnelManager) start(row tunnelRow, wait bool) error {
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
	live := &liveTunnel{cancel: cancel, done: make(chan struct{})}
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
	select {
	case <-ready:
		return nil
	case err := <-firstErr:
		m.stop(row.ID, false)
		return err
	case <-time.After(45 * time.Second):
		m.stop(row.ID, false)
		return errors.New("timeout esperando la URL de Gradio (45s)")
	}
}

// loop mantiene la sesion FRP y reconecta con backoff reutilizando el
// mismo nombre de proxy, para recuperar la misma URL tras un corte.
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
	delay := time.Second
	for attempt := 0; ctx.Err() == nil; attempt++ {
		sctx, sstop := context.WithCancel(ctx)
		live.mu.Lock()
		live.sessionStop = sstop
		live.mu.Unlock()
		srv, err := fetchGradioServer(sctx)
		if err == nil {
			err = gradioSession(sctx, srv, local, row.Proxy, func(url string) {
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
		}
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
		log.Printf("tunel %d (puerto %d) desconectado: %v; reintentando en %s", row.ID, row.Port, err, delay)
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
		`El trafico HTTP pasa en claro por el relay de Gradio/Hugging Face, que puede leerlo y modificarlo. ` +
		`No publiques servicios sin su propia autenticacion; los puertos sensibles (SSH, bases de datos, Docker...) estan denegados y los tuneles caducan.</div>`)
	b.WriteString(modalHTML("modal-tunel", "Crear tunel", openCreate,
		`<form method="post" action="/tunnels">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<p class="muted">Quien tenga la URL entrara al servicio sin pasar por el login, y el relay de Gradio puede leer el trafico HTTP. Solo servicios con su propia autenticacion.</p>`+
			`<label>Puerto local</label><input name="port" type="number" min="1" max="65535" placeholder="3000" value="`+html.EscapeString(r.FormValue("port"))+`" required>`+
			`<label>Nombre</label><input name="name" placeholder="opcional" value="`+html.EscapeString(r.FormValue("name"))+`">`+
			`<label>Caducidad</label><select name="ttl_hours">`+
			`<option value="">Por defecto (`+a.tunnelDefaultTTLLabel()+`)</option>`+
			`<option value="1">1 hora</option><option value="6">6 horas</option>`+
			`<option value="24">24 horas</option><option value="72">3 dias</option>`+
			`<option value="168">7 dias</option><option value="720">30 dias</option>`+
			`<option value="0">Sin caducidad (no recomendado)</option></select>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear tunel</button></div></form>`))
	tunnels := a.tm().list()
	if len(tunnels) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Puerto</th><th>URL publica</th><th>Estado</th><th>Verificado</th><th>Caduca</th><th></th></tr>`)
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
				`</td><td>` + urlCell + `</td><td>` + html.EscapeString(status) + `</td><td>` + verificado + `</td><td>` + caduca + `</td>` +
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

// tunnelDefaultTTLLabel: texto de la caducidad por defecto.
func (a *app) tunnelDefaultTTLLabel() string {
	ttl := a.tm().defaultTTL
	if ttl <= 0 {
		return "sin caducidad"
	}
	return strconv.Itoa(int(ttl.Hours())) + " h"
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
	if _, err := a.tm().createTTL(strings.TrimSpace(r.FormValue("name")), port, ttlHours); err != nil {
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
