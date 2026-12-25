// Modulo Cloudflared: dominios propios con Cloudflare Tunnel.
//
// Conecta una cuenta de Cloudflare (cloudflared tunnel login guiado:
// el panel y MCP entregan la URL de autorizacion y el modulo detecta
// el cert.pem al completar) y publica puertos locales en un dominio
// raiz o subdominio: crea el tunel nombrado, apunta el DNS con
// route dns y lo corre como proceso gestionado que se relanza al
// reiniciar ThowiShell si quedo activado.
//
// Credenciales: cert.pem y el JSON de cada tunel viven en
// data/cloudflared (0700, archivos 0600), nunca se imprimen ni se
// devuelven por MCP o panel. Si ya habia login en ~/.cloudflared se
// detecta y se usa tal cual, sin copiarlo. El binario se resuelve
// como el quick tunnel del nucleo (CLOUDFLARED_BIN, PATH o copia
// gestionada verificada por SHA-256 en data/bin, via
// internal/cloudflaredbin).
package cloudflared

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/thowishell/internal/cloudflaredbin"
	"github.com/ThowiLabs/thowishell/modules/api"
)

const (
	maxDominios  = 20
	loginTimeout = 10 * time.Minute
	iconCloud    = `<svg viewBox="0 0 24 24"><path d="M17.5 19a4.5 4.5 0 0 0 .4-8.98A6 6 0 0 0 6.2 11.6 4 4 0 0 0 7 19z"/></svg>`
	iconPlus     = `<svg viewBox="0 0 24 24"><path d="M12 5v14M5 12h14"/></svg>`
	iconPlay     = `<svg viewBox="0 0 24 24"><path d="m7 4 13 8-13 8z"/></svg>`
	iconStop     = `<svg viewBox="0 0 24 24"><rect x="6" y="6" width="12" height="12" rx="2"/></svg>`
	iconTrash    = `<svg viewBox="0 0 24 24"><path d="M3 6h18M8 6V4h8v2M6 6l1 15h10l1-15"/></svg>`
	iconDownload = `<svg viewBox="0 0 24 24"><path d="M12 3v12m0 0 5-5m-5 5-5-5M4 21h16"/></svg>`
	iconLogin    = `<svg viewBox="0 0 24 24"><path d="M15 3h4a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2h-4M10 17l5-5-5-5M15 12H3"/></svg>`
	iconRefresh  = `<svg viewBox="0 0 24 24"><path d="M21 12a9 9 0 1 1-2.64-6.36M21 3v6h-6"/></svg>`
	iconCopy     = `<svg viewBox="0 0 24 24"><rect x="9" y="9" width="12" height="12" rx="2"/><path d="M5 15V5a2 2 0 0 1 2-2h10"/></svg>`
	iconExternal = `<svg viewBox="0 0 24 24"><path d="M14 4h6v6M20 4 11 13M20 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V5a1 1 0 0 1 1-1h5"/></svg>`
)

func init() { api.Register(&module{}) }

type module struct {
	mu     sync.Mutex
	opMu   sync.Mutex // serializa instalar/login/crear/eliminar
	certMu sync.Mutex // serializa revisar/adoptar el cert.pem (polling vs login)
	core   api.Core
	ctx    context.Context
	cancel context.CancelFunc
	dir    string // data/cloudflared

	login      *loginState
	loginError string
	running    map[string]*supervisor // por hostname

	binCache   cloudflaredbin.Info
	binCacheAt time.Time

	// Puntos de inyeccion para tests.
	detectarFn     func() cloudflaredbin.Info
	instalarFn     func(ctx context.Context) (cloudflaredbin.Info, error)
	versionFn      func(ctx context.Context, path string) (string, error)
	ejecutarFn     func(ctx context.Context, binary string, args []string) (string, error)
	lanzarFn       func(ctx context.Context, binary string, args []string) (*proceso, error)
	lookupCNAME    func(ctx context.Context, host string) (string, error)
	lookupHost     func(ctx context.Context, host string) ([]string, error)
	homeFn         func() string
	esperaBase     time.Duration // backoff inicial del supervisor
	esperaArranque time.Duration // espera a ver el tunel conectado al crear/iniciar
}

func (m *module) Manifest() api.Manifest {
	return api.Manifest{
		ID:          "cloudflared",
		Name:        "Cloudflared",
		Description: "Dominios propios con Cloudflare Tunnel: conecta tu cuenta y publica un puerto local en tu dominio o subdominio.",
		Version:     "0.1.0",
		Icon:        iconCloud,
	}
}

