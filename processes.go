package main

// Procesos en segundo plano: process_start arranca un comando que
// sigue corriendo tras la llamada MCP y tras desconexiones del
// cliente (servidor, entrenamiento, watcher...). La salida combinada
// stdout+stderr se guarda en un buffer en anillo con offsets
// absolutos, igual que la terminal: process_logs pide desde un
// offset y recibe solo lo nuevo, sin repetir.
//
// Persistencia: la fila vive en SQLite con la identidad del proceso
// (starttime + boot-id, TS-13). Si ThowiShell reinicia, solo se
// adopta si el pid sigue vivo Y su identidad coincide: un pid
// reutilizado (o pid<=1, o filas viejas sin identidad) nunca se
// adopta ni se mata. Sus logs anteriores se pierden (buffer en
// memoria). Los terminados se limpian a las 24 h, con
// process_remove, y como mucho se retienen procMaxRetained (TS-17).

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	procBufferBytes = 2 << 20 // logs: ultimos 2 MiB por proceso
	procMaxRunning  = 32      // procesos simultaneos maximo
	procMaxRetained = 64      // terminados retenidos maximo (los mas viejos salen)
	procLogChunk    = 64 << 10
	procKeepDone    = 24 * time.Hour
)

// redactSecrets sustituye valores de env_secrets/sudo_secret en
// salidas y logs: si el comando imprime su entorno (env, set,
// un error con la URL), el secreto no llega al contexto del
// agente ni al panel. Valores de menos de 4 caracteres no se
// redactan: destrozarian la salida (y no son secretos reales).
func redactSecrets(text string, values []string) string {
	for _, v := range sortedSecretValues(values) {
		text = strings.ReplaceAll(text, v, "***")
	}
	return text
}

func sortedSecretValues(values []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range values {
		if len(v) >= 4 && !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return len(out[i]) > len(out[j]) })
	return out
}

// streamRedactor redacta en streaming sin que un secreto partido
// entre dos lecturas se escape: retiene la cola que podria ser
// prefijo de un secreto hasta la siguiente escritura o flush.
type streamRedactor struct {
	values  []string
	pending string
}

func newStreamRedactor(values []string) *streamRedactor {
	return &streamRedactor{values: sortedSecretValues(values)}
}

func (r *streamRedactor) write(p []byte) []byte {
	if len(r.values) == 0 {
		return p
	}
	text := redactSecrets(r.pending+string(p), r.values)
	r.pending = ""
	// Cola que es prefijo propio de algun secreto: a esperar.
	maxHold := 0
	for _, v := range r.values {
		for n := 1; n < len(v) && n <= len(text); n++ {
			if strings.HasSuffix(text, v[:n]) && n > maxHold {
				maxHold = n
			}
		}
	}
	if maxHold > 0 {
		r.pending = text[len(text)-maxHold:]
		text = text[:len(text)-maxHold]
	}
	return []byte(text)
}

func (r *streamRedactor) flush() []byte {
	if r.pending == "" {
		return nil
	}
	out := redactSecrets(r.pending, r.values)
	r.pending = ""
	return []byte(out)
}

// logBuffer es un anillo real con offset absoluto: total cuenta
// todos los bytes desde el inicio y buf guarda solo la cola, sin
// recopiar 2 MiB en cada escritura (TS-17). Crece bajo demanda
// hasta max y luego sobrescribe circularmente.
type logBuffer struct {
	mu     sync.Mutex
	buf    []byte // capacidad <= max
	head   int    // indice del byte mas viejo
	length int    // bytes validos en el anillo
	total  int64
	max    int
}

func newLogBuffer(max int) *logBuffer { return &logBuffer{max: max} }

func (b *logBuffer) write(p []byte) {
	if len(p) == 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total += int64(len(p))
	if len(p) >= b.max {
		if cap(b.buf) < b.max {
			b.buf = make([]byte, b.max)
		}
		b.buf = b.buf[:b.max]
		copy(b.buf, p[len(p)-b.max:])
		b.head, b.length = 0, b.max
		return
	}
	if b.length+len(p) > cap(b.buf) {
		// Crecer (doble, hasta max) linealizando el contenido.
		newCap := cap(b.buf) * 2
		if newCap < b.length+len(p) {
			newCap = b.length + len(p)
		}
		if newCap > b.max {
			newCap = b.max
		}
		nb := make([]byte, newCap)
		for i := 0; i < b.length; i++ {
			nb[i] = b.buf[(b.head+i)%cap(b.buf)]
		}
		b.buf, b.head = nb, 0
	}
	for _, c := range p {
		if b.length < b.max {
			b.buf[(b.head+b.length)%cap(b.buf)] = c
			b.length++
		} else {
			b.buf[b.head] = c
			b.head = (b.head + 1) % cap(b.buf)
		}
	}
}

