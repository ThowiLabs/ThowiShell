// ThowiShell: terminal web + servidor MCP en un solo binario (Linux y Windows).
// Pensado para contenedores y VMs: todo corre como root y quien se
// autentica (login, token u OAuth) tiene permiso absoluto. Sin scopes
// ni niveles; el unico scope nominal OAuth es "root".
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/ThowiLabs/thowikit/design"
	"github.com/ThowiLabs/thowikit/terminal"
	_ "github.com/ThowiLabs/thowishell/modules/all" // modulos presentes (borrar carpeta+linea los quita)
)

// version es la version del binario (semver sin la v, ej. 0.1.0).
// La inyecta el workflow con -ldflags "-X main.version=...":
// en releases es la del tag vX.Y.Z y en main es dev-<commit corto>.
// Sin inyectar (go build local) queda "dev".
var version = "dev"

// displayVersion: vX.Y.Z en releases, tal cual en dev.
func displayVersion() string {
	if version == "dev" || len(version) > 4 && version[:4] == "dev-" {
		return version
	}
	return "v" + version
}

type config struct {
	ShowVersion           bool
	User                  string
	Pass                  string
	Port                  int
	Host                  string // HOST: interfaz de escucha (vacio = todas, LAN; 127.0.0.1 tras proxy)
	AppURL                string // opcional; vacio = derivar del request
	AppName               string // APP_NAME: nombre visible (defecto ThowiShell)
	AppIcon               string // APP_ICON: ruta del icono/favicon (vacio = logo por defecto)
	DataDir               string
	Shell                 string // SHELL_CMD opcional; vacio = bash/PowerShell segun SO
	TrustProxy            string // TRUST_PROXY: auto (defecto), siempre, nunca o IP/CIDR
	WebfetchAllowInternal bool   // WEBFETCH_ALLOW_INTERNAL=1: webfetch puede ir a IPs internas (defecto: solo publicas, TS-15)
	TerminalTTLDays       int    // TERMINAL_TTL_DAYS: dias sin cliente ni actividad (defecto 7, 0=nunca)
	TunnelTTLHours        int    // TUNNEL_TTL_HOURS: caducidad de tuneles nuevos (defecto 24, 0=sin caducidad)
	CloudflaredBin        string // CLOUDFLARED_BIN opcional: ruta del binario cloudflared (vacio = PATH o copia gestionada verificada)
	// Guardian de recursos (0 = chequeo desactivado).
	GuardianDiskPct         float64 // GUARDIAN_DISK_PCT (defecto 85)
	GuardianDiskCriticalPct float64 // GUARDIAN_DISK_CRITICAL_PCT (defecto 95)
	GuardianRAMPct          float64 // GUARDIAN_RAM_PCT (defecto 95)
	GuardianCPUPct          float64 // GUARDIAN_CPU_PCT sostenida (defecto 95)
}

// exeDir es la carpeta del binario: ahi se busca el .env y ahi vive
// ./data por defecto, para que en Windows baste dejar thowishell.exe
// y su .env en una carpeta y lanzarlo desde donde sea.
func exeDir() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return filepath.Dir(exe)
}

func parseDotEnv(path string) map[string]string {
	out := map[string]string{}
	raw, err := readRegularLimited(path, 256<<10)
	if err != nil {
		return out
	}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		out[strings.TrimSpace(k)] = v
	}
	return out
}

