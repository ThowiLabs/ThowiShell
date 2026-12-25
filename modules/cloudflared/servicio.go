package cloudflared

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/thowishell/internal/cloudflaredbin"
)

// --- datos persistidos ---

type tunel struct {
	ID        string
	Name      string
	Hostname  string
	Port      int
	Desired   bool
	CreatedAt int64
	LastError string
}

func (m *module) filas() ([]tunel, error) {
	rows, err := m.core.DB().Query(`SELECT id,name,hostname,port,desired,created_at,last_error
		FROM cloudflared_tunnels ORDER BY hostname`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []tunel
	for rows.Next() {
		var t tunel
		var desired int
		if err := rows.Scan(&t.ID, &t.Name, &t.Hostname, &t.Port, &desired, &t.CreatedAt, &t.LastError); err != nil {
			return nil, err
		}
		t.Desired = desired == 1
		out = append(out, t)
	}
	return out, rows.Err()
}

func (m *module) fila(hostname string) (tunel, bool) {
	filas, err := m.filas()
	if err != nil {
		return tunel{}, false
	}
	for _, f := range filas {
		if f.Hostname == hostname {
			return f, true
		}
	}
	return tunel{}, false
}

func (m *module) guardarFila(t tunel) error {
	_, err := m.core.DB().Exec(`INSERT INTO cloudflared_tunnels(id,name,hostname,port,desired,created_at,last_error)
		VALUES(?,?,?,?,?,?,?)
		ON CONFLICT(hostname) DO UPDATE SET id=excluded.id,name=excluded.name,port=excluded.port,
			desired=excluded.desired,last_error=excluded.last_error`,
		t.ID, t.Name, t.Hostname, t.Port, boolInt(t.Desired), t.CreatedAt, t.LastError)
	return err
}

func (m *module) marcarError(hostname, msg string) {
	_, _ = m.core.DB().Exec(`UPDATE cloudflared_tunnels SET last_error=? WHERE hostname=?`,
		recortar(msg, 500), hostname)
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- validacion ---

var (
	reEtiqueta = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	reUUID     = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reNombre   = regexp.MustCompile(`^thowishell-[a-z0-9][a-z0-9-]{0,58}$`)
)

// validarHostname acepta dominio raiz o subdominio en ASCII/punycode,
// sin esquema, puerto, ruta ni comodin.
func validarHostname(crudo string) (string, error) {
	h := strings.ToLower(strings.TrimSpace(crudo))
	h = strings.TrimSuffix(h, ".")
	if h == "" || len(h) > 253 {
		return "", fmt.Errorf("dominio invalido: escribe un dominio o subdominio, ej. app.ejemplo.com")
	}
	if strings.ContainsAny(h, " /\\:@_*?#[]!\"'<>|") || strings.Contains(h, "..") {
		return "", fmt.Errorf("dominio invalido %q: sin esquema, puerto, ruta ni comodin, ej. app.ejemplo.com", crudo)
	}
	etiquetas := strings.Split(h, ".")
	if len(etiquetas) < 2 {
		return "", fmt.Errorf("dominio invalido %q: falta la extension, ej. app.ejemplo.com", crudo)
	}
	for _, e := range etiquetas {
		if !reEtiqueta.MatchString(e) {
			return "", fmt.Errorf("dominio invalido %q: cada parte va con letras, numeros y guiones", crudo)
		}
	}
	tld := etiquetas[len(etiquetas)-1]
	if len(tld) < 2 || strings.Trim(tld, "abcdefghijklmnopqrstuvwxyz") != "" {
		return "", fmt.Errorf("dominio invalido %q: la extension debe ser de letras, ej. .com", crudo)
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") ||
		strings.HasSuffix(h, ".internal") || strings.HasSuffix(h, ".home") || strings.HasSuffix(h, ".lan") {
		return "", fmt.Errorf("dominio invalido %q: debe ser un dominio publico de tu cuenta de Cloudflare", crudo)
	}
	return h, nil
}

func validarPuerto(p int) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("puerto invalido %d: debe estar entre 1 y 65535", p)
	}
	return nil
}

// nombreTunel deriva un nombre estable y unico por dominio.
func nombreTunel(hostname string) string {
	slug := strings.ReplaceAll(hostname, ".", "-")
	if len(slug) > 38 {
		slug = strings.Trim(slug[:38], "-")
	}
	suma := sha256.Sum256([]byte(hostname))
	return "thowishell-" + slug + "-" + hex.EncodeToString(suma[:])[:8]
}

// --- ejecucion segura de cloudflared ---

// entorno limpio: sin variables TUNNEL_* heredadas que puedan
// inyectar token/credenciales ajenas, y con HOME en la carpeta del
// modulo para que el login escriba ahi su cert.pem.
func (m *module) entorno() []string {
	var env []string
	for _, kv := range os.Environ() {
		clave, _, _ := strings.Cut(kv, "=")
		mayus := strings.ToUpper(clave)
		if strings.HasPrefix(mayus, "TUNNEL_") || mayus == "HOME" || mayus == "USERPROFILE" {
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "HOME="+m.dir, "USERPROFILE="+m.dir)
	return env
}

// bufferSalida guarda la cola de la salida de un proceso (tope fijo).
type bufferSalida struct {
	mu  sync.Mutex
	buf []byte
}

const maxSalida = 64 << 10

func (b *bufferSalida) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > maxSalida {
		b.buf = append([]byte(nil), b.buf[len(b.buf)-maxSalida:]...)
	}
	return len(p), nil
}

func (b *bufferSalida) texto() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

type proceso struct {
	pid    int
	cancel context.CancelFunc
	done   chan error
	salida *bufferSalida
}

// ejecutar corre un comando corto con args (sin shell) y devuelve su
// salida acotada. El error lleva la cola saneada, nunca credenciales.
func (m *module) ejecutar(ctx context.Context, binary string, args []string) (string, error) {
	if m.ejecutarFn != nil {
		return m.ejecutarFn(ctx, binary, args)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Env = m.entorno()
	salida := &bufferSalida{}
	cmd.Stdout = salida
	cmd.Stderr = salida
	err := cmd.Run()
	texto := salida.texto()
	if err != nil {
		return texto, fmt.Errorf("%s", m.sanear(ultimaLineaUtil(texto, err)))
	}
	return texto, nil
}

// lanzar arranca un proceso largo (login o tunel) con args, sin shell.
func (m *module) lanzar(ctx context.Context, binary string, args []string) (*proceso, error) {
	if m.lanzarFn != nil {
		return m.lanzarFn(ctx, binary, args)
	}
	pctx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(pctx, binary, args...)
	cmd.Env = m.entorno()
	salida := &bufferSalida{}
	cmd.Stdout = salida
	cmd.Stderr = salida
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, fmt.Errorf("arrancar cloudflared: %w", err)
	}
	p := &proceso{pid: cmd.Process.Pid, cancel: cancel, done: make(chan error, 1), salida: salida}
	go func() { p.done <- cmd.Wait() }()
	return p, nil
}

var (
	reTokenLargo = regexp.MustCompile(`(?i)(token|secret|credentials?-?contents?|password)([=:\s]+)\S+`)
	reURLLogin   = regexp.MustCompile(`https://dash\.cloudflare\.com/argotunnel[^\s"'<>]*`)
)

// sanear quita rutas de credenciales, tokens y la URL de login de un
// texto antes de mostrarlo o guardarlo.
func (m *module) sanear(texto string) string {
	if m.dir != "" {
		texto = strings.ReplaceAll(texto, m.dir, "<datos>")
	}
	if home := m.home(); home != "" {
		texto = strings.ReplaceAll(texto, filepath.Join(home, ".cloudflared"), "<credenciales>")
	}
	texto = reURLLogin.ReplaceAllString(texto, "<url-de-autorizacion>")
	texto = reTokenLargo.ReplaceAllString(texto, "$1$2***")
	return recortar(strings.TrimSpace(texto), 500)
}

func ultimaLineaUtil(texto string, err error) string {
	lineas := strings.Split(strings.TrimSpace(texto), "\n")
	for i := len(lineas) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lineas[i])
		// Fuera prefijos de log de cloudflared (fecha/hora/nivel).
		if idx := strings.Index(l, " ERR "); idx >= 0 {
			return strings.TrimSpace(l[idx+5:])
		}
		if l != "" && !strings.HasPrefix(l, "{") {
			return l
		}
	}
	if err != nil {
		return err.Error()
	}
	return "cloudflared fallo sin salida"
}

