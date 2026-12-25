package cloudflared

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func esc(s string) string { return html.EscapeString(s) }

//go:embed cloudflared.js
var jsCloudflared []byte

func (m *module) servirJS(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	_, _ = w.Write(jsCloudflared)
}

// panelLoginStatus es el polling del panel: detecta el cert.pem
// valido al aparecer, sin recargar a mano y sin exponerlo.
func (m *module) panelLoginStatus(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(m.estadoLoginActual())
}

type pendienteReemplazo struct {
	hostname string
	port     int
	detalle  string
}

func (m *module) page(w http.ResponseWriter, r *http.Request) {
	m.render(w, r, r.URL.Query().Get("ok"), r.URL.Query().Get("err"), nil, "", 0, false)
}

func (m *module) render(w http.ResponseWriter, r *http.Request, okMsg, errMsg string,
	pendiente *pendienteReemplazo, formHostname string, formPort int, abrirModal bool) {
	csrf := m.core.CSRFToken(r)
	info := m.detectar()
	infoCert := m.revisarCert()
	origenCert := ""
	if infoCert.valido {
		origenCert = infoCert.origen
	}
	login := m.loginEnCurso()

	var b strings.Builder
	b.WriteString(`<div class="page-head"><h1>Cloudflared</h1>`)
	if info.Installed && origenCert != "" {
		b.WriteString(`<button class="btn" type="button" data-open-modal="modal-cloudflared-dominio">` +
			iconPlus + `Nuevo dominio</button>`)
	}
	b.WriteString(`</div>`)
	if okMsg != "" {
		b.WriteString(`<div class="ok">` + esc(okMsg) + `</div>`)
	}
	if errMsg != "" {
		b.WriteString(`<div class="err">` + esc(errMsg) + `</div>`)
	}
	if pendiente != nil {
		accion := "/modules/cloudflared/domains/create?confirm=1&hostname=" +
			url.QueryEscape(pendiente.hostname) + "&port=" + strconv.Itoa(pendiente.port)
		b.WriteString(`<div class="card"><h2>Dominio en uso</h2><p>` + esc(pendiente.detalle) +
			`.</p><p class="muted">Reemplazar apunta <strong>` + esc(pendiente.hostname) +
			`</strong> a este equipo (puerto ` + strconv.Itoa(pendiente.port) +
			`) y pisa el DNS actual.</p><div class="dialog-actions" style="justify-content:flex-start">` +
			m.core.ConfirmButton(accion, "Reemplazar DNS",
				"Se reemplazara el DNS de "+pendiente.hostname+" para apuntarlo a este equipo. Lo que hoy responda en ese dominio dejara de responder ahi.",
				"Reemplazar DNS", iconRefresh, "danger") +
			`</div></div>`)
	}

	// Tarjeta de estado: binario + cuenta.
	b.WriteString(`<div class="card"><h2>Estado</h2>`)
	if info.Installed {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		version := m.version(ctx, info.Path)
		cancel()
		b.WriteString(`<p><span class="badge ok">Instalado</span> cloudflared ` + esc(version) +
			` <span class="muted">(` + esc(info.Source) + `)</span></p>`)
	} else {
		b.WriteString(`<p><span class="badge">Sin instalar</span></p>`)
		if info.Error != "" {
			b.WriteString(`<p class="muted">` + esc(info.Error) + `</p>`)
		} else if info.CanInstall {
			b.WriteString(`<p class="muted">Se descarga el binario oficial para este equipo, verificado por SHA-256.</p>`)
		}
		if info.CanInstall && info.Error == "" {
			b.WriteString(`<div class="dialog-actions" style="justify-content:flex-start">` +
				`<form method="post" action="/modules/cloudflared/install" style="display:inline">` +
				`<input type="hidden" name="_csrf" value="` + csrf + `">` +
				`<button class="btn" type="submit">` + iconDownload + `Instalar cloudflared</button></form></div>`)
		}
	}

	if origenCert != "" {
		b.WriteString(`<p><span class="badge ok">Cuenta conectada</span>`)
		if origenCert == "existente" {
			b.WriteString(` <span class="muted">(login ya existente en este equipo)</span>`)
		}
		b.WriteString(`</p>`)
		if login == nil {
			b.WriteString(`<div class="dialog-actions" style="justify-content:flex-start">` +
				m.core.ConfirmButton("/modules/cloudflared/login?force=1", "Login",
					"Se inicia un login nuevo para elegir otra cuenta o renovar el certificado. Los dominios actuales siguen corriendo.",
					"Login", iconLogin, "ghost") + `</div>`)
		}
	} else if info.Installed && login == nil {
		etiqueta := "Sin conectar"
		if infoCert.detalle == "invalido" || infoCert.detalle == "vencido" {
			etiqueta = "Certificado " + infoCert.detalle
		}
		b.WriteString(`<p><span class="badge">` + esc(etiqueta) + `</span></p>` +
			`<div class="dialog-actions" style="justify-content:flex-start">` +
			`<form method="post" action="/modules/cloudflared/login" style="display:inline">` +
			`<input type="hidden" name="_csrf" value="` + csrf + `">` +
			`<button class="btn" type="submit">` + iconLogin + `Login</button></form></div>`)
	}
	if login != nil {
		tieneURL := "0"
		if login.url != "" {
			tieneURL = "1"
		}
		b.WriteString(`<div id="cloudflared-login" data-tiene-url="` + tieneURL + `">` +
			`<p><span class="badge">Conectando cuenta</span></p>`)
		if login.url != "" {
			b.WriteString(`<p>Abre esta URL, elige tu cuenta y dominio; al autorizar se detecta solo:</p><pre>` +
				esc(login.url) + `</pre>` +
				`<div class="dialog-actions" style="justify-content:flex-start">` +
				`<a class="btn" href="` + esc(login.url) + `" target="_blank" rel="noopener noreferrer">` +
				iconExternal + `Abrir en pestana nueva</a>` +
				`<button class="btn ghost" type="button" data-copy="` + esc(login.url) + `">` +
				iconCopy + `Copiar URL</button>` +
				`<form method="post" action="/modules/cloudflared/login/cancel" style="display:inline">` +
				`<input type="hidden" name="_csrf" value="` + csrf + `">` +
				`<button class="btn text" type="submit">Cancelar</button></form></div>`)
		} else {
			b.WriteString(`<p class="muted">Esperando la URL de autorizacion...</p>`)
		}
		b.WriteString(`</div>`)
	} else if info.Installed && origenCert == "" {
		// Sin login en curso tambien se vigila: si el cert.pem valido
		// aparece (ej. login hecho en terminal), la pagina lo detecta.
		b.WriteString(`<div id="cloudflared-login" data-tiene-url="0"></div>`)
	}
	m.mu.Lock()
	loginError := m.loginError
	m.mu.Unlock()
	if loginError != "" && origenCert == "" {
		b.WriteString(`<div class="err">` + esc(loginError) + `</div>`)
	}
	b.WriteString(`</div>`)

	// Dominios del modulo.
	b.WriteString(`<div class="card"><h2>Dominios</h2>`)
	dominios := m.listar()
	if len(dominios) == 0 {
		b.WriteString(`<p class="muted">Sin dominios todavia.</p>`)
	} else {
		b.WriteString(`<table><tr><th>Dominio</th><th>Puerto local</th><th>Estado</th><th></th></tr>`)
		for _, d := range dominios {
			hostname := d["hostname"].(string)
			estado := d["estado"].(string)
			badge := `<span class="badge">` + esc(estado) + `</span>`
			if estado == "corriendo" {
				badge = `<span class="badge ok">Corriendo</span>`
			}
			b.WriteString(`<tr><td><a href="https://` + esc(hostname) +
				`" target="_blank" rel="noopener noreferrer">` + esc(hostname) + `</a>`)
			if msg, ok := d["ultimo_error"].(string); ok && msg != "" {
				b.WriteString(`<div class="muted">` + esc(msg) + `</div>`)
			}
			b.WriteString(`</td><td>` + strconv.Itoa(d["puerto"].(int)) + `</td><td>` + badge +
				`</td><td style="text-align:right">`)
			if estado == "detenido" {
				b.WriteString(`<form method="post" action="/modules/cloudflared/domains/start?hostname=` +
					url.QueryEscape(hostname) + `" style="display:inline">` +
					`<input type="hidden" name="_csrf" value="` + csrf + `">` +
					`<button class="btn ghost" type="submit" title="Iniciar" aria-label="Iniciar">` +
					iconPlay + `</button></form>`)
			} else {
				b.WriteString(m.core.ConfirmButton(
					"/modules/cloudflared/domains/stop?hostname="+url.QueryEscape(hostname),
					"Detener dominio",
					"Se detendra el tunel de "+hostname+" y dejara de responder en internet. El dominio y su DNS quedan creados.",
					"Detener", iconStop, "danger"))
			}
			b.WriteString(m.core.ConfirmButton(
				"/modules/cloudflared/domains/delete?hostname="+url.QueryEscape(hostname),
				"Eliminar dominio",
				"Se eliminara el tunel de "+hostname+" en Cloudflare y sus credenciales locales. El registro DNS queda en Cloudflare apuntando a un tunel inexistente; borralo ahi si ya no lo quieres.",
				"Eliminar", iconTrash, "danger"))
			b.WriteString(`</td></tr>`)
		}
		b.WriteString(`</table>`)
	}
	b.WriteString(`</div>`)

	// Modal de crear dominio (boton + modal, nunca formulario inline).
	valorPuerto := ""
	if formPort != 0 {
		valorPuerto = strconv.Itoa(formPort)
	}
	b.WriteString(m.core.Modal("modal-cloudflared-dominio", "Nuevo dominio", abrirModal,
		`<form method="post" action="/modules/cloudflared/domains/create">`+
			`<input type="hidden" name="_csrf" value="`+csrf+`">`+
			`<label>Dominio o subdominio</label>`+
			`<input name="hostname" value="`+esc(formHostname)+`" placeholder="app.ejemplo.com" autocomplete="off" required>`+
			`<label>Puerto local</label>`+
			`<input name="port" type="number" min="1" max="65535" value="`+valorPuerto+`" placeholder="8080" required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear dominio</button></div></form>`))

	if info.Installed && origenCert == "" {
		b.WriteString(`<script src="/modules/cloudflared/cloudflared.js"></script>`)
	}
	m.core.RenderPage(w, r, "Cloudflared", b.String())
}