// loadConfig aplica precedencia: argumentos > entorno > .env > defecto.
// USER del entorno solo cuenta si PASS tambien viene del entorno o de
// argumentos: USER ya existe en cualquier shell (root) y no debe pisar
// el usuario definido en .env.
func loadConfig(args []string) (config, error) {
	fs := flag.NewFlagSet("thowishell", flag.ContinueOnError)
	fUser := fs.String("user", "", "usuario admin (crea o actualiza al arrancar)")
	fPass := fs.String("pass", "", "contrasena del admin")
	fPort := fs.Int("port", 0, "puerto HTTP (defecto 8080)")
	fHost := fs.String("host", "", "interfaz de escucha (defecto todas; 127.0.0.1 tras proxy)")
	fAppURL := fs.String("app-url", "", "URL publica fija, opcional")
	fAppName := fs.String("app-name", "", "nombre visible de la instancia (defecto ThowiShell)")
	fAppIcon := fs.String("app-icon", "", "ruta del icono/favicon personalizado (png, ico, svg, webp, jpg; max 2 MiB)")
	fData := fs.String("data-dir", "", "directorio de datos (defecto data junto al binario)")
	fEnv := fs.String("env", ".env", "ruta del archivo .env")
	fShell := fs.String("shell", "", "shell a usar (defecto bash en Linux, PowerShell en Windows)")
	fVersion := fs.Bool("version", false, "imprime la version y sale")
	fTrust := fs.String("trust-proxy", "", "proxies confiables: auto, siempre, nunca o IP/CIDR separados por comas")
	fTermTTL := fs.Int("terminal-ttl-days", -1, "dias que vive una sesion de terminal sin cliente ni actividad (defecto 7, 0=nunca)")
	fTunTTL := fs.Int("tunnel-ttl-hours", -1, "horas que vive un tunel nuevo antes de caducar (defecto 24, 0=sin caducidad)")
	if err := fs.Parse(args); err != nil {
		return config{}, err
	}
	envPath := *fEnv
	if envPath == ".env" {
		if _, err := os.Stat(envPath); err != nil {
			if alt := filepath.Join(exeDir(), ".env"); alt != ".env" {
				if _, err := os.Stat(alt); err == nil {
					envPath = alt
				}
			}
		}
	}
	dot := parseDotEnv(envPath)
	pick := func(flagVal, envKey string) string {
		if flagVal != "" {
			return flagVal
		}
		if v, ok := os.LookupEnv(envKey); ok && v != "" {
			return v
		}
		return dot[envKey]
	}
	cfg := config{Port: 8080, DataDir: "./data", ShowVersion: *fVersion, TerminalTTLDays: 7, TunnelTTLHours: 24,
		GuardianDiskPct: 85, GuardianDiskCriticalPct: 95, GuardianRAMPct: 95, GuardianCPUPct: 95}
	cfg.Pass = pick(*fPass, "PASS")
	switch {
	case *fUser != "":
		cfg.User = *fUser
	case os.Getenv("PASS") != "" && os.Getenv("USER") != "":
		cfg.User = os.Getenv("USER")
	default:
		cfg.User = dot["USER"]
	}
	if cfg.User == "" && cfg.Pass != "" {
		cfg.User = "admin"
	}
	if p := pick("", "PORT"); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return config{}, fmt.Errorf("PORT invalido: %q", p)
		}
		cfg.Port = n
	}
	if *fPort != 0 {
		cfg.Port = *fPort
	}
	cfg.Host = strings.TrimSpace(pick(*fHost, "HOST"))
	if cfg.Host != "" {
		if err := validateBindHost(cfg.Host); err != nil {
			return config{}, err
		}
	}
	cfg.AppName = sanitizeAppName(pick(*fAppName, "APP_NAME"))
	cfg.AppIcon = strings.TrimSpace(pick(*fAppIcon, "APP_ICON"))
	cfg.AppURL = strings.TrimSuffix(pick(*fAppURL, "APP_URL"), "/")
	if cfg.AppURL != "" {
		u, err := url.Parse(cfg.AppURL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
			return config{}, fmt.Errorf("APP_URL invalida: %q", cfg.AppURL)
		}
	}
	if d := pick(*fData, "DATA_DIR"); d != "" {
		cfg.DataDir = d
	}
	cfg.Shell = pick(*fShell, "SHELL_CMD")
	if v := pick("", "WEBFETCH_ALLOW_INTERNAL"); v != "" {
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "1", "true", "si", "sí", "yes":
			cfg.WebfetchAllowInternal = true
		case "0", "false", "no":
		default:
			return config{}, fmt.Errorf("WEBFETCH_ALLOW_INTERNAL invalido: %q (1 o 0)", v)
		}
	}
	cfg.TrustProxy = pick(*fTrust, "TRUST_PROXY")
	if v := pick("", "TERMINAL_TTL_DAYS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 {
			return config{}, fmt.Errorf("TERMINAL_TTL_DAYS invalido: %q", v)
		}
		cfg.TerminalTTLDays = n
	}
	if *fTermTTL >= 0 {
		cfg.TerminalTTLDays = *fTermTTL
	}
	if v := pick("", "TUNNEL_TTL_HOURS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 0 || n > tunnelMaxTTLHours {
			return config{}, fmt.Errorf("TUNNEL_TTL_HOURS invalido: %q (0-%d, 0=sin caducidad)", v, tunnelMaxTTLHours)
		}
		cfg.TunnelTTLHours = n
	}
	if *fTunTTL >= 0 {
		if *fTunTTL > tunnelMaxTTLHours {
			return config{}, fmt.Errorf("-tunnel-ttl-hours fuera de rango (0-%d)", tunnelMaxTTLHours)
		}
		cfg.TunnelTTLHours = *fTunTTL
	}
	cfg.CloudflaredBin = strings.TrimSpace(pick("", "CLOUDFLARED_BIN"))
	for _, g := range []struct {
		key string
		dst *float64
	}{
		{"GUARDIAN_DISK_PCT", &cfg.GuardianDiskPct},
		{"GUARDIAN_DISK_CRITICAL_PCT", &cfg.GuardianDiskCriticalPct},
		{"GUARDIAN_RAM_PCT", &cfg.GuardianRAMPct},
		{"GUARDIAN_CPU_PCT", &cfg.GuardianCPUPct},
	} {
		if v := pick("", g.key); v != "" {
			n, err := strconv.ParseFloat(v, 64)
			if err != nil || n < 0 || n > 100 {
				return config{}, fmt.Errorf("%s invalido: %q (0-100, 0 desactiva)", g.key, v)
			}
			*g.dst = n
		}
	}
	if cfg.GuardianDiskPct > 0 && cfg.GuardianDiskCriticalPct > 0 &&
		cfg.GuardianDiskCriticalPct < cfg.GuardianDiskPct {
		return config{}, fmt.Errorf("GUARDIAN_DISK_CRITICAL_PCT debe ser >= GUARDIAN_DISK_PCT")
	}
	if cfg.TrustProxy == "" {
		cfg.TrustProxy = "auto"
	}
	if _, err := parseProxyTrust(cfg.TrustProxy); err != nil {
		return config{}, err
	}
	return cfg, nil
}

