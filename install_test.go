package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseInstallArgs(t *testing.T) {
	o, err := parseInstallArgs([]string{"--install", "--user=Yahir", "--pass=secreta", "--port=9090",
		"--app-url=https://ejemplo.com/", "--env", "PORT=7070", "--env", "OTRA=valor con espacios"})
	if err != nil {
		t.Fatal(err)
	}
	if o.Env["USER"] != "Yahir" || o.Env["PASS"] != "secreta" || o.Env["APP_URL"] != "https://ejemplo.com" {
		t.Fatalf("env nombrado mal: %v", o.Env)
	}
	if o.Env["PORT"] != "7070" { // --env pisa al nombrado
		t.Fatalf("--env debio pisar PORT: %v", o.Env)
	}
	if _, err := parseInstallArgs([]string{"--install", "--remove"}); err == nil {
		t.Fatal("install+remove debio fallar")
	}
	if _, err := parseInstallArgs([]string{"--purge"}); err == nil {
		t.Fatal("purge sin remove debio fallar")
	}
	if _, err := parseInstallArgs([]string{"--install", "--port=99999"}); err == nil {
		t.Fatal("puerto invalido debio fallar")
	}
}

func TestMergeDotEnv(t *testing.T) {
	existing := "# comentario\nUSER=Viejo\nPORT=8080\nOTRA=queda\n"
	out := mergeDotEnv(existing, []string{"USER", "PASS"}, map[string]string{"USER": "Nuevo", "PASS": "con espacios"})
	for _, want := range []string{"# comentario", "USER=Nuevo", "PORT=8080", "OTRA=queda", `PASS="con espacios"`} {
		if !strings.Contains(out, want) {
			t.Fatalf("falta %q en:\n%s", want, out)
		}
	}
}

func TestUnidadesServicio(t *testing.T) {
	if u := systemdUnit(); !strings.Contains(u, "User=thowishell") ||
		!strings.Contains(u, "ExecStart=/opt/thowishell/thowishell") ||
		!strings.Contains(u, "WantedBy=multi-user.target") {
		t.Fatalf("systemd mal:\n%s", u)
	}
	if u := openrcUnit(); !strings.Contains(u, "command_user=\"thowishell\"") ||
		!strings.Contains(u, "need net") {
		t.Fatalf("openrc mal:\n%s", u)
	}
	if u := runitRun(); !strings.Contains(u, "chpst -u thowishell") {
		t.Fatalf("runit mal:\n%s", u)
	}
	if u := sysvUnit(); !strings.Contains(u, "start-stop-daemon") {
		t.Fatalf("sysv mal:\n%s", u)
	}
}

func fakeInstaller(t *testing.T, opts installOptions, manager string) (*installer, *bytes.Buffer, *[]string) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "thowishell-nuevo")
	if err := os.WriteFile(exe, []byte("binario"), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var cmds []string
	in := &installer{
		opts: opts, manager: manager, exePath: exe, out: &out,
		in: strings.NewReader("BORRAR\n"),
		runCmd: func(name string, args ...string) error {
			cmds = append(cmds, name+" "+strings.Join(args, " "))
			return nil
		},
	}
	return in, &out, &cmds
}

func TestInstallConPrefix(t *testing.T) {
	prefix := t.TempDir()
	opts, err := parseInstallArgs([]string{"--install", "--user=Yahir", "--pass=secreta", "--port=9090"})
	if err != nil {
		t.Fatal(err)
	}
	opts.Prefix = prefix
	in, out, cmds := fakeInstaller(t, opts, "systemd")
	if err := in.doInstall(); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(prefix, "opt/thowishell")
	for path, mode := range map[string]os.FileMode{
		filepath.Join(base, "thowishell"):                              0o755,
		filepath.Join(base, ".env"):                                    0o600,
		filepath.Join(base, "data"):                                    0o700,
		filepath.Join(prefix, "etc/systemd/system/thowishell.service"): 0o644,
	} {
		st, err := os.Stat(path)
		if err != nil {
			t.Fatalf("falta %s: %v", path, err)
		}
		if st.Mode().Perm() != mode {
			t.Fatalf("%s permisos %o, quiero %o", path, st.Mode().Perm(), mode)
		}
	}
	env, _ := os.ReadFile(filepath.Join(base, ".env"))
	if !strings.Contains(string(env), "USER=Yahir") || !strings.Contains(string(env), "PORT=9090") {
		t.Fatalf(".env mal:\n%s", env)
	}
	if strings.Contains(out.String(), "secreta") {
		t.Fatal("la contrasena se imprimio")
	}
	joined := strings.Join(*cmds, ";")
	if !strings.Contains(joined, "systemctl enable thowishell") ||
		!strings.Contains(joined, "systemctl start thowishell") {
		t.Fatalf("comandos mal: %s", joined)
	}
	if in.port() != 9090 {
		t.Fatalf("puerto %d", in.port())
	}
}

