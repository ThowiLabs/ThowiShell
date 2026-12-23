package main

import (
	"strings"
	"testing"
)

func TestSplitCommandLine(t *testing.T) {
	got := splitCommandLine(`"C:\Program Files\PowerShell\7\pwsh.exe" -NoLogo`)
	if len(got) != 2 || got[0] != `C:\Program Files\PowerShell\7\pwsh.exe` || got[1] != "-NoLogo" {
		t.Fatalf("split: %q", got)
	}
	if got := splitCommandLine("  /bin/bash  -l "); len(got) != 2 || got[0] != "/bin/bash" {
		t.Fatalf("split simple: %q", got)
	}
	if got := splitCommandLine(""); len(got) != 0 {
		t.Fatalf("split vacio: %q", got)
	}
}

func TestShellArgsPorSistema(t *testing.T) {
	ps := shellSpec{Path: `C:\Windows\System32\WindowsPowerShell\v1.0\powershell.exe`}
	if args := ps.oneShotArgs("Get-Date"); strings.Join(args, " ") != "-NoLogo -NoProfile -Command Get-Date" {
		t.Fatalf("powershell one-shot: %q", args)
	}
	if args := ps.interactiveArgs(); strings.Join(args, " ") != "-NoLogo -NoProfile" {
		t.Fatalf("powershell interactivo: %q", args)
	}
	cmd := shellSpec{Path: `C:\Windows\System32\cmd.exe`}
	if args := cmd.oneShotArgs("dir"); strings.Join(args, " ") != "/C dir" {
		t.Fatalf("cmd one-shot: %q", args)
	}
	bash := shellSpec{Path: "/bin/bash"}
	if args := bash.oneShotArgs("ls"); strings.Join(args, " ") != "-lc ls" {
		t.Fatalf("bash one-shot: %q", args)
	}
	custom := resolveShell("/bin/zsh -f")
	if !custom.Custom || custom.base() != "zsh" {
		t.Fatalf("custom: %+v", custom)
	}
	if args := custom.oneShotArgs("ls"); strings.Join(args, " ") != "-f -c ls" {
		t.Fatalf("custom one-shot: %q", args)
	}
}

func TestMergeEnvSinDuplicados(t *testing.T) {
	env := mergeEnv([]string{"PATH=/a", "HOME=/home/x"}, []string{"PATH=/b", "HF_TOKEN=secreto"})
	joined := strings.Join(env, "\n")
	if strings.Count(joined, "PATH=") != 1 || !strings.Contains(joined, "PATH=/b") {
		t.Fatalf("merge: %q", env)
	}
	if !strings.Contains(joined, "HF_TOKEN=secreto") {
		t.Fatalf("merge secreto: %q", env)
	}
}

func TestSQLiteDSN(t *testing.T) {
	// Casos exactos: la ruta Windows debe llevar tres barras y la
	// unidad dentro de la ruta, nunca como autoridad (file://C:/...
	// es el bug "invalid uri authority: C:" reportado en Windows).
	cases := map[string]string{
		`C:\Users\Admin\Downloads\data\thowishell.db`: "file:///C:/Users/Admin/Downloads/data/thowishell.db?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29",
		`C:\Users\Admin\Mis datos á\thowishell.db`:    "file:///C:/Users/Admin/Mis%20datos%20%C3%A1/thowishell.db?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29",
		"/workdir/thowishell/data/thowishell.db":      "file:///workdir/thowishell/data/thowishell.db?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29",
		"/workdir/data con espacios/thowishell.db":    "file:///workdir/data%20con%20espacios/thowishell.db?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29",
		`\\servidor\recurso\thowishell.db`:            "file://servidor/recurso/thowishell.db?_pragma=busy_timeout%285000%29&_pragma=journal_mode%28WAL%29",
	}
	for in, want := range cases {
		if got := sqliteURI(strings.ReplaceAll(in, "\\", "/")); got != want {
			t.Errorf("sqliteURI(%q)\n got: %s\nwant: %s", in, got, want)
		}
	}
	dsn := sqliteDSN("data con espacios/thowishell.db")
	if !strings.HasPrefix(dsn, "file:///") || !strings.Contains(dsn, "data%20con%20espacios") ||
		!strings.Contains(dsn, "_pragma=journal_mode%28WAL%29") {
		t.Fatalf("dsn: %s", dsn)
	}
	if strings.Contains(dsn, "\\") {
		t.Fatalf("dsn con backslash: %s", dsn)
	}
}