func (m *module) Start(ctx context.Context, core api.Core) error {
	if _, err := core.DB().Exec(`CREATE TABLE IF NOT EXISTS cloudflared_tunnels (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL UNIQUE,
		hostname TEXT NOT NULL UNIQUE,
		port INTEGER NOT NULL,
		desired INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		last_error TEXT NOT NULL DEFAULT ''
	)`); err != nil {
		return fmt.Errorf("tabla cloudflared_tunnels: %w", err)
	}
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.core = core
	m.ctx = ctx
	m.cancel = cancel
	m.dir = filepath.Join(core.DataDir(), "cloudflared")
	if m.running == nil {
		m.running = map[string]*supervisor{}
	}
	m.mu.Unlock()
	if err := m.asegurarDir(); err != nil {
		return err
	}
	m.protegerArchivos()
	// Relanza los dominios que quedaron activados antes del reinicio.
	filas, err := m.filas()
	if err != nil {
		return err
	}
	for _, fila := range filas {
		if fila.Desired {
			m.asegurarSupervisor(fila)
		}
	}
	return nil
}

func (m *module) Stop() error {
	m.mu.Lock()
	cancel := m.cancel
	m.cancel = nil
	login := m.login
	sups := make([]*supervisor, 0, len(m.running))
	for _, s := range m.running {
		sups = append(sups, s)
	}
	m.mu.Unlock()
	if login != nil {
		login.cancel()
	}
	if cancel != nil {
		cancel()
	}
	for _, s := range sups {
		<-s.done
	}
	return nil
}

func (m *module) Page() string { return "/modules/cloudflared" }

func (m *module) Routes() []api.Route {
	return []api.Route{
		{Method: "GET", Path: "/modules/cloudflared", Handler: m.page},
		{Method: "POST", Path: "/modules/cloudflared/install", Handler: m.panelInstall},
		{Method: "POST", Path: "/modules/cloudflared/login", Handler: m.panelLogin},
		{Method: "POST", Path: "/modules/cloudflared/login/cancel", Handler: m.panelLoginCancel},
		{Method: "GET", Path: "/modules/cloudflared/login/status", Handler: m.panelLoginStatus},
		{Method: "GET", Path: "/modules/cloudflared/cloudflared.js", Handler: m.servirJS},
		{Method: "POST", Path: "/modules/cloudflared/domains/create", Handler: m.panelCreate},
		{Method: "POST", Path: "/modules/cloudflared/domains/start", Handler: m.panelStart},
		{Method: "POST", Path: "/modules/cloudflared/domains/stop", Handler: m.panelStop},
		{Method: "POST", Path: "/modules/cloudflared/domains/delete", Handler: m.panelDelete},
	}
}

func (m *module) Status() string {
	info := m.detectar()
	if !info.Installed {
		return "sin cloudflared"
	}
	if _, origen := m.cert(); origen == "" {
		if m.loginEnCurso() != nil {
			return "conectando cuenta"
		}
		return "sin conectar"
	}
	filas, _ := m.filas()
	activos := 0
	m.mu.Lock()
	activos = len(m.running)
	m.mu.Unlock()
	if len(filas) == 0 {
		return "cuenta conectada"
	}
	return fmt.Sprintf("cuenta conectada · %d/%d dominios corriendo", activos, len(filas))
}

// --- configuracion y rutas ---

func (m *module) configurado() string {
	if cv, ok := m.core.(api.ConfigValuer); ok {
		if v := strings.TrimSpace(cv.ConfigValue("CLOUDFLARED_BIN")); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv("CLOUDFLARED_BIN"))
}

func (m *module) detectar() cloudflaredbin.Info {
	if m.detectarFn != nil {
		return m.detectarFn()
	}
	m.mu.Lock()
	if !m.binCacheAt.IsZero() && time.Since(m.binCacheAt) < 15*time.Second {
		info := m.binCache
		m.mu.Unlock()
		return info
	}
	m.mu.Unlock()
	info := cloudflaredbin.Detect(m.configurado(), m.core.DataDir())
	m.mu.Lock()
	m.binCache, m.binCacheAt = info, time.Now()
	m.mu.Unlock()
	return info
}

func (m *module) invalidarCache() {
	m.mu.Lock()
	m.binCacheAt = time.Time{}
	m.mu.Unlock()
}

func (m *module) version(ctx context.Context, path string) string {
	fn := m.versionFn
	if fn == nil {
		fn = cloudflaredbin.Version
	}
	v, err := fn(ctx, path)
	if err != nil {
		return ""
	}
	return v
}

func (m *module) asegurarDir() error {
	if err := os.MkdirAll(m.dir, 0o700); err != nil {
		return fmt.Errorf("crear carpeta de credenciales cloudflared: %w", err)
	}
	_ = os.Chmod(m.dir, 0o700)
	return nil
}

