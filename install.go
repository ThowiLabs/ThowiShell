package main

// Instalador del propio binario: --install / --remove [--purge].
// Instala en /opt/thowishell como servicio (systemd, OpenRC, runit o
// SysV) con usuario dedicado sin login. La logica de archivos es
// comun; lo especifico de cada SO vive en install_linux.go /
// install_other.go.

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const (
	installBaseDir = "/opt/thowishell"
	serviceUser    = "thowishell"
	serviceName    = "thowishell"
)

// windowsServiceAccount: el servicio de Windows corre como
// LocalSystem, con permisos totales igual que root en Linux; los
// limites vendran despues dentro de ThowiShell, no de la cuenta.
// (Antes era la cuenta virtual NT SERVICE\thowishell, limitada a
// su carpeta; ademas no existe hasta crear el servicio y pedirla
// en icacls antes daba el error 1332.)
const windowsServiceAccount = "LocalSystem"

// windowsServiceDependencies: red lista antes de arrancar
// (tuneles salientes), como ThowiLabs-MCP.
var windowsServiceDependencies = []string{"Tcpip", "Dnscache"}

type installOptions struct {
	Install bool
	Remove  bool
	Purge   bool
	Yes     bool
	DryRun  bool
	// Env: claves del .env a escribir/actualizar, en orden de llegada.
	EnvKeys []string
	Env     map[string]string
	// Solo para pruebas: raiz alternativa (todo cuelga de ahi) y
	// gestor forzado. Sin uso en produccion.
	Prefix  string
	Manager string
}

type envFlags struct{ opts *installOptions }

func (e envFlags) String() string { return "" }
func (e envFlags) Set(v string) error {
	k, val, ok := strings.Cut(v, "=")
	k = strings.TrimSpace(k)
	if !ok || k == "" {
		return fmt.Errorf("--env espera CLAVE=valor, no %q", v)
	}
	e.opts.setEnv(k, val)
	return nil
}

func (o *installOptions) setEnv(k, v string) {
	if o.Env == nil {
		o.Env = map[string]string{}
	}
	if _, ok := o.Env[k]; !ok {
		o.EnvKeys = append(o.EnvKeys, k)
	}
	o.Env[k] = v
}

// wantsInstall detecta --install/--remove antes de loadConfig, que
// no conoce estos argumentos.
func wantsInstall(args []string) bool {
	for _, a := range args {
		a = strings.TrimLeft(a, "-")
		if a == "install" || a == "remove" {
			return true
		}
	}
	return false
}

