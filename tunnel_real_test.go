package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Prueba real opt-in (crea tuneles publicos de verdad):
// THOWISHELL_TEST_TUNNELES_REALES=1 go test -run TestTunelesReales -v .
// Crea cloudflared, auto y providers[] contra un servidor local,
// exige HTTP 200 con el marcador en cada URL publica y limpia.
func TestTunelesReales(t *testing.T) {
	if os.Getenv("THOWISHELL_TEST_TUNNELES_REALES") != "1" {
		t.Skip("opt-in con THOWISHELL_TEST_TUNNELES_REALES=1")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "marcador-thowishell")
	}))
	defer srv.Close()
	var port int
	if _, err := fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port); err != nil {
		t.Fatal(err)
	}
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := newTunnelManager(st)
	defer m.closeAll()
	verifica := func(row tunnelRow) {
		t.Helper()
		if row.URL == "" {
			t.Fatalf("sin URL: %+v", row)
		}
		deadline := time.Now().Add(90 * time.Second)
		var lastErr error
		for time.Now().Before(deadline) {
			resp, err := http.Get(row.URL + "/")
			if err == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
				resp.Body.Close()
				if resp.StatusCode == http.StatusOK && strings.Contains(string(body), "marcador-thowishell") {
					t.Logf("%s OK 200 %s", row.Provider, row.URL)
					return
				}
				lastErr = fmt.Errorf("HTTP %d: %s", resp.StatusCode, body)
			} else {
				lastErr = err
			}
			time.Sleep(3 * time.Second)
		}
		t.Fatalf("URL de %s no dio 200: %s (%v)", row.Provider, row.URL, lastErr)
	}
	cf, err := m.createProvider("real-cloudflared", port, 1, providerCloudflared)
	if err != nil {
		t.Fatalf("cloudflared real: %v", err)
	}
	defer m.remove(cf.ID)
	if cf.Provider != providerCloudflared || !strings.Contains(cf.URL, ".trycloudflare.") {
		t.Fatalf("fila cloudflared inesperada: %+v", cf)
	}
	verifica(cf)

	auto, err := m.createProvider("real-auto", port, 1, providerAuto)
	if err != nil {
		t.Fatalf("auto real: %v", err)
	}
	defer m.remove(auto.ID)
	t.Logf("auto eligio %s", auto.Provider)
	verifica(auto)

	rows, err := m.createProviders("real-respaldo", port, 1, []string{"gradio", "cloudflared"})
	if err != nil {
		t.Fatalf("providers[] real: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("providers[] debe crear dos: %+v", rows)
	}
	for _, row := range rows {
		defer m.remove(row.ID)
		verifica(row)
	}
}
