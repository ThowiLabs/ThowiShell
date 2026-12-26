# Diseño de ThowiShell

Reglas para mantener el diseño y el estilo persistentes en todo el sitio.
Toda página nueva o cambio visual debe cumplirlas; si algo no encaja,
se ajusta este documento antes de inventar una variante.

## Base

- La referencia visual es el kit **Material Studio** (Material 3),
  guardado en `/workdir/material-ui-kit.html`. De ahí salen tokens,
  sidebar, tarjetas, botones, inputs y diálogos.
- El diseño se aplica a **todo** el sitio: panel (terminal, tokens,
  túneles, secretos, descargas, conectar), login, páginas públicas sin
  sesión (llenar secreto, subir archivo, pregunta, descarga) y la
  pantalla de autorizar OAuth. Ninguna página queda con estilo viejo.
- Sin frameworks, sin CDN, sin fuentes ni iconos externos: todo el
  CSS/JS va embebido en el binario.
- El estado anterior al rediseño quedó en el tag
  `respaldo-antes-material`, por si hay que volver atrás.

## Tokens de color

Solo se usan los tokens del kit, definidos una vez en `pageCSS`
(`ui.go`) como variables CSS. No se inventan colores sueltos en
páginas o componentes; si falta un color, se agrega como token para
claro y oscuro.

| Token | Claro | Oscuro | Uso |
| --- | --- | --- | --- |
| `--primary` | `#6750a4` | `#d0bcff` | Acción principal, enlaces, foco |
| `--on-primary` | `#fff` | `#381e72` | Texto sobre primario |
| `--primary-container` | `#eaddff` | `#4f378b` | Fondos suaves de acento |
| `--on-primary-container` | `#21005d` | `#eaddff` | Texto sobre contenedor primario |
| `--secondary-container` | `#e8def8` | `#4a4458` | Nav activa, botón ghost |
| `--on-secondary-container` | `#1d192b` | `#e8def8` | Texto sobre secundario |
| `--tertiary-container` | `#ffd8e4` | `#633b48` | Acentos terciarios |
| `--surface` | `#fdf7ff` | `#141218` | Fondo general |
| `--surface-container-low` | `#f7f1fa` | `#1d1a22` | Sidebar, tarjetas |
| `--surface-container` | `#f1ecf4` | `#211f26` | Diálogos, bloques de código |
| `--surface-container-high` | `#ece6f0` | `#2b2930` | Inputs, hover |
| `--surface-container-highest` | `#e6e0e9` | `#36343b` | Hover de inputs |
| `--on-surface` | `#1d1b20` | `#e6e0e9` | Texto principal |
| `--on-surface-variant` | `#49454f` | `#cac4d0` | Texto secundario |
| `--outline` | `#79747e` | `#938f99` | Bordes fuertes, línea de input |
| `--outline-variant` | `#cac4d0` | `#49454f` | Bordes suaves, separadores |
| `--danger` / `--danger-bg` | `#ba1a1a` / `#ffdad6` | `#ffb4ab` / `#601410` | Eliminar, errores |
| `--success` / `--success-bg` | `#386a20` / `#d7f5c1` | `#a5d68c` / `#203719` | Avisos de éxito |

- Radios: `--radius: 18px` en tarjetas, `--radius-sm: 12px` en
  bloques pequeños, 28px en diálogos, 100px (pill) en botones y nav.
- Sombra única `--shadow`, suave. Nada de sombras duras por componente.
- Tipografía del sistema: `Inter, Roboto, "Segoe UI", system-ui`,
  base 14px/1.5. Código en monoespaciada del sistema.

## Tema claro / oscuro

- Toggle de tema visible en la topbar del panel y en las páginas
  públicas.
- La elección persiste en `localStorage` (`thowishell-theme`).
- Sin elección guardada, manda `prefers-color-scheme` del sistema.
- Un script inline en el `<head>` fija el tema **antes de pintar**,
  para que no parpadee al cargar.
- Todo componente nuevo debe verse bien en ambos temas; si usa tokens,
  sale solo. Probar claro y oscuro antes de dar por bueno.

## Layout

- Sidebar fija de **252px** (`--side`) con marca y navegación por
  secciones; al fondo solo la versión. Ni Cuenta ni Salir van en el
  sidebar. La sección activa va resaltada con
  `--secondary-container`.
- Topbar fija con botón de menú, título de la sección, toggle de
  tema y **dropdown de usuario arriba a la derecha** estilo Google:
  avatar circular con el gatito morado (`assets/avatar-96/192` WebP/PNG,
  recorte circular), al clic tarjeta flotante Material
  con nombre de usuario, **Cuenta** y **Cerrar sesión**. Cierra con
  clic fuera, Escape y al elegir; flechas ↑/↓ recorren opciones,
  accesible por teclado y en móvil sigue en la topbar.