func parseInstallArgs(args []string) (installOptions, error) {
	var o installOptions
	fs := flag.NewFlagSet("thowishell", flag.ContinueOnError)
	fs.BoolVar(&o.Install, "install", false, "instala o actualiza el servicio en "+installBaseDir)
	fs.BoolVar(&o.Remove, "remove", false, "elimina el servicio y el binario, conservando datos y .env")
	fs.BoolVar(&o.Purge, "purge", false, "con --remove: borra todo, incluidos datos y secretos")
	fs.BoolVar(&o.Yes, "yes", false, "no pedir confirmacion en --purge")
	fs.BoolVar(&o.DryRun, "dry-run", false, "muestra que haria sin tocar nada")
	user := fs.String("user", "", "usuario admin (USER en el .env)")
	pass := fs.String("pass", "", "contrasena del admin (PASS en el .env)")
	port := fs.Int("port", 0, "puerto HTTP (PORT en el .env)")
	host := fs.String("host", "", "interfaz de escucha (HOST en el .env)")
	appURL := fs.String("app-url", "", "URL publica fija (APP_URL en el .env)")
	appName := fs.String("app-name", "", "nombre visible de la instancia (APP_NAME en el .env)")
	appIcon := fs.String("app-icon", "", "ruta del icono/favicon personalizado (APP_ICON en el .env)")
	shell := fs.String("shell", "", "shell a usar (SHELL_CMD en el .env)")
	trust := fs.String("trust-proxy", "", "proxies confiables (TRUST_PROXY en el .env)")
	fs.Var(envFlags{&o}, "env", "CLAVE=valor extra para el .env (repetible)")
	fs.StringVar(&o.Prefix, "prefix", "", "raiz alternativa de instalacion (pruebas)")
	fs.StringVar(&o.Manager, "service-manager", "", "gestor forzado: systemd, openrc, runit, sysv, none")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	if o.Install == o.Remove {
		return o, fmt.Errorf("usa --install o --remove, no ambos ni ninguno")
	}
	if o.Purge && !o.Remove {
		return o, fmt.Errorf("--purge solo tiene sentido con --remove")
	}
	// Los argumentos con nombre van primero; --env puede pisarlos.
	// Para eso se reordenan: primero nombrados, luego --env en su orden.
	named := []struct{ k, v string }{}
	if *user != "" {
		named = append(named, struct{ k, v string }{"USER", *user})
	}
	if *pass != "" {
		named = append(named, struct{ k, v string }{"PASS", *pass})
	}
	if *port != 0 {
		if *port < 1 || *port > 65535 {
			return o, fmt.Errorf("puerto invalido: %d", *port)
		}
		named = append(named, struct{ k, v string }{"PORT", strconv.Itoa(*port)})
	}
	if *host != "" {
		if err := validateBindHost(*host); err != nil {
			return o, err
		}
		named = append(named, struct{ k, v string }{"HOST", *host})
	}
	if *appURL != "" {
		named = append(named, struct{ k, v string }{"APP_URL", strings.TrimSuffix(*appURL, "/")})
	}
	if strings.TrimSpace(*appName) != "" {
		named = append(named, struct{ k, v string }{"APP_NAME", sanitizeAppName(*appName)})
	}
	if strings.TrimSpace(*appIcon) != "" {
		named = append(named, struct{ k, v string }{"APP_ICON", strings.TrimSpace(*appIcon)})
	}
	if *shell != "" {
		named = append(named, struct{ k, v string }{"SHELL_CMD", *shell})
	}
	if *trust != "" {
		named = append(named, struct{ k, v string }{"TRUST_PROXY", *trust})
	}
	if len(named) > 0 {
		envKeys, envVals := o.EnvKeys, o.Env
		o.EnvKeys, o.Env = nil, nil
		for _, n := range named {
			o.setEnv(n.k, n.v)
		}
		for _, k := range envKeys {
			o.setEnv(k, envVals[k])
		}
	}
	if p, ok := o.Env["PORT"]; ok {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return o, fmt.Errorf("PORT invalido: %q", p)
		}
	}
	return o, nil
}

// installer ejecuta el plan. runCmd y demas son inyectables para tests.
type installer struct {
	opts    installOptions
	manager string // systemd | openrc | runit | sysv | none
	exePath string
	out     io.Writer
	in      io.Reader
	runCmd  func(name string, args ...string) error
	// chown y ensureUser solo en instalacion real (sin Prefix).
	// chown: data/ y .env (del servicio). chownBase: base y binario
	// (de root / solo lectura para el servicio, TS-21).
	chown      func(path string) error
	chownBase  func(path string) error
	ensureUser func() error
	removeUser func() error
	healthOK   func(port int) bool
	// baseDir sobrescribe /opt/thowishell (Windows: Program Files).
	baseDir string
	// Hooks de servicio para gestores sin archivo (Windows SCM).
	svcStart  func() error
	svcStop   func() error
	svcEnable func() error
	svcDelete func() error
}

func (in *installer) base() string {
	if in.baseDir != "" {
		return in.baseDir
	}
	return filepath.Join(in.opts.Prefix, installBaseDir)
}
func (in *installer) path(p string) string {
	return filepath.Join(in.opts.Prefix, p)
}
func (in *installer) printf(format string, args ...any) {
	fmt.Fprintf(in.out, format+"\n", args...)
}

func maskedEnvValue(k, v string) string {
	up := strings.ToUpper(k)
	if strings.Contains(up, "PASS") || strings.Contains(up, "TOKEN") ||
		strings.Contains(up, "SECRET") || strings.Contains(up, "KEY") {
		return "********"
	}
	return v
}

// mergeDotEnv actualiza las claves dadas conservando el resto del
// archivo (comentarios incluidos) y agrega las nuevas al final.
func mergeDotEnv(existing string, keys []string, vals map[string]string) string {
	pending := map[string]bool{}
	for _, k := range keys {
		pending[k] = true
	}
	var lines []string
	if strings.TrimSpace(existing) != "" {
		lines = strings.Split(strings.TrimSuffix(existing, "\n"), "\n")
	}
	for i, line := range lines {
		t := strings.TrimSpace(line)
		if t == "" || strings.HasPrefix(t, "#") {
			continue
		}
		k, _, ok := strings.Cut(t, "=")
		k = strings.TrimSpace(k)
		if ok && pending[k] {
			lines[i] = k + "=" + quoteEnvValue(vals[k])
			delete(pending, k)
		}
	}
	for _, k := range keys {
		if pending[k] {
			lines = append(lines, k+"="+quoteEnvValue(vals[k]))
		}
	}
	return strings.Join(lines, "\n") + "\n"
}

