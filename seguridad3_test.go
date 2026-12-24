package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
)

// TS-17: anillo real con wrap y truncado.
func TestLogBufferAnillo(t *testing.T) {
	b := newLogBuffer(10)
	b.write([]byte("0123456789"))
	b.write([]byte("ABCDE"))
	data, desde, hasta, truncado := b.read(0, 100)
	if string(data) != "56789ABCDE" || desde != 5 || hasta != 15 || !truncado {
		t.Fatalf("anillo: %q %d %d %v", data, desde, hasta, truncado)
	}
	data, desde, hasta, truncado = b.read(13, 100)
	if string(data) != "DE" || desde != 13 || hasta != 15 || truncado {
		t.Fatalf("cola: %q %d %d %v", data, desde, hasta, truncado)
	}
	b.write([]byte("0123456789XYZ")) // mas que el anillo de una vez
	data, _, hasta, _ = b.tail(10)
	if string(data) != "3456789XYZ" || hasta != 28 {
		t.Fatalf("write grande: %q hasta=%d", data, hasta)
	}
}

// TS-13: pid<=1 y pid reutilizado nunca se adoptan.
func TestAdopcionIdentidad(t *testing.T) {
	if procIdentityMatches(1, "x", "y") {
		t.Fatal("pid 1 no debe coincidir nunca")
	}
	if err := killPIDTree(1, true); err == nil {
		t.Fatal("kill pid 1 debe rechazarse")
	}
	a := procTestApp(t)
	now := time.Now().Unix()
	// Fila vieja sin identidad con pid vivo (nosotros): no adoptar.
	_, err := a.store.db.Exec(`INSERT INTO processes(name,command,pid,status,started,proc_start,boot_id)
		VALUES('viejo','sleep',?,'corriendo',?,'','')`, os.Getpid(), now)
	if err != nil {
		t.Fatal(err)
	}
	// Fila con identidad falsa.
	_, err = a.store.db.Exec(`INSERT INTO processes(name,command,pid,status,started,proc_start,boot_id)
		VALUES('falso','sleep',?,'corriendo',?,'identidad-falsa','boot-falso')`, os.Getpid(), now)
	if err != nil {
		t.Fatal(err)
	}
	// Fila pid=1.
	_, err = a.store.db.Exec(`INSERT INTO processes(name,command,pid,status,started,proc_start,boot_id)
		VALUES('init','init',1,'corriendo',?,'x','y')`, now)
	if err != nil {
		t.Fatal(err)
	}
	m := newProcManager(a)
	for _, p := range m.list() {
		if p.Status == "corriendo" || p.Adopted {
			t.Fatalf("proceso %s adoptado sin identidad valida", p.Name)
		}
	}
}

// TS-13: un proceso real arrancado se adopta tras "reinicio".
func TestAdopcionReal(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell de prueba POSIX")
	}
	a := procTestApp(t)
	p, err := a.procs.start("dormilon", "sleep 30", "", baseEnv(false), nil, false, "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.procs.stop(p.ID, true)
	if p.ProcStart == "" {
		t.Fatal("identidad no capturada al arrancar")
	}
	m := newProcManager(a)
	adopted := m.get(p.ID)
	if adopted == nil || !adopted.Adopted || adopted.Status != "corriendo" {
		t.Fatalf("no adoptado: %+v", adopted)
	}
}

// TS-17: reserva de hueco y tope de retenidos.
func TestTopeProcesos(t *testing.T) {
	a := procTestApp(t)
	a.procs.mu.Lock()
	a.procs.reserved = procMaxRunning
	a.procs.mu.Unlock()
	if _, err := a.procs.start("x", "echo hola", "", baseEnv(false), nil, false, ""); err == nil {
		t.Fatal("con todos los huecos reservados no debe arrancar")
	}
	a.procs.mu.Lock()
	a.procs.reserved = 0
	for i := 0; i < procMaxRetained+10; i++ {
		id := int64(1000 + i)
		a.procs.all[id] = &bgProcess{ID: id, Status: "terminado",
			Ended: int64(i), logs: newLogBuffer(16), done: make(chan struct{})}
	}
	a.procs.mu.Unlock()
	a.procs.pruneRetained()
	a.procs.mu.Lock()
	n := len(a.procs.all)
	a.procs.mu.Unlock()
	if n != procMaxRetained {
		t.Fatalf("retenidos %d, quiero %d", n, procMaxRetained)
	}
}

// TS-18 + TS-03: validacion sudo y EncodedCommand.
func TestSudoYEncoded(t *testing.T) {
	if err := validateSudoPass("clave\ninyectada"); err == nil {
		t.Fatal("salto de linea en sudo debe rechazarse")
	}
	if err := validateSudoPass("clave-normal"); err != nil {
		t.Fatal(err)
	}
	enc := psEncodedCommand("Write-Output 'hola'")
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != "Write-Output 'hola'" {
		t.Fatalf("encoded: %q", got)
	}
}