- En escritorio la sidebar se redimensiona arrastrando su borde
  derecho (200–420px, defecto 252px): el ancho se aplica en vivo
  con `--side`, se persiste en `localStorage`
  (`thowishell-side`) y se restaura sin parpadeo; doble clic en
  el borde restaura el defecto y con el borde enfocado las
  flechas ←/→ ajustan. En móvil no hay arrastre.
- En escritorio el menú colapsa la sidebar; en móvil (≤760px) la
  sidebar es overlay con scrim que cierra al tocar fuera.
- La sidebar **completa se desplaza como un solo bloque** cuando
  no cabe (marca, navegación y versión; contenedor
  `.sidebar-scroll` con `overflow-y:auto`, nunca solo la zona de
  links): una sola scrollbar global, fina (8px), redondeada tipo
  píldora flotante, **invisible en reposo** y revelada con
  transición suave al pasar el mouse sobre la sidebar o al
  enfocarla con teclado, en morado `--primary` semitransparente
  que se intensifica al pasar el mouse sobre la propia perilla
  (claro y oscuro, Firefox y WebKit). El handle de redimensionar
  queda fuera del área de la perilla para no taparla. En táctil
  el desplazamiento funciona igual, sin depender del hover.
- Contenido a todo el ancho útil (`main` con padding lateral fluido);
  la terminal usa el ancho completo.
- Encabezado de página: título a la izquierda y acción principal
  (crear) a la derecha, en la misma línea (`.page-head`).

## Login, páginas públicas y autorización OAuth

- Todas usan la **tarjeta centrada tipo login** (`publicPage` en
  `ui.go`, clases `.login-page` / `.login-card`): centrada en
  pantalla horizontal y vertical, dos columnas en escritorio —
  izquierda logo protagonista centrado (168px) sobre degradado
  `--primary-container` con nombre y subtítulo, derecha el título,
  una línea breve y el formulario o botones a todo el ancho con
  iconos. En móvil (≤680px) se apila con el logo centrado arriba
  (132px). Toggle de tema en la esquina de la tarjeta.
- Aplica a: login, autorizar OAuth, llenar secreto, subir archivo,
  responder pregunta y errores de esos enlaces. Nada de tarjeta
  pegada a una esquina ni logo diminuto en un encabezado suelto.
- Autorizar OAuth pide además el **nombre de la conexión**: campo
  obligatorio prellenado con el nombre guardado o el del cliente
  (ChatGPT, Muse…), editable, antes de Autorizar/Denegar. Ese
  nombre identifica la conexión en el panel; si el cliente se
  reconecta, se actualiza al autorizar de nuevo.
- Página **Conexiones** (sidebar, junto a Tokens): lista de
  conexiones OAuth autorizadas con nombre, cliente original, fecha
  de autorización, último uso y estado (Activa/Vencida). Renombrar
  con botón + modal (nunca formulario inline); eliminar con
  confirmación Material que nombra la conexión y revoca sus tokens
  de inmediato. Estado vacío minimalista. El rectángulo de clientes
  conectados del Dashboard enlaza a Conexiones.

## Minimalismo

- Sin textos explicativos ni párrafos de relleno. Quedan títulos
  cortos, datos y etiquetas.
- Priorizar botones con icono; el icono lleva `title` (tooltip) y
  `aria-label` cuando no hay texto visible.
- Las etiquetas dicen la acción real y corta: «Crear token»,
  «Detener», «Revocar». Nada de «Aplicar» genérico ni botones
  inventados que roben espacio.
- Nada de páginas o secciones de plantilla sin uso.

## Formularios: crear solo desde botón + modal

- **Nunca** se muestra un formulario de crear algo desplegado en la
  página. La página muestra la lista y un solo botón de crear.
- Al dar clic, el formulario sale en **modal a todo el ancho de
  contenido** (patrón `.backdrop` / `.dialog` del kit).
- El modal cierra con la X, clic fuera y Escape; al abrir, el foco va
  al primer campo.
- Si el envío falla por validación, la página vuelve con el error
  visible y el modal **reabierto con los valores conservados** (menos
  valores sensibles, como el de un secreto).
- Excepción: las páginas públicas sin sesión (llenar secreto, subir
  archivo, responder pregunta) muestran su formulario directo, porque
  ahí el formulario es la página.

## Confirmación de acciones destructivas

- Eliminar, revocar o detener algo pide confirmación con una
  **ventana de diálogo Material** (mismo `.backdrop` / `.dialog`),
  nunca el `confirm()` del navegador.
- El diálogo lleva título corto («Eliminar secreto»), una línea que
  nombra el elemento («Se eliminara el secreto «HF_TOKEN». No se
  puede recuperar.») y botones **Cancelar** / acción en `danger`
  («Eliminar», «Revocar», «Detener»).