func quoteEnvValue(v string) string {
	if v == "" || strings.ContainsAny(v, " \t#\"'") {
		return strconv.Quote(v)
	}
	return v
}

// --- Unidades de servicio ---

func systemdUnit() string {
	return `[Unit]
Description=ThowiShell (terminal web y servidor MCP)
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=` + serviceUser + `
WorkingDirectory=` + installBaseDir + `
ExecStart=` + installBaseDir + `/thowishell --env ` + installBaseDir + `/.env --data-dir ` + installBaseDir + `/data
Restart=on-failure
RestartSec=3
# Solo muere el principal: los ayudantes de terminal (sesiones
# persistentes) sobreviven al reinicio del servicio.
KillMode=process

[Install]
WantedBy=multi-user.target
`
}

func openrcUnit() string {
	return `#!/sbin/openrc-run
# ThowiShell (terminal web y servidor MCP)
name="thowishell"
description="ThowiShell (terminal web y servidor MCP)"
command="` + installBaseDir + `/thowishell"
command_args="--env ` + installBaseDir + `/.env --data-dir ` + installBaseDir + `/data"
command_user="` + serviceUser + `"
directory="` + installBaseDir + `"
pidfile="/run/thowishell.pid"
command_background="yes"
output_log="/var/log/thowishell.log"
error_log="/var/log/thowishell.log"

depend() {
	need net
}
`
}

func runitRun() string {
	return `#!/bin/sh
exec 2>&1
cd ` + installBaseDir + `
exec chpst -u ` + serviceUser + ` ` + installBaseDir + `/thowishell --env ` + installBaseDir + `/.env --data-dir ` + installBaseDir + `/data
`
}

func sysvUnit() string {
	return `#!/bin/sh
### BEGIN INIT INFO
# Provides:          thowishell
# Required-Start:    $network $remote_fs
# Required-Stop:     $network $remote_fs
# Default-Start:     2 3 4 5
# Default-Stop:      0 1 6
# Short-Description: ThowiShell (terminal web y servidor MCP)
### END INIT INFO
DAEMON=` + installBaseDir + `/thowishell
ARGS="--env ` + installBaseDir + `/.env --data-dir ` + installBaseDir + `/data"
PIDFILE=/var/run/thowishell.pid
case "$1" in
  start)
    start-stop-daemon --start --background --make-pidfile --pidfile "$PIDFILE" \
      --chuid ` + serviceUser + ` --chdir ` + installBaseDir + ` --exec "$DAEMON" -- $ARGS
    ;;
  stop)
    start-stop-daemon --stop --pidfile "$PIDFILE" --retry TERM/5/KILL/5 || true
    rm -f "$PIDFILE"
    ;;
  restart)
    "$0" stop; "$0" start
    ;;
  status)
    start-stop-daemon --status --pidfile "$PIDFILE"
    ;;
  *)
    echo "Uso: $0 {start|stop|restart|status}" >&2; exit 1
    ;;
esac
exit 0
`
}

// serviceFile: ruta y contenido del archivo de servicio segun gestor.
func (in *installer) serviceFile() (path, content string, mode os.FileMode) {
	switch in.manager {
	case "systemd":
		return in.path("/etc/systemd/system/thowishell.service"), systemdUnit(), 0o644
	case "openrc":
		return in.path("/etc/init.d/thowishell"), openrcUnit(), 0o755
	case "runit":
		return in.path("/etc/sv/thowishell/run"), runitRun(), 0o755
	case "sysv":
		return in.path("/etc/init.d/thowishell"), sysvUnit(), 0o755
	}
	return "", "", 0
}