func recortar(s string, max int) string {
	if len(s) > max {
		return s[:max] + "..."
	}
	return s
}

// binario devuelve el ejecutable listo o el error claro de que falta.
func (m *module) binario() (cloudflaredbin.Info, error) {
	info := m.detectar()
	if info.Installed {
		return info, nil
	}
	if info.Error != "" {
		return info, fmt.Errorf("%s", info.Error)
	}
	return info, fmt.Errorf("cloudflared no esta instalado: instalalo desde el panel Modulos > Cloudflared o con cloudflared_install")
}

func (m *module) certOError() (string, error) {
	cert, _ := m.cert()
	if cert == "" {
		return "", fmt.Errorf("cuenta de Cloudflare sin conectar: inicia sesion desde el panel Modulos > Cloudflared o con cloudflared_login y abre la URL de autorizacion")
	}
	return cert, nil
}

// --- estado e instalacion ---

type estadoLogin struct {
	Conectado         bool   `json:"conectado"`
	Origen            string `json:"origen,omitempty"` // modulo, existente
	CertificadoValido bool   `json:"certificado_valido"`
	Certificado       string `json:"certificado,omitempty"` // valido, invalido, vencido, ausente
	EnCurso           bool   `json:"login_en_curso"`
	URL               string `json:"url_autorizacion,omitempty"`
	Error             string `json:"error,omitempty"`
}

