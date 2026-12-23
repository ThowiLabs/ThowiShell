package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MCP Streamable HTTP (JSON-RPC 2.0, sin estado): initialize, ping,
// tools/list y tools/call. Todo como root, sin scopes ni niveles.

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

func rpcResult(w http.ResponseWriter, id json.RawMessage, result any) {
	writeJSON(w, http.StatusOK, map[string]any{"jsonrpc": "2.0", "id": id, "result": result})
}

func rpcError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	writeJSON(w, http.StatusOK, map[string]any{
		"jsonrpc": "2.0", "id": id,
		"error": map[string]any{"code": code, "message": msg},
	})
}

var protocolVersions = map[string]bool{
	"2025-11-25": true, "2025-06-18": true, "2025-03-26": true, "2024-11-05": true,
}

func (a *app) mcp(w http.ResponseWriter, r *http.Request) {
	tok := bearerToken(r)
	if tok == "" || !a.store.validBearer(tok) {
		w.Header().Set("WWW-Authenticate",
			fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource"`, a.origin(r)))
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_token"})
		return
	}
	var req rpcRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&req); err != nil {
		rpcError(w, nil, -32700, "parse error")
		return
	}
	if len(req.ID) == 0 { // notificacion
		w.WriteHeader(http.StatusAccepted)
		return
	}
	switch req.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(req.Params, &p)
		version := p.ProtocolVersion
		if !protocolVersions[version] {
			version = "2025-06-18"
		}
		w.Header().Set("Mcp-Session-Id", randToken(16))
		rpcResult(w, req.ID, map[string]any{
			"protocolVersion": version,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "thowishell", "version": "0.1.0"},
		})
	case "ping":
		rpcResult(w, req.ID, map[string]any{})
	case "tools/list":
		rpcResult(w, req.ID, map[string]any{"tools": toolDefs()})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			rpcError(w, req.ID, -32602, "invalid params")
			return
		}
		text, isErr := a.callTool(p.Name, p.Arguments)
		rpcResult(w, req.ID, map[string]any{
			"content": []map[string]any{{"type": "text", "text": text}},
			"isError": isErr,
		})
	default:
		rpcError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func toolDefs() []map[string]any {
	obj := func(props map[string]any, required ...string) map[string]any {
		m := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			m["required"] = required
		}
		return m
	}
	str := map[string]any{"type": "string"}
	num := map[string]any{"type": "integer"}
	return []map[string]any{
		{"name": "exec", "description": "Ejecuta un comando bash como root y devuelve salida y codigo de salida.",
			"inputSchema": obj(map[string]any{"command": str, "cwd": str, "timeout_seconds": num}, "command")},
		{"name": "read_file", "description": "Lee un archivo de texto.",
			"inputSchema": obj(map[string]any{"path": str, "max_bytes": num}, "path")},
		{"name": "write_file", "description": "Escribe un archivo de texto, creando directorios padre si faltan.",
			"inputSchema": obj(map[string]any{"path": str, "content": str}, "path", "content")},
		{"name": "list_dir", "description": "Lista un directorio con tipo y tamano.",
			"inputSchema": obj(map[string]any{"path": str}, "path")},
		{"name": "tunnel_create", "description": "Publica un puerto local con un tunel Gradio y devuelve su URL publica gradio.live. El servicio local debe estar escuchando ya.",
			"inputSchema": obj(map[string]any{"port": num, "name": str}, "port")},
		{"name": "tunnel_list", "description": "Lista los tuneles Gradio con id, puerto, URL publica y estado.",
			"inputSchema": obj(map[string]any{})},
		{"name": "tunnel_stop", "description": "Detiene un tunel Gradio por id. La fila se conserva y puede reactivarse desde el panel.",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
	}
}

const maxOutput = 100 << 10

func capOutput(s string) string {
	if len(s) > maxOutput {
		return s[:maxOutput] + "\n[truncado]"
	}
	return s
}

