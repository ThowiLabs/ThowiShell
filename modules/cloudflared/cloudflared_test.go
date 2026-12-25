package cloudflared

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"database/sql"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ThowiLabs/thowishell/internal/cloudflaredbin"
	_ "modernc.org/sqlite"
)

type coreFalso struct {
	db  *sql.DB
	dir string
}

func (c *coreFalso) DB() *sql.DB                                     { return c.db }
func (c *coreFalso) DataDir() string                                 { return c.dir }
func (c *coreFalso) ClientIP(*http.Request) string                   { return "127.0.0.1" }
func (c *coreFalso) PublicBase(*http.Request) string                 { return "" }
func (c *coreFalso) EnsurePublicBase(string) (string, error)         { return "", nil }
func (c *coreFalso) Secret(string) (string, error)                   { return "", nil }
func (c *coreFalso) SaveSecret(string, string, string, string) error { return nil }
func (c *coreFalso) DeleteSecret(string) bool                        { return false }
func (c *coreFalso) GuardianAlerts() []string                        { return nil }
func (c *coreFalso) StartProcess(string, string, string) (int64, int, error) {
	return 0, 0, nil
}
func (c *coreFalso) StopProcess(int64, bool) error  { return nil }
func (c *coreFalso) CSRFToken(*http.Request) string { return "csrf" }
func (c *coreFalso) ConfigValue(string) string      { return "" }
func (c *coreFalso) RenderPage(w http.ResponseWriter, r *http.Request, title, body string) {
	_, _ = w.Write([]byte(body))
}
func (c *coreFalso) Modal(id, title string, open bool, body string) string {
	abierto := ""
	if open {
		abierto = " data-modal-open"
	}
	return `<div class="backdrop" id="` + id + `"` + abierto + `>` + body + `</div>`
}
func (c *coreFalso) ConfirmButton(action, title, text, label, icon, class string) string {
	return `<button data-confirm-action="` + action + `" data-confirm-title="` + title + `">` + label + `</button>`
}
func (c *coreFalso) Logf(string, ...any) {}

// entorno de prueba con cloudflared, DNS y procesos falsos.
type entorno struct {
	m            *module
	core         *coreFalso
	home         string
	mu           sync.Mutex
	ejecutados   [][]string
	lanzados     [][]string
	cname        map[string]string
	direcciones  map[string][]string
	cuenta       string // JSON de tunnel list
	rutaError    error
	loginFin     func(error)
	corridas     int
	morirPrimera bool
}