func (m *module) estadoLoginActual() estadoLogin {
	info := m.revisarCert()
	estado := estadoLogin{
		Conectado:         info.valido,
		CertificadoValido: info.valido,
		Certificado:       info.detalle,
	}
	if info.valido {
		estado.Origen = info.origen
		estado.Certificado = "valido"
	}
	if enCurso := m.loginEnCurso(); enCurso != nil {
		estado.EnCurso = true
		estado.URL = enCurso.url
	}
	m.mu.Lock()
	estado.Error = m.loginError
	m.mu.Unlock()
	return estado
}

func (m *module) estado() map[string]any {
	info := m.detectar()
	instalado := map[string]any{
		"instalado":      info.Installed,
		"puede_instalar": info.CanInstall,
	}
	if info.Installed {
		instalado["origen"] = info.Source
		instalado["ruta"] = info.Path
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		instalado["version"] = m.version(ctx, info.Path)
		cancel()
	} else if info.Error != "" {
		instalado["error"] = info.Error
	}
	login := m.estadoLoginActual()
	m.mu.Lock()
	corriendo := len(m.running)
	m.mu.Unlock()
	filas, _ := m.filas()
	return map[string]any{
		"cloudflared": instalado,
		"cuenta":      login,
		"dominios":    len(filas),
		"corriendo":   corriendo,
	}
}

