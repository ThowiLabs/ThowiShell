//go:build linux

package telegram

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Un FIFO no debe colgar telegram_send_file: se rechaza por tipo.
func TestSendFileFIFO(t *testing.T) {
	m, _, _ := moduloDePrueba(t)
	m.set("chat_id", "4242")
	fifo := filepath.Join(t.TempDir(), "tuberia")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	out, isErr := m.toolSendFile(json.RawMessage(fmt.Sprintf(`{"path":%q}`, fifo)))
	if !isErr || !strings.Contains(out, "regular") {
		t.Fatalf("FIFO aceptado: %s", out)
	}
}
