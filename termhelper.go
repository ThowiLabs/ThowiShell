package main

// Ayudante de terminal: cada sesion PTY/ConPTY vive en un proceso
// ayudante desacoplado (el mismo binario con --term-helper), no en el
// proceso principal. Asi la shell y su comando en curso sobreviven a
// cerrar el navegador y a reiniciar ThowiShell sin apagar la maquina:
// al volver, el proceso principal se reengancha al ayudante por
// loopback con un token y retoma la salida por offset. Si la maquina
// se apaga el ayudante muere con ella y la sesion se restaura desde
// SQLite (pestana, historial y cwd) con una shell nueva.
//
// Protocolo ayudante <-> principal (TCP 127.0.0.1, tramas
// [tipo 1B][longitud 4B BE][datos]):
//
//	principal -> ayudante: 'A' token (primera trama), 'I' entrada,
//	                       'R' tamano (cols,rows uint16 BE),
//	                       'S' pedir estado, 'K' matar la sesion
//	ayudante -> principal: 'H' hola JSON, 'D' datos (offset final
//	                       uint64 BE + bytes), 'S' estado JSON,
//	                       'E' la shell termino
//
// El ayudante guarda el ultimo MiB de salida y lo vuelca a un archivo
// de scrollback (0600) para que el historial sobreviva aunque el
// principal este caido cuando la shell produce salida o termina.

import (
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	termFrameMax = 4 << 20
	// TS-22: antes de autenticar solo se acepta una trama pequena
	// (el token) y un numero acotado de conexiones en vuelo: un
	// usuario local no puede agotar memoria/FD del ayudante con
	// conexiones sin autenticar que anuncian tramas enormes.
	termAuthFrameMax    = 256
	termMaxPreAuth      = 8
	termInputQueueBytes = 4 << 20 // cola de entrada async (TS-23)
)

func writeTermFrame(w io.Writer, tipo byte, payload []byte) error {
	var head [5]byte
	head[0] = tipo
	binary.BigEndian.PutUint32(head[1:], uint32(len(payload)))
	if _, err := w.Write(head[:]); err != nil {
		return err
	}
	if len(payload) > 0 {
		_, err := w.Write(payload)
		return err
	}
	return nil
}

func readTermFrame(r io.Reader) (byte, []byte, error) {
	return readTermFrameMax(r, termFrameMax)
}

func readTermFrameMax(r io.Reader, max uint32) (byte, []byte, error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[1:])
	if n > max {
		return 0, nil, fmt.Errorf("trama de terminal demasiado grande: %d", n)
	}
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return 0, nil, err
		}
	}
	return head[0], payload, nil
}

// helperStatus es el estado vivo que reporta el ayudante.
type helperStatus struct {
	PID     int    `json:"pid"`
	Shell   string `json:"shell,omitempty"` // shell que se intento arrancar
	Diag    string `json:"diag,omitempty"`  // por que termino, si fue pronto
	Proceso string `json:"proceso"`         // proceso en primer plano si se sabe
	Ocupado bool   `json:"ocupado"`         // hay un comando corriendo, no solo la shell
	CWD     string `json:"cwd"`
	Total   int64  `json:"total"`
	Exited  bool   `json:"exited"`
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
}

// init: el ayudante se detecta antes que cualquier otra cosa para que
// tambien funcione cuando el ejecutable es el binario de pruebas.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "--term-helper" {
		if err := runTermHelper(os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, "term-helper:", err)
			os.Exit(1)
		}
		os.Exit(0)
	}
}

type termHelper struct {
	proc       ptyProc
	shellPath  string
	exitDiag   string
	token      string
	scrollPath string
	ttl        time.Duration

	mu         sync.Mutex
	buffer     []byte
	total      int64
	cols, rows int
	exited     bool
	client     net.Conn
	clientMu   sync.Mutex // serializa escrituras al cliente
	preAuth    chan struct{}
	inputQ     chan []byte
	exitFn     func() // os.Exit en produccion; sustituible en pruebas
	inputBytes int64
	inputMu    sync.Mutex
	lastClient time.Time
	lastOutput time.Time
	dirty      bool
}