type app struct {
	cfg config
	// Icono personalizado (APP_ICON) cargado una vez: brand.go.
	iconOnce sync.Once
	icon     *appIcon
	store    *store
	term     *termManager
	limit    *loginLimiter
	tunnels  *tunnelManager
	procs    *procManager
	metrics  *metricsSampler
	modules  *moduleManager
	// Tasa de registro/CIMD OAuth (oauth.go) y descargas CIMD en vuelo.
	oauthMu      sync.Mutex
	oauthHits    map[string][]time.Time
	cimdInflight int
	// permKey: solo clave vieja (contrasena) en memoria para migrar
	// permanentes antiguos. serverKey: clave persistida en datos.
	secretsMu sync.Mutex
	permKey   []byte
	serverKey []byte
	// Tuneles propios en vias de detencion: no reutilizarlos.
	removingMu sync.Mutex
	removing   map[int64]bool
	// Cache del guardian (guardian.go).
	guardianMu    sync.Mutex
	guardianCache []guardianAlert
	guardianAt    time.Time
}

// validateBindHost: HOST es una IP o un hostname de interfaz, sin
// esquema ni puerto (el puerto va en PORT). Vacio = todas las
// interfaces, que es lo que la LAN necesita por defecto (TS-28);
// tras un proxy inverso se pone 127.0.0.1 para que el puerto HTTP
// claro no sea alcanzable saltando el proxy.
func validateBindHost(host string) error {
	if strings.ContainsAny(host, " /\\\t\r\n") || strings.Contains(host, "://") {
		return fmt.Errorf("HOST invalido: %q (IP o hostname sin puerto, ej. 127.0.0.1)", host)
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		return nil
	}
	if strings.Contains(host, ":") {
		return fmt.Errorf("HOST invalido: %q (sin puerto; el puerto va en PORT)", host)
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 {
			return fmt.Errorf("HOST invalido: %q", host)
		}
		for _, c := range label {
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
				return fmt.Errorf("HOST invalido: %q", host)
			}
		}
	}
	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		log.Fatalf("thowishell: %v", err)
	}
}