func (in *installer) plan() []string {
	base := in.base()
	var steps []string
	if in.opts.Install {
		steps = append(steps,
			"crear usuario de servicio "+serviceUser+" (sin login) si no existe",
			"crear "+base+" (root, servicio solo lectura) y "+base+"/data (700, dueno "+serviceUser+")",
			"copiar el binario a "+filepath.Join(base, binaryName()),
		)
		if len(in.opts.EnvKeys) > 0 {
			var parts []string
			for _, k := range in.opts.EnvKeys {
				parts = append(parts, k+"="+maskedEnvValue(k, in.opts.Env[k]))
			}
			steps = append(steps, "escribir/actualizar "+base+"/.env (600): "+strings.Join(parts, " "))
		} else {
			steps = append(steps, "conservar "+base+"/.env si existe (600); si no, crearlo vacio")
		}
		if in.svcEnable != nil || in.manager == "windows" {
			steps = append(steps, "registrar el servicio de Windows (SCM, arranque automatico) y arrancarlo")
		} else if p, _, _ := in.serviceFile(); p != "" {
			steps = append(steps, "instalar servicio "+in.manager+" en "+p+", habilitarlo al boot y arrancarlo")
		} else {
			steps = append(steps, "sin gestor de servicios detectado: dejar archivos y mostrar como arrancarlo a mano")
		}
		return steps
	}
	steps = append(steps, "detener y deshabilitar el servicio ("+in.manager+") y eliminar su archivo")
	if in.opts.Purge {
		steps = append(steps, "BORRAR TODO "+base+" (binario, .env, datos, taste global, tokens y secretos) y el usuario "+serviceUser)
	} else {
		steps = append(steps, "eliminar el binario "+filepath.Join(base, binaryName())+" conservando .env y data/")
	}
	return steps
}

func (in *installer) printPlan() {
	verb := "Instalar"
	if in.opts.Remove {
		verb = "Eliminar"
	}
	in.printf("%s ThowiShell en %s (gestor: %s)", verb, in.base(), in.manager)
	for _, s := range in.plan() {
		in.printf("  - %s", s)
	}
}

// port lee el PORT final del .env instalado (defecto 8080).
func (in *installer) port() int {
	env := parseDotEnv(filepath.Join(in.base(), ".env"))
	if n, err := strconv.Atoi(env["PORT"]); err == nil && n > 0 {
		return n
	}
	return 8080
}

// validateInstallCredentials: sin PASS (argumento o .env existente)
// y sin base de datos previa, el servicio arrancaria sin admin y
// saldria al instante ("sin admin"); mejor error claro antes de
// tocar nada, con el comando correcto. Con BD previa el admin ya
// existe y actualizar sin credenciales es valido.
func (in *installer) validateInstallCredentials() error {
	pass := in.opts.Env["PASS"]
	if pass == "" {
		pass = parseDotEnv(filepath.Join(in.base(), ".env"))["PASS"]
	}
	if pass != "" {
		return nil
	}
	if _, err := os.Stat(filepath.Join(in.base(), "data", "thowishell.db")); err == nil {
		return nil
	}
	return fmt.Errorf("faltan credenciales del admin: instala con --user=TU_USUARIO --pass=TU_CLAVE (ejemplo: thowishell --install --user=Yahir --pass=tu-clave); sin eso el servicio no puede crear el admin y no arranca")
}

// serviceLogTail devuelve las ultimas lineas del log del servicio
// para incluirlas en el error de health-check: sin esto el fallo
// era un generico "no respondio" sin causa visible.
func (in *installer) serviceLogTail() string {
	for _, p := range []string{
		filepath.Join(in.base(), "data", "thowishell.log"),
		"/var/log/thowishell.log",
	} {
		raw, err := readRegularLimited(p, 64<<10)
		if err != nil || len(raw) == 0 {
			continue
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) > 8 {
			lines = lines[len(lines)-8:]
		}
		return "\nUltimas lineas del log (" + p + "):\n" + strings.Join(lines, "\n")
	}
	return ""
}

func (in *installer) healthError() error {
	return fmt.Errorf("el servicio no respondio en el puerto %d (revisa que no este ocupado por otro programa)%s", in.port(), in.serviceLogTail())
}