func (m *module) redirect(w http.ResponseWriter, r *http.Request, okMsg, errMsg string) {
	q := url.Values{}
	if okMsg != "" {
		q.Set("ok", okMsg)
	}
	if errMsg != "" {
		q.Set("err", recortar(errMsg, 500))
	}
	http.Redirect(w, r, "/modules/cloudflared?"+q.Encode(), http.StatusSeeOther)
}

func (m *module) panelInstall(w http.ResponseWriter, r *http.Request) {
	info, err := m.instalar(r.Context())
	if err != nil {
		m.redirect(w, r, "", "No se pudo instalar cloudflared: "+err.Error())
		return
	}
	m.redirect(w, r, fmt.Sprintf("cloudflared %s listo (%s). Ahora conecta tu cuenta.", info.Version, info.Source), "")
}

func (m *module) panelLogin(w http.ResponseWriter, r *http.Request) {
	estado, err := m.iniciarLogin(r.URL.Query().Get("force") == "1")
	if err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	if estado.Conectado {
		m.redirect(w, r, "Cuenta de Cloudflare conectada.", "")
		return
	}
	m.redirect(w, r, "Abre la URL de autorizacion para conectar tu cuenta.", "")
}

func (m *module) panelLoginCancel(w http.ResponseWriter, r *http.Request) {
	m.cancelarLogin()
	m.redirect(w, r, "Login cancelado.", "")
}

