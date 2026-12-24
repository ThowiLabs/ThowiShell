package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Herramientas de archivos estilo Gopencode: list, read, write, edit,
// apply_patch y share_file. Todo como root.

const listMaxEntries = 10000

func listEntries(path, pattern string) (string, bool) {
	dir, err := os.Open(path)
	if err != nil {
		return err.Error(), true
	}
	defer dir.Close()
	entries, err := dir.ReadDir(listMaxEntries + 1)
	if err != nil && len(entries) == 0 {
		return err.Error(), true
	}
	truncatedList := len(entries) > listMaxEntries
	if truncatedList {
		entries = entries[:listMaxEntries]
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var b strings.Builder
	for _, e := range entries {
		if pattern != "" {
			ok, err := filepath.Match(pattern, e.Name())
			if err != nil {
				return "pattern invalido: " + err.Error(), true
			}
			if !ok {
				continue
			}
		}
		kind := "file"
		size := int64(0)
		if e.IsDir() {
			kind = "dir"
		} else if info, err := e.Info(); err == nil {
			size = info.Size()
			if e.Type()&os.ModeSymlink != 0 {
				kind = "link"
			}
		}
		fmt.Fprintf(&b, "%s\t%s\t%d\n", kind, e.Name(), size)
	}
	if b.Len() == 0 {
		return "(vacio)", false
	}
	out := capOutput(b.String())
	if truncatedList {
		out += "[listado truncado a 10000 entradas]\n"
	}
	return out, false
}

func toolList(raw json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		Pattern string `json:"pattern"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return "path es obligatorio", true
	}
	return listEntries(args.Path, args.Pattern)
}

// read: texto con numeros de linea por secciones (offset 1-based,
// limit en lineas). Si es directorio, lo lista.
func toolRead(raw json.RawMessage) (string, bool) {
	var args struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return "path es obligatorio", true
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return err.Error(), true
	}
	if info.IsDir() {
		return listEntries(args.Path, "")
	}
	if !info.Mode().IsRegular() {
		return "no es un archivo regular (FIFO/dispositivo): usa shell si de verdad quieres leerlo", true
	}
	if info.Size() > 20<<20 {
		return "archivo demasiado grande para read (max 20 MiB); usa shell con sed/head o share_file", true
	}
	data, err := readRegularLimited(args.Path, 20<<20)
	if err != nil {
		return err.Error(), true
	}
	if isBinary(data) {
		return "archivo binario: usa share_file o shell", true
	}
	lines := strings.Split(string(data), "\n")
	// Un \n final no crea una linea extra vacia numerada.
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	offset := args.Offset
	if offset < 1 {
		offset = 1
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 2000
	}
	if limit > 10000 {
		limit = 10000
	}
	if offset > len(lines) {
		return fmt.Sprintf("(sin lineas: el archivo tiene %d)", len(lines)), false
	}
	end := offset - 1 + limit
	if end > len(lines) {
		end = len(lines)
	}
	width := len(strconv.Itoa(end))
	var b strings.Builder
	for i := offset - 1; i < end; i++ {
		fmt.Fprintf(&b, "%*d|%s\n", width, i+1, lines[i])
	}
	if end < len(lines) {
		fmt.Fprintf(&b, "[quedan %d lineas: sigue con offset=%d]\n", len(lines)-end, end+1)
	}
	return capOutput(b.String()), false
}

func toolWrite(raw json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return "path es obligatorio", true
	}
	if len(args.Content) > 5<<20 {
		return "contenido demasiado grande (max 5 MiB)", true
	}
	if dir := filepath.Dir(args.Path); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err.Error(), true
		}
	}
	mode := os.FileMode(0o644)
	if info, err := os.Stat(args.Path); err == nil {
		mode = info.Mode().Perm()
	}
	if err := os.WriteFile(args.Path, []byte(args.Content), mode); err != nil {
		return err.Error(), true
	}
	return fmt.Sprintf("escritos %d bytes en %s", len(args.Content), args.Path), false
}

func toolEdit(raw json.RawMessage) (string, bool) {
	var args struct {
		Path    string `json:"path"`
		OldText string `json:"old_text"`
		NewText string `json:"new_text"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" || args.OldText == "" {
		return "path y old_text son obligatorios", true
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return err.Error(), true
	}
	if len(args.NewText) > 5<<20 {
		return "new_text demasiado grande (max 5 MiB)", true
	}
	data, err := readRegularLimited(args.Path, 20<<20)
	if err != nil {
		return err.Error(), true
	}
	n := strings.Count(string(data), args.OldText)
	if n == 0 {
		return "old_text no encontrado en " + args.Path, true
	}
	if n > 1 {
		return fmt.Sprintf("old_text aparece %d veces en %s; da mas contexto para que sea unico", n, args.Path), true
	}
	out := strings.Replace(string(data), args.OldText, args.NewText, 1)
	if err := os.WriteFile(args.Path, []byte(out), info.Mode().Perm()); err != nil {
		return err.Error(), true
	}
	return "editado " + args.Path, false
}

// --- apply_patch: diff unificado multi-archivo, todo o nada ---

