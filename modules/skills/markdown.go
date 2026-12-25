package skills

// Vista previa Markdown segura: primero se escapa TODO el HTML del
// texto y despues se aplica un subconjunto de Markdown sobre el
// texto ya escapado. Ningun HTML crudo del archivo llega al panel:
// <script>, onerror=, enlaces javascript: y similares quedan como
// texto visible. Sin dependencias nuevas.

import (
	"html"
	"regexp"
	"strconv"
	"strings"
)

var (
	reCodigoInline = regexp.MustCompile("`([^`]+)`")
	reEnlace       = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)\)`)
	reNegrita      = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reCursiva      = regexp.MustCompile(`\*([^*]+)\*`)
	reTachado      = regexp.MustCompile(`~~([^~]+)~~`)
	reTitulo       = regexp.MustCompile(`^(#{1,6})\s+(.*)$`)
	reItemLista    = regexp.MustCompile(`^[-*+]\s+(.*)$`)
	reItemNumero   = regexp.MustCompile(`^\d+[.)]\s+(.*)$`)
)

// enlaceSeguro: solo http(s), mailto, anclas y rutas relativas.
// El texto ya viene escapado (& es &amp;), valido para href.
func enlaceSeguro(url string) bool {
	baja := strings.ToLower(url)
	if strings.ContainsAny(url, "\"'<>") {
		return false
	}
	for _, ok := range []string{"https://", "http://", "mailto:", "#", "/", "./", "../"} {
		if strings.HasPrefix(baja, ok) {
			return true
		}
	}
	// Relativo sin esquema: sin ":" antes de cualquier "/".
	if i := strings.Index(url, ":"); i >= 0 {
		if j := strings.Index(url, "/"); j < 0 || i < j {
			return false
		}
	}
	return url != ""
}

// inline aplica formato en linea sobre texto YA escapado.
func inline(s string) string {
	// Codigo en linea primero, protegido del resto con marcadores.
	var codigos []string
	s = reCodigoInline.ReplaceAllStringFunc(s, func(m string) string {
		partes := reCodigoInline.FindStringSubmatch(m)
		codigos = append(codigos, "<code>"+partes[1]+"</code>")
		return "\x00" + strconv.Itoa(len(codigos)-1) + "\x00"
	})
	s = reEnlace.ReplaceAllStringFunc(s, func(m string) string {
		partes := reEnlace.FindStringSubmatch(m)
		if !enlaceSeguro(partes[2]) {
			return partes[1]
		}
		return `<a href="` + partes[2] + `" rel="noopener noreferrer" target="_blank">` + partes[1] + `</a>`
	})
	s = reNegrita.ReplaceAllString(s, "<strong>$1</strong>")
	s = reTachado.ReplaceAllString(s, "<del>$1</del>")
	s = reCursiva.ReplaceAllString(s, "<em>$1</em>")
	for i, c := range codigos {
		s = strings.Replace(s, "\x00"+strconv.Itoa(i)+"\x00", c, 1)
	}
	return s
}