func nuevoEntorno(t *testing.T) *entorno {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	e := &entorno{
		core:        &coreFalso{db: db, dir: t.TempDir()},
		home:        t.TempDir(),
		cname:       map[string]string{},
		direcciones: map[string][]string{},
		cuenta:      "[]",
	}
	m := &module{esperaBase: 10 * time.Millisecond, esperaArranque: 3 * time.Second}
	e.m = m
	m.detectarFn = func() cloudflaredbin.Info {
		return cloudflaredbin.Info{Installed: true, Path: "/falso/cloudflared", Source: "PATH", CanInstall: true}
	}
	m.versionFn = func(context.Context, string) (string, error) { return "2026.1.2", nil }
	m.homeFn = func() string { return e.home }
	m.lookupCNAME = func(_ context.Context, host string) (string, error) {
		if destino, ok := e.cname[host]; ok {
			return destino, nil
		}
		return "", &net.DNSError{IsNotFound: true, Name: host}
	}
	m.lookupHost = func(_ context.Context, host string) ([]string, error) {
		if dirs, ok := e.direcciones[host]; ok {
			return dirs, nil
		}
		return nil, &net.DNSError{IsNotFound: true, Name: host}
	}
	m.ejecutarFn = func(_ context.Context, _ string, args []string) (string, error) {
		e.mu.Lock()
		e.ejecutados = append(e.ejecutados, append([]string(nil), args...))
		e.mu.Unlock()
		texto := strings.Join(args, " ")
		switch {
		case strings.Contains(texto, " list "):
			return e.cuenta, nil
		case strings.Contains(texto, " create "):
			for i, a := range args {
				if a == "--credentials-file" && i+1 < len(args) {
					_ = os.MkdirAll(filepath.Dir(args[i+1]), 0o700)
					_ = os.WriteFile(args[i+1], []byte(`{"secreto":"no-imprimir"}`), 0o644)
				}
			}
			return `{"id":"11111111-2222-3333-4444-555555555555","name":"x"}`, nil
		case strings.Contains(texto, " route dns"):
			if e.rutaError != nil {
				return "", e.rutaError
			}
			return "ok", nil
		default:
			return "ok", nil
		}
	}
	m.lanzarFn = func(ctx context.Context, _ string, args []string) (*proceso, error) {
		e.mu.Lock()
		e.lanzados = append(e.lanzados, append([]string(nil), args...))
		e.mu.Unlock()
		texto := strings.Join(args, " ")
		if strings.HasSuffix(texto, "login") {
			proc, fin := procesoFalso(ctx, "Please open https://dash.cloudflare.com/argotunnel?aud=abc&callback=xyz para autorizar\n")
			e.loginFin = fin
			return proc, nil
		}
		e.mu.Lock()
		e.corridas++
		corrida := e.corridas
		e.mu.Unlock()
		if e.morirPrimera && corrida == 1 {
			proc, fin := procesoFalso(ctx, "ERR fallo de conexion token=secreto123\n")
			go func() { time.Sleep(20 * time.Millisecond); fin(fmt.Errorf("exit 1")) }()
			return proc, nil
		}
		proc, _ := procesoFalso(ctx, "INF Registered tunnel connection connIndex=0\n")
		return proc, nil
	}
	if err := m.Start(t.Context(), e.core); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Stop() })
	return e
}

func procesoFalso(ctx context.Context, salida string) (*proceso, func(error)) {
	done := make(chan error, 1)
	var once sync.Once
	fin := func(err error) { once.Do(func() { done <- err }) }
	go func() {
		<-ctx.Done()
		fin(ctx.Err())
	}()
	buf := &bufferSalida{}
	_, _ = buf.Write([]byte(salida))
	return &proceso{pid: 4242, cancel: func() { fin(nil) }, done: done, salida: buf}, fin
}

