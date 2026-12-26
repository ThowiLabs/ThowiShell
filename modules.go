package main

// Sistema de modulos: cada modulo vive en modules/<id>, se registra
// solo en init() y el nucleo lo descubre por modules/api. main
// importa modules/all (los presentes); borrar la carpeta de un
// modulo y su linea en modules/all compila sin el. Aqui vive el
// gestor: estado activado/desactivado persistido en settings,
// arranque con recuperacion de panicos, despacho dinamico de rutas
// /modules/<id>/... y de herramientas MCP, y la pagina Modulos.

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/ThowiLabs/thowishell/modules/api"
)

const iconModules = `<svg viewBox="0 0 24 24"><rect x="3" y="3" width="8" height="8" rx="2"/><rect x="13" y="3" width="8" height="8" rx="2"/><rect x="3" y="13" width="8" height="8" rx="2"/><rect x="13" y="13" width="8" height="8" rx="2"/></svg>`

type moduleState struct {
	mod      api.Module
	manifest api.Manifest
	enabled  bool   // eleccion del usuario, persistida
	started  bool   // arrancado y aportando herramientas/paginas
	err      string // error de arranque si lo hubo
	cancel   context.CancelFunc
}

type moduleManager struct {
	app *app
	mu  sync.Mutex
	all []*moduleState
}

// initModules descubre los modulos registrados y arranca los
// activados. Un modulo que falla al arrancar queda desactivado con
// el error a la vista; el resto sigue.
func (a *app) initModules(ctx context.Context) {
	mm := &moduleManager{app: a}
	a.modules = mm
	for _, mod := range api.Registered() {
		st := &moduleState{mod: mod, manifest: mod.Manifest(), enabled: true}
		if v, ok := a.setting("module:" + st.manifest.ID + ":enabled"); ok {
			st.enabled = v == "1"
		}
		mm.all = append(mm.all, st)
		if st.enabled {
			mm.start(ctx, st)
		}
	}
}

func (a *app) setting(key string) (string, bool) {
	var v string
	err := a.store.db.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v)
	return v, err == nil
}

