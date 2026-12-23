package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testAppURL(t *testing.T) (*app, string) {
	t.Helper()
	a, srv := testApp(t)
	a.cfg.AppURL = srv.URL
	return a, srv.URL
}

func TestApplyPatch(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("uno\ndos\ntres\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	nuevo := filepath.Join(dir, "sub", "b.txt")
	borrar := filepath.Join(dir, "c.txt")
	_ = os.WriteFile(borrar, []byte("adios\n"), 0o644)
	patch := fmt.Sprintf(`--- a/%s
+++ b/%s
@@ -1,3 +1,3 @@
 uno
-dos
+DOS
 tres
--- /dev/null
+++ b/%s
@@ -0,0 +1,2 @@
+hola
+mundo
--- a/%s
+++ /dev/null
@@ -1 +0,0 @@
-adios
`, file, file, nuevo, borrar)
	raw, _ := json.Marshal(map[string]string{"patch": patch})
	out, isErr := toolApplyPatch(raw)
	if isErr {
		t.Fatalf("apply_patch: %s", out)
	}
	if data, _ := os.ReadFile(file); string(data) != "uno\nDOS\ntres\n" {
		t.Fatalf("modificado mal: %q", data)
	}
	if data, _ := os.ReadFile(nuevo); string(data) != "hola\nmundo\n" {
		t.Fatalf("creado mal: %q", data)
	}
	if _, err := os.Stat(borrar); !os.IsNotExist(err) {
		t.Fatal("no borro")
	}
	// Todo o nada: segundo archivo no aplica, el primero no se toca.
	malo := fmt.Sprintf(`--- a/%s
+++ b/%s
@@ -1,3 +1,3 @@
 uno
-DOS
+2
 tres
--- a/%s
+++ b/%s
@@ -1 +1 @@
-no-existe
+x
`, file, file, nuevo, nuevo)
	raw, _ = json.Marshal(map[string]string{"patch": malo})
	if _, isErr := toolApplyPatch(raw); !isErr {
		t.Fatal("debio fallar")
	}
	if data, _ := os.ReadFile(file); string(data) != "uno\nDOS\ntres\n" {
		t.Fatalf("aplico a medias: %q", data)
	}
}

func TestReadSections(t *testing.T) {
	file := filepath.Join(t.TempDir(), "lineas.txt")
	var b strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&b, "linea %d\n", i)
	}
	_ = os.WriteFile(file, []byte(b.String()), 0o644)
	raw, _ := json.Marshal(map[string]any{"path": file, "offset": 3, "limit": 2})
	out, isErr := toolRead(raw)
	if isErr || !strings.Contains(out, "3|linea 3") || !strings.Contains(out, "4|linea 4") ||
		strings.Contains(out, "linea 5") || !strings.Contains(out, "offset=5") {
		t.Fatalf("read por secciones: %q", out)
	}
	raw, _ = json.Marshal(map[string]any{"path": filepath.Dir(file)})
	if out, isErr = toolRead(raw); isErr || !strings.Contains(out, "lineas.txt") {
		t.Fatalf("read directorio: %q", out)
	}
}

func TestGPUInfoSinGPU(t *testing.T) {
	out, isErr := toolGPUInfo()
	if isErr {
		t.Fatalf("gpu_info no debe fallar: %s", out)
	}
	var report map[string]any
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("gpu_info no es JSON: %v", err)
	}
	for _, key := range []string{"gpu_detectada", "entorno", "comandos", "dispositivos", "librerias", "python_torch", "pistas"} {
		if _, ok := report[key]; !ok {
			t.Fatalf("falta %s en %s", key, out)
		}
	}
}