func runTermHelper(args []string) error {
	fs := flag.NewFlagSet("term-helper", flag.ContinueOnError)
	fID := fs.String("id", "", "id de sesion")
	fCWD := fs.String("cwd", "", "directorio inicial")
	fCols := fs.Int("cols", 100, "columnas")
	fRows := fs.Int("rows", 30, "filas")
	fShell := fs.String("shell", "", "SHELL_CMD original")
	fReady := fs.String("ready", "", "archivo donde anunciar la direccion")
	fScroll := fs.String("scroll", "", "archivo de scrollback")
	fTTL := fs.Int("ttl-hours", 0, "horas sin cliente ni salida antes de expirar (0=nunca)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	token := os.Getenv("THOWISHELL_TERM_TOKEN")
	_ = os.Unsetenv("THOWISHELL_TERM_TOKEN")
	if token == "" || *fID == "" {
		return fmt.Errorf("faltan id o token")
	}
	ignoreHangup()
	cwd := *fCWD
	if cwd == "" {
		cwd, _ = os.UserHomeDir()
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		cwd, _ = os.UserHomeDir()
	}
	shell := resolveShell(*fShell)
	started := time.Now()
	proc, err := startPTY(shell, cwd, baseEnv(true), *fCols, *fRows)
	if err != nil {
		// Que no quede un «no arranco» generico: el error exacto va
		// al archivo ready (el principal lo devuelve al panel), al
		// scrollback de la sesion y al log del ayudante.
		err = fmt.Errorf("no se pudo arrancar la shell %s en %q: %w", shell.Path, cwd, err)
		writeReadyError(*fReady, err.Error())
		writeScrollData(*fScroll, 0, []byte("\r\n\x1b[38;5;244m— "+err.Error()+" —\x1b[0m\r\n"))
		return err
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		_ = proc.Kill()
		_ = proc.Close()
		return err
	}
	h := &termHelper{proc: proc, shellPath: shell.Path, token: token, scrollPath: *fScroll,
		cols: *fCols, rows: *fRows, lastClient: time.Now(), lastOutput: time.Now(),
		preAuth: make(chan struct{}, termMaxPreAuth), inputQ: make(chan []byte, 128),
		exitFn: func() { os.Exit(0) }}
	if *fTTL > 0 {
		h.ttl = time.Duration(*fTTL) * time.Hour
	}
	if *fReady != "" {
		ready, _ := json.Marshal(map[string]any{"addr": ln.Addr().String(), "pid": os.Getpid()})
		tmp := *fReady + ".tmp"
		if err := os.WriteFile(tmp, ready, 0o600); err == nil {
			_ = os.Rename(tmp, *fReady)
		}
	}
	go h.pump()
	go h.inputPump()
	go func() {
		waitErr := proc.Wait()
		proc.finish()
		// Margen para que el pump drene la salida final antes de
		// contar bytes y avisar del fin.
		time.Sleep(200 * time.Millisecond)
		h.mu.Lock()
		h.exited = true
		total := h.total
		h.mu.Unlock()
		diag := diagSalidaShell(shell.Path, time.Since(started), total, waitErr)
		if diag != "" {
			fmt.Fprintln(os.Stderr, "term-helper:", diag)
			h.mu.Lock()
			h.exitDiag = diag
			h.mu.Unlock()
		}
		h.writeScroll()
		h.send('E', []byte(diag))
		// Margen para que el principal reciba el fin y el ultimo
		// trozo; despues el ayudante ya no tiene nada que guardar
		// (el historial queda en el archivo de scrollback y SQLite).
		time.Sleep(time.Second)
		os.Exit(0)
	}()
	go h.housekeep()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		// Semaforo pre-auth (TS-22): sin hueco se cierra en el acto,
		// sin goroutine ni buffer. El hueco se libera al autenticar
		// (o al fallar), no dura toda la conexion del principal.
		select {
		case h.preAuth <- struct{}{}:
			go h.serve(conn)
		default:
			_ = conn.Close()
		}
	}
}