// protegerArchivos deja 0600 el cert y los JSON de tunel del modulo.
func (m *module) protegerArchivos() {
	entradas, err := os.ReadDir(m.dir)
	if err != nil {
		return
	}
	for _, e := range entradas {
		if e.IsDir() {
			_ = os.Chmod(filepath.Join(m.dir, e.Name()), 0o700)
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			_ = os.Chmod(filepath.Join(m.dir, e.Name()), 0o600)
		}
	}
}

func (m *module) home() string {
	if m.homeFn != nil {
		return m.homeFn()
	}
	h, _ := os.UserHomeDir()
	return h
}

// infoCert es el resultado de revisar el cert.pem sin exponerlo.
type infoCert struct {
	ruta    string
	origen  string // modulo o existente
	valido  bool
	detalle string // "" si valido; invalido/vencido si no
}

// cert devuelve la ruta del cert.pem valido y su origen
// ("modulo", "existente" o ""). Nunca devuelve su contenido.
func (m *module) cert() (string, string) {
	info := m.revisarCert()
	if !info.valido {
		return "", ""
	}
	return info.ruta, info.origen
}

// revisarCert busca el certificado en el modulo y, si no hay, el
// login ya existente en ~/.cloudflared. Un archivo presente pero
// ilegible o vencido no cuenta como conectado: se reporta para
// ofrecer Login de nuevo. El contenido solo se parsea en memoria.
func (m *module) revisarCert() infoCert {
	m.certMu.Lock()
	defer m.certMu.Unlock()
	propio := filepath.Join(m.dir, "cert.pem")
	if esRegularNoVacio(propio) {
		valido, detalle := certValido(propio)
		return infoCert{ruta: propio, origen: "modulo", valido: valido, detalle: detalle}
	}
	// Login recien completado aun sin mover a su sitio.
	temporal := filepath.Join(m.dir, ".cloudflared", "cert.pem")
	if esRegularNoVacio(temporal) {
		valido, detalle := certValido(temporal)
		if valido {
			if err := m.adoptarCert(temporal); err == nil {
				return infoCert{ruta: propio, origen: "modulo", valido: true}
			}
		}
		return infoCert{ruta: temporal, origen: "modulo", valido: valido, detalle: detalle}
	}
	if home := m.home(); home != "" {
		existente := filepath.Join(home, ".cloudflared", "cert.pem")
		if filepath.Clean(existente) != filepath.Clean(propio) && esRegularNoVacio(existente) {
			valido, detalle := certValido(existente)
			return infoCert{ruta: existente, origen: "existente", valido: valido, detalle: detalle}
		}
	}
	return infoCert{detalle: "ausente"}
}

// certValido parsea el PEM (tope 1 MiB) sin imprimirlo: exige al
// menos un bloque PEM legible y, si trae certificado X.509, que no
// este vencido ni aun sin vigencia.
func certValido(path string) (bool, string) {
	f, err := os.Open(path)
	if err != nil {
		return false, "invalido"
	}
	defer f.Close()
	datos, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(datos) == 0 || len(datos) > 1<<20 {
		return false, "invalido"
	}
	bloques := 0
	for resto := datos; ; {
		var bloque *pem.Block
		bloque, resto = pem.Decode(resto)
		if bloque == nil {
			break
		}
		bloques++
		if bloque.Type == "CERTIFICATE" {
			cert, err := x509.ParseCertificate(bloque.Bytes)
			if err != nil {
				return false, "invalido"
			}
			ahora := time.Now()
			if ahora.After(cert.NotAfter) {
				return false, "vencido"
			}
			if ahora.Before(cert.NotBefore.Add(-time.Hour)) {
				return false, "invalido"
			}
		}
	}
	if bloques == 0 {
		return false, "invalido"
	}
	return true, ""
}

func (m *module) adoptarCert(temporal string) error {
	if err := m.asegurarDir(); err != nil {
		return err
	}
	destino := filepath.Join(m.dir, "cert.pem")
	_ = os.Remove(destino)
	if err := os.Rename(temporal, destino); err != nil {
		return err
	}
	_ = os.Chmod(destino, 0o600)
	_ = os.Remove(filepath.Join(m.dir, ".cloudflared"))
	return nil
}