func (a *app) setSetting(key, value string) {
	_, _ = a.store.db.Exec(`INSERT INTO settings(key,value) VALUES(?,?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
}

// start arranca un modulo recuperando panicos: si revienta, queda
// desactivado y ThowiShell sigue sin el.
func (mm *moduleManager) start(ctx context.Context, st *moduleState) {
	mctx, cancel := context.WithCancel(ctx)
	st.cancel = cancel
	st.err = ""
	defer func() {
		if rec := recover(); rec != nil {
			st.started = false
			st.err = fmt.Sprintf("panico al arrancar: %v", rec)
			log.Printf("modulo %s desactivado: %s", st.manifest.ID, st.err)
		}
	}()
	if err := st.mod.Start(mctx, moduleCore{app: mm.app, id: st.manifest.ID}); err != nil {
		st.started = false
		st.err = err.Error()
		log.Printf("modulo %s desactivado: %v", st.manifest.ID, err)
		return
	}
	st.started = true
	log.Printf("modulo %s activo (v%s)", st.manifest.ID, st.manifest.Version)
}

func (mm *moduleManager) stop(st *moduleState) {
	if st.cancel != nil {
		st.cancel()
		st.cancel = nil
	}
	func() {
		defer func() { _ = recover() }()
		_ = st.mod.Stop()
	}()
	st.started = false
}

// shutdown detiene todos los modulos al apagar.
func (mm *moduleManager) shutdown() {
	if mm == nil {
		return
	}
	mm.mu.Lock()
	defer mm.mu.Unlock()
	for _, st := range mm.all {
		if st.started {
			mm.stop(st)
		}
	}
}

// active devuelve los modulos arrancados (aportan herramientas,
// rutas). Desactivado o con error de arranque: fuera.
func (mm *moduleManager) active() []*moduleState {
	if mm == nil {
		return nil
	}
	mm.mu.Lock()
	defer mm.mu.Unlock()
	var out []*moduleState
	for _, st := range mm.all {
		if st.enabled && st.started {
			out = append(out, st)
		}
	}
	return out
}

func (mm *moduleManager) byID(id string) *moduleState {
	mm.mu.Lock()
	defer mm.mu.Unlock()
	for _, st := range mm.all {
		if st.manifest.ID == id {
			return st
		}
	}
	return nil
}

// toolDefs de modulos activos, validando el prefijo <id>_ para que
// ninguna herramienta de modulo pise una del nucleo.
func (a *app) moduleToolDefs() []map[string]any {
	var out []map[string]any
	for _, st := range a.modules.active() {
		for _, t := range st.mod.Tools() {
			if !a.toolDeModuloValida(st, t) {
				continue
			}
			out = append(out, map[string]any{
				"name": t.Name, "description": t.Description, "inputSchema": t.InputSchema,
			})
		}
	}
	return out
}

// callModuleTool despacha una herramienta de modulo activo.
// toolDeModuloValida: prefijo <id>_ o ExactName sin chocar con el nucleo.
func (a *app) toolDeModuloValida(st *moduleState, t api.Tool) bool {
	if strings.HasPrefix(t.Name, st.manifest.ID+"_") {
		return true
	}
	if !t.ExactName {
		return false
	}
	for _, core := range toolDefs() {
		if core["name"] == t.Name {
			return false
		}
	}
	return true
}

func (a *app) callModuleTool(name string, raw json.RawMessage) (string, bool, bool) {
	return a.callModuleToolAs(name, raw, "")
}

// callModuleToolAs despacha pasando solo el client_id de la conexion
// que llama (api.CallContext): nunca su nombre ni su nota privados.
func (a *app) callModuleToolAs(name string, raw json.RawMessage, clientID string) (string, bool, bool) {
	for _, st := range a.modules.active() {
		for _, t := range st.mod.Tools() {
			if !a.toolDeModuloValida(st, t) {
				continue
			}
			if t.Name == name {
				text, isErr := func() (string, bool) {
					defer func() { _ = recover() }()
					if t.CallWithContext != nil {
						return t.CallWithContext(api.CallContext{ClientID: clientID}, raw)
					}
					return t.Call(raw)
				}()
				return text, isErr, true
			}
		}
	}
	return "", false, false
}

// moduleDispatch enruta /modules/<id>/... al modulo activo dueno de
// la ruta exacta. Desactivado o ruta desconocida: 404. Las rutas no
// publicas exigen sesion y CSRF como el resto del panel.
func (a *app) moduleDispatch(w http.ResponseWriter, r *http.Request) {
	for _, st := range a.modules.active() {
		for _, route := range st.mod.Routes() {
			if route.Method != r.Method || route.Path != r.URL.Path {
				continue
			}
			if route.Public {
				route.Handler(w, r)
			} else {
				a.requireAuth(route.Handler)(w, r)
			}
			return
		}
	}
	http.NotFound(w, r)
}

// --- pagina Modulos ---

// modulesPage: todos los modulos como tarjetas (icono, nombre,
// descripcion, estado, activar/desactivar). Clic en la tarjeta abre
// la pagina del modulo; en el sidebar solo va la entrada Modulos.
func (a *app) modulesPage(w http.ResponseWriter, r *http.Request) {
	var b strings.Builder
	b.WriteString(`<div class="page-head"><h1>Modulos</h1></div>`)
	if a.modules == nil || len(a.modules.all) == 0 {
		b.WriteString(`<div class="card muted">Este binario no trae modulos.</div>`)
	}
	if a.modules != nil && len(a.modules.all) > 0 {
		b.WriteString(`<div class="modules-grid">`)
		for _, st := range a.modules.all {
			m := st.manifest
			estado := `<span class="badge">Desactivado</span>`
			if st.enabled && st.started {
				estado = `<span class="badge ok">Activo</span>`
			} else if st.enabled && st.err != "" {
				estado = `<span class="badge">Error al arrancar</span>`
			}
			icon := m.Icon
			if icon == "" {
				icon = iconModules
			}
			cabecera := `<span class="module-icon">` + icon + `</span><span class="module-head"><strong>` +
				html.EscapeString(m.Name) + `</strong><small class="muted">v` + html.EscapeString(m.Version) +
				`</small></span>` + estado
			b.WriteString(`<div class="card module-card">`)
			if st.started && st.mod.Page() != "" {
				b.WriteString(`<a class="module-open" href="` + html.EscapeString(st.mod.Page()) + `">` + cabecera + `</a>`)
			} else {
				b.WriteString(`<div class="module-open">` + cabecera + `</div>`)
			}
			b.WriteString(`<p class="muted module-desc">` + html.EscapeString(m.Description) + `</p>`)
			if st.err != "" {
				b.WriteString(`<div class="err">` + html.EscapeString(st.err) + `</div>`)
			}
			if st.started {
				if s, ok := st.mod.(api.Statuser); ok {
					if status := s.Status(); status != "" {
						b.WriteString(`<p>Estado: <strong>` + html.EscapeString(status) + `</strong></p>`)
					}
				}
				tools := st.mod.Tools()
				if len(tools) > 0 {
					names := make([]string, 0, len(tools))
					for _, t := range tools {
						names = append(names, t.Name)
					}
					b.WriteString(`<p class="muted">Herramientas MCP: <code>` +
						html.EscapeString(strings.Join(names, ", ")) + `</code></p>`)
				}
			}
			label := "Activar"
			if st.enabled {
				label = "Desactivar"
			}
			b.WriteString(`<div class="dialog-actions module-actions">`)
			if st.started && st.mod.Page() != "" {
				b.WriteString(`<a class="btn ghost" href="` + html.EscapeString(st.mod.Page()) + `">Abrir</a>`)
			}
			b.WriteString(`<form method="post" action="/modules/` + html.EscapeString(m.ID) + `/toggle" style="display:inline">` +
				`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
				`<button class="btn" type="submit">` + label + `</button></form></div></div>`)
		}
		b.WriteString(`</div>`)
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(a.pageHead(r, "Modulos") + a.nav(r) + `<main>` + b.String() + `</main></body></html>`))
}