func TestInstallActualizaConservando(t *testing.T) {
	prefix := t.TempDir()
	base := filepath.Join(prefix, "opt/thowishell")
	os.MkdirAll(filepath.Join(base, "data"), 0o700)
	os.WriteFile(filepath.Join(base, "thowishell"), []byte("viejo"), 0o755)
	os.WriteFile(filepath.Join(base, ".env"), []byte("USER=Yahir\nPASS=vieja\nPORT=8080\n"), 0o600)
	os.WriteFile(filepath.Join(base, "data/thowishell.db"), []byte("datos"), 0o600)

	opts, _ := parseInstallArgs([]string{"--install", "--port=7070"})
	opts.Prefix = prefix
	in, _, cmds := fakeInstaller(t, opts, "openrc")
	if err := in.doInstall(); err != nil {
		t.Fatal(err)
	}
	env, _ := os.ReadFile(filepath.Join(base, ".env"))
	if !strings.Contains(string(env), "PASS=vieja") || !strings.Contains(string(env), "PORT=7070") {
		t.Fatalf(".env de actualizacion mal:\n%s", env)
	}
	if _, err := os.Stat(filepath.Join(base, "data/thowishell.db")); err != nil {
		t.Fatal("se perdieron los datos")
	}
	if _, err := os.Stat(filepath.Join(prefix, "etc/init.d/thowishell")); err != nil {
		t.Fatal("falta unidad openrc")
	}
	if !strings.Contains(strings.Join(*cmds, ";"), "rc-update add thowishell default") {
		t.Fatalf("comandos mal: %v", *cmds)
	}
}

func TestRemoveYPurge(t *testing.T) {
	prefix := t.TempDir()
	base := filepath.Join(prefix, "opt/thowishell")
	os.MkdirAll(filepath.Join(base, "data"), 0o700)
	os.WriteFile(filepath.Join(base, "thowishell"), []byte("bin"), 0o755)
	os.WriteFile(filepath.Join(base, ".env"), []byte("USER=Yahir\n"), 0o600)
	unit := filepath.Join(prefix, "etc/systemd/system/thowishell.service")
	os.MkdirAll(filepath.Dir(unit), 0o755)
	os.WriteFile(unit, []byte("unit"), 0o644)

	opts, _ := parseInstallArgs([]string{"--remove"})
	opts.Prefix = prefix
	in, _, _ := fakeInstaller(t, opts, "systemd")
	if err := in.doRemove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(base, "thowishell")); !os.IsNotExist(err) {
		t.Fatal("el binario debio borrarse")
	}
	if _, err := os.Stat(filepath.Join(base, ".env")); err != nil {
		t.Fatal(".env debio conservarse")
	}
	if _, err := os.Stat(unit); !os.IsNotExist(err) {
		t.Fatal("la unidad debio borrarse")
	}

	// Purge sin confirmacion correcta: cancela.
	opts2, _ := parseInstallArgs([]string{"--remove", "--purge"})
	opts2.Prefix = prefix
	in2, _, _ := fakeInstaller(t, opts2, "systemd")
	in2.in = strings.NewReader("no\n")
	if err := in2.doRemove(); err == nil {
		t.Fatal("purge sin BORRAR debio cancelar")
	}
	if _, err := os.Stat(base); err != nil {
		t.Fatal("purge cancelado no debio borrar")
	}
	// Purge con BORRAR.
	in3, _, _ := fakeInstaller(t, opts2, "systemd")
	if err := in3.doRemove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal("purge debio borrar todo")
	}
}

func TestDryRunNoTocaNada(t *testing.T) {
	prefix := t.TempDir()
	opts, _ := parseInstallArgs([]string{"--install", "--pass=secreta", "--dry-run"})
	opts.Prefix = prefix
	in, out, _ := fakeInstaller(t, opts, "openrc")
	in.printPlan()
	if strings.Contains(out.String(), "secreta") {
		t.Fatal("dry-run imprimio la contrasena")
	}
	if !strings.Contains(out.String(), "PASS=********") {
		t.Fatalf("dry-run sin mascara:\n%s", out.String())
	}
	entries, _ := os.ReadDir(prefix)
	if len(entries) != 0 {
		t.Fatal("dry-run creo archivos")
	}
}

func TestWindowsServicioLocalSystem(t *testing.T) {
	// Permisos totales como root en Linux; los limites vendran
	// dentro de ThowiShell, no de la cuenta del servicio.
	if windowsServiceAccount != "LocalSystem" {
		t.Fatalf("cuenta del servicio Windows %q, quiero LocalSystem", windowsServiceAccount)
	}
}

// Sin PASS y sin BD previa, --install debe fallar claro antes de
// tocar nada; con PASS o con BD previa pasa.
func TestInstallSinCredenciales(t *testing.T) {
	opts := installOptions{Install: true, Prefix: t.TempDir()}
	in, _, _ := fakeInstaller(t, opts, "systemd")
	if err := in.doInstall(); err == nil || !strings.Contains(err.Error(), "--user=") {
		t.Fatalf("sin credenciales debio fallar claro: %v", err)
	}
	// Con BD previa (actualizacion) no exige credenciales.
	base := in.base()
	if err := os.MkdirAll(filepath.Join(base, "data"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "data", "thowishell.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := in.validateInstallCredentials(); err != nil {
		t.Fatalf("con BD previa: %v", err)
	}
	// El error de health-check incluye la cola del log.
	logPath := filepath.Join(base, "data", "thowishell.log")
	_ = os.WriteFile(logPath, []byte("linea1\nsin admin: define USER y PASS\n"), 0o600)
	if err := in.healthError(); !strings.Contains(err.Error(), "sin admin") {
		t.Fatalf("healthError sin log: %v", err)
	}
}

func TestWindowsServicioDependenciasRed(t *testing.T) {
	want := []string{"Tcpip", "Dnscache"}
	if len(windowsServiceDependencies) != len(want) {
		t.Fatalf("dependencias %v, quiero %v", windowsServiceDependencies, want)
	}
	for i := range want {
		if windowsServiceDependencies[i] != want[i] {
			t.Fatalf("dependencias %v, quiero %v", windowsServiceDependencies, want)
		}
	}
}
