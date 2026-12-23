package main

// Guardian de recursos: vigila disco, RAM y CPU sostenida con las
// muestras del Dashboard (sin muestreo extra). Si algo pasa su
// umbral, el aviso viaja en TODAS las salidas MCP (bloque de texto
// al final del resultado y campo "guardian") y se ve en el
// Dashboard. Cuando todo esta bien no dice nada: cero ruido.
// Umbrales en .env: GUARDIAN_DISK_PCT (defecto 85),
// GUARDIAN_DISK_CRITICAL_PCT (95), GUARDIAN_RAM_PCT (95) y
// GUARDIAN_CPU_PCT (95, sostenida ~1 min). 0 desactiva ese chequeo.

import (
	"fmt"
	"html"
	"strings"
	"time"
)

type guardianAlert struct {
	Nivel     string  `json:"nivel"` // aviso | critico
	Recurso   string  `json:"recurso"`
	UsoPct    float64 `json:"uso_pct"`
	UmbralPct float64 `json:"umbral_pct"`
	Mensaje   string  `json:"mensaje"`
}

const guardianCacheTTL = 15 * time.Second

func pctOf(used, total uint64) float64 {
	if total == 0 {
		return 0
	}
	return float64(used) / float64(total) * 100
}

func gbText(bytes uint64) string {
	return fmt.Sprintf("%.1f GB", float64(bytes)/1e9)
}

// evaluateGuardian es pura: config + historial de muestras -> avisos.
func evaluateGuardian(cfg config, history []metricsSample) []guardianAlert {
	if len(history) == 0 {
		return nil
	}
	last := history[len(history)-1]
	var out []guardianAlert
	// Disco: aviso al umbral, critico al umbral fuerte.
	if last.DiskTotal > 0 && (cfg.GuardianDiskPct > 0 || cfg.GuardianDiskCriticalPct > 0) {
		uso := pctOf(last.DiskUsed, last.DiskTotal)
		libre := last.DiskTotal - last.DiskUsed
		switch {
		case cfg.GuardianDiskCriticalPct > 0 && uso >= cfg.GuardianDiskCriticalPct:
			out = append(out, guardianAlert{
				Nivel: "critico", Recurso: "disco", UsoPct: round1(uso),
				UmbralPct: cfg.GuardianDiskCriticalPct,
				Mensaje: fmt.Sprintf("Disco al %.1f%% (critico, umbral %.0f%%, quedan %s libres): libera espacio ya antes de crear o descargar archivos.",
					uso, cfg.GuardianDiskCriticalPct, gbText(libre)),
			})
		case cfg.GuardianDiskPct > 0 && uso >= cfg.GuardianDiskPct:
			out = append(out, guardianAlert{
				Nivel: "aviso", Recurso: "disco", UsoPct: round1(uso),
				UmbralPct: cfg.GuardianDiskPct,
				Mensaje: fmt.Sprintf("Disco al %.1f%% (umbral %.0f%%, quedan %s libres): libera espacio (temporales, caches, descargas viejas) antes de que se llene.",
					uso, cfg.GuardianDiskPct, gbText(libre)),
			})
		}
	}
	// RAM: solo cerca del limite real, para no hacer ruido.
	if cfg.GuardianRAMPct > 0 && last.MemTotal > 0 {
		uso := pctOf(last.MemUsed, last.MemTotal)
		if uso >= cfg.GuardianRAMPct {
			nivel := "aviso"
			if uso >= 99 {
				nivel = "critico"
			}
			out = append(out, guardianAlert{
				Nivel: nivel, Recurso: "ram", UsoPct: round1(uso),
				UmbralPct: cfg.GuardianRAMPct,
				Mensaje: fmt.Sprintf("RAM al %.1f%% (umbral %.0f%%, quedan %s libres): detén procesos o baja el consumo antes de lanzar trabajo pesado.",
					uso, cfg.GuardianRAMPct, gbText(last.MemTotal-last.MemUsed)),
			})
		}
	}
	// CPU sostenida: promedio de las ultimas ~30 muestras (2 s cada
	// una, ~1 min) y al menos 15 muestras para no avisar por un pico.
	if cfg.GuardianCPUPct > 0 && len(history) >= 15 {
		n := len(history)
		if n > 30 {
			n = 30
		}
		sum := 0.0
		for _, s := range history[len(history)-n:] {
			sum += s.CPU
		}
		avg := sum / float64(n)
		if avg >= cfg.GuardianCPUPct {
			out = append(out, guardianAlert{
				Nivel: "aviso", Recurso: "cpu", UsoPct: round1(avg),
				UmbralPct: cfg.GuardianCPUPct,
				Mensaje: fmt.Sprintf("CPU sostenida al %.1f%% durante el ultimo minuto (umbral %.0f%%): revisa procesos en segundo plano antes de lanzar mas trabajo.",
					avg, cfg.GuardianCPUPct),
			})
		}
	}
	return out
}

// guardianAlerts con cache corta: las llamadas MCP seguidas no
// reevaluan ni penalizan; el muestreador ya corre cada 2 s.
func (a *app) guardianAlerts() []guardianAlert {
	if a.metrics == nil {
		return nil
	}
	a.guardianMu.Lock()
	if time.Since(a.guardianAt) < guardianCacheTTL && !a.guardianAt.IsZero() {
		out := a.guardianCache
		a.guardianMu.Unlock()
		return out
	}
	a.guardianMu.Unlock()
	alerts := evaluateGuardian(a.cfg, a.metrics.snapshot())
	a.guardianMu.Lock()
	a.guardianCache = alerts
	a.guardianAt = time.Now()
	a.guardianMu.Unlock()
	return alerts
}

// guardianText: aviso compacto para el agente, una linea por recurso.
func guardianText(alerts []guardianAlert) string {
	var b strings.Builder
	for _, al := range alerts {
		b.WriteString("[GUARDIAN " + strings.ToUpper(al.Nivel) + "] " + al.Mensaje + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

const iconAlert = `<svg viewBox="0 0 24 24"><path d="M12 3 2.5 20h19z"/><path d="M12 10v4M12 17.5v.5"/></svg>`

// guardianBannerHTML: aviso visible del Dashboard (el JS lo mantiene
// al dia con el polling; sin avisos va oculto y vacio).
func guardianBannerHTML(alerts []guardianAlert) string {
	if len(alerts) == 0 {
		return `<div id="guardian-alert" class="guardian-alert" role="alert" hidden></div>`
	}
	critico := false
	var msgs []string
	for _, al := range alerts {
		if al.Nivel == "critico" {
			critico = true
		}
		msgs = append(msgs, html.EscapeString(al.Mensaje))
	}
	class := "guardian-alert"
	if critico {
		class += " critico"
	}
	return `<div id="guardian-alert" class="` + class + `" role="alert">` + iconAlert +
		`<div><strong>Guardián</strong><span>` + strings.Join(msgs, "<br>") + `</span></div></div>`
}