func certPEM(t *testing.T, vencido bool) []byte {
	t.Helper()
	clave, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ahora := time.Now()
	plantilla := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "prueba"},
		NotBefore:    ahora.Add(-time.Hour),
		NotAfter:     ahora.Add(24 * time.Hour),
	}
	if vencido {
		plantilla.NotBefore = ahora.Add(-48 * time.Hour)
		plantilla.NotAfter = ahora.Add(-time.Hour)
	}
	der, err := x509.CreateCertificate(rand.Reader, plantilla, plantilla, &clave.PublicKey, clave)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func (e *entorno) conectar(t *testing.T) {
	t.Helper()
	if err := os.MkdirAll(e.m.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.m.dir, "cert.pem"), certPEM(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (e *entorno) comandosCon(fragmento string) [][]string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out [][]string
	for _, args := range e.ejecutados {
		if strings.Contains(strings.Join(args, " "), fragmento) {
			out = append(out, args)
		}
	}
	return out
}

func TestValidacionDominioYPuerto(t *testing.T) {
	validos := []string{"ejemplo.com", "app.ejemplo.com", "a-b.c-d.example.co.uk", "xn--nxasmq6b.example"}
	for _, h := range validos {
		if _, err := validarHostname(h); err != nil {
			t.Fatalf("%s deberia valer: %v", h, err)
		}
	}
	invalidos := []string{"", "sin-extension", "https://app.ejemplo.com", "app.ejemplo.com:8080",
		"app.ejemplo.com/ruta", "*.ejemplo.com", "app_ejemplo.com", "-app.ejemplo.com",
		"app..ejemplo.com", "app.ejemplo.c", "app.ejemplo.123", "localhost", "casa.local",
		"app.ejemplo.com;rm -rf", "app ejemplo.com", "ñandu.ejemplo.com"}
	for _, h := range invalidos {
		if _, err := validarHostname(h); err == nil {
			t.Fatalf("%q deberia rechazarse", h)
		}
	}
	if h, err := validarHostname("  App.Ejemplo.COM. "); err != nil || h != "app.ejemplo.com" {
		t.Fatalf("normaliza: %q %v", h, err)
	}
	for _, p := range []int{0, -1, 65536} {
		if err := validarPuerto(p); err == nil {
			t.Fatalf("puerto %d deberia rechazarse", p)
		}
	}
	if nombreTunel("app.ejemplo.com") != nombreTunel("app.ejemplo.com") ||
		nombreTunel("app.ejemplo.com") == nombreTunel("otra.ejemplo.com") {
		t.Fatal("nombre de tunel estable y unico por dominio")
	}
}

func TestLoginGuiadoDetectaCertSinImprimirlo(t *testing.T) {
	e := nuevoEntorno(t)
	if e.m.Status() != "sin conectar" {
		t.Fatalf("status inicial: %s", e.m.Status())
	}
	estado, err := e.m.iniciarLogin(false)
	if err != nil || !estado.EnCurso || !strings.Contains(estado.URL, "dash.cloudflare.com/argotunnel") {
		t.Fatalf("login: %+v %v", estado, err)
	}
	// El usuario autoriza: cloudflared deja el cert en HOME/.cloudflared.
	dirCert := filepath.Join(e.m.dir, ".cloudflared")
	if err := os.MkdirAll(dirCert, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirCert, "cert.pem"), certPEM(t, false), 0o644); err != nil {
		t.Fatal(err)
	}
	e.loginFin(nil)
	limite := time.Now().Add(3 * time.Second)
	for time.Now().Before(limite) {
		if _, origen := e.m.cert(); origen == "modulo" && e.m.loginEnCurso() == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, origen := e.m.cert(); origen != "modulo" {
		t.Fatalf("cert no detectado, origen %q", origen)
	}
	info, err := os.Stat(filepath.Join(e.m.dir, "cert.pem"))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("cert.pem permisos %o, quiero 600", info.Mode().Perm())
	}
	datos, _ := json.Marshal(e.m.estado())
	if strings.Contains(string(datos), "BEGIN CERTIFICATE") {
		t.Fatalf("el estado filtra el certificado: %s", datos)
	}
	// Ya conectado: login sin force no arranca otro proceso.
	estado, err = e.m.iniciarLogin(false)
	if err != nil || !estado.Conectado {
		t.Fatalf("login ya conectado: %+v %v", estado, err)
	}
	e.mu.Lock()
	lanzados := len(e.lanzados)
	e.mu.Unlock()
	if lanzados != 1 {
		t.Fatalf("no debio lanzar otro login: %d", lanzados)
	}
}

func TestLoginExistenteSeDetectaSinCopiar(t *testing.T) {
	e := nuevoEntorno(t)
	dirCert := filepath.Join(e.home, ".cloudflared")
	if err := os.MkdirAll(dirCert, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirCert, "cert.pem"), certPEM(t, false), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, origen := e.m.cert(); origen != "existente" {
		t.Fatalf("origen %q", origen)
	}
	if _, err := os.Stat(filepath.Join(e.m.dir, "cert.pem")); !os.IsNotExist(err) {
		t.Fatal("no debio copiar el cert existente")
	}
}

