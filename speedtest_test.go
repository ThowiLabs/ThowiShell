package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

var speedCSRFRe = regexp.MustCompile(`data-csrf="([^"]+)"`)

func speedLogin(t *testing.T) (*http.Client, *httptest.Server, string, string) {
	t.Helper()
	speedResetGate() // el limite/cooldown es global: aislar tests
	_, srv := testApp(t)
	c := loginClient(t, srv)
	resp, err := c.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := speedCSRFRe.FindSubmatch(body)
	if m == nil {
		t.Fatal("dashboard sin data-csrf del speedtest")
	}
	return c, srv, string(m[1]), string(body)
}

func TestSpeedtestDashboardYEndpoints(t *testing.T) {
	c, srv, csrf, body := speedLogin(t)
	for _, want := range []string{`data-open-modal="speedtest-modal"`, "Speedtest",
		`class="st-go"`, "speedtest.js", "navegador y este servidor",
		`data-mode="enlace"`, `data-mode="internet"`,
		`title="Mi enlace"`, `aria-label="Mi enlace"`,
		`title="Internet"`, `aria-label="Internet"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("dashboard sin %q", want)
		}
	}
	// El selector de modo es solo iconos, sin texto visible.
	for _, no := range []string{">Mi enlace</button>", ">Internet</button>"} {
		if strings.Contains(body, no) {
			t.Fatalf("selector de modo con texto visible %q", no)
		}
	}
	post := func(path string, payload io.Reader, withCSRF bool) *http.Response {
		req, _ := http.NewRequest("POST", srv.URL+path, payload)
		if withCSRF {
			req.Header.Set("X-CSRF-TOKEN", csrf)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	// Sin CSRF no pasa.
	resp := post("/speedtest/ping", nil, false)
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("ping sin csrf: %d", resp.StatusCode)
	}
	resp = post("/speedtest/ping", nil, true)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"ok":true`) {
		t.Fatalf("ping: %d %s", resp.StatusCode, b)
	}
	// Descarga acotada por mb.
	resp = post("/speedtest/download?seg=2&mb=1", nil, true)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || len(b) != 1<<20 {
		t.Fatalf("descarga: %d bytes=%d", resp.StatusCode, len(b))
	}
	// Subida cuenta y descarta.
	resp = post("/speedtest/upload?seg=2&mb=1", strings.NewReader(strings.Repeat("x", 100000)), true)
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), `"bytes":100000`) {
		t.Fatalf("subida: %d %s", resp.StatusCode, b)
	}
	// Sin sesion no pasa.
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp2, err := noFollow.Post(srv.URL+"/speedtest/ping", "text/plain", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp2.Body.Close()
	if resp2.StatusCode != http.StatusSeeOther {
		t.Fatal("ping sin sesion no debe responder 200")
	}
}

func TestSpeedParamsTopes(t *testing.T) {
	r := httptest.NewRequest("POST", "/speedtest/download?seg=99&mb=9999", nil)
	dur, max := speedParams(r)
	if dur.Seconds() != 6 || max != speedMaxBytes {
		t.Fatalf("topes: %v %d", dur, max)
	}
	r = httptest.NewRequest("POST", "/speedtest/download?seg=3&mb=2", nil)
	dur, max = speedParams(r)
	if dur.Seconds() != 3 || max != 2<<20 {
		t.Fatalf("params: %v %d", dur, max)
	}
}

// Modo internet contra un Cloudflare falso: SSE con ping, descarga,
// subida y done; sin CSRF no pasa.
func TestSpeedtestInternetSSE(t *testing.T) {
	cf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("colo", "DFW")
		switch r.URL.Path {
		case "/__down":
			n := 0
			_, _ = fmt.Sscan(r.URL.Query().Get("bytes"), &n)
			if n > 1<<20 {
				n = 1 << 20
			}
			_, _ = w.Write(make([]byte, n))
		case "/__up":
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cf.Close()
	oldBase, oldPhase := speedCFBaseURL, speedInternetPhase
	speedCFBaseURL, speedInternetPhase = cf.URL, 300*time.Millisecond
	defer func() { speedCFBaseURL, speedInternetPhase = oldBase, oldPhase }()

	c, srv, csrf, _ := speedLogin(t)
	req, _ := http.NewRequest("POST", srv.URL+"/speedtest/internet", nil)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("internet sin csrf: %d", resp.StatusCode)
	}
	req, _ = http.NewRequest("POST", srv.URL+"/speedtest/internet", nil)
	req.Header.Set("X-CSRF-TOKEN", csrf)
	resp, err = c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("internet: %d %s", resp.StatusCode, b)
	}
	for _, want := range []string{`"phase":"ping"`, `"phase":"down"`,
		`"phase":"up"`, `"phase":"done"`, "Cloudflare · DFW"} {
		if !strings.Contains(string(b), want) {
			t.Fatalf("SSE sin %s: %s", want, b)
		}
	}
}

// La cifra en vivo arranca baja y sube: con una rafaga inicial de
// buffers no debe dar el pico de dividir entre una ventana corta.
func TestSpeedLiveMbpsSubeSinPico(t *testing.T) {
	// 2 MB ya acumulados a los 0.2 s: el calculo ingenuo daria
	// 80 Mbps; el conservador da ~10.7 y nunca supera el promedio
	// acumulado real.
	if got := speedLiveMbps(2_000_000, 0.2); got > 11 {
		t.Fatalf("pico inicial: %.1f Mbps", got)
	}
	// A ritmo constante de 15 Mbps la cifra crece hasta el real.
	prev := 0.0
	for _, el := range []float64{0.2, 0.5, 1, 1.5, 3, 5} {
		bytes := int64(15e6 * el / 8)
		got := speedLiveMbps(bytes, el)
		if got < prev || got > 15.01 {
			t.Fatalf("el=%.1f: %.2f Mbps (antes %.2f)", el, got, prev)
		}
		prev = got
	}
	if prev < 14.9 {
		t.Fatalf("no llego al valor real: %.2f", prev)
	}
	if got := speedMedian([]float64{300, 1000, 320}); got != 320 {
		t.Fatalf("mediana: %v", got)
	}
}