- Cierra con X, clic fuera y Escape sin ejecutar nada. El POST solo se
  envía al confirmar, con el mismo endpoint y CSRF de siempre.
- Se usa el mecanismo reutilizable ya existente: un solo diálogo
  genérico en el layout (`confirmDialogHTML`) alimentado por
  `data-confirm-action`, `data-confirm-title`, `data-confirm-text` y
  `data-confirm-label` vía el helper `confirmButton`. No crear un
  diálogo por fila ni por página.
- Aplica a: revocar token, detener y eliminar túnel, eliminar
  secreto, revocar enlace de descarga, detener o eliminar un proceso, cerrar sesión (opción
  del dropdown de usuario, título «Cerrar sesion», acción en primario, no
  `danger`) y cualquier acción destructiva o irreversible nueva.
- Cambiar la contraseña (página **Cuenta**, desde el dropdown de
  usuario de la topbar, botón + modal con
  actual/nueva/repetir) también pide esta confirmación antes de
  enviar, con acción en primario («Cambiar»): el formulario lleva
  `data-confirm-submit` y app.js muestra el diálogo genérico y solo
  al confirmar envía el formulario original. El texto avisa que se
  cierran las demás sesiones. Los secretos permanentes no dependen
  de la contraseña (clave en `data/secrets.key`, 600, usable tras
  reiniciar sin login); el panel Secretos solo avisa si quedan
  viejos pendientes de migrar, nunca «bloqueado por sesión» para
  los migrados o nuevos.
  La sesión actual sigue viva; error reabre el modal sin
  contraseñas. `USER`/`PASS` de arranque solo crean el admin la
  primera vez, no resetean la contraseña al reiniciar.

## Botones e iconos

- Botones pill, altura normal (40px), texto en **una sola línea**
  (`white-space: nowrap`); nunca texto partido ni botones altos.
- Variantes: primario (acción principal), `ghost` (secundaria),
  `text` (cancelar), `danger` (destructiva, fondo `--danger-bg`).
- Iconos SVG de trazo, **siempre con tamaño**: 20px en nav, títulos
  y botones de icono; 18px dentro de `.btn`. Un SVG sin tamaño se
  vuelve gigante: es un bug, no un detalle.
- Los iconos se definen una vez como constantes y se reutilizan.

## Inputs y formularios

- Inputs Material a **todo el ancho** del contenedor: fondo
  `--surface-container-high`, línea inferior `--outline`, foco con
  borde `--primary` de 2px.
- Etiqueta corta encima de cada campo, sin textos de ayuda largos.
- Formularios y modales a todo el ancho de contenido; en móvil, el
  modal ocupa casi toda la pantalla con margen de 18px.
- Botones de acción del formulario abajo a la derecha:
  Cancelar (`text`) + acción principal.

## Tarjetas, tablas y estados

- Listas en tarjeta (`.card`) con tabla: encabezados pequeños en
  mayúsculas, filas separadas por `--outline-variant`, hover suave.
- Acciones de fila a la derecha, botones de icono con tooltip.
- Estado vacío mínimo: una tarjeta con «Sin tokens todavia.» y
  equivalentes. Sin ilustraciones ni textos largos.
- Errores en alerta `--danger-bg` / `--danger`; éxitos en
  `--success-bg` / `--success`. El mensaje dice qué pasó, corto.

## Terminal

- La terminal usa **todo el ancho y alto del área de contenido**,
  como una terminal real: sin tarjeta, sin márgenes ni altura fija;
  solo descuenta la topbar. La página no hace scroll; el scroll es
  interno de la terminal.
- Al redimensionar la ventana, colapsar la sidebar o cambiar el
  tema, el tamaño (columnas/filas) se recalcula y se manda al PTY.
- **Scrollbar del historial** fina (8px), redondeada tipo píldora
  en `--primary`, invisible en reposo y revelada al hover/foco de
  la terminal, como la del sidebar; rueda y teclado siempre
  funcionan y el scrollback es de 5000 líneas.
- **Botón copiar salida** en la barra de pestañas (icono copiar,
  tooltip «Copiar salida»): copia todo el historial del panel
  activo como texto plano, con palomita temporal y fallback
  `execCommand` para http://IP de LAN.
- Colores de la terminal teñidos según el tema claro/oscuro activo,
  y cambian al alternar el tema sin recargar.
- **Pestañas persistentes tipo screen**: barra de pestañas Material
  sobre la terminal (fondo `surface-container-low`, activa en
  `surface` con borde `outline-variant`, radios 14px arriba), cada
  una con su punto de estado, nombre y X de cerrar; botones icono
  `+` (nueva) y lista (sesiones) a la derecha. En móvil la barra se
  desplaza en horizontal sin scrollbar visible.