func TestCrearDominioLibreCorrerDetenerEliminar(t *testing.T) {
	e := nuevoEntorno(t)
	e.conectar(t)

	c, err := e.m.revisarDominio(context.Background(), "app.ejemplo.com")
	if err != nil || c.Existe || c.RequiereConfirmacion {
		t.Fatalf("chequeo libre: %+v %v", c, err)
	}
	fila, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 8080, false)
	if err != nil {
		t.Fatal(err)
	}
	if fila.ID != "11111111-2222-3333-4444-555555555555" || !fila.Desired {
		t.Fatalf("fila: %+v", fila)
	}
	rutas := e.comandosCon("route dns")
	if len(rutas) != 1 || strings.Contains(strings.Join(rutas[0], " "), "--overwrite-dns") {
		t.Fatalf("route dns sin overwrite: %v", rutas)
	}
	cred := e.m.credPath(fila.Name)
	if info, err := os.Stat(cred); err != nil {
		t.Fatal(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("credenciales permisos %o, quiero 600", info.Mode().Perm())
	}
	config, _ := os.ReadFile(e.m.configPath(fila.Name))
	if !strings.Contains(string(config), "hostname: app.ejemplo.com") ||
		!strings.Contains(string(config), "service: http://localhost:8080") {
		t.Fatalf("config ingress: %s", config)
	}
	lista := e.m.listar()
	if len(lista) != 1 || lista[0]["estado"] != "corriendo" {
		t.Fatalf("lista: %+v", lista)
	}
	datos, _ := json.Marshal(lista)
	if strings.Contains(string(datos), "no-imprimir") {
		t.Fatalf("la lista filtra credenciales: %s", datos)
	}

	// Detener y volver a iniciar.
	if _, err := e.m.detenerDominio("app.ejemplo.com"); err != nil {
		t.Fatal(err)
	}
	if lista := e.m.listar(); lista[0]["estado"] != "detenido" || lista[0]["activado"] != false {
		t.Fatalf("tras detener: %+v", lista)
	}
	if _, err := e.m.iniciarDominio("app.ejemplo.com"); err != nil {
		t.Fatal(err)
	}

	// Eliminar por MCP exige confirm=true.
	if _, esError := e.m.toolDelete(json.RawMessage(`{"hostname":"app.ejemplo.com"}`)); !esError {
		t.Fatal("delete sin confirm debe fallar")
	}
	if _, esError := e.m.toolDelete(json.RawMessage(`{"hostname":"app.ejemplo.com","confirm":true}`)); esError {
		t.Fatal("delete con confirm debio funcionar")
	}
	if len(e.comandosCon(" delete ")) != 1 {
		t.Fatalf("delete en cuenta: %v", e.ejecutados)
	}
	if _, err := os.Stat(cred); !os.IsNotExist(err) {
		t.Fatal("credenciales locales debieron borrarse")
	}
	if lista := e.m.listar(); len(lista) != 0 {
		t.Fatalf("lista tras eliminar: %+v", lista)
	}
}

func TestDominioEnUsoExigeConfirmacion(t *testing.T) {
	e := nuevoEntorno(t)
	e.conectar(t)
	e.cname["app.ejemplo.com"] = "99999999-8888-7777-6666-555555555555.cfargotunnel.com."
	c, err := e.m.revisarDominio(context.Background(), "app.ejemplo.com")
	if err != nil || !c.Existe || c.Tipo != "cname" || !c.RequiereConfirmacion {
		t.Fatalf("chequeo en uso: %+v %v", c, err)
	}
	if _, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 8080, false); err == nil {
		t.Fatal("crear sin confirm debio fallar")
	}
	if len(e.comandosCon(" create ")) != 0 || len(e.comandosCon("route dns")) != 0 {
		t.Fatalf("sin confirm no se toca nada: %v", e.ejecutados)
	}
	if _, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 8080, true); err != nil {
		t.Fatal(err)
	}
	rutas := e.comandosCon("route dns")
	if len(rutas) != 1 || !strings.Contains(strings.Join(rutas[0], " "), "--overwrite-dns") {
		t.Fatalf("con confirm debe usar --overwrite-dns: %v", rutas)
	}
}

func TestDominioConARecordsExigeConfirmacion(t *testing.T) {
	e := nuevoEntorno(t)
	e.conectar(t)
	e.direcciones["ejemplo.com"] = []string{"203.0.113.10"}
	c, err := e.m.revisarDominio(context.Background(), "ejemplo.com")
	if err != nil || !c.Existe || c.Tipo != "a/aaaa" || !c.RequiereConfirmacion {
		t.Fatalf("chequeo raiz con A: %+v %v", c, err)
	}
}

