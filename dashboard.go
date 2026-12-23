package main

// Metricas en vivo del panel: un muestreador en el servidor toma una
// muestra cada 2 s (CPU %, RAM, disco, carga, uptime y GPU si
// nvidia-smi responde) y guarda las ultimas 60 en memoria. La pagina
// /metrics las pide por polling ligero y dibuja mini graficas canvas
// propias, sin librerias externas.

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
	Name      string  `json:"nombre"`
	UtilPct   float64 `json:"uso_pct"`
	MemUsedMB float64 `json:"vram_usada_mb"`
	MemTotMB  float64 `json:"vram_total_mb"`
}

type metricsSample struct {
	Time      int64      `json:"t"`
	CPU       float64    `json:"cpu_pct"`
	MemUsed   uint64     `json:"ram_usada"`
	MemTotal  uint64     `json:"ram_total"`
	DiskUsed  uint64     `json:"disco_usado"`
	DiskTotal uint64     `json:"disco_total"`
	Load1     float64    `json:"carga1"`
	UptimeSec int64      `json:"uptime_seg"`
	GPU       *gpuMetric `json:"gpu,omitempty"`
}

type metricsSampler struct {
	mu      sync.Mutex
	history []metricsSample
	// CPU: tiempos acumulados de la muestra anterior.
	lastBusy, lastTotal uint64
	hasLast             bool
	// GPU: nvidia-smi es caro, se cachea 10 s.
	gpuCache  *gpuMetric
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
	s.mu.Lock()
	defer s.mu.Unlock()
	cpu := 0.0
	if s.hasLast && raw.cpuTotal > s.lastTotal {
		busy := raw.cpuBusy - s.lastBusy
		total := raw.cpuTotal - s.lastTotal
		if total > 0 {
			cpu = float64(busy) / float64(total) * 100
		}
	}
	s.lastBusy, s.lastTotal, s.hasLast = raw.cpuBusy, raw.cpuTotal, true
	if time.Since(s.gpuCached) > 10*time.Second {
		s.gpuCache = probeGPUMetric()
		s.gpuCached = time.Now()
	}
	s.history = append(s.history, metricsSample{
		Time: time.Now().Unix(), CPU: round1(cpu),
		MemUsed: raw.memUsed, MemTotal: raw.memTotal,
		DiskUsed: raw.diskUsed, DiskTotal: raw.diskTotal,
		Load1: raw.load1, UptimeSec: raw.uptimeSec, GPU: s.gpuCache,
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

// probeGPUMetric: uso y VRAM via nvidia-smi si responde; nil si no.
func probeGPUMetric() *gpuMetric {
	path := findGPUCommand("nvidia-smi")
	if path == "" {
		return nil
	}
	out, err := runShort(path, 3*time.Second,
		"--query-gpu=name,utilization.gpu,memory.used,memory.total",
		"--format=csv,noheader,nounits")
	if err != nil || out == "" {
		return nil
	}
	parts := strings.Split(firstLine(out), ",")
	if len(parts) < 4 {
		return nil
	}
	util, _ := strconv.ParseFloat(strings.TrimSpace(parts[1]), 64)
	used, _ := strconv.ParseFloat(strings.TrimSpace(parts[2]), 64)
	total, _ := strconv.ParseFloat(strings.TrimSpace(parts[3]), 64)
	return &gpuMetric{Name: strings.TrimSpace(parts[0]), UtilPct: util, MemUsedMB: used, MemTotMB: total}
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
	lines := []string{fmt.Sprintf("cpu_uso_pct: %.1f", m.CPU)}
	if m.MemTotal > 0 {
		lines = append(lines, fmt.Sprintf("ram_uso_pct: %.1f", float64(m.MemUsed)/float64(m.MemTotal)*100))
	}
	if m.DiskTotal > 0 {
		lines = append(lines, fmt.Sprintf("disco_uso_pct: %.1f", float64(m.DiskUsed)/float64(m.DiskTotal)*100))
	}
	if m.Load1 > 0 {
		lines = append(lines, fmt.Sprintf("carga1: %.2f", m.Load1))
	}
	if m.GPU != nil {
		lines = append(lines, fmt.Sprintf("gpu: %s uso %.0f%% vram %.0f/%.0f MB",
			m.GPU.Name, m.GPU.UtilPct, m.GPU.MemUsedMB, m.GPU.MemTotMB))
	}
	return lines
}

func (a *app) metricsJSON(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"cpu_nucleos": runtime.NumCPU(),
		"muestras":    a.metrics.snapshot(),
	})
}

func (a *app) metricsPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	var b strings.Builder
	b.WriteString(a.pageHead(r, "Metricas") + a.nav(r) + `<main>` +
		`<div class="page-head"><h1>Metricas</h1><span class="muted" id="m-uptime"></span></div>` +
		`<div class="metrics-grid">`)
	card := func(id, label string) {
		b.WriteString(`<div class="card metric"><div class="metric-head"><span>` + label + `</span>` +
			`<strong id="m-` + id + `">—</strong></div>` +
			`<canvas id="g-` + id + `" width="520" height="110" aria-label="Historial de ` + html.EscapeString(label) + `"></canvas>` +
			`<div class="muted" id="d-` + id + `"></div></div>`)
	}
	card("cpu", "CPU")
	card("ram", "RAM")
	card("disco", "Disco")
	b.WriteString(`<div class="card metric" id="card-gpu" hidden><div class="metric-head"><span id="m-gpu-name">GPU</span>` +
		`<strong id="m-gpu">—</strong></div>` +
		`<canvas id="g-gpu" width="520" height="110" aria-label="Historial de GPU"></canvas>` +
		`<div class="muted" id="d-gpu"></div></div>`)
	b.WriteString(`</div><script src="` + assetURL("metrics.js") + `"></script></main></body></html>`)
	_, _ = w.Write([]byte(b.String()))
}