func run(args []string) error {
	if handled, err := maybeRunAsService(args); handled {
		return err
	}
	if wantsInstall(args) {
		return runInstallCommand(args)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	return runCtx(ctx, args)
}

func runCtx(ctx context.Context, args []string) error {
	cfg, err := loadConfig(args)
	if err != nil {
		return err
	}
	if cfg.ShowVersion {
		fmt.Println("thowishell " + displayVersion())
		return nil
	}
	if cfg.DataDir == "./data" {
		if dir := exeDir(); dir != "" {
			cfg.DataDir = filepath.Join(dir, "data")
		}
	}
	if err := secureDataDir(cfg.DataDir); err != nil {
		return err
	}
	st, err := openStore(filepath.Join(cfg.DataDir, "thowishell.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if _, err := st.appKey(); err != nil { // se genera sola y se persiste
		return err
	}
	if cfg.Pass != "" {
		if err := st.upsertAdmin(cfg.User, cfg.Pass); err != nil {
			return err
		}
		log.Printf("admin %q listo", cfg.User)
	} else if !st.hasAdmin() {
		return fmt.Errorf("sin admin: define USER y PASS en .env, entorno o argumentos")
	}
	home := defaultTermCwd()
	trust, _ := parseProxyTrust(cfg.TrustProxy) // validado en loadConfig
	a := &app{cfg: cfg, store: st, limit: newLoginLimiter(st, trust)}
	_ = a.brandIcon() // valida APP_ICON ya: si es invalido, log y defecto
	a.tunnels = newTunnelManager(st)
	a.tunnels.ownPort = cfg.Port
	a.tunnels.cloudflaredBin = cfg.CloudflaredBin
	a.tunnels.defaultTTL = time.Duration(cfg.TunnelTTLHours) * time.Hour // 0 explicito = sin caducidad
	a.procs = newProcManager(a)
	a.metrics = newMetricsSampler()
	if _, err := a.serverSecretKey(); err != nil { // se genera sola en datos (600)
		log.Printf("clave de secretos permanentes: %v", err)
	}
	a.migrateWrappedPermanentes() // envueltos viejos: migran sin login
	a.migrateTemporales()         // temporales viejos: a la clave separada
	a.cleanupExpiredFill()        // enlaces vencidos: fuera token y tunel propio
	a.cleanupExpiredLinks()
	a.reconcileOwnedTunnels() // tuneles de enlaces ya sin dueno
	a.initModules(ctx)        // modulos activados; si uno falla, sigue sin el
	defer a.modules.shutdown()
	a.tunnels.relaunch() // los tuneles activos se relanzan solos
	defer a.tunnels.closeAll()
	ln, err := net.Listen("tcp", net.JoinHostPort(strings.Trim(cfg.Host, "[]"), strconv.Itoa(cfg.Port)))
	if err != nil {
		return err
	}
	a.term = newTermManager(st, cfg.DataDir, home, cfg.Shell, cfg.TerminalTTLDays)
	defer a.term.shutdown()
	srv := &http.Server{
		Handler:           a.routes(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second, // keep-alive ocioso, no SSE
		MaxHeaderBytes:    64 << 10,
		// Sin ReadTimeout/WriteTimeout globales: matarian el SSE de la
		// terminal, el speedtest y las descargas largas. Los plazos por
		// ruta van en hostGuard (deadlines de lectura/escritura).
	}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	go func() { // limpieza de enlaces de secreto vencidos y temporales
		for range time.Tick(time.Minute) {
			a.cleanupExpiredFill()
			a.cleanupExpiredLinks()
			a.purgeExpiredSecrets()
			a.procs.cleanupDone()
			a.cleanupOAuthClients()
			a.tm().expireDue()        // tuneles caducados: fuera
			a.reconcileOwnedTunnels() // tuneles de enlaces huerfanos
		}
	}()
	escucha := cfg.Host
	if escucha == "" {
		escucha = "0.0.0.0"
	}
	log.Printf("%s %s en http://%s (datos en %s, shell %s)", a.appName(), displayVersion(), net.JoinHostPort(strings.Trim(escucha, "[]"), strconv.Itoa(cfg.Port)), cfg.DataDir, resolveShell(cfg.Shell).Path)
	if cfg.Host == "" && !strings.HasPrefix(cfg.AppURL, "https://") {
		log.Printf("aviso: HTTP claro en todas las interfaces (LAN): quien este en la red puede leer login/sesion; tras proxy usa HOST=127.0.0.1 y APP_URL=https://tu-dominio")
	}
	if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}

// redirectHome: /dashboard y el viejo /metrics llevan a la raiz,
// que es el Dashboard.
func redirectHome(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (a *app) routes() http.Handler {
	mux := http.NewServeMux()
	// Panel
	mux.HandleFunc("GET /login", a.loginPage)
	mux.HandleFunc("POST /login", a.login)
	mux.HandleFunc("POST /logout", a.requireAuth(a.logout))
	mux.HandleFunc("GET /{$}", a.requireAuth(a.dashboardPage))
	mux.HandleFunc("GET /dashboard", a.requireAuth(redirectHome))
	mux.HandleFunc("GET /terminal", a.requireAuth(a.terminalPage))
	mux.HandleFunc("GET /tokens", a.requireAuth(a.tokensPage))
	mux.HandleFunc("POST /tokens", a.requireAuth(a.createToken))
	mux.HandleFunc("POST /tokens/{id}/revoke", a.requireAuth(a.revokeToken))
	mux.HandleFunc("GET /connections", a.requireAuth(a.connectionsPage))
	mux.HandleFunc("POST /connections/rename", a.requireAuth(a.renameConnection))
	mux.HandleFunc("POST /connections/revoke", a.requireAuth(a.revokeConnection))
	mux.HandleFunc("GET /secrets/fill/{token}", a.fillSecretPage)
	mux.HandleFunc("POST /secrets/fill/{token}", a.fillSecretSubmit)
	mux.HandleFunc("GET /secrets", a.requireAuth(a.secretsPage))
	mux.HandleFunc("POST /secrets", a.requireAuth(a.createSecretHandler))
	mux.HandleFunc("POST /secrets/save/{id}", a.requireAuth(a.saveSecretHandler))
	mux.HandleFunc("POST /secrets/delete/{id}", a.requireAuth(a.deleteSecretHandler))
	mux.HandleFunc("POST /secrets/note/{id}", a.requireAuth(a.noteSecretHandler))
	mux.HandleFunc("GET /upload/{token}", a.uploadPage)
	mux.HandleFunc("POST /upload/{token}", a.uploadSubmit)
	mux.HandleFunc("GET /question/{token}", a.questionPage)
	mux.HandleFunc("POST /question/{token}", a.questionSubmit)
	mux.HandleFunc("GET /download/{token}", a.downloadServe)
	mux.HandleFunc("GET /downloads", a.requireAuth(a.downloadsPage))
	mux.HandleFunc("POST /downloads", a.requireAuth(a.createDownloadHandler))
	mux.HandleFunc("POST /downloads/revoke/{id}", a.requireAuth(a.revokeDownloadHandler))
	mux.HandleFunc("GET /connect", a.requireAuth(a.connectPage))
	mux.HandleFunc("GET /modules", a.requireAuth(a.modulesPage))
	mux.HandleFunc("POST /modules/{id}/toggle", a.requireAuth(a.toggleModule))
	mux.HandleFunc("GET /modules/{rest...}", a.moduleDispatch)
	mux.HandleFunc("POST /modules/{rest...}", a.moduleDispatch)
	mux.HandleFunc("GET /taste", a.requireAuth(a.tastePage))
	mux.HandleFunc("POST /taste", a.requireAuth(a.createTasteHandler))
	mux.HandleFunc("POST /taste/edit/{id}", a.requireAuth(a.editTasteHandler))
	mux.HandleFunc("POST /taste/delete/{id}", a.requireAuth(a.deleteTasteHandler))
	mux.HandleFunc("GET /account", a.requireAuth(a.accountPage))
	mux.HandleFunc("POST /account/password", a.requireAuth(a.changePassword))
	mux.HandleFunc("GET /shortcuts", a.requireAuth(a.shortcutsPage))
	mux.HandleFunc("POST /shortcuts", a.requireAuth(a.createShortcutHandler))
	mux.HandleFunc("POST /shortcuts/{id}/edit", a.requireAuth(a.editShortcutHandler))
	mux.HandleFunc("POST /shortcuts/{id}/delete", a.requireAuth(a.deleteShortcutHandler))
	mux.HandleFunc("POST /shortcuts/{id}/console", a.requireAuth(a.consoleShortcutHandler))
	mux.HandleFunc("POST /shortcuts/{id}/background", a.requireAuth(a.backgroundShortcutHandler))
	mux.HandleFunc("GET /processes", a.requireAuth(a.processesPage))
	mux.HandleFunc("POST /processes", a.requireAuth(a.createProcessHandler))
	mux.HandleFunc("POST /processes/{id}/stop", a.requireAuth(a.stopProcessHandler))
	mux.HandleFunc("POST /processes/{id}/remove", a.requireAuth(a.removeProcessHandler))
	mux.HandleFunc("GET /processes/{id}/logs", a.requireAuth(a.processLogsHandler))
	mux.HandleFunc("GET /metrics", a.requireAuth(redirectHome)) // compat: ahora es Dashboard
	mux.HandleFunc("GET /dashboard.json", a.requireAuth(a.dashboardJSON))
	mux.HandleFunc("GET /metrics.json", a.requireAuth(a.dashboardJSON)) // alias
	mux.HandleFunc("POST /speedtest/ping", a.requireAuth(a.speedPing))
	mux.HandleFunc("POST /speedtest/download", a.requireAuth(a.speedDownload))
	mux.HandleFunc("POST /speedtest/upload", a.requireAuth(a.speedUpload))
	mux.HandleFunc("POST /speedtest/internet", a.requireAuth(a.speedInternet))
	mux.HandleFunc("GET /tunnels", a.requireAuth(a.tunnelsPage))
	mux.HandleFunc("POST /tunnels", a.requireAuth(a.createTunnel))
	mux.HandleFunc("POST /tunnels/{id}/{action}", a.requireAuth(a.tunnelAction))
	// Terminal (auth + CSRF)
	mux.HandleFunc("GET /terminal/sesiones", a.requireAuth(a.term.listSessions))
	mux.HandleFunc("POST /terminal/sesiones", a.requireAuth(a.term.createOrResume))
	mux.HandleFunc("POST /terminal/sesiones/orden", a.requireAuth(a.term.reorder))
	mux.HandleFunc("GET /terminal/sesiones/{id}/flujo", a.requireAuth(a.term.stream))
	mux.HandleFunc("POST /terminal/sesiones/{id}/entrada", a.requireAuth(a.term.input))
	mux.HandleFunc("POST /terminal/sesiones/{id}/tamano", a.requireAuth(a.term.resize))
	mux.HandleFunc("POST /terminal/sesiones/{id}/cerrar", a.requireAuth(a.term.close))
	mux.HandleFunc("POST /terminal/sesiones/{id}/renombrar", a.requireAuth(a.term.rename))
	mux.HandleFunc("POST /terminal/sesiones/{id}/reiniciar", a.requireAuth(a.term.restart))
	mux.HandleFunc("POST /terminal/sesiones/{id}/dividir", a.requireAuth(a.term.dividir))
	mux.HandleFunc("POST /terminal/sesiones/{id}/desdividir", a.requireAuth(a.term.desdividir))
	mux.HandleFunc("POST /terminal/sesiones/{id}/division", a.requireAuth(a.term.division))
	// Assets sin CDN
	mux.HandleFunc("GET /assets/thowikit.css", asset(design.CSS(), "text/css; charset=utf-8"))
	mux.HandleFunc("GET /assets/xterm.css", asset(terminal.VendorCSS(), "text/css; charset=utf-8"))
	mux.HandleFunc("GET /assets/xterm.js", asset(terminal.VendorJS(), "text/javascript; charset=utf-8"))
	mux.HandleFunc("GET /assets/addon-fit.js", asset(terminal.FitJS(), "text/javascript; charset=utf-8"))
	for name := range staticAssets {
		if name == "site.webmanifest" {
			continue // dinamico: nombre/icono de la instancia
		}
		mux.HandleFunc("GET /assets/"+name, serveStaticAsset(name))
	}
	mux.HandleFunc("GET /favicon.ico", a.faviconHandler)
	mux.HandleFunc("GET /site.webmanifest", a.manifestHandler)
	mux.HandleFunc("GET /assets/site.webmanifest", a.manifestHandler)
	mux.HandleFunc("GET /robots.txt", robotsTxt)
	// MCP + OAuth
	mux.HandleFunc("POST /mcp", a.mcp)
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	})
	mux.HandleFunc("GET /.well-known/oauth-protected-resource", a.protectedResource)
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", a.protectedResource)
	mux.HandleFunc("GET /.well-known/oauth-authorization-server", a.authServerMetadata)
	mux.HandleFunc("POST /oauth/register", a.oauthRegister)
	mux.HandleFunc("GET /oauth/authorize", a.oauthAuthorizePage)
	mux.HandleFunc("POST /oauth/authorize", a.oauthAuthorize)
	mux.HandleFunc("POST /oauth/token", a.oauthToken)
	return a.hostGuard(mux)
}

func asset(body []byte, ctype string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ctype)
		w.Header().Set("Cache-Control", "public, max-age=86400")
		_, _ = w.Write(body)
	}
}

