package telegram

// Multimedia como intermediario, sin almacenar nada.
//
// En el historial solo van file_id y metadatos (nombre, tamano,
// mime); el archivo vive en Telegram. Para descargarlo, el cliente
// MCP llama telegram_download_file con el id del mensaje del
// historial (o el file_id suelto) y recibe un enlace temporal
// propio: GET /modules/telegram/file?dtoken=... valido 1 hora. Al
// abrirlo, ThowiShell pide el archivo a Telegram en ese momento
// (getFile + descarga) y lo transmite tal cual, sin guardarlo en
// disco ni en BD. En BD solo va el hash del token del enlace, el
// file_id y la caducidad; los enlaces vencidos se borran al crear
// otro. Limite de la Bot API para descargar: 20 MiB por archivo.
//
// Tambien vale descargar con el token de consulta del historial:
// GET /modules/telegram/file?id=<id del mensaje> con el token en
// la URL o en Authorization: Bearer, mismo token (con su
// caducidad) y limite por IP que la consulta JSON. Alcance
// acotado: solo multimedia que este en el historial; un file_id
// suelto que no conste en el historial no se descarga con este
// token (para eso esta el enlace temporal de telegram_download_file).

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"
)

const (
	maxDescargaBot   = 20 << 20 // limite de la Bot API para descargar
	ttlEnlaceArchivo = time.Hour
)

func (m *module) crearTablaEnlacesArchivo() error {
	_, err := m.core.DB().Exec(`CREATE TABLE IF NOT EXISTS telegram_file_links (
		token_hash TEXT PRIMARY KEY,
		file_id TEXT NOT NULL,
		file_name TEXT NOT NULL DEFAULT '',
		mime_type TEXT NOT NULL DEFAULT '',
		expires INTEGER NOT NULL,
		created INTEGER NOT NULL)`)
	return err
}

type archivoTelegram struct {
	FileID   string `json:"file_id"`
	FileSize int64  `json:"file_size"`
	FilePath string `json:"file_path"`
}

// infoArchivo resuelve un file_id con getFile y comprueba el limite
// de descarga de bots antes de prometer nada.
func (m *module) infoArchivo(ctx context.Context, fileID string) (archivoTelegram, error) {
	var info archivoTelegram
	if err := m.call(ctx, "getFile", map[string]any{"file_id": fileID}, &info); err != nil {
		return info, err
	}
	if info.FilePath == "" {
		return info, fmt.Errorf("Telegram no dio ruta de descarga para ese archivo")
	}
	if info.FileSize > maxDescargaBot {
		return info, fmt.Errorf("archivo de %d bytes: la Bot API solo deja descargar hasta 20 MiB por archivo", info.FileSize)
	}
	return info, nil
}

// abrirArchivo descarga el archivo de Telegram en streaming. Quien
// llama cierra el cuerpo; nada se guarda en disco.
func (m *module) abrirArchivo(ctx context.Context, info archivoTelegram) (*http.Response, error) {
	tok, err := m.token()
	if err != nil {
		return nil, err
	}
	// La ruta viene de Telegram; aun asi, nada de salir de su carpeta.
	limpia := path.Clean("/" + info.FilePath)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		m.apiBase+"/file/bot"+tok+limpia, nil)
	if err != nil {
		return nil, errSinToken(err, tok)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Telegram no responde: %s", sinToken(err.Error(), tok))
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("Telegram no entrego el archivo (HTTP %d); puede haber vencido el file_id", resp.StatusCode)
	}
	return resp, nil
}

// mensajePorID busca una fila del historial por su id (el cursor).
func (m *module) mensajePorID(id int64) (mensajeGuardado, bool) {
	rows, err := m.core.DB().Query(`SELECT `+columnasMensaje+
		` FROM telegram_messages WHERE id=?`, id)
	if err != nil {
		return mensajeGuardado{}, false
	}
	defer rows.Close()
	msgs, err := escanearMensajes(rows)
	if err != nil || len(msgs) == 0 {
		return mensajeGuardado{}, false
	}
	return msgs[0], true
}

