package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestParseCPUMax(t *testing.T) {
	if c, ok := parseCPUMax("400000 100000"); !ok || c != 4 {
		t.Fatalf("4 nucleos: %v %v", c, ok)
	}
	if c, ok := parseCPUMax("250000 100000"); !ok || c != 2.5 {
		t.Fatalf("2.5 nucleos: %v %v", c, ok)
	}
	if _, ok := parseCPUMax("max 100000"); ok {
		t.Fatal("max debe ser sin limite")
	}
	if _, ok := parseCPUMax("basura"); ok {
		t.Fatal("basura debe fallar")
	}
}

func TestParseCPUSet(t *testing.T) {
	if n, ok := parseCPUSet("0-3"); !ok || n != 4 {
		t.Fatalf("0-3: %v %v", n, ok)
	}
	if n, ok := parseCPUSet("0-1,4,6-7"); !ok || n != 5 {
		t.Fatalf("mixto: %v %v", n, ok)
	}
	if _, ok := parseCPUSet(""); ok {
		t.Fatal("vacio debe fallar")
	}
}

func TestParseCgroupBytes(t *testing.T) {
	if v, ok := parseCgroupBytes("4294967296"); !ok || v != 4294967296 {
		t.Fatalf("4GiB: %v %v", v, ok)
	}
	if _, ok := parseCgroupBytes("max"); ok {
		t.Fatal("max sin limite")
	}
	if _, ok := parseCgroupBytes("9223372036854771712"); ok {
		t.Fatal("centinela v1 sin limite")
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestCgroupV2Anidado(t *testing.T) {
	root := t.TempDir()
	inner := filepath.Join(root, "docker", "abc")
	// Padre limita a 6, el propio a 4: manda el menor.
	writeFile(t, filepath.Join(root, "cpu.max"), "600000 100000")
	writeFile(t, filepath.Join(inner, "cpu.max"), "400000 100000")
	writeFile(t, filepath.Join(inner, "cpuset.cpus.effective"), "0-7")
	writeFile(t, filepath.Join(inner, "memory.max"), "4294967296")
	writeFile(t, filepath.Join(inner, "memory.current"), "2147483648")
	writeFile(t, filepath.Join(inner, "memory.stat"), "anon 100\ninactive_file 1073741824\n")
	writeFile(t, filepath.Join(inner, "cpu.stat"), "usage_usec 1234567\nuser_usec 1\n")
	l := readCgroupV2(inner, root)
	if l.cores != 4 {
		t.Fatalf("cores=%v, quiero 4", l.cores)
	}
	if got := effectiveCores(8, l); got != 4 {
		t.Fatalf("efectivos=%v, quiero 4 de 8 del host", got)
	}
	if l.memLimit != 4294967296 || l.memUsed != 1073741824 {
		t.Fatalf("mem limit=%d used=%d", l.memLimit, l.memUsed)
	}
	if !l.hasUsage || l.cpuUsageUsec != 1234567 {
		t.Fatalf("usage=%d %v", l.cpuUsageUsec, l.hasUsage)
	}
}

func TestCgroupV1(t *testing.T) {
	root := t.TempDir()
	cpu := filepath.Join(root, "cpu", "abc")
	cpuset := filepath.Join(root, "cpuset", "abc")
	mem := filepath.Join(root, "memory", "abc")
	writeFile(t, filepath.Join(cpu, "cpu.cfs_quota_us"), "200000")
	writeFile(t, filepath.Join(cpu, "cpu.cfs_period_us"), "100000")
	writeFile(t, filepath.Join(cpu, "cpuacct.usage"), "5000000000")
	writeFile(t, filepath.Join(cpuset, "cpuset.cpus"), "0-3")
	writeFile(t, filepath.Join(mem, "memory.limit_in_bytes"), "2147483648")
	writeFile(t, filepath.Join(mem, "memory.usage_in_bytes"), "1073741824")
	l := readCgroupV1(cpu, cpuset, mem, root)
	if l.cores != 2 {
		t.Fatalf("cores=%v, quiero 2 (cuota manda sobre cpuset 4)", l.cores)
	}
	if l.memLimit != 2147483648 || l.memUsed != 1073741824 {
		t.Fatalf("mem limit=%d used=%d", l.memLimit, l.memUsed)
	}
	if !l.hasUsage || l.cpuUsageUsec != 5000000 {
		t.Fatalf("usage usec=%d %v", l.cpuUsageUsec, l.hasUsage)
	}
}

func TestParseNetDev(t *testing.T) {
	data := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo: 1000 10 0 0 0 0 0 0 1000 10 0 0 0 0 0 0\n" +
		"  eth0: 5000000 100 0 0 0 0 0 0 2000000 50 0 0 0 0 0 0\n" +
		"  eth1: 1000000 20 0 0 0 0 0 0 500000 10 0 0 0 0 0 0\n"
	rx, tx := parseNetDev(data)
	if rx != 6000000 || tx != 2500000 {
		t.Fatalf("rx=%d tx=%d (loopback excluido)", rx, tx)
	}
}

func TestParseGPUMetricsMulti(t *testing.T) {
	out := "0, NVIDIA GeForce RTX 4090, 87, 20000, 24564\n" +
		"1, NVIDIA GeForce RTX 4090, 12, 1000, 24564\n" +
		"2, Tesla T4, 0, 0, 15360\n"
	gpus := parseGPUMetrics(out)
	if len(gpus) != 3 {
		t.Fatalf("quiero 3 GPU, hay %d", len(gpus))
	}
	if gpus[1].Index != 1 || gpus[1].UtilPct != 12 || gpus[2].Name != "Tesla T4" {
		t.Fatalf("parseo mal: %+v", gpus)
	}
	if len(parseGPUMetrics("")) != 0 {
		t.Fatal("vacio sin GPU")
	}
}

func TestParseNvidiaSMIInfoMulti(t *testing.T) {
	out := "0, NVIDIA A100, 40960 MiB, 30000 MiB, 95 %, 550.54, 8.0\n" +
		"1, NVIDIA A100, 40960 MiB, 100 MiB, 3 %, 550.54, 8.0\n"
	gpus := parseNvidiaSMIInfo(out)
	if len(gpus) != 2 || gpus[0].UsoPct != 95 || gpus[1].Indice != 1 ||
		gpus[0].VRAMTotal != "40960 MiB" || gpus[0].Driver != "550.54" {
		t.Fatalf("parseo mal: %+v", gpus)
	}
}