func TestDownloadFlow(t *testing.T) {
	a, base := testAppURL(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "hola.txt")
	_ = os.WriteFile(file, []byte("contenido-descargable"), 0o644)
	row, url, err := a.createDownload(file, 48) // clamp 24 h
	if err != nil {
		t.Fatal(err)
	}
	if row.Expires > time.Now().Add(24*time.Hour+time.Minute).Unix() {
		t.Fatal("ttl no limitado a 24 h")
	}
	if !strings.HasPrefix(url, base+"/download/") {
		t.Fatalf("url: %s", url)
	}
	// Descargar dos veces: el enlace no muere.
	for i := 0; i < 2; i++ {
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != 200 || string(body) != "contenido-descargable" {
			t.Fatalf("descarga %d: %d %q", i, resp.StatusCode, body)
		}
		if !strings.Contains(resp.Header.Get("Content-Disposition"), "hola.txt") {
			t.Fatalf("sin attachment: %v", resp.Header)
		}
	}
	// Range.
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Range", "bytes=0-3")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent || string(body) != "cont" {
		t.Fatalf("range: %d %q", resp.StatusCode, body)
	}
	rows := a.listDownloads()
	if len(rows) != 1 || rows[0].Downloads != 3 || rows[0].Status != "activo" {
		t.Fatalf("list: %+v", rows)
	}
	// Panel puede reconstruir la URL; MCP list no la lleva (struct sin url).
	if a.downloadURL(rows[0]) != url {
		t.Fatal("panel no reconstruye la URL")
	}
	// Revocar: 410.
	if !a.revokeDownload(row.ID) {
		t.Fatal("revoke")
	}
	resp, _ = http.Get(url)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("revocado debe dar 410: %d", resp.StatusCode)
	}
	// Expirado: 410.
	_, url2, err := a.createDownload(file, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = a.store.db.Exec(`UPDATE downloads SET expires=? WHERE expires>?`, time.Now().Unix()-1, time.Now().Unix())
	resp, _ = http.Get(url2)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("expirado debe dar 410: %d", resp.StatusCode)
	}
	// >2 GiB rechazado (sparse, no ocupa disco).
	big := filepath.Join(dir, "grande.bin")
	f, _ := os.Create(big)
	_ = f.Truncate(downloadMax + 1)
	f.Close()
	if _, _, err := a.createDownload(big, 1); err == nil {
		t.Fatal("debio rechazar >2 GiB")
	}
}

func TestUploadYQuestion(t *testing.T) {
	a, _ := testAppURL(t)
	dir := t.TempDir()
	dest := filepath.Join(dir, "sub", "subido.txt")
	raw, _ := json.Marshal(map[string]string{"path": dest, "description": "prueba"})
	out, isErr := a.toolRequestUpload(raw)
	if isErr {
		t.Fatal(out)
	}
	var up struct {
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(out), &up)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, _ := mw.CreateFormFile("file", "x.txt")
	_, _ = part.Write([]byte("datos-subidos"))
	mw.Close()
	resp, err := http.Post(up.URL, mw.FormDataContentType(), &buf)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("upload: %d", resp.StatusCode)
	}
	if data, _ := os.ReadFile(dest); string(data) != "datos-subidos" {
		t.Fatalf("contenido: %q", data)
	}
	// Un solo uso.
	resp, _ = http.Get(up.URL)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("reuso debe dar 410: %d", resp.StatusCode)
	}

	raw, _ = json.Marshal(map[string]any{"question": "¿Seguimos?", "options": []string{"Si", "No"}})
	out, isErr = a.toolQuestion(raw)
	if isErr {
		t.Fatal(out)
	}
	var q struct {
		ID  int64  `json:"id"`
		URL string `json:"url"`
	}
	_ = json.Unmarshal([]byte(out), &q)
	resp, err = http.PostForm(q.URL, map[string][]string{"answer": {"Si"}})
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	raw, _ = json.Marshal(map[string]int64{"id": q.ID})
	out, isErr = a.toolQuestionResult(raw)
	if isErr || !strings.Contains(out, `"respuesta":"Si"`) || !strings.Contains(out, `"estado":"respondido"`) {
		t.Fatalf("question_result: %s", out)
	}
	resp, _ = http.Get(q.URL)
	resp.Body.Close()
	if resp.StatusCode != http.StatusGone {
		t.Fatalf("pregunta reusada debe dar 410: %d", resp.StatusCode)
	}
}
