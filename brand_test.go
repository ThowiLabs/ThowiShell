package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pngMinimo: cabecera PNG valida + relleno (la validacion es por
// magic bytes, no se decodifica la imagen).
var pngMinimo = append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, []byte("icono-de-prueba")...)

func escribirIcono(t *testing.T, nombre string, body []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), nombre)
	if err := os.WriteFile(p, body, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestAppNameIconConfigPrecedencia(t *testing.T) {
	dir := t.TempDir()
	env := filepath.Join(dir, ".env")
	_ = os.WriteFile(env, []byte("APP_NAME=Del Env\nAPP_ICON=/del/env.png\n"), 0o600)

	cfg, err := loadConfig([]string{"-env", env})
	if err != nil || cfg.AppName != "Del Env" || cfg.AppIcon != "/del/env.png" {
		t.Fatalf("desde .env: %+v %v", cfg, err)
	}
	t.Setenv("APP_NAME", "Del Entorno")
	t.Setenv("APP_ICON", "/del/entorno.png")
	cfg, _ = loadConfig([]string{"-env", env})
	if cfg.AppName != "Del Entorno" || cfg.AppIcon != "/del/entorno.png" {
		t.Fatalf("entorno debe ganar al .env: %+v", cfg)
	}
	cfg, _ = loadConfig([]string{"-env", env, "-app-name", "Del Argumento", "-app-icon", "/del/arg.png"})
	if cfg.AppName != "Del Argumento" || cfg.AppIcon != "/del/arg.png" {
		t.Fatalf("argumento debe ganar: %+v", cfg)
	}
	t.Setenv("APP_NAME", "")
	t.Setenv("APP_ICON", "")
	cfg, _ = loadConfig([]string{"-env", filepath.Join(dir, "nope")})
	if cfg.AppName != "ThowiShell" || cfg.AppIcon != "" {
		t.Fatalf("defecto: %+v", cfg)
	}
	if got := sanitizeAppName("  Mi\n\tShell   Nueva "); got != "Mi Shell Nueva" {
		t.Fatalf("sanitize: %q", got)
	}
	if got := sanitizeAppName(strings.Repeat("a", 200)); len([]rune(got)) != appNameMaxRunes {
		t.Fatalf("tope de nombre: %d runas", len([]rune(got)))
	}
}

func TestAppNameIconInstall(t *testing.T) {
	o, err := parseInstallArgs([]string{"--install", "--app-name=Mi Shell",
		"--app-icon=/opt/icono.png"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Env["APP_NAME"] != "Mi Shell" || o.Env["APP_ICON"] != "/opt/icono.png" {
		t.Fatalf("install debe guardar APP_NAME/APP_ICON en el .env: %v", o.Env)
	}
	// --env pisa al nombrado, como el resto de parametros.
	o, err = parseInstallArgs([]string{"--install", "--app-name=Nombrado",
		"--env", "APP_NAME=DeEnv"})
	if err != nil || o.Env["APP_NAME"] != "DeEnv" {
		t.Fatalf("--env debe pisar: %v %v", o.Env, err)
	}
	merged := mergeDotEnv("USER=Viejo\n", o.EnvKeys, o.Env)
	if !strings.Contains(merged, "APP_NAME=DeEnv") {
		t.Fatalf(".env fusionado mal:\n%s", merged)
	}
}

func TestLoadAppIconValidos(t *testing.T) {
	casos := map[string][]byte{
		"icono.png":  pngMinimo,
		"icono.ico":  {0, 0, 1, 0, 1, 0},
		"icono.svg":  []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"></svg>`),
		"icono.webp": []byte("RIFF\x04\x00\x00\x00WEBP"),
		"icono.jpg":  {0xff, 0xd8, 0xff, 0xe0},
		"icono.JPEG": {0xff, 0xd8, 0xff, 0xe0},
	}
	for nombre, body := range casos {
		ic, err := loadAppIcon(escribirIcono(t, nombre, body))
		if err != nil || ic == nil || !bytes.Equal(ic.body, body) || ic.ctype == "" {
			t.Fatalf("%s: %+v %v", nombre, ic, err)
		}
	}
	if ic, err := loadAppIcon(""); ic != nil || err != nil {
		t.Fatalf("vacio = sin icono: %+v %v", ic, err)
	}
}

func TestLoadAppIconInvalidos(t *testing.T) {
	grande := append(append([]byte{}, pngMinimo...), make([]byte, appIconMaxBytes)...)
	casos := map[string]string{
		"extension": escribirIcono(t, "icono.gif", pngMinimo),
		"magic":     escribirIcono(t, "icono.png", []byte("esto no es un png")),
		"vacio":     escribirIcono(t, "icono.png", nil),
		"grande":    escribirIcono(t, "icono.png", grande),
		"svg-falso": escribirIcono(t, "icono.svg", []byte("<html></html>")),
		"svg-entidad": escribirIcono(t, "icono.svg",
			[]byte(`<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY x "y">]><svg></svg>`)),
		"no-existe": filepath.Join(t.TempDir(), "nope.png"),
		"directorio": func() string {
			d := filepath.Join(t.TempDir(), "carpeta.png")
			_ = os.Mkdir(d, 0o755)
			return d
		}(),
	}
	for nombre, ruta := range casos {
		if ic, err := loadAppIcon(ruta); err == nil || ic != nil {
			t.Fatalf("%s debio fallar: %+v %v", nombre, ic, err)
		}
	}
	// Symlink a un icono valido: rechazado igual.
	real := escribirIcono(t, "real.png", pngMinimo)
	enlace := filepath.Join(t.TempDir(), "enlace.png")
	if err := os.Symlink(real, enlace); err == nil {
		if ic, err := loadAppIcon(enlace); err == nil || ic != nil {
			t.Fatalf("symlink debio fallar: %+v %v", ic, err)
		}
	}
}

// Login, favicon, manifest y OAuth con nombre/icono propios.
func TestMarcaEnLoginFaviconYManifest(t *testing.T) {
	icono := escribirIcono(t, "icono.png", pngMinimo)
	a, srv := testApp(t)
	// testApp ya levanto el servidor con el mismo *app: ajustar
	// cfg antes de la primera peticion basta (icono se carga una
	// vez, al primer uso).
	a.cfg.AppName = "Mi Shell <b>"
	a.cfg.AppIcon = icono

	resp, err := http.Get(srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	html := string(body)
	for _, want := range []string{
		"<title>Entrar · Mi Shell &lt;b&gt;</title>",
		"<strong>Mi Shell &lt;b&gt;</strong>",
		`rel="icon" type="image/png" href="/favicon.ico?v=`,
		`src="/favicon.ico?v=`,
		`"name":"Mi Shell \u003cb\u003e"`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("login sin %q:\n%s", want, html)
		}
	}
	if strings.Contains(html, "<strong>ThowiShell</strong>") {
		t.Fatal("login sigue con el nombre por defecto")
	}

	resp, err = http.Get(srv.URL + "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	fav, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(fav, pngMinimo) ||
		resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("favicon personalizado mal: %d %q %v", resp.StatusCode,
			resp.Header.Get("Content-Type"), fav)
	}
	// ETag: segunda peticion condicional = 304.
	req, _ := http.NewRequest("GET", srv.URL+"/favicon.ico", nil)
	req.Header.Set("If-None-Match", resp.Header.Get("ETag"))
	resp2, err := http.DefaultClient.Do(req)
	if err != nil || resp2.StatusCode != http.StatusNotModified {
		t.Fatalf("favicon ETag: %v %v", resp2, err)
	}
	resp2.Body.Close()

	resp, err = http.Get(srv.URL + "/site.webmanifest")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	var man map[string]any
	if err := json.Unmarshal(raw, &man); err != nil || man["name"] != "Mi Shell <b>" {
		t.Fatalf("manifest mal: %s %v", raw, err)
	}

	resp, err = http.Get(srv.URL + "/.well-known/oauth-protected-resource")
	if err != nil {
		t.Fatal(err)
	}
	raw, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(raw), `"resource_name":"Mi Shell \u003cb\u003e"`) &&
		!strings.Contains(string(raw), `"resource_name": "Mi Shell`) {
		t.Fatalf("oauth resource_name mal: %s", raw)
	}
}

func TestMarcaInvalidaFallbackYDefecto(t *testing.T) {
	a, srv := testApp(t)
	a.cfg.AppIcon = filepath.Join(t.TempDir(), "no-existe.png")
	resp, err := http.Get(srv.URL + "/favicon.ico")
	if err != nil {
		t.Fatal(err)
	}
	fav, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !bytes.Equal(fav, faviconICO) {
		t.Fatalf("icono invalido debe servir el defecto: %d", resp.StatusCode)
	}
	resp, err = http.Get(srv.URL + "/login")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(body), "<title>Entrar · ThowiShell</title>") ||
		!strings.Contains(string(body), "<strong>ThowiShell</strong>") {
		t.Fatal("sin APP_NAME el login debe seguir ThowiShell")
	}
	// Manifest por defecto: el embebido tal cual.
	rec := httptest.NewRecorder()
	a.manifestHandler(rec, httptest.NewRequest("GET", "/site.webmanifest", nil))
	if !bytes.Equal(rec.Body.Bytes(), siteManifest) {
		t.Fatal("manifest por defecto debe ser el embebido")
	}
}
