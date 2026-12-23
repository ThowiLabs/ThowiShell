package main

// Dashboard (inicio tras login): un muestreador en el servidor toma
// una muestra cada 2 s (CPU % sobre nucleos efectivos cgroup, RAM
// con limite cgroup si hay, disco, red, carga, uptime y todas las
// GPU que nvidia-smi liste) y guarda las ultimas 60 en memoria. La pagina
// pide /dashboard.json por polling ligero, dibuja mini graficas
// canvas propias y actualiza las tarjetas de totales (tokens,
// tuneles, procesos y clientes conectados), sin librerias externas.

import (
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	metricsEvery   = 2 * time.Second
	metricsHistory = 60
)

type gpuMetric struct {
	Index     int     `json:"indice"`
	Name      string  `json:"nombre"`
	UtilPct   float64 `json:"uso_pct"`
	MemUsedMB float64 `json:"vram_usada_mb"`
	MemTotMB  float64 `json:"vram_total_mb"`
}

type metricsSample struct {
	Time       int64       `json:"t"`
	CPU        float64     `json:"cpu_pct"`
	Cores      float64     `json:"cpu_nucleos"`
	MemUsed    uint64      `json:"ram_usada"`
	MemTotal   uint64      `json:"ram_total"`
	DiskUsed   uint64      `json:"disco_usado"`
	DiskTotal  uint64      `json:"disco_total"`
	Load1      float64     `json:"carga1"`
	UptimeSec  int64       `json:"uptime_seg"`
	NetRxBps   float64     `json:"red_bajada_bps"`
	NetTxBps   float64     `json:"red_subida_bps"`
	NetRxTotal uint64      `json:"red_bajada_total"`
	NetTxTotal uint64      `json:"red_subida_total"`
	GPU        *gpuMetric  `json:"gpu,omitempty"` // primera, compatibilidad
	GPUs       []gpuMetric `json:"gpus"`
}

type metricsSampler struct {
	mu      sync.Mutex
	history []metricsSample
	// CPU/red: acumulados de la muestra anterior y su instante.
	lastBusy, lastTotal  uint64
	lastUsageUsec        uint64
	lastNetRx, lastNetTx uint64
	lastAt               time.Time
	hasLast              bool
	// GPU: nvidia-smi es caro, se cachea 10 s.
	gpuCache  []gpuMetric
	gpuCached time.Time
}

func newMetricsSampler() *metricsSampler {
	s := &metricsSampler{}
	s.sample()
	go func() {
		for range time.Tick(metricsEvery) {
			s.sample()
		}
	}()
	return s
}

func (s *metricsSampler) sample() {
	raw := platformMetrics()
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	cores := raw.cpuCores
	if cores <= 0 {
		cores = float64(runtime.NumCPU())
	}
	cpu := 0.0
	elapsed := now.Sub(s.lastAt).Seconds()
	if s.hasLast && elapsed > 0 {
		switch {
		case raw.hasCPUUsage && raw.cpuUsageUsec >= s.lastUsageUsec:
			// Contenedor: uso del cgroup sobre nucleos efectivos.
			cpu = float64(raw.cpuUsageUsec-s.lastUsageUsec) / (elapsed * 1e6) / cores * 100
		case raw.cpuTotal > s.lastTotal:
			cpu = float64(raw.cpuBusy-s.lastBusy) / float64(raw.cpuTotal-s.lastTotal) * 100
			if cores < float64(runtime.NumCPU()) {
				// Sin cpu.stat: escalar el % del host al limite.
				cpu *= float64(runtime.NumCPU()) / cores
			}
		}
	}
	if cpu > 100 {
		cpu = 100
	}
	var rxBps, txBps float64
	if s.hasLast && elapsed > 0 {
		if raw.netRx >= s.lastNetRx {
			rxBps = float64(raw.netRx-s.lastNetRx) / elapsed
		}
		if raw.netTx >= s.lastNetTx {
			txBps = float64(raw.netTx-s.lastNetTx) / elapsed
		}
	}
	s.lastBusy, s.lastTotal = raw.cpuBusy, raw.cpuTotal
	s.lastUsageUsec = raw.cpuUsageUsec
	s.lastNetRx, s.lastNetTx = raw.netRx, raw.netTx
	s.lastAt, s.hasLast = now, true
	if time.Since(s.gpuCached) > 10*time.Second {
		s.gpuCache = probeGPUMetrics()
		s.gpuCached = now
	}
	if s.gpuCache == nil {
		s.gpuCache = []gpuMetric{}
	}
	var first *gpuMetric
	if len(s.gpuCache) > 0 {
		first = &s.gpuCache[0]
	}
	s.history = append(s.history, metricsSample{
		Time: now.Unix(), CPU: round1(cpu), Cores: cores,
		MemUsed: raw.memUsed, MemTotal: raw.memTotal,
		DiskUsed: raw.diskUsed, DiskTotal: raw.diskTotal,
		Load1: raw.load1, UptimeSec: raw.uptimeSec,
		NetRxBps: round1(rxBps), NetTxBps: round1(txBps),
		NetRxTotal: raw.netRx, NetTxTotal: raw.netTx,
		GPU: first, GPUs: s.gpuCache,
	})
	if len(s.history) > metricsHistory {
		s.history = append([]metricsSample{}, s.history[len(s.history)-metricsHistory:]...)
	}
}