// TS-14: descarga ligada al contenido.
func TestDescargaLigadaContenido(t *testing.T) {
	a, _ := testAppURL(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "hola.txt")
	_ = os.WriteFile(file, []byte("contenido-original"), 0o644)
	_, url, err := a.createDownload(file, 1)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(url)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("descarga inicial: %v %v", resp, err)
	}
	resp.Body.Close()
	// Mismo tamano, otro contenido: rechazada.
	_ = os.WriteFile(file, []byte("contenido-CAMBIADO"), 0o644)
	resp, err = http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("contenido cambiado debio dar 410, dio %d", resp.StatusCode)
	}
	// Directorio no se puede descargar.
	if _, _, err := a.createDownload(dir, 1); err == nil {
		t.Fatal("directorio debio rechazarse")
	}
	if runtime.GOOS != "windows" {
		// Symlink plantado despues sustituyendo el archivo.
		_ = os.WriteFile(file, []byte("contenido-original"), 0o644)
		otro := filepath.Join(dir, "otro.txt")
		_ = os.WriteFile(otro, []byte("contenido-original"), 0o644)
		_ = os.Remove(file)
		if err := os.Symlink(otro, file); err == nil {
			resp, err = http.Get(url)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode != http.StatusGone {
				t.Fatalf("symlink posterior debio dar 410, dio %d", resp.StatusCode)
			}
		}
	}
}

// TS-15: SSRF.
func TestWebfetchSSRF(t *testing.T) {
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2606:4700:4700::1111": true,
		"127.0.0.1": false, "10.0.0.1": false, "192.168.1.1": false,
		"172.16.0.1": false, "169.254.169.254": false, "::1": false,
		"100.64.0.1": false, "0.0.0.0": false, "::ffff:127.0.0.1": false,
		"192.0.2.1": false, "fe80::1": false,
	} {
		if got := isPublicWebfetchIP(netip.MustParseAddr(ip)); got != want {
			t.Errorf("isPublicWebfetchIP(%s)=%v quiero %v", ip, got, want)
		}
	}
	if _, err := publicDialContext(context.Background(), "tcp", "127.0.0.1:80"); err == nil {
		t.Fatal("dial a loopback debio bloquearse")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "interno")
	}))
	defer srv.Close()
	a := procTestApp(t)
	raw, _ := json.Marshal(map[string]string{"url": srv.URL})
	if out, isErr := a.toolWebfetch(raw); !isErr {
		t.Fatalf("webfetch a localhost debio bloquearse: %s", out)
	}
	a.cfg.WebfetchAllowInternal = true
	if out, isErr := a.toolWebfetch(raw); isErr || !strings.Contains(out, "interno") {
		t.Fatalf("webfetch interno con opt-in: %s %v", out, isErr)
	}
	// Redirect a esquema raro / credenciales.
	raw, _ = json.Marshal(map[string]string{"url": "http://usuario:clave@8.8.8.8/"})
	if _, isErr := a.toolWebfetch(raw); !isErr {
		t.Fatal("url con credenciales debio rechazarse")
	}
}

// TS-16: lecturas regulares con tope, FIFO no bloquea.
func TestLecturasRegulares(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	_ = os.WriteFile(file, []byte("hola mundo"), 0o644)
	if _, err := readRegularLimited(file, 4); err == nil {
		t.Fatal("tope debio rechazarse")
	}
	if data, err := readRegularLimited(file, 100); err != nil || string(data) != "hola mundo" {
		t.Fatalf("lectura: %q %v", data, err)
	}
	if _, err := readRegularLimited(dir, 100); err == nil {
		t.Fatal("directorio debio rechazarse")
	}
	if runtime.GOOS == "linux" {
		fifo := filepath.Join(dir, "fifo")
		if err := mkfifo(fifo); err == nil {
			done := make(chan error, 1)
			go func() {
				_, err := readRegularLimited(fifo, 100)
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil {
					t.Fatal("FIFO debio rechazarse")
				}
			case <-time.After(3 * time.Second):
				t.Fatal("FIFO bloqueo la lectura")
			}
			// grep salta el FIFO y encuentra en el regular.
			raw, _ := json.Marshal(map[string]string{"pattern": "hola", "path": dir})
			out, isErr := toolGrep(raw)
			if isErr || !strings.Contains(out, "a.txt") {
				t.Fatalf("grep con FIFO: %s %v", out, isErr)
			}
		}
	}
}

