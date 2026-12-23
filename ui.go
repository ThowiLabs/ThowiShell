package main

import (
	"fmt"
	"html"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const pageCSS = `
*{box-sizing:border-box}body{margin:0;background:#0a0a0c;color:#f5f5f7;font-family:-apple-system,system-ui,"Segoe UI",Roboto,sans-serif}
a{color:#2997ff;text-decoration:none}
.top{display:flex;align-items:center;gap:8px;padding:12px 20px;border-bottom:1px solid #2e2e33;background:#131316}
.brand{font-weight:700;font-size:18px;margin-right:auto}
.nav{display:flex;gap:6px;align-items:center}
.nav a,.nav button{display:inline-flex;align-items:center;gap:6px;padding:8px 12px;border-radius:10px;color:#f5f5f7;background:transparent;border:0;font-size:14px;cursor:pointer}
.nav a:hover,.nav button:hover{background:#1d1d20}
.nav svg{width:18px;height:18px;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
main{padding:20px;max-width:1100px;margin:0 auto;width:100%}
.card{background:#131316;border:1px solid #2e2e33;border-radius:16px;padding:20px;margin-bottom:16px}
label{display:block;font-size:13px;color:#a1a1a6;margin:0 0 6px}
input,select{width:100%;padding:11px 12px;border-radius:10px;border:1px solid #2e2e33;background:#1d1d20;color:#f5f5f7;font-size:15px;margin-bottom:14px}
.btn{display:inline-flex;align-items:center;justify-content:center;gap:6px;width:auto;white-space:nowrap;line-height:1.2;background:#0071e3;color:#fff;border:0;border-radius:10px;padding:11px 18px;font-size:15px;cursor:pointer}
.btn svg{width:18px;height:18px;flex:none;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
h2{display:flex;align-items:center;gap:8px}
h2 svg{width:20px;height:20px;flex:none;fill:none;stroke:currentColor;stroke-width:2;stroke-linecap:round;stroke-linejoin:round}
.btn.ghost{background:#1d1d20;color:#f5f5f7}
.btn.danger{background:#3a1414;color:#ff6961}
.err{background:#3a1414;color:#ff6961;border-radius:10px;padding:11px 14px;margin-bottom:14px}
.ok{background:#12351c;color:#30d158;border-radius:10px;padding:11px 14px;margin-bottom:14px;word-break:break-all}
code,pre{font-family:ui-monospace,Menlo,Consolas,monospace}
pre{background:#1d1d20;border:1px solid #2e2e33;border-radius:12px;padding:14px;overflow:auto;font-size:13px}
table{width:100%;border-collapse:collapse}td,th{padding:10px 8px;border-bottom:1px solid #2e2e33;text-align:left;font-size:14px}
#term{height:calc(100vh - 150px);background:#0a0a0c;border:1px solid #2e2e33;border-radius:16px;padding:10px;overflow:hidden}
#term .xterm,#term .xterm-viewport,#term .xterm-screen{scrollbar-width:none;-ms-overflow-style:none}
#term .xterm-viewport::-webkit-scrollbar,#term::-webkit-scrollbar{display:none;width:0;height:0}
.login{max-width:420px;margin:10vh auto;padding:0 20px}
h1{font-size:22px;margin:0 0 16px}h2{font-size:16px;margin:0 0 12px}
.muted{color:#a1a1a6;font-size:13px}
`

const (
	iconTerm   = `<svg viewBox="0 0 24 24"><path d="m4 17 6-5-6-5"/><path d="M12 19h8"/></svg>`
	iconKey    = `<svg viewBox="0 0 24 24"><circle cx="8" cy="15" r="4"/><path d="m11 12 9-9"/><path d="M15 5l3 3"/></svg>`
	iconPlug   = `<svg viewBox="0 0 24 24"><path d="M9 2v6M15 2v6M6 8h12v3a6 6 0 0 1-12 0z"/><path d="M12 17v5"/></svg>`
	iconLogout = `<svg viewBox="0 0 24 24"><path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4"/><path d="m16 17 5-5-5-5"/><path d="M21 12H9"/></svg>`
	iconPlus   = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconTrash  = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
)

func pageHead(title string) string {
	return `<!doctype html><html lang="es"><head><meta charset="utf-8">` +
		`<meta name="viewport" content="width=device-width,initial-scale=1">` +
		`<title>` + html.EscapeString(title) + ` · ThowiShell</title>` +
		`<link rel="stylesheet" href="/assets/thowikit.css"><style>` + pageCSS + `</style></head><body>`
}

func (a *app) nav(r *http.Request) string {
	return `<header class="top"><div class="brand">ThowiShell</div><nav class="nav">` +
		`<a href="/">` + iconTerm + `Terminal</a>` +
		`<a href="/tokens">` + iconKey + `Tokens</a>` +
		`<a href="/tunnels">` + iconGlobe + `Tuneles</a>` +
		`<a href="/secrets">` + iconLock + `Secretos</a>` +
		`<a href="/downloads">` + iconDownload + `Descargas</a>` +
		`<a href="/connect">` + iconPlug + `Conectar</a>` +
		`<form method="post" action="/logout" style="margin:0"><input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
		`<button type="submit" title="Salir">` + iconLogout + `</button></form></nav></header>`
}

func renderLogin(w http.ResponseWriter, next, errMsg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(pageHead("Entrar"))
	b.WriteString(`<div class="login"><h1>ThowiShell</h1><div class="card">`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	b.WriteString(`<form method="post" action="/login">` +
		`<input type="hidden" name="next" value="` + html.EscapeString(next) + `">` +
		`<label>Usuario</label><input name="user" autocomplete="username" required autofocus>` +
		`<label>Contrasena</label><input name="pass" type="password" autocomplete="current-password" required>` +
		`<button class="btn" type="submit" style="width:100%;justify-content:center">Entrar</button></form>`)
	b.WriteString(`</div></div></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) terminalPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte(pageHead("Terminal") + a.nav(r) +
		`<main style="max-width:none"><div id="term"></div></main>` +
		`<link rel="stylesheet" href="/assets/xterm.css">` +
		`<script src="/assets/xterm.js"></script><script src="/assets/addon-fit.js"></script><script src="/assets/terminal.js"></script>` +
		`<script>ThowiTerminal.mount(document.getElementById('term'),{base:'/terminal',csrf:'` + a.csrfToken(r) + `'});</script>` +
		`</body></html>`))
}