func (in *installer) doInstall() error {
	if err := in.validateInstallCredentials(); err != nil {
		return err
	}
	base := in.base()
	binPath := filepath.Join(base, binaryName())
	// TS-21: el instalador corre como root sobre un directorio que
	// el usuario del servicio puede haber plantado con symlinks.
	// Base, data, .env y binario symlink se rechazan; nada se sigue.
	for _, p := range []string{base, filepath.Join(base, "data"), filepath.Join(base, ".env"), binPath, binPath + ".bak"} {
		if info, err := os.Lstat(p); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s es un symlink: instalacion rechazada por seguridad, revisalo a mano", p)
		}
	}
	_, statErr := os.Lstat(binPath)
	updating := statErr == nil

	if in.ensureUser != nil {
		if err := in.ensureUser(); err != nil {
			return fmt.Errorf("crear usuario %s: %w", serviceUser, err)
		}
	}
	if updating {
		in.serviceCmd("stop") // best effort: puede no estar corriendo
	}
	if err := ensureDirNoSymlink(base, 0o755); err != nil {
		return err
	}
	_ = os.Chmod(base, 0o755)
	if err := ensureDirNoSymlink(filepath.Join(base, "data"), 0o700); err != nil {
		return err
	}
	_ = os.Chmod(filepath.Join(base, "data"), 0o700)
	// .env: fusionar parametros sin tocar el resto, sin seguir symlink.
	envPath := filepath.Join(base, ".env")
	existing, _ := readRegularLimited(envPath, 256<<10)
	merged := mergeDotEnv(string(existing), in.opts.EnvKeys, in.opts.Env)
	if err := writeFileNoFollow(envPath, []byte(merged), 0o600); err != nil {
		return err
	}

	// Binario con respaldo para poder revertir si no arranca.
	backup := binPath + ".bak"
	if updating {
		_ = copyFile(binPath, backup, 0o755)
	}
	if err := copyFile(in.exePath, binPath, 0o755); err != nil {
		return fmt.Errorf("copiar binario: %w", err)
	}
	if in.chownBase != nil {
		for _, p := range []string{base, binPath} {
			if err := in.chownBase(p); err != nil {
				return err
			}
		}
	}
	if in.chown != nil {
		for _, p := range []string{filepath.Join(base, "data"), envPath} {
			if err := in.chown(p); err != nil {
				return err
			}
		}
		// data/ puede traer archivos de una instalacion anterior:
		// chown sin seguir symlinks (Lchown en Linux; los symlinks
		// plantados se saltan, nunca se chownea su destino).
		_ = filepath.WalkDir(filepath.Join(base, "data"), func(p string, d os.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			_ = in.chown(p)
			return nil
		})
	}

	if in.svcEnable != nil {
		if err := in.serviceEnable(); err != nil {
			return err
		}
		if err := in.serviceCmd("start"); err != nil {
			return in.rollback(binPath, backup, updating, err)
		}
		if in.healthOK != nil && !in.healthOK(in.port()) {
			return in.rollback(binPath, backup, updating,
				in.healthError())
		}
	} else if p, content, mode := in.serviceFile(); p != "" {
		if err := ensureDirNoSymlink(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := writeFileNoFollow(p, []byte(content), mode); err != nil {
			return err
		}
		if err := in.serviceEnable(); err != nil {
			return err
		}
		if err := in.serviceCmd("start"); err != nil {
			return in.rollback(binPath, backup, updating, err)
		}
		if in.healthOK != nil && !in.healthOK(in.port()) {
			return in.rollback(binPath, backup, updating,
				in.healthError())
		}
	} else {
		in.printf("Sin gestor de servicios: arrancalo a mano con:")
		in.printf("  %s --env %s --data-dir %s", binPath, envPath, filepath.Join(base, "data"))
	}
	_ = os.Remove(backup)
	in.printf("ThowiShell instalado en %s", base)
	in.printf("Panel: http://localhost:%d (usuario del servicio: %s)", in.port(), serviceUser)
	in.printf("Nota: la terminal y shell corren como %s; usa shell elevado para root.", serviceUser)
	return nil
}

func (in *installer) rollback(binPath, backup string, updating bool, cause error) error {
	if updating {
		if err := copyFile(backup, binPath, 0o755); err == nil {
			_ = in.serviceCmd("start")
			return fmt.Errorf("%v; se restauro el binario anterior", cause)
		}
	}
	return cause
}

