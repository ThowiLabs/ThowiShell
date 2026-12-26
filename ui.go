package main

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	iconTerm   = `<svg viewBox="0 0 24 24"><path d="m4 17 6-5-6-5"/><path d="M12 19h8"/></svg>`
	iconKey    = `<svg viewBox="0 0 24 24"><circle cx="8" cy="15" r="4"/><path d="m11 12 9-9"/><path d="M15 5l3 3"/></svg>`
	iconPlug   = `<svg viewBox="0 0 24 24"><path d="M9 2v6M15 2v6M6 8h12v3a6 6 0 0 1-12 0z"/><path d="M12 17v5"/></svg>`
	iconLogout = `<svg viewBox="0 0 24 24"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/></svg>`
	iconPlus   = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconMenu   = `<svg viewBox="0 0 24 24"><path d="M4 6h16M4 12h16M4 18h16"/></svg>`
	iconMoon   = `<svg viewBox="0 0 24 24"><path d="M20.5 15.5A8.5 8.5 0 0 1 8.5 3.5 8.5 8.5 0 1 0 20.5 15.5Z"/></svg>`
	iconSun    = `<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><path d="M12 2v2m0 16v2M4.9 4.9l1.4 1.4m11.4 11.4 1.4 1.4M2 12h2m16 0h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4"/></svg>`
	iconTrash  = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
	iconCheck  = `<svg viewBox="0 0 24 24"><path d="m4 12.5 5 5L20 6.5"/></svg>`
	iconX      = `<svg viewBox="0 0 24 24"><path d="M6 6l12 12M18 6L6 18"/></svg>`
)

// themeInit corre antes de pintar: preferencia guardada o del sistema.
const themeInit = `<script>(function(){try{var t=localStorage.getItem('thowishell-theme');if(t!=='dark'&&t!=='light'){t=matchMedia('(prefers-color-scheme: dark)').matches?'dark':'light'}document.documentElement.dataset.theme=t;if(innerWidth>760){var w=parseInt(localStorage.getItem('thowishell-side'),10);if(w>=200&&w<=420)document.documentElement.style.setProperty('--side',w+'px')}}catch(e){document.documentElement.dataset.theme='dark'}})();</script>`

// modalHTML envuelve un formulario en el dialogo del kit, a todo el
// ancho de contenido. open=true lo muestra al cargar (error al enviar).
func modalHTML(id, title string, open bool, body string) string {
	openAttr := ""
	if open {
		openAttr = ` data-modal-open`
	}
	return `<div class="backdrop" id="` + id + `"` + openAttr + ` role="dialog" aria-modal="true" aria-label="` + html.EscapeString(title) + `"><div class="dialog">` +
		`<div class="dialog-head"><h3>` + html.EscapeString(title) + `</h3>` +
		`<button class="icon-btn" type="button" data-close-modal aria-label="Cerrar">` + iconX + `</button></div>` +
		body + `</div></div>`
}

// confirmButton: boton que abre el dialogo de confirmacion en vez de
// enviar el POST directo.
func confirmButton(action, title, text, label, icon, class string) string {
	return `<button class="btn ` + class + `" type="button" title="` + html.EscapeString(label) + `"` +
		` data-confirm-action="` + html.EscapeString(action) + `"` +
		` data-confirm-title="` + html.EscapeString(title) + `"` +
		` data-confirm-text="` + html.EscapeString(text) + `"` +
		` data-confirm-label="` + html.EscapeString(label) + `"` +
		` data-confirm-class="` + html.EscapeString(class) + `" aria-label="` +
		html.EscapeString(label) + `">` + icon + `</button>`
}

// Descripcion del proyecto para buscadores y tarjetas sociales. El
// panel es privado (noindex + robots.txt), pero login y paginas
// publicas describen bien el proyecto al compartir el enlace.
const siteDescription = "ThowiShell: terminal web resiliente y servidor MCP en un solo binario para Linux y Windows (ConPTY y PowerShell). Panel Material 3, OAuth 2.1, tuneles, secretos cifrados y enlaces de descarga."

