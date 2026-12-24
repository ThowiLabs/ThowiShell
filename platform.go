package main

// Capa de plataforma: shell por defecto, entorno y abstraccion de PTY
// para que ThowiShell funcione igual en Linux y Windows. La terminal
// (terminal.go) y la herramienta shell (mcp.go) no saben de SO: piden
// una shell y un ptyProc. Lo especifico vive en platform_linux.go
// (PTY clasico), platform_windows.go (ConPTY) y platform_other.go.

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

// ptyProc es una shell interactiva sobre un pseudoterminal: PTY en
// Linux, ConPTY en Windows. La resiliencia de terminal.go (sesion,
// replay por offset, reconexion) trabaja solo contra esta interfaz.
type ptyProc interface {
	io.Reader
	io.Writer
	Resize(cols, rows int) error
	Pid() int // pid de la shell
	Wait() error
	Kill() error
	Close() error
	// finish se llama tras Wait: en Windows cierra el ConPTY para
	// desbloquear la lectura; en Linux no hace falta.
	finish()
}

// shellSpec es la shell elegida: ejecutable y argumentos prefijo de
// SHELL_CMD si el usuario la configuro.
type shellSpec struct {
	Path   string
	Prefix []string
	Custom bool
}

func (s shellSpec) base() string {
	// Sin filepath.Base: debe entender rutas Windows y Linux igual.
	b := s.Path
	if i := strings.LastIndexAny(b, `/\`); i >= 0 {
		b = b[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(b), ".exe")
}

// splitCommandLine parte SHELL_CMD respetando comillas simples y
// dobles, para rutas con espacios: "C:\Program Files\...\pwsh.exe" -NoLogo
func splitCommandLine(s string) []string {
	var out []string
	var cur strings.Builder
	var quote rune
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
	}
	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			} else {
				cur.WriteRune(r)
			}
		case r == '"' || r == '\'':
			quote = r
		case r == ' ' || r == '\t':
			flush()
		default:
			cur.WriteRune(r)
		}
	}
	flush()
	return out
}

// resolveShell elige la shell: SHELL_CMD si esta definida; si no, en
// Windows pwsh > powershell > cmd y en Linux bash > sh, como Gopencode.
func resolveShell(custom string) shellSpec {
	if parts := splitCommandLine(custom); len(parts) > 0 {
		path := parts[0]
		if !strings.ContainsRune(path, filepath.Separator) {
			if p, err := exec.LookPath(path); err == nil {
				path = p
			}
		}
		return shellSpec{Path: path, Prefix: parts[1:], Custom: true}
	}
	var candidates []string
	if runtime.GOOS == "windows" {
		sysRoot := os.Getenv("SystemRoot")
		if sysRoot == "" {
			sysRoot = `C:\Windows`
		}
		candidates = []string{
			"pwsh.exe",
			"powershell.exe",
			filepath.Join(sysRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe"),
			"cmd.exe",
			filepath.Join(sysRoot, "System32", "cmd.exe"),
		}
	} else {
		candidates = []string{"/bin/bash", "/usr/bin/bash", "bash", "/bin/sh", "sh"}
	}
	for _, c := range candidates {
		if strings.ContainsRune(c, filepath.Separator) {
			if _, err := os.Stat(c); err == nil {
				return shellSpec{Path: c}
			}
			continue
		}
		if p, err := exec.LookPath(c); err == nil {
			return shellSpec{Path: p}
		}
	}
	if runtime.GOOS == "windows" {
		return shellSpec{Path: "cmd.exe"}
	}
	return shellSpec{Path: "/bin/sh"}
}

// interactiveArgs: argumentos para la terminal web. Con SHELL_CMD se
// usa tal cual lo configuro el usuario.
func (s shellSpec) interactiveArgs() []string {
	if s.Custom {
		return s.Prefix
	}
	switch s.base() {
	case "bash", "zsh", "sh":
		return []string{"-l"}
	case "powershell", "pwsh":
		return []string{"-NoLogo", "-NoProfile"}
	}
	return nil
}

// oneShotArgs: argumentos para ejecutar un comando y salir
// (herramienta MCP shell).
func (s shellSpec) oneShotArgs(command string) []string {
	args := append([]string{}, s.Prefix...)
	switch s.base() {
	case "powershell", "pwsh":
		if !s.Custom {
			args = append(args, "-NoLogo", "-NoProfile")
		}
		return append(args, "-Command", command)
	case "cmd":
		return append(args, "/C", command)
	case "bash", "zsh", "sh":
		if s.Custom {
			return append(args, "-c", command)
		}
		return append(args, "-lc", command)
	}
	// Shell desconocida configurada por el usuario: el comando va
	// como ultimo argumento.
	return append(args, command)
}

// baseEnv es la lista blanca de entorno para shells: nunca hereda
// secretos ni variables del proceso servidor.
func baseEnv(term bool) []string {
	env := []string{}
	if term {
		env = append(env, "TERM=xterm-256color", "COLORTERM=truecolor")
	}
	if runtime.GOOS == "windows" {
		keys := []string{"PATH", "SystemRoot", "SystemDrive", "windir", "ComSpec", "PATHEXT",
			"TEMP", "TMP", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "USERNAME",
			"USERDOMAIN", "COMPUTERNAME", "APPDATA", "LOCALAPPDATA", "ProgramFiles",
			"ProgramFiles(x86)", "ProgramW6432", "CommonProgramFiles",
			"CommonProgramFiles(x86)", "CommonProgramW6432", "ProgramData",
			"ALLUSERSPROFILE", "PUBLIC", "DriverData", "OS", "PSModulePath",
			"NUMBER_OF_PROCESSORS", "PROCESSOR_ARCHITECTURE",
			"PROCESSOR_LEVEL", "PROCESSOR_REVISION"}
		for _, k := range keys {
			if v := os.Getenv(k); v != "" {
				// Como LocalSystem el perfil es systemprofile: no
				// heredar esa ruta, abajo va la del usuario real.
				if (k == "USERPROFILE" || k == "HOMEPATH") && strings.Contains(strings.ToLower(v), "systemprofile") {
					continue
				}
				env = append(env, k+"="+v)
			}
		}
		if up := os.Getenv("USERPROFILE"); up == "" || strings.Contains(strings.ToLower(up), "systemprofile") {
			env = append(env, "USERPROFILE="+defaultTermCwd())
		}
		if os.Getenv("SystemRoot") == "" {
			env = append(env, `SystemRoot=C:\Windows`, `windir=C:\Windows`)
		}
		if os.Getenv("PATHEXT") == "" {
			env = append(env, "PATHEXT=.COM;.EXE;.BAT;.CMD")
		}
		env = append(env, "HOME="+defaultTermCwd())
		return env
	}
	path := os.Getenv("PATH")
	if path == "" {
		path = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}
	env = append(env, "PATH="+path, "LANG=C.UTF-8")
	for _, k := range []string{"HOME", "USER", "LOGNAME", "LC_ALL", "TZ"} {
		if v := os.Getenv(k); v != "" {
			env = append(env, k+"="+v)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && os.Getenv("HOME") == "" {
		env = append(env, "HOME="+home)
	}
	return env
}

// sortEnv ordena K=V por nombre sin distinguir mayusculas: el
// bloque de entorno de CreateProcess en Windows debe ir ordenado.
func sortEnv(env []string) []string {
	out := append([]string{}, env...)
	sort.SliceStable(out, func(i, j int) bool {
		ki, _, _ := strings.Cut(out[i], "=")
		kj, _, _ := strings.Cut(out[j], "=")
		return strings.ToUpper(ki) < strings.ToUpper(kj)
	})
	return out
}

// mergeEnv une listas K=V sin duplicados: la ultima gana (los
// secretos inyectados pisan cualquier variable de la lista blanca).
// En Windows los nombres no distinguen mayusculas.
func mergeEnv(lists ...[]string) []string {
	seen := map[string]int{}
	var out []string
	for _, list := range lists {
		for _, kv := range list {
			k, _, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			key := k
			if runtime.GOOS == "windows" {
				key = strings.ToUpper(key)
			}
			if i, dup := seen[key]; dup {
				out[i] = kv
			} else {
				seen[key] = len(out)
				out = append(out, kv)
			}
		}
	}
	return out
}