// mensajePorFileID busca la fila mas reciente con ese file_id.
func (m *module) mensajePorFileID(fileID string) (mensajeGuardado, bool) {
	rows, err := m.core.DB().Query(`SELECT `+columnasMensaje+
		` FROM telegram_messages WHERE file_id=? ORDER BY id DESC LIMIT 1`, fileID)
	if err != nil {
		return mensajeGuardado{}, false
	}
	defer rows.Close()
	msgs, err := escanearMensajes(rows)
	if err != nil || len(msgs) == 0 {
		return mensajeGuardado{}, false
	}
	return msgs[0], true
}

// crearEnlaceArchivo guarda un enlace temporal (solo el hash del
// token) y devuelve el token en claro, que solo sale esta vez.
func (m *module) crearEnlaceArchivo(fileID, fileName, mimeType string) (string, int64, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", 0, err
	}
	token := base64.RawURLEncoding.EncodeToString(b)
	sum := sha256.Sum256([]byte(token))
	ahora := time.Now()
	_, _ = m.core.DB().Exec(`DELETE FROM telegram_file_links WHERE expires<=?`, ahora.Unix())
	expires := ahora.Add(ttlEnlaceArchivo).Unix()
	_, err := m.core.DB().Exec(`INSERT INTO telegram_file_links
		(token_hash,file_id,file_name,mime_type,expires,created) VALUES(?,?,?,?,?,?)`,
		hex.EncodeToString(sum[:]), fileID, fileName, mimeType, expires, ahora.Unix())
	if err == nil {
		// Tope de enlaces vivos: los mas viejos salen.
		_, _ = m.core.DB().Exec(`DELETE FROM telegram_file_links
			WHERE token_hash NOT IN (SELECT token_hash FROM telegram_file_links ORDER BY created DESC, token_hash DESC LIMIT 100)`)
	}
	return token, expires, err
}

func (m *module) enlaceArchivo(token string) (fileID, fileName, mimeType string, ok bool) {
	if token == "" {
		return "", "", "", false
	}
	sum := sha256.Sum256([]byte(token))
	var guardado string
	var expires int64
	err := m.core.DB().QueryRow(`SELECT token_hash,file_id,file_name,mime_type,expires
		FROM telegram_file_links WHERE token_hash=?`, hex.EncodeToString(sum[:])).
		Scan(&guardado, &fileID, &fileName, &mimeType, &expires)
	if err != nil || expires <= time.Now().Unix() {
		_ = subtle.ConstantTimeCompare(sum[:], make([]byte, len(sum)))
		return "", "", "", false
	}
	esperado, err := hex.DecodeString(guardado)
	if err != nil || subtle.ConstantTimeCompare(sum[:], esperado) != 1 {
		return "", "", "", false
	}
	return fileID, fileName, mimeType, true
}

