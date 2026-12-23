//go:build !linux && !windows

package main

import "runtime"

type rawMetrics struct {
	cpuBusy, cpuTotal   uint64
	cpuCores            float64
	cpuUsageUsec        uint64
	hasCPUUsage         bool
	memUsed, memTotal   uint64
	diskUsed, diskTotal uint64
	load1               float64
	uptimeSec           int64
	netRx, netTx        uint64
}

func platformMetrics() rawMetrics {
	return rawMetrics{cpuCores: float64(runtime.NumCPU())}
}