func (s *metricsSampler) snapshot() []metricsSample {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]metricsSample, len(s.history))
	copy(out, s.history)
	return out
}

func (s *metricsSampler) latest() (metricsSample, bool) {
	h := s.snapshot()
	if len(h) == 0 {
		return metricsSample{}, false
	}
	return h[len(h)-1], true
}

// parseGPUMetrics: todas las filas de nvidia-smi
// --query-gpu=index,name,utilization.gpu,memory.used,memory.total.
func parseGPUMetrics(out string) []gpuMetric {
	var gpus []gpuMetric
	for _, line := range strings.Split(out, "\n") {
		parts := strings.Split(line, ",")
		if len(parts) < 5 {
			continue
		}
		idx, err := strconv.Atoi(strings.TrimSpace(parts[0]))
		if err != nil {
			continue
		}
		util, _ := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
		used, _ := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
		total, _ := strconv.ParseFloat(strings.TrimSpace(parts[4]), 64)
		gpus = append(gpus, gpuMetric{Index: idx, Name: strings.TrimSpace(parts[1]),
			UtilPct: util, MemUsedMB: used, MemTotMB: total})
	}
	return gpus
}

// probeGPUMetrics: uso y VRAM de TODAS las GPU via nvidia-smi.
func probeGPUMetrics() []gpuMetric {
	path := findGPUCommand("nvidia-smi")
	if path == "" {
		return nil
	}
	out, err := runShort(path, 3*time.Second,
		"--query-gpu=index,name,utilization.gpu,memory.used,memory.total",
		"--format=csv,noheader,nounits")
	if err != nil || out == "" {
		return nil
	}
	return parseGPUMetrics(out)
}

// metricsLines para system_info: % actuales sin romper el formato.
func (a *app) metricsLines() []string {
	if a.metrics == nil {
		return nil
	}
	m, ok := a.metrics.latest()
	if !ok {
		return nil
	}
	lines := []string{fmt.Sprintf("cpu_uso_pct: %.1f", m.CPU),
		fmt.Sprintf("cpu_nucleos: %g", m.Cores)}
	if m.MemTotal > 0 {
		lines = append(lines, fmt.Sprintf("ram_uso_pct: %.1f", float64(m.MemUsed)/float64(m.MemTotal)*100))
	}
	if m.DiskTotal > 0 {
		lines = append(lines, fmt.Sprintf("disco_uso_pct: %.1f", float64(m.DiskUsed)/float64(m.DiskTotal)*100))
	}
	if m.Load1 > 0 {
		lines = append(lines, fmt.Sprintf("carga1: %.2f", m.Load1))
	}
	lines = append(lines, fmt.Sprintf("red_bajada_bps: %.0f", m.NetRxBps),
		fmt.Sprintf("red_subida_bps: %.0f", m.NetTxBps))
	for _, g := range m.GPUs {
		lines = append(lines, fmt.Sprintf("gpu%d: %s uso %.0f%% vram %.0f/%.0f MB",
			g.Index, g.Name, g.UtilPct, g.MemUsedMB, g.MemTotMB))
	}
	return lines
}

// dashboardTotals: conteos reales de la BD y del gestor de tuneles.
// Clientes conectados = credenciales MCP usadas en la ultima hora:
// tokens del panel (por token) y clientes OAuth (agrupados por
// client_id, ultimo uso registrado en validBearer). Autorizados =
// tokens del panel + clientes OAuth con algun token vigente.
type dashboardTotals struct {
	Tokens              int `json:"tokens"`
	TokensActivos       int `json:"tokens_activos"`
	Tuneles             int `json:"tuneles"`
	TunelesActivos      int `json:"tuneles_activos"`
	Procesos            int `json:"procesos"`
	ProcesosCorriendo   int `json:"procesos_corriendo"`
	Clientes            int `json:"clientes"`
	ClientesAutorizados int `json:"clientes_autorizados"`
}

