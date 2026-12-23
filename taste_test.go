package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTasteGetCombinaGlobalYProyecto(t *testing.T) {
	a, _ := testApp(t)
	if _, _, err := a.tasteLearnGlobal("Commits en espanol", "panel"); err != nil {
		t.Fatal(err)
	}
	proj := t.TempDir()
	if _, created, err := tasteLearnProject(proj, "Botones con icono, sin textos largos", "ChatGPT"); err != nil || !created {
		t.Fatalf("learn proyecto: %v %v", created, err)
	}
	_ = os.WriteFile(filepath.Join(proj, "DESIGN.md"), []byte("# Diseno\nMinimalista."), 0o644)
	out, isErr := a.toolTasteGet(json.RawMessage(`{"project":` + tasteQuoteJSON(proj) + `}`))
	if isErr {
		t.Fatal(out)
	}
	var got struct {
		Global   []tastePref      `json:"global"`
		Project  []tastePref      `json:"project_taste"`
		Combined []tastePref      `json:"combined"`
		Refs     []map[string]any `json:"references"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Global) != 1 || len(got.Project) != 1 || len(got.Combined) != 2 {
		t.Fatalf("combinado inesperado: %s", out)
	}
	if got.Combined[0].Scope != "project" {
		t.Fatal("el proyecto debe ir primero (gana en conflicto)")
	}
	if len(got.Refs) != 1 || !strings.Contains(got.Refs[0]["path"].(string), "DESIGN.md") {
		t.Fatalf("referencias: %s", out)
	}
}

func tasteQuoteJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestTasteLearnDedupeYCreaArchivo(t *testing.T) {
	proj := t.TempDir()
	p, created, err := tasteLearnProject(proj, "Siempre Go sin CGO", "Claude")
	if err != nil || !created || p.ID != 1 {
		t.Fatalf("primera: %+v %v %v", p, created, err)
	}
	if _, err := os.Stat(filepath.Join(proj, ".thowishell", "taste.md")); err != nil {
		t.Fatal("debe crear .thowishell/taste.md")
	}
	// Parecida (acentos/mayusculas/puntuacion): no duplica.
	_, created, err = tasteLearnProject(proj, "siempre go, sin cgo.", "ChatGPT")
	if err != nil || created {
		t.Fatalf("dedupe fallo: %v %v", created, err)
	}
	if prefs := tasteProjectPrefs(proj); len(prefs) != 1 || prefs[0].Source != "Claude" || prefs[0].Date == "" {
		t.Fatalf("prefs: %+v", prefs)
	}
	// Global tambien deduplica.
	a, _ := testApp(t)
	_, c1, _ := a.tasteLearnGlobal("Diseno minimalista", "panel")
	_, c2, _ := a.tasteLearnGlobal("diseno minimalista!", "ChatGPT")
	if !c1 || c2 || len(a.tasteGlobal()) != 1 {
		t.Fatal("dedupe global fallo")
	}
}

func TestTasteForget(t *testing.T) {
	a, _ := testApp(t)
	proj := t.TempDir()
	_, _, _ = tasteLearnProject(proj, "Usar pnpm", "x")
	_, _, _ = tasteLearnProject(proj, "Commits en espanol", "x")
	out, isErr := a.toolTasteForget(json.RawMessage(`{"scope":"project","project":` + tasteQuoteJSON(proj) + `,"text":"pnpm"}`))
	if isErr {
		t.Fatal(out)
	}
	if prefs := tasteProjectPrefs(proj); len(prefs) != 1 || prefs[0].Text != "Commits en espanol" {
		t.Fatalf("tras forget: %+v", prefs)
	}
	p, _, _ := a.tasteLearnGlobal("Global uno", "panel")
	raw, _ := json.Marshal(map[string]any{"scope": "global", "id": p.ID})
	if out, isErr := a.toolTasteForget(raw); isErr {
		t.Fatal(out)
	}
	if len(a.tasteGlobal()) != 0 {
		t.Fatal("global debe quedar vacio")
	}
}

func TestTasteDescripcionesObligacion(t *testing.T) {
	defs := toolDefs()
	if len(defs) != 41 {
		t.Fatalf("esperaba 41 herramientas, hay %d", len(defs))
	}
	byName := map[string]string{}
	for _, d := range defs {
		byName[d["name"].(string)] = d["description"].(string)
	}
	for _, name := range []string{"write", "edit", "apply_patch", "shell", "taste_get"} {
		if !strings.Contains(byName[name], "taste_get") || !strings.Contains(byName[name], "OBLIGATORIO") {
			t.Fatalf("%s sin obligacion taste: %s", name, byName[name])
		}
	}
	for _, name := range []string{"taste_get", "taste_learn", "taste_forget"} {
		if byName[name] == "" {
			t.Fatalf("falta herramienta %s", name)
		}
	}
}

func TestTasteParseoManual(t *testing.T) {
	prefs := parseTasteMD("# Taste\n\n- [2026-12-23] Una (via ChatGPT)\n* Otra manual\ntexto suelto\n- \n")
	if len(prefs) != 2 || prefs[0].Text != "Una" || prefs[0].Source != "ChatGPT" || prefs[1].Text != "Otra manual" {
		t.Fatalf("parseo: %+v", prefs)
	}
}

func TestTasteGetBusqueda(t *testing.T) {
	a, _ := testApp(t)
	for _, txt := range []string{
		"Scrollbar global del sidebar, invisible en reposo",
		"Commits en español",
		"Botones de copiar con palomita temporal",
	} {
		if _, _, err := a.tasteLearnGlobal(txt, "panel"); err != nil {
			t.Fatal(err)
		}
	}
	proj := t.TempDir()
	if _, _, err := tasteLearnProject(proj, "Sidebar redimensionable arrastrando el borde", "x"); err != nil {
		t.Fatal(err)
	}
	get := func(query string) (combined []tastePref, total int, out string) {
		raw, _ := json.Marshal(map[string]any{"project": proj, "query": query})
		o, isErr := a.toolTasteGet(raw)
		if isErr {
			t.Fatal(o)
		}
		var got struct {
			Combined []tastePref `json:"combined"`
			Total    int         `json:"total"`
		}
		if err := json.Unmarshal([]byte(o), &got); err != nil {
			t.Fatal(err)
		}
		return got.Combined, got.Total, o
	}
	// Una palabra: global + proyecto, proyecto primero.
	combined, total, _ := get("sidebar")
	if total != 2 || len(combined) != 2 || combined[0].Scope != "project" {
		t.Fatalf("sidebar: total=%d combined=%+v", total, combined)
	}
	// Sin acentos ni mayusculas.
	if combined, total, _ = get("ESPANOL"); total != 1 || !strings.Contains(combined[0].Text, "español") {
		t.Fatalf("espanol: total=%d %+v", total, combined)
	}
	// Varias palabras: todas deben coincidir.
	if _, total, _ = get("sidebar invisible"); total != 1 {
		t.Fatalf("sidebar invisible: total=%d", total)
	}
	if _, total, _ = get("sidebar palomita"); total != 0 {
		t.Fatalf("sin coincidencias: total=%d", total)
	}
	// Sin query: todo, como antes.
	raw, _ := json.Marshal(map[string]any{"project": proj})
	out, isErr := a.toolTasteGet(raw)
	if isErr || !strings.Contains(out, "palomita") || !strings.Contains(out, "redimensionable") {
		t.Fatalf("sin query debe devolver todo: %s", out)
	}
}
