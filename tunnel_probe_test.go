package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestClassifyProbe(t *testing.T) {
	gradio := []byte("<title>No interface is running</title>")
	if classifyProbe(404, gradio) != probeGradio404 {
		t.Fatal("404 de Gradio no detectado")
	}
	if classifyProbe(404, []byte("404 page not found")) != probeOK {
		t.Fatal("404 del servicio local debe contar como vivo")
	}
	if classifyProbe(200, gradio) != probeOK {
		t.Fatal("200 es vivo aunque el cuerpo mencione la marca")
	}
	if classifyProbe(302, nil) != probeOK {
		t.Fatal("redireccion del servicio es vivo")
	}
}

func TestProbeTunnelURL(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/__thowishell_sonda__" {
			t.Errorf("ruta sonda = %s", r.URL.Path)
		}
		w.WriteHeader(404)
		_, _ = w.Write([]byte("No interface is running right now"))
	}))
	defer srv.Close()
	if probeTunnelURL(context.Background(), srv.URL) != probeGradio404 {
		t.Fatal("sonda contra 404 Gradio")
	}
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv2.Close()
	if probeTunnelURL(context.Background(), srv2.URL) != probeOK {
		t.Fatal("404 propio del servicio = tunel vivo")
	}
	if probeTunnelURL(context.Background(), "http://127.0.0.1:1") != probeSinRespuesta {
		t.Fatal("sin respuesta no debe contar como 404")
	}
}

func TestRegistrarSonda(t *testing.T) {
	now := time.Now()
	l := &liveTunnel{estado: "activo"}
	if l.registrarSonda(probeGradio404, now) {
		t.Fatal("un solo 404 no re-registra")
	}
	if l.estado != "verificando" || l.lastCheck != now.Unix() {
		t.Fatalf("estado tras 1 fallo: %s lastCheck %d", l.estado, l.lastCheck)
	}
	if l.registrarSonda(probeSinRespuesta, now) {
		t.Fatal("sin respuesta no re-registra ni cuenta")
	}
	if !l.registrarSonda(probeGradio404, now) {
		t.Fatal("dos 404 seguidos re-registran")
	}
	if l.estado != "recuperando" || l.fallos != 0 {
		t.Fatalf("estado recuperando esperado, %s fallos %d", l.estado, l.fallos)
	}
	// OK resetea.
	l.registrarSonda(probeGradio404, now)
	l.registrarSonda(probeOK, now)
	if l.estado != "activo" || l.fallos != 0 {
		t.Fatal("OK debe volver a activo sin fallos")
	}
	// Tope por hora.
	l2 := &liveTunnel{estado: "activo"}
	for i := 0; i < tunnelRecoverMaxPerHour; i++ {
		l2.registrarSonda(probeGradio404, now)
		if !l2.registrarSonda(probeGradio404, now) {
			t.Fatalf("recuperacion %d debia permitirse", i+1)
		}
		l2.estado = "activo"
	}
	l2.registrarSonda(probeGradio404, now)
	if l2.registrarSonda(probeGradio404, now) {
		t.Fatal("tope por hora debe frenar")
	}
	if l2.estado != "caido" {
		t.Fatalf("estado caido esperado, %s", l2.estado)
	}
	// Pasada la hora, vuelve a permitir.
	l2.registrarSonda(probeGradio404, now.Add(2*time.Hour))
	if !l2.registrarSonda(probeGradio404, now.Add(2*time.Hour)) {
		t.Fatal("tras la ventana debe recuperarse")
	}
}

func TestDecorateEstadoSonda(t *testing.T) {
	m := &tunnelManager{live: map[int64]*liveTunnel{}}
	l := &liveTunnel{estado: "recuperando", lastCheck: 123, publicURL: "https://x.gradio.live"}
	m.live[7] = l
	row := m.decorate(tunnelRow{ID: 7, URL: "https://x.gradio.live"})
	if row.Status != "recuperando" || row.LastCheck != 123 {
		t.Fatalf("decorate: %+v", row)
	}
}

func TestSondaLocalCaidoNoReRegistra(t *testing.T) {
	now := time.Now()
	l := &liveTunnel{estado: "activo"}
	// Servicio local apagado: el relay da el 404 de Gradio,
	// pero re-registrar no lo arregla ni debe quemar el tope.
	for i := 0; i < 10; i++ {
		if l.registrarSonda(probeLocalCaido, now) {
			t.Fatal("local caido no debe re-registrar")
		}
	}
	if len(l.recuperadoEn) != 0 || l.fallos != 0 || !l.sinLocal {
		t.Fatalf("local caido no cuenta: %+v", l)
	}
	// Al volver el servicio, dos 404 de Gradio si re-registran.
	l.registrarSonda(probeGradio404, now)
	if !l.registrarSonda(probeGradio404, now) {
		t.Fatal("con local vivo, dos 404 re-registran")
	}
}

func TestPausaDesregistroEscala(t *testing.T) {
	now := time.Now()
	l := &liveTunnel{estado: "activo"}
	esperadas := []time.Duration{20 * time.Second, 40 * time.Second, 80 * time.Second, 120 * time.Second}
	for i, esp := range esperadas {
		l.registrarSonda(probeGradio404, now)
		if !l.registrarSonda(probeGradio404, now) {
			t.Fatalf("recuperacion %d debia disparar", i+1)
		}
		if l.pausa != esp {
			t.Fatalf("pausa %d = %s, esperada %s", i+1, l.pausa, esp)
		}
		if l.estado != "recuperando" {
			t.Fatalf("estado %s", l.estado)
		}
	}
	// Sonda OK en recuperando vuelve a activo y resetea escala.
	l.registrarSonda(probeOK, now)
	if l.estado != "activo" || l.recuperosSeguidos != 0 {
		t.Fatalf("OK debe resetear: %+v", l)
	}
	l.registrarSonda(probeGradio404, now)
	l.registrarSonda(probeGradio404, now)
	if l.pausa != 20*time.Second {
		t.Fatalf("pausa tras OK = %s", l.pausa)
	}
}

func TestLocalReachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	var port int
	if _, err := fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port); err != nil {
		t.Fatal(err)
	}
	if !localReachable(port) {
		t.Fatal("puerto con servidor debe ser alcanzable")
	}
	if localReachable(1) {
		t.Fatal("puerto 1 no debe ser alcanzable")
	}
}