func (m *module) panelCreate(w http.ResponseWriter, r *http.Request) {
	hostname := r.FormValue("hostname")
	port, _ := strconv.Atoi(r.FormValue("port"))
	confirm := false
	if r.URL.Query().Get("confirm") == "1" {
		// Confirmacion Material de reemplazo: valores en la URL del
		// dialogo generico (solo hostname/puerto validados abajo).
		confirm = true
		hostname = r.URL.Query().Get("hostname")
		port, _ = strconv.Atoi(r.URL.Query().Get("port"))
	}
	fila, c, err := m.crearDominio(r.Context(), hostname, port, confirm)
	if err != nil {
		if errors.Is(err, errConflicto) {
			m.render(w, r, "", "", &pendienteReemplazo{
				hostname: c.Hostname, port: port, detalle: c.Detalle}, hostname, port, false)
			return
		}
		m.render(w, r, "", err.Error(), nil, hostname, port, true)
		return
	}
	m.redirect(w, r, "Dominio listo: https://"+fila.Hostname+" -> puerto "+strconv.Itoa(fila.Port), "")
}

func (m *module) panelStart(w http.ResponseWriter, r *http.Request) {
	fila, err := m.iniciarDominio(r.URL.Query().Get("hostname"))
	if err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	m.redirect(w, r, "Tunel de "+fila.Hostname+" corriendo.", "")
}

func (m *module) panelStop(w http.ResponseWriter, r *http.Request) {
	fila, err := m.detenerDominio(r.URL.Query().Get("hostname"))
	if err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	m.redirect(w, r, "Tunel de "+fila.Hostname+" detenido.", "")
}

func (m *module) panelDelete(w http.ResponseWriter, r *http.Request) {
	fila, err := m.eliminarDominio(r.Context(), r.URL.Query().Get("hostname"))
	if err != nil {
		m.redirect(w, r, "", err.Error())
		return
	}
	m.redirect(w, r, "Tunel de "+fila.Hostname+" eliminado. Recuerda borrar su DNS en Cloudflare si ya no lo quieres.", "")
}