// read devuelve hasta limit bytes desde offset (absoluto). desde es
// el offset real de inicio (mayor que offset si el anillo ya tiro
// esa parte: truncado), hasta el offset siguiente a pedir.
func (b *logBuffer) read(offset int64, limit int) (data []byte, desde, hasta int64, truncado bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	start := b.total - int64(b.length)
	desde = offset
	if desde < start {
		desde = start
		truncado = offset < start
	}
	if desde > b.total {
		desde = b.total
	}
	n := b.total - desde
	if n > int64(limit) {
		n = int64(limit)
	}
	out := make([]byte, n)
	base := int(desde - start)
	for i := range out {
		out[i] = b.buf[(b.head+base+i)%cap(b.buf)]
	}
	return out, desde, desde + n, truncado
}

func (b *logBuffer) tail(limit int) (data []byte, desde, hasta int64, truncado bool) {
	b.mu.Lock()
	total := b.total
	b.mu.Unlock()
	offset := total - int64(limit)
	if offset < 0 {
		offset = 0
	}
	return b.read(offset, limit)
}

type bgProcess struct {
	ID         int64  `json:"id"`
	Name       string `json:"nombre"`
	Command    string `json:"comando"`
	Cwd        string `json:"cwd,omitempty"`
	PID        int    `json:"pid"`
	Status     string `json:"estado"` // corriendo | terminado
	ExitCode   *int   `json:"exit_code"`
	Started    int64  `json:"inicio"`
	Ended      int64  `json:"fin,omitempty"`
	Elevated   bool   `json:"elevado,omitempty"`
	Adopted    bool   `json:"adoptado,omitempty"`
	ShortcutID int64  `json:"shortcut_id,omitempty"`
	ProcStart  string `json:"-"` // identidad: starttime/creacion (TS-13)
	BootID     string `json:"-"`

	mu       sync.Mutex
	logs     *logBuffer
	done     chan struct{}
	killFn   func(force bool) error
	lastCPU  float64 // segundos de CPU acumulados en la ultima muestra
	lastCPUT time.Time
	cpuPct   float64
	ramBytes uint64
}

func (p *bgProcess) view() map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	m := map[string]any{
		"id": p.ID, "nombre": p.Name, "comando": p.Command, "pid": p.PID,
		"estado": p.Status, "inicio": time.Unix(p.Started, 0).Format(time.RFC3339),
	}
	if p.Cwd != "" {
		m["cwd"] = p.Cwd
	}
	end := time.Now().Unix()
	if p.Ended > 0 {
		end = p.Ended
		m["fin"] = time.Unix(p.Ended, 0).Format(time.RFC3339)
	}
	m["duracion_seg"] = end - p.Started
	if p.ExitCode != nil {
		m["exit_code"] = *p.ExitCode
	}
	if p.Elevated {
		m["elevado"] = true
	}
	if p.Adopted {
		m["adoptado"] = true
	}
	if p.ShortcutID > 0 {
		m["shortcut_id"] = p.ShortcutID
	}
	if p.Status == "corriendo" {
		if p.cpuPct > 0 {
			m["cpu_pct"] = round1(p.cpuPct)
		}
		if p.ramBytes > 0 {
			m["ram_mb"] = round1(float64(p.ramBytes) / 1e6)
		}
	}
	return m
}

func round1(f float64) float64 { return float64(int(f*10+0.5)) / 10 }

type procManager struct {
	app *app
	mu  sync.Mutex
	all map[int64]*bgProcess
	// reserved: huecos de arranque en curso (TS-17). Se reserva
	// bajo mu antes de arrancar y se libera al registrar/fallar,
	// para que arranques concurrentes no pasen el tope.
	reserved int
}

func newProcManager(a *app) *procManager {
	m := &procManager{app: a, all: map[int64]*bgProcess{}}
	m.loadPersisted()
	return m
}

