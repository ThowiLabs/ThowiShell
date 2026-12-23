package main

// Terminal resiliente: la sesion PTY vive en el servidor y sobrevive a
// desconexiones del cliente. Protocolo (SSE + POST, pasa por proxies y
// tuneles que cortan conexiones largas):
//
//	POST /terminal/sesiones                 {id?,cols,rows} crea o reanuda
//	GET  /terminal/sesiones/{id}/flujo?desde=N  SSE: evento hola, luego
//	     datos con id: <offset final> y ping cada 10 s
//	POST /terminal/sesiones/{id}/entrada    {cliente,seq,data} con dedupe
//	POST /terminal/sesiones/{id}/tamano     {cols,rows}
//	POST /terminal/sesiones/{id}/cerrar
//
// La salida lleva offset absoluto de bytes: el servidor guarda el ultimo
// MiB en un buffer y al reconectar manda solo desde el offset pedido,
// sin duplicar ni perder lo generado mientras el cliente estaba caido.
// La entrada lleva secuencia por cliente: un reenvio ya recibido se
// confirma sin escribirlo dos veces en el PTY. Sin cliente conectado ni
// actividad durante 60 min la sesion expira y el shell se cierra.

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	_ "embed"
)

//go:embed assets/terminal.js
var terminalJS []byte

const (
	termBufferBytes = 1 << 20 // replay: ultimo 1 MiB de salida
	termIdleTimeout = 60 * time.Minute
	termMaxSessions = 8
	termPingEvery   = 10 * time.Second
)

type termSession struct {
	id   string
	cmd  *exec.Cmd
	ptmx *os.File
	done chan struct{}

	mu         sync.Mutex
	buffer     []byte // ultimos termBufferBytes bytes de salida
	total      int64  // bytes de salida desde el inicio (offset absoluto)
	subs       map[chan termChunk]struct{}
	closed     bool
	lastClient time.Time // ultimo cliente conectado o activo
	// Dedupe de entrada: ultimo seq aceptado de cada cliente.
	inputSeq map[string]int64
}

type termChunk struct {
	end  int64 // offset absoluto tras este trozo
	data []byte
}

type termManager struct {
	shell string
	cwd   string
	mu    sync.Mutex
	all   map[string]*termSession
	// Ajustables en pruebas.
	idleTimeout time.Duration
	bufferBytes int
}

func newTermManager(cwd string) *termManager {
	shell := "/bin/bash"
	if _, err := os.Stat(shell); err != nil {
		shell = "/bin/sh"
	}
	m := &termManager{shell: shell, cwd: cwd, all: map[string]*termSession{},
		idleTimeout: termIdleTimeout, bufferBytes: termBufferBytes}
	go m.reap()
	return m
}

// reap cierra sesiones sin cliente ni actividad pasado el timeout. Una
// sesion con el flujo conectado nunca expira, aunque no teclee.
func (m *termManager) reap() {
	for range time.Tick(30 * time.Second) {
		now := time.Now()
		m.mu.Lock()
		var idle []*termSession
		for id, s := range m.all {
			s.mu.Lock()
			if len(s.subs) == 0 && now.Sub(s.lastClient) > m.idleTimeout {
				idle = append(idle, s)
				delete(m.all, id)
			}
			s.mu.Unlock()
		}
		m.mu.Unlock()
		for _, s := range idle {
			s.kill()
		}
	}
}

func (s *termSession) kill() {
	if s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
	}
	_ = s.ptmx.Close()
}

func (m *termManager) get(id string) *termSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.all[id]
}

func (m *termManager) create(cols, rows int) (*termSession, error) {
	m.mu.Lock()
	if len(m.all) >= termMaxSessions {
		m.mu.Unlock()
		return nil, fmt.Errorf("limite de sesiones alcanzado")
	}
	m.mu.Unlock()
	ptmx, slave, err := openPTY()
	if err != nil {
		return nil, err
	}
	if cols <= 0 {
		cols = 100
	}
	if rows <= 0 {
		rows = 30
	}
	_ = setWinsize(ptmx, cols, rows)
	args := []string{}
	if base := filepath.Base(m.shell); base == "bash" || base == "zsh" || base == "sh" {
		args = append(args, "-l")
	}
	cmd := exec.Command(m.shell, args...)
	cmd.Dir = m.cwd
	cmd.Env = termEnv(m.shell)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = sysprocAttr()
	if err := cmd.Start(); err != nil {
		ptmx.Close()
		slave.Close()
		return nil, err
	}
	slave.Close()
	raw := make([]byte, 16)
	if _, err := rand.Read(raw); err != nil {
		ptmx.Close()
		_ = cmd.Process.Kill()
		return nil, err
	}
	s := &termSession{id: hex.EncodeToString(raw), cmd: cmd, ptmx: ptmx,
		done: make(chan struct{}), subs: map[chan termChunk]struct{}{},
		lastClient: time.Now(), inputSeq: map[string]int64{}}
	m.mu.Lock()
	m.all[s.id] = s
	m.mu.Unlock()
	go m.pump(s)
	return s, nil
}

