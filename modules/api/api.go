// Paquete api: contrato entre el nucleo de ThowiShell y los modulos.
//
// Cada modulo vive en su carpeta (modules/<id>) y se registra solo
// con init() llamando a Register. El nucleo no importa ningun modulo
// concreto: main importa modules/all, que a su vez importa los
// modulos presentes. Para quitar un modulo del binario basta borrar
// su carpeta y su linea en modules/all/all.go; el resto compila sin
// cambios porque nada del nucleo depende de el.
//
// Un modulo aporta herramientas MCP (con prefijo <id>_), paginas y
// rutas del panel, tablas propias (via Core.DB) y trabajo en segundo
// plano (goroutine atada al contexto de Start o procesos del nucleo).
// Recibe del nucleo solo la interfaz Core: BD, secretos, procesos,
// guardian y helpers del panel. Activar/desactivar se hace en el
// panel sin recompilar: desactivado, sus herramientas y paginas
// desaparecen. En el sidebar solo va la entrada Modulos: cada
// modulo se abre desde su tarjeta en esa pagina. Si Start falla o entra en panico, el nucleo lo deja
// desactivado con el error visible y el resto sigue.
package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"sync"
)

// Manifest describe el modulo en la pagina Modulos del panel.
type Manifest struct {
	ID          string // identificador corto, prefijo de herramientas (ej. "telegram")
	Name        string // nombre visible (ej. "Telegram")
	Description string // una linea: que hace
	Version     string // version del modulo (ej. "0.1.0")
	Icon        string // SVG inline (viewBox 24, trazo currentColor como el resto)
}

// Tool es una herramienta MCP del modulo. El nucleo exige que Name
// empiece por "<id>_" para que no choque con las del nucleo.
type Tool struct {
	Name string
	// ExactName permite un nombre sin prefijo <id>_ (ej. list_skills
	// del modulo Skills, nombre que ya esperan los clientes). El
	// nucleo lo rechaza si choca con una herramienta suya.
	ExactName   bool
	Description string
	InputSchema map[string]any // JSON Schema del objeto de argumentos
	// Call ejecuta la herramienta: texto de salida y si es error,
	// igual que las herramientas del nucleo.
	Call func(args json.RawMessage) (string, bool)
	// CallWithContext es Call recibiendo ademas la identidad de la
	// conexion que llama (solo su client_id). Si esta definido, el
	// nucleo lo usa en vez de Call. Los modulos que no lo necesitan
	// siguen con Call sin cambios.
	CallWithContext func(ctx CallContext, args json.RawMessage) (string, bool)
}

// CallContext es la identidad de la conexion MCP que llama a una
// herramienta de modulo. Solo lleva el client_id (OAuth) o
// "token:<id>" para un token Bearer estatico: el nombre y la nota
// privados de la conexion nunca viajan aqui, para que ningun modulo
// pueda filtrarlos a otros clientes MCP.
type CallContext struct {
	ClientID string
}

// Route es una ruta HTTP del modulo. Las rutas viven bajo
// /modules/<id>/... y por defecto exigen sesion del panel (y CSRF en
// POST) igual que el resto de paginas. Public=true las deja sin
// sesion (webhooks); el modulo responde de su seguridad.
type Route struct {
	Method  string // GET o POST
	Path    string // ruta exacta, ej. /modules/telegram
	Public  bool
	Handler http.HandlerFunc
}

// Module es lo que implementa cada modulo.
type Module interface {
	Manifest() Manifest
	// Start arranca el modulo (tablas propias, goroutines). El
	// contexto se cancela al desactivarlo o apagar ThowiShell.
	// Devolver error lo deja desactivado sin tumbar el resto.
	Start(ctx context.Context, core Core) error
	// Stop detiene lo que Start arranco. Debe ser idempotente.
	Stop() error
	Tools() []Tool
	Routes() []Route
	// Page es la ruta de la pagina del modulo (ej. /modules/telegram)
	// o "" si no tiene. Se abre desde su tarjeta en la pagina
	// Modulos; los modulos nunca van en el sidebar.
	Page() string
}

// RPCError es un error JSON-RPC de un metodo MCP de modulo.
type RPCError struct {
	Code    int
	Message string
}

// MCPMethod es un metodo JSON-RPC extra que aporta un modulo
// (ej. skills/list del estandar io.modelcontextprotocol/skills).
type MCPMethod struct {
	Name string
	Call func(params json.RawMessage) (any, *RPCError)
}

// MCPMethoder es opcional: metodos MCP propios del modulo.
type MCPMethoder interface {
	MCPMethods() []MCPMethod
}

