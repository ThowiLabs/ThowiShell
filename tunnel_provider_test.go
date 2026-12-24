package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeTunnelManager: sesiones falsas por proveedor (error si esta
// en fallos; si no, publica una URL falsa y bloquea hasta cancelar).
func fakeTunnelManager(t *testing.T, fallos map[string]error) (*tunnelManager, int) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	var port int
	if _, err := fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	m := newTunnelManager(st)
	m.sessionFn = func(ctx context.Context, row tunnelRow, local string, onURL func(string)) error {
		if err := fallos[row.Provider]; err != nil {
			return err
		}
		onURL("https://fake-" + row.Provider + ".example")
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(m.closeAll)
	return m, port
}

func TestNormalizeTunnelProvider(t *testing.T) {
	for raw, want := range map[string]string{
		"": "gradio", "gradio": "gradio", " GRADIO ": "gradio",
		"cloudflared": "cloudflared", "cloudflare": "cloudflared",
	} {
		if got, err := normalizeTunnelProvider(raw, false); err != nil || got != want {
			t.Fatalf("normalize(%q) = %q, %v; quiero %q", raw, got, err, want)
		}
	}
	if got, err := normalizeTunnelProvider("auto", true); err != nil || got != "auto" {
		t.Fatalf("auto permitido: %q %v", got, err)
	}
	if _, err := normalizeTunnelProvider("auto", false); err == nil {
		t.Fatal("auto no debe guardarse como proveedor concreto")
	}
	if _, err := normalizeTunnelProvider("ngrok", true); err == nil {
		t.Fatal("proveedor desconocido debe fallar")
	}
}

func TestMigracionProviderTunelesViejos(t *testing.T) {
	// BD con el esquema anterior (sin provider): la fila vieja
	// queda gradio, deseada y listable tras abrir con el nuevo.
	path := filepath.Join(t.TempDir(), "vieja.db")
	db, err := sql.Open("sqlite", sqliteDSN(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE tunnels (id INTEGER PRIMARY KEY, name TEXT NOT NULL, port INTEGER NOT NULL, proxy TEXT NOT NULL, url TEXT NOT NULL DEFAULT '', desired INTEGER NOT NULL DEFAULT 1, created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0);
		INSERT INTO tunnels(name,port,proxy,url,desired,created,expires) VALUES('viejo',8080,'proxyviejo','https://abc.gradio.live',1,123,0)`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	st, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rows, err := st.listTunnels()
	if err != nil || len(rows) != 1 {
		t.Fatalf("listTunnels tras migracion: %+v %v", rows, err)
	}
	if rows[0].Provider != providerGradio || !rows[0].Desired || rows[0].URL != "https://abc.gradio.live" {
		t.Fatalf("fila vieja debe quedar gradio y deseada: %+v", rows[0])
	}
	// Reabrir (segundo arranque) no rompe ni cambia el proveedor.
	st.Close()
	st2, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	row, err := st2.tunnelByID(rows[0].ID)
	if err != nil || row.Provider != providerGradio {
		t.Fatalf("segundo arranque: %+v %v", row, err)
	}
}

func TestAutoFallbackAlOtroProveedor(t *testing.T) {
	m, port := fakeTunnelManager(t, map[string]error{
		providerGradio: errors.New("gradio caido"),
	})
	m.autoOrderFn = func(context.Context) []string {
		return []string{providerGradio, providerCloudflared}
	}
	row, err := m.createProvider("demo", port, -1, providerAuto)
	if err != nil {
		t.Fatalf("auto debia caer a cloudflared: %v", err)
	}
	if row.Provider != providerCloudflared || row.Status != "activo" ||
		row.URL != "https://fake-cloudflared.example" {
		t.Fatalf("fila auto inesperada: %+v", row)
	}
	// La fila guarda el concreto, nunca "auto".
	stored, _ := m.store.tunnelByID(row.ID)
	if stored.Provider != providerCloudflared {
		t.Fatalf("provider guardado: %+v", stored)
	}
	if list := m.list(); len(list) != 1 || list[0].Provider != providerCloudflared {
		t.Fatalf("tunnel_list debe traer provider: %+v", list)
	}
}

func TestAutoPrimeroSanoNoPruebaElOtro(t *testing.T) {
	m, port := fakeTunnelManager(t, nil)
	m.autoOrderFn = func(context.Context) []string {
		return []string{providerCloudflared, providerGradio}
	}
	row, err := m.createProvider("demo", port, -1, providerAuto)
	if err != nil || row.Provider != providerCloudflared {
		t.Fatalf("auto con cloudflared primero: %+v %v", row, err)
	}
}

func TestAutoAmbosFallan(t *testing.T) {
	m, port := fakeTunnelManager(t, map[string]error{
		providerGradio:      errors.New("sin gradio"),
		providerCloudflared: errors.New("sin cloudflared"),
	})
	m.autoOrderFn = func(context.Context) []string {
		return []string{providerGradio, providerCloudflared}
	}
	row, err := m.createProvider("demo", port, -1, providerAuto)
	if err == nil || !strings.Contains(err.Error(), "sin gradio") ||
		!strings.Contains(err.Error(), "sin cloudflared") {
		t.Fatalf("error auto debe nombrar ambos: %v", err)
	}
	if row.Status != "detenido" || row.Desired {
		t.Fatalf("fila fallida detenida y no deseada: %+v", row)
	}
}

func TestCreateProvidersRespaldo(t *testing.T) {
	m, port := fakeTunnelManager(t, nil)
	rows, err := m.createProviders("demo", port, -1,
		[]string{"gradio", "cloudflare", "gradio"}) // alias + duplicado
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Provider != providerGradio ||
		rows[1].Provider != providerCloudflared {
		t.Fatalf("providers[] debe crear dos, uno por proveedor: %+v", rows)
	}
	if rows[0].Port != port || rows[1].Port != port || rows[0].URL == rows[1].URL {
		t.Fatalf("mismo puerto, URLs distintas: %+v", rows)
	}
	if _, err := m.createProviders("x", port, -1, nil); err == nil {
		t.Fatal("providers vacio debe fallar")
	}
	if _, err := m.createProviders("x", port, -1, []string{"ngrok"}); err == nil {
		t.Fatal("proveedor invalido en providers debe fallar")
	}
	if _, err := m.createProvider("x", port, -1, "ngrok"); err == nil {
		t.Fatal("provider invalido debe fallar")
	}
	if got := m.list(); len(got) != 2 {
		t.Fatalf("los invalidos no crean filas: %+v", got)
	}
}

func TestCreateProvidersUnoFallaOtroQueda(t *testing.T) {
	m, port := fakeTunnelManager(t, map[string]error{
		providerCloudflared: errors.New("cloudflared no arranca"),
	})
	rows, err := m.createProviders("demo", port, -1, []string{"gradio", "cloudflared"})
	if err != nil {
		t.Fatalf("con uno vivo no hay error: %v", err)
	}
	if len(rows) != 2 || rows[0].Status != "activo" ||
		rows[1].Status != "detenido" || rows[1].Error == "" {
		t.Fatalf("respaldo parcial: %+v", rows)
	}
}

func TestClassifyProbeCloudflared(t *testing.T) {
	gradio404 := []byte("<title>No interface is running</title>")
	// La marca de Gradio NO marca caido un cloudflared.
	if classifyProbeProvider(providerCloudflared, 404, gradio404) != probeOK {
		t.Fatal("cloudflared con marca gradio debe contar vivo")
	}
	if classifyProbeProvider(providerCloudflared, 404, []byte("404 propio")) != probeOK {
		t.Fatal("404 del servicio local es vivo")
	}
	if classifyProbeProvider(providerCloudflared, 530, []byte("error 1033")) != probeRegistroPerdido {
		t.Fatal("530/1033 de Cloudflare es registro perdido")
	}
	if classifyProbeProvider(providerCloudflared, 502,
		[]byte("Cloudflare Tunnel error: bad gateway")) != probeRegistroPerdido {
		t.Fatal("502 de Cloudflare es registro perdido")
	}
	if classifyProbeProvider(providerCloudflared, 502, []byte("bad gateway propio")) != probeOK {
		t.Fatal("502 sin marca Cloudflare es del servicio local")
	}
	// Y al reves: un gradio no cae por errores de Cloudflare.
	if classifyProbeProvider(providerGradio, 530, []byte("error 1033")) != probeOK {
		t.Fatal("gradio con error cloudflare debe contar vivo")
	}
	if classifyProbeProvider(providerGradio, 404, gradio404) != probeGradio404 {
		t.Fatal("404 gradio sigue detectandose")
	}
	// Sonda cloudflared: pausa corta, sin desregistro de Gradio.
	l := &liveTunnel{provider: providerCloudflared, estado: "activo"}
	now := time.Now()
	l.registrarSonda(probeRegistroPerdido, now)
	if !l.registrarSonda(probeRegistroPerdido, now) {
		t.Fatal("dos sondas malas re-registran cloudflared")
	}
	if l.pausa != 2*time.Second || l.estado != "recuperando" {
		t.Fatalf("pausa cloudflared: %s estado %s", l.pausa, l.estado)
	}
}

func TestCloudflaredAssetYCollector(t *testing.T) {
	if a, err := cloudflaredAsset("linux", "amd64"); err != nil || a != "cloudflared-linux-amd64" {
		t.Fatalf("asset linux: %q %v", a, err)
	}
	if a, err := cloudflaredAsset("windows", "amd64"); err != nil || a != "cloudflared-windows-amd64.exe" {
		t.Fatalf("asset windows: %q %v", a, err)
	}
	if _, err := cloudflaredAsset("darwin", "arm64"); err == nil {
		t.Fatal("darwin sin asset gestionado debe fallar claro")
	}
	digest := strings.Repeat("ab", 32)
	rel := cloudflaredRelease{Assets: []cloudflaredReleaseAsset{{
		Name: "cloudflared-linux-amd64", Size: 100, Digest: "sha256:" + digest,
		BrowserDownloadURL: "https://github.com/cloudflare/cloudflared/releases/download/2026.1.0/cloudflared-linux-amd64",
	}}}
	asset, got, err := selectCloudflaredAsset(rel, "cloudflared-linux-amd64")
	if err != nil || got != digest || asset.Size != 100 {
		t.Fatalf("select asset: %+v %q %v", asset, got, err)
	}
	rel.Assets[0].BrowserDownloadURL = "https://evil.example/cloudflared"
	if _, _, err := selectCloudflaredAsset(rel, "cloudflared-linux-amd64"); err == nil {
		t.Fatal("URL de descarga fuera de github.com/cloudflare debe rechazarse")
	}
	rel.Assets[0].BrowserDownloadURL = "https://github.com/cloudflare/cloudflared/releases/download/x/cloudflared-linux-amd64"
	rel.Assets[0].Digest = "md5:abc"
	if _, _, err := selectCloudflaredAsset(rel, "cloudflared-linux-amd64"); err == nil {
		t.Fatal("digest no SHA-256 debe rechazarse")
	}
	// Collector: la URL puede llegar partida entre escrituras.
	c := newCloudflaredCollector()
	_, _ = c.Write([]byte("INF Your quick Tunnel has been created! https://demo-uno.trycloud"))
	_, _ = c.Write([]byte("flare.com listo\n"))
	select {
	case u := <-c.urlCh:
		if u != "https://demo-uno.trycloudflare.com" {
			t.Fatalf("URL collector: %q", u)
		}
	default:
		t.Fatal("collector no detecto la URL")
	}
}

func TestMCPTunnelCreateProvidersYPanel(t *testing.T) {
	a, srv := testApp(t)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer local.Close()
	var port int
	if _, err := fmt.Sscanf(local.URL, "http://127.0.0.1:%d", &port); err != nil {
		t.Fatal(err)
	}
	m := a.tm()
	m.sessionFn = func(ctx context.Context, row tunnelRow, _ string, onURL func(string)) error {
		onURL("https://fake-" + row.Provider + ".example")
		<-ctx.Done()
		return ctx.Err()
	}
	defer m.closeAll()
	// providers[] por MCP: lista con provider en cada fila.
	args, _ := json.Marshal(map[string]any{
		"port": port, "name": "demo", "providers": []string{"gradio", "cloudflared"},
	})
	content, isErr := a.callTool("tunnel_create", args)
	if isErr {
		t.Fatalf("tunnel_create providers: %+v", content)
	}
	var rows []tunnelRow
	if err := json.Unmarshal([]byte(content[0]["text"].(string)), &rows); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].Provider != "gradio" || rows[1].Provider != "cloudflared" {
		t.Fatalf("respuesta providers: %+v", rows)
	}
	// tunnel_list incluye provider.
	content, isErr = a.callTool("tunnel_list", json.RawMessage(`{}`))
	if isErr || !strings.Contains(content[0]["text"].(string), `"provider":"cloudflared"`) {
		t.Fatalf("tunnel_list sin provider: %+v", content)
	}
	// provider + providers a la vez: error claro.
	args, _ = json.Marshal(map[string]any{
		"port": port, "provider": "auto", "providers": []string{"gradio"},
	})
	if _, isErr := a.callTool("tunnel_create", args); !isErr {
		t.Fatal("provider+providers debe fallar")
	}
	// Panel: select de proveedor en el modal y columna en la tabla.
	c := loginClient(t, srv)
	resp, err := c.Get(srv.URL + "/tunnels")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	for _, want := range []string{
		`<select name="provider">`, `value="auto"`, `value="gradio"`,
		`value="cloudflared"`, "Proveedor", "Cloudflared", "Gradio",
	} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("panel de tuneles sin %q", want)
		}
	}
}