type patchFile struct {
	oldPath, newPath string
	hunks            []patchHunk
}
type patchHunk struct {
	oldStart, oldCount, newStart, newCount int
	lines                                  []string // con prefijo ' ', '+', '-'
}

func patchPath(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\t'); i >= 0 {
		s = s[:i]
	}
	if s == "/dev/null" {
		return ""
	}
	for _, p := range []string{"a/", "b/", `a\`, `b\`} {
		if strings.HasPrefix(s, p) {
			s = s[2:]
			break
		}
	}
	// En Windows convierte / a \ para abrir el archivo local.
	return filepath.FromSlash(s)
}

func parsePatch(patch string) ([]patchFile, error) {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var files []patchFile
	i := 0
	for i < len(lines) {
		if !strings.HasPrefix(lines[i], "--- ") {
			i++
			continue
		}
		if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "+++ ") {
			return nil, fmt.Errorf("parche invalido: falta +++ tras %q", lines[i])
		}
		f := patchFile{oldPath: patchPath(lines[i][4:]), newPath: patchPath(lines[i+1][4:])}
		i += 2
		for i < len(lines) && strings.HasPrefix(lines[i], "@@") {
			var h patchHunk
			var a, b, c, d int
			// @@ -a,b +c,d @@  (b y d opcionales)
			rest := strings.TrimSpace(strings.TrimPrefix(lines[i], "@@"))
			parts := strings.Fields(rest)
			if len(parts) < 2 {
				return nil, fmt.Errorf("hunk invalido: %q", lines[i])
			}
			parseRange := func(s string, sign byte) (int, int, error) {
				if len(s) < 2 || s[0] != sign {
					return 0, 0, fmt.Errorf("rango invalido: %q", s)
				}
				s = s[1:]
				if j := strings.IndexByte(s, ','); j >= 0 {
					n, e1 := strconv.Atoi(s[:j])
					m, e2 := strconv.Atoi(s[j+1:])
					if e1 != nil || e2 != nil {
						return 0, 0, fmt.Errorf("rango invalido: %q", s)
					}
					return n, m, nil
				}
				n, err := strconv.Atoi(s)
				return n, 1, err
			}
			var err error
			if a, b, err = parseRange(parts[0], '-'); err != nil {
				return nil, err
			}
			if c, d, err = parseRange(parts[1], '+'); err != nil {
				return nil, err
			}
			h.oldStart, h.oldCount, h.newStart, h.newCount = a, b, c, d
			i++
			oldSeen, newSeen := 0, 0
			for i < len(lines) && (oldSeen < h.oldCount || newSeen < h.newCount) {
				line := lines[i]
				if line == "" {
					line = " " // linea de contexto vacia sin espacio
				}
				switch line[0] {
				case ' ':
					oldSeen++
					newSeen++
				case '-':
					oldSeen++
				case '+':
					newSeen++
				case '\\': // "\ No newline at end of file"
					i++
					continue
				default:
					return nil, fmt.Errorf("linea de hunk invalida: %q", line)
				}
				h.lines = append(h.lines, line)
				i++
			}
			if oldSeen != h.oldCount || newSeen != h.newCount {
				return nil, fmt.Errorf("hunk incompleto en %s: esperaba -%d +%d, vi -%d +%d",
					f.newPath, h.oldCount, h.newCount, oldSeen, newSeen)
			}
			// Salta el marcador de sin newline final si viene.
			if i < len(lines) && strings.HasPrefix(lines[i], "\\") {
				i++
			}
			f.hunks = append(f.hunks, h)
		}
		if len(f.hunks) == 0 {
			return nil, fmt.Errorf("parche sin hunks para %s", f.newPath)
		}
		files = append(files, f)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("parche vacio o sin cabeceras --- / +++")
	}
	return files, nil
}

// applyPatchFile calcula el contenido nuevo sin tocar disco.
func applyPatchFile(f patchFile, current []byte, exists bool) ([]byte, error) {
	if f.oldPath == "" { // crear
		if exists {
			return nil, fmt.Errorf("%s ya existe y el parche lo crea", f.newPath)
		}
		current = nil
	} else if !exists {
		return nil, fmt.Errorf("%s no existe", f.oldPath)
	}
	text := string(current)
	trailingNL := strings.HasSuffix(text, "\n") || text == ""
	lines := []string{}
	if text != "" {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	delta := 0
	for _, h := range f.hunks {
		start := h.oldStart - 1 + delta
		if h.oldCount == 0 {
			start = h.oldStart + delta // insercion tras esa linea
		}
		if start < 0 || start > len(lines) {
			return nil, fmt.Errorf("hunk fuera de rango en %s (linea %d)", f.newPath, h.oldStart)
		}
		var want, repl []string
		for _, l := range h.lines {
			switch l[0] {
			case ' ':
				want = append(want, l[1:])
				repl = append(repl, l[1:])
			case '-':
				want = append(want, l[1:])
			case '+':
				repl = append(repl, l[1:])
			}
		}
		if start+len(want) > len(lines) {
			return nil, fmt.Errorf("hunk no aplica en %s linea %d: el archivo es mas corto", f.newPath, h.oldStart)
		}
		for j, w := range want {
			if lines[start+j] != w {
				return nil, fmt.Errorf("hunk no aplica en %s linea %d: esperaba %q y hay %q",
					f.newPath, h.oldStart+j, w, lines[start+j])
			}
		}
		next := make([]string, 0, len(lines)-len(want)+len(repl))
		next = append(next, lines[:start]...)
		next = append(next, repl...)
		next = append(next, lines[start+len(want):]...)
		lines = next
		delta += len(repl) - len(want)
	}
	out := strings.Join(lines, "\n")
	if out != "" && trailingNL {
		out += "\n"
	}
	if f.oldPath == "" && out != "" && !strings.HasSuffix(out, "\n") {
		out += "\n"
	}
	return []byte(out), nil
}

func toolApplyPatch(raw json.RawMessage) (string, bool) {
	var args struct {
		Patch string `json:"patch"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || strings.TrimSpace(args.Patch) == "" {
		return "patch es obligatorio", true
	}
	if len(args.Patch) > 5<<20 {
		return "patch demasiado grande (max 5 MiB)", true
	}
	files, err := parsePatch(args.Patch)
	if err != nil {
		return err.Error(), true
	}
	if len(files) > 100 {
		return "patch con demasiados archivos (max 100)", true
	}
	type action struct {
		path    string
		content []byte
		remove  bool
		mode    os.FileMode
	}
	var actions []action
	var summary []string
	// Primero calcular todo: si un archivo falla, no se toca ninguno.
	for _, f := range files {
		target := f.newPath
		if target == "" {
			target = f.oldPath
		}
		if target == "" {
			return "parche con ruta vacia", true
		}
		current, err := readRegularLimited(target, 20<<20)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return err.Error(), true
		}
		mode := os.FileMode(0o644)
		if info, err := os.Stat(target); err == nil {
			mode = info.Mode().Perm()
		}
		out, err := applyPatchFile(f, current, exists)
		if err != nil {
			return err.Error() + " (no se aplico nada)", true
		}
		if f.newPath == "" {
			actions = append(actions, action{path: target, remove: true})
			summary = append(summary, "borrado "+target)
		} else {
			actions = append(actions, action{path: target, content: out, mode: mode})
			verb := "modificado"
			if f.oldPath == "" {
				verb = "creado"
			}
			summary = append(summary, verb+" "+target)
		}
	}
	for _, act := range actions {
		if act.remove {
			if err := os.Remove(act.path); err != nil {
				return "error borrando " + act.path + ": " + err.Error(), true
			}
			continue
		}
		if dir := filepath.Dir(act.path); dir != "" && dir != "." {
			if err := os.MkdirAll(dir, 0o755); err != nil {
				return err.Error(), true
			}
		}
		if err := os.WriteFile(act.path, act.content, act.mode); err != nil {
			return "error escribiendo " + act.path + ": " + err.Error(), true
		}
	}
	return "parche aplicado:\n" + strings.Join(summary, "\n"), false
}

