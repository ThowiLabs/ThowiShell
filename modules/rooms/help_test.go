package rooms

import (
	"fmt"
	"html"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestRoomHelpMismaFuentePanelYMCP: la guia sale de una sola
// funcion: el boton cerebro del panel y room_help devuelven el
// mismo Markdown, con protocolo, hook de 40 s contando events
// kind=message (no messages), pendientes por ID, huella y visto.
func TestRoomHelpMismaFuentePanelYMCP(t *testing.T) {
	m := nuevoModulo(t)
	rm := crearSala(t, m, "proyecto")

	out, isErr, _ := call(t, m, "client-editor", "room_help", `{"room":"proyecto"}`)
	if isErr {
		t.Fatalf("room_help error: %v", out)
	}
	md, _ := out["markdown"].(string)
	if md != helpMarkdown("proyecto") {
		t.Fatal("room_help no devuelve helpMarkdown: dos fuentes")
	}
	for _, want := range []string{
		"# Salas de ThowiShell: guia para agentes",
		"Tu sala es `proyecto`",
		protocol,
		"cada 40 segundos",
		"**`events`**",
		"no en `messages`",
		"`kind` = `\"message\"`",
		"pendientes van por ID",
		"huella publica",
		"palomitas",
		"azules cuando tu hook ya recibio el mensaje",
		"room_join", "room_sync", "room_post", "room_clear",
		"room_memory_get", "room_memory_set", "room_help",
		"pending_for_you",
		"no avances el cursor",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("guia sin %q", want)
		}
	}
	// Sin sala: guia generica con <sala>; nombre raro se sanea.
	out, isErr, _ = call(t, m, "client-editor", "room_help", `{}`)
	if isErr || !strings.Contains(out["markdown"].(string), "`<sala>`") {
		t.Fatalf("room_help generica: %v", out)
	}
	if got := helpMarkdown("a`b\nc"); strings.Contains(got, "a`b") || strings.Contains(got, "b\nc`") {
		t.Fatal("helpMarkdown no sanea el nombre de sala")
	}

	// Panel: cerebro + modal + copiar en chat y explorador, con
	// el mismo Markdown escapado dentro del <pre>.
	get := func(path string) string {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", path, nil)
		for _, route := range m.Routes() {
			if route.Method == "GET" && route.Path == req.URL.Path {
				route.Handler(rec, req)
				return rec.Body.String()
			}
		}
		t.Fatalf("ruta no encontrada: %s", path)
		return ""
	}
	chat := get(fmt.Sprintf("/modules/rooms/chat?id=%d", rm.ID))
	for _, want := range []string{
		`data-open-modal="modal-room-help"`,
		`aria-label="Ayuda para agentes"`,
		`id="modal-room-help"`,
		`id="room-help-text"`,
		`data-room-copy-target="room-help-text"`,
		"Copiar guia",
		html.EscapeString(helpMarkdown("proyecto")),
	} {
		if !strings.Contains(chat, want) {
			t.Fatalf("chat sin ayuda %q", want)
		}
	}
	explorer := get("/modules/rooms")
	if !strings.Contains(explorer, `data-open-modal="modal-room-help"`) ||
		!strings.Contains(explorer, html.EscapeString(helpMarkdown(""))) {
		t.Fatal("explorador sin cerebro/guia generica")
	}
	// El JS copia desde el elemento y el CSS da ancho completo.
	if !strings.Contains(string(jsRooms), "data-room-copy-target") {
		t.Fatal("rooms.js no copia la guia por destino")
	}
	if !strings.Contains(string(cssRooms), "#modal-room-help .dialog") ||
		!strings.Contains(string(cssRooms), ".room-help-text") {
		t.Fatal("rooms.css sin modal de ayuda a todo el ancho")
	}
}
