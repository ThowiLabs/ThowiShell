package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSolicitudVencidaSeDescartaAlListar(t *testing.T) {
	a := testSecretsApp(t)
	// Enlace vencido.
	row, _ := a.createSecretRequest("HF_TOKEN", "", "temporal", 24, "")
	_, _, _ = a.issueFillToken(row.ID)
	_, _ = a.store.db.Exec(`UPDATE secrets SET fill_expires=? WHERE id=?`,
		time.Now().Add(-time.Minute).Unix(), row.ID)
	if got := a.listSecrets(); len(got) != 0 {
		t.Fatalf("vencida debe desaparecer al listar: %+v", got)
	}
	// Huerfana vieja sin enlace (limpieza antigua): tambien fuera.
	row, _ = a.createSecretRequest("VIEJA", "", "permanente", 0, "")
	_, _ = a.store.db.Exec(`UPDATE secrets SET created=? WHERE id=?`,
		time.Now().Add(-2*time.Hour).Unix(), row.ID)
	if got := a.listSecrets(); len(got) != 0 {
		t.Fatalf("huerfana vieja debe desaparecer: %+v", got)
	}
	// Pendiente vigente: se queda.
	row, _ = a.createSecretRequest("VIGENTE", "", "temporal", 24, "")
	_, _, _ = a.issueFillToken(row.ID)
	if got := a.listSecrets(); len(got) != 1 || got[0].Status != "pendiente" {
		t.Fatalf("vigente debe seguir: %+v", got)
	}
}

func TestNuevaSolicitudDescartaLaAnterior(t *testing.T) {
	a := testSecretsApp(t)
	primera, _ := a.createSecretRequest("HF_TOKEN", "primera", "temporal", 24, "nota vieja")
	tokenViejo, _, _ := a.issueFillToken(primera.ID)
	segunda, err := a.createSecretRequest("HF_TOKEN", "segunda", "temporal", 24, "")
	if err != nil {
		t.Fatal(err)
	}
	// SQLite puede reutilizar el id; lo que importa es que la
	// solicitud es la nueva (descripcion) y el enlace viejo murio.
	if segunda.Description != "segunda" {
		t.Fatalf("debe quedar la solicitud nueva: %+v", segunda)
	}
	if segunda.Note != "nota vieja" {
		t.Fatalf("sin nota nueva se conserva la anterior: %q", segunda.Note)
	}
	if _, _, ok := a.secretByFillToken(tokenViejo); ok {
		t.Fatal("el enlace de la solicitud descartada no debe valer")
	}
	got := a.listSecrets()
	if len(got) != 1 || got[0].Description != "segunda" {
		t.Fatalf("solo debe quedar la nueva: %+v", got)
	}
	// Con nota nueva, manda la nueva.
	tercera, _ := a.createSecretRequest("HF_TOKEN", "", "temporal", 24, "nota nueva")
	if tercera.Note != "nota nueva" {
		t.Fatalf("nota nueva: %q", tercera.Note)
	}
	// Guardado: pedir de nuevo sigue siendo error.
	if err := a.saveSecret(tercera.ID, "HF_TOKEN", "temporal", "", "valor"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.createSecretRequest("HF_TOKEN", "", "temporal", 24, ""); err == nil {
		t.Fatal("con secreto guardado debe fallar")
	}
}

func TestNotaDeSecreto(t *testing.T) {
	a := testSecretsApp(t)
	row, _ := a.createSecretRequest("HF_TOKEN", "", "permanente", 0, "cuenta de Yahir, modelos")
	// Visible en secret_list (MCP) sin valores.
	out, isErr := a.toolSecretList()
	if isErr || !strings.Contains(out, `"note":"cuenta de Yahir, modelos"`) {
		t.Fatalf("secret_list con nota: %s", out)
	}
	// Al llenar por URL la nota se conserva.
	token, _, _ := a.issueFillToken(row.ID)
	if _, err := a.fillSecret(token, "HF_TOKEN", "hf_valor"); err != nil {
		t.Fatal(err)
	}
	if got := a.listSecrets(); len(got) != 1 || got[0].Note != "cuenta de Yahir, modelos" {
		t.Fatalf("nota tras llenar: %+v", got)
	}
	// secret_note edita y borra.
	out, isErr = a.toolSecretNote(json.RawMessage(`{"name":"HF_TOKEN","note":"solo lectura"}`))
	if isErr || !strings.Contains(out, "solo lectura") {
		t.Fatalf("secret_note: %s", out)
	}
	if _, isErr := a.toolSecretNote(json.RawMessage(`{"name":"HF_TOKEN"}`)); !isErr {
		t.Fatal("secret_note sin note debe fallar")
	}
	if _, isErr := a.toolSecretNote(json.RawMessage(`{"name":"NO_EXISTE","note":"x"}`)); !isErr {
		t.Fatal("secret_note de inexistente debe fallar")
	}
	out, _ = a.toolSecretNote(json.RawMessage(`{"name":"HF_TOKEN","note":""}`))
	if strings.Contains(out, `"note"`) {
		t.Fatalf("nota borrada no debe salir: %s", out)
	}
	// Nota demasiado larga: error.
	larga := strings.Repeat("x", maxSecretNote+1)
	if _, err := a.setSecretNote("HF_TOKEN", larga); err == nil {
		t.Fatal("nota larga debe fallar")
	}
	// Panel: la nota y su modal salen en la pagina.
	if _, err := a.setSecretNote("HF_TOKEN", "nota del panel"); err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/secrets", nil)
	a.renderSecrets(rec, req, "", "", "")
	body := rec.Body.String()
	if !strings.Contains(body, "nota del panel") ||
		!strings.Contains(body, "modal-nota-") ||
		!strings.Contains(body, "/secrets/note/") {
		t.Fatal("el panel debe mostrar la nota y su modal")
	}
	if strings.Contains(body, "hf_valor") {
		t.Fatal("el panel nunca muestra el valor")
	}
}
