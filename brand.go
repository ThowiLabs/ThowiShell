package main

// Marca configurable de la instancia: APP_NAME y APP_ICON (.env,
// entorno o --app-name/--app-icon; ver loadConfig e install.go).
// Sin configurar, todo queda como siempre: ThowiShell y su logo.
// Un icono invalido nunca tumba el arranque: se avisa en el log y
// se usa el favicon/logo por defecto.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	defaultAppName = "ThowiShell"
	// appIconMaxBytes: tope del icono personalizado (2 MiB). Un
	// favicon/logo no necesita mas y se carga entero en memoria.
	appIconMaxBytes = 2 << 20
	appNameMaxRunes = 80
)

// sanitizeAppName limpia el nombre visible: sin controles ni
// saltos de linea, espacios colapsados y tope de longitud. Vacio
// tras limpiar = nombre por defecto.
func sanitizeAppName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if utf8.RuneCountInString(s) > appNameMaxRunes {
		s = strings.TrimSpace(string([]rune(s)[:appNameMaxRunes]))
	}
	if s == "" {
		return defaultAppName
	}
	return s
}

// appName es el nombre visible de esta instancia (defecto
// ThowiShell tambien para app construida a mano en tests).
func (a *app) appName() string {
	if a == nil {
		return defaultAppName
	}
	return sanitizeAppName(a.cfg.AppName)
}

// brandText sustituye el nombre por defecto en textos ya escritos
// (descripciones de pagina, etc.) por el de la instancia.
func (a *app) brandText(s string) string {
	if name := a.appName(); name != defaultAppName {
		return strings.ReplaceAll(s, defaultAppName, name)
	}
	return s
}

type appIcon struct {
	body  []byte
	ctype string
	etag  string // con comillas, listo para la cabecera ETag
}

// url del icono personalizado: la ruta clasica /favicon.ico con
// hash para cachear sin servir uno viejo al cambiar el archivo.
func (ic *appIcon) url() string {
	return "/favicon.ico?v=" + strings.Trim(ic.etag, `"`)
}

var appIconTypes = map[string]string{
	".png":  "image/png",
	".ico":  "image/x-icon",
	".svg":  "image/svg+xml",
	".webp": "image/webp",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
}