// termEnv: lista blanca, nunca hereda secretos del proceso.
func termEnv(shell string) []string {
	env := []string{"TERM=xterm-256color", "COLORTERM=truecolor", "SHELL=" + shell}
	for _, key := range []string{"PATH", "HOME", "USER", "LOGNAME", "LANG", "LC_ALL", "TZ"} {
		if v := os.Getenv(key); v != "" {
			env = append(env, key+"="+v)
		}
	}
	if os.Getenv("PATH") == "" {
		env = append(env, "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	}
	return env
}

func (m *termManager) pump(s *termSession) {
	buf := make([]byte, 8192)
	for {
		n, err := s.ptmx.Read(buf)
		if n > 0 {
			chunk := make([]byte, n)
			copy(chunk, buf[:n])
			s.mu.Lock()
			s.total += int64(n)
			s.buffer = append(s.buffer, chunk...)
			if len(s.buffer) > m.bufferBytes {
				s.buffer = append([]byte{}, s.buffer[len(s.buffer)-m.bufferBytes:]...)
			}
			c := termChunk{end: s.total, data: chunk}
			for ch := range s.subs {
				select {
				case ch <- c:
				default: // suscriptor lento: se corta, reconecta con offset
					delete(s.subs, ch)
					close(ch)
				}
			}
			s.mu.Unlock()
		}
		if err != nil {
			break
		}
	}
	_ = s.cmd.Wait()
	s.mu.Lock()
	s.closed = true
	for ch := range s.subs {
		delete(s.subs, ch)
		close(ch)
	}
	s.mu.Unlock()
	close(s.done)
	m.mu.Lock()
	delete(m.all, s.id)
	m.mu.Unlock()
}

func (s *termSession) touch() {
	s.mu.Lock()
	s.lastClient = time.Now()
	s.mu.Unlock()
}

func writeTermJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// createOrResume: reanuda la sesion del cliente si sigue viva (misma
// shell, cwd y programas); si no, crea una nueva.
func (m *termManager) createOrResume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID   string `json:"id"`
		Cols int    `json:"cols"`
		Rows int    `json:"rows"`
	}
	_ = json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&body)
	if body.ID != "" {
		if s := m.get(body.ID); s != nil {
			s.touch()
			if body.Cols > 0 && body.Rows > 0 {
				_ = setWinsize(s.ptmx, body.Cols, body.Rows)
			}
			writeTermJSON(w, http.StatusOK, map[string]any{"id": s.id, "resumed": true})
			return
		}
	}
	s, err := m.create(body.Cols, body.Rows)
	if err != nil {
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeTermJSON(w, http.StatusCreated, map[string]any{"id": s.id, "resumed": false})
}

// stream: SSE con replay desde offset, datos en vivo con id=offset y
// ping periodico para detectar conexiones muertas y atravesar proxies.
func (m *termManager) stream(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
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
	closed := s.closed
	if !closed {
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
		s.lastClient = time.Now() // el timeout corre desde la desconexion
		s.mu.Unlock()
	}()
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeTermJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming no soportado"})
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	send := func(format string, args ...any) bool {
		// Deadline corto: una conexion muerta se detecta al escribir,
		// no se queda colgada minutos en redes malas.
		_ = rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
		if _, err := fmt.Fprintf(w, format, args...); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	hola, _ := json.Marshal(map[string]any{
		"desde": start, "total": total, "truncado": truncado, "cerrada": closed,
	})
	if !send("event: hola\ndata: %s\n\n", hola) {
		return
	}
	if len(replay) > 0 {
		if !send("id: %d\nevent: data\ndata: %s\n\n", total, base64.StdEncoding.EncodeToString(replay)) {
			return
		}
	}
	if closed {
		send("event: end\ndata: {}\n\n")
		return
	}
	ping := time.NewTicker(termPingEvery)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if !send(": ping\n\nevent: ping\ndata: {}\n\n") {
				return
			}
		case c, ok := <-ch:
			if !ok {
				// Shell terminada o suscriptor cortado por lento. Si la
				// sesion sigue viva, el cliente reconecta con offset.
				select {
				case <-s.done:
					send("event: end\ndata: {}\n\n")
				default:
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

// input: teclas con secuencia por cliente. Un reenvio con seq ya
// aceptado se confirma sin duplicar en el PTY.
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
	s.mu.Lock()
	s.lastClient = time.Now()
	if body.Cliente != "" && body.Seq > 0 {
		if body.Seq <= s.inputSeq[body.Cliente] {
			s.mu.Unlock()
			writeTermJSON(w, http.StatusOK, map[string]any{"ok": true, "duplicado": true})
			return
		}
		s.inputSeq[body.Cliente] = body.Seq
	}
	closed := s.closed
	s.mu.Unlock()
	if closed {
		writeTermJSON(w, http.StatusGone, map[string]string{"error": "sesion cerrada"})
		return
	}
	if _, err := s.ptmx.Write(raw); err != nil {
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
	_ = setWinsize(s.ptmx, body.Cols, body.Rows)
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (m *termManager) close(w http.ResponseWriter, r *http.Request) {
	s := m.get(r.PathValue("id"))
	if s == nil {
		writeTermJSON(w, http.StatusNotFound, map[string]string{"error": "sesion no encontrada"})
		return
	}
	m.mu.Lock()
	delete(m.all, s.id)
	m.mu.Unlock()
	s.kill()
	writeTermJSON(w, http.StatusOK, map[string]bool{"ok": true})
}
