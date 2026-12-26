package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
	"2026-07-28": true, "2025-11-25": true, "2025-06-18": true, "2025-03-26": true, "2024-11-05": true,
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
			"capabilities":    a.moduleCapabilities(),
			"serverInfo":      map[string]any{"name": "thowishell", "title": a.appName(), "version": version},
			"instructions":    a.mcpInstructions(),
		})
	case "ping":
		res := map[string]any{}
		if alerts := a.guardianAlerts(); len(alerts) > 0 {
			res["guardian"] = alerts
		}
		rpcResult(w, req.ID, res)
	case "tools/list":
		res := map[string]any{"tools": append(toolDefs(), a.moduleToolDefs()...)}
		if alerts := a.guardianAlerts(); len(alerts) > 0 {
			res["guardian"] = alerts
		}
		rpcResult(w, req.ID, res)
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &p); err != nil {
			rpcError(w, req.ID, -32602, "invalid params")
			return
		}
		content, isErr := a.callToolAsClient(p.Name, p.Arguments,
			a.store.bearerIdentity(tok), a.store.bearerClientID(tok))
		res := map[string]any{"content": content, "isError": isErr}
		if alerts := a.guardianAlerts(); len(alerts) > 0 {
			res["guardian"] = alerts
		}
		rpcResult(w, req.ID, res)
	default:
		if resultado, rpcErr, ok := a.moduleMCPMethod(req.Method, req.Params); ok {
			if rpcErr != nil {
				rpcError(w, req.ID, rpcErr.Code, rpcErr.Message)
			} else {
				rpcResult(w, req.ID, resultado)
			}
			return
		}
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
	strList := map[string]any{"type": "array", "items": str}
	strMap := map[string]any{"type": "object", "additionalProperties": str}
	num := map[string]any{"type": "integer"}
	boolean := map[string]any{"type": "boolean"}
	return []map[string]any{
		{"name": "list", "description": "Lista un directorio con tipo y tamano; pattern filtra nombres con glob (ej. *.go).",
			"inputSchema": obj(map[string]any{"path": str, "pattern": str}, "path")},
		{"name": "read", "description": "Lee un archivo de texto con numeros de linea, por secciones: offset es la primera linea (1-based) y limit cuantas. Si path es un directorio, lo lista.",
			"inputSchema": obj(map[string]any{"path": str, "offset": num, "limit": num}, "path")},
		{"name": "write", "description": "Escribe un archivo de texto, creando directorios padre si faltan." + tasteObligation,
			"inputSchema": obj(map[string]any{"path": str, "content": str}, "path", "content")},
		{"name": "edit", "description": "Reemplaza old_text por new_text en un archivo; old_text debe aparecer exactamente una vez." + tasteObligation,
			"inputSchema": obj(map[string]any{"path": str, "old_text": str, "new_text": str}, "path", "old_text", "new_text")},
		{"name": "apply_patch", "description": "Aplica un diff unificado multi-archivo (crear, modificar, borrar). Todo o nada: si un hunk no aplica, no se toca ningun archivo." + tasteObligation,
			"inputSchema": obj(map[string]any{"patch": str}, "patch")},
		{"name": "glob", "description": "Lista archivos que coinciden con un patron glob; ** cruza directorios (ej. **/*.go).",
			"inputSchema": obj(map[string]any{"pattern": str, "path": str}, "pattern")},
		{"name": "grep", "description": "Busca en un archivo o directorio (recursivo, salta .git, node_modules y binarios). Regex por defecto; literal=true busca texto exacto. Devuelve archivo:linea:texto.",
			"inputSchema": obj(map[string]any{"pattern": str, "path": str, "literal": boolean, "max_results": num}, "pattern")},
		{"name": "shell", "description": "Ejecuta un comando en la shell del sistema (bash en Linux, PowerShell en Windows) con los privilegios del proceso y devuelve salida y codigo de salida. env_secrets inyecta secretos guardados como variables de entorno sin que veas su valor: usalos en el comando (bash: $HF_TOKEN, PowerShell: $env:HF_TOKEN) y NUNCA los imprimas. Con elevated:true ejecuta con permisos elevados si el acceso real del usuario lo permite (Linux: root o sudo, con sudo_secret si sudo pide contrasena; Windows: administrador o aviso UAC). Consulta elevated_info antes para saber si se puede y como; sin elevated nunca eleva." + tasteObligation,
			"inputSchema": obj(map[string]any{"command": str, "cwd": str, "timeout_seconds": num, "env_secrets": strList, "elevated": boolean, "sudo_secret": str}, "command")},
		{"name": "process_start", "description": "Arranca un comando en segundo plano que sigue corriendo tras la llamada y tras desconexiones (servidor, entrenamiento, watcher). Devuelve id y pid. Lee su salida con process_logs por offset, lista con process_list y deten con process_stop. Acepta env_secrets, elevated y sudo_secret igual que shell. Maximo 32 simultaneos.",
			"inputSchema": obj(map[string]any{"command": str, "cwd": str, "name": str, "env_secrets": strList, "elevated": boolean, "sudo_secret": str}, "command")},
		{"name": "process_list", "description": "Lista procesos en segundo plano: id, nombre, comando, pid, estado, exit_code, inicio, duracion y CPU/RAM si corre.",
			"inputSchema": obj(map[string]any{})},
		{"name": "process_logs", "description": "Salida combinada de un proceso en segundo plano con offsets absolutos: pasa offset=hasta de la llamada anterior para recibir solo lo nuevo sin repetir; sin offset devuelve la cola (tail bytes). Buffer en anillo de 2 MiB; truncado=true si el offset ya salio del buffer.",
			"inputSchema": obj(map[string]any{"id": num, "offset": num, "tail": num}, "id")},
		{"name": "process_stop", "description": "Detiene un proceso en segundo plano y su arbol: suave primero y forzado si no muere en 5 s; force=true mata ya.",
			"inputSchema": obj(map[string]any{"id": num, "force": boolean}, "id")},
		{"name": "process_remove", "description": "Elimina el registro y logs de un proceso ya terminado (los terminados se limpian solos a las 24 h).",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
		{"name": "elevated_info", "description": "Dice si shell con elevated:true puede elevar en esta maquina y como: ya_elevado, puede_elevar, metodo (root, sudo-sin-password, sudo-con-secreto, administrador, uac, ninguno), sudo_disponible, sudo_sin_password, es_admin_windows y detalle accionable.",
			"inputSchema": obj(map[string]any{})},
		{"name": "webfetch", "description": "GET a una URL http/https publica. format: markdown (defecto, conversion basica), text o html. Tope 200 KB. Por seguridad SSRF solo marca IPs publicas (localhost/LAN/metadata bloqueados, tambien en redirects); el usuario puede permitir internas con WEBFETCH_ALLOW_INTERNAL=1.",
			"inputSchema": obj(map[string]any{"url": str, "format": str, "max_bytes": num}, "url")},
		{"name": "share_file", "description": "Trae un archivo al cliente como bloque de contenido: imagen (png/jpg/gif/webp) como imagen, texto como recurso de texto y el resto como blob. Tope 10 MiB; para mas usa download_create.",
			"inputSchema": obj(map[string]any{"path": str}, "path")},
		{"name": "request_upload", "description": "Pide al usuario subir UN archivo sin iniciar sesion: devuelve una URL temporal con token de un solo uso (30 min; APP_URL o tunel Gradio propio que se detiene al subir o expirar). Se guarda en path destino creando directorios. Maximo 2 GiB en streaming.",
			"inputSchema": obj(map[string]any{"path": str, "description": str}, "path")},
		{"name": "question", "description": "Pregunta al usuario con una URL temporal sin login (30 min, un solo uso): options como botones y/o texto libre. Devuelve {id,url}; consulta la respuesta con question_result.",
			"inputSchema": obj(map[string]any{"question": str, "options": strList}, "question")},
		{"name": "question_result", "description": "Estado y respuesta de una pregunta creada con question.",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
		{"name": "gpu_info", "description": "Detecta GPU/CUDA por todas las vias (entorno, nvidia-smi y comandos en PATH y rutas conocidas, /dev/nvidia*, librerias, torch) y devuelve JSON con lo encontrado, lo que falta y pistas. No falla si no hay GPU.",
			"inputSchema": obj(map[string]any{})},
		{"name": "system_info", "description": "Hostname, SO/arquitectura, CPU, RAM, disco raiz y uptime.",
			"inputSchema": obj(map[string]any{})},
		{"name": "tunnel_create", "description": "Publica un puerto local con un tunel y devuelve su URL publica. provider: gradio (defecto, URL gradio.live estable al reiniciar), cloudflared (quick tunnel trycloudflare.com, URL nueva en cada arranque y sin SSE) o auto (prueba la salud de ambos, elige el sano y si el arranque falla prueba el otro; la respuesta trae el provider concreto que arranco). providers: lista de proveedores (ej. [\"gradio\",\"cloudflared\"]) para crear varios tuneles al mismo puerto como respaldo; devuelve una lista de tuneles. Usa provider o providers, no ambos. El servicio local debe estar escuchando ya. AVISO: la URL no lleva autenticacion anadida (quien la tenga entra al servicio) y el trafico HTTP pasa legible por el relay del proveedor; los puertos sensibles (SSH, bases de datos, Docker...) se deniegan. ttl_hours: caducidad del tunel (defecto 24 h o TUNNEL_TTL_HOURS; 0 = sin caducidad, solo si el usuario lo pide; maximo 720). Ajustes avanzados opcionales, persistidos y reaplicados al relanzar: http_host_header (Host que recibe la app local, ej. miapp.local), origin_https (el servicio local es HTTPS), no_tls_verify (no verificar el certificado del origen; implica origin_https) y extra_headers (objeto Nombre: valor con cabeceras fijas hacia la app; maximo 20, sin Host ni X-Forwarded-*). Con ajustes, un proxy local aplica Host/cabeceras/TLS para ambos proveedores.",
			"inputSchema": obj(map[string]any{"port": num, "name": str, "ttl_hours": num, "provider": str, "providers": strList, "http_host_header": str, "origin_https": boolean, "no_tls_verify": boolean, "extra_headers": strMap}, "port")},
		{"name": "tunnel_list", "description": "Lista los tuneles con id, puerto, provider (gradio o cloudflared), URL publica, estado y caducidad (expires, 0 = sin caducidad).",
			"inputSchema": obj(map[string]any{})},
		{"name": "tunnel_stop", "description": "Detiene un tunel por id. La fila se conserva y puede reactivarse desde el panel.",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
		{"name": "secret_request", "description": "Pide al usuario un dato sensible (token de HF, GitHub...) SIN verlo: devuelve una URL de llenado con token temporal de un solo uso (30 min, sin login; con APP_URL usa esa base y si no crea un tunel Gradio temporal que se detiene al guardar o expirar). Dale esa URL al usuario: ahi pega el valor y puede editar el nombre de la variable. Temporal expira en maximo 24 h; permanente queda cifrado con la clave del servidor y usable tras reiniciar sin iniciar sesion (los viejos de contrasena migran en el proximo login). note guarda una nota visible en secret_list y el panel (para que es el secreto). Si ya habia una solicitud pendiente para la misma variable, la anterior se descarta y su enlace deja de valer; sin llenar, la solicitud se descarta sola al expirar el enlace (30 min). Despues usa el secreto con shell y env_secrets, nunca lo imprimas.",
			"inputSchema": obj(map[string]any{"name": str, "description": str, "kind": str, "ttl_hours": num, "note": str}, "name")},
		{"name": "secret_list", "description": "Lista secretos y solicitudes pendientes: solo metadatos (nombre, tipo, estado, expiracion, nota), nunca valores. Las solicitudes vencidas sin llenar ya no aparecen: se descartan solas.",
			"inputSchema": obj(map[string]any{})},
		{"name": "secret_note", "description": "Edita la nota de un secreto o solicitud pendiente por nombre (note vacio la borra). La nota se ve en secret_list y en el panel; sirve para recordar para que es cada secreto. Nunca pongas el valor en la nota.",
			"inputSchema": obj(map[string]any{"name": str, "note": str}, "name", "note")},
		{"name": "secret_delete", "description": "Elimina un secreto o solicitud por nombre.",
			"inputSchema": obj(map[string]any{"name": str}, "name")},
		{"name": "download_create", "description": "Crea un enlace publico de descarga para un archivo de hasta 2 GiB: expira en ttl_hours (defecto y maximo 24), descargas ilimitadas hasta expirar (no muere al descargar), con Range para reanudar. Devuelve la URL completa (APP_URL o tunel). Administrable en el panel Descargas.",
			"inputSchema": obj(map[string]any{"path": str, "ttl_hours": num}, "path")},
		{"name": "download_list", "description": "Lista enlaces de descarga: id, nombre, ruta, tamano, expiracion, descargas y estado. Sin token ni URL (la URL solo sale al crear y en el panel).",
			"inputSchema": obj(map[string]any{})},
		{"name": "download_revoke", "description": "Revoca un enlace de descarga por id; deja de funcionar al instante.",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
		{"name": "shortcut_create", "description": "Crea un atajo en el panel Atajos: tarjeta con nombre, comando visible, cwd opcional, icono (rayo, terminal, play, globo, llave, proceso, descarga, carpeta), descripcion y nota. Yahir lo ejecuta desde el panel en consola efimera (al cerrarla se detiene el comando) o en segundo plano. Crea atajos para comandos que el usuario repita o te pida dejar a mano; el comando queda a la vista antes de ejecutarse.",
			"inputSchema": obj(map[string]any{"name": str, "command": str, "cwd": str, "icon": str, "description": str, "note": str}, "name", "command")},
		{"name": "shortcut_list", "description": "Lista los atajos del panel: id, nombre, comando, cwd, icono, descripcion y nota.",
			"inputSchema": obj(map[string]any{})},
		{"name": "shortcut_update", "description": "Edita un atajo por id; solo cambian los campos enviados (note vacio borra la nota).",
			"inputSchema": obj(map[string]any{"id": num, "name": str, "command": str, "cwd": str, "icon": str, "description": str, "note": str}, "id")},
		{"name": "shortcut_delete", "description": "Elimina un atajo por id. No ejecuta ni detiene nada.",
			"inputSchema": obj(map[string]any{"id": num}, "id")},
		{"name": "shortcut_start", "description": "Inicia un atajo por id. mode=background (defecto): lo arranca como proceso en segundo plano y devuelve process_id y pid. mode=console: abre su consola efimera de terminal y devuelve session_id y la ruta /terminal. Despues lee su salida con shortcut_logs {id} (la ultima corrida) y detenlo con shortcut_stop {id}. Usalo cuando el usuario pida arrancar un atajo o un servicio guardado; no uses shell para eso si ya existe el atajo (buscalo con shortcut_list).",
			"inputSchema": obj(map[string]any{"id": num, "mode": str}, "id")},
		{"name": "shortcut_logs", "description": "Salida reciente de la ultima corrida de un atajo por id (proceso en segundo plano o consola efimera, lo ultimo que haya arrancado). Sin offset devuelve la cola (tail bytes, max 64 KiB); con offset continua desde ahi usando el hasta anterior, como process_logs. Incluye estado y exit_code si termino. Opcional: process_id o session_id para una corrida concreta. Usalo para comprobar si un atajo arranco bien o por que fallo (puerto ocupado, error de arranque).",
			"inputSchema": obj(map[string]any{"id": num, "offset": num, "tail": num, "process_id": num, "session_id": str})},
		{"name": "shortcut_stop", "description": "Detiene la ultima corrida de un atajo por id: mata su proceso en segundo plano (force=true para forzar) o cierra su consola efimera con todo su arbol. Opcional: process_id o session_id para una corrida concreta.",
			"inputSchema": obj(map[string]any{"id": num, "force": boolean, "process_id": num, "session_id": str})},
		{"name": "taste_get", "description": "Preferencias del usuario (taste): global de ThowiShell + .thowishell/taste.md del proyecto, combinadas (el proyecto gana en conflicto), mas referencias a AGENTS.md/DESIGN.md si existen. Con query busca por palabras clave (todas deben coincidir, sin acentos ni mayusculas) y devuelve solo coincidencias con total: usalo para buscar algo concreto sin leer todo el taste cuando crezca; sin query devuelve todo." + tasteObligation,
			"inputSchema": obj(map[string]any{"project": str, "query": str})},
		{"name": "taste_learn", "description": "Guarda una preferencia del usuario cuando te corrija el estilo o te diga como le gusta trabajar. scope=project (defecto, requiere project, va a .thowishell/taste.md) o scope=global (aplica a todo). No duplica si ya existe una parecida.",
			"inputSchema": obj(map[string]any{"preference": str, "scope": str, "project": str}, "preference")},
		{"name": "taste_forget", "description": "Elimina una preferencia del taste por id (el de taste_get) o por texto. scope=project (defecto, requiere project) o scope=global.",
			"inputSchema": obj(map[string]any{"id": num, "text": str, "scope": str, "project": str})},
	}
}

const maxOutput = 100 << 10

func capOutput(s string) string {
	if len(s) > maxOutput {
		return s[:maxOutput] + "\n[truncado]"
	}
	return s
}

func (a *app) callTool(name string, raw json.RawMessage) ([]map[string]any, bool) {
	return a.callToolAs(name, raw, "")
}

// mcpInstructions: taste obligatorio y, si el guardian avisa, el
// aviso por delante para que el agente lo vea desde el inicio.
func (a *app) mcpInstructions() string {
	base := "TASTE OBLIGATORIO: antes de tu primera edicion en un proyecto llama taste_get con su ruta y aplica esas preferencias; si el usuario corrige tu estilo, guardalo con taste_learn."
	if alerts := a.guardianAlerts(); len(alerts) > 0 {
		return guardianText(alerts) + "\n" + base
	}
	return base
}

// callToolAs anade el aviso del guardian al final de TODA salida de
// herramienta cuando un recurso pasa su umbral; sin avisos, nada.
func (a *app) callToolAs(name string, raw json.RawMessage, origin string) ([]map[string]any, bool) {
	return a.callToolAsClient(name, raw, origin, "")
}

// callToolAsClient anade el client_id de la conexion que llama para
// las herramientas de modulo que lo piden (api.CallContext). El
// origen (nombre privado de la conexion) solo lo usa taste_learn
// como hasta ahora; a los modulos nunca les llega.
func (a *app) callToolAsClient(name string, raw json.RawMessage, origin, clientID string) ([]map[string]any, bool) {
	content, isErr := a.callToolInnerAs(name, raw, origin, clientID)
	if alerts := a.guardianAlerts(); len(alerts) > 0 {
		content = append(content, textBlock(guardianText(alerts))...)
	}
	return content, isErr
}

func (a *app) callToolInner(name string, raw json.RawMessage, origin string) ([]map[string]any, bool) {
	return a.callToolInnerAs(name, raw, origin, "")
}

func (a *app) callToolInnerAs(name string, raw json.RawMessage, origin, clientID string) ([]map[string]any, bool) {
	text := func(t string, isErr bool) ([]map[string]any, bool) { return textBlock(t), isErr }
	switch name {
	case "shell":
		var args struct {
			Command    string   `json:"command"`
			Cwd        string   `json:"cwd"`
			Timeout    int      `json:"timeout_seconds"`
			EnvSecrets []string `json:"env_secrets"`
			Elevated   bool     `json:"elevated"`
			SudoSecret string   `json:"sudo_secret"`
		}
		if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Command) == "" {
			return text("command es obligatorio", true)
		}
		env := baseEnv(false)
		var secretValues []string
		for _, name := range args.EnvSecrets {
			value, err := a.secretValue(name)
			if err != nil {
				return text(err.Error(), true)
			}
			secretValues = append(secretValues, value)
			env = mergeEnv(env, []string{name + "=" + value})
		}
		sudoPass := ""
		if args.SudoSecret != "" {
			if !args.Elevated {
				return text("sudo_secret solo tiene sentido con elevated:true", true)
			}
			value, err := a.secretValue(args.SudoSecret)
			if err != nil {
				return text(err.Error(), true)
			}
			sudoPass = value
		}
		timeout := args.Timeout
		if timeout <= 0 {
			timeout = 60
		}
		if timeout > 300 {
			timeout = 300
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
		defer cancel()
		spec := resolveShell(a.cfg.Shell)
		out, code, err := runShellCommand(ctx, spec, args.Command, args.Cwd, env, args.EnvSecrets, args.Elevated, sudoPass)
		// env_secrets/sudo no vuelven en la salida aunque el
		// comando imprima su entorno.
		outText := capOutput(redactSecrets(string(out), append(secretValues, sudoPass)))
		if ctx.Err() == context.DeadlineExceeded {
			return text(outText+fmt.Sprintf("\n[timeout tras %ds]", timeout), true)
		}
		if err != nil {
			return text(outText+"\n"+redactSecrets(err.Error(), append(secretValues, sudoPass)), true)
		}
		if code != 0 {
			return text(outText+fmt.Sprintf("\n[exit %d]", code), false)
		}
		return text(outText, false)
	case "list":
		return text(toolList(raw))
	case "read":
		return text(toolRead(raw))
	case "write":
		return text(toolWrite(raw))
	case "edit":
		return text(toolEdit(raw))
	case "apply_patch":
		return text(toolApplyPatch(raw))
	case "grep":
		return text(toolGrep(raw))
	case "glob":
		return text(toolGlob(raw))
	case "webfetch":
		return text(a.toolWebfetch(raw))
	case "share_file":
		return toolShareFile(raw)
	case "request_upload":
		return text(a.toolRequestUpload(raw))
	case "question":
		return text(a.toolQuestion(raw))
	case "question_result":
		return text(a.toolQuestionResult(raw))
	case "process_start":
		return text(a.toolProcessStart(raw))
	case "process_list":
		return text(a.toolProcessList())
	case "process_logs":
		return text(a.toolProcessLogs(raw))
	case "process_stop":
		return text(a.toolProcessStop(raw))
	case "process_remove":
		return text(a.toolProcessRemove(raw))
	case "elevated_info":
		return text(toolElevatedInfo())
	case "gpu_info":
		return text(toolGPUInfo())
	case "system_info":
		return text(a.toolSystemInfo())
	case "secret_request":
		return text(a.toolSecretRequest(raw))
	case "secret_list":
		return text(a.toolSecretList())
	case "secret_note":
		return text(a.toolSecretNote(raw))
	case "secret_delete":
		return text(a.toolSecretDelete(raw))
	case "download_create":
		return text(a.toolDownloadCreate(raw))
	case "download_list":
		return text(a.toolDownloadList())
	case "shortcut_create":
		return text(a.toolShortcutCreate(raw))
	case "shortcut_list":
		return text(a.toolShortcutList())
	case "shortcut_update":
		return text(a.toolShortcutUpdate(raw))
	case "shortcut_delete":
		return text(a.toolShortcutDelete(raw))
	case "shortcut_start":
		return text(a.toolShortcutStart(raw))
	case "shortcut_logs":
		return text(a.toolShortcutLogs(raw))
	case "shortcut_stop":
		return text(a.toolShortcutStop(raw))
	case "taste_get":
		return text(a.toolTasteGet(raw))
	case "taste_learn":
		return text(a.toolTasteLearn(raw, origin))
	case "taste_forget":
		return text(a.toolTasteForget(raw))
	case "download_revoke":
		return text(a.toolDownloadRevoke(raw))
	case "tunnel_create":
		var args struct {
			Port           int               `json:"port"`
			Name           string            `json:"name"`
			TTLHours       *int              `json:"ttl_hours"`
			Provider       string            `json:"provider"`
			Providers      []string          `json:"providers"`
			HTTPHostHeader string            `json:"http_host_header"`
			OriginHTTPS    bool              `json:"origin_https"`
			NoTLSVerify    bool              `json:"no_tls_verify"`
			ExtraHeaders   map[string]string `json:"extra_headers"`
		}
		if err := json.Unmarshal(raw, &args); err != nil || args.Port == 0 {
			return text("port es obligatorio", true)
		}
		if args.Provider != "" && len(args.Providers) > 0 {
			return text("usa provider o providers, no ambos", true)
		}
		ttlHours := -1
		if args.TTLHours != nil {
			ttlHours = *args.TTLHours
		}
		opts := tunnelOptions{HTTPHostHeader: args.HTTPHostHeader, OriginHTTPS: args.OriginHTTPS,
			NoTLSVerify: args.NoTLSVerify, ExtraHeaders: args.ExtraHeaders}
		if len(args.Providers) > 0 {
			rows, err := a.tm().createProvidersOpts(args.Name, args.Port, ttlHours, args.Providers, opts)
			if err != nil {
				return text(err.Error(), true)
			}
			out, _ := json.Marshal(rows)
			return text(string(out), false)
		}
		provider := args.Provider
		if provider == "" {
			provider = providerGradio // compatibilidad: sin provider, como siempre
		}
		row, err := a.tm().createProviderOpts(args.Name, args.Port, ttlHours, provider, opts)
		if err != nil {
			return text(err.Error(), true)
		}
		out, _ := json.Marshal(row)
		return text(string(out), false)
	case "tunnel_list":
		out, _ := json.Marshal(a.tm().list())
		return text(string(out), false)
	case "tunnel_stop":
		var args struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(raw, &args); err != nil || args.ID == 0 {
			return text("id es obligatorio", true)
		}
		if _, err := a.store.tunnelByID(args.ID); err != nil {
			return text(fmt.Sprintf("tunel %d no existe", args.ID), true)
		}
		a.tm().stop(args.ID, false)
		return text(fmt.Sprintf("tunel %d detenido", args.ID), false)
	default:
		if out, isErr, ok := a.callModuleToolAs(name, raw, clientID); ok {
			return text(out, isErr)
		}
		return text("herramienta desconocida: "+name, true)
	}
}
