package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// Tras proxy TLS confiable (Modal y similares) el issuer OAuth debe
// salir https aunque la conexion interna sea http.
func TestOriginTrasProxy(t *testing.T) {
	siempre, _ := parseProxyTrust("siempre")
	a := &app{cfg: config{}, limit: newLoginLimiter(nil, siempre)}
	casos := []struct {
		nombre string
		host   string
		hdr    map[string]string
		want   string
	}{
		{"xfp exacto", "interno:8080", map[string]string{"X-Forwarded-Proto": "https"}, "https://interno:8080"},
		{"xfp lista", "interno:8080", map[string]string{"X-Forwarded-Proto": "https, http"}, "https://interno:8080"},
		{"forwarded proto", "interno:8080", map[string]string{"Forwarded": "for=1.2.3.4;proto=https;host=ejemplo.modal.run"}, "https://interno:8080"},
		{"xfp y xfh", "interno:8080", map[string]string{"X-Forwarded-Proto": "https", "X-Forwarded-Host": "ejemplo.modal.run"}, "https://ejemplo.modal.run"},
		{"sin cabeceras", "interno:8080", nil, "http://interno:8080"},
	}
	for _, c := range casos {
		r := httptest.NewRequest(http.MethodGet, "http://"+c.host+"/", nil)
		r.RemoteAddr = "10.0.0.2:5000"
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		if got := a.origin(r); got != c.want {
			t.Errorf("%s: origin=%q want %q", c.nombre, got, c.want)
		}
	}
	// Sin confianza no se aceptan cabeceras.
	auto, _ := parseProxyTrust("auto")
	b := &app{cfg: config{}, limit: newLoginLimiter(nil, auto)}
	r := httptest.NewRequest(http.MethodGet, "http://192.168.1.5:8080/", nil)
	r.RemoteAddr = "192.168.1.9:5000"
	r.Header.Set("X-Forwarded-Proto", "https")
	r.Header.Set("X-Forwarded-Host", "falso.example.com")
	if got := b.origin(r); got != "http://192.168.1.5:8080" {
		t.Errorf("sin confianza: %q", got)
	}
}