// shellEnv lista blanca: nunca heredar secretos del proceso.
func shellEnv() []string {
	env := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "TERM=xterm-256color", "LANG=C.UTF-8"}
	if home, err := os.UserHomeDir(); err == nil {
		env = append(env, "HOME="+home)
	}
	if u := os.Getenv("USER"); u != "" {
		env = append(env, "USER="+u)
	}
	return env
}

func (a *app) callTool(name string, raw json.RawMessage) (string, bool) {
	switch name {
	case "exec":
		var a struct {
			Command string `json:"command"`
			Cwd     string `json:"cwd"`
			Timeout int    `json:"timeout_seconds"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || strings.TrimSpace(a.Command) == "" {
			return "command es obligatorio", true
		}
		timeout := a.Timeout
		if timeout <= 0 {
			timeout = 60
		}
		if timeout > 300 {
			timeout = 300
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "/bin/bash", "-lc", a.Command)
		cmd.Env = shellEnv()
		if a.Cwd != "" {
			cmd.Dir = a.Cwd
		}
		out, err := cmd.CombinedOutput()
		text := capOutput(string(out))
		if ctx.Err() == context.DeadlineExceeded {
			return text + fmt.Sprintf("\n[timeout tras %ds]", timeout), true
		}
		if err != nil {
			if ee, ok := err.(*exec.ExitError); ok {
				return text + fmt.Sprintf("\n[exit %d]", ee.ExitCode()), false
			}
			return text + "\n" + err.Error(), true
		}
		return text, false
	case "read_file":
		var a struct {
			Path     string `json:"path"`
			MaxBytes int    `json:"max_bytes"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || a.Path == "" {
			return "path es obligatorio", true
		}
		max := a.MaxBytes
		if max <= 0 || max > 5<<20 {
			max = 256 << 10
		}
		f, err := os.Open(a.Path)
		if err != nil {
			return err.Error(), true
		}
		defer f.Close()
		buf := make([]byte, max+1)
		n, _ := f.Read(buf)
		text := string(buf[:n])
		if n > max {
			text = text[:max] + "\n[truncado]"
		}
		return text, false
	case "write_file":
		var a struct {
			Path    string `json:"path"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || a.Path == "" {
			return "path es obligatorio", true
		}
		if len(a.Content) > 5<<20 {
			return "contenido demasiado grande (max 5 MiB)", true
		}
		if dir := filepath.Dir(a.Path); dir != "" {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err.Error(), true
			}
		}
		if err := os.WriteFile(a.Path, []byte(a.Content), 0o644); err != nil {
			return err.Error(), true
		}
		return fmt.Sprintf("escritos %d bytes en %s", len(a.Content), a.Path), false
	case "list_dir":
		var a struct {
			Path string `json:"path"`
		}
		if err := json.Unmarshal(raw, &a); err != nil || a.Path == "" {
			return "path es obligatorio", true
		}
		entries, err := os.ReadDir(a.Path)
		if err != nil {
			return err.Error(), true
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		var b strings.Builder
		for _, e := range entries {
			kind := "file"
			size := int64(0)
			if e.IsDir() {
				kind = "dir"
			} else if info, err := e.Info(); err == nil {
				size = info.Size()
			}
			fmt.Fprintf(&b, "%s\t%s\t%d\n", kind, e.Name(), size)
		}
		return capOutput(b.String()), false
	case "tunnel_create":
		var args struct {
			Port int    `json:"port"`
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &args); err != nil || args.Port == 0 {
			return "port es obligatorio", true
		}
		row, err := a.tm().create(args.Name, args.Port)
		if err != nil {
			return err.Error(), true
		}
		out, _ := json.Marshal(row)
		return string(out), false
	case "tunnel_list":
		out, _ := json.Marshal(a.tm().list())
		return string(out), false
	case "tunnel_stop":
		var args struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
			return "id es obligatorio", true
		}
		if _, err := a.store.tunnelByID(args.ID); err != nil {
			return fmt.Sprintf("tunel %d no existe", args.ID), true
		}
		a.tm().stop(args.ID, false)
		return fmt.Sprintf("tunel %d detenido", args.ID), false
	default:
		return "herramienta desconocida: " + name, true
	}
}