func TestSupervisorReintentaYRelanzaAlReiniciar(t *testing.T) {
	e := nuevoEntorno(t)
	e.conectar(t)
	e.morirPrimera = true
	if _, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 3000, false); err != nil {
		t.Fatal(err)
	}
	e.mu.Lock()
	corridas := e.corridas
	e.mu.Unlock()
	if corridas < 2 {
		t.Fatalf("el supervisor debio reintentar tras morir: %d corridas", corridas)
	}
	if fila, _ := e.m.fila("app.ejemplo.com"); strings.Contains(fila.LastError, "secreto123") {
		t.Fatalf("last_error filtra token: %s", fila.LastError)
	}

	// Reinicio de ThowiShell: modulo nuevo, misma BD y datos.
	if err := e.m.Stop(); err != nil {
		t.Fatal(err)
	}
	m2 := &module{esperaBase: 10 * time.Millisecond, esperaArranque: 3 * time.Second,
		detectarFn: e.m.detectarFn, versionFn: e.m.versionFn, ejecutarFn: e.m.ejecutarFn,
		lanzarFn: e.m.lanzarFn, lookupCNAME: e.m.lookupCNAME, lookupHost: e.m.lookupHost,
		homeFn: e.m.homeFn}
	if err := m2.Start(t.Context(), e.core); err != nil {
		t.Fatal(err)
	}
	defer m2.Stop()
	limite := time.Now().Add(3 * time.Second)
	for time.Now().Before(limite) {
		if lista := m2.listar(); len(lista) == 1 && lista[0]["estado"] == "corriendo" {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("al reiniciar debio relanzar el dominio activado: %+v", m2.listar())
}

func TestSinInstalarYSinLoginErroresClaros(t *testing.T) {
	e := nuevoEntorno(t)
	e.m.detectarFn = func() cloudflaredbin.Info {
		return cloudflaredbin.Info{Installed: false, CanInstall: true}
	}
	if e.m.Status() != "sin cloudflared" {
		t.Fatalf("status: %s", e.m.Status())
	}
	if _, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 8080, false); err == nil ||
		!strings.Contains(err.Error(), "cloudflared_install") {
		t.Fatalf("crear sin instalar: %v", err)
	}
	e.m.detectarFn = func() cloudflaredbin.Info {
		return cloudflaredbin.Info{Installed: true, Path: "/falso/cloudflared", Source: "PATH"}
	}
	if _, _, err := e.m.crearDominio(context.Background(), "app.ejemplo.com", 8080, false); err == nil ||
		!strings.Contains(err.Error(), "cloudflared_login") {
		t.Fatalf("crear sin login: %v", err)
	}
	// Instalar por MCP usa la copia gestionada (fake).
	e.m.instalarFn = func(context.Context) (cloudflaredbin.Info, error) {
		return cloudflaredbin.Info{Installed: true, Path: "/datos/bin/thowishell-cloudflared",
			Source: "gestionado", Version: "2026.1.2"}, nil
	}
	salida, esError := e.m.toolInstall(nil)
	if esError || !strings.Contains(salida, "gestionado") {
		t.Fatalf("install: %s %v", salida, esError)
	}
}

func TestSanearQuitaCredencialesYTokens(t *testing.T) {
	e := nuevoEntorno(t)
	texto := "fallo en " + e.m.dir + "/cert.pem token=abc123 https://dash.cloudflare.com/argotunnel?aud=x"
	saneado := e.m.sanear(texto)
	for _, prohibido := range []string{e.m.dir, "abc123", "argotunnel?aud"} {
		if strings.Contains(saneado, prohibido) {
			t.Fatalf("sanear dejo %q en %q", prohibido, saneado)
		}
	}
}