var pageDescriptions = map[string]string{
	"Entrar":     siteDescription,
	"Terminal":   "Terminal web de ThowiShell: pestanas persistentes tipo screen que sobreviven a desconexiones y reinicios, en Linux y Windows.",
	"Tokens MCP": "Tokens MCP de ThowiShell para conectar agentes de IA por Bearer u OAuth 2.1.",
	"Tuneles":    "Tuneles Gradio de ThowiShell: publica un puerto local con una URL publica temporal.",
	"Secretos":   "Secretos cifrados de ThowiShell: la IA pide el dato sin verlo nunca.",
	"Descargas":  "Enlaces de descarga de ThowiShell: hasta 2 GiB, expiran en 24 horas.",
	"Procesos":   "Procesos en segundo plano de ThowiShell: iniciar, ver logs y detener.",
	"Atajos":     "Atajos de ThowiShell: comandos guardados para abrir en consola efimera o en segundo plano.",
	"Dashboard":  "Dashboard de ThowiShell: CPU, RAM, disco y GPU en vivo, con totales de tokens, tuneles, procesos y clientes.",
	"Conexiones": "Conexiones OAuth de ThowiShell: renombra o elimina los clientes MCP autorizados.",
	"Modulos":    "Modulos de ThowiShell: activa o desactiva implementaciones como Telegram sin recompilar.",
	"Telegram":   "Modulo Telegram de ThowiShell: empareja tu chat y recibe mensajes y archivos del agente.",
	"Salas":      "Modulo Salas de ThowiShell: chat y memoria compartida por proyecto entre agentes MCP y el usuario.",
	"Conectar":   "Conecta Claude, Codex, Muse u otro cliente MCP a ThowiShell por OAuth o token.",
	"Cuenta":     "Cuenta de ThowiShell: cambia tu contrasena con confirmacion.",
	"Taste":      "Taste de ThowiShell: preferencias del usuario que los agentes aplican sin repetirlas.",
	"Autorizar":  "Autoriza un cliente MCP en ThowiShell (terminal web y servidor MCP).",
	"Secreto":    "Guarda un secreto cifrado en ThowiShell sin compartirlo con la IA.",
	"Subida":     "Sube un archivo a ThowiShell con un enlace temporal de un solo uso.",
	"Pregunta":   "Responde una pregunta de tu agente en ThowiShell.",
	"Descarga":   "Descarga un archivo compartido desde ThowiShell.",
}

// pageHeadClass arma el <head> completo: titulo, descripcion, robots
// noindex (panel privado), favicons, manifest, Open Graph y Twitter
// card con el logo-512 en URL absoluta (APP_URL o host del request).

// jsonLD describe el proyecto como SoftwareApplication en el login,
// sin exponer ningun dato de la instancia.
func (a *app) jsonLD(r *http.Request) string {
	nonce := ""
	if n := cspNonce(r); n != "" {
		nonce = ` nonce="` + n + `"`
	}
	image := a.origin(r) + assetURL("logo-512.webp")
	if ic := a.brandIcon(); ic != nil {
		image = a.origin(r) + ic.url()
	}
	// json.Marshal escapa el nombre personalizado (comillas, etc.).
	body, _ := json.Marshal(map[string]any{
		"@context": "https://schema.org", "@type": "SoftwareApplication",
		"name": a.appName(), "applicationCategory": "DeveloperApplication",
		"operatingSystem": "Linux, Windows",
		"description":     a.brandText(siteDescription),
		"url":             a.origin(r) + "/login",
		"image":           image,
		"author":          map[string]string{"@type": "Organization", "name": "ThowiLabs"},
	})
	return `<script type="application/ld+json"` + nonce + `>` + string(body) + `</script>`
}

// brandSized: logo + nombre; en el sidebar el CSS lo pone en su
// propia columna centrada y protagonista.
func (a *app) brandSized(size int) string {
	px := strconv.Itoa(size)
	name := html.EscapeString(a.appName())
	img := `<picture><source type="image/webp" srcset="` + assetURL("logo-512.webp") + `">` +
		`<img class="brand-mark" src="` + assetURL("logo-192.png") + `" width="` + px + `" height="` + px + `" alt="` + name + `"></picture>`
	if ic := a.brandIcon(); ic != nil {
		img = `<img class="brand-mark" src="` + ic.url() + `" width="` + px + `" height="` + px + `" alt="` + name + `">`
	}
	return `<div class="brand">` + img +
		`<div><strong>` + name + `</strong><small>Terminal y MCP</small></div></div>`
}

// loginBrandHTML: columna protagonista del login y de las paginas
// publicas/autorizacion: logo grande centrado sobre degradado.
func (a *app) loginBrandHTML() string {
	name := html.EscapeString(a.appName())
	img := `<picture><source type="image/webp" srcset="` + assetURL("logo-512.webp") + `">` +
		`<img src="` + assetURL("logo-192.png") + `" width="168" height="168" alt="` + name + `"></picture>`
	if ic := a.brandIcon(); ic != nil {
		img = `<img src="` + ic.url() + `" width="168" height="168" alt="` + name + `">`
	}
	return `<div class="login-brand">` + img +
		`<strong>` + name + `</strong><small>Terminal y MCP</small></div>`
}

// publicPage: tarjeta centrada tipo login para paginas sin sesion y
// autorizacion OAuth. inner va en la columna derecha.

