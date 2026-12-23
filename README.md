# ThowiShell

Terminal bash web + servidor MCP en un solo binario Go. Pensado para
contenedores y VMs: todo corre como root y quien se autentica tiene
permiso absoluto. No hay scopes ni niveles de permiso; el único scope
nominal OAuth es `root`.

Usa los componentes `terminal` (PTY real + xterm.js) y `design` de
[thowikit](https://github.com/ThowiLabs/thowikit). Sin CDN: todos los
assets van embebidos.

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
| `APP_URL` | — | URL pública fija, opcional. Si se define, fija el issuer OAuth y valida el Host. Si no, se deriva de cada petición (proxies y dominios no fijos). |
| `DATA_DIR` | `./data` | SQLite embebido y datos. Sin configuración de base de datos. |

La `APP_KEY` se genera sola en el primer arranque y queda persistida en
la base de datos. Nunca se pide.

Argumentos equivalentes: `-user`, `-pass`, `-port`, `-app-url`,
`-data-dir`, `-env` (ruta del `.env`, defecto `.env`).

Tras un proxy inverso con TLS, define `APP_URL=https://tu-dominio` si el
dominio es fijo; si no, déjala sin definir.

## Conectar un agente MCP

Endpoint: `https://tu-dominio/mcp` (Streamable HTTP). Dos vías:
OAuth 2.1 con registro dinámico y PKCE, o token Bearer creado en la
pestaña **Tokens** del panel (guardado como hash, revocable).

Herramientas: `exec`, `read_file`, `write_file`, `list_dir`,
`tunnel_create`, `tunnel_list`, `tunnel_stop`. Todo como root.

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

## Tuneles Gradio

La pestana **Tuneles** publica un puerto local con una URL publica
`https://<algo>.gradio.live`, sin abrir puertos ni dominio propio: el
cliente FRP nativo de Gradio va dentro del binario (sin `frpc` ni
descargas). El servicio local debe estar escuchando antes de crear el
tunel. Los tuneles se guardan en SQLite y los activos se relanzan solos
al arrancar ThowiShell, recuperando la misma URL. Detener conserva la
fila para reactivarla; eliminar la borra.

Por MCP es lo mismo: `tunnel_create` con `port` (y `name` opcional)
devuelve la URL publica, `tunnel_list` lista y `tunnel_stop` detiene
por `id`. Ojo: la URL publica no lleva la proteccion del panel; quien
la tenga entra al servicio publicado.

## Seguridad

- Login con Argon2id, rate limit, cookie HttpOnly/SameSite y CSRF en
  panel y terminal.
- Tokens MCP y OAuth guardados como hash SHA-256; los del panel se
  revocan desde la UI. Códigos OAuth de un solo uso, PKCE S256
  obligatorio, refresh tokens con rotación.
- El entorno del shell y de `exec` es una lista blanca: nunca hereda
  secretos del proceso.
- Quien entra, manda: expón ThowiShell solo tras TLS y con una
  contraseña fuerte. Es acceso root a la máquina.

## Desarrollo

```bash
go build -o thowishell .
go vet ./...
go test ./...
```
