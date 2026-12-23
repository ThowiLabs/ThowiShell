package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestReplayOffsets(t *testing.T) {
	s := &termSession{buffer: []byte("0123456789"), total: 100}
	data, start, total, truncado := s.replayLocked(-1)
	if string(data) != "0123456789" || start != 90 || total != 100 || truncado {
		t.Fatalf("replay completo: %q %d %d %v", data, start, total, truncado)
	}
	data, start, _, truncado = s.replayLocked(95)
	if string(data) != "56789" || start != 95 || truncado {
		t.Fatalf("replay desde offset: %q %d %v", data, start, truncado)
	}
	data, start, _, truncado = s.replayLocked(50)
	if string(data) != "0123456789" || start != 90 || !truncado {
		t.Fatalf("replay truncado: %q %d %v", data, start, truncado)
	}
	data, _, _, _ = s.replayLocked(100)
	if len(data) != 0 {
		t.Fatalf("replay al dia: %q", data)
	}
}

func termPost(t *testing.T, h http.HandlerFunc, path, id, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	if id != "" {
		req.SetPathValue("id", id)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec
}

func waitBuffer(t *testing.T, s *termSession, want string) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		got := string(s.buffer)
		s.mu.Unlock()
		if strings.Contains(got, want) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t.Fatalf("buffer sin %q: %q", want, string(s.buffer))
}

// La sesion sobrevive a la desconexion: misma shell, variable y cwd,
// y la entrada reenviada con la misma secuencia no se duplica.
func TestTerminalResumeYDedupe(t *testing.T) {
	m := newTermManager(t.TempDir(), "")
	rec := termPost(t, m.createOrResume, "/terminal/sesiones", "", `{"cols":80,"rows":24}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("crear: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		ID      string `json:"id"`
		Resumed bool   `json:"resumed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("crear json: %v %s", err, rec.Body)
	}
	s := m.get(created.ID)
	if s == nil {
		t.Fatal("sesion no registrada")
	}
	defer s.kill()

	send := func(seq int64, data string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"cliente": "prueba", "seq": seq,
			"data": base64.StdEncoding.EncodeToString([]byte(data)),
		})
		return termPost(t, m.input, "/terminal/sesiones/"+created.ID+"/entrada", created.ID, string(body))
	}
	if rec := send(1, "export MARCA=sobrevive; cd /tmp\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada: %d %s", rec.Code, rec.Body)
	}
	waitBuffer(t, s, "MARCA=sobrevive")

	// Reenvio duplicado del mismo seq: confirmado, no ejecutado.
	rec = send(1, "echo DUPLICADO\n")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "duplicado") {
		t.Fatalf("duplicado: %d %s", rec.Code, rec.Body)
	}
	// Reanudar con el mismo id: misma sesion.
	rec = termPost(t, m.createOrResume, "/terminal/sesiones", "",
		`{"id":"`+created.ID+`","cols":100,"rows":30}`)
	var resumed struct {
		ID      string `json:"id"`
		Resumed bool   `json:"resumed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resumed); err != nil ||
		!resumed.Resumed || resumed.ID != created.ID {
		t.Fatalf("reanudar: %v %s", err, rec.Body)
	}
	if rec := send(2, "echo \"valor=$MARCA dir=$PWD\"\n"); rec.Code != http.StatusOK {
		t.Fatalf("entrada 2: %d", rec.Code)
	}
	waitBuffer(t, s, "valor=sobrevive dir=/tmp")
	s.mu.Lock()
	buf := string(s.buffer)
	s.mu.Unlock()
	if strings.Contains(buf, "\r\nDUPLICADO") {
		t.Fatalf("la entrada duplicada se ejecuto: %q", buf)
	}
}

// Regresion: el cliente no debe adelantar el offset a h.total al
// recibir el hola, porque el replay llega despues y el manejador de
// data lo descartaria como duplicado: el prompt ya dibujado no se
// pintaba y solo se veia el cursor hasta dar Enter.
func TestTerminalJSNoDescartaReplay(t *testing.T) {
	if bytes.Contains(terminalJS, []byte("offset = h.total")) {
		t.Fatal("terminal.js adelanta el offset a h.total y descarta el replay")
	}
	if !bytes.Contains(terminalJS, []byte("offset = h.desde")) {
		t.Fatal("terminal.js no deja el offset en el inicio del replay")
	}
}