// inputPump escribe la entrada en el PTY desde una cola acotada
// (TS-23): si el programa no lee su stdin, la escritura se bloquea
// aqui y no en serve(), asi una trama 'K' posterior se procesa y
// mata la sesion aunque la entrada este atascada. Si la cola se
// llena se descarta entrada nueva (mejor perder teclas que no
// poder matar la sesion ni agotar memoria).
func (h *termHelper) inputPump() {
	for payload := range h.inputQ {
		_, _ = h.proc.Write(payload)
		h.inputMu.Lock()
		h.inputBytes -= int64(len(payload))
		h.inputMu.Unlock()
	}
}

func (h *termHelper) enqueueInput(payload []byte) {
	// Trocear: una trama grande no debe monopolizar la cola.
	for len(payload) > 0 {
		n := len(payload)
		if n > 64<<10 {
			n = 64 << 10
		}
		chunk := append([]byte{}, payload[:n]...)
		payload = payload[n:]
		h.inputMu.Lock()
		if h.inputBytes+int64(len(chunk)) > termInputQueueBytes {
			h.inputMu.Unlock()
			return
		}
		h.inputBytes += int64(len(chunk))
		h.inputMu.Unlock()
		select {
		case h.inputQ <- chunk:
		default:
			h.inputMu.Lock()
			h.inputBytes -= int64(len(chunk))
			h.inputMu.Unlock()
			return
		}
	}
}

// pump lee la salida del PTY: buffer acotado, reenvio al cliente y
// marca de scrollback sucio.
func (h *termHelper) pump() {
	buf := make([]byte, 8192)
	for {
		n, err := h.proc.Read(buf)
		if n > 0 {
			chunk := append([]byte{}, buf[:n]...)
			h.mu.Lock()
			h.total += int64(n)
			h.buffer = append(h.buffer, chunk...)
			if len(h.buffer) > termBufferBytes {
				h.buffer = append([]byte{}, h.buffer[len(h.buffer)-termBufferBytes:]...)
			}
			h.lastOutput = time.Now()
			h.dirty = true
			total := h.total
			h.mu.Unlock()
			payload := make([]byte, 8, 8+n)
			binary.BigEndian.PutUint64(payload, uint64(total))
			payload = append(payload, chunk...)
			h.send('D', payload)
		}
		if err != nil {
			return
		}
	}
}

func (h *termHelper) send(tipo byte, payload []byte) {
	h.mu.Lock()
	conn := h.client
	h.mu.Unlock()
	if conn == nil {
		return
	}
	h.clientMu.Lock()
	defer h.clientMu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	if err := writeTermFrame(conn, tipo, payload); err != nil {
		_ = conn.Close()
	}
}

func (h *termHelper) status() helperStatus {
	proceso, ocupado, cwd := foregroundInfo(h.proc)
	h.mu.Lock()
	defer h.mu.Unlock()
	if proceso == "" {
		proceso = "shell"
	}
	return helperStatus{PID: h.proc.Pid(), Shell: h.shellPath, Diag: h.exitDiag,
		Proceso: proceso, Ocupado: ocupado,
		CWD: cwd, Total: h.total, Exited: h.exited, Cols: h.cols, Rows: h.rows}
}