- Crear, cerrar (X o Ctrl+Shift+W), renombrar (doble clic o F2,
  modal a todo el ancho), reordenar arrastrando y cambiar con
  Ctrl+Tab / Ctrl+Shift+Tab o Alt+1..9; Ctrl+Shift+T crea una nueva
  (el navegador puede reservarse algunos atajos). Máximo 16.
- Cerrar una pestaña simple con un proceso corriendo pide
  confirmación Material que nombra el proceso; sin proceso, cierra
  directo. Cerrar mata la sesión: no quedan fantasmas. La X de una
  pestaña grupo siempre confirma nombrando ambas sesiones y sus
  procesos en curso (con datos frescos del servidor) y cierra el
  grupo completo: nunca una sola por accidente.
- El botón lista abre el modal **Sesiones**: cada sesión con punto
  de estado (conectada verde, sin cliente gris, terminada roja),
  nombre, estado, proceso en primer plano, desde cuándo y última
  actividad, con abrir y matar (confirmación Material). Ahí van
  también los atajos, en una línea discreta.
- Las pestañas viven en el **servidor** (SQLite: id estable, nombre,
  orden, cwd, scrollback de 1 MiB, estado, última actividad), nunca
  en `sessionStorage`: recargar reengancha las mismas pestañas y la
  misma shell por pestaña, sin duplicar. Solo la pestaña activa, el
  id de cliente y la secuencia de entrada van en `localStorage`.
- La shell vive en un **proceso ayudante desacoplado** por sesión
  (mismo binario, `--term-helper`): cerrar el navegador y reiniciar
  ThowiShell sin apagar la máquina conservan shell y comando en
  curso (en systemd la unidad lleva `KillMode=process`). Si la
  máquina se apaga, la pestaña se restaura con historial y shell
  nueva en el mismo cwd, con aviso en la propia terminal. Expira
  tras `TERMINAL_TTL_DAYS` días (defecto 7, 0=nunca) sin cliente ni
  actividad, con limpieza de fila y archivos.
- **Dividir en dos paneles** (solo escritorio): botones icono en la
  barra de pestañas (lado a lado / arriba-abajo, con tooltip) o
  Alt+Shift+V / Alt+Shift+H; Ctrl+Shift+O cambia de panel. Al
  dividir una pestaña simple, un selector Material pide el segundo
  panel: una sesión existente (pestañas simples, con nombre y
  estado; sale de pestañas sin tocar su proceso) o el botón
  «Terminal nueva»; cancelar no cambia nada y sin elegibles el
  selector lo dice. Ya dividida, dividir solo cambia la dirección.
  Cada panel es su propia sesión persistente; el divisor se
  arrastra para redimensionar (doble clic mitad y mitad, flechas
  con foco, overlay oscuro al arrastrar) y el panel enfocado lleva
  borde `primary`.
- **Grupo como Windows 11**: la dividida se ve como una sola
  pestaña grupo, más ancha, con icono de división según la
  dirección y ambos nombres en orden («Terminal 1 | Terminal 2»,
  cada nombre truncable por separado para que ninguno tape al
  otro; tooltip y `aria-label` con ambos completos; el panel
  enfocado va subrayado). Nunca se ve como una terminal suelta.
  La X de un panel es «Quitar grupo»: **siempre visible** (nunca
  solo al pasar la mano; si no se ve, no se encuentra) y clicable
  también en el panel no enfocado — pulsar esa X no debe enfocar
  el panel ni mover nodos del DOM entre `pointerdown` y `click`,
  porque el navegador cancela el clic y no pasa nada. Además, con
  la pestaña grupo activa, la barra muestra el botón visible
  «Quitar grupo» (tooltip «Quitar grupo (las terminales quedan
  como pestañas)»): un clic deshace la división y devuelve ambas
  como pestañas arriba, sin matar sesión ni proceso y sin
  confirmación. La X de la pestaña grupo lleva tooltip «Cerrar
  grupo» y confirma antes de matar las dos (ver cerrar, arriba).
  Renombrar desde la pestaña grupo (doble clic o
  F2) ofrece cuál panel en un selector segmentado, con el enfocado
  preseleccionado; el «|» no va en un nombre (es el separador).
  Matar una sesión desde Sesiones deja al hermano a todo el
  espacio como pestaña simple. Cada sesión tiene
  nombre único («Terminal N» libre al crear o dividir; duplicados
  viejos se renombran al cargar), consistente en pestañas, paneles
  y la lista de sesiones.
  Dirección y proporción viven en el servidor (SQLite) y sobreviven
  recarga y reinicio. En móvil no se ofrece dividir: una pestaña
  dividida se ve de un panel a la vez, con botón «Cambiar panel».
- Reconexión automática con backoff por pestaña; la salida se retoma
  por offset sin duplicar ni perder lo generado durante la caída, y
  la entrada tecleada sin red se encola y se envía al volver, sin
  duplicar. Una shell que termina deja la pestaña en rojo con botón
  «Shell nueva» (mismo historial y cwd).

