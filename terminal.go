package main

// Terminal persistente tipo screen, con pestanas: cada pestana es una
// sesion con id estable guardada en SQLite (nombre, orden, cwd,
// scrollback de 1 MiB, estado y ultima actividad). La shell vive en un
// proceso ayudante desacoplado (termhelper.go), asi que:
//
//   - Cerrar el navegador o perder la red: el proceso sigue en el
//     servidor y al volver se reengancha la misma sesion, sin
//     duplicar pestanas ni procesos.
//   - Reiniciar ThowiShell sin apagar la maquina: el ayudante sigue
//     vivo y el principal se reengancha a la misma shell y comando.
//   - Apagar la maquina (o que el ayudante muera): al volver, la
//     pestana se restaura con su historial y una shell nueva en el
//     mismo cwd, con un aviso en la propia terminal.
//
// Protocolo (SSE + POST, pasa por proxies y tuneles):
//
//	GET  /terminal/sesiones                 lista de pestanas
//	POST /terminal/sesiones                 {id?,nombre?,cols,rows}
//	GET  /terminal/sesiones/{id}/flujo?desde=N  SSE con replay
//	POST /terminal/sesiones/{id}/entrada    {cliente,seq,data}
//	POST /terminal/sesiones/{id}/tamano     {cols,rows}
//	POST /terminal/sesiones/{id}/renombrar  {nombre}
//	POST /terminal/sesiones/{id}/orden      {orden:[ids]}
//	POST /terminal/sesiones/{id}/reiniciar  shell nueva en la pestana
//	POST /terminal/sesiones/{id}/cerrar     mata la sesion y la borra
//	POST /terminal/sesiones/{id}/dividir    {direccion,cols,rows,sesion_id?}
//	POST /terminal/sesiones/{id}/desdividir panel -> pestana propia
//	POST /terminal/sesiones/{id}/division   {ratio}
//
// Una pestana puede dividirse en dos paneles: dos sesiones del mismo
// grupo (grupo = id de la primera), panel 0 y 1, con direccion
// ("v" lado a lado, "h" arriba/abajo) y proporcion guardadas en
// SQLite. Cada panel es una sesion persistente completa con nombre
// propio y unico. La X de un panel lo devuelve como pestana arriba
// (desdividir, sin matar nada); cerrar permanente es la X de la
// pestana o matar desde la lista de sesiones, y deja al hermano
// como pestana simple a todo el espacio.
//
// La salida lleva offset absoluto de bytes (continua entre shells de
// una misma pestana): al reconectar se manda solo lo que falta. La
// entrada lleva secuencia por cliente y los reenvios no se duplican.
// Sin cliente ni actividad durante TERMINAL_TTL_DAYS (defecto 7) la
// sesion expira y se limpia.

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "embed"
)

//go:embed assets/terminal.js
var terminalJS []byte

const (
	termBufferBytes    = 1 << 20 // replay/scrollback: ultimo 1 MiB
	termMaxSessions    = 16
	termMaxSSESession  = 4                // flujos SSE por sesion (TS-22)
	termMaxSSEGlobal   = 32               // flujos SSE en total (TS-22)
	termEphemeralGrace = 15 * time.Minute // consola de atajo sin cliente
	termPingEvery      = 10 * time.Second

	termViva       = "viva"       // ayudante conectado, shell corriendo
	termTerminada  = "terminada"  // la shell salio; queda el historial
	termRestaurada = "restaurada" // el proceso anterior murio; shell nueva al abrir
)

type termSession struct {
	id       string
	done     chan struct{} // se cierra al borrar la sesion
	mu       sync.Mutex
	nombre   string
	orden    int
	grupo    string  // pestana a la que pertenece (id del panel 0)
	panel    int     // 0 o 1 dentro de la pestana
	division string  // "" simple, "v" lado a lado, "h" arriba/abajo
	ratio    float64 // fraccion del panel 0 (0.15..0.85)
	estado   string
	cwd      string
	efimera  bool  // consola de atajo: no persiste; al cerrar muere el comando
	atajoID  int64 // atajo que la lanzo (0 = ninguna)
	cols     int
	rows     int

	buffer []byte // ultimos termBufferBytes bytes de salida
	total  int64  // offset absoluto (continua entre shells)
	base   int64  // total al arrancar el ayudante actual
	subs   map[chan termChunk]struct{}

	link        *termLink
	helperAddr  string
	helperToken string
	shellPID    int
	proceso     string
	ocupado     bool

	created      time.Time
	lastClient   time.Time
	lastActivity time.Time
	dirty        bool // pendiente de volcar a SQLite
	inputSeq     map[string]int64
	sse          int // flujos SSE abiertos de esta sesion (TS-22)
}

type termChunk struct {
	end  int64
	data []byte
}

type termManager struct {
	store    *store
	dataDir  string
	home     string
	shellCmd string
	shell    shellSpec
	ttl      time.Duration // 0 = sin expiracion

	mu          sync.Mutex
	all         map[string]*termSession
	sseGlobal   int  // flujos SSE abiertos en total (TS-22)
	closed      bool // principal apagandose: no tocar estados
	bufferBytes int
	// spawnFn es sustituible en pruebas.
	spawnFn func(s *termSession, cols, rows int) error
}

func newTermManager(st *store, dataDir, home, shellCmd string, ttlDays int) *termManager {
	m := &termManager{store: st, dataDir: dataDir, home: home, shellCmd: shellCmd,
		shell: resolveShell(shellCmd), all: map[string]*termSession{},
		bufferBytes: termBufferBytes}
	if ttlDays > 0 {
		m.ttl = time.Duration(ttlDays) * 24 * time.Hour
	}
	m.spawnFn = m.spawnHelper
	m.load()
	go m.housekeep()
	return m
}

func (m *termManager) termDir() string { return filepath.Join(m.dataDir, "term") }
func (m *termManager) scrollPath(id string) string {
	return filepath.Join(m.termDir(), id+".scroll")
}