func (a *app) dashboardTotals() dashboardTotals {
	var t dashboardTotals
	now := time.Now().Unix()
	cut := now - 3600
	count := func(q string, args ...any) int {
		var n int
		_ = a.store.db.QueryRow(q, args...).Scan(&n)
		return n
	}
	t.Tokens = count(`SELECT COUNT(*) FROM mcp_tokens`)
	t.TokensActivos = count(`SELECT COUNT(*) FROM mcp_tokens WHERE last_used>=?`, cut)
	for _, tun := range a.tm().list() {
		t.Tuneles++
		if tun.Status == "activo" {
			t.TunelesActivos++
		}
	}
	t.Procesos = count(`SELECT COUNT(*) FROM processes`)
	t.ProcesosCorriendo = count(`SELECT COUNT(*) FROM processes WHERE status='corriendo'`)
	oauthActivos := count(`SELECT COUNT(DISTINCT client_id) FROM oauth_tokens WHERE kind='access' AND last_used>=?`, cut)
	oauthVigentes := count(`SELECT COUNT(DISTINCT client_id) FROM oauth_tokens WHERE expires>?`, now)
	t.Clientes = t.TokensActivos + oauthActivos
	t.ClientesAutorizados = t.Tokens + oauthVigentes
	return t
}

func (a *app) dashboardJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	var muestras []metricsSample
	if a.metrics != nil {
		muestras = a.metrics.snapshot()
	}
	cores := float64(runtime.NumCPU())
	if len(muestras) > 0 && muestras[len(muestras)-1].Cores > 0 {
		cores = muestras[len(muestras)-1].Cores
	}
	guardian := a.guardianAlerts()
	if guardian == nil {
		guardian = []guardianAlert{}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"cpu_nucleos":      cores,
		"cpu_nucleos_host": runtime.NumCPU(),
		"muestras":         muestras,
		"totales":          a.dashboardTotals(),
		"guardian":         guardian,
	})
}

func (a *app) dashboardPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Dashboard") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Dashboard</h1><span class="muted" id="m-uptime"></span></div>` +
		guardianBannerHTML(a.guardianAlerts()) +
		`<div class="metrics-grid">`)
	card := func(id, label string) {
		b.WriteString(`<div class="card metric"><div class="metric-head"><span>` + label + `</span>` +
			`<strong id="m-` + id + `">—</strong></div>` +
			`<canvas id="g-` + id + `" width="520" height="110" aria-label="Historial de ` + html.EscapeString(label) + `"></canvas>`)
		if id == "red" {
			// Speedtest experimental: boton junto a la tarjeta Red.
			b.WriteString(`<div class="metric-foot"><div class="muted" id="d-red"></div>` +
				`<button class="btn ghost small" type="button" data-open-modal="speedtest-modal">Speedtest</button></div></div>`)
		} else {
			b.WriteString(`<div class="muted" id="d-` + id + `"></div></div>`)
		}
	}
	card("cpu", "CPU")
	card("ram", "RAM")
	card("disco", "Disco")
	card("red", "Red")
	// Una tarjeta por GPU: dashboard.js las crea segun /dashboard.json.
	b.WriteString(`<div id="gpu-cards" style="display:contents"></div></div>`)
	// Tarjetas de totales: clic lleva a su seccion; dashboard.js las
	// actualiza con el mismo polling.
	b.WriteString(`<div class="totals-grid">`)
	total := func(href, icon, id, label string) {
		b.WriteString(`<a class="card total" href="` + href + `"><span class="total-icon">` + icon +
			`</span><span class="total-body"><span class="total-label">` + label +
			`</span><strong id="t-` + id + `">—</strong><span class="muted" id="s-` + id + `"></span></span></a>`)
	}
	total("/tokens", iconKey, "tokens", "Tokens")
	total("/tunnels", iconGlobe, "tuneles", "Tuneles")
	total("/processes", iconProcess, "procesos", "Procesos")
	total("/connections", iconConn, "clientes", "Clientes conectados")
	b.WriteString(`</div>` + a.speedtestModalHTML(r) +
		`<script src="` + assetURL("dashboard.js") + `"></script>` +
		`<script src="` + assetURL("speedtest.js") + `"></script></main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}