## Accesibilidad básica

- Foco visible en botones e inputs (`:focus-visible` con anillo
  `--primary`).
- Escape cierra cualquier diálogo; el foco entra al modal al abrir y
  vuelve al botón que lo abrió al cerrar.
- Contraste: usar las parejas de tokens tal cual (texto `on-*` sobre
  su contenedor), no mezclar colores a ojo.
- Botones solo-icono siempre con `title` y `aria-label`.
- Respetar `prefers-reduced-motion` en transiciones.

## Logo e iconos

- El logo oficial es el gatito morado en la concha abrazando una
  terminal (`>_`) con nodos de circuito, fondo transparente.
  Original optimizado en `assets/logo.png`; versiones generadas:
  `logo-512` y `logo-192` en WebP y PNG, `apple-touch-icon.png`
  (180), `favicon-32.png`, `favicon-16.png` y `favicon.ico`
  (16/32/48), más `site.webmanifest`.
- Va protagonista en su propia columna: 120px centrado en la
  sidebar y 168px en login/páginas públicas/autorización, con
  `width`/`height` fijos
  para que el layout no salte, `alt="ThowiShell"` y `<picture>`
  WebP con respaldo PNG.
- **Prohibido base64** (`data:` URIs) para imágenes en el HTML: se
  ve feo, no cachea y engorda cada página. Las imágenes son
  archivos estáticos embebidos con `go:embed` (`assets.go`),
  servidos desde `/assets/...` con `ETag`, `Cache-Control`
  immutable y `?v=<hash>` en la URL. El binario sigue siendo
  100% estático, sin archivos externos ni CDN.
- Favicon (ico + PNG 32/16), apple-touch-icon, manifest y
  `theme-color` van en el `<head>` común de **todas** las páginas.

## SEO y metadatos

- Toda página lleva `<title>` y meta description propios (mapa
  `pageDescriptions` en `ui.go`), `lang="es"`, Open Graph y Twitter
  card con `logo-512` en URL absoluta (APP_URL o host del request).
- Es un panel privado: meta `robots` noindex/nofollow en todo y
  `robots.txt` con `Disallow: /`. Canonical solo en `/` y `/login`
  (nunca en enlaces con token). JSON-LD `SoftwareApplication` solo
  en el login, sin datos de la instancia.

## Checklist para una página nueva

1. Usar el layout común (`a.pageHead(r, ...)` + `nav` en el panel,
   `publicHead` en páginas sin sesión). Nada de HTML suelto con
   estilo propio.
2. Solo tokens de color; cero colores inventados.
3. Título corto + botón de crear a la derecha si crea algo.
4. Crear = botón + modal a todo el ancho; error reabre el modal.
5. Eliminar/revocar/detener = `confirmButton` con el diálogo
   Material genérico. Nunca `confirm()`.
6. Iconos con tamaño (20px / 18px en `.btn`), botones en una línea.
7. Estado vacío mínimo y alertas del kit.
8. Probar en claro y oscuro, en escritorio y móvil, y mirar el
   render real antes de darlo por bueno: assets, iconos y diálogos
   incluidos.
9. Título y descripción en `pageDescriptions`; logo/favicon salen
   del head común, sin base64 ni imágenes externas.

- **Procesos**: lista en tarjeta con badge de estado (corriendo en
  `--success-bg`, terminado neutro con exit code), iniciar solo con
  botón + modal, logs en modal que se actualiza solo, detener y
  eliminar con `confirmButton`.
- **Dashboard** (inicio tras login y raíz `/`; la terminal vive en
  `/terminal`): arriba las métricas en tarjetas en rejilla (CPU,
  RAM, disco, red ↓/↑ y una tarjeta por cada GPU que haya) con
  valor grande, detalle corto y mini
  gráfica canvas propia con tokens (`--primary` sobre
  `--primary-container`); debajo, rectángulos de totales (tokens,
  túneles, procesos y clientes conectados) con icono en
  `--primary-container`, número grande y detalle corto; clic lleva
  a su sección. Todo se actualiza cada 2 s sin recargar con el
  mismo polling (`/dashboard.json`). Sin librerías externas ni
  base64. **Clientes conectados** = credenciales MCP usadas en la
  última hora (tokens del panel por token; OAuth agrupado por
  cliente, último uso registrado al autenticar); el detalle muestra
  también el total autorizado (tokens del panel + clientes OAuth
  con token vigente). En contenedor, CPU/RAM muestran los núcleos
  efectivos y el límite cgroup (v1/v2), no los del host; el detalle
  de CPU dice «N núcleos de M del host» cuando hay límite. La red
  suma interfaces sin loopback (Linux `/proc/net/dev`, Windows
  `GetIfTable2Ex`).