func (h *termHelper) serve(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	tipo, payload, err := readTermFrameMax(conn, termAuthFrameMax)
	// El hueco pre-auth se libera aqui: autenticado o no, esta
	// conexion ya no cuenta contra el semaforo (TS-22).
	if h.preAuth != nil {
		select {
		case <-h.preAuth:
		default:
		}
	}
	if err != nil || tipo != 'A' ||
		subtle.ConstantTimeCompare(payload, []byte(h.token)) != 1 {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	// Un solo principal a la vez: la conexion nueva sustituye a la
	// anterior (reinicio del principal sin cerrar la vieja). El
	// clientMu se toma antes de publicar el cliente para que ningun
	// dato en vivo se cuele antes del hola y el replay.
	h.clientMu.Lock()
	h.mu.Lock()
	old := h.client
	h.client = conn
	h.lastClient = time.Now()
	replay := append([]byte{}, h.buffer...)
	total, exited, exitDiag := h.total, h.exited, h.exitDiag
	h.mu.Unlock()
	if old != nil && old != conn {
		_ = old.Close()
	}
	st := h.status()
	st.Total = total
	hola, _ := json.Marshal(st)
	_ = conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	err = writeTermFrame(conn, 'H', hola)
	if err == nil && len(replay) > 0 {
		p := make([]byte, 8, 8+len(replay))
		binary.BigEndian.PutUint64(p, uint64(total))
		p = append(p, replay...)
		err = writeTermFrame(conn, 'D', p)
	}
	if err == nil && exited {
		err = writeTermFrame(conn, 'E', []byte(exitDiag))
	}
	h.clientMu.Unlock()
	if err != nil {
		h.mu.Lock()
		if h.client == conn {
			h.client = nil
			h.lastClient = time.Now()
		}
		h.mu.Unlock()
		return
	}
	defer func() {
		h.mu.Lock()
		if h.client == conn {
			h.client = nil
			h.lastClient = time.Now()
		}
		h.mu.Unlock()
	}()
	for {
		tipo, payload, err := readTermFrame(conn)
		if err != nil {
			return
		}
		h.mu.Lock()
		h.lastClient = time.Now()
		h.mu.Unlock()
		switch tipo {
		case 'I':
			h.enqueueInput(payload)
		case 'R':
			if len(payload) == 4 {
				cols := int(binary.BigEndian.Uint16(payload))
				rows := int(binary.BigEndian.Uint16(payload[2:]))
				if cols < 1 || cols > 1000 || rows < 1 || rows > 1000 {
					continue
				}
				h.mu.Lock()
				h.cols, h.rows = cols, rows
				h.mu.Unlock()
				_ = h.proc.Resize(cols, rows)
			}
		case 'S':
			st, _ := json.Marshal(h.status())
			h.send('S', st)
		case 'K':
			_ = h.proc.Kill()
			_ = h.proc.Close()
			h.writeScroll()
			h.exit()
			return
		}
	}
}

func (h *termHelper) exit() {
	if h.exitFn != nil {
		h.exitFn()
		return
	}
	os.Exit(0)
}

// housekeep vuelca el scrollback sucio y expira la sesion si nadie
// vuelve ni hay salida durante el TTL (el principal tambien limpia
// por SQLite; esto cubre que el principal nunca regrese).
func (h *termHelper) housekeep() {
	for range time.Tick(2 * time.Second) {
		h.mu.Lock()
		dirty := h.dirty
		h.dirty = false
		expired := h.ttl > 0 && h.client == nil &&
			time.Since(h.lastClient) > h.ttl && time.Since(h.lastOutput) > h.ttl
		h.mu.Unlock()
		if dirty {
			h.writeScroll()
		}
		if expired {
			_ = h.proc.Kill()
			_ = h.proc.Close()
			h.exit()
			return
		}
	}
}

// writeScroll guarda [total uint64 BE][buffer] de forma atomica.
func (h *termHelper) writeScroll() {
	h.mu.Lock()
	buffer := append([]byte{}, h.buffer...)
	total := h.total
	h.mu.Unlock()
	writeScrollData(h.scrollPath, total, buffer)
}

func writeScrollData(path string, total int64, buffer []byte) {
	if path == "" {
		return
	}
	data := make([]byte, 8, 8+len(buffer))
	binary.BigEndian.PutUint64(data, uint64(total))
	data = append(data, buffer...)
	tmp := path + ".tmp"
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// writeReadyError anuncia en el archivo ready que el ayudante no
// pudo arrancar la shell, con el error exacto, para que el
// principal lo devuelva al panel en vez de esperar al timeout.
func writeReadyError(readyPath, msg string) {
	if readyPath == "" {
		return
	}
	data, _ := json.Marshal(map[string]any{"error": msg})
	tmp := readyPath + ".tmp"
	if err := os.MkdirAll(filepath.Dir(readyPath), 0o700); err != nil {
		return
	}
	if err := os.WriteFile(tmp, data, 0o600); err == nil {
		_ = os.Rename(tmp, readyPath)
	}
}

// colaLog devuelve el final del log del ayudante para incluirlo en
// el error que ve el panel cuando el ayudante ni anuncia ready.
func colaLog(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return "(sin log en " + path + ")"
	}
	if len(data) > 2048 {
		data = data[len(data)-2048:]
	}
	return strings.TrimSpace(string(data))
}

// diagSalidaShell explica una shell que termino demasiado pronto o
// sin imprimir nada; una salida normal tras trabajar no necesita
// aviso (devuelve "").
func diagSalidaShell(shellPath string, dur time.Duration, total int64, waitErr error) string {
	if dur >= 5*time.Second && total > 0 {
		return ""
	}
	resultado := "codigo de salida 0"
	if waitErr != nil {
		resultado = waitErr.Error()
	}
	return fmt.Sprintf("la shell %s termino tras %s (%s, %d bytes de salida); revisa el log de la sesion en data/term/",
		shellPath, dur.Round(time.Millisecond), resultado, total)
}

func readScrollFile(path string) (buffer []byte, total int64, ok bool) {
	data, err := os.ReadFile(path)
	if err != nil || len(data) < 8 {
		return nil, 0, false
	}
	total = int64(binary.BigEndian.Uint64(data))
	return data[8:], total, true
}

// termLink es la conexion del principal con un ayudante.
type termLink struct {
	conn net.Conn
	mu   sync.Mutex
}

func (l *termLink) send(tipo byte, payload []byte) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.conn.SetWriteDeadline(time.Now().Add(15 * time.Second))
	return writeTermFrame(l.conn, tipo, payload)
}

