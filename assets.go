package main

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"net/http"
	"strings"
)

// Logo oficial y favicons: archivos estaticos embebidos con go:embed
// (binario 100% estatico, sin archivos externos) y servidos desde
// /assets/... Nunca base64 en el HTML: se veria feo y no cachea.

//go:embed assets/logo.png
var logoPNG []byte

//go:embed assets/logo-512.png
var logo512PNG []byte

//go:embed assets/logo-512.webp
var logo512WebP []byte

//go:embed assets/logo-192.png
var logo192PNG []byte

//go:embed assets/logo-192.webp
var logo192WebP []byte

// Avatar del dropdown de usuario (gatito morado circular).

//go:embed assets/avatar-96.png
var avatar96PNG []byte

//go:embed assets/avatar-96.webp
var avatar96WebP []byte

//go:embed assets/avatar-192.png
var avatar192PNG []byte

//go:embed assets/avatar-192.webp
var avatar192WebP []byte

//go:embed assets/apple-touch-icon.png
var appleTouchIcon []byte

//go:embed assets/favicon-32.png
var favicon32 []byte

//go:embed assets/favicon-16.png
var favicon16 []byte

//go:embed assets/favicon.ico
var faviconICO []byte

//go:embed assets/site.webmanifest
var siteManifest []byte

//go:embed assets/app.css
var appCSS []byte

//go:embed assets/app.js
var appJS []byte

//go:embed assets/dashboard.js
var dashboardJS []byte

//go:embed assets/processes.js
var processesJS []byte

//go:embed assets/speedtest.js
var speedtestJS []byte

type staticAsset struct {
	body  []byte
	ctype string
	etag  string
}

var staticAssets = map[string]staticAsset{}

func init() {
	add := func(name string, body []byte, ctype string) {
		sum := sha256.Sum256(body)
		staticAssets[name] = staticAsset{body, ctype, `"` + hex.EncodeToString(sum[:8]) + `"`}
	}
	add("logo.png", logoPNG, "image/png")
	add("logo-512.png", logo512PNG, "image/png")
	add("logo-512.webp", logo512WebP, "image/webp")
	add("logo-192.png", logo192PNG, "image/png")
	add("logo-192.webp", logo192WebP, "image/webp")
	add("avatar-96.png", avatar96PNG, "image/png")
	add("avatar-96.webp", avatar96WebP, "image/webp")
	add("avatar-192.png", avatar192PNG, "image/png")
	add("avatar-192.webp", avatar192WebP, "image/webp")
	add("apple-touch-icon.png", appleTouchIcon, "image/png")
	add("favicon-32.png", favicon32, "image/png")
	add("favicon-16.png", favicon16, "image/png")
	add("favicon.ico", faviconICO, "image/x-icon")
	add("site.webmanifest", siteManifest, "application/manifest+json")
	// terminal.js con hash en la URL: sin esto el navegador cachea
	// el JS un dia y un arreglo del cliente no llega al recargar.
	add("terminal.js", terminalJS, "text/javascript; charset=utf-8")
	add("app.css", appCSS, "text/css; charset=utf-8")
	add("app.js", appJS, "text/javascript; charset=utf-8")
	add("dashboard.js", dashboardJS, "text/javascript; charset=utf-8")
	add("processes.js", processesJS, "text/javascript; charset=utf-8")
	add("speedtest.js", speedtestJS, "text/javascript; charset=utf-8")
}

// assetURL lleva ?v=<hash> para poder cachear un ano como immutable:
// si el logo cambia, cambia la URL.
func assetURL(name string) string {
	if a, ok := staticAssets[name]; ok {
		return "/assets/" + name + "?v=" + strings.Trim(a.etag, `"`)
	}
	return "/assets/" + name
}

func serveStaticAsset(name string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		a, ok := staticAssets[name]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", a.ctype)
		w.Header().Set("ETag", a.etag)
		if name == "site.webmanifest" {
			w.Header().Set("Cache-Control", "public, max-age=86400")
		} else {
			w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
		}
		if r.Header.Get("If-None-Match") == a.etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(a.body)
	}
}

// robots.txt: panel privado, nada que indexar.
func robotsTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write([]byte("User-agent: *\nDisallow: /\n"))
}