- La versión del binario se muestra discreta al pie del sidebar
  (texto pequeño `on-surface-variant`, sin tarjeta ni botón).


## Atajos

- Página **Atajos** en el sidebar (tras Terminal): rejilla de
  tarjetas (`.shortcuts-grid` / `.shortcut`) con icono en
  `--primary-container`, nombre, descripción, comando visible en
  bloque `--surface-container` antes de ejecutar, carpeta y nota.
- Acciones: **Consola** (primario, icono terminal), **Segundo
  plano** (ghost, icono play), editar (icono lápiz) y eliminar
  (icono papelera, confirmación Material que nombra el atajo).
  Crear/editar solo con botón + modal a todo el ancho; error reabre
  el modal con los valores.
- La consola del atajo es una sesión efímera: en Sesiones se marca
  «efímera (atajo)», no se divide y al cerrar la pestaña muere el
  comando. Su salida se copia con el botón de la barra de pestañas.
- Por MCP el agente también inicia atajos (`shortcut_start`,
  segundo plano por defecto o consola), lee los logs de la última
  corrida (`shortcut_logs`, offsets como `process_logs`) y la
  detiene (`shortcut_stop`), reutilizando Procesos y sesiones
  efímeras; cada proceso de atajo guarda su `shortcut_id`.

## Modulos

- Pagina **Modulos**: en el sidebar solo va la entrada **Modulos**
  (al final, tras Conectar); los modulos nunca aparecen en el
  sidebar. La pagina es una cuadricula de tarjetas, una por modulo:
  icono grande en pastilla `--primary-container`, nombre, version,
  badge de estado (Activo en `--success`, Desactivado, Error al
  arrancar), descripcion, estado propio si el modulo lo reporta,
  sus herramientas MCP en `code` y botones **Abrir** (ghost, solo si
  activo y con pagina) y **Activar/Desactivar** (primario). Clic en
  la cabecera de la tarjeta abre la pagina del modulo. Sin textos
  largos.
- La pagina de cada modulo vive bajo `/modules/<id>` con el layout
  compartido y se abre desde su tarjeta; la entrada Modulos del
  sidebar queda activa tambien dentro de ella. Desactivado: fuera
  herramientas y rutas (404), y su tarjeta ya no enlaza.
- Formularios de modulo igual que el resto: crear/guardar solo con
  boton + modal a todo el ancho; destructivas (borrar token,
  desemparejar) con confirmacion Material que nombra la accion.
- Cloudflared: tarjeta **Estado** (badge Instalado/Sin instalar con
  version y origen, badge Cuenta conectada/Sin conectar o
  Certificado invalido/vencido; botones icono+texto Instalar
  cloudflared y Login, este con confirmacion Material si ya habia
  cuenta; login en curso con la URL de autorizacion en bloque
  `pre` copiable y botones Abrir en pestana nueva, Copiar URL con
  palomita y Cancelar; el panel consulta el estado de login cada
  pocos segundos y detecta solo el `cert.pem` valido al aparecer,
  sin recargar a mano) y
  tarjeta **Dominios** (tabla dominio enlazado, puerto local, badge
  Corriendo/Detenido/Reintentando y acciones icono iniciar,
  detener y eliminar, estas dos con confirmacion Material que
  nombra el dominio). Crear dominio solo con boton **Nuevo
  dominio** + modal a todo el ancho; si el dominio ya esta en uso,
  tarjeta de aviso con boton **Reemplazar DNS** que abre la
  confirmacion Material antes de pisar el DNS. Sin textos largos y
  sin mostrar credenciales nunca.
- Skills: tarjetas de altura fija (grid de filas iguales,
  descripcion truncada con `line-clamp` a 3 lineas de altura fija,
  meta de una linea y botones al fondo) con badge
  Activa/Desactivada/Error y boton **Archivos** al explorador
  dedicado con el arbol completo de la skill: carpetas desplegables
  con chevron dentro del recuadro (patron `.advanced`), filas de
  archivo con tamano y acciones de icono (renombrar, borrar con
  confirmacion Material) y barra de iconos para nuevo archivo,
  nueva carpeta y subir. Descargar es solo icono con tooltip y
  `aria-label`, sin la palabra Zip. Clic en el nombre de un archivo
  abre un modal unico estilo GitHub a casi todo el viewport
  (margen minimo, Visualizar/Editar aprovechan ancho y alto) con
  pestanas **Visualizar** /
  **Editar**: Visualizar muestra el Markdown renderizado (o el texto
  plano) y Editar el editor monoespaciado con **Guardar** por fetch
  sin salir del modal; tras guardar la base se actualiza y se puede
  volver a Visualizar o cerrar sin aviso. Cerrar (X, Cancelar, clic
  fuera o Escape) con cambios sin guardar pide la confirmacion
  Material generica; sin cambios cierra directo.
  Crear/renombrar/subir/importar solo con boton + modal a todo el
  ancho; la vista Markdown va en recuadro con scroll propio.