// load recupera las pestanas de SQLite y se reengancha a los
// ayudantes que sigan vivos (reinicio del principal). Las que no
// respondan quedan restauradas: historial y cwd, shell nueva al
// abrirlas.
func (m *termManager) load() {
	if m.store == nil {
		return
	}
	rows, err := m.store.db.Query(`SELECT id,name,orden,cwd,estado,created,
		last_activity,last_client,scrollback,total,offset_base,helper_addr,
		helper_token,shell_pid,cols,rows,grupo,panel,division,ratio FROM term_sessions ORDER BY orden,panel,id`)
	if err != nil {
		return
	}
	defer rows.Close()
	var loaded []*termSession
	for rows.Next() {
		s := &termSession{subs: map[chan termChunk]struct{}{},
			done: make(chan struct{}), inputSeq: map[string]int64{}}
		var created, lastAct, lastClient int64
		var scroll []byte
		if err := rows.Scan(&s.id, &s.nombre, &s.orden, &s.cwd, &s.estado,
			&created, &lastAct, &lastClient, &scroll, &s.total, &s.base,
			&s.helperAddr, &s.helperToken, &s.shellPID, &s.cols, &s.rows,
			&s.grupo, &s.panel, &s.division, &s.ratio); err != nil {
			continue
		}
		if s.grupo == "" {
			s.grupo = s.id
		}
		if s.ratio <= 0 || s.ratio >= 1 {
			s.ratio = 0.5
		}
		s.buffer = scroll
		s.created = time.Unix(created, 0)
		s.lastActivity = time.Unix(lastAct, 0)
		s.lastClient = time.Unix(lastClient, 0)
		loaded = append(loaded, s)
	}
	// Nombres unicos y consistentes en pestanas, paneles y la lista
	// de sesiones: duplicados viejos (dividir copiaba el nombre) se
	// renombran al siguiente libre y quedan persistidos.
	usados := map[string]bool{}
	for _, s := range loaded {
		if s.nombre == "" || usados[s.nombre] {
			s.nombre = nombreUnico(s.nombre, usados)
			s.dirty = true
		}
		usados[s.nombre] = true
	}
	for _, s := range loaded {
		if s.estado == termViva {
			if err := m.attach(s); err != nil {
				s.estado = termRestaurada
				s.dirty = true
			}
		}
		m.mu.Lock()
		m.all[s.id] = s
		m.mu.Unlock()
	}
	for _, s := range loaded {
		s.mu.Lock()
		dirty := s.dirty
		s.mu.Unlock()
		if dirty {
			m.persist(s)
		}
	}
}

// attach conecta con el ayudante de una sesion viva y arranca el pump.
func (m *termManager) attach(s *termSession) error {
	s.mu.Lock()
	addr, token := s.helperAddr, s.helperToken
	s.mu.Unlock()
	if addr == "" || token == "" {
		return fmt.Errorf("sin ayudante registrado")
	}
	link, st, replay, err := dialHelper(addr, token)
	if err != nil {
		return err
	}
	s.mu.Lock()
	s.link = link
	s.shellPID = st.PID
	s.proceso, s.ocupado = st.Proceso, st.Ocupado
	if st.CWD != "" {
		s.cwd = st.CWD
	}
	if replay != nil {
		// Historial anterior a esta shell (hasta base) + buffer del
		// ayudante: ni se pierde lo viejo ni se duplica lo reciente.
		start := s.total - int64(len(s.buffer))
		var prefix []byte
		if start < s.base {
			prefix = s.buffer[:s.base-start]
		}
		s.buffer = append(append([]byte{}, prefix...), replay...)
		if len(s.buffer) > m.bufferBytes {
			s.buffer = append([]byte{}, s.buffer[len(s.buffer)-m.bufferBytes:]...)
		}
	}
	s.total = s.base + st.Total
	if st.Exited {
		s.estado = termTerminada
	} else {
		s.estado = termViva
	}
	s.dirty = true
	s.mu.Unlock()
	if st.Exited && st.Diag != "" {
		m.appendNotice(s, st.Diag)
	}
	go m.pumpLink(s, link)
	return nil
}

