package main

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/ThowiLabs/thowishell/modules/api"
)

// moduloContexto usa CallWithContext; moduloClasico sigue con Call.
type moduloContexto struct{ fakeModule }

func (f *moduloContexto) Tools() []api.Tool {
	return []api.Tool{
		{Name: "ctx_quien", Description: "devuelve el client_id",
			InputSchema: map[string]any{"type": "object"},
			CallWithContext: func(ctx api.CallContext, args json.RawMessage) (string, bool) {
				return ctx.ClientID, false
			}},
		{Name: "ctx_clasica", Description: "sin contexto",
			InputSchema: map[string]any{"type": "object"},
			Call:        func(json.RawMessage) (string, bool) { return "clasica", false }},
	}
}
func (f *moduloContexto) Routes() []api.Route { return nil }
func (f *moduloContexto) Page() string        { return "" }

// La identidad que llega a un modulo es solo el client_id: nunca el
// nombre ni la nota privados de la conexion. Esos solo los ve el
// panel via ConnectionLabel.
func TestIdentidadModuloSoloClientID(t *testing.T) {
	a, _ := testApp(t)
	// Cliente OAuth autorizado con nombre y nota privados + token.
	_, err := a.store.db.Exec(`INSERT INTO oauth_clients
		(client_id,name,redirect_uris,created,conn_name,authorized,note)
		VALUES('client-123','Cliente','[]',1,'Nombre Privado',1,'nota privada')`)
	if err != nil {
		t.Fatal(err)
	}
	_, err = a.store.db.Exec(`INSERT INTO oauth_tokens(token_hash,kind,client_id,expires)
		VALUES(?,'access','client-123',?)`, hashToken("tok-oauth"), time.Now().Add(time.Hour).Unix())
	if err != nil {
		t.Fatal(err)
	}
	if got := a.store.bearerClientID("tok-oauth"); got != "client-123" {
		t.Fatalf("bearerClientID oauth: %q", got)
	}
	// Token Bearer estatico: token:<id>, sin su nombre.
	tok, err := a.store.createMCPToken("nombre-token-privado")
	if err != nil {
		t.Fatal(err)
	}
	got := a.store.bearerClientID(tok)
	if !strings.HasPrefix(got, "token:") || strings.Contains(got, "privado") {
		t.Fatalf("bearerClientID token: %q", got)
	}
	// Etiqueta solo para el panel.
	core := moduleCore{app: a, id: "rooms"}
	name, note, found := core.ConnectionLabel("client-123")
	if !found || name != "Nombre Privado" || note != "nota privada" {
		t.Fatalf("ConnectionLabel oauth: %q %q %v", name, note, found)
	}
	name, note, found = core.ConnectionLabel(got)
	if !found || name != "nombre-token-privado" || note != "" {
		t.Fatalf("ConnectionLabel token: %q %q %v", name, note, found)
	}
	// Despacho a modulo: CallWithContext recibe el client_id y la
	// herramienta clasica con Call sigue funcionando.
	mm := &moduleManager{app: a}
	a.modules = mm
	mod := &moduloContexto{fakeModule{id: "ctx"}}
	st := &moduleState{mod: mod, manifest: mod.Manifest(), enabled: true}
	mm.all = append(mm.all, st)
	mm.start(context.Background(), st)
	out, isErr, ok := a.callModuleToolAs("ctx_quien", json.RawMessage(`{}`), a.store.bearerClientID("tok-oauth"))
	if !ok || isErr || out != "client-123" {
		t.Fatalf("CallWithContext: %q %v %v", out, isErr, ok)
	}
	if strings.Contains(out, "Privado") || strings.Contains(out, "nota") {
		t.Fatalf("se filtro la etiqueta privada al modulo: %q", out)
	}
	out, isErr, ok = a.callModuleTool("ctx_clasica", json.RawMessage(`{}`))
	if !ok || isErr || out != "clasica" {
		t.Fatalf("Call clasica: %q %v %v", out, isErr, ok)
	}
	// El modulo Salas esta registrado y aporta sus seis room_*.
	a.initModules(context.Background())
	defer a.modules.shutdown()
	var salas *moduleState
	for _, s := range a.modules.all {
		if s.manifest.ID == "rooms" {
			salas = s
		}
	}
	if salas == nil || !salas.started {
		t.Fatalf("modulo rooms no arranco: %+v", salas)
	}
	if salas.mod.Page() != "/modules/rooms" {
		t.Fatalf("pagina rooms: %s", salas.mod.Page())
	}
	names := map[string]bool{}
	for _, d := range a.moduleToolDefs() {
		names[d["name"].(string)] = true
	}
	for _, want := range []string{"room_join", "room_sync", "room_post", "room_clear", "room_memory_get", "room_memory_set"} {
		if !names[want] {
			t.Fatalf("falta %s en tools/list de modulos: %v", want, names)
		}
	}
	// Nunca en el sidebar.
	nav := a.nav(mustRequest(t, "/modules"))
	if strings.Contains(nav, `href="/modules/rooms"`) {
		t.Fatal("Salas aparece en el sidebar")
	}
}

func mustRequest(t *testing.T, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequest("GET", path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