func (a *app) renderLogin(w http.ResponseWriter, r *http.Request, next, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHeadClass(r, "Entrar", "login-page", a.jsonLD(r)))
	b.WriteString(`<div class="login"><button class="icon-btn theme-corner" id="themeToggle" type="button" aria-label="Cambiar tema" title="Cambiar tema">` + iconMoon + `</button>` +
		`<div class="login-card">` + a.loginBrandHTML() + `<div class="login-form"><h1>Entrar</h1>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	b.WriteString(`<form method="post" action="/login">` +
		`<input type="hidden" name="next" value="` + html.EscapeString(next) + `">` +
		`<label>Usuario</label><input name="user" autocomplete="username" required autofocus>` +
		`<label>Contrasena</label><input name="pass" type="password" autocomplete="current-password" required>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">Entrar</button></form>`)
	b.WriteString(`</div></div></div>` + appJSTag() + `</body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) terminalPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(a.pageHeadClass(r, "Terminal", "term-page") + a.nav(r) +
		`<main><div id="term" data-csrf="` + a.csrfToken(r) + `"></div></main></div>` +
		`<link rel="stylesheet" href="/assets/xterm.css">` +
		`<script src="/assets/xterm.js"></script><script src="/assets/addon-fit.js"></script><script src="` + assetURL("terminal.js") + `"></script>` +
		`</body></html>`))
}

func (a *app) tokensPage(w http.ResponseWriter, r *http.Request) {
	a.renderTokens(w, r, "")
}

func (a *app) renderTokens(w http.ResponseWriter, r *http.Request, fresh string) {
	tokens, _ := a.store.listMCPTokens()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Tokens MCP") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Tokens MCP</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-token">` + iconPlus + `Crear token</button></div>`)
	if fresh != "" {
		b.WriteString(`<div class="ok">Token nuevo, copialo ahora: <code>` + html.EscapeString(fresh) + `</code></div>`)
	}
	b.WriteString(modalHTML("modal-token", "Crear token", false,
		`<form method="post" action="/tokens">`+
			`<input type="hidden" name="_csrf" value="`+a.csrfToken(r)+`">`+
			`<label>Nombre</label><input name="name" placeholder="claude, codex, muse..." required>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>`+
			`<button class="btn" type="submit">`+iconPlus+`Crear token</button></div></form>`))
	if len(tokens) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Creado</th><th>Ultimo uso</th><th></th></tr>`)
		for _, t := range tokens {
			used := "—"
			if t.LastUsed.Valid {
				used = time.Unix(t.LastUsed.Int64, 0).Format("2006-01-02 15:04")
			}
			b.WriteString(`<tr><td>` + html.EscapeString(t.Name) + `</td><td>` +
				time.Unix(t.Created, 0).Format("2006-01-02 15:04") + `</td><td>` + used + `</td>` +
				`<td style="text-align:right">` + confirmButton("/tokens/"+strconv.FormatInt(t.ID, 10)+"/revoke",
				"Revocar token", "Se revocara el token \u00ab"+t.Name+"\u00bb y dejara de funcionar. No se puede recuperar.",
				"Revocar", iconTrash, "danger") + `</td></tr>`)
		}
		b.WriteString(`</table></div>`)
	} else {
		b.WriteString(`<div class="card muted">Sin tokens todavia.</div>`)
	}
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) createToken(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		name = "token"
	}
	tok, err := a.store.createMCPToken(name)
	if err != nil {
		http.Error(w, "error interno", http.StatusInternalServerError)
		return
	}
	a.renderTokens(w, r, tok)
}

func (a *app) revokeToken(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	a.store.revokeMCPToken(id)
	http.Redirect(w, r, "/tokens", http.StatusSeeOther)
}

func (a *app) connectPage(w http.ResponseWriter, r *http.Request) {
	origin := a.origin(r)
	mcpURL := origin + "/mcp"
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	body := a.pageHead(r, "Conectar") + a.nav(r) + `<main><h1>Conectar un agente</h1>` +
		`<div class="card"><h2>Endpoint MCP</h2><pre>` + html.EscapeString(mcpURL) + `</pre>` +
		`<p class="muted">OAuth 2.1 con registro dinamico y PKCE, o token Bearer desde la pestana Tokens.</p></div>` +
		`<div class="card"><h2>Claude / Muse</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"claude mcp add --transport http thowishell %s", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Codex</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"[mcp_servers.thowishell]\nurl = %q\nbearer_token_env_var = \"THOWISHELL_TOKEN\"", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Con token</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"curl %s -H \"Authorization: Bearer TU_TOKEN\" -H \"Content-Type: application/json\" \\\n  -d '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}'", mcpURL)) + `</pre></div>` +
		`</main></body></html>`
	_, _ = w.Write([]byte(body))
}