// spawnHelper arranca un ayudante nuevo para la sesion (shell nueva
// en su cwd) y se conecta a el.
func (m *termManager) spawnHelper(s *termSession, cols, rows int) error {
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	s.mu.Lock()
	cwd := s.cwd
	s.mu.Unlock()
	if cwd == "" {
		cwd = m.home
	}
	if st, err := os.Stat(cwd); err != nil || !st.IsDir() {
		cwd = m.home
	}
	if err := os.MkdirAll(m.termDir(), 0o700); err != nil {
		return err
	}
	token := randToken(24)
	readyPath := filepath.Join(m.termDir(), s.id+".ready")
	_ = os.Remove(readyPath)
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	ttlDays := 0
	if m.ttl > 0 {
		ttlDays = int(m.ttl / (24 * time.Hour))
	}
	cmd := exec.Command(exe, "--term-helper",
		"--id", s.id, "--cwd", cwd,
		"--cols", strconv.Itoa(cols), "--rows", strconv.Itoa(rows),
		"--shell", m.shellCmd, "--ready", readyPath,
		"--scroll", m.scrollPath(s.id),
		"--ttl-hours", helperTTLHours(ttlDays))
	cmd.Env = mergeEnv(baseEnv(false), []string{"THOWISHELL_TERM_TOKEN=" + token})
	cmd.Stdin = nil
	if logFile, err := os.OpenFile(filepath.Join(m.termDir(), s.id+".log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
		cmd.Stdout, cmd.Stderr = logFile, logFile
		defer logFile.Close()
	}
	detachHelper(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	// El ayudante es de larga vida: no se le espera; Release evita
	// que quede zombie cuando salga con el principal aun vivo.
	_ = cmd.Process.Release()
	deadline := time.Now().Add(10 * time.Second)
	var addr string
	for time.Now().Before(deadline) {
		if data, err := os.ReadFile(readyPath); err == nil {
			var ready struct {
				Addr  string `json:"addr"`
				Error string `json:"error"`
			}
			if json.Unmarshal(data, &ready) == nil {
				if ready.Error != "" {
					return fmt.Errorf("%s", ready.Error)
				}
				if ready.Addr != "" {
					addr = ready.Addr
					break
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if addr == "" {
		return fmt.Errorf("el ayudante de terminal no arranco (shell %s); log: %s",
			m.shell.Path, colaLog(filepath.Join(m.termDir(), s.id+".log")))
	}
	s.mu.Lock()
	s.helperAddr, s.helperToken = addr, token
	s.cwd, s.cols, s.rows = cwd, cols, rows
	s.mu.Unlock()
	return m.attach(s)
}

// pumpLink traslada la salida del ayudante al buffer, a los clientes
// SSE y a SQLite (via dirty). Si el enlace cae sin fin de shell, la
// sesion queda restaurada: el proceso anterior se perdio.
func (m *termManager) pumpLink(s *termSession, link *termLink) {
	for {
		tipo, payload, err := readTermFrame(link.conn)
		if err != nil {
			m.mu.Lock()
			closed := m.closed
			m.mu.Unlock()
			if closed {
				return
			}
			s.mu.Lock()
			if s.link == link {
				s.link = nil
				if s.estado == termViva {
					s.estado = termRestaurada
				}
				s.dirty = true
				m.closeSubsLocked(s)
			}
			s.mu.Unlock()
			m.persist(s)
			return
		}
		switch tipo {
		case 'D':
			if len(payload) < 8 {
				continue
			}
			data := payload[8:]
			s.mu.Lock()
			s.total = s.base + int64(binary.BigEndian.Uint64(payload))
			s.buffer = append(s.buffer, data...)
			if len(s.buffer) > m.bufferBytes {
				s.buffer = append([]byte{}, s.buffer[len(s.buffer)-m.bufferBytes:]...)
			}
			s.lastActivity = time.Now()
			s.dirty = true
			c := termChunk{end: s.total, data: append([]byte{}, data...)}
			for ch := range s.subs {
				select {
				case ch <- c:
				default: // suscriptor lento: se corta y reconecta
					delete(s.subs, ch)
					close(ch)
				}
			}
			s.mu.Unlock()
		case 'S':
			var st helperStatus
			if json.Unmarshal(payload, &st) == nil {
				s.mu.Lock()
				s.proceso, s.ocupado, s.shellPID = st.Proceso, st.Ocupado, st.PID
				if st.CWD != "" && st.CWD != s.cwd {
					s.cwd = st.CWD
					s.dirty = true
				}
				s.mu.Unlock()
			}
		case 'E':
			if len(payload) > 0 {
				m.appendNotice(s, string(payload))
			}
			s.mu.Lock()
			s.estado = termTerminada
			s.ocupado = false
			s.dirty = true
			m.closeSubsLocked(s)
			s.mu.Unlock()
			m.persist(s)
		}
	}
}

func (m *termManager) closeSubsLocked(s *termSession) {
	for ch := range s.subs {
		delete(s.subs, ch)
		close(ch)
	}
}

// appendNotice deja un aviso en el historial de la pestana (visible
// al reenganchar) y lo reparte a los clientes conectados.
func (m *termManager) appendNotice(s *termSession, texto string) {
	aviso := []byte("\r\n\x1b[38;5;244m— " + texto + " —\x1b[0m\r\n")
	s.mu.Lock()
	s.total += int64(len(aviso))
	s.buffer = append(s.buffer, aviso...)
	if len(s.buffer) > m.bufferBytes {
		s.buffer = append([]byte{}, s.buffer[len(s.buffer)-m.bufferBytes:]...)
	}
	s.dirty = true
	c := termChunk{end: s.total, data: aviso}
	for ch := range s.subs {
		select {
		case ch <- c:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
	s.mu.Unlock()
}

// ensureLive deja la sesion con shell corriendo: si estaba restaurada
// (apagon o ayudante muerto) rescata el scrollback del ayudante si es
// mas nuevo que el de SQLite, avisa y arranca shell nueva en el cwd.
func (m *termManager) ensureLive(s *termSession, cols, rows int) error {
	s.mu.Lock()
	viva := s.link != nil && s.estado == termViva
	estado := s.estado
	s.mu.Unlock()
	if viva {
		return nil
	}
	if estado == termTerminada {
		return fmt.Errorf("sesion terminada")
	}
	if buffer, total, ok := readScrollFile(m.scrollPath(s.id)); ok {
		s.mu.Lock()
		if s.base+total > s.total {
			s.buffer = buffer
			s.total = s.base + total
		}
		s.mu.Unlock()
	}
	m.appendNotice(s, "sesion restaurada: el proceso anterior termino, shell nueva")
	s.mu.Lock()
	s.base = s.total
	s.estado = termViva
	s.dirty = true
	s.mu.Unlock()
	if err := m.spawnFn(s, cols, rows); err != nil {
		s.mu.Lock()
		s.estado = termRestaurada
		s.dirty = true
		s.mu.Unlock()
		m.persist(s)
		return err
	}
	m.persist(s)
	return nil
}

// shutdown suelta los enlaces con los ayudantes sin matar ninguna
// shell: es lo que pasa al reiniciar ThowiShell. Al volver, load()
// se reengancha a los mismos ayudantes.
func (m *termManager) shutdown() {
	// Las efimeras (consolas de atajo) mueren con el principal: no
	// se reenganchan tras reiniciar. Las persistentes se sueltan.
	for _, s := range m.list() {
		s.mu.Lock()
		efimera := s.efimera
		s.mu.Unlock()
		if efimera {
			m.killSession(s)
		}
	}
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	for _, s := range m.list() {
		s.mu.Lock()
		link := s.link
		s.link = nil
		s.dirty = true
		s.mu.Unlock()
		m.persist(s)
		if link != nil {
			link.close()
		}
	}
}

func (m *termManager) get(id string) *termSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.all[id]
}

func (m *termManager) list() []*termSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*termSession, 0, len(m.all))
	for _, s := range m.all {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].orden != out[j].orden {
			return out[i].orden < out[j].orden
		}
		return out[i].created.Before(out[j].created)
	})
	return out
}

// siguienteNombreTerminal: el primer «Terminal N» libre.
func siguienteNombreTerminal(usados map[string]bool) string {
	for i := 1; ; i++ {
		n := "Terminal " + strconv.Itoa(i)
		if !usados[n] {
			return n
		}
	}
}

// nombreUnico deja el nombre libre frente a usados: vacio o un
// «Terminal N» duplicado pasa al siguiente libre; un nombre propio
// duplicado recibe sufijo numerico.
func nombreUnico(nombre string, usados map[string]bool) string {
	if nombre == "" {
		return siguienteNombreTerminal(usados)
	}
	if !usados[nombre] {
		return nombre
	}
	if strings.HasPrefix(nombre, "Terminal ") {
		if _, err := strconv.Atoi(strings.TrimPrefix(nombre, "Terminal ")); err == nil {
			return siguienteNombreTerminal(usados)
		}
	}
	for i := 2; ; i++ {
		c := nombre + " " + strconv.Itoa(i)
		if !usados[c] {
			return c
		}
	}
}

// nombreUnicoPara resuelve el nombre contra las sesiones vivas,
// excluyendo la propia (renombrar sin cambiar no se renombra solo).
func (m *termManager) nombreUnicoPara(nombre, excluir string) string {
	usados := map[string]bool{}
	for _, o := range m.list() {
		if o.id == excluir {
			continue
		}
		o.mu.Lock()
		usados[o.nombre] = true
		o.mu.Unlock()
	}
	return nombreUnico(nombre, usados)
}

// create abre una pestana nueva con su shell y la persiste.
func (m *termManager) create(nombre string, cols, rows int) (*termSession, error) {
	return m.createOpts(nombre, "", cols, rows, false, 0)
}

// createEphemeral abre la consola de un atajo: sesion efimera en el
// cwd del atajo, sin fila en SQLite. Cerrar la pestana (o que pase
// la gracia sin cliente, o reiniciar ThowiShell) mata su arbol.
func (m *termManager) createEphemeral(nombre, cwd string, atajoID int64) (*termSession, error) {
	return m.createOpts(nombre, cwd, 100, 30, true, atajoID)
}

func (m *termManager) createOpts(nombre, cwd string, cols, rows int, efimera bool, atajoID int64) (*termSession, error) {
	m.mu.Lock()
	if len(m.all) >= termMaxSessions {
		m.mu.Unlock()
		return nil, fmt.Errorf("limite de pestanas alcanzado (%d)", termMaxSessions)
	}
	orden := 0
	for _, s := range m.all {
		if s.orden >= orden {
			orden = s.orden + 1
		}
	}
	m.mu.Unlock()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		return nil, err
	}
	nombre = m.nombreUnicoPara(nombre, "")
	now := time.Now()
	id := hex.EncodeToString(raw)
	if cwd == "" {
		cwd = m.home
	}
	s := &termSession{id: id, grupo: id, ratio: 0.5, nombre: nombre, orden: orden,
		estado: termViva, cwd: cwd, cols: cols, rows: rows,
		efimera: efimera, atajoID: atajoID,
		subs: map[chan termChunk]struct{}{}, done: make(chan struct{}),
		created: now, lastClient: now, lastActivity: now,
		inputSeq: map[string]int64{}, dirty: true}
	m.mu.Lock()
	m.all[s.id] = s
	m.mu.Unlock()
	if err := m.spawnFn(s, cols, rows); err != nil {
		m.mu.Lock()
		delete(m.all, s.id)
		m.mu.Unlock()
		return nil, err
	}
	m.persist(s)
	return s, nil
}

// sendInput escribe en la shell de la sesion (lanzar el comando de
// un atajo en su consola efimera).
func (m *termManager) sendInput(s *termSession, texto string) error {
	s.mu.Lock()
	link := s.link
	s.lastActivity = time.Now()
	s.mu.Unlock()
	if link == nil {
		return fmt.Errorf("sesion sin shell")
	}
	return link.send('I', []byte(texto))
}

// killSession mata el ayudante/shell, borra la fila y sus archivos.
func (m *termManager) killSession(s *termSession) {
	m.mu.Lock()
	delete(m.all, s.id)
	var superviviente *termSession
	for _, o := range m.all {
		if o.grupo == s.grupo && o.id != s.id {
			superviviente = o
		}
	}
	m.mu.Unlock()
	if superviviente != nil {
		// Cerrar un panel deja el otro a todo el espacio.
		superviviente.mu.Lock()
		superviviente.grupo = superviviente.id
		superviviente.panel = 0
		superviviente.division = ""
		superviviente.ratio = 0.5
		superviviente.dirty = true
		superviviente.mu.Unlock()
		m.persist(superviviente)
	}
	s.mu.Lock()
	link, addr, token := s.link, s.helperAddr, s.helperToken
	s.link = nil
	m.closeSubsLocked(s)
	s.mu.Unlock()
	close(s.done)
	if link != nil {
		_ = link.send('K', nil)
		link.close()
	} else if addr != "" && token != "" {
		if l, _, _, err := dialHelper(addr, token); err == nil {
			_ = l.send('K', nil)
			l.close()
		}
	}
	if m.store != nil {
		_, _ = m.store.db.Exec(`DELETE FROM term_sessions WHERE id=?`, s.id)
	}
	for _, suf := range []string{".scroll", ".ready", ".log"} {
		_ = os.Remove(filepath.Join(m.termDir(), s.id+suf))
	}
}

// persist vuelca la sesion a SQLite (upsert completo).
func (m *termManager) persist(s *termSession) {
	if m.store == nil {
		return
	}
	s.mu.Lock()
	efimera := s.efimera
	s.mu.Unlock()
	if efimera {
		return // consola de atajo: no sobrevive a un reinicio
	}
	s.mu.Lock()
	s.dirty = false
	args := []any{s.id, s.nombre, s.orden, s.cwd, s.estado, s.created.Unix(),
		s.lastActivity.Unix(), s.lastClient.Unix(), append([]byte{}, s.buffer...),
		s.total, s.base, s.helperAddr, s.helperToken, s.shellPID, s.cols, s.rows,
		s.grupo, s.panel, s.division, s.ratio}
	s.mu.Unlock()
	_, _ = m.store.db.Exec(`INSERT INTO term_sessions
		(id,name,orden,cwd,estado,created,last_activity,last_client,scrollback,
		 total,offset_base,helper_addr,helper_token,shell_pid,cols,rows,
		 grupo,panel,division,ratio)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET name=excluded.name, orden=excluded.orden,
		 cwd=excluded.cwd, estado=excluded.estado,
		 last_activity=excluded.last_activity, last_client=excluded.last_client,
		 scrollback=excluded.scrollback, total=excluded.total,
		 offset_base=excluded.offset_base, helper_addr=excluded.helper_addr,
		 helper_token=excluded.helper_token, shell_pid=excluded.shell_pid,
		 cols=excluded.cols, rows=excluded.rows, grupo=excluded.grupo,
		 panel=excluded.panel, division=excluded.division, ratio=excluded.ratio`, args...)
}

// housekeep: vuelca lo sucio cada segundo, pide estado a los
// ayudantes (proceso en primer plano y cwd al dia) y expira sesiones
// sin cliente ni actividad pasado el TTL.
func (m *termManager) housekeep() {
	for range time.Tick(time.Second) {
		now := time.Now()
		for _, s := range m.list() {
			s.mu.Lock()
			dirty, link := s.dirty, s.link
			expired := m.ttl > 0 && len(s.subs) == 0 &&
				now.Sub(s.lastClient) > m.ttl && now.Sub(s.lastActivity) > m.ttl
			// Efimera sin cliente pasada la gracia: se cierra sola
			// y su comando se detiene (cerrar el navegador cuenta).
			if s.efimera && len(s.subs) == 0 && now.Sub(s.lastClient) > termEphemeralGrace {
				expired = true
			}
			s.mu.Unlock()
			if expired {
				m.killSession(s)
				continue
			}
			if link != nil {
				_ = link.send('S', nil)
			}
			if dirty {
				m.persist(s)
			}
		}
	}
}

func (s *termSession) touch() {
	s.mu.Lock()
	s.lastClient = time.Now()
	s.mu.Unlock()
}

type termInfo struct {
	ID              string  `json:"id"`
	Nombre          string  `json:"nombre"`
	Orden           int     `json:"orden"`
	Estado          string  `json:"estado"`
	Conectada       bool    `json:"conectada"`
	Proceso         string  `json:"proceso"`
	Ocupado         bool    `json:"ocupado"`
	PID             int     `json:"pid"`
	CWD             string  `json:"cwd"`
	Creada          int64   `json:"creada"`
	UltimaActividad int64   `json:"ultima_actividad"`
	Cols            int     `json:"cols"`
	Rows            int     `json:"rows"`
	Grupo           string  `json:"grupo"`
	Panel           int     `json:"panel"`
	Division        string  `json:"division"`
	Ratio           float64 `json:"ratio"`
	Efimera         bool    `json:"efimera,omitempty"`
	Atajo           int64   `json:"atajo,omitempty"`
}

func (s *termSession) info() termInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	proceso := s.proceso
	if proceso == "" && s.estado == termViva {
		proceso = "shell"
	}
	return termInfo{ID: s.id, Nombre: s.nombre, Orden: s.orden, Estado: s.estado,
		Conectada: len(s.subs) > 0, Proceso: proceso, Ocupado: s.ocupado,
		PID: s.shellPID, CWD: s.cwd, Creada: s.created.Unix(),
		UltimaActividad: s.lastActivity.Unix(), Cols: s.cols, Rows: s.rows,
		Grupo: s.grupo, Panel: s.panel, Division: s.division, Ratio: s.ratio,
		Efimera: s.efimera, Atajo: s.atajoID}
}

func writeTermJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (m *termManager) listSessions(w http.ResponseWriter, r *http.Request) {
	infos := []termInfo{}
	for _, s := range m.list() {
		infos = append(infos, s.info())
	}
	writeTermJSON(w, http.StatusOK, map[string]any{"sesiones": infos})
}

// createOrResume: con id conocido reengancha la misma pestana (y la
// restaura si el proceso anterior murio); sin id crea una nueva.
func (m *termManager) createOrResume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID     string `json:"id"`
		Nombre string `json:"nombre"`
		Cols   int    `json:"cols"`
		Rows   int    `json:"rows"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	if body.ID != "" {
		if s := m.get(body.ID); s != nil {
			s.touch()
			s.mu.Lock()
			restaurada := s.estado == termRestaurada
			s.mu.Unlock()
			if err := m.ensureLive(s, body.Cols, body.Rows); err != nil &&
				s.info().Estado != termTerminada {
				writeTermJSON(w, http.StatusInternalServerError,
					map[string]string{"error": err.Error()})
				return
			}
			if body.Cols > 0 && body.Rows > 0 {
				m.resizeSession(s, body.Cols, body.Rows)
			}
			info := s.info()
			writeTermJSON(w, http.StatusOK, map[string]any{
				"id": s.id, "resumed": true, "restaurada": restaurada,
				"estado": info.Estado, "nombre": info.Nombre})
			return
		}
	}
	s, err := m.create(strings.TrimSpace(body.Nombre), body.Cols, body.Rows)
	if err != nil {
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeTermJSON(w, http.StatusCreated, map[string]any{
		"id": s.id, "resumed": false, "estado": termViva, "nombre": s.nombre})
}

func (m *termManager) resizeSession(s *termSession, cols, rows int) {
	s.mu.Lock()
	s.cols, s.rows = cols, rows
	link := s.link
	s.mu.Unlock()
	if link != nil {
		payload := make([]byte, 4)
		binary.BigEndian.PutUint16(payload, uint16(cols))
		binary.BigEndian.PutUint16(payload[2:], uint16(rows))
		_ = link.send('R', payload)
	}
}

// stream: SSE con replay desde offset, datos en vivo y ping.
func (m *termManager) stream(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	// Tope SSE (TS-22): cada flujo multiplica el replay (hasta
	// 1 MiB en base64) y una goroutine; sin tope, una sesion
	// autenticada podia agotar memoria abriendo flujos en bucle.
	m.mu.Lock()
	s.mu.Lock()
	if s.sse >= termMaxSSESession || m.sseGlobal >= termMaxSSEGlobal {
		s.mu.Unlock()
		m.mu.Unlock()
		writeTermJSON(w, http.StatusTooManyRequests, map[string]string{"error": "demasiados flujos de terminal abiertos"})
		return
	}
	s.sse++
	m.sseGlobal++
	s.mu.Unlock()
	m.mu.Unlock()
	defer func() {
		m.mu.Lock()
		m.sseGlobal--
		m.mu.Unlock()
		s.mu.Lock()
		s.sse--
		s.mu.Unlock()
	}()
	_ = m.ensureLive(s, 0, 0) // restaurada: shell nueva al abrir
	desde := int64(-1)
	if v := r.URL.Query().Get("desde"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			desde = n
		}
	}
	if v := r.Header.Get("Last-Event-ID"); desde < 0 && v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			desde = n
		}
	}
	ch := make(chan termChunk, 128)
	s.mu.Lock()
	replay, start, total, truncado := s.replayLocked(desde)
	if desde < 0 || truncado {
		// Replay historico completo (recarga de la pagina): las
		// consultas viejas ya fueron respondidas en su momento.
		// Si se reenvian tal cual, xterm las responde otra vez y
		// la respuesta entra como tecleo en el programa (p. ej.
		// "]11;rgb:..." en el input de un CLI agentico). El replay
		// incremental (solo lo que falta) no se toca: ahi la
		// consulta es nueva para este cliente y puede estar
		// esperando respuesta.
		replay = sinConsultasReplay(replay)
	}
	estado := s.estado
	if estado == termViva {
		s.subs[ch] = struct{}{}
	}
	s.lastClient = time.Now()
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
		s.lastClient = time.Now() // el TTL corre desde la desconexion
		s.dirty = true
		s.mu.Unlock()
	}()
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming no soportado"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	// no-transform: que un proxy con TLS (Cloudflare con dominio
	// propio, Caddy) no comprima el flujo; comprimir es bufferizar
	// y la terminal dejaria de ser en vivo.
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	send := func(format string, args ...any) bool {
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	hola, _ := json.Marshal(map[string]any{
		"desde": start, "total": total, "truncado": truncado,
		"cerrada": estado == termTerminada, "estado": estado,
	})
	if !send("event: hola\ndata: %s\n\n", hola) {
		return
	}
	if len(replay) > 0 {
		if !send("id: %d\nevent: data\ndata: %s\n\n", total, base64.StdEncoding.EncodeToString(replay)) {
			return
		}
	}
	if estado != termViva {
		send("event: end\ndata: {}\n\n")
		return
	}
	ping := time.NewTicker(termPingEvery)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			send("event: end\ndata: {}\n\n")
			return
		case <-ping.C:
			if !send(": ping\n\nevent: ping\ndata: {}\n\n") {
				return
			}
		case c, ok := <-ch:
			if !ok {
				// Shell terminada, sesion borrada o enlace caido.
				// Solo terminada/borrada es fin; si el ayudante se
				// perdio, el cliente reconecta y se restaura.
				if s.info().Estado == termTerminada || m.get(s.id) == nil {
					send("event: end\ndata: {}\n\n")
				}
				return
			}
			if !send("id: %d\nevent: data\ndata: %s\n\n", c.end, base64.StdEncoding.EncodeToString(c.data)) {
				return
			}
		}
	}
}

// replayLocked es replay con s.mu ya tomado.
func (s *termSession) replayLocked(desde int64) (data []byte, start, total int64, truncado bool) {
	total = s.total
	start = total - int64(len(s.buffer))
	if desde < 0 {
		return append([]byte{}, s.buffer...), start, total, false
	}
	if desde < start {
		return append([]byte{}, s.buffer...), start, total, true
	}
	if desde >= total {
		return nil, desde, total, false
	}
	return append([]byte{}, s.buffer[desde-start:]...), desde, total, false
}

// sinConsultasReplay quita del replay historico las secuencias que
// piden una respuesta a la terminal: OSC 10/11/4/52 con "?", DA
// (CSI c, CSI > c), DSR (CSI n), DECRQM (CSI $ p), kitty keyboard
// (CSI ? u), XTVERSION (CSI > q), reportes XTWINOPS (CSI 14 t y
// afines), DECRQSS/XTGETTCAP (DCS $ q, DCS + q), graphics query
// (APC a=q), DECID (ESC Z) y ENQ. Todo lo demas se conserva byte a
// byte: colores y temas (OSC de fijar), titulo, hipervinculos,
// modos (alt screen, bracketed paste, mouse), sixel y texto.
// Una secuencia incompleta al final se deja tal cual: si el
// programa la esta emitiendo ahora, su continuacion llega en vivo
// y la respuesta es legitima.
func sinConsultasReplay(data []byte) []byte {
	if !bytes.ContainsAny(data, "\x1b\x05") {
		return data
	}
	out := make([]byte, 0, len(data))
	i := 0
	for i < len(data) {
		c := data[i]
		if c == 0x05 { // ENQ: pide el answerback
			i++
			continue
		}
		if c != 0x1b || i+1 >= len(data) {
			out = append(out, c)
			i++
			continue
		}
		switch data[i+1] {
		case ']': // OSC, termina en BEL o ST
			end, term := finCadenaTerm(data, i+2, true)
			if end < 0 {
				return append(out, data[i:]...)
			}
			if !esConsultaOSC(data[i+2 : end]) {
				out = append(out, data[i:end+term]...)
			}
			i = end + term
		case 'P', '_', 'X', '^': // DCS, APC, SOS, PM: terminan en ST
			end, term := finCadenaTerm(data, i+2, false)
			if end < 0 {
				return append(out, data[i:]...)
			}
			payload := data[i+2 : end]
			consulta := (data[i+1] == 'P' &&
				(bytes.HasPrefix(payload, []byte("$q")) ||
					bytes.HasPrefix(payload, []byte("+q")))) ||
				(data[i+1] == '_' && esConsultaAPC(payload))
			if !consulta {
				out = append(out, data[i:end+term]...)
			}
			i = end + term
		case '[': // CSI: parametros, intermedios y final
			j := i + 2
			for j < len(data) && data[j] >= 0x30 && data[j] <= 0x3f {
				j++
			}
			k := j
			for k < len(data) && data[k] >= 0x20 && data[k] <= 0x2f {
				k++
			}
			if k >= len(data) {
				return append(out, data[i:]...)
			}
			if data[k] < 0x40 || data[k] > 0x7e {
				out = append(out, c) // CSI malformada: no tocar
				i++
				continue
			}
			if !esConsultaCSI(data[i+2:j], data[j:k], data[k]) {
				out = append(out, data[i:k+1]...)
			}
			i = k + 1
		case 'Z': // DECID: pide atributos como DA
			i += 2
		default: // ESC + intermedios + final (charset, etc.)
			j := i + 1
			for j < len(data) && data[j] >= 0x20 && data[j] <= 0x2f {
				j++
			}
			if j < len(data) && data[j] >= 0x30 && data[j] <= 0x7e {
				out = append(out, data[i:j+1]...)
				i = j + 1
			} else {
				out = append(out, data[i:i+2]...)
				i += 2
			}
		}
	}
	return out
}

// esConsultaAPC: graphics query de kitty (APC G a=q,...). Solo se
// mira la parte de control, antes del ';': el base64 de una imagen
// puede contener "a=q" por casualidad y no es una consulta.
func esConsultaAPC(payload []byte) bool {
	if len(payload) == 0 || payload[0] != 'G' {
		return false
	}
	control, _, _ := bytes.Cut(payload[1:], []byte(";"))
	for _, campo := range bytes.Split(control, []byte(",")) {
		if string(campo) == "a=q" {
			return true
		}
	}
	return false
}

// finCadenaTerm busca el fin de una cadena OSC/DCS/APC desde from.
// Devuelve el indice donde acaba el payload y el largo del
// terminador (BEL=1, ST=2). Un ESC que no es ST aborta la cadena
// sin consumirlo. Sin terminador devuelve -1.
func finCadenaTerm(data []byte, from int, bel bool) (int, int) {
	for i := from; i < len(data); i++ {
		switch {
		case bel && data[i] == 0x07:
			return i, 1
		case data[i] == 0x1b:
			if i+1 < len(data) && data[i+1] == '\\' {
				return i, 2
			}
			return i, 0
		}
	}
	return -1, 0
}

// esConsultaOSC: OSC numerico con un campo "?" (11;?, 4;1;?,
// 52;c;?). El OSC 8 de hipervinculos no es consulta.
func esConsultaOSC(payload []byte) bool {
	campos := bytes.Split(payload, []byte(";"))
	if len(campos) < 2 || string(campos[0]) == "8" {
		return false
	}
	for _, c := range campos[0] {
		if c < '0' || c > '9' {
			return false
		}
	}
	for _, campo := range campos[1:] {
		if string(campo) == "?" {
			return true
		}
	}
	return false
}

// esConsultaCSI decide si una CSI pide respuesta a la terminal.
func esConsultaCSI(params, inter []byte, final byte) bool {
	var prefijo byte
	if len(params) > 0 && strings.IndexByte("<=>?", params[0]) >= 0 {
		prefijo = params[0]
		params = params[1:]
	}
	switch final {
	case 'c': // DA1/DA2/DA3 (CSI ? ... c seria la respuesta)
		return prefijo != '?'
	case 'n': // DSR y reportes afines, incluido CSI ? 996 n
		return true
	case 'p', 'w': // DECRQM y demas pedidos con $
		return string(inter) == "$"
	case 'q': // XTVERSION (CSI > q)
		return prefijo == '>' || string(inter) == "$"
	case 'u': // kitty keyboard: CSI ? u pregunta, > = < fijan
		return prefijo == '?'
	case 'm': // CSI ? ... m pregunta modifyOtherKeys
		return prefijo == '?'
	case 'x': // DECREQTPARM
		return prefijo == 0 || string(inter) == "$"
	case 't': // XTWINOPS: reportes, no manipulacion de ventana
		if string(inter) == "$" {
			return true
		}
		primero, _, _ := strings.Cut(string(params), ";")
		switch primero {
		case "11", "13", "14", "15", "16", "18", "19", "20", "21":
			return true
		}
	}
	return false
}

// input: teclas con secuencia por cliente, sin duplicar reenvios.
func (m *termManager) input(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Cliente string `json:"cliente"`
		Seq     int64  `json:"seq"`
		Data    string `json:"data"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "cuerpo invalido"})
		return
	}
	raw, err := base64.StdEncoding.DecodeString(body.Data)
	if err != nil {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "data no es base64"})
		return
	}
	if err := m.ensureLive(s, 0, 0); err != nil {
		writeTermJSON(w, http.StatusGone, map[string]string{"error": "sesion cerrada"})
		return
	}
	s.mu.Lock()
	s.lastClient = time.Now()
	s.lastActivity = time.Now()
	if len(body.Cliente) > 128 {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "cliente invalido"})
		return
	}
	if body.Cliente != "" && body.Seq > 0 {
		if body.Seq <= s.inputSeq[body.Cliente] {
			s.mu.Unlock()
			writeTermJSON(w, http.StatusOK, map[string]any{"ok": true, "duplicado": true})
			return
		}
		if _, ok := s.inputSeq[body.Cliente]; !ok && len(s.inputSeq) >= 64 {
			// Mapa acotado: clientes viejos se olvidan (un reenvio
			// muy viejo podria duplicar teclas, no agotar memoria).
			s.inputSeq = map[string]int64{}
		}
		s.inputSeq[body.Cliente] = body.Seq
	}
	link := s.link
	s.mu.Unlock()
	if link == nil || link.send('I', raw) != nil {
		writeTermJSON(w, http.StatusGone, map[string]string{"error": "sesion cerrada"})
		return
	}
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *termManager) resize(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil ||
		body.Cols < 10 || body.Cols > 500 || body.Rows < 3 || body.Rows > 300 {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "tamano invalido"})
		return
	}
	s.touch()
	m.resizeSession(s, body.Cols, body.Rows)
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *termManager) rename(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Nombre string `json:"nombre"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	nombre := strings.TrimSpace(body.Nombre)
	if nombre == "" || len(nombre) > 60 {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "nombre invalido"})
		return
	}
	nombre = m.nombreUnicoPara(nombre, s.id)
	s.mu.Lock()
	s.nombre = nombre
	s.dirty = true
	s.mu.Unlock()
	m.persist(s)
	writeTermJSON(w, http.StatusOK, s.info())
}

// reorder guarda el orden de las pestanas tal como lo manda el cliente.
func (m *termManager) reorder(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Orden []string `json:"orden"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 8192)).Decode(&body); err != nil {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "cuerpo invalido"})
		return
	}
	for i, id := range body.Orden {
		for _, s := range m.list() {
			if s.grupo != id && s.id != id {
				continue
			}
			s.mu.Lock()
			s.orden = i
			s.dirty = true
			s.mu.Unlock()
			m.persist(s)
		}
	}
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// restart: shell nueva en la misma pestana, conservando historial.
func (m *termManager) restart(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	s.mu.Lock()
	link, addr, token := s.link, s.helperAddr, s.helperToken
	s.link = nil
	s.mu.Unlock()
	if link != nil {
		_ = link.send('K', nil)
		link.close()
	} else if addr != "" && token != "" {
		if l, _, _, err := dialHelper(addr, token); err == nil {
			_ = l.send('K', nil)
			l.close()
		}
	}
	// La shell vieja puede soltar salida un instante; el aviso y la
	// base nueva dejan el offset continuo y sin mezcla.
	time.Sleep(150 * time.Millisecond)
	m.appendNotice(s, "shell nueva")
	s.mu.Lock()
	s.base = s.total
	s.estado = termViva
	s.dirty = true
	s.mu.Unlock()
	if err := m.spawnFn(s, body.Cols, body.Rows); err != nil {
		s.mu.Lock()
		s.estado = termRestaurada
		s.mu.Unlock()
		m.persist(s)
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.touch()
	m.persist(s)
	writeTermJSON(w, http.StatusOK, s.info())
}

// close mata la sesion y borra la pestana (cerrar pestana o matar
// desde la lista de sesiones).
func (m *termManager) close(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	m.killSession(s)
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// dividir parte la pestana de la sesion en dos paneles: con
// sesion_id mueve esa sesion existente (pestana simple) como panel
// 1 sin tocar su proceso; sin sesion_id crea la segunda sesion
// (mismo grupo y cwd); si ya estaba dividida, solo cambia la
// direccion. Devuelve la sesion del panel nuevo.
func (m *termManager) dividir(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Direccion string `json:"direccion"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
		SesionID  string `json:"sesion_id"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	if body.Direccion != "v" && body.Direccion != "h" {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "direccion invalida"})
		return
	}
	s.mu.Lock()
	efimera := s.efimera
	s.mu.Unlock()
	if efimera {
		writeTermJSON(w, http.StatusConflict,
			map[string]string{"error": "una consola de atajo es efimera y no se divide"})
		return
	}
	var hermano *termSession
	for _, o := range m.list() {
		if o.grupo == s.grupo && o.id != s.id {
			hermano = o
		}
	}
	if hermano != nil {
		if body.SesionID != "" && body.SesionID != hermano.id {
			writeTermJSON(w, http.StatusConflict, map[string]string{"error": "la pestana ya esta dividida"})
			return
		}
		for _, o := range []*termSession{s, hermano} {
			o.mu.Lock()
			o.division = body.Direccion
			o.dirty = true
			o.mu.Unlock()
			m.persist(o)
		}
		writeTermJSON(w, http.StatusOK, hermano.info())
		return
	}
	if body.SesionID != "" {
		otra := m.get(body.SesionID)
		if otra == nil {
			writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
			return
		}
		otra.mu.Lock()
		elegible := otra.id != s.id && otra.grupo == otra.id && otra.division == "" && !otra.efimera
		otra.mu.Unlock()
		if !elegible {
			writeTermJSON(w, http.StatusConflict, map[string]string{"error": "esa sesion no puede ser el segundo panel"})
			return
		}
		s.mu.Lock()
		orden := s.orden
		s.division = body.Direccion
		s.ratio = 0.5
		s.dirty = true
		s.mu.Unlock()
		otra.mu.Lock()
		otra.grupo = s.grupo
		otra.panel = 1
		otra.division = body.Direccion
		otra.ratio = 0.5
		otra.orden = orden
		otra.lastClient = time.Now()
		otra.dirty = true
		otra.mu.Unlock()
		m.persist(s)
		m.persist(otra)
		writeTermJSON(w, http.StatusOK, otra.info())
		return
	}
	m.mu.Lock()
	if len(m.all) >= termMaxSessions {
		m.mu.Unlock()
		writeTermJSON(w, http.StatusConflict, map[string]string{"error": "limite de sesiones alcanzado"})
		return
	}
	m.mu.Unlock()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	orden, cwd := s.orden, s.cwd
	s.mu.Unlock()
	// El panel nuevo es una sesion propia: nombre unico, no copia
	// el de la pestana dividida.
	nombre := m.nombreUnicoPara("", "")
	now := time.Now()
	nueva := &termSession{id: hex.EncodeToString(raw), grupo: s.grupo, panel: 1,
		division: body.Direccion, ratio: 0.5, nombre: nombre, orden: orden,
		estado: termViva, cwd: cwd, cols: body.Cols, rows: body.Rows,
		subs: map[chan termChunk]struct{}{}, done: make(chan struct{}),
		created: now, lastClient: now, lastActivity: now,
		inputSeq: map[string]int64{}, dirty: true}
	m.mu.Lock()
	m.all[nueva.id] = nueva
	m.mu.Unlock()
	if err := m.spawnFn(nueva, body.Cols, body.Rows); err != nil {
		m.mu.Lock()
		delete(m.all, nueva.id)
		m.mu.Unlock()
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.division = body.Direccion
	s.ratio = 0.5
	s.dirty = true
	s.mu.Unlock()
	m.persist(s)
	m.persist(nueva)
	writeTermJSON(w, http.StatusCreated, nueva.info())
}

// desdividir devuelve el panel como pestana propia arriba, justo
// despues de la pestana dividida, sin matar la sesion ni su
// proceso: el hermano queda como pestana simple. Cerrar permanente
// sigue siendo /cerrar (X de la pestana o lista de sesiones).
func (m *termManager) desdividir(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var hermano *termSession
	for _, o := range m.list() {
		if o.grupo == s.grupo && o.id != s.id {
			hermano = o
		}
	}
	if hermano == nil {
		writeTermJSON(w, http.StatusOK, s.info())
		return
	}
	// Orden nuevo de pestanas: las dos sesiones en el orden visual
	// de los paneles (panel 0 primero, sea cual sea el devuelto) en
	// el sitio de la dividida, y el resto detras, renumerando para
	// que no queden ordenes repetidos.
	primero, segundo := hermano, s
	if s.panel == 0 {
		primero, segundo = s, hermano
	}
	secuencia := []string{}
	vistos := map[string]bool{}
	for _, o := range m.list() {
		if o.grupo == s.grupo {
			if !vistos[primero.id] {
				secuencia = append(secuencia, primero.id, segundo.id)
				vistos[primero.id] = true
				vistos[segundo.id] = true
			}
			continue
		}
		if !vistos[o.grupo] {
			secuencia = append(secuencia, o.grupo)
			vistos[o.grupo] = true
		}
	}
	nuevoOrden := map[string]int{}
	for i, gid := range secuencia {
		nuevoOrden[gid] = i
	}
	for _, o := range m.list() {
		gid := o.grupo
		propia := o == s || o == hermano
		if propia {
			gid = o.id
		}
		o.mu.Lock()
		cambiado := o.orden != nuevoOrden[gid]
		o.orden = nuevoOrden[gid]
		if propia {
			o.grupo = o.id
			o.panel = 0
			o.division = ""
			o.ratio = 0.5
			cambiado = true
		}
		if o == s {
			o.lastClient = time.Now()
		}
		if cambiado {
			o.dirty = true
		}
		o.mu.Unlock()
		if cambiado {
			m.persist(o)
		}
	}
	writeTermJSON(w, http.StatusOK, s.info())
}

// division guarda la proporcion entre paneles (arrastre del divisor).
func (m *termManager) division(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	var body struct {
		Ratio float64 `json:"ratio"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body); err != nil ||
		body.Ratio < 0.15 || body.Ratio > 0.85 {
		writeTermJSON(w, http.StatusBadRequest, map[string]string{"error": "ratio invalido"})
		return
	}
	for _, o := range m.list() {
		if o.grupo != s.grupo {
			continue
		}
		o.mu.Lock()
		o.ratio = body.Ratio
		o.dirty = true
		o.mu.Unlock()
		m.persist(o)
	}
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
