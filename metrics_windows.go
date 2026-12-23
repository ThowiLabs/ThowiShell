//go:build windows

package main

import (
	"os"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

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

// netTotals suma InOctets/OutOctets de interfaces activas sin
// loopback via GetIfTable2Ex (contadores de 64 bits).
func netTotals() (rx, tx uint64) {
	var table *windows.MibIfTable2
	if err := windows.GetIfTable2Ex(windows.MibIfTableNormal, &table); err != nil || table == nil {
		return 0, 0
	}
	defer windows.FreeMibTable(unsafe.Pointer(table))
	rows := unsafe.Slice(&table.Table[0], table.NumEntries)
	for _, row := range rows {
		if row.Type == windows.IF_TYPE_SOFTWARE_LOOPBACK || row.OperStatus != windows.IfOperStatusUp {
			continue
		}
		rx += row.InOctets
		tx += row.OutOctets
	}
	return rx, tx
}

var procGetSystemTimes = kernel32.NewProc("GetSystemTimes")

func platformMetrics() rawMetrics {
	var m rawMetrics
	m.cpuCores = float64(runtime.NumCPU())
	var idle, kernel, user windows.Filetime
	if r, _, _ := procGetSystemTimes.Call(
		uintptr(unsafe.Pointer(&idle)),
		uintptr(unsafe.Pointer(&kernel)),
		uintptr(unsafe.Pointer(&user))); r != 0 {
		// kernel incluye idle: busy = kernel+user-idle, total = kernel+user.
		k, u, i := uint64(kernel.Nanoseconds()), uint64(user.Nanoseconds()), uint64(idle.Nanoseconds())
		m.cpuTotal = k + u
		if m.cpuTotal > i {
			m.cpuBusy = m.cpuTotal - i
		}
	}
	ms := memoryStatusEx{Length: uint32(unsafe.Sizeof(memoryStatusEx{}))}
	if r, _, _ := procGlobalMemory.Call(uintptr(unsafe.Pointer(&ms))); r != 0 {
		m.memTotal = ms.TotalPhys
		if ms.TotalPhys > ms.AvailPhys {
			m.memUsed = ms.TotalPhys - ms.AvailPhys
		}
	}
	drive := os.Getenv("SystemDrive")
	if drive == "" {
		drive = "C:"
	}
	if dir, err := windows.UTF16PtrFromString(drive + `\`); err == nil {
		var freeAvail, total, free uint64
		if err := windows.GetDiskFreeSpaceEx(dir, &freeAvail, &total, &free); err == nil {
			m.diskTotal = total
			if total > freeAvail {
				m.diskUsed = total - freeAvail
			}
		}
	}
	if r, _, _ := procGetTickCount64.Call(); r != 0 {
		m.uptimeSec = int64(r) / 1000
	}
	m.netRx, m.netTx = netTotals()
	return m
}