func (m *module) instalar(ctx context.Context) (cloudflaredbin.Info, error) {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	fn := m.instalarFn
	if fn == nil {
		fn = func(ctx context.Context) (cloudflaredbin.Info, error) {
			return cloudflaredbin.Install(ctx, m.configurado(), m.core.DataDir())
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	info, err := fn(ctx)
	m.invalidarCache()
	if err == nil && info.Version == "" && info.Installed {
		info.Version = m.version(ctx, info.Path)
	}
	return info, err
}

// --- login guiado ---

type loginState struct {
	cancel context.CancelFunc
	url    string
	done   chan struct{}
	motivo string // cancelado por el usuario (antes de cancelar)
}

func (m *module) loginEnCurso() *loginState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.login
}

// iniciarLogin arranca `cloudflared tunnel login`, espera la URL de
// autorizacion y deja un hilo que detecta el cert.pem al completar.
func (m *module) iniciarLogin(force bool) (estadoLogin, error) {
	if _, origen := m.cert(); origen != "" && !force {
		return m.estadoLoginActual(), nil
	}
	if enCurso := m.loginEnCurso(); enCurso != nil && enCurso.url != "" {
		return m.estadoLoginActual(), nil
	}
	info, err := m.binario()
	if err != nil {
		return estadoLogin{}, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if enCurso := m.loginEnCurso(); enCurso != nil {
		return m.estadoLoginActual(), nil
	}
	if err := m.asegurarDir(); err != nil {
		return estadoLogin{}, err
	}
	ctx, cancel := context.WithTimeout(m.ctx, loginTimeout)
	proc, err := m.lanzar(ctx, info.Path, []string{"tunnel", "--no-autoupdate", "login"})
	if err != nil {
		cancel()
		return estadoLogin{}, err
	}
	estado := &loginState{cancel: cancel, done: make(chan struct{})}
	m.mu.Lock()
	m.login = estado
	m.loginError = ""
	m.mu.Unlock()
	go m.esperarLogin(estado, proc)

	// Espera breve a la URL (o a que el proceso muera/cert aparezca).
	limite := time.Now().Add(20 * time.Second)
	for time.Now().Before(limite) {
		if url := reURLLogin.FindString(proc.salida.texto()); url != "" {
			m.mu.Lock()
			estado.url = url
			m.mu.Unlock()
			return m.estadoLoginActual(), nil
		}
		select {
		case <-estado.done:
			_, origen := m.cert()
			m.mu.Lock()
			errLogin := m.loginError
			m.mu.Unlock()
			if origen != "" {
				return m.estadoLoginActual(), nil
			}
			if errLogin != "" {
				return estadoLogin{}, fmt.Errorf("%s", errLogin)
			}
			return estadoLogin{}, fmt.Errorf("el login termino sin certificado; intentalo de nuevo")
		case <-time.After(200 * time.Millisecond):
		}
	}
	return m.estadoLoginActual(), fmt.Errorf("cloudflared no entrego la URL de autorizacion a tiempo; revisa el estado o cancela el login")
}

func (m *module) esperarLogin(estado *loginState, proc *proceso) {
	err := <-proc.done
	estado.cancel()
	// Al completar, cloudflared deja el cert en <HOME>/.cloudflared.
	infoCert := m.revisarCert()
	origen := ""
	if infoCert.valido {
		origen = infoCert.origen
	}
	m.mu.Lock()
	if m.login == estado {
		m.login = nil
	}
	if origen == "" {
		if estado.motivo == "cancelado" {
			m.loginError = ""
		} else if err != nil {
			m.loginError = "login no completado: " + m.sanear(ultimaLineaUtil(proc.salida.texto(), err))
		} else if infoCert.detalle == "invalido" || infoCert.detalle == "vencido" {
			m.loginError = "login no completado: el certificado quedo " + infoCert.detalle + "; intentalo de nuevo"
		} else {
			m.loginError = "login no completado: no aparecio el certificado"
		}
	} else {
		m.loginError = ""
	}
	m.mu.Unlock()
	if origen != "" {
		m.protegerArchivos()
		if m.core != nil {
			m.core.Logf("cloudflared: cuenta de Cloudflare conectada")
		}
	}
	close(estado.done)
}

func (m *module) cancelarLogin() {
	if enCurso := m.loginEnCurso(); enCurso != nil {
		enCurso.motivo = "cancelado"
		enCurso.cancel()
		<-enCurso.done
	}
}

// --- chequeo de dominio ---

type chequeo struct {
	Hostname             string `json:"hostname"`
	Existe               bool   `json:"existe_en_dns"`
	Tipo                 string `json:"tipo"` // cname, a/aaaa, ninguno
	Destino              string `json:"destino,omitempty"`
	EsDeEsteModulo       bool   `json:"es_de_este_modulo"`
	TunelEnCuenta        bool   `json:"tunel_con_ese_nombre_en_cuenta"`
	RequiereConfirmacion bool   `json:"requiere_confirmacion"`
	Detalle              string `json:"detalle"`
	fila                 *tunel
}

func (m *module) revisarDominio(ctx context.Context, hostname string) (chequeo, error) {
	c := chequeo{Hostname: hostname, Tipo: "ninguno"}
	if fila, ok := m.fila(hostname); ok {
		c.EsDeEsteModulo = true
		copia := fila
		c.fila = &copia
	}
	lookupCNAME := m.lookupCNAME
	if lookupCNAME == nil {
		lookupCNAME = func(ctx context.Context, host string) (string, error) {
			return net.DefaultResolver.LookupCNAME(ctx, host)
		}
	}
	lookupHost := m.lookupHost
	if lookupHost == nil {
		lookupHost = func(ctx context.Context, host string) ([]string, error) {
			return net.DefaultResolver.LookupHost(ctx, host)
		}
	}
	ctxDNS, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	destino, errCNAME := lookupCNAME(ctxDNS, hostname)
	if errCNAME == nil {
		destino = strings.TrimSuffix(strings.ToLower(destino), ".")
		if destino != "" && destino != hostname {
			c.Existe = true
			c.Tipo = "cname"
			c.Destino = destino
		}
	}
	direcciones, errHost := lookupHost(ctxDNS, hostname)
	if errHost == nil && len(direcciones) > 0 {
		c.Existe = true
		if c.Tipo == "ninguno" {
			c.Tipo = "a/aaaa"
		}
	}
	if !c.Existe && errCNAME != nil && errHost != nil && !esNXDOMAIN(errCNAME) && !esNXDOMAIN(errHost) {
		return c, fmt.Errorf("no se pudo verificar el DNS de %s (%s); intentalo de nuevo", hostname, m.sanear(errHost.Error()))
	}
	// Tuneles de la cuenta con el nombre que usaria este dominio.
	if cert, _ := m.cert(); cert != "" {
		if info, err := m.binario(); err == nil {
			if tuneles, err := m.listarCuenta(ctx, info.Path, cert); err == nil {
				for _, t := range tuneles {
					if t.Name == nombreTunel(hostname) && (c.fila == nil || t.ID != c.fila.ID) {
						c.TunelEnCuenta = true
					}
				}
			}
		}
	}
	switch {
	case c.fila != nil && c.Existe && c.Destino != "" && c.Destino != c.fila.ID+".cfargotunnel.com":
		c.RequiereConfirmacion = true
		c.Detalle = "el dominio es de este modulo pero su DNS apunta a otro destino (" + c.Destino + "); reemplazarlo exige confirmacion"
	case c.fila != nil:
		c.Detalle = "dominio ya creado por este modulo"
	case c.Existe && c.Destino != "":
		c.RequiereConfirmacion = true
		if strings.HasSuffix(c.Destino, ".cfargotunnel.com") {
			c.Detalle = "el dominio ya apunta a otro tunel de Cloudflare (" + c.Destino + "); reemplazarlo exige confirmacion"
		} else {
			c.Detalle = "el dominio ya tiene un CNAME a " + c.Destino + "; reemplazarlo exige confirmacion"
		}
	case c.Existe:
		c.RequiereConfirmacion = true
		c.Detalle = "el dominio ya resuelve en DNS (registros A/AAAA, posiblemente proxied por Cloudflare); reemplazarlo exige confirmacion"
	case c.TunelEnCuenta:
		c.Detalle = "no hay DNS, pero en la cuenta ya existe un tunel con el nombre de este dominio creado fuera del modulo"
	default:
		c.Detalle = "dominio libre en DNS"
	}
	return c, nil
}

func esNXDOMAIN(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

type tunelCuenta struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

func (m *module) listarCuenta(ctx context.Context, binary, cert string) ([]tunelCuenta, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	salida, err := m.ejecutar(ctx, binary, []string{
		"tunnel", "--no-autoupdate", "--origincert", cert, "list", "--output", "json"})
	if err != nil {
		return nil, fmt.Errorf("listar tuneles de la cuenta: %w", err)
	}
	var tuneles []tunelCuenta
	if err := json.Unmarshal([]byte(extraerJSON(salida)), &tuneles); err != nil {
		return nil, fmt.Errorf("respuesta de cloudflared al listar tuneles ilegible")
	}
	return tuneles, nil
}

// extraerJSON recorta logs alrededor del primer objeto/arreglo JSON.
func extraerJSON(s string) string {
	inicio := strings.IndexAny(s, "[{")
	if inicio < 0 {
		return s
	}
	fin := strings.LastIndexAny(s, "]}")
	if fin < inicio {
		return s[inicio:]
	}
	return s[inicio : fin+1]
}

// --- crear / iniciar / detener / eliminar ---

var errConflicto = errors.New("conflicto")

type errorConflicto struct{ chequeo chequeo }

func (e *errorConflicto) Error() string {
	return e.chequeo.Detalle + ": no se toco nada; confirma expresamente para reemplazar el DNS existente"
}
func (e *errorConflicto) Is(target error) bool { return target == errConflicto }

func (m *module) credPath(nombre string) string {
	return filepath.Join(m.dir, nombre+".json")
}
func (m *module) configPath(nombre string) string {
	return filepath.Join(m.dir, nombre+".yml")
}

func (m *module) crearDominio(ctx context.Context, hostname string, port int, confirm bool) (tunel, chequeo, error) {
	hostname, err := validarHostname(hostname)
	if err != nil {
		return tunel{}, chequeo{}, err
	}
	if err := validarPuerto(port); err != nil {
		return tunel{}, chequeo{}, err
	}
	info, err := m.binario()
	if err != nil {
		return tunel{}, chequeo{}, err
	}
	cert, err := m.certOError()
	if err != nil {
		return tunel{}, chequeo{}, err
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()

	c, err := m.revisarDominio(ctx, hostname)
	if err != nil {
		return tunel{}, c, err
	}
	if c.RequiereConfirmacion && !confirm {
		return tunel{}, c, &errorConflicto{chequeo: c}
	}

	var fila tunel
	if c.fila != nil {
		fila = *c.fila
		fila.Port = port
	} else {
		if c.TunelEnCuenta {
			return tunel{}, c, fmt.Errorf("en la cuenta ya existe un tunel llamado %s creado fuera del modulo y sin credenciales locales; eliminalo en Cloudflare o usa otro dominio", nombreTunel(hostname))
		}
		filas, err := m.filas()
		if err != nil {
			return tunel{}, c, err
		}
		if len(filas) >= maxDominios {
			return tunel{}, c, fmt.Errorf("tope de %d dominios del modulo alcanzado; elimina alguno primero", maxDominios)
		}
		fila, err = m.crearTunelCuenta(ctx, info.Path, cert, hostname, port)
		if err != nil {
			return tunel{}, c, err
		}
	}

	// DNS: si el dominio ya era del modulo y su DNS ya existe sin
	// destino ajeno conocido, ya esta apuntado; no se re-apunta.
	yaApuntado := c.fila != nil && c.Existe && !c.RequiereConfirmacion
	if !yaApuntado {
		args := []string{"tunnel", "--no-autoupdate", "--origincert", cert, "route", "dns"}
		if confirm && c.Existe {
			args = append(args, "--overwrite-dns")
		}
		args = append(args, fila.ID, hostname)
		ctxRuta, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, errRuta := m.ejecutar(ctxRuta, info.Path, args)
		cancel()
		if errRuta != nil {
			fila.Desired = false
			fila.LastError = "route dns: " + errRuta.Error()
			_ = m.guardarFila(fila)
			return fila, c, fmt.Errorf("tunel creado pero el DNS no se pudo apuntar: %s. Si el dominio ya tenia DNS, reintenta confirmando el reemplazo", errRuta)
		}
	}

	fila.Desired = true
	fila.LastError = ""
	if err := m.guardarFila(fila); err != nil {
		return fila, c, err
	}
	if err := m.escribirConfig(fila); err != nil {
		return fila, c, err
	}
	m.asegurarSupervisor(fila)
	if err := m.esperarArranque(fila.Hostname); err != nil {
		return fila, c, err
	}
	return fila, c, nil
}

func (m *module) crearTunelCuenta(ctx context.Context, binary, cert, hostname string, port int) (tunel, error) {
	if err := m.asegurarDir(); err != nil {
		return tunel{}, err
	}
	nombre := nombreTunel(hostname)
	cred := m.credPath(nombre)
	_ = os.Remove(cred)
	ctxCrear, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	salida, err := m.ejecutar(ctxCrear, binary, []string{
		"tunnel", "--no-autoupdate", "--origincert", cert, "create",
		"--output", "json", "--credentials-file", cred, nombre})
	if err != nil {
		return tunel{}, fmt.Errorf("crear el tunel en Cloudflare: %w", err)
	}
	id := extraerUUID(salida)
	if id == "" {
		return tunel{}, fmt.Errorf("cloudflared creo el tunel pero no devolvio su identificador; revisa la cuenta antes de reintentar")
	}
	if !esRegularNoVacio(cred) {
		// Sin credenciales locales el tunel no se puede correr:
		// se borra de la cuenta para no dejar huerfanos.
		_, _ = m.ejecutar(ctxCrear, binary, []string{
			"tunnel", "--no-autoupdate", "--origincert", cert, "delete", id})
		return tunel{}, fmt.Errorf("cloudflared no dejo el archivo de credenciales del tunel; se elimino el tunel recien creado, intentalo de nuevo")
	}
	_ = os.Chmod(cred, 0o600)
	fila := tunel{ID: id, Name: nombre, Hostname: hostname, Port: port,
		CreatedAt: time.Now().Unix()}
	if err := m.guardarFila(fila); err != nil {
		return tunel{}, err
	}
	return fila, nil
}

var reUUIDenTexto = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)

func extraerUUID(salida string) string {
	var datos struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(extraerJSON(salida)), &datos); err == nil && reUUID.MatchString(datos.ID) {
		return strings.ToLower(datos.ID)
	}
	if id := reUUIDenTexto.FindString(salida); id != "" {
		return strings.ToLower(id)
	}
	return ""
}

// escribirConfig deja el YAML de ingress del tunel (0600): un solo
// hostname hacia el puerto local y 404 para el resto.
func (m *module) escribirConfig(fila tunel) error {
	if !reNombre.MatchString(fila.Name) || !reUUID.MatchString(fila.ID) {
		return fmt.Errorf("datos del tunel invalidos en la base local")
	}
	if err := m.asegurarDir(); err != nil {
		return err
	}
	cred := m.credPath(fila.Name)
	contenido := "tunnel: " + fila.ID + "\n" +
		"credentials-file: " + yamlComilla(cred) + "\n" +
		"ingress:\n" +
		"  - hostname: " + fila.Hostname + "\n" +
		"    service: http://localhost:" + strconv.Itoa(fila.Port) + "\n" +
		"  - service: http_status:404\n"
	ruta := m.configPath(fila.Name)
	tmp := ruta + ".tmp"
	if err := os.WriteFile(tmp, []byte(contenido), 0o600); err != nil {
		return fmt.Errorf("escribir config del tunel: %w", err)
	}
	if err := os.Rename(tmp, ruta); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("escribir config del tunel: %w", err)
	}
	_ = os.Chmod(ruta, 0o600)
	return nil
}

func yamlComilla(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}

// --- supervisor del proceso del tunel ---

type supervisor struct {
	cancel context.CancelFunc
	done   chan struct{}
	mu     sync.Mutex
	pid    int
	salida *bufferSalida
}

func (s *supervisor) estado() (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	texto := ""
	if s.salida != nil {
		texto = s.salida.texto()
	}
	return s.pid, texto
}

func (m *module) asegurarSupervisor(fila tunel) {
	m.mu.Lock()
	if m.running == nil {
		m.running = map[string]*supervisor{}
	}
	if _, ok := m.running[fila.Hostname]; ok {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(m.ctx)
	sup := &supervisor{cancel: cancel, done: make(chan struct{})}
	m.running[fila.Hostname] = sup
	m.mu.Unlock()
	go m.supervisar(ctx, sup, fila.Hostname)
}

// supervisar corre el tunel y lo relanza con backoff mientras siga
// activado; muere al detenerlo, desactivar el modulo o apagar.
func (m *module) supervisar(ctx context.Context, sup *supervisor, hostname string) {
	defer func() {
		m.mu.Lock()
		if m.running[hostname] == sup {
			delete(m.running, hostname)
		}
		m.mu.Unlock()
		close(sup.done)
	}()
	espera := m.esperaBase
	if espera <= 0 {
		espera = 5 * time.Second
	}
	for {
		fila, ok := m.fila(hostname)
		if !ok || !fila.Desired || ctx.Err() != nil {
			return
		}
		inicio := time.Now()
		err := m.correrTunel(ctx, sup, fila)
		if ctx.Err() != nil {
			return
		}
		msg := "cloudflared termino"
		if err != nil {
			msg = err.Error()
		}
		m.marcarError(hostname, msg)
		if m.core != nil {
			m.core.Logf("cloudflared: tunel %s termino (%s); reintento en %s", hostname, msg, espera)
		}
		if time.Since(inicio) > time.Minute {
			espera = m.esperaBase
			if espera <= 0 {
				espera = 5 * time.Second
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(espera):
		}
		if espera < time.Minute {
			espera *= 2
			if espera > time.Minute {
				espera = time.Minute
			}
		}
	}
}

func (m *module) correrTunel(ctx context.Context, sup *supervisor, fila tunel) error {
	info, err := m.binario()
	if err != nil {
		return err
	}
	if err := m.escribirConfig(fila); err != nil {
		return err
	}
	if !esRegularNoVacio(m.credPath(fila.Name)) {
		return fmt.Errorf("faltan las credenciales locales del tunel de %s; elimina el dominio y crealo de nuevo", fila.Hostname)
	}
	proc, err := m.lanzar(ctx, info.Path, []string{
		"tunnel", "--no-autoupdate", "--config", m.configPath(fila.Name),
		"run", fila.ID})
	if err != nil {
		return err
	}
	sup.mu.Lock()
	sup.pid = proc.pid
	sup.salida = proc.salida
	sup.mu.Unlock()
	m.marcarError(fila.Hostname, "")
	err = <-proc.done
	sup.mu.Lock()
	sup.pid = 0
	sup.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("%s", m.sanear(ultimaLineaUtil(proc.salida.texto(), err)))
}

// esperarArranque da un margen a ver la conexion registrada; si el
// proceso muere enseguida devuelve su error saneado. Si sigue vivo
// sin confirmar, se considera iniciando (el supervisor reintenta).
func (m *module) esperarArranque(hostname string) error {
	espera := m.esperaArranque
	if espera <= 0 {
		espera = 8 * time.Second
	}
	limite := time.Now().Add(espera)
	for time.Now().Before(limite) {
		m.mu.Lock()
		sup := m.running[hostname]
		m.mu.Unlock()
		if sup == nil {
			if fila, ok := m.fila(hostname); ok && fila.LastError != "" {
				return fmt.Errorf("el tunel no arranco: %s", fila.LastError)
			}
			return fmt.Errorf("el tunel no arranco")
		}
		_, salida := sup.estado()
		if strings.Contains(salida, "Registered tunnel connection") ||
			strings.Contains(salida, "Connection registered") {
			return nil
		}
		select {
		case <-sup.done:
			if fila, ok := m.fila(hostname); ok && fila.LastError != "" {
				return fmt.Errorf("el tunel no arranco: %s", fila.LastError)
			}
			return fmt.Errorf("el tunel no arranco")
		case <-time.After(250 * time.Millisecond):
		}
	}
	return nil
}

func (m *module) iniciarDominio(hostname string) (tunel, error) {
	hostname, err := validarHostname(hostname)
	if err != nil {
		return tunel{}, err
	}
	fila, ok := m.fila(hostname)
	if !ok {
		return tunel{}, fmt.Errorf("ese dominio no es de este modulo; crealo con cloudflared_domain_create")
	}
	if _, err := m.binario(); err != nil {
		return tunel{}, err
	}
	fila.Desired = true
	fila.LastError = ""
	if err := m.guardarFila(fila); err != nil {
		return tunel{}, err
	}
	m.asegurarSupervisor(fila)
	if err := m.esperarArranque(hostname); err != nil {
		return fila, err
	}
	return fila, nil
}

func (m *module) detenerDominio(hostname string) (tunel, error) {
	hostname, err := validarHostname(hostname)
	if err != nil {
		return tunel{}, err
	}
	fila, ok := m.fila(hostname)
	if !ok {
		return tunel{}, fmt.Errorf("ese dominio no es de este modulo")
	}
	fila.Desired = false
	if err := m.guardarFila(fila); err != nil {
		return tunel{}, err
	}
	m.pararSupervisor(hostname)
	return fila, nil
}

func (m *module) pararSupervisor(hostname string) {
	m.mu.Lock()
	sup := m.running[hostname]
	m.mu.Unlock()
	if sup == nil {
		return
	}
	sup.cancel()
	select {
	case <-sup.done:
	case <-time.After(15 * time.Second):
	}
}

func (m *module) eliminarDominio(ctx context.Context, hostname string) (tunel, error) {
	hostname, err := validarHostname(hostname)
	if err != nil {
		return tunel{}, err
	}
	fila, ok := m.fila(hostname)
	if !ok {
		return tunel{}, fmt.Errorf("ese dominio no es de este modulo")
	}
	info, err := m.binario()
	if err != nil {
		return tunel{}, err
	}
	cert, err := m.certOError()
	if err != nil {
		return tunel{}, fmt.Errorf("sin cuenta conectada no se puede eliminar el tunel en Cloudflare: %w", err)
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	fila.Desired = false
	_ = m.guardarFila(fila)
	m.pararSupervisor(hostname)

	ctxBorrar, cancel := context.WithTimeout(ctx, 60*time.Second)
	_, errBorrar := m.ejecutar(ctxBorrar, info.Path, []string{
		"tunnel", "--no-autoupdate", "--origincert", cert, "delete", fila.ID})
	cancel()
	if errBorrar != nil && !esNoExiste(errBorrar) {
		m.marcarError(hostname, "delete: "+errBorrar.Error())
		return fila, fmt.Errorf("no se pudo eliminar el tunel en Cloudflare (queda detenido): %w", errBorrar)
	}
	if reNombre.MatchString(fila.Name) {
		_ = os.Remove(m.credPath(fila.Name))
		_ = os.Remove(m.configPath(fila.Name))
	}
	_, err = m.core.DB().Exec(`DELETE FROM cloudflared_tunnels WHERE hostname=?`, hostname)
	return fila, err
}

func esNoExiste(err error) bool {
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "not found") || strings.Contains(s, "does not exist") ||
		strings.Contains(s, "no tunnel") || strings.Contains(s, "already deleted")
}

func (m *module) listar() []map[string]any {
	filas, _ := m.filas()
	out := []map[string]any{}
	for _, fila := range filas {
		m.mu.Lock()
		sup := m.running[fila.Hostname]
		m.mu.Unlock()
		estado := "detenido"
		pid := 0
		if sup != nil {
			pid, _ = sup.estado()
			if pid != 0 {
				estado = "corriendo"
			} else {
				estado = "reintentando"
			}
		}
		item := map[string]any{
			"hostname": fila.Hostname,
			"url":      "https://" + fila.Hostname,
			"puerto":   fila.Port,
			"estado":   estado,
			"activado": fila.Desired,
			"tunel":    fila.Name,
		}
		if pid != 0 {
			item["pid"] = pid
		}
		if fila.LastError != "" {
			item["ultimo_error"] = fila.LastError
		}
		out = append(out, item)
	}
	return out
}

// --- herramientas MCP (implementacion) ---

func (m *module) toolStatus(json.RawMessage) (string, bool) {
	return salidaJSON(m.estado())
}

func (m *module) toolInstall(json.RawMessage) (string, bool) {
	info, err := m.instalar(context.Background())
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(map[string]any{
		"instalado": true, "origen": info.Source, "ruta": info.Path, "version": info.Version})
}

func (m *module) toolLogin(raw json.RawMessage) (string, bool) {
	var args struct {
		Action string `json:"action"`
		Force  bool   `json:"force"`
	}
	_ = json.Unmarshal(raw, &args)
	if args.Action == "cancel" {
		m.cancelarLogin()
		return salidaJSON(map[string]any{"login_en_curso": false})
	}
	estado, err := m.iniciarLogin(args.Force)
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(estado)
}

func (m *module) toolDomainCheck(raw json.RawMessage) (string, bool) {
	var args struct {
		Hostname string `json:"hostname"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Hostname) == "" {
		return "hostname es obligatorio", true
	}
	hostname, err := validarHostname(args.Hostname)
	if err != nil {
		return salidaError(err)
	}
	c, err := m.revisarDominio(context.Background(), hostname)
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(c)
}

func (m *module) toolDomainCreate(raw json.RawMessage) (string, bool) {
	var args struct {
		Hostname string `json:"hostname"`
		Port     int    `json:"port"`
		Confirm  bool   `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Hostname) == "" || args.Port == 0 {
		return "hostname y port son obligatorios", true
	}
	fila, c, err := m.crearDominio(context.Background(), args.Hostname, args.Port, args.Confirm)
	if err != nil {
		if errors.Is(err, errConflicto) {
			datos, _ := json.Marshal(map[string]any{
				"error": err.Error(), "requiere_confirmacion": true, "chequeo": c})
			return string(datos), true
		}
		return salidaError(err)
	}
	return salidaJSON(map[string]any{
		"hostname": fila.Hostname, "url": "https://" + fila.Hostname,
		"puerto": fila.Port, "tunel": fila.Name, "estado": "corriendo"})
}

func (m *module) toolList(json.RawMessage) (string, bool) {
	return salidaJSON(map[string]any{"dominios": m.listar()})
}

func hostnameArg(raw json.RawMessage) (string, bool, error) {
	var args struct {
		Hostname string `json:"hostname"`
		Confirm  bool   `json:"confirm"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Hostname) == "" {
		return "", false, fmt.Errorf("hostname es obligatorio")
	}
	return args.Hostname, args.Confirm, nil
}

func (m *module) toolStart(raw json.RawMessage) (string, bool) {
	hostname, _, err := hostnameArg(raw)
	if err != nil {
		return salidaError(err)
	}
	fila, err := m.iniciarDominio(hostname)
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(map[string]any{"hostname": fila.Hostname, "estado": "corriendo"})
}

func (m *module) toolStop(raw json.RawMessage) (string, bool) {
	hostname, _, err := hostnameArg(raw)
	if err != nil {
		return salidaError(err)
	}
	fila, err := m.detenerDominio(hostname)
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(map[string]any{"hostname": fila.Hostname, "estado": "detenido"})
}

func (m *module) toolDelete(raw json.RawMessage) (string, bool) {
	hostname, confirm, err := hostnameArg(raw)
	if err != nil {
		return salidaError(err)
	}
	if !confirm {
		return "eliminar exige confirm=true tras confirmacion expresa del usuario; no se toco nada", true
	}
	fila, err := m.eliminarDominio(context.Background(), hostname)
	if err != nil {
		return salidaError(err)
	}
	return salidaJSON(map[string]any{
		"hostname": fila.Hostname, "eliminado": true,
		"aviso": "el registro DNS del dominio sigue en Cloudflare apuntando a un tunel inexistente; borralo en el panel de Cloudflare si ya no lo quieres"})
}