type cspNonceKey struct{}

// cspNonce: nonce por peticion para los dos scripts inline (tema y
// JSON-LD); el resto del JS es externo y del mismo origen.
func cspNonce(r *http.Request) string {
	if v, ok := r.Context().Value(cspNonceKey{}).(string); ok {
		return v
	}
	return ""
}

// longLived: rutas donde un deadline corto romperia el uso legitimo
// (SSE terminal/speedtest, subidas y descargas de hasta 2 GiB, MCP con
// herramientas largas, modulos). Esas llevan sus propios limites.
func longLived(path string) bool {
	switch {
	case path == "/mcp",
		strings.HasPrefix(path, "/speedtest/"),
		strings.HasPrefix(path, "/upload/"),
		strings.HasPrefix(path, "/download/"),
		strings.HasPrefix(path, "/modules/"),
		strings.HasSuffix(path, "/flujo"): // SSE de terminal
		return true
	}
	return false
}

// bodyLimit: tope de cuerpo por ruta (0 = sin tope aqui, la ruta pone
// el suyo en streaming: subida 2 GiB y speedtest upload).
func bodyLimit(path string) int64 {
	switch {
	case strings.HasPrefix(path, "/upload/"), path == "/speedtest/upload":
		return 0
	case path == "/login", path == "/oauth/token", path == "/oauth/authorize":
		return 16 << 10
	case path == "/oauth/register":
		return 64 << 10
	case path == "/modules/skills/upload", path == "/modules/skills/import":
		return 18 << 20 // skill de hasta 16 MiB + holgura multipart
	case path == "/mcp", strings.HasPrefix(path, "/modules/"):
		return 8 << 20
	case strings.HasPrefix(path, "/terminal/"):
		return 4 << 20 // pegado grande en la terminal
	default:
		return 1 << 20
	}
}

