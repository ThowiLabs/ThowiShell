package main

import (
	"bytes"
	"testing"
)

// Tarjetas Skills de altura fija y modal de archivo a casi todo el
// viewport (Visualizar/Editar aprovechan ancho y alto).
func TestSkillsCSS(t *testing.T) {
	for _, esperado := range []string{
		".skill-grid{grid-auto-rows:1fr}",
		"-webkit-line-clamp:3",
		"height:calc(13px*1.45*3)",
		"#modal-skill-archivo{padding:12px}",
		"#modal-skill-archivo .dialog{width:100%;height:calc(100dvh - 24px)",
		"#modal-skill-archivo .skill-file-view{flex:1",
		"#modal-skill-archivo .skill-editor{flex:1",
		".skill-file-open:hover{color:var(--primary);text-decoration:none}",
	} {
		if !bytes.Contains(appCSS, []byte(esperado)) {
			t.Fatalf("app.css sin %q", esperado)
		}
	}
}