// loadPersisted re-detecta procesos de una ejecucion anterior:
// solo se adopta si pid>1, sigue vivo y su identidad
// (starttime+boot-id) coincide con la persistida (TS-13). En
// cualquier otro caso queda terminado sin exit_code conocido y
// nunca se mata ese pid.
func (m *procManager) loadPersisted() {
	rows, err := m.app.store.db.Query(
		`SELECT id,name,command,cwd,pid,status,exit_code,started,ended,elevated,shortcut_id,proc_start,boot_id FROM processes ORDER BY id`)
	if err != nil {
		return
	}
	// Recoger primero y cerrar rows: con MaxOpenConns(1), un Exec
	// dentro del bucle (persist/delete) se bloquea esperando la
	// unica conexion que rows retiene.
	type fila struct {
		p        *bgProcess
		exit     sql.NullInt64
		elevated int
	}
	var filas []fila
	for rows.Next() {
		f := fila{p: &bgProcess{}}
		if err := rows.Scan(&f.p.ID, &f.p.Name, &f.p.Command, &f.p.Cwd, &f.p.PID, &f.p.Status,
			&f.exit, &f.p.Started, &f.p.Ended, &f.elevated, &f.p.ShortcutID, &f.p.ProcStart, &f.p.BootID); err != nil {
			continue
		}
		filas = append(filas, f)
	}
	rows.Close()
	now := time.Now()
	for _, f := range filas {
		p, exit, elevated := f.p, f.exit, f.elevated
		p.Elevated = elevated != 0
		p.logs = newLogBuffer(procBufferBytes)
		p.done = make(chan struct{})
		if exit.Valid {
			code := int(exit.Int64)
			p.ExitCode = &code
		}
		if p.Status == "corriendo" {
			if p.PID > 1 && procIdentityMatches(p.PID, p.ProcStart, p.BootID) {
				p.Adopted = true
				p.logs.write([]byte("[thowishell] proceso adoptado tras reinicio; los logs anteriores no se conservan\n"))
				pid, start, boot := p.PID, p.ProcStart, p.BootID
				p.killFn = func(force bool) error {
					if !pidAlive(pid) {
						return nil
					}
					if !procIdentityMatches(pid, start, boot) {
						return fmt.Errorf("pid %d ya no es el proceso adoptado (identidad distinta): no se mata", pid)
					}
					return killPIDTree(pid, force)
				}
				go m.watchAdopted(p)
			} else {
				p.Status = "terminado"
				p.Ended = now.Unix()
				code := -1
				p.ExitCode = &code
				close(p.done)
				m.persist(p)
			}
		} else {
			close(p.done)
		}
		if p.Status == "terminado" && p.Ended > 0 && now.Sub(time.Unix(p.Ended, 0)) > procKeepDone {
			_, _ = m.app.store.db.Exec(`DELETE FROM processes WHERE id=?`, p.ID)
			continue
		}
		m.all[p.ID] = p
	}
	m.pruneRetained()
}

// watchAdopted vigila un proceso adoptado: no somos su padre, asi que
// no hay Wait; se sondea el pid hasta que desaparece.
func (m *procManager) watchAdopted(p *bgProcess) {
	for {
		time.Sleep(2 * time.Second)
		if !procIdentityMatches(p.PID, p.ProcStart, p.BootID) {
			p.mu.Lock()
			if p.Status == "corriendo" {
				p.Status = "terminado"
				p.Ended = time.Now().Unix()
				code := -1
				p.ExitCode = &code
				close(p.done)
				m.persistLocked(p)
			}
			p.mu.Unlock()
			return
		}
	}
}

func (m *procManager) persist(p *bgProcess) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m.persistLocked(p)
}

func (m *procManager) persistLocked(p *bgProcess) {
	var exit any
	if p.ExitCode != nil {
		exit = *p.ExitCode
	}
	elevated := 0
	if p.Elevated {
		elevated = 1
	}
	_, _ = m.app.store.db.Exec(
		`INSERT INTO processes(id,name,command,cwd,pid,status,exit_code,started,ended,elevated,proc_start,boot_id)
		 VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		 ON CONFLICT(id) DO UPDATE SET pid=excluded.pid,status=excluded.status,
		   exit_code=excluded.exit_code,ended=excluded.ended,
		   proc_start=excluded.proc_start,boot_id=excluded.boot_id`,
		p.ID, p.Name, p.Command, p.Cwd, p.PID, p.Status, exit, p.Started, p.Ended, elevated, p.ProcStart, p.BootID)
}

func (m *procManager) runningCount() int {
	n := 0
	for _, p := range m.all {
		p.mu.Lock()
		if p.Status == "corriendo" {
			n++
		}
		p.mu.Unlock()
	}
	return n
}