func esRegularNoVacio(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// --- herramientas MCP ---

func (m *module) Tools() []api.Tool {
	str := map[string]any{"type": "string"}
	entero := map[string]any{"type": "integer"}
	booleano := map[string]any{"type": "boolean"}
	obj := func(props map[string]any, req ...string) map[string]any {
		s := map[string]any{"type": "object", "properties": props}
		if len(req) > 0 {
			s["required"] = req
		}
		return s
	}
	return []api.Tool{
		{Name: "cloudflared_status",
			Description: "Estado del modulo Cloudflared (dominios propios con Cloudflare Tunnel): si cloudflared esta instalado y su version/origen, si la cuenta de Cloudflare esta conectada (login) o hay un login en curso con su URL de autorizacion, y cuantos dominios hay corriendo. Nunca devuelve credenciales. Usalo primero para saber que falta: instalar, conectar la cuenta o crear el dominio.",
			InputSchema: obj(map[string]any{}),
			Call:        m.toolStatus},
		{Name: "cloudflared_install",
			Description: "Instala cloudflared si falta: descarga el binario oficial para este sistema/arquitectura como copia gestionada verificada por SHA-256. Si ya esta instalado (CLOUDFLARED_BIN, PATH o gestionado) no descarga nada y devuelve su version.",
			InputSchema: obj(map[string]any{}),
			Call:        m.toolInstall},
		{Name: "cloudflared_login",
			Description: "Conecta la cuenta de Cloudflare: inicia `cloudflared tunnel login` y devuelve la URL de autorizacion que el usuario debe abrir para elegir su cuenta/dominio; al completarla, el modulo detecta el certificado solo (revisa con cloudflared_status). action=cancel cancela un login en curso. force=true vuelve a conectar aunque ya haya login (ej. certificado vencido). Nunca devuelve el certificado ni tokens.",
			InputSchema: obj(map[string]any{
				"action": map[string]any{"type": "string", "enum": []string{"start", "cancel"}},
				"force":  booleano}),
			Call: m.toolLogin},
		{Name: "cloudflared_domain_check",
			Description: "Revisa sin cambiar nada si un dominio o subdominio ya existe o esta en uso: DNS publico (CNAME hacia un tunel u otro destino, o registros A/AAAA), dominios ya creados por este modulo y tuneles con ese nombre en la cuenta (si hay login). Usalo antes de crear para avisar al usuario si habria que reemplazar DNS existente.",
			InputSchema: obj(map[string]any{"hostname": str}, "hostname"),
			Call:        m.toolDomainCheck},
		{Name: "cloudflared_domain_create",
			Description: "Publica un puerto local en un dominio raiz o subdominio propio: crea el tunel nombrado de Cloudflare, apunta el DNS (route dns) y lo deja corriendo como proceso gestionado que se relanza si ThowiShell reinicia. Requiere cloudflared instalado y cuenta conectada (cloudflared_login). Si el dominio ya tiene DNS o esta en uso, falla sin tocar nada salvo que pases confirm=true, que reemplaza el DNS existente (--overwrite-dns): pide confirmacion expresa al usuario antes de usar confirm=true. hostname sin esquema ni puerto (ej. app.ejemplo.com), port el puerto local (ej. 8080).",
			InputSchema: obj(map[string]any{"hostname": str, "port": entero, "confirm": booleano}, "hostname", "port"),
			Call:        m.toolDomainCreate},
		{Name: "cloudflared_list",
			Description: "Lista los dominios creados por este modulo con su puerto local, estado (corriendo/detenido), URL publica y ultimo error si lo hay. Solo tuneles del modulo, nunca credenciales.",
			InputSchema: obj(map[string]any{}),
			Call:        m.toolList},
		{Name: "cloudflared_start",
			Description: "Vuelve a correr el tunel de un dominio del modulo ya creado (sin tocar el DNS) y lo deja activado para relanzarse al reiniciar ThowiShell.",
			InputSchema: obj(map[string]any{"hostname": str}, "hostname"),
			Call:        m.toolStart},
		{Name: "cloudflared_stop",
			Description: "Detiene el tunel de un dominio del modulo y lo deja desactivado (no se relanza al reiniciar). El dominio y su DNS quedan creados; se puede volver a correr con cloudflared_start.",
			InputSchema: obj(map[string]any{"hostname": str}, "hostname"),
			Call:        m.toolStop},
		{Name: "cloudflared_delete",
			Description: "Elimina el tunel de un dominio del modulo en Cloudflare y borra sus credenciales locales. Exige confirm=true tras confirmacion expresa del usuario. Ojo: el registro DNS del dominio no se borra solo; queda apuntando a un tunel inexistente hasta borrarlo en Cloudflare.",
			InputSchema: obj(map[string]any{"hostname": str, "confirm": booleano}, "hostname", "confirm"),
			Call:        m.toolDelete},
	}
}

func salidaJSON(v any) (string, bool) {
	datos, _ := json.Marshal(v)
	return string(datos), false
}

func salidaError(err error) (string, bool) { return err.Error(), true }