func (l *termLink) close() { _ = l.conn.Close() }

// dialHelper conecta y autentica; devuelve el hola y el replay
// inicial (buffer y offset final del ayudante).
func dialHelper(addr, token string) (*termLink, helperStatus, []byte, error) {
	var st helperStatus
	conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
	if err != nil {
		return nil, st, nil, err
	}
	link := &termLink{conn: conn}
	_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	if err := link.send('A', []byte(token)); err != nil {
		conn.Close()
		return nil, st, nil, err
	}
	tipo, payload, err := readTermFrame(conn)
	if err != nil || tipo != 'H' {
		conn.Close()
		return nil, st, nil, fmt.Errorf("ayudante sin hola (%q, %v)", tipo, err)
	}
	_ = json.Unmarshal(payload, &st)
	var replay []byte
	if st.Total > 0 {
		// Tras el hola viene una trama de datos con todo el buffer.
		// Si la shell ya termino puede venir 'E'; se trata en el pump.
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		tipo, payload, err = readTermFrame(conn)
		if err == nil && tipo == 'D' && len(payload) >= 8 {
			replay = payload[8:]
		} else if err == nil && tipo == 'E' {
			st.Exited = true
			st.Diag = string(payload)
		} else if err != nil {
			// Sin replay legible no se puede reenganchar con
			// fiabilidad: mejor restaurar desde SQLite.
			conn.Close()
			return nil, st, nil, err
		}
	}
	_ = conn.SetDeadline(time.Time{})
	return link, st, replay, nil
}

// helperTTLHours convierte el TTL en dias a horas para el ayudante,
// con un dia extra de margen: quien manda en la expiracion es el
// principal (SQLite); el ayudante solo se limpia si nadie vuelve.
func helperTTLHours(ttlDays int) string {
	if ttlDays <= 0 {
		return "0"
	}
	return strconv.Itoa((ttlDays + 1) * 24)
}