// pruneRetained acota los terminados retenidos a procMaxRetained
// (TS-17): salen los mas viejos de memoria y BD. Los corriendo no
// se tocan. Se puede llamar con o sin m.mu tomado: lo toma dentro,
// asi que el llamador NO debe tenerlo.
func (m *procManager) pruneRetained() {
	m.mu.Lock()
	var done []*bgProcess
	for _, p := range m.all {
		p.mu.Lock()
		if p.Status == "terminado" {
			done = append(done, p)
		}
		p.mu.Unlock()
	}
	if len(done) <= procMaxRetained {
		m.mu.Unlock()
		return
	}
	sort.Slice(done, func(i, j int) bool {
		if done[i].Ended != done[j].Ended {
			return done[i].Ended < done[j].Ended
		}
		return done[i].ID < done[j].ID
	})
	var ids []int64
	for _, p := range done[:len(done)-procMaxRetained] {
		delete(m.all, p.ID)
		ids = append(ids, p.ID)
	}
	m.mu.Unlock()
	for _, id := range ids {
		_, _ = m.app.store.db.Exec(`DELETE FROM processes WHERE id=?`, id)
	}
}

func (m *procManager) get(id int64) *bgProcess {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.all[id]
}

// tagShortcut marca el proceso como ejecucion de un atajo para que
// shortcut_logs/stop encuentren su ultima corrida.
func (m *procManager) tagShortcut(p *bgProcess, shortcutID int64) {
	p.mu.Lock()
	p.ShortcutID = shortcutID
	p.mu.Unlock()
	_, _ = m.app.store.db.Exec(`UPDATE processes SET shortcut_id=? WHERE id=?`, shortcutID, p.ID)
}

func (m *procManager) list() []*bgProcess {
	m.mu.Lock()
	out := make([]*bgProcess, 0, len(m.all))
	for _, p := range m.all {
		out = append(out, p)
	}
	m.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	for _, p := range out {
		m.sampleUsage(p)
	}
	return out
}

// sampleUsage actualiza CPU% (delta entre muestras) y RAM del pid.
func (m *procManager) sampleUsage(p *bgProcess) {
	p.mu.Lock()
	running, pid := p.Status == "corriendo", p.PID
	p.mu.Unlock()
	if !running || pid <= 0 {
		return
	}
	cpuSecs, ram, ok := procUsage(pid)
	if !ok {
		return
	}
	now := time.Now()
	p.mu.Lock()
	if !p.lastCPUT.IsZero() && cpuSecs >= p.lastCPU {
		if dt := now.Sub(p.lastCPUT).Seconds(); dt > 0.2 {
			p.cpuPct = (cpuSecs - p.lastCPU) / dt * 100
		}
	}
	p.lastCPU, p.lastCPUT, p.ramBytes = cpuSecs, now, ram
	p.mu.Unlock()
}

