package main

import (
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateTunnelOptions(t *testing.T) {
	ok, err := validateTunnelOptions(tunnelOptions{
		HTTPHostHeader: "miapp.local:3000", NoTLSVerify: true,
		ExtraHeaders: map[string]string{"x-api-key": "abc", "X-Custom": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !ok.OriginHTTPS {
		t.Fatal("no_tls_verify debe implicar origin_https")
	}
	if ok.ExtraHeaders["X-Api-Key"] != "abc" {
		t.Fatalf("cabeceras no canonizadas: %v", ok.ExtraHeaders)
	}
	for _, bad := range []tunnelOptions{
		{HTTPHostHeader: "https://miapp.local"},
		{HTTPHostHeader: "miapp.local/ruta"},
		{HTTPHostHeader: "miapp.local:99999"},
		{HTTPHostHeader: "mal host"},
		{ExtraHeaders: map[string]string{"Host": "x"}},
		{ExtraHeaders: map[string]string{"X-Forwarded-For": "1.2.3.4"}},
		{ExtraHeaders: map[string]string{"Content-Length": "5"}},
		{ExtraHeaders: map[string]string{"X-Ok": "a\r\nInjected: 1"}},
		{ExtraHeaders: map[string]string{"X-Ok": "1", "x-ok": "2"}},
		{ExtraHeaders: map[string]string{"Mal Nombre": "1"}},
	} {
		if _, err := validateTunnelOptions(bad); err == nil {
			t.Fatalf("debio rechazar %+v", bad)
		}
	}
}

func TestParseExtraHeadersText(t *testing.T) {
	got, err := parseExtraHeadersText("X-Uno: 1\n\nAuthorization: Bearer x:y\n")
	if err != nil || got["X-Uno"] != "1" || got["Authorization"] != "Bearer x:y" {
		t.Fatalf("parse: %v %v", got, err)
	}
	if _, err := parseExtraHeadersText("sin dos puntos"); err == nil {
		t.Fatal("linea sin ':' debe fallar")
	}
	if got, err := parseExtraHeadersText("  \n"); err != nil || got != nil {
		t.Fatalf("vacio: %v %v", got, err)
	}
}

func TestTunnelOriginProxyHostYCabeceras(t *testing.T) {
	var seenHost, seenKey, seenProto, seenFwdHost string
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenHost, seenKey = r.Host, r.Header.Get("X-Api-Key")
		seenProto, seenFwdHost = r.Header.Get("X-Forwarded-Proto"), r.Header.Get("X-Forwarded-Host")
		fmt.Fprint(w, "ok")
	}))
	defer origin.Close()
	var port int
	fmt.Sscanf(origin.URL, "http://127.0.0.1:%d", &port)
	addr, closeProxy, err := startTunnelOriginProxy(tunnelRow{Port: port, HTTPHostHeader: "miapp.local",
		ExtraHeaders: map[string]string{"X-Api-Key": "secreto"}})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	req, _ := http.NewRequest("GET", "http://"+addr+"/", nil)
	req.Host = "publico.example"
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "ok" || seenHost != "miapp.local" || seenKey != "secreto" ||
		seenProto != "https" || seenFwdHost != "publico.example" {
		t.Fatalf("proxy: body=%s host=%s key=%s proto=%s fwdhost=%s", body, seenHost, seenKey, seenProto, seenFwdHost)
	}
}

func TestTunnelOriginProxyHTTPSNoTLSVerify(t *testing.T) {
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "tls-ok:"+r.Host)
	}))
	defer origin.Close()
	var port int
	fmt.Sscanf(origin.URL, "https://127.0.0.1:%d", &port)
	// Sin no_tls_verify el certificado autofirmado se rechaza.
	addr, closeProxy, err := startTunnelOriginProxy(tunnelRow{Port: port, OriginHTTPS: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	closeProxy()
	if res.StatusCode != http.StatusBadGateway {
		t.Fatalf("sin no_tls_verify esperaba 502, got %d", res.StatusCode)
	}
	addr, closeProxy, err = startTunnelOriginProxy(tunnelRow{Port: port, NoTLSVerify: true, HTTPHostHeader: "seguro.local"})
	if err != nil {
		t.Fatal(err)
	}
	defer closeProxy()
	res, err = http.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if string(body) != "tls-ok:seguro.local" {
		t.Fatalf("con no_tls_verify: %s", body)
	}
}

func TestTunnelOptionsPersistenciaYMigracion(t *testing.T) {
	// BD vieja sin columnas avanzadas: abre, migra y la fila
	// queda sin ajustes.
	path := filepath.Join(t.TempDir(), "vieja.db")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE tunnels (id INTEGER PRIMARY KEY, name TEXT NOT NULL, port INTEGER NOT NULL, proxy TEXT NOT NULL, url TEXT NOT NULL DEFAULT '', desired INTEGER NOT NULL DEFAULT 1, created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, provider TEXT NOT NULL DEFAULT 'gradio');
		INSERT INTO tunnels(name,port,proxy,desired,created,expires,provider) VALUES('viejo',8080,'p',0,123,0,'gradio')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.listTunnels()
	if err != nil || len(rows) != 1 || rows[0].options().active() {
		t.Fatalf("fila vieja: %+v %v", rows, err)
	}
	id, err := st.insertTunnelProviderOpts("nuevo", 3000, "proxyx", 0, providerCloudflared, tunnelOptions{
		HTTPHostHeader: "miapp.local", NoTLSVerify: true,
		ExtraHeaders: map[string]string{"X-Api-Key": "abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.tunnelByID(id)
	if err != nil {
		t.Fatal(err)
	}
	if row.HTTPHostHeader != "miapp.local" || !row.OriginHTTPS || !row.NoTLSVerify ||
		row.ExtraHeaders["X-Api-Key"] != "abc" {
		t.Fatalf("ajustes no persistieron: %+v", row)
	}
}

func TestCloudflaredArgsAvanzados(t *testing.T) {
	args := strings.Join(cloudflaredArgs("127.0.0.1:9999", tunnelOptions{
		HTTPHostHeader: "miapp.local", NoTLSVerify: true}), " ")
	for _, want := range []string{"--url http://127.0.0.1:9999", "--http-host-header miapp.local", "--no-tls-verify"} {
		if !strings.Contains(args, want) {
			t.Fatalf("args %q sin %q", args, want)
		}
	}
	plain := strings.Join(cloudflaredArgs("127.0.0.1:9999", tunnelOptions{}), " ")
	if strings.Contains(plain, "http-host-header") || strings.Contains(plain, "no-tls") {
		t.Fatalf("sin ajustes no debe llevar flags: %q", plain)
	}
}

func TestPanelAvanzadoExpandible(t *testing.T) {
	req := httptest.NewRequest("GET", "/tunnels", nil)
	html := advancedTunnelFields(req)
	for _, want := range []string{`<details class="advanced">`, "<summary>Avanzado</summary>",
		`name="http_host_header"`, `name="origin_https"`, `name="no_tls_verify"`, `name="extra_headers"`} {
		if !strings.Contains(html, want) {
			t.Fatalf("panel sin %q: %s", want, html)
		}
	}
	req = httptest.NewRequest("POST", "/tunnels", strings.NewReader("http_host_header=miapp.local"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if html := advancedTunnelFields(req); !strings.Contains(html, `<details class="advanced" open>`) ||
		!strings.Contains(html, `value="miapp.local"`) {
		t.Fatalf("con valores debe abrir y conservar: %s", html)
	}
}