func (in *installer) doRemove() error {
	base := in.base()
	if in.opts.Purge && !in.opts.Yes {
		in.printf("Esto borra TODO %s: binario, .env, datos, taste global, tokens y secretos.", base)
		in.printf("Es irreversible. Escribe BORRAR para confirmar:")
		line, _ := bufio.NewReader(in.in).ReadString('\n')
		if strings.TrimSpace(line) != "BORRAR" {
			return fmt.Errorf("cancelado")
		}
	}
	in.serviceCmd("stop")
	in.serviceDisable()
	if in.svcDelete != nil {
		_ = in.svcDelete()
	}
	if p, _, _ := in.serviceFile(); p != "" {
		_ = os.Remove(p)
		if in.manager == "runit" {
			_ = os.RemoveAll(filepath.Dir(p))
			for _, link := range []string{"/var/service/thowishell", "/etc/service/thowishell"} {
				_ = os.Remove(in.path(link))
			}
		}
		if in.manager == "systemd" && in.runCmd != nil {
			_ = in.runCmd("systemctl", "daemon-reload")
		}
	}
	if in.opts.Purge {
		if info, err := os.Lstat(base); err == nil && info.Mode()&os.ModeSymlink != 0 {
			// Solo el enlace, nunca su destino.
			if err := os.Remove(base); err != nil {
				return err
			}
		} else if err := os.RemoveAll(base); err != nil {
			return err
		}
		if in.removeUser != nil {
			_ = in.removeUser()
		}
		in.printf("ThowiShell eliminado por completo (%s borrado).", base)
		return nil
	}
	_ = os.Remove(filepath.Join(base, binaryName()))
	_ = os.Remove(filepath.Join(base, binaryName()+".bak"))
	in.printf("Servicio y binario eliminados. Datos y .env conservados en %s", base)
	return nil
}

// serviceCmd arranca/detiene segun gestor. Errores de stop se ignoran
// donde tiene sentido (puede no estar corriendo).
func (in *installer) serviceCmd(action string) error {
	if action == "start" && in.svcStart != nil {
		return in.svcStart()
	}
	if action == "stop" && in.svcStop != nil {
		_ = in.svcStop()
		return nil
	}
	if in.runCmd == nil {
		return nil
	}
	var err error
	switch in.manager {
	case "systemd":
		err = in.runCmd("systemctl", action, serviceName)
	case "openrc":
		err = in.runCmd("rc-service", serviceName, action)
	case "runit":
		verb := map[string]string{"start": "up", "stop": "down"}[action]
		err = in.runCmd("sv", verb, serviceName)
	case "sysv":
		err = in.runCmd(in.path("/etc/init.d/thowishell"), action)
	}
	if action == "stop" {
		return nil
	}
	return err
}

func (in *installer) serviceEnable() error {
	if in.svcEnable != nil {
		return in.svcEnable()
	}
	if in.runCmd == nil {
		return nil
	}
	switch in.manager {
	case "systemd":
		if err := in.runCmd("systemctl", "daemon-reload"); err != nil {
			return err
		}
		return in.runCmd("systemctl", "enable", serviceName)
	case "openrc":
		return in.runCmd("rc-update", "add", serviceName, "default")
	case "runit":
		for _, dir := range []string{"/var/service", "/etc/service"} {
			if st, err := os.Stat(in.path(dir)); err == nil && st.IsDir() {
				link := in.path(dir + "/thowishell")
				_ = os.Remove(link)
				return os.Symlink(in.path("/etc/sv/thowishell"), link)
			}
		}
		in.printf("runit: enlaza /etc/sv/thowishell en tu carpeta de servicios para habilitarlo")
	case "sysv":
		if err := in.runCmd("update-rc.d", serviceName, "defaults"); err != nil {
			return in.runCmd("chkconfig", serviceName, "on")
		}
	}
	return nil
}

func (in *installer) serviceDisable() {
	if in.runCmd == nil {
		return
	}
	switch in.manager {
	case "systemd":
		_ = in.runCmd("systemctl", "disable", serviceName)
	case "openrc":
		_ = in.runCmd("rc-update", "del", serviceName, "default")
	case "sysv":
		if err := in.runCmd("update-rc.d", "-f", serviceName, "remove"); err != nil {
			_ = in.runCmd("chkconfig", serviceName, "off")
		}
	}
}

// copyFile copia a un temporal aleatorio O_EXCL en el directorio
// destino y renombra: un symlink plantado en dst.tmp o en dst no se
// sigue (rename sustituye el enlace, no su destino) (TS-21).
func copyFile(src, dst string, mode os.FileMode) error {
	if src == dst {
		return nil
	}
	in, _, err := openRegular(src, -1)
	if err != nil {
		return err
	}
	defer in.Close()
	dir := filepath.Dir(dst)
	if err := ensureDirNoSymlink(dir, 0o755); err != nil {
		return err
	}
	out, err := os.CreateTemp(dir, ".thowishell-copia-*")
	if err != nil {
		return err
	}
	tmp := out.Name()
	defer os.Remove(tmp)
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Chmod(mode); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// sortedKeys solo para salidas estables en tests/dry-run si hace falta.
func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