// start arranca el proceso desacoplado. env ya trae env_secrets
// inyectados; sudoPass solo para elevado en Linux.
func (m *procManager) start(name, command, cwd string, env, envNames []string, elevated bool, sudoPass string, redact ...[]string) (*bgProcess, error) {
	// Reserva de hueco bajo el mismo lock que cuenta (TS-17): sin
	// esto, N arranques concurrentes veian hueco a la vez.
	m.mu.Lock()
	if m.runningCount()+m.reserved >= procMaxRunning {
		m.mu.Unlock()
		return nil, fmt.Errorf("limite de %d procesos simultaneos alcanzado", procMaxRunning)
	}
	m.reserved++
	m.mu.Unlock()
	release := func() {
		m.mu.Lock()
		m.reserved--
		m.mu.Unlock()
	}
	defer release()
	if name == "" {
		name = command
		if len(name) > 60 {
			name = name[:60]
		}
	}
	spec := resolveShell(m.app.cfg.Shell)
	proc, err := startBackground(spec, command, cwd, env, envNames, elevated, sudoPass)
	if err != nil {
		return nil, err
	}
	procStart, bootID := procIdentity(proc.pid)
	p := &bgProcess{
		Name: name, Command: command, Cwd: cwd, PID: proc.pid,
		Status: "corriendo", Started: time.Now().Unix(), Elevated: elevated,
		ProcStart: procStart, BootID: bootID,
		logs: newLogBuffer(procBufferBytes), done: make(chan struct{}),
		killFn: proc.kill,
	}
	res, err := m.app.store.db.Exec(
		`INSERT INTO processes(name,command,cwd,pid,status,started,elevated,proc_start,boot_id) VALUES(?,?,?,?,?,?,?,?,?)`,
		p.Name, p.Command, p.Cwd, p.PID, p.Status, p.Started, boolInt(elevated), p.ProcStart, p.BootID)
	if err != nil {
		_ = proc.kill(true)
		return nil, err
	}
	p.ID, _ = res.LastInsertId()
	m.mu.Lock()
	m.all[p.ID] = p
	m.mu.Unlock()
	readingDone := make(chan struct{})
	if proc.output != nil {
		var redactValues []string
		if len(redact) > 0 {
			redactValues = redact[0]
		}
		if sudoPass != "" {
			redactValues = append(redactValues, sudoPass)
		}
		redactor := newStreamRedactor(redactValues)
		go func() {
			defer close(readingDone)
			buf := make([]byte, 8192)
			for {
				n, rerr := proc.output.Read(buf)
				if n > 0 {
					if out := redactor.write(buf[:n]); len(out) > 0 {
						p.logs.write(out)
					}
				}
				if rerr != nil {
					if out := redactor.flush(); len(out) > 0 {
						p.logs.write(out)
					}
					return
				}
			}
		}()
	} else {
		close(readingDone)
	}
	go func() {
		code := proc.wait()
		// Espera a que el lector drene la salida final del pipe
		// (tope por si un nieto heredo stdout y lo mantiene abierto).
		select {
		case <-readingDone:
		case <-time.After(2 * time.Second):
		}
		if proc.cleanup != nil {
			proc.cleanup()
		}
		p.mu.Lock()
		p.Status = "terminado"
		p.Ended = time.Now().Unix()
		p.ExitCode = &code
		close(p.done)
		m.persistLocked(p)
		p.mu.Unlock()
		m.pruneRetained()
	}()
	return p, nil
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

// stop termina el arbol: suave primero (SIGTERM / taskkill sin /F),
// espera hasta 5 s y fuerza si sigue vivo. force=true mata ya.
func (m *procManager) stop(id int64, force bool) (map[string]any, error) {
	p := m.get(id)
	if p == nil {
		return nil, fmt.Errorf("proceso %d no existe", id)
	}
	p.mu.Lock()
	running, killFn := p.Status == "corriendo", p.killFn
	p.mu.Unlock()
	if !running {
		return p.view(), nil
	}
	if killFn == nil {
		return nil, fmt.Errorf("proceso %d sin forma de detenerlo", id)
	}
	if err := killFn(force); err != nil && force {
		return nil, err
	}
	if !force {
		select {
		case <-p.done:
		case <-time.After(5 * time.Second):
			_ = killFn(true)
			select {
			case <-p.done:
			case <-time.After(3 * time.Second):
			}
		}
	} else {
		select {
		case <-p.done:
		case <-time.After(3 * time.Second):
		}
	}
	return p.view(), nil
}

func (m *procManager) remove(id int64) error {
	p := m.get(id)
	if p == nil {
		return fmt.Errorf("proceso %d no existe", id)
	}
	p.mu.Lock()
	running := p.Status == "corriendo"
	p.mu.Unlock()
	if running {
		return fmt.Errorf("proceso %d sigue corriendo: detenlo antes de eliminarlo", id)
	}
	m.mu.Lock()
	delete(m.all, id)
	m.mu.Unlock()
	_, err := m.app.store.db.Exec(`DELETE FROM processes WHERE id=?`, id)
	return err
}

// cleanupDone borra terminados viejos (lo llama el bucle de limpieza)
// y aplica el tope de retenidos.
func (m *procManager) cleanupDone() {
	defer m.pruneRetained()
	cutoff := time.Now().Add(-procKeepDone).Unix()
	m.mu.Lock()
	for id, p := range m.all {
		p.mu.Lock()
		old := p.Status == "terminado" && p.Ended > 0 && p.Ended < cutoff
		p.mu.Unlock()
		if old {
			delete(m.all, id)
			_, _ = m.app.store.db.Exec(`DELETE FROM processes WHERE id=?`, id)
		}
	}
	m.mu.Unlock()
}

// bgHandle es un proceso ya arrancado, venga de la shell normal o de
// la via elevada de cada sistema.
type bgHandle struct {
	pid     int
	output  io.Reader // salida combinada; nil si va a archivos (UAC)
	wait    func() int
	kill    func(force bool) error
	cleanup func()
}

// startBackground construye el comando segun elevado/sistema y lo
// arranca desacoplado del cliente (grupo propio, sin stdin salvo la
// contrasena de sudo, salida a un pipe que lee el manager).
func startBackground(spec shellSpec, command, cwd string, env, envNames []string, elevated bool, sudoPass string) (*bgHandle, error) {
	if elevated {
		if err := validateSudoPass(sudoPass); err != nil {
			return nil, err
		}
		return platformElevatedStart(spec, command, cwd, env, envNames, sudoPass)
	}
	return startCmdBackground(exec.Command(spec.Path, spec.oneShotArgs(command)...), cwd, env, "")
}

// startCmdBackground arranca cmd con salida combinada a un pipe.
// stdinData (contrasena de sudo) se escribe y se cierra al arrancar.
func startCmdBackground(cmd *exec.Cmd, cwd string, env []string, stdinData string) (*bgHandle, error) {
	setProcessGroup(cmd)
	cmd.Env = env
	if cwd != "" {
		cmd.Dir = cwd
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = w, w
	var stdinW *os.File
	if stdinData != "" {
		var stdinR *os.File
		stdinR, stdinW, err = os.Pipe()
		if err != nil {
			r.Close()
			w.Close()
			return nil, err
		}
		cmd.Stdin = stdinR
		defer stdinR.Close()
	}
	if err := cmd.Start(); err != nil {
		r.Close()
		w.Close()
		if stdinW != nil {
			stdinW.Close()
		}
		return nil, err
	}
	w.Close()
	wantStart, wantBoot := procIdentity(cmd.Process.Pid)
	if stdinW != nil {
		go func() {
			_, _ = io.WriteString(stdinW, stdinData)
			stdinW.Close()
		}()
	}
	return &bgHandle{
		pid:    cmd.Process.Pid,
		output: r,
		wait: func() int {
			err := cmd.Wait()
			if err == nil {
				return 0
			}
			if ee, ok := err.(*exec.ExitError); ok {
				return ee.ExitCode()
			}
			return -1
		},
		kill: func(force bool) error {
			pid := cmd.Process.Pid
			if pid <= 1 {
				return fmt.Errorf("pid invalido: %d", pid)
			}
			// Si el hijo ya murio y el pid se reutilizo, no matar
			// al nuevo ocupante: la identidad capturada al arrancar
			// debe seguir coincidiendo (si se pudo capturar).
			if !pidAlive(pid) {
				return nil
			}
			if wantStart != "" && !procIdentityMatches(pid, wantStart, wantBoot) {
				return fmt.Errorf("pid %d ya no es el proceso arrancado: no se mata", pid)
			}
			return killPIDTree(pid, force)
		},
	}, nil
}

// --- Herramientas MCP ---

// procEnv inyecta env_secrets y devuelve tambien los valores,
// solo para redactarlos de la salida/logs (nunca se devuelven).
func (a *app) procEnv(envSecrets []string) ([]string, []string, error) {
	env := baseEnv(false)
	var values []string
	for _, name := range envSecrets {
		value, err := a.secretValue(name)
		if err != nil {
			return nil, nil, err
		}
		values = append(values, value)
		env = mergeEnv(env, []string{name + "=" + value})
	}
	return env, values, nil
}

func (a *app) toolProcessStart(raw json.RawMessage) (string, bool) {
	var args struct {
		Command    string   `json:"command"`
		Cwd        string   `json:"cwd"`
		Name       string   `json:"name"`
		EnvSecrets []string `json:"env_secrets"`
		Elevated   bool     `json:"elevated"`
		SudoSecret string   `json:"sudo_secret"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Command) == "" {
		return "command es obligatorio", true
	}
	env, secretValues, err := a.procEnv(args.EnvSecrets)
	if err != nil {
		return err.Error(), true
	}
	sudoPass := ""
	if args.SudoSecret != "" {
		if !args.Elevated {
			return "sudo_secret solo tiene sentido con elevated:true", true
		}
		value, err := a.secretValue(args.SudoSecret)
		if err != nil {
			return err.Error(), true
		}
		sudoPass = value
	}
	p, err := a.procs.start(args.Name, args.Command, args.Cwd, env, args.EnvSecrets, args.Elevated, sudoPass, secretValues)
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(p.view())
	return string(out), false
}

func (a *app) toolProcessList() (string, bool) {
	views := []map[string]any{}
	for _, p := range a.procs.list() {
		views = append(views, p.view())
	}
	out, _ := json.Marshal(views)
	return string(out), false
}

func (a *app) toolProcessLogs(raw json.RawMessage) (string, bool) {
	var args struct {
		ID     int64  `json:"id"`
		Offset *int64 `json:"offset"`
		Tail   int    `json:"tail"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	p := a.procs.get(args.ID)
	if p == nil {
		return fmt.Sprintf("proceso %d no existe", args.ID), true
	}
	var data []byte
	var desde, hasta int64
	var truncado bool
	if args.Offset != nil {
		data, desde, hasta, truncado = p.logs.read(*args.Offset, procLogChunk)
	} else {
		tail := args.Tail
		if tail <= 0 || tail > procLogChunk {
			tail = procLogChunk
		}
		data, desde, hasta, truncado = p.logs.tail(tail)
	}
	p.mu.Lock()
	status := p.Status
	p.mu.Unlock()
	out, _ := json.Marshal(map[string]any{
		"id": p.ID, "estado": status, "desde": desde, "hasta": hasta,
		"truncado": truncado, "salida": string(data),
	})
	return string(out), false
}

func (a *app) toolProcessStop(raw json.RawMessage) (string, bool) {
	var args struct {
		ID    int64 `json:"id"`
		Force bool  `json:"force"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	view, err := a.procs.stop(args.ID, args.Force)
	if err != nil {
		return err.Error(), true
	}
	out, _ := json.Marshal(view)
	return string(out), false
}

func (a *app) toolProcessRemove(raw json.RawMessage) (string, bool) {
	var args struct {
		ID int64 `json:"id"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
		return "id es obligatorio", true
	}
	if err := a.procs.remove(args.ID); err != nil {
		return err.Error(), true
	}
	return fmt.Sprintf("proceso %d eliminado", args.ID), false
}

// --- Panel: seccion Procesos ---

const (
	iconProcess = `<svg viewBox="0 0 24 24"><rect x="4" y="4" width="16" height="16" rx="3"/><path d="M9 9h6v6H9zM9 1v3M15 1v3M9 20v3M15 20v3M1 9h3M1 15h3M20 9h3M20 15h3"/></svg>`
	iconLogs    = `<svg viewBox="0 0 24 24"><path d="M5 3h14v18H5z"/><path d="M9 8h6M9 12h6M9 16h4"/></svg>`
	iconGauge   = `<svg viewBox="0 0 24 24"><path d="M4 14a8 8 0 1 1 16 0"/><path d="M12 14l4-4"/><path d="M3 18h18"/></svg>`
)

func procStatusBadge(p *bgProcess) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.Status == "corriendo" {
		return `<span class="badge ok">corriendo</span>`
	}
	code := -1
	if p.ExitCode != nil {
		code = *p.ExitCode
	}
	return `<span class="badge">terminado · exit ` + strconv.Itoa(code) + `</span>`
}

func (a *app) processesPage(w http.ResponseWriter, r *http.Request) {
	a.renderProcesses(w, r, "")
}

func (a *app) renderProcesses(w http.ResponseWriter, r *http.Request, errMsg string) {
	procs := a.procs.list()
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Procesos") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Procesos</h1>` +
		`<button class="btn" type="button" data-open-modal="modal-process">` + iconPlus + `Iniciar proceso</button></div>`)
	if errMsg != "" {
		b.WriteString(`<div class="err">` + html.EscapeString(errMsg) + `</div>`)
	}
	open := ""
	if errMsg != "" {
		open = ` data-modal-open`
	}
	b.WriteString(`<div class="backdrop" id="modal-process"` + open + ` role="dialog" aria-modal="true" aria-label="Iniciar proceso"><div class="dialog">` +
		`<div class="dialog-head"><h3>Iniciar proceso</h3>` +
		`<button class="icon-btn" type="button" data-close-modal aria-label="Cerrar">` + iconX + `</button></div>` +
		`<form method="post" action="/processes">` +
		`<input type="hidden" name="_csrf" value="` + a.csrfToken(r) + `">` +
		`<label>Comando</label><input name="command" placeholder="python3 servidor.py" required>` +
		`<label>Nombre (opcional)</label><input name="name">` +
		`<label>Directorio (opcional)</label><input name="cwd">` +
		`<label style="display:flex;gap:8px;align-items:center"><input type="checkbox" name="elevated" value="1" style="width:17px;height:17px;margin:0">Permisos elevados</label>` +
		`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cancelar</button>` +
		`<button class="btn" type="submit">` + iconPlus + `Iniciar</button></div></form></div></div>`)
	if len(procs) == 0 {
		b.WriteString(`<div class="card muted">Sin procesos todavia.</div>`)
	} else {
		b.WriteString(`<div class="card"><table><tr><th>Nombre</th><th>Estado</th><th>PID</th><th>Inicio</th><th>CPU / RAM</th><th></th></tr>`)
		for _, p := range procs {
			view := p.view()
			usage := "—"
			if cpu, ok := view["cpu_pct"]; ok {
				usage = fmt.Sprintf("%.1f%%", cpu)
			}
			if ram, ok := view["ram_mb"]; ok {
				usage += fmt.Sprintf(" · %.1f MB", ram)
			}
			b.WriteString(`<tr><td><strong>` + html.EscapeString(p.Name) + `</strong>` +
				`<div class="muted"><code>` + html.EscapeString(p.Command) + `</code></div></td>` +
				`<td>` + procStatusBadge(p) + `</td>` +
				`<td>` + strconv.Itoa(p.PID) + `</td>` +
				`<td>` + time.Unix(p.Started, 0).Format("2006-01-02 15:04") + `</td>` +
				`<td>` + usage + `</td><td style="text-align:right;white-space:nowrap">` +
				`<button class="btn ghost" type="button" title="Ver logs" aria-label="Ver logs" data-proc-logs="` +
				strconv.FormatInt(p.ID, 10) + `">` + iconLogs + `</button> `)
			p.mu.Lock()
			running := p.Status == "corriendo"
			p.mu.Unlock()
			if running {
				b.WriteString(confirmButton("/processes/"+strconv.FormatInt(p.ID, 10)+"/stop",
					"Detener proceso", "Se detendra el proceso «"+p.Name+"» y su arbol de procesos.",
					"Detener", iconStop, "danger"))
			} else {
				b.WriteString(confirmButton("/processes/"+strconv.FormatInt(p.ID, 10)+"/remove",
					"Eliminar proceso", "Se eliminara el registro del proceso «"+p.Name+"» y sus logs.",
					"Eliminar", iconTrash, "danger"))
			}
			b.WriteString(`</td></tr>`)
		}
		b.WriteString(`</table></div>`)
	}
	b.WriteString(modalHTML("modal-logs", "Logs", false,
		`<pre id="proc-logs" style="max-height:55vh;white-space:pre-wrap;word-break:break-word"></pre>`+
			`<div class="dialog-actions"><button class="btn text" type="button" data-close-modal>Cerrar</button></div>`))
	b.WriteString(`<script src="` + assetURL("processes.js") + `"></script>`)
	b.WriteString(`</main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}

func (a *app) createProcessHandler(w http.ResponseWriter, r *http.Request) {
	command := strings.TrimSpace(r.FormValue("command"))
	if command == "" {
		a.renderProcesses(w, r, "El comando es obligatorio.")
		return
	}
	_, err := a.procs.start(strings.TrimSpace(r.FormValue("name")), command,
		strings.TrimSpace(r.FormValue("cwd")), baseEnv(false), nil,
		r.FormValue("elevated") == "1", "")
	if err != nil {
		a.renderProcesses(w, r, err.Error())
		return
	}
	http.Redirect(w, r, "/processes", http.StatusSeeOther)
}

func (a *app) stopProcessHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_, _ = a.procs.stop(id, false)
	http.Redirect(w, r, "/processes", http.StatusSeeOther)
}

func (a *app) removeProcessHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	_ = a.procs.remove(id)
	http.Redirect(w, r, "/processes", http.StatusSeeOther)
}

func (a *app) processLogsHandler(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	p := a.procs.get(id)
	if p == nil {
		http.Error(w, "proceso no existe", http.StatusNotFound)
		return
	}
	var data []byte
	var desde, hasta int64
	var truncado bool
	if raw := r.URL.Query().Get("offset"); raw != "" {
		offset, _ := strconv.ParseInt(raw, 10, 64)
		data, desde, hasta, truncado = p.logs.read(offset, procLogChunk)
	} else {
		data, desde, hasta, truncado = p.logs.tail(procLogChunk)
	}
	p.mu.Lock()
	status := p.Status
	p.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": p.ID, "estado": status, "desde": desde, "hasta": hasta,
		"truncado": truncado, "salida": string(data),
	})
}
