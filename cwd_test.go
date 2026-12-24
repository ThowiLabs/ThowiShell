package main

import (
	"os"
	"testing"
)

func TestDefaultTermCwdExiste(t *testing.T) {
	p := defaultTermCwd()
	if p == "" {
		t.Fatal("cwd por defecto vacio")
	}
	st, err := os.Stat(p)
	if err != nil || !st.IsDir() {
		t.Fatalf("cwd por defecto %q no es directorio: %v", p, err)
	}
}
