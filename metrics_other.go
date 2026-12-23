//go:build !linux && !windows

package main

type rawMetrics struct {
	cpuBusy, cpuTotal   uint64
	memUsed, memTotal   uint64
	diskUsed, diskTotal uint64
	load1               float64
	uptimeSec           int64
}

func platformMetrics() rawMetrics { return rawMetrics{} }