func (a *app) tokensPage(w http.ResponseWriter, r *http.Request) {
	a.renderTokens(w, r, "")
}

func (a *app) renderTokens(w http.ResponseWriter, r *http.Request, fresh string) {
	tokens, _ := a.store.listMCPTokens()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(pageHead("Tokens MCP") + a.nav(r) + `<main><h1>Tokens MCP</h1>`)
	if fresh != "" {
		b.WriteString(`<div class="ok">Token nuevo, copialo ahora: <code>` + html.EscapeString(fresh) + `</code></div>`)
	}
	b.WriteString(`<div class="card"><form method="post" action="/tokens">` +
		`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
		`<label>Nombre</label><input name="name" placeholder="claude, codex, muse..." required>` +
		`<button class="btn" type="submit">` + iconPlus + `Crear token</button></form></div>`)
	if len(tokens) > 0 {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Creado</th><th>Ultimo uso</th><th></th></tr>`)
		for _, t := range tokens {
			used := "—"
			if t.LastUsed.Valid {
				used = time.Unix(t.LastUsed.Int64, 0).Format("2006-01-02 15:04")
			}
			b.WriteString(`<tr><td>` + html.EscapeString(t.Name) + `</td><td>` +
				time.Unix(t.Created, 0).Format("2006-01-02 15:04") + `</td><td>` + used + `</td>` +
				`<td style="text-align:right"><form method="post" action="/tokens/` + strconv.FormatInt(t.ID, 10) + `/revoke" style="margin:0">` +
				`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
				`<button class="btn danger" type="submit" title="Revocar">` + iconTrash + `</button></form></td></tr>`)
		}
		b.WriteString(`</table></div>`)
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
	body := pageHead("Conectar") + a.nav(r) + `<main><h1>Conectar un agente</h1>` +
		`<div class="card"><h2>Endpoint MCP</h2><pre>` + html.EscapeString(mcpURL) + `</pre>` +
		`<p class="muted">OAuth 2.1 con registro dinamico y PKCE, o token Bearer de la pestana Tokens.</p></div>` +
		`<div class="card"><h2>Claude / Muse</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"claude mcp add --transport http thowishell %s", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Codex</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"[mcp_servers.thowishell]\nurl = %q\nbearer_token_env_var = \"THOWISHELL_TOKEN\"", mcpURL)) + `</pre></div>` +
		`<div class="card"><h2>Con token</h2><pre>` + html.EscapeString(fmt.Sprintf(
		"curl %s -H \"Authorization: Bearer TU_TOKEN\" -H \"Content-Type: application/json\" \\\n  -d '{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"tools/list\"}'", mcpURL)) + `</pre></div>` +
		`</main></body></html>`
	_, _ = w.Write([]byte(body))
}
