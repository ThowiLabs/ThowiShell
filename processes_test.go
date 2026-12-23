package main

import (
	"encoding/json"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func procTestApp(t *testing.T) *app {
	t.Helper()
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := &app{cfg: config{Shell: ""}, store: st}
	a.procs = newProcManager(a)
	return a
}

func shellCommand() (string, string) {
	if runtime.GOOS == "windows" {
		return "Write-Output uno; Start-Sleep -Milliseconds 300; Write-Output dos",
			"Start-Sleep -Seconds 30"
	}
	return "echo uno; sleep 0.3; echo dos", "sleep 30"
}

func TestProcessStartLogsStop(t *testing.T) {
	a := procTestApp(t)
	cmd, _ := shellCommand()
	out, isErr := a.toolProcessStart(json.RawMessage(`{"command":` + quoteJSON(cmd) + `,"name":"prueba"}`))
	if isErr {
		t.Fatalf("process_start: %s", out)
	}
	var started map[string]any
	if err := json.Unmarshal([]byte(out), &started); err != nil {
		t.Fatal(err)
	}
	id := int64(started["id"].(float64))
	if started["estado"] != "corriendo" || started["pid"].(float64) <= 0 {
		t.Fatalf("arranque raro: %s", out)
	}
	// Espera a que termine y lee logs por offset sin duplicar.
	deadline := time.Now().Add(10 * time.Second)
	var salida strings.Builder
	var offset int64
	for time.Now().Before(deadline) {
		raw, _ := a.toolProcessLogs(json.RawMessage(`{"id":` + itoa(id) + `,"offset":` + itoa(offset) + `}`))
		var page struct {
			Estado string `json:"estado"`
			Hasta  int64  `json:"hasta"`
			Salida string `json:"salida"`
		}
		if err := json.Unmarshal([]byte(raw), &page); err != nil {
			t.Fatal(err)
		}
		salida.WriteString(page.Salida)
		offset = page.Hasta
		if page.Estado == "terminado" && strings.Contains(salida.String(), "dos") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !strings.Contains(salida.String(), "uno") || !strings.Contains(salida.String(), "dos") {
		t.Fatalf("logs incompletos: %q", salida.String())
	}
	if strings.Count(salida.String(), "uno") != 1 {
		t.Fatalf("logs duplicados: %q", salida.String())
	}
	list, _ := a.toolProcessList()
	if !strings.Contains(list, `"estado":"terminado"`) || !strings.Contains(list, `"exit_code":0`) {
		t.Fatalf("process_list sin terminado/exit 0: %s", list)
	}
	if _, isErr := a.toolProcessRemove(json.RawMessage(`{"id":` + itoa(id) + `}`)); isErr {
		t.Fatal("process_remove fallo")
	}
}

func TestProcessStop(t *testing.T) {
	a := procTestApp(t)
	_, long := shellCommand()
	out, isErr := a.toolProcessStart(json.RawMessage(`{"command":` + quoteJSON(long) + `}`))
	if isErr {
		t.Fatalf("process_start: %s", out)
	}
	var started map[string]any
	_ = json.Unmarshal([]byte(out), &started)
	id := int64(started["id"].(float64))
	out, isErr = a.toolProcessStop(json.RawMessage(`{"id":` + itoa(id) + `}`))
	if isErr {
		t.Fatalf("process_stop: %s", out)
	}
	if !strings.Contains(out, `"estado":"terminado"`) {
		t.Fatalf("no termino: %s", out)
	}
}

func TestLogBufferOffsets(t *testing.T) {
	b := newLogBuffer(10)
	b.write([]byte("0123456789ABCDEF"))
	data, desde, hasta, truncado := b.read(0, 100)
	if string(data) != "6789ABCDEF" || desde != 6 || hasta != 16 || !truncado {
		t.Fatalf("anillo: %q desde=%d hasta=%d truncado=%v", data, desde, hasta, truncado)
	}
	data, desde, hasta, truncado = b.read(16, 100)
	if len(data) != 0 || desde != 16 || hasta != 16 || truncado {
		t.Fatalf("offset final: %q %d %d %v", data, desde, hasta, truncado)
	}
	data, desde, _, _ = b.tail(4)
	if string(data) != "CDEF" || desde != 12 {
		t.Fatalf("tail: %q desde=%d", data, desde)
	}
}

func TestMetricsSampler(t *testing.T) {
	s := &metricsSampler{}
	s.sample()
	time.Sleep(50 * time.Millisecond)
	s.sample()
	h := s.snapshot()
	if len(h) != 2 {
		t.Fatalf("historial=%d", len(h))
	}
	if runtime.GOOS == "linux" && h[1].MemTotal == 0 {
		t.Fatal("RAM total en cero en Linux")
	}
}

func quoteJSON(s string) string {
	raw, _ := json.Marshal(s)
	return string(raw)
}

func itoa(n int64) string {
	raw, _ := json.Marshal(n)
	return string(raw)
}