// loadAppIcon lee y valida el icono de APP_ICON. Ruta vacia =
// sin icono personalizado (nil, nil). Validacion: extension de
// imagen conocida, archivo regular (nunca symlink ni FIFO ni
// dispositivo), entre 1 byte y 2 MiB, y contenido acorde a la
// extension (magic bytes; en SVG, documento svg sin entidades).
func loadAppIcon(path string) (*appIcon, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, nil
	}
	ctype, ok := appIconTypes[strings.ToLower(filepath.Ext(path))]
	if !ok {
		return nil, fmt.Errorf("extension no soportada (png, ico, svg, webp, jpg o jpeg)")
	}
	f, err := openIconFile(path)
	if err != nil && !filepath.IsAbs(path) {
		// Relativa que no esta en el directorio de trabajo: se
		// busca junto al binario, como el .env y ./data.
		if alt := filepath.Join(exeDir(), path); alt != path {
			if f2, err2 := openIconFile(alt); err2 == nil {
				f, err = f2, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("no es un archivo regular")
	}
	if info.Size() == 0 {
		return nil, fmt.Errorf("archivo vacio")
	}
	if info.Size() > appIconMaxBytes {
		return nil, fmt.Errorf("supera el maximo de %d bytes (2 MiB)", appIconMaxBytes)
	}
	body, err := io.ReadAll(io.LimitReader(f, appIconMaxBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > appIconMaxBytes {
		return nil, fmt.Errorf("supera el maximo de %d bytes (2 MiB)", appIconMaxBytes)
	}
	if err := validateIconContent(ctype, body); err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	return &appIcon{body: body, ctype: ctype,
		etag: `"` + hex.EncodeToString(sum[:8]) + `"`}, nil
}

func validateIconContent(ctype string, body []byte) error {
	switch ctype {
	case "image/png":
		if !bytes.HasPrefix(body, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
			return fmt.Errorf("el contenido no es un PNG")
		}
	case "image/x-icon":
		if !bytes.HasPrefix(body, []byte{0, 0, 1, 0}) {
			return fmt.Errorf("el contenido no es un ICO")
		}
	case "image/webp":
		if len(body) < 12 || string(body[:4]) != "RIFF" || string(body[8:12]) != "WEBP" {
			return fmt.Errorf("el contenido no es un WebP")
		}
	case "image/jpeg":
		if !bytes.HasPrefix(body, []byte{0xff, 0xd8, 0xff}) {
			return fmt.Errorf("el contenido no es un JPEG")
		}
	case "image/svg+xml":
		s := strings.TrimSpace(strings.TrimPrefix(string(body), "\ufeff"))
		lower := strings.ToLower(s)
		if !strings.Contains(lower, "<svg") ||
			!(strings.HasPrefix(lower, "<svg") || strings.HasPrefix(lower, "<?xml") ||
				strings.HasPrefix(lower, "<!doctype svg")) {
			return fmt.Errorf("el contenido no es un SVG")
		}
		// Sin entidades declaradas: nada de expansion tipo
		// billion-laughs al abrirlo como documento.
		if strings.Contains(lower, "<!entity") {
			return fmt.Errorf("SVG con entidades no permitido")
		}
	}
	return nil
}

// brandIcon carga el icono personalizado una sola vez; si
// APP_ICON es invalido avisa en el log y devuelve nil (defecto).
func (a *app) brandIcon() *appIcon {
	a.iconOnce.Do(func() {
		ic, err := loadAppIcon(a.cfg.AppIcon)
		if err != nil {
			log.Printf("APP_ICON %q invalido, se usa el icono por defecto: %v",
				strings.TrimSpace(a.cfg.AppIcon), err)
			return
		}
		a.icon = ic
	})
	return a.icon
}

// faviconHandler sirve /favicon.ico: el icono personalizado si
// hay uno valido, si no el embebido de siempre.
func (a *app) faviconHandler(w http.ResponseWriter, r *http.Request) {
	ic := a.brandIcon()
	if ic == nil {
		serveStaticAsset("favicon.ico")(w, r)
		return
	}
	h := w.Header()
	h.Set("Content-Type", ic.ctype)
	h.Set("ETag", ic.etag)
	h.Set("Cache-Control", "public, max-age=86400")
	h.Set("X-Content-Type-Options", "nosniff")
	// Un SVG abierto como documento podria ejecutar script en
	// este origen: sandbox lo deja como imagen inerte.
	h.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	if r.Header.Get("If-None-Match") == ic.etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write(ic.body)
}

// manifestHandler sirve site.webmanifest con el nombre e icono
// de la instancia; sin personalizar, el embebido tal cual.
func (a *app) manifestHandler(w http.ResponseWriter, r *http.Request) {
	ic := a.brandIcon()
	if ic == nil && a.appName() == defaultAppName {
		serveStaticAsset("site.webmanifest")(w, r)
		return
	}
	icons := []map[string]string{
		{"src": "/assets/logo-192.png", "sizes": "192x192", "type": "image/png", "purpose": "any"},
		{"src": "/assets/logo-512.png", "sizes": "512x512", "type": "image/png", "purpose": "any"},
		{"src": "/assets/logo-192.webp", "sizes": "192x192", "type": "image/webp", "purpose": "any"},
		{"src": "/assets/logo-512.webp", "sizes": "512x512", "type": "image/webp", "purpose": "any"},
	}
	if ic != nil {
		icons = []map[string]string{
			{"src": ic.url(), "sizes": "any", "type": ic.ctype, "purpose": "any"},
		}
	}
	body, _ := json.Marshal(map[string]any{
		"name":             a.appName(),
		"short_name":       a.appName(),
		"description":      a.brandText("Terminal web resiliente y servidor MCP en un solo binario para Linux y Windows."),
		"lang":             "es",
		"start_url":        "/",
		"scope":            "/",
		"display":          "standalone",
		"theme_color":      "#6750a4",
		"background_color": "#141218",
		"icons":            icons,
	})
	h := w.Header()
	h.Set("Content-Type", "application/manifest+json")
	h.Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(body)
}
