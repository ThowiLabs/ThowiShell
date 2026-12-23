package main

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func guardianCfg() config {
	return config{GuardianDiskPct: 85, GuardianDiskCriticalPct: 95,
		GuardianRAMPct: 95, GuardianCPUPct: 95}
}

func sampleConDisco(pct float64) metricsSample {
	return metricsSample{DiskUsed: uint64(pct * 1e9), DiskTotal: 100 * 1e9,
		MemUsed: 1e9, MemTotal: 16e9}
}

func TestGuardianDiscoUmbrales(t *testing.T) {
	cfg := guardianCfg()
	if a := evaluateGuardian(cfg, []metricsSample{sampleConDisco(54)}); len(a) != 0 {
		t.Fatalf("disco bien no debe avisar: %+v", a)
	}
	a := evaluateGuardian(cfg, []metricsSample{sampleConDisco(90)})
	if len(a) != 1 || a[0].Nivel != "aviso" || a[0].Recurso != "disco" ||
		!strings.Contains(a[0].Mensaje, "libera espacio") {
		t.Fatalf("aviso de disco: %+v", a)
	}
	a = evaluateGuardian(cfg, []metricsSample{sampleConDisco(97)})
	if len(a) != 1 || a[0].Nivel != "critico" {
		t.Fatalf("critico de disco: %+v", a)
	}
	// Umbral simulado bajo: con disco al 54% y umbral 50 avisa.
	cfg.GuardianDiskPct = 50
	if a := evaluateGuardian(cfg, []metricsSample{sampleConDisco(54)}); len(a) != 1 {
		t.Fatalf("umbral simulado debe avisar: %+v", a)
	}
	// 0 desactiva.
	cfg.GuardianDiskPct, cfg.GuardianDiskCriticalPct = 0, 0
	if a := evaluateGuardian(cfg, []metricsSample{sampleConDisco(99)}); len(a) != 0 {
		t.Fatalf("desactivado no avisa: %+v", a)
	}
}

func TestGuardianRAMYCPUSostenida(t *testing.T) {
	cfg := guardianCfg()
	s := sampleConDisco(10)
	s.MemUsed, s.MemTotal = 15.5e9, 16e9 // 96.9%
	a := evaluateGuardian(cfg, []metricsSample{s})
	if len(a) != 1 || a[0].Recurso != "ram" {
		t.Fatalf("ram: %+v", a)
	}
	// Pico corto de CPU no avisa; sostenida si.
	var hist []metricsSample
	for i := 0; i < 30; i++ {
		m := sampleConDisco(10)
		m.CPU = 10
		if i >= 25 {
			m.CPU = 100
		}
		hist = append(hist, m)
	}
	if a := evaluateGuardian(cfg, hist); len(a) != 0 {
		t.Fatalf("pico de cpu no debe avisar: %+v", a)
	}
	for i := range hist {
		hist[i].CPU = 97
	}
	a = evaluateGuardian(cfg, hist)
	if len(a) != 1 || a[0].Recurso != "cpu" {
		t.Fatalf("cpu sostenida: %+v", a)
	}
}

func TestGuardianEnSalidaMCP(t *testing.T) {
	a := &app{cfg: guardianCfg(), metrics: &metricsSampler{
		history: []metricsSample{sampleConDisco(90)}}}
	content, isErr := a.callTool("system_info", json.RawMessage(`{}`))
	if isErr {
		t.Fatal("system_info no debe fallar")
	}
	joined := ""
	for _, b := range content {
		if s, ok := b["text"].(string); ok {
			joined += s + "\n"
		}
	}
	if !strings.Contains(joined, "[GUARDIAN AVISO]") ||
		!strings.Contains(joined, "Disco al 90") {
		t.Fatalf("la salida MCP debe llevar el aviso: %s", joined)
	}
	// Sin avisos no se anade nada.
	a2 := &app{cfg: guardianCfg(), metrics: &metricsSampler{
		history: []metricsSample{sampleConDisco(10)}}}
	content, _ = a2.callTool("system_info", json.RawMessage(`{}`))
	for _, b := range content {
		if s, ok := b["text"].(string); ok && strings.Contains(s, "GUARDIAN") {
			t.Fatalf("sin avisos no debe haber ruido: %s", s)
		}
	}
}

func TestGuardianCache(t *testing.T) {
	a := &app{cfg: guardianCfg(), metrics: &metricsSampler{
		history: []metricsSample{sampleConDisco(90)}}}
	if len(a.guardianAlerts()) != 1 {
		t.Fatal("primer chequeo debe avisar")
	}
	a.metrics.history = []metricsSample{sampleConDisco(10)}
	if len(a.guardianAlerts()) != 1 {
		t.Fatal("dentro del TTL manda la cache")
	}
	a.guardianAt = time.Now().Add(-time.Minute)
	if len(a.guardianAlerts()) != 0 {
		t.Fatal("cache vencida debe reevaluar")
	}
}

func TestGuardianConfigEnv(t *testing.T) {
	t.Setenv("GUARDIAN_DISK_PCT", "50")
	t.Setenv("GUARDIAN_DISK_CRITICAL_PCT", "60")
	cfg, err := loadConfig([]string{"-env", "/no/existe/.env"})
	if err != nil || cfg.GuardianDiskPct != 50 || cfg.GuardianDiskCriticalPct != 60 ||
		cfg.GuardianRAMPct != 95 || cfg.GuardianCPUPct != 95 {
		t.Fatalf("config guardian: %+v %v", cfg, err)
	}
	t.Setenv("GUARDIAN_DISK_PCT", "101")
	if _, err := loadConfig([]string{"-env", "/no/existe/.env"}); err == nil {
		t.Fatal("umbral >100 debe fallar")
	}
	t.Setenv("GUARDIAN_DISK_PCT", "90")
	t.Setenv("GUARDIAN_DISK_CRITICAL_PCT", "80")
	if _, err := loadConfig([]string{"-env", "/no/existe/.env"}); err == nil {
		t.Fatal("critico menor que aviso debe fallar")
	}
}