// TS-27: gpu sin PATH/cwd, salida acotada.
func TestGPURutasSeguras(t *testing.T) {
	dir := t.TempDir()
	plantado := filepath.Join(dir, "nvidia-smi")
	_ = os.WriteFile(plantado, []byte("#!/bin/sh\necho plantado\n"), 0o755)
	t.Chdir(dir)
	t.Setenv("PATH", ".:"+dir)
	if got := findGPUCommand("nvidia-smi"); got == plantado || strings.HasPrefix(got, dir) {
		t.Fatalf("binario plantado en cwd/PATH relativo ejecutable: %s", got)
	}
	if _, err := runShort("nvidia-smi", time.Second); err == nil {
		t.Fatal("ruta relativa debio rechazarse")
	}
	if runtime.GOOS == "linux" {
		out, err := runShort("/bin/sh", 5*time.Second, "-c",
			"i=0; while [ $i -lt 5000 ]; do echo 0123456789; i=$((i+1)); done")
		if err != nil {
			t.Fatal(err)
		}
		if len(out) > 4100 {
			t.Fatalf("salida sin acotar: %d bytes", len(out))
		}
	}
}

// TS-20: temporal con clave separada + migracion + permisos BD.
func TestSecretoTemporalClaveSeparada(t *testing.T) {
	a := procTestApp(t)
	if err := a.saveSecret(0, "TEMPORAL_X", "temporal", "", "valor-temporal"); err != nil {
		t.Fatal(err)
	}
	var kv int
	var ct, nonce string
	err := a.store.db.QueryRow(`SELECT key_version,ciphertext,nonce FROM secrets WHERE name='TEMPORAL_X'`).
		Scan(&kv, &ct, &nonce)
	if err != nil {
		t.Fatal(err)
	}
	if kv != secretKeyVersionServer {
		t.Fatalf("key_version=%d", kv)
	}
	legacy, _ := a.legacyTemporalKey()
	if _, err := decryptSecret(legacy, ct, nonce); err == nil {
		t.Fatal("la clave vieja de la BD no debe descifrar el temporal nuevo")
	}
	if v, err := a.secretValue("TEMPORAL_X"); err != nil || v != "valor-temporal" {
		t.Fatalf("secretValue: %q %v", v, err)
	}
	// Temporal viejo (APP_KEY) migra al usarlo.
	ctOld, nonceOld, _ := encryptSecret(legacy, "valor-viejo")
	_, err = a.store.db.Exec(`INSERT INTO secrets(name,kind,ciphertext,nonce,status,expires,created,key_version)
		VALUES('TEMPORAL_VIEJO','temporal',?,?,'guardado',?,?,0)`,
		ctOld, nonceOld, time.Now().Add(time.Hour).Unix(), time.Now().Unix())
	if err != nil {
		t.Fatal(err)
	}
	if v, err := a.secretValue("TEMPORAL_VIEJO"); err != nil || v != "valor-viejo" {
		t.Fatalf("migracion: %q %v", v, err)
	}
	_ = a.store.db.QueryRow(`SELECT key_version FROM secrets WHERE name='TEMPORAL_VIEJO'`).Scan(&kv)
	if kv != secretKeyVersionServer {
		t.Fatalf("viejo no migrado, key_version=%d", kv)
	}
}

func TestPermisosDatos(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permisos POSIX")
	}
	dir := filepath.Join(t.TempDir(), "data")
	if err := secureDataDir(dir); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Fatalf("data %o", st.Mode().Perm())
	}
	st, err := openStore(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if info, _ := os.Stat(filepath.Join(dir, "test.db")); info.Mode().Perm() != 0o600 {
		t.Fatalf("bd %o", info.Mode().Perm())
	}
}

// TS-21: instalador no sigue symlinks.
func TestInstaladorSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks POSIX")
	}
	prefix := t.TempDir()
	base := filepath.Join(prefix, "opt/thowishell")
	victima := filepath.Join(t.TempDir(), "victima")
	_ = os.MkdirAll(victima, 0o755)
	_ = os.WriteFile(filepath.Join(victima, "intacto.txt"), []byte("intacto"), 0o644)
	_ = os.MkdirAll(base, 0o755)
	if err := os.Symlink(victima, filepath.Join(base, "data")); err != nil {
		t.Skip("sin symlinks")
	}
	opts, _ := parseInstallArgs([]string{"--install", "--user=Yahir", "--pass=secreta"})
	opts.Prefix = prefix
	in, _, _ := fakeInstaller(t, opts, "none")
	if err := in.doInstall(); err == nil {
		t.Fatal("data symlink debio rechazarse")
	}
	if data, _ := os.ReadFile(filepath.Join(victima, "intacto.txt")); string(data) != "intacto" {
		t.Fatal("se toco el destino del symlink")
	}
	// copyFile sobre dst symlink sustituye el enlace, no el destino.
	src := filepath.Join(t.TempDir(), "nuevo")
	_ = os.WriteFile(src, []byte("nuevo"), 0o755)
	dst := filepath.Join(t.TempDir(), "destino")
	_ = os.Symlink(filepath.Join(victima, "intacto.txt"), dst)
	if err := copyFile(src, dst, 0o755); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(victima, "intacto.txt")); string(data) != "intacto" {
		t.Fatal("copyFile siguio el symlink destino")
	}
	if info, _ := os.Lstat(dst); info.Mode()&os.ModeSymlink != 0 {
		t.Fatal("dst sigue siendo symlink")
	}
}