// hostGuard: con APP_URL definida el Host debe coincidir; sin ella no
// se valida el Host (proxy o dominio no fijo). Ademas pone cabeceras
// de seguridad (CSP con nonce, anti-clickjacking, HSTS solo https),
// limites de cuerpo y plazos de lectura/escritura por ruta.
func (a *app) hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if a.cfg.AppURL != "" {
			u, _ := url.Parse(a.cfg.AppURL)
			if !strings.EqualFold(r.Host, u.Host) {
				http.Error(w, "host no valido", http.StatusMisdirectedRequest)
				return
			}
		}
		nonce := randToken(16)
		r = r.WithContext(context.WithValue(r.Context(), cspNonceKey{}, nonce))
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		// Sin form-action: el POST de autorizacion OAuth redirige al
		// cliente (otro origen) y Chrome lo bloquearia. style-src
		// unsafe-inline porque el renderer DOM de xterm inyecta un
		// <style> con los colores ANSI del tema: sin esto htop/btop
		// se ven sin colores. script-src sigue con nonce.
		h.Set("Content-Security-Policy",
			"default-src 'self'; script-src 'self' 'nonce-"+nonce+"'; "+
				"style-src 'self' 'unsafe-inline'; "+
				"img-src 'self' data:; font-src 'self' data:; "+
				"connect-src 'self'; media-src 'self'; manifest-src 'self'; "+
				"object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
		if strings.HasPrefix(a.origin(r), "https://") {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		if r.Body != nil {
			if max := bodyLimit(r.URL.Path); max > 0 {
				r.Body = http.MaxBytesReader(w, r.Body, max)
			}
		}
		if !longLived(r.URL.Path) {
			rc := http.NewResponseController(w)
			_ = rc.SetReadDeadline(time.Now().Add(60 * time.Second))
			_ = rc.SetWriteDeadline(time.Now().Add(120 * time.Second))
		}
		next.ServeHTTP(w, r)
	})
}