// toggleModule activa/desactiva sin recompilar: al desactivar se
// detiene y desaparecen sus herramientas y rutas. Los modulos
// nunca van en el sidebar: solo la entrada Modulos.
func (a *app) toggleModule(w http.ResponseWriter, r *http.Request) {
	st := a.modules.byID(r.PathValue("id"))
	if st == nil {
		http.NotFound(w, r)
		return
	}
	a.modules.mu.Lock()
	defer a.modules.mu.Unlock()
	st.enabled = !st.enabled
	if st.enabled {
		a.setSetting("module:"+st.manifest.ID+":enabled", "1")
		a.modules.start(context.Background(), st)
	} else {
		a.setSetting("module:"+st.manifest.ID+":enabled", "0")
		a.modules.stop(st)
	}
	http.Redirect(w, r, "/modules", http.StatusSeeOther)
}

// --- adaptador del nucleo para los modulos ---

type moduleCore struct {
	app *app
	id  string
}

func (c moduleCore) DB() *sql.DB     { return c.app.store.db }
func (c moduleCore) DataDir() string { return c.app.cfg.DataDir }
func (c moduleCore) ClientIP(r *http.Request) string {
	return c.app.limit.clientIP(r)
}
func (c moduleCore) PublicBase(r *http.Request) string {
	return c.app.reusablePublicBase(r)
}
func (c moduleCore) EnsurePublicBase(name string) (string, error) {
	base, _, err := c.app.acquirePublicBase(name)
	return base, err
}
func (c moduleCore) Secret(name string) (string, error) {
	return c.app.secretValue(name)
}
func (c moduleCore) SaveSecret(name, description, note, value string) error {
	return c.app.saveSecretNote(0, name, "permanente", description, value, note)
}
func (c moduleCore) DeleteSecret(name string) bool { return c.app.deleteSecret(name) }
func (c moduleCore) GuardianAlerts() []string {
	var out []string
	for _, alert := range c.app.guardianAlerts() {
		out = append(out, alert.Mensaje)
	}
	return out
}
func (c moduleCore) StartProcess(name, command, cwd string) (int64, int, error) {
	p, err := c.app.procs.start(name, command, cwd, baseEnv(false), nil, false, "")
	if err != nil {
		return 0, 0, err
	}
	return p.ID, p.PID, nil
}
func (c moduleCore) StopProcess(id int64, force bool) error {
	_, err := c.app.procs.stop(id, force)
	return err
}
func (c moduleCore) CSRFToken(r *http.Request) string { return c.app.csrfToken(r) }
func (c moduleCore) RenderPage(w http.ResponseWriter, r *http.Request, title, body string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(c.app.pageHead(r, title) + c.app.nav(r) + `<main>` + body + `</main></body></html>`))
}
func (c moduleCore) Modal(id, title string, open bool, body string) string {
	return modalHTML(id, title, open, body)
}
func (c moduleCore) ConfirmButton(action, title, text, label, icon, class string) string {
	return confirmButton(action, title, text, label, icon, class)
}

