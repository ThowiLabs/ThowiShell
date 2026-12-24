package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/ThowiLabs/thowishell/modules/api"
)

type fakeModule struct {
	id       string
	startErr error
	panicOn  bool
	stopped  bool
}

func (f *fakeModule) Manifest() api.Manifest {
	return api.Manifest{ID: f.id, Name: "Fake " + f.id, Description: "de prueba", Version: "0.0.1"}
}
func (f *fakeModule) Start(ctx context.Context, core api.Core) error {
	if f.panicOn {
		panic("boom")
	}
	return f.startErr
}
func (f *fakeModule) Stop() error { f.stopped = true; return nil }
func (f *fakeModule) Tools() []api.Tool {
	return []api.Tool{{Name: f.id + "_hola", Description: "saluda",
		InputSchema: map[string]any{"type": "object"},
		Call:        func(json.RawMessage) (string, bool) { return "hola", false }}}
}
func (f *fakeModule) Routes() []api.Route {
	return []api.Route{{Method: "GET", Path: "/modules/" + f.id, Public: true,
		Handler: func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("pagina fake")) }}}
}
func (f *fakeModule) Page() string { return "/modules/" + f.id }

func appConModulos(t *testing.T, mods ...*fakeModule) *app {
	t.Helper()
	a, _ := testApp(t)
	mm := &moduleManager{app: a}
	a.modules = mm
	for _, m := range mods {
		st := &moduleState{mod: m, manifest: m.Manifest(), enabled: true}
		mm.all = append(mm.all, st)
		mm.start(context.Background(), st)
	}
	return a
}

func TestModuloActivoAportaHerramientaYRutaSinSidebar(t *testing.T) {
	a := appConModulos(t, &fakeModule{id: "fake"})
	defs := a.moduleToolDefs()
	if len(defs) != 1 || defs[0]["name"] != "fake_hola" {
		t.Fatalf("toolDefs de modulo: %v", defs)
	}
	out, isErr, ok := a.callModuleTool("fake_hola", json.RawMessage(`{}`))
	if !ok || isErr || out != "hola" {
		t.Fatalf("callModuleTool: %q %v %v", out, isErr, ok)
	}
	// En el sidebar solo va la entrada Modulos, nunca el modulo.
	nav := a.nav(httptest.NewRequest("GET", "/modules", nil))
	if !strings.Contains(nav, `href="/modules"`) || strings.Contains(nav, `href="/modules/fake"`) {
		t.Fatalf("sidebar con modulo o sin Modulos: %s", nav)
	}
	// La pagina Modulos lo muestra como tarjeta clicable.
	rec2 := httptest.NewRecorder()
	a.modulesPage(rec2, httptest.NewRequest("GET", "/modules", nil))
	body := rec2.Body.String()
	for _, want := range []string{"modules-grid", "module-card", "module-icon", "Fake fake", "de prueba",
		`href="/modules/fake"`, "Activo", "Desactivar"} {
		if !strings.Contains(body, want) {
			t.Fatalf("tarjeta de modulo sin %q: %s", want, body)
		}
	}
	rec := httptest.NewRecorder()
	a.moduleDispatch(rec, httptest.NewRequest("GET", "/modules/fake", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "pagina fake") {
		t.Fatalf("ruta de modulo: %d %s", rec.Code, rec.Body.String())
	}
}

func TestModuloDesactivadoDesaparece(t *testing.T) {
	fake := &fakeModule{id: "fake"}
	a := appConModulos(t, fake)
	st := a.modules.byID("fake")
	a.modules.mu.Lock()
	st.enabled = false
	a.modules.stop(st)
	a.modules.mu.Unlock()
	if !fake.stopped {
		t.Fatal("Stop no fue llamado al desactivar")
	}
	if defs := a.moduleToolDefs(); len(defs) != 0 {
		t.Fatalf("desactivado sigue en tools/list: %v", defs)
	}
	if _, _, ok := a.callModuleTool("fake_hola", json.RawMessage(`{}`)); ok {
		t.Fatal("desactivado sigue despachando herramientas")
	}
	rec2 := httptest.NewRecorder()
	a.modulesPage(rec2, httptest.NewRequest("GET", "/modules", nil))
	if strings.Contains(rec2.Body.String(), `href="/modules/fake"`) {
		t.Fatal("desactivado sigue enlazando a su pagina")
	}
	rec := httptest.NewRecorder()
	a.moduleDispatch(rec, httptest.NewRequest("GET", "/modules/fake", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("ruta de desactivado: %d, quiero 404", rec.Code)
	}
}

func TestModuloQueFallaAlArrancarNoTumbaElResto(t *testing.T) {
	a := appConModulos(t,
		&fakeModule{id: "roto", startErr: errors.New("sin red")},
		&fakeModule{id: "panico", panicOn: true},
		&fakeModule{id: "sano"})
	for _, id := range []string{"roto", "panico"} {
		st := a.modules.byID(id)
		if st.started || st.err == "" {
			t.Fatalf("%s deberia quedar desactivado con error: %+v", id, st)
		}
	}
	if defs := a.moduleToolDefs(); len(defs) != 1 || defs[0]["name"] != "sano_hola" {
		t.Fatalf("solo el sano aporta herramientas: %v", defs)
	}
}

func TestModulosRegistradosArrancan(t *testing.T) {
	a, _ := testApp(t)
	a.initModules(context.Background())
	defer a.modules.shutdown()
	for _, st := range a.modules.all {
		if !st.started {
			t.Fatalf("modulo %s no arranco: %s", st.manifest.ID, st.err)
		}
	}
	for _, d := range a.moduleToolDefs() {
		name := d["name"].(string)
		ok := false
		for _, st := range a.modules.all {
			if strings.HasPrefix(name, st.manifest.ID+"_") {
				ok = true
			}
			// ExactName (list_skills/skill_read) vale si no pisa el nucleo.
			for _, t := range st.mod.Tools() {
				if t.Name == name && t.ExactName {
					ok = true
				}
			}
		}
		if !ok {
			t.Fatalf("herramienta de modulo sin prefijo: %s", name)
		}
	}
}
