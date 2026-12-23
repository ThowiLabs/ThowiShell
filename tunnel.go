package main

// Tuneles Gradio: publican un puerto local con URL gradio.live.
// Persistencia: la fila vive en SQLite con el nombre de proxy, asi al
// reiniciar ThowiShell los tuneles marcados activos se relanzan solos y
// recuperan la misma URL (el servidor la deriva del nombre de proxy).
// Detener conserva la fila para reactivar; eliminar la borra.

import (
	"context"
	"errors"
	"fmt"
	"html"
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
	Status  string `json:"status"`
	Error   string `json:"error,omitempty"`
}

type liveTunnel struct {
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	url    string
	err    error
}

type tunnelManager struct {
	store *store
	mu    sync.Mutex
	live  map[int64]*liveTunnel
}

func newTunnelManager(st *store) *tunnelManager {
	return &tunnelManager{store: st, live: map[int64]*liveTunnel{}}
}

func (a *app) tm() *tunnelManager {
	if a.tunnels == nil {
		a.tunnels = newTunnelManager(a.store)
	}
	return a.tunnels
}

// --- persistencia ---

func (s *store) insertTunnel(name string, port int, proxy string) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO tunnels(name,port,proxy,desired,created) VALUES(?,?,?,1,?)`,
		name, port, proxy, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *store) listTunnels() ([]tunnelRow, error) {
	rows, err := s.db.Query(`SELECT id,name,port,proxy,url,desired,created FROM tunnels ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tunnelRow
	for rows.Next() {
		var t tunnelRow
		var desired int
		if err := rows.Scan(&t.ID, &t.Name, &t.Port, &t.Proxy, &t.URL, &desired, &t.Created); err != nil {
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
	err := s.db.QueryRow(`SELECT id,name,port,proxy,url,desired,created FROM tunnels WHERE id=?`, id).
		Scan(&t.ID, &t.Name, &t.Port, &t.Proxy, &t.URL, &desired, &t.Created)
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

// create valida el puerto local, guarda la fila y espera la URL publica.
// Si Gradio falla, la fila queda detenida para poder reactivarla.
func (m *tunnelManager) create(name string, port int) (tunnelRow, error) {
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
	id, err := m.store.insertTunnel(name, port, proxy)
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
	m.mu.Lock()
	if _, ok := m.live[row.ID]; ok {
		m.mu.Unlock()
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	live := &liveTunnel{cancel: cancel, done: make(chan struct{})}
	m.live[row.ID] = live
	m.mu.Unlock()
	m.store.setTunnelDesired(row.ID, true)
	ready := make(chan string, 1)
	firstErr := make(chan error, 1)
	go m.loop(ctx, row, live, ready, firstErr)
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
	local := net.JoinHostPort("127.0.0.1", strconv.Itoa(row.Port))
	delay := time.Second
	for attempt := 0; ctx.Err() == nil; attempt++ {
		srv, err := fetchGradioServer(ctx)
		if err == nil {
			err = gradioSession(ctx, srv, local, row.Proxy, func(url string) {
				live.mu.Lock()
				live.url, live.err = url, nil
				live.mu.Unlock()
				m.store.setTunnelURL(row.ID, url)
				select {
				case ready <- url:
				default:
				}
			})
		}
		if ctx.Err() != nil {
			return
		}
		live.mu.Lock()
		live.err = err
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
	m.mu.Lock()
	live := m.live[row.ID]
	m.mu.Unlock()
	if live == nil {
		row.Status = "detenido"
		return row
	}
	live.mu.Lock()
	defer live.mu.Unlock()
	if live.url != "" {
		row.URL = live.url
		row.Status = "activo"
	} else {
		row.Status = "conectando"
	}
	if live.err != nil {
		row.Error = live.err.Error()
		if live.url == "" {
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
	b.WriteString(modalHTML("modal-tunel", "Crear tunel", openCreate,
		`<form method="post" action="/tunnels">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<label>Puerto local</label><input name="port" type="number" min="1" max="65535" placeholder="3000" value="`+html.EscapeString(r.FormValue("port"))+`" required>`+
			`<label>Nombre</label><input name="name" placeholder="opcional" value="`+html.EscapeString(r.FormValue("name"))+`">`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear tunel</button></div></form>`))
	tunnels := a.tm().list()
	if len(tunnels) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Puerto</th><th>URL publica</th><th>Estado</th><th></th></tr>`)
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
			if t.Status == "detenido" {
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
			b.WriteString(`<tr><td>` + html.EscapeString(t.Name) + `</td><td>` + strconv.Itoa(t.Port) +
				`</td><td>` + urlCell + `</td><td>` + html.EscapeString(status) + `</td>` +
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

func (a *app) createTunnel(w http.ResponseWriter, r *http.Request) {
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		a.renderTunnels(w, r, "Puerto invalido.", true)
		return
	}
	if _, err := a.tm().create(strings.TrimSpace(r.FormValue("name")), port); err != nil {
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