// ConfigValue expone solo configuracion no sensible a los modulos
// (api.ConfigValuer). Cualquier otro nombre devuelve "".
func (c moduleCore) ConfigValue(name string) string {
	switch name {
	case "CLOUDFLARED_BIN":
		return c.app.cfg.CloudflaredBin
	case "APP_NAME":
		return c.app.cfg.AppName
	case "APP_URL":
		return c.app.cfg.AppURL
	case "PORT":
		return strconv.Itoa(c.app.cfg.Port)
	}
	return ""
}

// ConnectionLabel es la etiqueta privada de una conexion para el
// panel de un modulo (api.ConnectionLabeler): nombre y nota que el
// usuario puso a la conexion OAuth, o el nombre de un token
// estatico (token:<id>). Solo panel: nunca sale por MCP.
func (c moduleCore) ConnectionLabel(clientID string) (string, string, bool) {
	if id, ok := strings.CutPrefix(clientID, "token:"); ok {
		var name string
		err := c.app.store.db.QueryRow(`SELECT name FROM mcp_tokens WHERE id=?`, id).Scan(&name)
		return name, "", err == nil
	}
	var name, note string
	err := c.app.store.db.QueryRow(`SELECT conn_name,COALESCE(note,'') FROM oauth_clients
		WHERE client_id=?`, clientID).Scan(&name, &note)
	if err != nil {
		return "", "", false
	}
	return name, decodeNote(note), true
}

func (c moduleCore) Logf(format string, args ...any) {
	log.Printf("modulo %s: %s", c.id, fmt.Sprintf(format, args...))
}

// moduleMCPMethod despacha un metodo JSON-RPC de un modulo activo.
func (a *app) moduleMCPMethod(name string, params json.RawMessage) (any, *api.RPCError, bool) {
	for _, st := range a.modules.active() {
		mm, ok := st.mod.(api.MCPMethoder)
		if !ok {
			continue
		}
		for _, metodo := range mm.MCPMethods() {
			if metodo.Name == name {
				resultado, rpcErr := func() (any, *api.RPCError) {
					defer func() { _ = recover() }()
					return metodo.Call(params)
				}()
				return resultado, rpcErr, true
			}
		}
	}
	return nil, nil, false
}

// moduleCapabilities fusiona las capacidades MCP de modulos activos.
func (a *app) moduleCapabilities() map[string]any {
	caps := map[string]any{"tools": map[string]any{}}
	for _, st := range a.modules.active() {
		cp, ok := st.mod.(api.CapabilityProvider)
		if !ok {
			continue
		}
		for clave, valor := range cp.Capabilities() {
			if clave != "tools" {
				caps[clave] = valor
			}
		}
	}
	return caps
}