func TestHerramientasMCP(t *testing.T) {
	e := nuevoEntorno(t)
	esperadas := map[string]bool{
		"cloudflared_status": false, "cloudflared_install": false, "cloudflared_login": false,
		"cloudflared_domain_check": false, "cloudflared_domain_create": false,
		"cloudflared_list": false, "cloudflared_start": false, "cloudflared_stop": false,
		"cloudflared_delete": false,
	}
	for _, tool := range e.m.Tools() {
		if _, ok := esperadas[tool.Name]; !ok {
			t.Fatalf("herramienta inesperada %s", tool.Name)
		}
		esperadas[tool.Name] = true
		if tool.Description == "" || tool.Call == nil || tool.InputSchema == nil {
			t.Fatalf("herramienta incompleta %s", tool.Name)
		}
	}
	for nombre, ok := range esperadas {
		if !ok {
			t.Fatalf("falta %s", nombre)
		}
	}
	if e.m.Page() != "/modules/cloudflared" || e.m.Manifest().ID != "cloudflared" {
		t.Fatal("manifest/pagina")
	}
}

func TestPanelModalYConfirmacionReemplazo(t *testing.T) {
	e := nuevoEntorno(t)
	e.conectar(t)

	rec := httptest.NewRecorder()
	e.m.page(rec, httptest.NewRequest("GET", "/modules/cloudflared", nil))
	cuerpo := rec.Body.String()
	for _, quiero := range []string{"Nuevo dominio", `data-open-modal="modal-cloudflared-dominio"`,
		"Cuenta conectada", "Sin dominios"} {
		if !strings.Contains(cuerpo, quiero) {
			t.Fatalf("panel sin %q", quiero)
		}
	}
	if strings.Contains(cuerpo, "BEGIN CERTIFICATE") || strings.Contains(cuerpo, "confirm(") {
		t.Fatal("panel filtra cert o usa confirm() nativo")
	}

	// Crear un dominio en uso: vuelve con boton de reemplazo que
	// abre la confirmacion Material, sin tocar DNS.
	e.cname["app.ejemplo.com"] = "otro.example.net."
	form := url.Values{"hostname": {"app.ejemplo.com"}, "port": {"8080"}}
	req := httptest.NewRequest("POST", "/modules/cloudflared/domains/create",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	e.m.panelCreate(rec, req)
	cuerpo = rec.Body.String()
	if !strings.Contains(cuerpo, "Dominio en uso") ||
		!strings.Contains(cuerpo, `data-confirm-action="/modules/cloudflared/domains/create?confirm=1`) ||
		!strings.Contains(cuerpo, "Reemplazar DNS") {
		t.Fatalf("panel conflicto sin confirmacion Material: %s", cuerpo)
	}
	if len(e.comandosCon("route dns")) != 0 {
		t.Fatal("sin confirmar no se apunta DNS")
	}

	// Error de validacion: modal reabierto con valores conservados.
	form = url.Values{"hostname": {"mal dominio"}, "port": {"8080"}}
	req = httptest.NewRequest("POST", "/modules/cloudflared/domains/create",
		strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	e.m.panelCreate(rec, req)
	cuerpo = rec.Body.String()
	if !strings.Contains(cuerpo, "data-modal-open") || !strings.Contains(cuerpo, `value="mal dominio"`) {
		t.Fatalf("modal no reabierto con valores: %s", cuerpo)
	}
}

func TestCertInvalidoOVencidoNoConecta(t *testing.T) {
	for nombre, contenido := range map[string][]byte{
		"invalido": []byte("esto no es un PEM"),
		"vencido":  nil, // se rellena abajo
	} {
		e := nuevoEntorno(t)
		if contenido == nil {
			contenido = certPEM(t, true)
		}
		if err := os.WriteFile(filepath.Join(e.m.dir, "cert.pem"), contenido, 0o600); err != nil {
			t.Fatal(err)
		}
		estado := e.m.estadoLoginActual()
		if estado.Conectado || estado.CertificadoValido || estado.Certificado != nombre {
			t.Fatalf("%s: %+v", nombre, estado)
		}
		if e.m.Status() != "sin conectar" {
			t.Fatalf("%s status: %s", nombre, e.m.Status())
		}
		// El panel ofrece Login y vigila el estado por polling.
		rec := httptest.NewRecorder()
		e.m.page(rec, httptest.NewRequest("GET", "/modules/cloudflared", nil))
		cuerpo := rec.Body.String()
		for _, quiero := range []string{"Certificado " + nombre, "Login",
			`id="cloudflared-login"`, "/modules/cloudflared/cloudflared.js"} {
			if !strings.Contains(cuerpo, quiero) {
				t.Fatalf("%s panel sin %q", nombre, quiero)
			}
		}
	}
}

func TestPanelLoginURLCopiarAbrirYPolling(t *testing.T) {
	e := nuevoEntorno(t)
	// Sin conectar: boton Login + polling activo.
	rec := httptest.NewRecorder()
	e.m.page(rec, httptest.NewRequest("GET", "/modules/cloudflared", nil))
	cuerpo := rec.Body.String()
	for _, quiero := range []string{"Sin conectar", "Login",
		`action="/modules/cloudflared/login"`, "/modules/cloudflared/cloudflared.js"} {
		if !strings.Contains(cuerpo, quiero) {
			t.Fatalf("panel sin conectar sin %q", quiero)
		}
	}
	// Login en curso: URL copiable y abrir en pestana nueva.
	if _, err := e.m.iniciarLogin(false); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	e.m.page(rec, httptest.NewRequest("GET", "/modules/cloudflared", nil))
	cuerpo = rec.Body.String()
	for _, quiero := range []string{"Conectando cuenta", "dash.cloudflare.com/argotunnel",
		"Abrir en pestana nueva", `target="_blank"`, "Copiar URL", "data-copy=",
		`data-tiene-url="1"`} {
		if !strings.Contains(cuerpo, quiero) {
			t.Fatalf("panel login sin %q", quiero)
		}
	}
	if strings.Contains(cuerpo, "Ya autorice") {
		t.Fatal("no debe pedir recargar a mano")
	}
	// Endpoint de polling: en curso con URL, sin credenciales.
	rec = httptest.NewRecorder()
	e.m.panelLoginStatus(rec, httptest.NewRequest("GET", "/modules/cloudflared/login/status", nil))
	var estado estadoLogin
	if err := json.Unmarshal(rec.Body.Bytes(), &estado); err != nil {
		t.Fatal(err)
	}
	if estado.Conectado || !estado.EnCurso || estado.URL == "" {
		t.Fatalf("polling en curso: %+v", estado)
	}
	// Al aparecer el cert.pem valido, el polling lo detecta solo.
	dirCert := filepath.Join(e.m.dir, ".cloudflared")
	if err := os.MkdirAll(dirCert, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dirCert, "cert.pem"), certPEM(t, false), 0o644); err != nil {
		t.Fatal(err)
	}
	e.loginFin(nil)
	limite := time.Now().Add(3 * time.Second)
	for time.Now().Before(limite) {
		rec = httptest.NewRecorder()
		e.m.panelLoginStatus(rec, httptest.NewRequest("GET", "/modules/cloudflared/login/status", nil))
		_ = json.Unmarshal(rec.Body.Bytes(), &estado)
		if estado.Conectado && estado.CertificadoValido && !estado.EnCurso {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !estado.Conectado || estado.Origen != "modulo" || estado.Certificado != "valido" {
		t.Fatalf("polling conectado: %+v", estado)
	}
	if strings.Contains(rec.Body.String(), "BEGIN CERTIFICATE") {
		t.Fatal("polling filtra el certificado")
	}
	// El JS de polling se sirve y consulta el endpoint.
	rec = httptest.NewRecorder()
	e.m.servirJS(rec, httptest.NewRequest("GET", "/modules/cloudflared/cloudflared.js", nil))
	if !strings.Contains(rec.Body.String(), "/modules/cloudflared/login/status") {
		t.Fatal("cloudflared.js sin polling al endpoint")
	}
}

func TestCancelarLoginNoDejaError(t *testing.T) {
	e := nuevoEntorno(t)
	if _, err := e.m.iniciarLogin(false); err != nil {
		t.Fatal(err)
	}
	e.m.cancelarLogin()
	estado := e.m.estadoLoginActual()
	if estado.EnCurso || estado.Conectado || estado.Error != "" {
		t.Fatalf("tras cancelar: %+v", estado)
	}
}