// --- share_file: bloque de contenido MCP ---

const shareMaxBytes = 10 << 20

func toolShareFile(raw json.RawMessage) ([]map[string]any, bool) {
	var args struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(raw, &args); err != nil || args.Path == "" {
		return textBlock("path es obligatorio"), true
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return textBlock(err.Error()), true
	}
	if info.IsDir() {
		return textBlock("es un directorio; usa list"), true
	}
	if !info.Mode().IsRegular() {
		return textBlock("no es un archivo regular"), true
	}
	if info.Size() > shareMaxBytes {
		return textBlock(fmt.Sprintf("archivo de %d bytes supera el tope de share_file (10 MiB); usa download_create", info.Size())), true
	}
	data, err := readRegularLimited(args.Path, shareMaxBytes)
	if err != nil {
		return textBlock(err.Error()), true
	}
	mimeType := mime.TypeByExtension(strings.ToLower(filepath.Ext(args.Path)))
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	if i := strings.IndexByte(mimeType, ';'); i >= 0 {
		mimeType = strings.TrimSpace(mimeType[:i])
	}
	summary := textBlock(fmt.Sprintf("%s (%d bytes, %s)", args.Path, len(data), mimeType))
	switch {
	case strings.HasPrefix(mimeType, "image/") && mimeType != "image/svg+xml":
		return []map[string]any{summary[0], {
			"type": "image", "data": base64.StdEncoding.EncodeToString(data), "mimeType": mimeType,
		}}, false
	case utf8.Valid(data) && !isBinary(data):
		return []map[string]any{summary[0], {
			"type": "resource",
			"resource": map[string]any{
				"uri": "file://" + args.Path, "mimeType": mimeType, "text": string(data),
			},
		}}, false
	default:
		return []map[string]any{summary[0], {
			"type": "resource",
			"resource": map[string]any{
				"uri": "file://" + args.Path, "mimeType": mimeType,
				"blob": base64.StdEncoding.EncodeToString(data),
			},
		}}, false
	}
}

func textBlock(text string) []map[string]any {
	return []map[string]any{{"type": "text", "text": text}}
}