// toolDownloadFile es telegram_download_file: devuelve un enlace
// temporal para bajar la multimedia sin que ThowiShell la almacene.
func (m *module) toolDownloadFile(raw json.RawMessage) (string, bool) {
	var args struct {
		ID     int64  `json:"id"`
		FileID string `json:"file_id"`
		Base   string `json:"base"`
	}
	_ = json.Unmarshal(raw, &args)
	fileID := strings.TrimSpace(args.FileID)
	fileName, mimeType := "", ""
	if args.ID > 0 {
		msg, ok := m.mensajePorID(args.ID)
		if !ok {
			return fmt.Sprintf("no hay mensaje %d en el historial (puede haberse podado o vaciado)", args.ID), true
		}
		if msg.FileID == "" {
			return fmt.Sprintf("el mensaje %d es de tipo %s y no trae archivo", args.ID, msg.Type), true
		}
		fileID, fileName, mimeType = msg.FileID, msg.FileName, msg.MimeType
	}
	if fileID == "" {
		return "pasa id (id del mensaje en el historial) o file_id", true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	info, err := m.infoArchivo(ctx, fileID)
	if err != nil {
		return err.Error(), true
	}
	if fileName == "" {
		fileName = path.Base(info.FilePath)
	}
	base := strings.TrimSuffix(strings.TrimSpace(args.Base), "/")
	if base == "" {
		var err error
		base, err = m.core.EnsurePublicBase("telegram-consulta")
		if err != nil {
			return "no se pudo obtener una base publica para el enlace: " + err.Error() +
				". Pasa base con tu dominio o configura APP_URL.", true
		}
		base = strings.TrimSuffix(base, "/")
	}
	token, expires, err := m.crearEnlaceArchivo(fileID, fileName, mimeType)
	if err != nil {
		return "no se pudo crear el enlace: " + err.Error(), true
	}
	out, _ := json.Marshal(map[string]any{
		"ok": true, "url": base + "/modules/telegram/file?dtoken=" + token,
		"file_name": fileName, "file_size": info.FileSize, "expires": expires,
		"nota": "Enlace temporal (1 hora, descargas ilimitadas hasta vencer). " +
			"ThowiShell no guarda el archivo: al abrir el enlace lo pide a Telegram " +
			"en ese momento y lo transmite. Descargalo con curl o tu cliente HTTP.",
	})
	return string(out), false
}

// archivoPublico: GET /modules/telegram/file, sin sesion. Vale con
// dtoken (enlace temporal de telegram_download_file) o con el token
// de consulta + id/file_id. Transmite desde Telegram sin almacenar.
func (m *module) archivoPublico(w http.ResponseWriter, r *http.Request) {
	ip := m.ipCliente(r)
	lim := m.limitador()
	if espera, ok := lim.permitir(ip); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(espera.Seconds())+1))
		http.Error(w, "demasiadas peticiones", http.StatusTooManyRequests)
		return
	}
	q := r.URL.Query()
	fileID, fileName, mimeType := "", "", ""
	if dtoken := q.Get("dtoken"); dtoken != "" {
		var ok bool
		fileID, fileName, mimeType, ok = m.enlaceArchivo(dtoken)
		if !ok {
			lim.registrarFallo(ip)
			http.NotFound(w, r)
			return
		}
	} else {
		token := q.Get("token")
		if token == "" {
			if resto, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
				token = resto
			}
		}
		if !m.tokenConsultaValido(token) {
			lim.registrarFallo(ip)
			http.NotFound(w, r)
			return
		}
		if s := q.Get("id"); s != "" {
			id, err := strconv.ParseInt(s, 10, 64)
			if err != nil || id < 1 {
				errorConsulta(w, "id debe ser el id del mensaje en el historial")
				return
			}
			msg, ok := m.mensajePorID(id)
			if !ok || msg.FileID == "" {
				http.NotFound(w, r)
				return
			}
			fileID, fileName, mimeType = msg.FileID, msg.FileName, msg.MimeType
		}
		if fileID == "" {
			if fid := strings.TrimSpace(q.Get("file_id")); fid != "" {
				// Solo si consta en el historial (alcance del token).
				if msg, ok := m.mensajePorFileID(fid); ok {
					fileID, fileName, mimeType = msg.FileID, msg.FileName, msg.MimeType
				} else {
					http.NotFound(w, r)
					return
				}
			}
		}
		if fileID == "" {
			errorConsulta(w, "pasa id (mensaje del historial) o file_id")
			return
		}
	}
	lim.registrarExito(ip)

	ctx, cancel := context.WithTimeout(r.Context(), 120*time.Second)
	defer cancel()
	info, err := m.infoArchivo(ctx, fileID)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	resp, err := m.abrirArchivo(ctx, info)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if fileName == "" {
		fileName = path.Base(info.FilePath)
	}
	if mimeType == "" {
		mimeType = mime.TypeByExtension(path.Ext(fileName))
	}
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("Content-Disposition",
		`attachment; filename="`+nombreSeguro(fileName)+`"`)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if info.FileSize > 0 {
		w.Header().Set("Content-Length", strconv.FormatInt(info.FileSize, 10))
	}
	// Tope duro al transmitir: nunca mas de lo que la Bot API permite.
	_, _ = io.Copy(w, io.LimitReader(resp.Body, maxDescargaBot))
}

func nombreSeguro(nombre string) string {
	nombre = path.Base(strings.ReplaceAll(nombre, "\\", "/"))
	var b strings.Builder
	for _, r := range nombre {
		if r == '"' || r < 0x20 || r == 0x7f {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 || b.String() == "." {
		return "archivo"
	}
	return b.String()
}
