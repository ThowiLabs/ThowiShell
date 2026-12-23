//go:build linux

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
)

type rawMetrics struct {
	cpuBusy, cpuTotal   uint64
	cpuCores            float64 // efectivos (cgroup si limita)
	cpuUsageUsec        uint64  // uso acumulado del cgroup, si hay
	hasCPUUsage         bool
	memUsed, memTotal   uint64
	diskUsed, diskTotal uint64
	load1               float64
	uptimeSec           int64
	netRx, netTx        uint64 // acumulados, sin loopback
}

// cgroupDirs resuelve las rutas cgroup del proceso desde
// /proc/self/cgroup: v2 (0::/ruta) y v1 (cpu, cpuset, memory).
func cgroupDirs() (v2, v1cpu, v1cpuset, v1mem string) {
	data, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		return "", "", "", ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		subsys, path := parts[1], parts[2]
		switch {
		case subsys == "":
			v2 = filepath.Join("/sys/fs/cgroup", path)
		case strings.Contains(subsys, "cpuacct") || subsys == "cpu":
			v1cpu = filepath.Join("/sys/fs/cgroup/cpu", path)
		case subsys == "cpuset":
			v1cpuset = filepath.Join("/sys/fs/cgroup/cpuset", path)
		case subsys == "memory":
			v1mem = filepath.Join("/sys/fs/cgroup/memory", path)
		}
	}
	return v2, v1cpu, v1cpuset, v1mem
}

// linuxCgroupLimits: limites del contenedor si los hay (v2 manda;
// v1 como respaldo en sistemas viejos).
func linuxCgroupLimits() cgroupLimits {
	v2, v1cpu, v1cpuset, v1mem := cgroupDirs()
	if v2 != "" {
		if _, err := os.Stat(filepath.Join(v2, "cpu.max")); err == nil {
			return readCgroupV2(v2, "/sys/fs/cgroup")
		}
	}
	if v1cpu != "" || v1mem != "" {
		return readCgroupV1(v1cpu, v1cpuset, v1mem, "/sys/fs/cgroup")
	}
	// Sin /proc/self/cgroup util: probar la raiz v2 directa.
	if _, err := os.Stat("/sys/fs/cgroup/cpu.max"); err == nil {
		return readCgroupV2("/sys/fs/cgroup", "/sys/fs/cgroup")
	}
	return cgroupLimits{}
}

func platformMetrics() rawMetrics {
	var m rawMetrics
	if data, err := os.ReadFile("/proc/stat"); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "cpu ") {
				f := strings.Fields(line)[1:]
				var vals []uint64
				for _, s := range f {
					v, _ := strconv.ParseUint(s, 10, 64)
					vals = append(vals, v)
					m.cpuTotal += v
				}
				// idle = idle(3) + iowait(4)
				if len(vals) > 4 {
					m.cpuBusy = m.cpuTotal - vals[3] - vals[4]
				}
				break
			}
		}
	}
	parseKB := func(key string) uint64 {
		v := procValue("/proc/meminfo", key)
		f := strings.Fields(v)
		if len(f) == 0 {
			return 0
		}
		kb, _ := strconv.ParseUint(f[0], 10, 64)
		return kb * 1024
	}
	m.memTotal = parseKB("MemTotal:")
	avail := parseKB("MemAvailable:")
	if m.memTotal > avail {
		m.memUsed = m.memTotal - avail
	}
	// Contenedor: nucleos y RAM reales son los del cgroup si limita
	// por debajo del host (ej. 4 de 8 nucleos).
	lim := linuxCgroupLimits()
	m.cpuCores = effectiveCores(runtime.NumCPU(), lim)
	if lim.hasUsage && lim.cores > 0 && lim.cores < float64(runtime.NumCPU()) {
		m.cpuUsageUsec, m.hasCPUUsage = lim.cpuUsageUsec, true
	}
	if lim.memLimit > 0 && (m.memTotal == 0 || lim.memLimit < m.memTotal) {
		m.memTotal = lim.memLimit
		m.memUsed = lim.memUsed
		if m.memUsed > m.memTotal {
			m.memUsed = m.memTotal
		}
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs("/", &st); err == nil {
		m.diskTotal = st.Blocks * uint64(st.Bsize)
		free := st.Bavail * uint64(st.Bsize)
		if m.diskTotal > free {
			m.diskUsed = m.diskTotal - free
		}
	}
	if data, err := os.ReadFile("/proc/loadavg"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			m.load1, _ = strconv.ParseFloat(f[0], 64)
		}
	}
	if data, err := os.ReadFile("/proc/uptime"); err == nil {
		if f := strings.Fields(string(data)); len(f) > 0 {
			secs, _ := strconv.ParseFloat(f[0], 64)
			m.uptimeSec = int64(secs)
		}
	}
	if data, err := os.ReadFile("/proc/net/dev"); err == nil {
		m.netRx, m.netTx = parseNetDev(string(data))
	}
	return m
}