- Salas: explorador a todo el ancho con tarjetas de altura fija
  (descripcion truncada, contador de preguntas para el usuario) y
  crear solo con boton **Nueva sala** + modal a todo el ancho. Cada
  sala tiene paginas especiales **Chat** / **Memoria** / **Ajustes**
  (sin pestanas; el chat es estilo Muse, sin caja contenedora,
  burbujas suaves a todo el ancho, compositor pildora centrado y
  cabecera compacta en una sola fila (40px) con avatar chico,
  titulo y subtitulo en la misma linea y solo lo esencial a la
  derecha —estado, preguntas, **Memoria**/**Chat** y menu de tres
  puntos con lo secundario etiquetado: ayuda para agentes (guia
  Markdown en modal a todo el ancho, copiar en un clic con
  palomita; misma fuente que la herramienta MCP `room_help`),
  ajustes, sonido, pausa y vaciar— sin segunda barra; separadores de dia y los mensajes pueden
  adjuntar/referenciar una nota de memoria con tarjeta enlazada):
  en Chat,
  participantes con nombre declarado + huella publica de 8
  caracteres derivada del `client_id` (chip mono junto al nombre;
  no suplantable cambiando el nombre) + nombre/nota privados de
  la conexion (solo panel; por MCP nunca sale la etiqueta
  privada), mensajes propios con visto estilo WhatsApp (dos
  palomitas grises al enviar, azules cuando el destinatario —o
  alguien, si era para todos— lo recibio por `room_sync`, con
  tooltip de quien lo vio y quien falta; se repinta en vivo por
  SSE; aviso tipo Facebook al llegar mensajes sin estar mirando
  —sonido WebAudio sin archivo y `(n)` de no leidos en el titulo
  de la pestana, limpio al volver abajo; sonido en el menu de la cabecera
  para silenciar, preferencia en localStorage—), mensajes como texto plano escapado (nunca HTML del
  agente, tambien al pintarlos en vivo con textContent),
  responder/borrar/vaciar (confirmacion Material), pausar/reanudar,
  filtro de preguntas para mi y composer inline (excepcion del chat,
  sin casilla de pregunta ni selector de destinatario: se escribe
  `@` y el panel sugiere participantes en tiempo real sobre el
  compositor —Tab/Enter/clic eligen sin enviar, flechas mueven, Esc
  cierra—; la mencion `@nombre` queda visible y ese es el
  destinatario, `@todos` o sin `@` es para todos, y un `@` que no
  coincide con nadie es texto normal). Una sola barra de scroll en
  el chat: la de la pagina; la lista de mensajes fluye con el
  documento (sin scroll interno ni altura fija), la cabecera queda
  sticky bajo la topbar y el compositor sticky abajo, con pildora
  de nuevos mensajes si estas arriba; en Memoria, tarjetas de
  clave con filtro por prefijo, nueva clave con boton + modal, y
  detalle Ver/Editar estilo GitHub con aviso Material si se sale con
  cambios sin guardar y conflicto de version mostrando la actual y
  la tuya; en Ajustes, descripcion y ruta del proyecto, vaciar el
  chat con la retencion vigente, exportar la memoria como Markdown,
  archivar y borrar con confirmacion. El chat no recarga por
  mensaje: enviar/borrar/vaciar/pausar por AJAX (con burbuja
  optimista) y novedades por SSE con delta por cursor seq
  despertado tras cada escritura, con sondeo ligero del mismo
  delta como respaldo si un proxy bufferiza; Memoria/Ajustes
  sondean el estado cada 3 s si la pestana es visible. Retencion:
  ultimos 500 mensajes, poda al publicar y al arrancar, preguntas
  pendientes a salvo de la poda. CSS/JS propios del modulo
  (`rooms.css`/`rooms.js`, solo tokens del kit).
- Telegram: tarjetas **Bot** (token guardado como secreto, nunca
  visible; nombre del bot confirmado con getMe), **Chat
  emparejado** (badge Emparejado, codigo `/pair 123456` en bloque
  `pre` con su hora limite, generar codigo y desemparejar) e
  **Historial y URL de consulta** (contador de mensajes guardados
  y retencion vigente, badge URL activa/Sin URL con su fecha, boton
  Generar URL con icono; la URL se muestra una sola vez en modal a
  todo el ancho con input de solo lectura y boton copiar con
  palomita temporal; regenerar y revocar son botones icono con
  confirmacion Material que nombra la accion y avisa de que la
  anterior deja de valer; **Limite del historial** abre modal con
  el numero de mensajes que se conservan, 0 = sin limite, y
  **Vaciar historial** pide confirmacion Material). El cliente MCP
  tambien la genera, regenera y revoca con `telegram_messages_url`
  (devuelve la URL completa una sola vez), vacia con
  `telegram_messages_clear` y baja multimedia con
  `telegram_download_file`: enlace temporal que transmite desde
  Telegram sin almacenar el archivo.

## Secretos

- Solicitud pendiente: tarjeta con nombre, descripción, nota y tipo;
  botones Completar, editar nota (icono) y descartar (confirmación
  Material). Sin llenar, al expirar el enlace la tarjeta desaparece
  sola; una solicitud nueva para la misma variable descarta la
  anterior.
- Guardados en tabla con columna Nota; editar nota con botón icono
  + modal a todo el ancho, igual en pendientes. La nota también va
  en el modal de crear/completar y se ve en `secret_list`.

## Guardián

- Aviso solo si hay alerta real (disco/RAM/CPU sostenida sobre su
  umbral, ver README): banner sobre las tarjetas del Dashboard,
  icono de alerta + «Guardián» + una línea por recurso. Aviso en
  `--tertiary-container`/`--on-tertiary-container`, crítico en
  `--danger-bg`/`--danger`. Sin alertas, el banner no existe
  visible (`hidden` y vacío): cero ruido.
- El mismo aviso va en todas las salidas MCP como bloque de texto
  `[GUARDIAN AVISO|CRITICO] …` y campo `guardian`.

## Taste

- Pagina **Taste** en el sidebar: preferencias globales en tabla
  (texto, fecha, origen), agregar/editar solo con boton + modal,
  eliminar con confirmacion Material que nombra la preferencia.
- Nota visible de que el taste de proyecto vive en
  `.thowishell/taste.md` y gana en conflicto. Sin textos largos.
- Buscador por palabras clave en la pagina Taste (filtra el
  global, con conteo y «Ver todas») y `query` en `taste_get`
  MCP: todas las palabras deben coincidir, sin acentos ni
  mayusculas; devuelve solo coincidencias con `total`.

## Speedtest

- Boton pequeno en la tarjeta Red del Dashboard; abre ventana a
  todo el ancho con una sola columna limpia, sin tarjetas ni
  botones estaticos: el circulo **GO** grande con anillo degradado
  es el control principal y se transforma en gauge al medir.
- Componente reutilizable `ThowiSpeedtest.createGauge(root)` en
  `assets/speedtest.js`: misma UI para los dos modos, sin IDs
  fijos ni diseno duplicado. Selector de modo por iconos
  (cadena = Mi enlace, globo = Internet) con tooltip y
  `aria-label`, activo en cian, bloqueado mientras mide.
- Cifras con peso ligero (tambien los numeros chiquitos de la
  escala, sin contorno SVG heredado), unidades pequenas en gris.
  Al medir, la cifra arranca en 0 y sube hacia el dato real sin
  picos ni overshoot: primera muestra de ping descartada,
  mediana corrida y denominador minimo al calcular Mbps en vivo.
- Al terminar, el circulo se encoge a boton pequeno de Repetir y
  sube con transicion suave; abajo los resultados
  Ping/Descarga/Subida grandes y ligeros entran escalonados
  (fade + subida) con barrita de color por fase. Sin arco
  parcial residual ni espacio muerto.
- Metadatos en gris pequeno bajo el circulo (conexion/servidor)
  y una linea de que mide cada modo. Claro/oscuro con tokens.

## Estructura del frontend

- `templates/head.html`: head compartido (SEO, favicon, manifest,
  Open Graph/Twitter, tema). `templates/sidebar.html`: sidebar +
  topbar. `templates/confirm.html`: dialogo de confirmacion
  Material. `templates/public.html`: tarjeta centrada de login,
  paginas publicas y autorizacion OAuth. Se cargan con
  `html/template` embebido desde `layout.go`; cada pagina solo
  aporta su contenido.
- `assets/app.css`: todo el CSS del panel. `assets/app.js`: tema,
  sidebar redimensionable, dropdown de usuario, modales,
  confirmaciones y copiar.
  JS por pagina solo si hace falta: `assets/terminal.js`,
  `assets/dashboard.js`, `assets/processes.js`, `assets/speedtest.js`.
- Todo se sirve desde `/assets/...` con `go:embed`, hash en la URL
  (`?v=`) y cache immutable. Sin base64. El binario sigue estatico.
- Regla: nada de CSS/JS incrustado en paginas ni textos gigantes en
  `ui.go` (handlers + datos). Unica excepcion: el script minimo
  anti-parpadeo del tema en el head.
- Botones de copiar: `data-copy="texto"` y el helper de `app.js`.
  `navigator.clipboard` solo existe en contexto seguro (https o
  localhost); en http de LAN se usa fallback con textarea temporal
  y `execCommand`. Al copiar, el boton muestra una palomita unos
  1,6 s; si falla, aviso breve y la URL seleccionable.

