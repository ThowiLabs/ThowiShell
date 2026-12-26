<p align="center">
  <img src="assets/logo.png" alt="ThowiShell: gatito morado en una concha abrazando una terminal" width="220">
</p>

<h1 align="center">ThowiShell</h1>

<p align="center">
  Terminal web resiliente + servidor MCP en un solo binario Go,
  para Linux y Windows.
</p>

**ThowiShell** es una terminal web que sobrevive a conexiones
inestables y un servidor MCP (Model Context Protocol) para que
agentes de IA como Claude, Codex o Muse trabajen directo en tu
máquina: comandos, archivos, parches, túneles, GPU/CUDA, secretos
cifrados y enlaces de descarga. En Windows usa ConPTY con
PowerShell; en Linux, PTY con bash. Acceso por login con Argon2id,
tokens Bearer u OAuth 2.1 con PKCE. Panel Material 3 claro/oscuro,
sin CDN: todo va embebido en un binario 100% estático. Pensado para contenedores y VMs: todo corre con los
privilegios del proceso (root en Linux; en Windows, el usuario que
lo lanza, administrador si se ejecuta como tal) y quien se
autentica tiene permiso absoluto. No hay scopes ni niveles de permiso; el único scope
nominal OAuth es `root`.

Usa xterm.js y `design` de
[thowikit](https://github.com/ThowiLabs/thowikit), con PTY propio
(Linux) y ConPTY propio (Windows).

La terminal ocupa todo el ancho y alto del contenido, con
**pestañas persistentes tipo screen**: crear, cerrar, renombrar
(doble clic o F2) y reordenar arrastrando; atajos Ctrl+Shift+T
(nueva), Ctrl+Tab / Ctrl+Shift+Tab (cambiar), Alt+1..9 (ir) y
Ctrl+Shift+W (cerrar), según lo que el navegador deje interceptar.
Cerrar una pestaña con un proceso corriendo pide confirmación y
mata la sesión; el botón de lista muestra todas las sesiones
(conectada, sin cliente, terminada o restaurada, con su proceso,
desde cuándo y última actividad) para abrirlas o matarlas.
En escritorio una pestaña se puede **dividir en dos paneles**
(lado a lado o arriba/abajo, botones en la barra o Alt+Shift+V/H):
al dividir se elige una sesión existente como segundo panel o una
terminal nueva, cada uno con su propia sesión persistente y un divisor arrastrable
para redimensionar (doble clic mitad y mitad; Ctrl+Shift+O cambia
de panel). La dividida se ve como **grupo** tipo Windows 11: una
sola pestaña con icono de división y ambos nombres
(«Terminal 1 | Terminal 2», tooltip con los dos completos). La X
de un panel (siempre visible) es «Quitar grupo», igual que el
botón «Quitar grupo» de la barra cuando el grupo está activo:
devuelve ambas como pestañas sin matar nada ni pedir
confirmación. La X de la pestaña grupo («Cerrar grupo»)
cierra el grupo completo, con confirmación que nombra ambas sesiones y sus procesos en
curso. Renombrar desde el grupo ofrece cuál panel (el enfocado
preseleccionado). Cada sesión tiene nombre único. La división
y su proporción se guardan en el servidor y sobreviven recarga y
reinicio. En móvil no se divide: una
pestaña dividida se ve de un panel a la vez, con botón para cambiar.

Cada pestaña es una sesión guardada en SQLite (id estable, nombre,
orden, cwd y scrollback de 1 MiB) cuya shell vive en un proceso
ayudante desacoplado del principal. Qué sobrevive a qué:

| | Navegador cerrado / red caída | Reinicio de ThowiShell | Apagado de la máquina |
|---|---|---|---|
| Linux | El proceso sigue; al volver, misma shell y comando | Igual: el ayudante sigue vivo y se reengancha | El proceso muere; la pestaña vuelve con historial y shell nueva en el mismo cwd, con aviso |
| Windows | Igual (ConPTY en el ayudante) | Igual si el ayudante no muere con el servicio; si un job object mata todo el árbol, se restaura como en apagado | Igual que Linux; el cwd es el último conocido (no detectable desde fuera en Windows) |

Sin cliente ni actividad durante `TERMINAL_TTL_DAYS` días (defecto
7, 0 = nunca) la sesión expira y se limpia. El cliente reconecta
solo con backoff exponencial, retoma la salida por offset sin
duplicar ni perder lo generado durante la caída, encola la entrada
tecleada sin red y la reenvía con secuencia para no duplicarla. El
flujo SSE lleva ping cada 10 s para detectar conexiones muertas y
atravesar proxies/túneles que cortan conexiones largas. Cada
pestaña lleva su punto de estado. Ojo: el scrollback guardado puede
contener lo que la terminal mostró (incluidos secretos impresos);
vive en la base SQLite y en archivos 0600 dentro de `data/term/`.

## Capturas

![Dashboard de ThowiShell con metricas en vivo y totales de tokens, tuneles, procesos y clientes conectados](docs/capturas/dashboard-oscuro.webp)

![Pantalla de autorizacion para conectar ChatGPT a ThowiShell, con nombre de la conexion](docs/capturas/autorizacion-chatgpt-oscuro.webp)

| Terminal web en tema oscuro | Conexiones OAuth con nombre |
|---|---|
| ![Terminal web de ThowiShell en tema oscuro](docs/capturas/terminal-oscuro.webp) | ![Pagina de conexiones OAuth de ThowiShell](docs/capturas/conexiones-oscuro.webp) |
| **Procesos en segundo plano** | **Tuneles publicos** |
| ![Pagina de procesos en segundo plano de ThowiShell](docs/capturas/procesos-oscuro.webp) | ![Pagina de tuneles publicos de ThowiShell](docs/capturas/tuneles-oscuro.webp) |

<p align="center">
  <img src="docs/capturas/login-oscuro.webp" alt="Pantalla de inicio de sesion de ThowiShell" width="720">
</p>

## Instalar como servicio

El propio binario se instala como servicio del sistema. En Linux en
`/opt/thowishell/`, detectando el gestor: systemd (Debian, Ubuntu),
OpenRC (Alpine), runit o SysV. Requiere root. Crea un usuario de
servicio `thowishell` sin login (la terminal y `shell` corren como
ese usuario; usa `shell` elevado para root), deja `data/` con
permisos 700 y `.env` con 600, habilita el arranque al boot y deja
el servicio corriendo.

```bash
sudo ./thowishell --install --user=Yahir --pass='tu-clave' --port=8080
sudo ./thowishell --install --app-url=https://tu-dominio --env TRUST_PROXY=auto
sudo ./thowishell --install --dry-run   # ver que haria, sin tocar nada
```

En Windows se instala como servicio de Windows (SCM, arranque
automático) en `C:\Program Files\ThowiShell\`, con datos y `.env`
ahí y permisos restringidos a Administradores y SYSTEM. El
servicio corre como **LocalSystem**, con permisos totales igual
que root en Linux: la terminal y `shell` pueden con todo el
sistema, y los límites vendrán después dentro de ThowiShell, no
de la cuenta. Requiere una terminal como administrador:

```powershell
.\thowishell.exe --install --user=Yahir --pass="tu-clave" --port=8080
.\thowishell.exe --install --dry-run
```

Los argumentos son los mismos del arranque (`--user`, `--pass`,
`--port`, `--app-url`, `--shell`, `--trust-proxy`) y se escriben en
el `.env` de la instalación; `--env CLAVE=valor` es repetible para
cualquier otra variable. Volver a ejecutar `--install` actualiza:
detiene el servicio, reemplaza el binario conservando datos y
`.env` (los parametros pasados actualizan solo esas claves) y
arranca; si el nuevo no responde, restaura el binario anterior.

```bash
sudo ./thowishell --remove            # quita servicio y binario, conserva .env y datos
sudo ./thowishell --remove --purge    # borra TODO lo instalado (pide escribir BORRAR)
sudo ./thowishell --remove --purge --yes
```

En Windows igual con `thowishell.exe` desde una terminal como
administrador. `--purge` elimina tambien el taste global, tokens y
secretos: es irreversible.

## Arranque

```bash
go build -o thowishell .
cp .env.example .env   # ajusta USER y PASS
./thowishell           # http://localhost:8080
```

O sin `.env`, por argumentos o entorno:

```bash
./thowishell -user admin -pass 'tu-clave' -port 8080
USER=admin PASS='tu-clave' PORT=8080 ./thowishell
```

Precedencia de configuración: argumentos > entorno > `.env` > defecto.

| Variable | Defecto | Para qué |
|---|---|---|
| `USER` / `PASS` | — | Crean o actualizan el admin al arrancar (Argon2id en SQLite). Obligatorias la primera vez. |
| `PORT` | `8080` | Puerto HTTP. |
| `HOST` | — (todas) | Interfaz de escucha. Vacío escucha en todas (LAN). Tras un proxy inverso pon `HOST=127.0.0.1` para que el HTTP claro no sea alcanzable saltando el proxy. |
| `APP_URL` | — | URL pública fija, opcional. Si se define, fija el issuer OAuth y valida el Host. Si no, se deriva de cada petición (proxies y dominios no fijos). |
| `DATA_DIR` | `data` junto al binario | SQLite embebido y datos. Sin configuración de base de datos. |
| `TERMINAL_TTL_DAYS` | `7` | Días que una sesión de terminal vive sin cliente ni actividad antes de expirar y limpiarse. `0` = nunca expira. |
| `WEBFETCH_ALLOW_INTERNAL` | `0` | `1` permite que `webfetch` vaya a IPs internas (localhost/LAN). Por defecto solo marca IPs públicas (protección SSRF, también en redirects). Actívalo solo si lo necesitas: un agente inducido podría consultar servicios internos. |
| `SHELL_CMD` | bash / PowerShell | Shell de la terminal y de la herramienta `shell`. En Windows: `pwsh` si existe, si no `powershell`, si no `cmd`. En Linux: `bash`, si no `sh`. Acepta ruta con espacios entre comillas y argumentos: `SHELL_CMD="C:\Program Files\PowerShell\7\pwsh.exe" -NoLogo`. |

La `APP_KEY` se genera sola en el primer arranque y queda persistida en
la base de datos. Nunca se pide. Los secretos (temporales y
permanentes) se cifran con `data/secrets.key`, un archivo separado de
la base de datos: una copia de la BD sola no basta para descifrarlos.
El directorio de datos se fuerza a `0700` y la BD a `0600` (en Windows,
ACL restringida).

Argumentos equivalentes: `-user`, `-pass`, `-port`, `-host`,
`-app-url`, `-data-dir`, `-env` (ruta del `.env`, defecto `.env`),
`-shell` y `-terminal-ttl-days`.
El `.env` se busca primero en la carpeta actual y si no junto al
binario; los datos viven por defecto en `data` junto al binario.

## Windows

Mismo binario, sin instalador ni CGO. Terminal con ConPTY real
(Windows 10 1809+ o Server 2019+; en versiones anteriores el panel y
el MCP funcionan pero la terminal no abre) y shell PowerShell por
defecto (`pwsh` si está instalado, si no Windows PowerShell, si no
`cmd`), configurable con `SHELL_CMD`. La herramienta MCP `shell`
ejecuta en esa misma shell, `system_info` y `gpu_info` usan las APIs
y rutas de Windows (`nvidia-smi.exe` en `System32`/NVSMI, `nvcc` en
`CUDA_PATH`, tarjetas por CIM) y el resto (archivos, secretos,
túneles, descargas, OAuth, panel) es idéntico.

```powershell
# Deja thowishell.exe y un .env en una carpeta y lánzalo:
.\thowishell.exe            # http://localhost:8080
# O por argumentos:
.\thowishell.exe -user admin -pass "tu-clave" -port 8080
```

Si una terminal no abre o la shell termina al instante, la propia
pestaña muestra qué shell se intentó arrancar y el error exacto, y el
detalle queda en el log de la sesión dentro de `data/term/`.

La primera vez Windows puede pedir permiso de firewall para escuchar
en el puerto. Para acceso total a la máquina, ejecútalo como
administrador; si no, la terminal y las herramientas tienen los
privilegios de tu usuario.

## Compilar

Sin CGO, compilación cruzada desde cualquier sistema:

```bash
CGO_ENABLED=0 GOOS=linux   GOARCH=amd64 go build -o dist/thowishell .
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -o dist/thowishell.exe .
# arm64 igual, cambiando GOARCH (linux y windows compilan)
```

Tras un proxy inverso con TLS, define `APP_URL=https://tu-dominio` si el
dominio es fijo; si no, déjala sin definir.

`TRUST_PROXY` controla de quién se aceptan las cabeceras de proxy
(`X-Forwarded-For`, `X-Real-IP`, `Forwarded`, `CF-Connecting-IP` y
`X-Forwarded-Proto`) para saber la IP real del cliente en el rate
limit del login. Las cabeceras solo se leen si la conexión directa
viene de un proxy confiable; en cualquier otro caso manda la IP de la
conexión, digan lo que digan las cabeceras:

- `auto` (defecto): solo loopback (`127.0.0.0/8` y `::1`). Es el caso
  de cloudflared, Caddy, nginx o un túnel en la misma máquina: el
  proxy conecta desde loopback y la IP real viaja en la cabecera que
  él garantiza (`CF-Connecting-IP` tras Cloudflare, `X-Forwarded-For`
  tras Caddy/nginx), así que el rate limit ve la IP real. Un equipo
  de la LAN o de internet conecta con su IP verdadera y no puede
  suplantar otra con cabeceras.
- Lista de IP/CIDR separados por comas: solo esos proxies exactos,
  para cuando el proxy no está en loopback (otro contenedor u otra
  máquina de la LAN). Pon el CIDR más estrecho posible, idealmente el
  proxy solo: `TRUST_PROXY=172.17.0.1` o `TRUST_PROXY=192.168.1.10/32`.
  Una red ancha deja suplantar su IP a cualquiera dentro de ella.
- `siempre`: confiar siempre; solo si el puerto no es alcanzable sin
  pasar por el proxy. Si lo es, cualquiera falsifica su IP.
- `nunca`: ignorar cabeceras y usar siempre la IP de la conexión.

El proxy confiable debe sobrescribir o borrar esas cabeceras en lo
que reenvía (cloudflared lo hace con `CF-Connecting-IP`; en
Caddy/nginx revisa que no dejen pasar las que mande el cliente), o el
cliente podrá inyectarlas a través del proxy.

Ojo con los **quick tunnels de Cloudflare** (`trycloudflare.com`, sin
cuenta): Cloudflare documenta que no soportan Server-Sent Events y en
la práctica bufferizan el flujo (~128 KiB antes de entregar nada), así
que la terminal y el speedtest en vivo no fluirán por esa URL aunque
el panel, el login, OAuth y MCP funcionen. Para la terminal remota usa
un túnel nombrado de Cloudflare con dominio propio, Caddy/nginx con
TLS, o la LAN.

También se puede pasar como argumento: `-trust-proxy auto`. La
misma detección de IP (`TRUST_PROXY`) vale para los límites por IP
de los módulos (p. ej. la URL de consulta de Telegram).

**HTTP claro y cookie `Secure`**: ThowiShell sirve HTTP sin TLS
propio. Por defecto escucha en todas las interfaces para que la
LAN llegue, y en ese modo quien esté en la red puede leer el
login, la cookie de sesión y los Bearer en tránsito: es el precio
de usarlo en LAN sin proxy, y el arranque lo avisa en el log. La
cookie lleva `Secure` solo cuando el origen público es https
(`APP_URL=https://...`, TLS directo o `X-Forwarded-Proto: https`
de un proxy confiable según `TRUST_PROXY`); en HTTP claro no puede
llevarlo o el navegador no la enviaría. La forma segura de
exponerlo: proxy inverso con TLS delante, `HOST=127.0.0.1` para
cerrar el puerto claro a la LAN y `APP_URL=https://tu-dominio`.

## Conectar un agente MCP

Endpoint: `https://tu-dominio/mcp` (Streamable HTTP). Dos vías:
OAuth 2.1 con registro dinámico y PKCE, o token Bearer creado en la
pestaña **Tokens** del panel (guardado como hash, revocable).

Al autorizar por OAuth se pide un **nombre para la conexion**
(prellenado con el del cliente, editable), para identificarla. La
pestana **Conexiones** lista las conexiones OAuth autorizadas con
su nombre, cliente, fecha de autorizacion, ultimo uso y estado;
ahi se renombran y se eliminan (revoca sus tokens de inmediato).
El rectangulo de clientes conectados del Dashboard enlaza a
Conexiones.

Herramientas (30): `list`, `read`, `write`, `edit`, `apply_patch`,
`glob`, `grep`, `shell`, `webfetch`, `share_file`, `request_upload`,
`question`, `question_result`, `gpu_info`, `system_info`, `elevated_info`,
`tunnel_create`, `tunnel_list`, `tunnel_stop`,
`process_start`, `process_list`, `process_logs`, `process_stop`,
`process_remove`, `secret_request`, `secret_list`, `secret_delete`,
`download_create`, `download_list`, `download_revoke`. Todo como root.

- `read` va por secciones con números de línea; `apply_patch` aplica
  diffs multi-archivo todo o nada; `webfetch` devuelve markdown por
  defecto y solo marca IPs públicas salvo
  `WEBFETCH_ALLOW_INTERNAL=1`; `share_file` trae un
  archivo/imagen al cliente (máx 10 MiB). Las lecturas de archivo
  exigen archivo regular con tope (un FIFO no bloquea) y `grep`/`glob`
  tienen presupuestos de escaneo.
- `request_upload` y `question` generan una URL temporal con token de
  un solo uso (30 min, sin login; `APP_URL` o túnel Gradio propio que
  se detiene al terminar). Subida máxima 2 GiB en streaming.
- `gpu_info` detecta GPU/CUDA por entorno, comandos (`nvidia-smi`,
  `nvcc`, `rocm-smi`... en PATH y rutas conocidas de cada sistema),
  dispositivos, librerías y torch, con pistas si no se detecta. No
  falla sin GPU.

## Taste (preferencias del usuario)

Taste guarda como te gusta trabajar para que los agentes lo apliquen sin que se lo repitas, en dos niveles:

- **Global**: en ThowiShell (panel **Taste**), aplica a todo proyecto.
- **Proyecto**: en `.thowishell/taste.md` dentro del proyecto, markdown editable a mano y versionable. Si borras el proyecto se va con el; un proyecto nuevo empieza limpio salvo el global. El proyecto gana en conflicto.

Herramientas MCP: `taste_get` (global+proyecto combinados, con referencias a `AGENTS.md`/`DESIGN.md` si existen; con `query` busca por palabras clave —todas deben coincidir, sin acentos ni mayusculas— y devuelve solo coincidencias con `total`, para no leer todo el taste), `taste_learn` (guarda una preferencia cuando corrijas al agente, sin duplicar parecidas) y `taste_forget`. La obligacion de consultar el taste antes de la primera edicion va en la descripcion de `write`/`edit`/`apply_patch`/`shell`, que los clientes leen siempre; no se inyecta en cada llamada.

## Procesos en segundo plano y dashboard

`process_start` arranca un comando que sigue corriendo tras la llamada
y tras desconexiones (servidor, entrenamiento, watcher), con
`env_secrets`, `elevated` y `sudo_secret` igual que `shell`.
`process_logs` lee la salida por offsets sin repetir (buffer en anillo
de 2 MiB), `process_list` muestra estado, exit_code y CPU/RAM, y
`process_stop` detiene el arbol de procesos. Maximo 32 simultaneos.
El registro vive en SQLite: si ThowiShell reinicia, un proceso que siga
vivo solo se adopta si su identidad (starttime + boot-id) coincide con
la registrada: un pid reutilizado nunca se adopta ni se mata. Sus logs
anteriores no se conservan, y uno muerto queda terminado con
exit_code -1. Los terminados se limpian a las 24 h y se retienen como
mucho 64. En el panel, la
seccion **Procesos** lista, inicia (boton + modal), muestra logs en
vivo y detiene con confirmacion.

El **Dashboard** es la pantalla de inicio tras el login (la terminal
vive en `/terminal`): muestra CPU, RAM, disco, trafico de red
(bajada/subida) y una tarjeta por cada GPU que `nvidia-smi` liste,
en vivo, con historial corto y mini graficas,
y debajo los totales de tokens, tuneles, procesos y clientes
conectados (credenciales MCP usadas en la ultima hora; OAuth
agrupado por cliente). `/metrics` redirige al Dashboard por
compatibilidad.
Linux lee `/proc/stat`, `/proc/meminfo`, `statfs`, `/proc/uptime` y
`/proc/net/dev` (sin loopback); en contenedor respeta los limites
cgroup v1/v2 (`cpu.max`/`cpuset`, `memory.max` y equivalentes v1):
nucleos efectivos (pueden ser fraccionarios), % de CPU sobre ese
limite usando `cpu.stat`, y RAM con el limite del contenedor.
Windows usa `GetSystemTimes`, `GlobalMemoryStatusEx`,
`GetDiskFreeSpaceEx`, `GetTickCount64` y `GetIfTable2Ex`.
`system_info` y `gpu_info` devuelven lo mismo: nucleos efectivos y
todas las GPU detectadas.

**Guardián de recursos**: si el disco pasa el umbral
(`GUARDIAN_DISK_PCT`, defecto 85%; aviso fuerte en
`GUARDIAN_DISK_CRITICAL_PCT`, 95%), la RAM pasa `GUARDIAN_RAM_PCT`
(95%) o la CPU se sostiene sobre `GUARDIAN_CPU_PCT` (95% durante
~1 min), el aviso viaja en **todas** las salidas MCP (bloque
`[GUARDIAN …]` al final del resultado y campo `guardian`, también
en `initialize`/`tools/list`/`ping`) recomendando liberar espacio,
y se ve como banner en el Dashboard. Cuando todo está bien no dice
nada. `0` desactiva cada chequeo; el chequeo se cachea 15 s y usa
las muestras del Dashboard, sin muestreo extra.

La tarjeta de red trae un **Speedtest** con dos modos: **Mi enlace**
mide entre tu navegador y ThowiShell (LAN o tunel) y **Internet**
mide la salida a internet de la instancia contra Cloudflare
(`speed.cloudflare.com`, sin cuenta ni clave). Ambos muestran ping,
descarga y subida con un medidor circular; las pruebas van acotadas
en tiempo y datos, una a la vez y cancelables.

## Atajos

La sección **Atajos** del panel (`/shortcuts`, en el sidebar) guarda
comandos como tarjetas: nombre, comando (visible en la tarjeta antes
de ejecutar), carpeta, icono, descripción y nota. El agente los crea
y edita por MCP con `shortcut_create`, `shortcut_list`,
`shortcut_update` y `shortcut_delete`, y también los inicia
(`shortcut_start`, segundo plano por defecto o `mode:"console"`),
lee los logs de su última corrida (`shortcut_logs`, con offsets
para continuar) y los detiene (`shortcut_stop`); tú también los
creas, editas
y borras en el panel (botón + modal, confirmación Material al
borrar). Cada tarjeta tiene dos formas de ejecutarse:

- **Consola**: abre la terminal web lanzando el comando en una
  sesión efímera atada al atajo (no persiste en SQLite ni se
  divide). Al cerrar esa pestaña se detiene el comando y su árbol;
  también muere si pasa 15 minutos sin cliente o al reiniciar
  ThowiShell.
- **Segundo plano**: lo arranca como proceso en segundo plano, con
  logs y detención en **Procesos**.
- En la consola, el botón de copiar de la barra de pestañas copia
  toda la salida del panel activo y la scrollbar del historial se
  revela al pasar la mano.

Solo el admin autenticado en el panel y las conexiones MCP
autorizadas pueden crear o ejecutar atajos, igual que el resto.

## Modulos

ThowiShell trae un sistema de modulos: cada implementacion vive en
su carpeta `modules/<id>`, se registra sola y aporta herramientas
MCP (con prefijo `<id>_` para agentes), paginas del panel para ti,
rutas y tablas propias, recibiendo del nucleo solo una interfaz
(BD, secretos, procesos, guardian y helpers del panel). El nucleo
no importa ningun modulo concreto: `main` importa `modules/all`,
que lista los presentes.

- En la pagina **Modulos** del panel ves cada modulo como tarjeta
  (icono, nombre y descripcion) con su estado, y lo **activas o
  desactivas sin recompilar**: desactivado, desaparecen sus
  herramientas MCP y sus paginas. Los modulos no van en el sidebar:
  solo la entrada **Modulos**, y cada modulo se abre desde su
  tarjeta. Si un modulo falla al arrancar, queda desactivado con el
  error a la vista y el resto sigue.
- Para **quitar un modulo del binario**: borra su carpeta
  `modules/<id>` y su linea en `modules/all/all.go`, y recompila.
  Nada mas se toca; el resto compila sin el.
- Para **anadir uno**: crea `modules/<id>` implementando el contrato
  de `modules/api` (manifiesto, Start/Stop, Tools, Routes, Page) y
  registrandote en `init()`, y anade su importacion a `modules/all`.

### Cloudflared

Dominios propios con Cloudflare Tunnel: publica un puerto local en
tu dominio raiz o un subdominio, sin abrir puertos.

1. En **Modulos > Cloudflared**, si falta el binario, **Instalar
   cloudflared** descarga el oficial para tu sistema/arquitectura
   como copia gestionada en `data/bin`, verificada por SHA-256
   (tambien vale el `cloudflared` del PATH o `CLOUDFLARED_BIN`).
2. **Login** inicia el login y te da la URL de autorizacion de
   Cloudflare para copiarla o abrirla en una pestana nueva: elige
   tu cuenta y dominio, y el panel detecta solo el `cert.pem`
   valido al aparecer (consulta el estado cada pocos segundos, sin
   recargar a mano; un certificado ilegible o vencido no cuenta
   como conectado y se ofrece Login de nuevo). Si ya habias hecho
   `cloudflared tunnel login` en ese equipo, se detecta ese login.
   Las credenciales (`cert.pem` y el JSON de cada tunel) viven en
   `data/cloudflared` con permisos 0700/0600 y nunca se muestran.
3. **Nuevo dominio** (boton y modal): dominio o subdominio y puerto
   local. Se crea el tunel nombrado, se apunta el DNS y queda
   corriendo como proceso gestionado: se relanza solo si
   ThowiShell reinicia, mientras siga activado. Si el dominio ya
   tenia DNS o estaba en uso, no se toca nada hasta confirmar el
   reemplazo en la ventana de confirmacion (solo entonces se usa
   `--overwrite-dns`).
4. En la tabla de dominios puedes iniciar, detener (confirmacion) y
   eliminar cada tunel. Eliminar lo borra en Cloudflare y quita sus
   credenciales locales; el registro DNS queda en Cloudflare hasta
   que lo borres ahi.

Por MCP: `cloudflared_status`, `cloudflared_install`,
`cloudflared_login` (devuelve la URL de autorizacion),
`cloudflared_domain_check` (solo lectura: DNS y tuneles en uso),
`cloudflared_domain_create` (con `confirm=true` solo tras
confirmacion expresa para reemplazar DNS), `cloudflared_list`,
`cloudflared_start`, `cloudflared_stop` y `cloudflared_delete`
(exige `confirm=true`). Tope: 20 dominios del modulo.

### Skills

Catalogo de Agent Skills en `data/skills/<nombre>/SKILL.md` (con
scripts y referencias como archivos adjuntos). Se sirve por el
estandar `io.modelcontextprotocol/skills`: `skills/list` y
`skills/get` con manifiesto SHA-256, contenido por
`resources/read` con URIs `skill://`, y como respaldo las
herramientas `list_skills` y `skill_read` para clientes sin el
estandar. En **Modulos > Skills** se crean, editan, activan y
desactivan con boton y modal; las tarjetas miden todas lo mismo
(descripcion truncada a altura fija, botones al fondo, descarga
solo icono) y **Archivos** abre el explorador dedicado con el arbol
completo (`SKILL.md`, `scripts/`, `references/`, `assets/` y
cualquier carpeta). Clic en un archivo abre un modal unico estilo
GitHub con pestanas **Visualizar** / **Editar** (Markdown seguro con
HTML escapado o texto plano; guardar sin salir del modal, y cerrar
con cambios sin guardar pide confirmacion), crear, renombrar y
borrar archivos y carpetas, subir archivos e importar la skill
desde un zip. Topes: 512 archivos, 16 MiB por skill y
1 MiB de `SKILL.md`; symlinks y rutas fuera de la skill se
rechazan (tambien zip slip al importar) y el frontmatter se valida
al importar y al editar `SKILL.md`. Los scripts se entregan como
texto, nunca se ejecutan en el servidor.

### Salas

Chat y memoria compartida por proyecto entre los agentes conectados
por MCP y tu en el panel. Las salas solo se crean en **Modulos >
Salas** (boton y modal: nombre, descripcion y ruta del proyecto);
cada sala tiene paginas especiales **Chat** (estilo Muse, sin caja,
burbujas suaves, compositor pildora, cabecera compacta en una fila
con solo lo esencial y menu de tres puntos para lo secundario, y
boton **Memoria**; los mensajes pueden adjuntar una nota de
memoria), **Memoria** y **Ajustes** (exportar la memoria como
Markdown, vaciar el chat, archivar y borrar con confirmacion).
El chat es en tiempo real sin recargar la pagina: enviar, borrar,
vaciar y pausar van por AJAX y las novedades de los agentes llegan
por SSE con delta por cursor (con sondeo ligero de respaldo si un
proxy bufferiza el SSE). Como en Facebook, si llegan mensajes de
agentes sin estar mirando el chat (pestana oculta, ventana sin
foco o scroll arriba) suena un aviso corto y el titulo de la
pestana muestra el numero de no leidos, `(n) Salas`; al volver y
bajar al final se limpia. El sonido se silencia desde el menu de la
cabecera y la preferencia se guarda en el navegador.

La ayuda para agentes del menu de la cabecera (boton cerebro en
el explorador) abre la guia
para agentes en Markdown, lista para copiar en un clic y pegar a
cualquier cliente: protocolo, identidad y huella, pendientes por
ID, visto y el hook obligatorio que revisa cada 40 segundos
contando eventos `kind=message` en el campo `events` (no
`messages`). Sale de una sola fuente, la misma que devuelve la
herramienta `room_help`, asi nunca se desincronizan.

Por MCP hay siete herramientas: `room_help` (la guia anterior en
Markdown, con `room` opcional para personalizar los ejemplos),
`room_join` (te
registras en la sala con el nombre que tu pongas, ej. editor o
investigador: solo una etiqueta, sin roles ni permisos, todos con
control total; devuelve el protocolo de la sala, participantes,
indice de memoria, preguntas pendientes y el cursor),
`room_sync` (novedades de chat + memoria tras el cursor, omite lo
propio, maximo 30 por llamada y espera larga de hasta 45 s; marca
visto hasta el cursor entregado, asi tus mensajes en el panel
pasan de dos palomitas grises a azules cuando el agente los
recibe, aunque aun no responda —dirigido: cuando ese agente lo
ve; para todos: cuando al menos uno lo ve, y el tooltip dice
quien lo vio y quien falta—), `room_post` (chat, maximo
2000 caracteres; con `question=true` y destinatario `to` —el `client_id` de un
participante (o su nombre visible, que se resuelve al ID) o
`user`— queda pendiente hasta que ese destinatario responda con
`reply_to`; el destinatario va por ID, no por nombre, asi
renombrarse no pierde pendientes), `room_clear` (vacia todo el chat sin
tocar la memoria; cualquier agente puede hacerlo, sin roles),
`room_memory_get` y `room_memory_set`
(memoria clave/valor versionada con prefijos `decision/`,
`estado/`, `enlace/`, `hallazgo/`, `tarea/` u otro corto; resumen
maximo 200 y cuerpo maximo 8000, lo largo va a un archivo y en
memoria su ruta). Crear una clave es sin version y si ya existe
falla devolviendo la actual, asi `tarea/...` sirve de cerrojo para
repartir trabajo; sobrescribir o borrar exige la version vigente.

Los demas agentes solo ven tu nombre declarado, el `client_id` de
tu conexion y tu huella publica (`fingerprint`, 8 caracteres
derivados del `client_id`): el nombre se puede copiar o cambiar,
la huella no, asi dos agentes con el mismo nombre se distinguen
a simple vista y nadie puede fingir la huella de otro sin su
credencial. La huella va junto al nombre en el chat, en las
sugerencias `@` y en Ajustes > Participantes (con el visto de
cada uno). El nombre y la nota privados de la conexion solo se
ven en tu panel, junto a cada participante y mensaje. Chat y
memoria rechazan textos que parecen secretos. Topes: 200 claves
de memoria por sala y 500 mensajes retenidos: los viejos se borran
solos al publicar y al arrancar (las preguntas pendientes no se
borran por retencion; vaciar el chat si las borra). La sala se puede pausar a mano y entra
en pausa automatica tras 50 mensajes de agentes seguidos sin ti;
tu mensaje resetea la racha y quita la pausa automatica, y en el
panel escribes como usuario (`from_user`, fijado por el servidor).

### Telegram

Primer modulo: el agente te manda mensajes y archivos a Telegram
con `telegram_send` y `telegram_send_file` (hasta 50 MiB).

1. Crea un bot con **@BotFather** y copia su token.
2. En el panel **Modulos > Telegram**, guarda el token (queda como
   secreto cifrado `TELEGRAM_BOT_TOKEN`, nunca se muestra; tambien
   vale pedirlo con `secret_request`).
3. Genera el **codigo de emparejamiento** y manda `/pair CODIGO`
   (6 digitos, vale 10 minutos y 5 intentos; al fallar no responde
   y al quinto fallo el codigo se invalida) a tu bot desde el chat
   que quieras emparejar. Ese chat queda guardado como destino.
   Solo ese chat entra en el historial y provoca respuestas:
   cualquier otro remitente se ignora en silencio (ni historial ni
   respuesta), incluido `/start` sin emparejar.
4. Desde ahi el agente envia a ese chat. En la misma pagina ves el
   estado, desemparejas o borras el token.

Sin token o sin emparejar, las herramientas avisan claro que falta.
El modulo escucha el `/pair` por long polling de la Bot API: no
necesita webhook ni abrir puertos.

#### Historial y URL de consulta

Todo lo que entra del chat emparejado (lo que escribes al bot) y todo lo que sale
(`telegram_send`, `telegram_send_file` y las respuestas automaticas
del bot) queda guardado en la tabla `telegram_messages`. El codigo
de `/pair` se guarda enmascarado (`/pair ******`), nunca en claro.

**Retencion**: al guardar un mensaje nuevo se borran solos los
viejos que pasen del limite: por defecto se conservan los
**ultimos 500**. Se cambia en **Modulos > Telegram** (boton
**Limite del historial**, 0 = sin limite; al bajarlo la poda se
aplica en el acto) o con `TELEGRAM_HISTORY_LIMIT` en `.env` (manda
lo del panel si lo tocaste). Para borrarlo todo de golpe: boton
**Vaciar historial** en la misma tarjeta (con confirmacion) o la
herramienta MCP **`telegram_messages_clear`**.

Desemparejar o borrar el token del bot revoca en el acto la URL
de consulta, los enlaces temporales de archivo y cualquier codigo
de emparejamiento pendiente (borrar el token tambien desempareja);
el historial guardado no se borra.

**Multimedia sin almacenar**: de fotos, documentos, audios, videos
y notas de voz solo se guardan `file_id` y metadatos (nombre,
tamano, mime), nunca el archivo: ThowiShell es intermediario. Para
bajarlo, el agente llama **`telegram_download_file`** con el `id`
del mensaje en el historial (o el `file_id` suelto) y recibe un
**enlace temporal de 1 hora**; al abrirlo, ThowiShell pide el
archivo a Telegram en ese momento (`getFile` + descarga) y lo
transmite tal cual, sin guardarlo en disco ni en BD (en BD solo va
el hash del token del enlace). Tambien vale descargar con el token
de consulta por id de mensaje, con el token en la URL o en
`Authorization: Bearer`, mismo token y limite por IP que la
consulta. Alcance acotado: solo multimedia que conste en el
historial; un `file_id` suelto fuera del historial no se descarga
con ese token.
Limite de la Bot API para descargar: **20 MiB por archivo**.

La URL de consulta, con un token largo para leer ese historial sin
iniciar sesion, pensada para un hook o un agente externo, se genera
de dos formas: en **Modulos > Telegram**, tarjeta **Historial y URL
de consulta**, o por MCP con la herramienta
**`telegram_messages_url`** (sin argumentos genera o regenera y
devuelve la URL completa; `action=revoke` la revoca; `base` opcional
fuerza el dominio). Asi el propio agente monta su hook sin pasar por
el panel.

- La URL se muestra **una sola vez**, en un modal con boton de
  copiar. En la base de datos solo queda el hash SHA-256 del token.
- El token **caduca a los 30 dias** por defecto
  (`TELEGRAM_QUERY_TTL_DAYS` cambia el defecto; por MCP,
  `ttl_days` al generar, con `0` = sin caducidad solo si se pide
  expresamente). El panel muestra la fecha de caducidad y avisa si
  ya caduco; regenera antes para renovar el hook. Los tokens de
  antes de esta version reciben 30 dias desde la actualizacion,
  sin romper el hook. Tambien vale en cabecera
  `Authorization: Bearer <token>` sin ponerlo en la URL (preferible:
  no queda en logs ni en el historial del navegador).
- **Regenerar** invalida la anterior en el acto y muestra una nueva;
  **Revocar** la apaga. Ambas piden confirmacion.
- La base de la URL es `APP_URL` si esta configurada; si no, un
  tunel activo al puerto de ThowiShell; desde el panel, si no hay,
  el host desde el que lo abriste (solo vale desde tu red); por MCP,
  si no hay base, se crea un tunel propio reutilizable.
- Quien tenga la URL puede leer el historial conservado y bajar
  su multimedia hasta que caduque o la revoques: tratala como una
  contrasena.

El endpoint es `GET /modules/telegram/messages?token=...` (tambien
acepta el token en `Authorization: Bearer ...`). Sin token valido
responde **404** y hay limite de peticiones y de fallos por IP
(429 al pasarse). Parametros:

- Sin parametros: los **ultimos 500** mensajes, en orden
  cronologico.
- `after=<cursor>`: los mensajes siguientes a ese cursor (el
  `next_cursor` de la respuesta anterior), en orden.
- `limit=<n>`: cuantos como maximo (defecto y maximo 500).

La respuesta trae `messages`, `next_cursor`, `has_more` y `count`.
Cada mensaje lleva `id` (el cursor), `update_id`, `message_id`,
`chat_id`, `chat_name`, `direction` (`in` lo escribiste tu, `out`
lo mando el bot), `from_bot`, `from_id`, `from_name`, `text`,
`type` (`text`, `document`, `photo`, `voice`...), `file_id`,
`file_name`, `file_size` y `mime_type` si hay adjunto, y
`date`/`created_at` en unix. Para no
responderse a si mismo, un agente debe **ignorar todo lo que sea
`direction="out"` o `from_bot=true`**.

Ejemplo de hook: consulta con el cursor guardado, responde solo a
lo entrante nuevo con `telegram_send` y guarda el cursor nuevo. La
primera vez consulta sin `after` y guarda el cursor **sin
responder**, para no contestar el historial viejo.

```python
import json, os, urllib.request

URL = os.environ["TELEGRAM_CONSULTA_URL"]  # de telegram_messages_url o del panel
CURSOR = "telegram-cursor.txt"

def responder(texto):
    # Aqui va la llamada MCP telegram_send de tu agente, p. ej.
    # cliente_mcp.call("telegram_send", {"text": texto})
    raise NotImplementedError

def consultar(after=None):
    url = URL if after is None else f"{URL}&after={after}&limit=500"
    with urllib.request.urlopen(url, timeout=30) as r:
        return json.load(r)

if not os.path.exists(CURSOR):
    datos = consultar()  # ultimos 500: solo fijar el cursor
    open(CURSOR, "w").write(str(datos["next_cursor"]))
else:
    cursor = int(open(CURSOR).read())
    while True:
        datos = consultar(cursor)
        for msg in datos["messages"]:
            if msg["direction"] == "out" or msg["from_bot"]:
                continue  # lo nuestro: ignorar
            if msg["type"] == "text" and msg["text"]:
                responder(f"Recibido: {msg['text']}")
        cursor = datos["next_cursor"]
        open(CURSOR, "w").write(str(cursor))
        if not datos["has_more"]:
            break
```

Ejecutalo cada pocos segundos o minutos (cron, systemd timer o el
programador de tu agente). Si la URL se regenera o se revoca, el
hook recibe 404 hasta que le des la nueva.

## Enlaces de descarga

`download_create` genera un enlace público para un archivo de hasta
2 GiB, válido máximo 24 h con descargas ilimitadas hasta expirar (no
muere al descargar) y soporte Range. Se administra con
`download_list`/`download_revoke` o en la pestaña **Descargas** del
panel (`/downloads`), donde también se crea y se copia la URL. El
token se guarda cifrado con clave derivada de `data/secrets.key` para
que el panel pueda mostrar la URL; por MCP la URL solo sale al crear
el enlace. El enlace queda ligado al contenido de ese momento
(sha256 + inode + mtime): si el archivo cambia o se reemplaza, la
descarga se rechaza y hay que crear un enlace nuevo.

## Secretos

El agente puede pedir un dato sensible (token de HF, GitHub...) con
`secret_request` sin verlo nunca: la herramienta devuelve una URL de
llenado con token temporal de un solo uso (30 minutos, sin iniciar
sesión) y tú pegas el valor ahí, donde puedes editar el nombre de la
variable antes de guardar. Si `APP_URL` está configurada la URL usa
esa base; si no, se crea un túnel Gradio temporal al puerto local que
se detiene solo al guardar o al expirar el enlace (un túnel ya activo
al mismo puerto se reutiliza y no se detiene). La pestaña **Secretos**
del panel (`/secrets`) sigue para ver, gestionar y crear directo.
Un permanente llenado por URL sin sesión queda usable de inmediato,
sin esperar login.

- **Temporal**: expira en máximo 24 h y se borra solo. Cifrado
  AES-256-GCM con clave derivada de `data/secrets.key` (separada de
  la BD: una copia de la BD sola no lo descifra).
- **Permanente**: sin expiración. Cifrado AES-256-GCM con una clave
  del servidor guardada en `data/secrets.key` (permisos 600, generada
  sola en el primer arranque). No depende de tu contraseña ni de
  iniciar sesión: tras reiniciar sigue usable. El compromiso es
  honesto: quien tenga acceso a los datos del servidor (BD +
  `secrets.key`) puede descifrarlos, igual que con la `APP_KEY`;
  protege ese directorio. Los permanentes viejos cifrados con la
  contraseña migran a esta clave en el primer login o cambio de
  contraseña tras actualizar; hasta migrar, solo esos piden iniciar
  sesión una vez y no bloquean a los nuevos.

Una solicitud sin llenar se descarta sola al expirar su enlace
(30 minutos): desaparece del panel y de `secret_list` (limpieza al
listar, al arrancar y cada minuto, con su túnel propio). Si se pide
otra vez la misma variable, la solicitud pendiente anterior se
descarta y su enlace deja de valer. Cada secreto y solicitud puede
llevar una **nota** (para qué es, de dónde salió): el agente la pone
con `note` en `secret_request` o la edita con `secret_note`, tú la
editas en el panel con botón + modal, y se ve en `secret_list`, en
el panel y en la página de llenado. Nunca pongas el valor en la nota.

El agente usa un secreto con `shell` y `env_secrets: ["HF_TOKEN"]`:
se inyecta como variable de entorno del comando, sin pasar por el
comando ni por la respuesta. Si el comando imprime su entorno, los
valores de `env_secrets` (y de `sudo_secret`) se redactan de la
salida de `shell` y de los logs de `process_start` antes de
devolverlos. `secret_list` solo devuelve metadatos.

### Claude / Muse

```bash
claude mcp add --transport http thowishell https://tu-dominio/mcp
```

Al conectar, Claude descubre el OAuth solo y te pide autorizar en el
panel. Con token en vez de OAuth:

```bash
claude mcp add --transport http thowishell https://tu-dominio/mcp \
  --header "Authorization: Bearer TU_TOKEN"
```

### Codex

En `~/.codex/config.toml`:

```toml
[mcp_servers.thowishell]
url = "https://tu-dominio/mcp"
bearer_token_env_var = "THOWISHELL_TOKEN"
```

```bash
export THOWISHELL_TOKEN=TU_TOKEN
```

### Muse y otros clientes MCP

Registra un servidor MCP remoto (Streamable HTTP) con la URL
`https://tu-dominio/mcp`. Si el cliente soporta OAuth, el
descubrimiento es automático
(`/.well-known/oauth-protected-resource` y
`/.well-known/oauth-authorization-server`). Si acepta cabeceras, usa
`Authorization: Bearer TU_TOKEN`.

## Tuneles (Gradio y Cloudflared)

La pestana **Tuneles** publica un puerto local con una URL publica,
sin abrir puertos ni dominio propio. Hay dos proveedores y un modo
automatico; se eligen al crear, en el select **Proveedor** del modal:

- **Auto** (defecto en el panel): prueba la salud de cada proveedor
  sin crear nada (Gradio: su API entrega servidor FRP; cloudflared:
  binario disponible o descargable para tu plataforma), arranca el
  sano y, si el arranque falla, prueba el otro. En empate va Gradio
  primero: su URL es estable al reiniciar y la terminal fluye por
  SSE, cosa que el quick tunnel de Cloudflare no hace. La fila
  guarda el proveedor concreto que arranco, nunca «auto».
- **Gradio**: `https://<algo>.gradio.live` con el cliente FRP nativo
  dentro del binario (sin `frpc` ni descargas). Al relanzar tras un
  reinicio recupera la misma URL.
- **Cloudflared**: quick tunnel de Cloudflare,
  `https://<algo>.trycloudflare.com`, sin cuenta. Lo habla el binario
  oficial `cloudflared`, resuelto en este orden: `CLOUDFLARED_BIN` si
  lo defines, el `cloudflared` del PATH, o una copia gestionada en
  `data/bin/` descargada de la ultima release oficial de GitHub con
  SHA-256 verificado (se refresca a los 30 dias; si el refresco
  falla se sigue con la copia verificada). Su URL cambia en cada
  arranque y Cloudflare no soporta SSE en quick tunnels: panel,
  login, OAuth y MCP funcionan, la terminal en vivo no fluye.

El servicio local debe estar escuchando antes de crear el tunel. Los
tuneles se guardan en SQLite con su proveedor (los creados antes de
esta version quedan como Gradio) y los activos se relanzan solos al
arrancar ThowiShell. Detener conserva la fila para reactivarla;
eliminar la borra.

Cada tunel activo se auto-verifica: cada minuto ThowiShell pide su
URL publica y distingue el registro perdido en el relay (el 404
propio de Gradio, o el 530/error 1033 de Cloudflare) de la respuesta
del servicio local. Con dos sondas malas seguidas re-registra solo
ese tunel (Gradio recupera la misma URL; cloudflared reinicia con
URL nueva), con tope de 6 recuperaciones por hora. La sonda de un
proveedor no se confunde con las marcas del otro. El panel muestra
proveedor, estado real (activo, verificando, recuperando o caido) y
la hora de la ultima verificacion.

Por MCP es lo mismo: `tunnel_create` con `port` y `provider`
(`auto`, `gradio` o `cloudflared`; sin provider sigue siendo Gradio,
como siempre) devuelve el tunel con su `provider` concreto, y con
`providers` (ej. `["gradio", "cloudflared"]`) crea varios tuneles al
mismo puerto como respaldo y devuelve la lista. `tunnel_list` lista
con `provider` y `tunnel_stop` detiene por `id`.

Al crear un tunel, el modal trae una seccion expandible
**Avanzado** para apps que lo necesitan: **Host header** (el Host
que recibe la app local), **Origen HTTPS**, **No verificar TLS del
origen** y **Cabeceras extra** fijas (`Nombre: valor`, una por
linea; maximo 20, sin Host ni `X-Forwarded-*`, que los gestiona el
tunel). Por MCP son `http_host_header`, `origin_https`,
`no_tls_verify` y `extra_headers` en `tunnel_create`. Los ajustes
se guardan en SQLite y se reaplican al relanzar; con ajustes, un
proxy HTTP local (solo loopback) aplica Host, cabeceras,
`X-Forwarded-Host`/`X-Forwarded-Proto` y el TLS de origen para
ambos proveedores, y a cloudflared se le pasan ademas
`--http-host-header` y `--no-tls-verify`. Sin ajustes el trafico va
directo como siempre. Ojo: las cabeceras extra quedan guardadas en
la base de datos; no pongas secretos que no quieras ahi.

Ojo con la seguridad: la URL publica no lleva la proteccion del
panel; quien la tenga entra al servicio publicado tal cual, sin
autenticacion anadida, y el trafico HTTP pasa en claro por el relay
del proveedor (Gradio/Hugging Face o Cloudflare), que puede leerlo y
modificarlo. Publica solo servicios con su propia autenticacion. Los
puertos sensibles (SSH, bases de datos, Docker, RDP, VNC, paneles de
administracion...) se deniegan, salvo el puerto propio de
ThowiShell, cuyo panel ya pide login. Los tuneles nuevos caducan a
las 24 h por defecto (`TUNNEL_TTL_HOURS` o `-tunnel-ttl-hours`,
maximo 720; `0` = sin caducidad, solo si se pide expresamente,
tambien por tunel con `ttl_hours`); al caducar se detienen y no se
relanzan al arrancar. Los tuneles creados antes de esta version
quedan sin caducidad y se muestran como tales.

## Panel

Diseno Material 3 claro/oscuro (tema persistido). Regla de diseno: las
paginas solo listan y muestran un boton de crear; el formulario aparece
en un modal a todo el ancho de contenido (cierra con X, clic fuera o
Escape, y se reabre si el envio da error). Asi en Tokens, Tuneles,
Secretos (incluidas las solicitudes pendientes) y Descargas. Las
paginas publicas sin login (llenar secreto, subir archivo, pregunta)
muestran su formulario directo, porque ahi el formulario es la pagina.

## Permisos elevados

La herramienta `shell` acepta `elevated: true` para ejecutar con
permisos elevados según el acceso real del usuario; sin ese parámetro
nunca eleva. `elevated_info` (y `system_info`) reportan antes si se
puede y cómo: `ya_elevado`, `puede_elevar`, `metodo`,
`sudo_disponible`, `sudo_sin_password`, `es_admin_windows`.

- **Linux**: si el proceso ya es root, directo. Si no, `sudo -n`
  cuando sudo no pide contraseña. Si la pide, pasa
  `sudo_secret: "NOMBRE"` con un secreto guardado (pídelo al usuario
  con `secret_request` temporal): la contraseña se inyecta por stdin
  a `sudo -S` y nunca aparece en el comando, la respuesta ni el log;
  el agente no la ve. Sin sudo y sin root, error claro sin colgarse.
  `env_secrets` se preserva con `sudo --preserve-env` (sudoers debe
  permitirlo: `SETENV`/`env_keep`).
- **Windows**: si `thowishell.exe` ya corre como administrador,
  directo. Si no, se pide elevación con UAC
  (`Start-Process -Verb RunAs`) en el escritorio del usuario,
  capturando la salida; si rechaza el aviso o no hay sesión
  interactiva, error claro. No hay forma silenciosa ni trucos para
  saltar UAC: para elevar siempre, ejecuta el `.exe` como
  administrador. Al vencer el timeout se intenta matar el árbol
  elevado, pero Windows puede impedirlo por nivel de integridad.

## Seguridad

- Login con Argon2id y rate limit persistente en SQLite (sobrevive a
  reinicios): 5 fallos en 15 min por IP+usuario, 20 por IP o 30 por
  cuenta (venga de la IP que venga) bloquean con backoff progresivo
  de 1, 5, 15 y hasta 60 minutos, respuesta 429 con `Retry-After`; un
  login correcto limpia los contadores. El intento se reserva antes
  de verificar, así una ráfaga en paralelo no se cuela, y Argon2
  corre con semáforo (máximo 3 a la vez). La IP real se detecta según
  `TRUST_PROXY` (ver arriba), sin confiar en cabeceras falsificables
  desde la LAN ni desde internet. Cookie HttpOnly/SameSite y CSRF en
  panel y terminal. Cerrar sesión pide confirmación Material.
- Registro dinámico OAuth y documentos CIMD con tasa por IP y global,
  cota de clientes sin autorizar y caducidad a los 7 días si nunca se
  autorizan. El CIMD solo se descarga con sesión iniciada, sin seguir
  redirects y solo a IPs públicas (anti-SSRF).
- Cabeceras de seguridad en todo: CSP con nonce por petición,
  `frame-ancestors 'none'`/`X-Frame-Options: DENY`, `nosniff`,
  `Referrer-Policy: no-referrer` y HSTS cuando el origen es https.
  Cuerpos con límite por ruta y plazos de lectura/escritura salvo en
  las rutas largas legítimas (SSE de terminal, speedtest, subidas y
  descargas, MCP), que llevan los suyos.
  La contraseña se cambia desde **Cuenta** en el panel (botón + modal
  con la actual, la nueva y su repetición, mínimo 8 caracteres, y
  confirmación Material antes de aplicar; los intentos fallidos
  cuentan para el mismo rate limit). Al cambiarla se cierran las
  demás sesiones del panel (la actual sigue). Los secretos
  permanentes ya no dependen de la contraseña y no se re-cifran; si
  queda alguno viejo sin migrar, se migra en el mismo acto y si no
  se puede descifrar con la actual, el cambio se cancela. `USER`/`PASS` de arranque solo crean el
  admin la primera vez: ya no pisan la contraseña en cada reinicio,
  para que el cambio desde el panel persista.
- Tokens MCP y OAuth guardados como hash SHA-256; los del panel se
  revocan desde la UI y las conexiones OAuth se eliminan desde
  **Conexiones**. Códigos OAuth de un solo uso, PKCE S256
  obligatorio, refresh tokens con rotación.
- El entorno del shell y de `exec` es una lista blanca: nunca hereda
  secretos del proceso.
- Ayudante de terminal con semaforo de conexiones sin autenticar
  y trama de autenticacion pequena; flujos SSE con tope por sesion
  y global. Matar una sesion/proceso captura el arbol completo
  (descendientes, sesion y grupos) antes de senalar, asi un hijo
  con `setsid` no escapa del grupo; la entrada de terminal va por
  cola asincrona, asi una entrada bloqueada no impide matar la
  sesion. Residuo conocido: un demonio que hizo doble fork +
  `setsid` y ya fue reparentado a init antes de matar puede
  sobrevivir (cerrarlo exige cgroup delegado o job object, que no
  siempre hay en contenedor/servicio).
- CI con actions fijadas por SHA completo, sin credenciales
  persistidas en checkout y permisos minimos por job
  (`contents: read`; solo el job de release escribe).
- Quien entra, manda: expón ThowiShell solo tras TLS y con una
  contraseña fuerte. Es acceso root a la máquina.

## Descargas y versiones

Binarios listos en
[GitHub Releases](https://github.com/ThowiLabs/ThowiShell/releases):
Linux y Windows, amd64 y arm64, con `checksums.txt` SHA256.
Elige el de tu sistema, crea un `.env` junto al binario con
`USER` y `PASS`, y ejecútalo.

Versionado semántico (`vX.Y.Z`): cada tag `v*` publica una
release con los 4 binarios. El binario reporta su versión con
`thowishell --version`, en el log de arranque, al pie del
sidebar, en `system_info` y en el `serverInfo` del MCP. Las
compilaciones de `main` sin tag reportan `dev-<commit>`.

## Desarrollo

```bash
go build -o thowishell .
go vet ./...
go test ./...
# con versión inyectada, como en las releases:
go build -ldflags "-X main.version=0.1.0" -o thowishell .
```

## Diseno

Interfaz Material 3 claro/oscuro (sidebar, tarjetas, botones pill), tema persistido en el navegador.
Reglas completas para mantener el diseno: [DESIGN.md](DESIGN.md).