// origin devuelve el origen publico: APP_URL si esta definida, si no el
// del request (respetando X-Forwarded-Proto tras un proxy).
func (a *app) origin(r *http.Request) string {
	if a.cfg.AppURL != "" {
		return a.cfg.AppURL
	}
	scheme, host := "http", r.Host
	if r.TLS != nil {
		scheme = "https"
	}
	if a.limit.trustedRemote(r) {
		if proto := forwardedProto(r); proto != "" {
			scheme = proto
		}
		if fh := forwardedHost(r); fh != "" {
			host = fh
		}
	}
	return scheme + "://" + host
}

// forwardedProto: esquema publico tras proxy confiable. Acepta
// X-Forwarded-Proto (primer valor si viene lista "https, http") y
// Forwarded: proto=https. Modal y otros proxies TLS no siempre
// mandan la primera forma exacta; sin esto el issuer OAuth salia
// http tras un proxy https.
func forwardedProto(r *http.Request) string {
	if v := r.Header.Get("X-Forwarded-Proto"); v != "" {
		first := strings.ToLower(strings.TrimSpace(strings.Split(v, ",")[0]))
		if first == "https" || first == "http" {
			return first
		}
	}
	for _, part := range strings.Split(r.Header.Get("Forwarded"), ",") {
		for _, kv := range strings.Split(part, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(kv), "=")
			if ok && strings.EqualFold(k, "proto") {
				v = strings.ToLower(strings.Trim(strings.TrimSpace(v), "\""))
				if v == "https" || v == "http" {
					return v
				}
			}
		}
	}
	return ""
}

// forwardedHost: host publico tras proxy confiable
// (X-Forwarded-Host, primer valor, validado sin espacios ni ruta).
func forwardedHost(r *http.Request) string {
	v := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Host"), ",")[0])
	if v == "" || strings.ContainsAny(v, " /\\@") {
		return ""
	}
	return v
}

// secureCookie: Secure solo cuando el origen publico es https
// (APP_URL https, TLS directo o X-Forwarded-Proto https de un
// proxy confiable segun TRUST_PROXY). En LAN por HTTP claro la
// cookie no puede llevar Secure o el navegador no la enviaria y
// el panel dejaria de funcionar: ese riesgo se documenta y se
// acota con HOST=127.0.0.1 tras proxy (TS-28).
func (a *app) secureCookie(r *http.Request) bool {
	return strings.HasPrefix(a.origin(r), "https://")
}
