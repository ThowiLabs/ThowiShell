//go:build linux

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type rawMetrics struct {
	cpuBusy, cpuTotal   uint64
	memUsed, memTotal   uint64
	diskUsed, diskTotal uint64
	load1               float64
	uptimeSec           int64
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
	_ = time.Now
	return m
}
