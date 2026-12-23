package main

import (
	"net"
	"path/filepath"
	"strings"
	"testing"
)

func TestTunelPuertoSinServicio(t *testing.T) {
	// Puerto libre sin nada escuchando: error claro, sin fila creada.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := newTunnelManager(st)
	if _, err := m.create("x", port); err == nil || !strings.Contains(err.Error(), "no responde") {
		t.Fatalf("esperaba error de puerto sin servicio, got %v", err)
	}
	if rows := m.list(); len(rows) != 0 {
		t.Fatalf("no debio crear fila: %+v", rows)
	}
	if err := checkLocalPort(0); err == nil {
		t.Fatal("puerto 0 debe fallar")
	}
}

func TestTunelPersistencia(t *testing.T) {
	st, err := openStore(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	id, err := st.insertTunnel("demo", 3000, "proxy123")
	if err != nil {
		t.Fatal(err)
	}
	st.setTunnelURL(id, "https://abc.gradio.live")
	m := newTunnelManager(st)
	rows := m.list()
	if len(rows) != 1 || rows[0].URL != "https://abc.gradio.live" || rows[0].Status != "detenido" || !rows[0].Desired {
		t.Fatalf("fila inesperada: %+v", rows)
	}
	m.stop(id, false)
	row, _ := st.tunnelByID(id)
	if row.Desired {
		t.Fatal("stop debe marcar desired=0")
	}
	m.remove(id)
	if rows := m.list(); len(rows) != 0 {
		t.Fatalf("remove debe borrar: %+v", rows)
	}
}
