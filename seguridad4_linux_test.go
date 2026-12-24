//go:build linux

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TS-23: un hijo con setsid (fuera del grupo) sigue siendo
// descendiente por ppid y el kill de arbol lo caza.
func TestKillTreeSetsid(t *testing.T) {
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "hijo.pid")
	cmd := exec.Command("/bin/sh", "-c", "setsid sleep 30 & echo $! > "+pidFile+"; wait")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	var hijo int
	for i := 0; i < 100; i++ {
		if data, err := os.ReadFile(pidFile); err == nil {
			hijo, _ = strconv.Atoi(strings.TrimSpace(string(data)))
			if hijo > 1 {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if hijo <= 1 {
		t.Fatal("sin pid del hijo setsid")
	}
	pids, _ := procTreePIDs(cmd.Process.Pid)
	encontrado := false
	for _, pid := range pids {
		if pid == hijo {
			encontrado = true
		}
	}
	if !encontrado {
		t.Fatalf("hijo setsid %d no esta en el arbol %v", hijo, pids)
	}
	if err := killPIDTree(cmd.Process.Pid, true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 100 && pidAlive(hijo); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if pidAlive(hijo) {
		t.Fatalf("hijo setsid %d sobrevivio al kill de arbol", hijo)
	}
}