// CapabilityProvider es opcional: capacidades extra para el
// initialize MCP (resources, extensions...). Se fusionan con las
// del nucleo; tools nunca se pisa.
type CapabilityProvider interface {
	Capabilities() map[string]any
}

// ConfigValuer es opcional: el nucleo puede exponer valores de
// configuracion no sensibles por nombre (ej. CLOUDFLARED_BIN) a los
// modulos que lo pidan con type assertion. Nunca secretos: el
// nucleo decide la lista permitida y devuelve "" para el resto.
type ConfigValuer interface {
	ConfigValue(name string) string
}

// ConnectionLabeler es opcional: etiqueta privada de una conexion
// (nombre y nota puestos por el usuario) SOLO para el panel. El
// nucleo la ofrece a los modulos que la pidan con type assertion;
// nunca debe salir en una respuesta MCP, donde los demas clientes
// solo ven el client_id.
type ConnectionLabeler interface {
	ConnectionLabel(clientID string) (name, note string, found bool)
}

// Statuser es opcional: estado corto para la pagina Modulos
// (ej. "sin token", "emparejado con @usuario").
type Statuser interface {
	Status() string
}

// Core es todo lo que el nucleo ofrece a un modulo. Nada mas: el
// modulo no importa el paquete main ni conoce sus tipos.
type Core interface {
	// DB es la SQLite compartida; las tablas del modulo llevan su
	// prefijo (ej. telegram_state) y se crean en Start.
	DB() *sql.DB
	// DataDir es la carpeta de datos de la instancia.
	DataDir() string
	// ClientIP devuelve la IP real del cliente segun TRUST_PROXY
	// del nucleo (misma deteccion que el rate limit de login):
	// las cabeceras de proxy solo se leen si la conexion directa
	// viene de un proxy confiable.
	ClientIP(r *http.Request) string
	// PublicBase devuelve la base publica para armar URLs que se
	// comparten fuera del panel: APP_URL si esta configurada; si no,
	// un tunel activo al puerto de ThowiShell (sin crear ninguno ni
	// apropiarse de los de enlaces temporales); si no hay, el origen
	// del request (esquema + Host). Nunca crea tuneles: quien la usa
	// para una URL larga debe avisar de que sin APP_URL ni tunel la
	// URL solo vale desde donde se genero.
	PublicBase(r *http.Request) string
	// EnsurePublicBase es PublicBase sin request (herramientas MCP):
	// APP_URL, un tunel activo reutilizable o, si no hay, crea un
	// tunel propio con ese nombre que queda activo y reutilizable.
	EnsurePublicBase(name string) (string, error)
	// Secret devuelve el valor de un secreto guardado. Nunca lo
	// imprimas ni lo devuelvas en una herramienta.
	Secret(name string) (string, error)
	// SaveSecret guarda un secreto permanente cifrado (pisa el
	// anterior con el mismo nombre).
	SaveSecret(name, description, note, value string) error
	// DeleteSecret elimina un secreto por nombre.
	DeleteSecret(name string) bool
	// GuardianAlerts devuelve los avisos activos del guardian
	// (vacio si todo esta bien).
	GuardianAlerts() []string
	// StartProcess arranca un comando en segundo plano como
	// process_start y devuelve id y pid.
	StartProcess(name, command, cwd string) (id int64, pid int, err error)
	// StopProcess detiene un proceso en segundo plano por id.
	StopProcess(id int64, force bool) error
	// CSRFToken es el token CSRF de la sesion para formularios.
	CSRFToken(r *http.Request) string
	// RenderPage pinta una pagina del panel con layout y sidebar
	// compartidos; body es el HTML del contenido (ya escapado).
	RenderPage(w http.ResponseWriter, r *http.Request, title, body string)
	// Modal envuelve un formulario en el dialogo del panel.
	Modal(id, title string, open bool, body string) string
	// ConfirmButton es un boton icono que pide confirmacion
	// Material antes de enviar el POST a action.
	ConfirmButton(action, title, text, label, icon, class string) string
	// Logf escribe en el log de ThowiShell con prefijo del modulo.
	Logf(format string, args ...any)
}

var (
	mu       sync.Mutex
	registry []Module
)

// Register anade un modulo al registro. Lo llama el init() de cada
// modulo; el orden de registro es el orden en el panel.
func Register(m Module) {
	mu.Lock()
	defer mu.Unlock()
	registry = append(registry, m)
}

// Registered devuelve los modulos registrados en este binario.
func Registered() []Module {
	mu.Lock()
	defer mu.Unlock()
	return append([]Module(nil), registry...)
}
