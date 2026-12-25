package main

// Layout compartido del frontend: plantillas html/template embebidas
// en templates/ (head con SEO/favicon/tema, sidebar+topbar, dialogo
// de confirmacion y tarjeta publica centrada). Las paginas solo
// aportan su contenido; el CSS va en assets/app.css y el JS en
// assets/app.js (+ JS por pagina), servidos con hash e immutable.
// Nada de CSS/JS incrustado en paginas, salvo el script minimo
// anti-parpadeo del tema en el head (themeInit en ui.go).

import (
	"bytes"
	_ "embed"
	"html/template"
	"net/http"
	"strings"
)

//go:embed templates/head.html
var headTemplate string

//go:embed templates/sidebar.html
var sidebarTemplate string

//go:embed templates/confirm.html
var confirmTemplate string

//go:embed templates/public.html
var publicTemplate string

var layoutTemplates = template.Must(template.New("layout").
	Funcs(template.FuncMap{"asset": assetURL}).
	Parse(headTemplate + "\n{{define \"sidebar\"}}" + sidebarTemplate + "{{end}}" +
		"\n{{define \"confirm\"}}" + confirmTemplate + "{{end}}" +
		"\n{{define \"public\"}}" + publicTemplate + "{{end}}"))

// appJSTag carga el JS compartido con hash en la URL.
func appJSTag() string {
	return `<script src="` + assetURL("app.js") + `"></script>`
}

func renderTemplate(name string, data any) string {
	var buf bytes.Buffer
	if err := layoutTemplates.ExecuteTemplate(&buf, name, data); err != nil {
		// Las plantillas son del binario: si fallan es bug de build.
		panic(err)
	}
	return buf.String()
}

type headData struct {
	Title       string
	AppName     string // APP_NAME de la instancia (defecto ThowiShell)
	Description string
	Canonical   string
	URL         string
	OGImage     string
	// Icono personalizado (APP_ICON): si hay, un solo link de
	// favicon a /favicon.ico?v=<hash> con su tipo real.
	CustomIcon bool
	IconURL    string
	IconType   string
	BodyClass  string
	ThemeInit  template.HTML
	Extra      template.HTML
}

func (a *app) pageHead(r *http.Request, title string, extra ...string) string {
	return a.pageHeadClass(r, title, "", extra...)
}

// pageHeadClass arma el <head> comun desde templates/head.html:
// titulo, descripcion, robots noindex (panel privado), favicons,
// manifest, Open Graph y Twitter card con el logo-512.
func (a *app) pageHeadClass(r *http.Request, title, class string, extra ...string) string {
	desc := pageDescriptions[title]
	if desc == "" {
		desc = siteDescription
	}
	desc = a.brandText(desc)
	origin := a.origin(r)
	canonical := ""
	if r.URL.Path == "/login" || r.URL.Path == "/" {
		canonical = origin + r.URL.Path
	}
	// og:url nunca lleva el token de un enlace publico (llenar
	// secreto, subida, pregunta, descarga): si la pagina se
	// comparte o un crawler la lee, el token no debe filtrarse
	// por la meta etiqueta.
	ogPath := r.URL.Path
	for _, prefix := range []string{"/secrets/fill/", "/upload/", "/question/", "/download/"} {
		if strings.HasPrefix(ogPath, prefix) {
			ogPath = "/"
			break
		}
	}
	theme := themeInit
	if nonce := cspNonce(r); nonce != "" {
		theme = strings.Replace(theme, "<script>",
			`<script nonce="`+nonce+`">`, 1)
	}
	ogImage := origin + assetURL("logo-512.webp")
	hd := headData{
		Title: title, AppName: a.appName(), Description: desc, Canonical: canonical,
		URL: origin + ogPath, OGImage: ogImage,
		BodyClass: class, ThemeInit: template.HTML(theme),
		Extra: template.HTML(strings.Join(extra, "")),
	}
	if ic := a.brandIcon(); ic != nil {
		hd.CustomIcon = true
		hd.IconURL = ic.url()
		hd.IconType = ic.ctype
		hd.OGImage = origin + ic.url()
	}
	return renderTemplate("layout", hd)
}

type navItem struct {
	Href   string
	Icon   template.HTML
	Label  string
	Active bool
}

func (a *app) nav(r *http.Request) string {
	items := []navItem{
		{Href: "/", Icon: iconGauge, Label: "Dashboard"},
		{Href: "/terminal", Icon: iconTerm, Label: "Terminal"},
		{Href: "/shortcuts", Icon: iconShortcut, Label: "Atajos"},
		{Href: "/tokens", Icon: iconKey, Label: "Tokens"},
		{Href: "/connections", Icon: iconConn, Label: "Conexiones"},
		{Href: "/tunnels", Icon: iconGlobe, Label: "Tuneles"},
		{Href: "/secrets", Icon: iconLock, Label: "Secretos"},
		{Href: "/downloads", Icon: iconDownload, Label: "Descargas"},
		{Href: "/processes", Icon: iconProcess, Label: "Procesos"},
		{Href: "/taste", Icon: iconTaste, Label: "Taste"},
		{Href: "/connect", Icon: iconPlug, Label: "Conectar"},
		{Href: "/modules", Icon: iconModules, Label: "Modulos"},
	}
	title := "Dashboard"
	if r.URL.Path == "/account" {
		title = "Cuenta"
	}
	_, user, _ := a.store.sessionUserInfo(a.sessionToken(r))
	for i := range items {
		if r.URL.Path == items[i].Href || (items[i].Href == "/modules" && strings.HasPrefix(r.URL.Path, "/modules/")) {
			items[i].Active = true
			title = items[i].Label
		}
	}
	sidebar := renderTemplate("sidebar", map[string]any{
		"Brand": template.HTML(a.brandSized(120)), "Items": items,
		"AppName": a.appName(),
		"Version": displayVersion(), "Title": title,
		"User":       user,
		"IconUser":   template.HTML(iconUser),
		"IconLogout": template.HTML(iconLogout),
		"IconMenu":   template.HTML(iconMenu),
		"IconMoon":   template.HTML(iconMoon),
	})
	return sidebar + confirmDialogHTML(a.csrfToken(r)) + appJSTag()
}

func confirmDialogHTML(csrf string) string {
	return renderTemplate("confirm", map[string]any{
		"CSRF": csrf, "IconX": template.HTML(iconX),
	})
}

// publicPage: tarjeta centrada tipo login para paginas sin sesion y
// autorizacion OAuth. inner va en la columna derecha.
func (a *app) publicPage(r *http.Request, title, inner string) string {
	return a.pageHeadClass(r, title, "login-page") +
		renderTemplate("public", map[string]any{
			"Brand":    template.HTML(a.loginBrandHTML()),
			"Inner":    template.HTML(inner),
			"IconMoon": template.HTML(iconMoon),
		}) + appJSTag() + `</body></html>`
}
