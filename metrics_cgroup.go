package main

// Limites reales de contenedor (cgroup v1/v2) y parseos puros de
// metricas. Sin build tags: los parseos se prueban en cualquier SO y
// solo metrics_linux.go los alimenta con rutas reales de /sys/fs/cgroup.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// parseCPUMax lee el formato de cpu.max (v2): "max 100000" sin limite
// o "400000 100000" = 4 nucleos. Devuelve nucleos efectivos.
func parseCPUMax(s string) (float64, bool) {
	f := strings.Fields(s)
	if len(f) < 2 || f[0] == "max" {
		return 0, false
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return 0, false
	}
	return quota / period, true
}

// parseCPUSet cuenta CPUs de cpuset.cpus[.effective]: "0-3,8,10-11".
func parseCPUSet(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	n := 0
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if lo, hi, ok := strings.Cut(part, "-"); ok {
			a, err1 := strconv.Atoi(lo)
			b, err2 := strconv.Atoi(hi)
			if err1 != nil || err2 != nil || b < a {
				return 0, false
			}
			n += b - a + 1
		} else {
			if _, err := strconv.Atoi(part); err != nil {
				return 0, false
			}
			n++
		}
	}
	return n, n > 0
}

// parseCgroupBytes lee memory.max (v2, "max" = sin limite) y
// memory.limit_in_bytes (v1, centinela enorme = sin limite).
func parseCgroupBytes(s string) (uint64, bool) {
	s = strings.TrimSpace(s)
	if s == "" || s == "max" {
		return 0, false
	}
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == 0 || v >= 1<<62 {
		return 0, false
	}
	return v, true
}

// parseNetDev suma rx/tx de /proc/net/dev excluyendo loopback. En un
// contenedor el namespace de red es el suyo (normalmente eth0); en el
// host suma las interfaces reales presentes.
func parseNetDev(data string) (rx, tx uint64) {
	for _, line := range strings.Split(data, "\n") {
		name, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		name = strings.TrimSpace(name)
		if name == "" || name == "lo" {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 9 {
			continue
		}
		r, err1 := strconv.ParseUint(f[0], 10, 64)
		t, err2 := strconv.ParseUint(f[8], 10, 64)
		if err1 == nil && err2 == nil {
			rx += r
			tx += t
		}
	}
	return rx, tx
}

type cgroupLimits struct {
	cores        float64 // 0 = sin limite de CPU
	memLimit     uint64  // 0 = sin limite de RAM
	memUsed      uint64
	cpuUsageUsec uint64
	hasUsage     bool
}

// cgroupAncestors: dir y sus padres hasta boundary (incluido). Los
// limites efectivos son el minimo a lo largo de la jerarquia.
func cgroupAncestors(dir, boundary string) []string {
	if dir == "" {
		return nil
	}
	var out []string
	for {
		out = append(out, dir)
		if dir == boundary || dir == "/" || dir == "." {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

func readFileTrim(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// statValue busca "clave valor" en archivos tipo cpu.stat/memory.stat.
func statValue(data, key string) (uint64, bool) {
	for _, line := range strings.Split(data, "\n") {
		f := strings.Fields(line)
		if len(f) == 2 && f[0] == key {
			v, err := strconv.ParseUint(f[1], 10, 64)
			return v, err == nil
		}
	}
	return 0, false
}

func (l *cgroupLimits) minCores(c float64) {
	if c > 0 && (l.cores == 0 || c < l.cores) {
		l.cores = c
	}
}

func (l *cgroupLimits) minMem(v uint64) {
	if v > 0 && (l.memLimit == 0 || v < l.memLimit) {
		l.memLimit = v
	}
}

// readCgroupV2 lee limites desde la raiz cgroup v2 del proceso,
// subiendo hasta boundary (/sys/fs/cgroup en produccion).
func readCgroupV2(dir, boundary string) cgroupLimits {
	var l cgroupLimits
	for _, d := range cgroupAncestors(dir, boundary) {
		if c, ok := parseCPUMax(readFileTrim(filepath.Join(d, "cpu.max"))); ok {
			l.minCores(c)
		}
		set := readFileTrim(filepath.Join(d, "cpuset.cpus.effective"))
		if set == "" {
			set = readFileTrim(filepath.Join(d, "cpuset.cpus"))
		}
		if n, ok := parseCPUSet(set); ok {
			l.minCores(float64(n))
		}
		if v, ok := parseCgroupBytes(readFileTrim(filepath.Join(d, "memory.max"))); ok {
			l.minMem(v)
		}
	}
	// Uso: solo el directorio propio, no los padres.
	if v, ok := statValue(readFileTrim(filepath.Join(dir, "cpu.stat")), "usage_usec"); ok {
		l.cpuUsageUsec, l.hasUsage = v, true
	}
	if cur, ok := parseCgroupBytes(readFileTrim(filepath.Join(dir, "memory.current"))); ok {
		l.memUsed = cur
		// Descontar cache de archivos inactiva: no es presion real.
		if inactive, ok := statValue(readFileTrim(filepath.Join(dir, "memory.stat")), "inactive_file"); ok && inactive < l.memUsed {
			l.memUsed -= inactive
		}
	}
	return l
}

// readCgroupV1 lee limites v1: raices cpu/cpuacct, cpuset y memory
// (pueden ser la misma o distintas segun el montaje).
func readCgroupV1(cpuDir, cpusetDir, memDir, boundary string) cgroupLimits {
	var l cgroupLimits
	for _, d := range cgroupAncestors(cpuDir, boundary) {
		quota, err1 := strconv.ParseFloat(readFileTrim(filepath.Join(d, "cpu.cfs_quota_us")), 64)
		period, err2 := strconv.ParseFloat(readFileTrim(filepath.Join(d, "cpu.cfs_period_us")), 64)
		if err1 == nil && err2 == nil && quota > 0 && period > 0 {
			l.minCores(quota / period)
		}
	}
	for _, d := range cgroupAncestors(cpusetDir, boundary) {
		if n, ok := parseCPUSet(readFileTrim(filepath.Join(d, "cpuset.cpus"))); ok {
			l.minCores(float64(n))
		}
	}
	for _, d := range cgroupAncestors(memDir, boundary) {
		if v, ok := parseCgroupBytes(readFileTrim(filepath.Join(d, "memory.limit_in_bytes"))); ok {
			l.minMem(v)
		}
	}
	if ns, err := strconv.ParseUint(readFileTrim(filepath.Join(cpuDir, "cpuacct.usage")), 10, 64); err == nil {
		l.cpuUsageUsec, l.hasUsage = ns/1000, true
	}
	if v, ok := parseCgroupBytes(readFileTrim(filepath.Join(memDir, "memory.usage_in_bytes"))); ok {
		l.memUsed = v
		if inactive, ok := statValue(readFileTrim(filepath.Join(memDir, "memory.stat")), "total_inactive_file"); ok && inactive < l.memUsed {
			l.memUsed -= inactive
		}
	}
	return l
}

// effectiveCores: menor entre host y limite cgroup; sin limite, host.
func effectiveCores(host int, l cgroupLimits) float64 {
	cores := float64(host)
	if l.cores > 0 && l.cores < cores {
		cores = l.cores
	}
	if cores <= 0 {
		cores = 1
	}
	return cores
}