// renderMarkdown convierte Markdown a HTML seguro para la vista
// previa. Si el texto trae frontmatter YAML inicial se omite.
func renderMarkdown(texto string) string {
	texto = strings.ReplaceAll(texto, "\r\n", "\n")
	if _, cuerpo, err := parseFrontmatter(texto); err == nil {
		texto = cuerpo
	}
	lineas := strings.Split(texto, "\n")
	var b strings.Builder
	var parrafo []string
	lista := "" // "ul" u "ol" abierta
	cita := false
	codigo := false
	var bloqueCodigo []string

	cerrarParrafo := func() {
		if len(parrafo) > 0 {
			b.WriteString("<p>" + inline(html.EscapeString(strings.Join(parrafo, " "))) + "</p>")
			parrafo = nil
		}
	}
	cerrarLista := func() {
		if lista != "" {
			b.WriteString("</" + lista + ">")
			lista = ""
		}
	}
	cerrarCita := func() {
		if cita {
			b.WriteString("</blockquote>")
			cita = false
		}
	}
	cerrarTodo := func() { cerrarParrafo(); cerrarLista(); cerrarCita() }

	for i := 0; i < len(lineas); i++ {
		linea := lineas[i]
		recortada := strings.TrimSpace(linea)
		if codigo {
			if strings.HasPrefix(recortada, "```") {
				b.WriteString("<pre><code>" + html.EscapeString(strings.Join(bloqueCodigo, "\n")) + "</code></pre>")
				bloqueCodigo, codigo = nil, false
			} else {
				bloqueCodigo = append(bloqueCodigo, linea)
			}
			continue
		}
		switch {
		case strings.HasPrefix(recortada, "```"):
			cerrarTodo()
			codigo = true
		case recortada == "":
			cerrarTodo()
		case esSeparador(recortada):
			cerrarTodo()
			b.WriteString("<hr>")
		case reTitulo.MatchString(recortada):
			cerrarTodo()
			partes := reTitulo.FindStringSubmatch(recortada)
			nivel := strconv.Itoa(len(partes[1]))
			b.WriteString("<h" + nivel + ">" + inline(html.EscapeString(partes[2])) + "</h" + nivel + ">")
		case strings.HasPrefix(recortada, ">"):
			cerrarParrafo()
			cerrarLista()
			if !cita {
				b.WriteString("<blockquote>")
				cita = true
			}
			b.WriteString("<p>" + inline(html.EscapeString(strings.TrimSpace(strings.TrimPrefix(recortada, ">")))) + "</p>")
		case reItemLista.MatchString(recortada):
			cerrarParrafo()
			cerrarCita()
			if lista != "ul" {
				cerrarLista()
				b.WriteString("<ul>")
				lista = "ul"
			}
			item := reItemLista.FindStringSubmatch(recortada)[1]
			// Casillas de tareas: [ ] / [x] como texto, sin input.
			b.WriteString("<li>" + inline(html.EscapeString(item)) + "</li>")
		case reItemNumero.MatchString(recortada):
			cerrarParrafo()
			cerrarCita()
			if lista != "ol" {
				cerrarLista()
				b.WriteString("<ol>")
				lista = "ol"
			}
			b.WriteString("<li>" + inline(html.EscapeString(reItemNumero.FindStringSubmatch(recortada)[1])) + "</li>")
		case esFilaTabla(recortada) && i+1 < len(lineas) && esSeparadorTabla(strings.TrimSpace(lineas[i+1])):
			cerrarTodo()
			encabezado := celdasTabla(recortada)
			b.WriteString("<table><thead><tr>")
			for _, c := range encabezado {
				b.WriteString("<th>" + inline(html.EscapeString(c)) + "</th>")
			}
			b.WriteString("</tr></thead><tbody>")
			i += 2
			for ; i < len(lineas); i++ {
				fila := strings.TrimSpace(lineas[i])
				if !esFilaTabla(fila) {
					i--
					break
				}
				b.WriteString("<tr>")
				for _, c := range celdasTabla(fila) {
					b.WriteString("<td>" + inline(html.EscapeString(c)) + "</td>")
				}
				b.WriteString("</tr>")
			}
			b.WriteString("</tbody></table>")
		default:
			cerrarLista()
			cerrarCita()
			parrafo = append(parrafo, recortada)
		}
	}
	if codigo {
		b.WriteString("<pre><code>" + html.EscapeString(strings.Join(bloqueCodigo, "\n")) + "</code></pre>")
	}
	cerrarTodo()
	if b.Len() == 0 {
		return `<p class="muted">Sin contenido.</p>`
	}
	return b.String()
}

func esSeparador(s string) bool {
	s = strings.ReplaceAll(s, " ", "")
	if len(s) < 3 {
		return false
	}
	for _, c := range s {
		if c != rune(s[0]) || (c != '-' && c != '*' && c != '_') {
			return false
		}
	}
	return true
}

func esFilaTabla(s string) bool {
	return strings.HasPrefix(s, "|") && strings.HasSuffix(s, "|") && len(s) > 2
}

func esSeparadorTabla(s string) bool {
	if !esFilaTabla(s) {
		return false
	}
	for _, c := range celdasTabla(s) {
		c = strings.Trim(c, ":- ")
		if c != "" {
			return false
		}
	}
	return true
}

func celdasTabla(s string) []string {
	partes := strings.Split(strings.Trim(s, "|"), "|")
	for i := range partes {
		partes[i] = strings.TrimSpace(partes[i])
	}
	return partes
}
