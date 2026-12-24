package main

// Cliente FRP nativo de Gradio: sin binario frpc, sin descargas y sin
// Gradio Python. Adaptado del internal/gradiolive de ThowiLabs-MCP, que a
// su vez implementa el protocolo FRP 0.44 de fatedier/Hugging Face
// (Apache 2.0): se pide un servidor a api.gradio.app, se abre TLS con la
// CA que devuelve, encima yamux, y por el canal de control cifrado se
// registra un proxy http con subdominio aleatorio; la URL publica
// gradio.live llega en NewProxyResp. Cada peticion publica abre una
// work conn que se empalma con el puerto local.

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	frpcrypto "github.com/fatedier/golib/crypto"
	frpio "github.com/fatedier/golib/io"
	jsonMsg "github.com/fatedier/golib/msg/json"
	"github.com/hashicorp/yamux"
)

const gradioAPI = "https://api.gradio.app/v3/tunnel-request"

// El servidor FRP de Gradio usa token vacio; el nombre de proxy unico es
// lo que identifica el tunel y de el deriva la URL publica.
const gradioToken = ""

func init() { frpcrypto.DefaultSalt = "frp" }

// Mensajes FRP que usa el cliente (tipos de fatedier, Apache 2.0).
type frpLogin struct {
	Version      string `json:"version,omitempty"`
	Os           string `json:"os,omitempty"`
	Arch         string `json:"arch,omitempty"`
	PrivilegeKey string `json:"privilege_key,omitempty"`
	Timestamp    int64  `json:"timestamp,omitempty"`
	PoolCount    int    `json:"pool_count,omitempty"`
}
type frpLoginResp struct {
	RunID string `json:"run_id,omitempty"`
	Error string `json:"error,omitempty"`
}
type frpNewProxy struct {
	ProxyName      string   `json:"proxy_name,omitempty"`
	ProxyType      string   `json:"proxy_type,omitempty"`
	UseEncryption  bool     `json:"use_encryption,omitempty"`
	UseCompression bool     `json:"use_compression,omitempty"`
	CustomDomains  []string `json:"custom_domains,omitempty"`
	SubDomain      string   `json:"subdomain,omitempty"`
}
type frpNewProxyResp struct {
	ProxyName  string `json:"proxy_name,omitempty"`
	RemoteAddr string `json:"remote_addr,omitempty"`
	Error      string `json:"error,omitempty"`
}
type frpNewWorkConn struct {
	RunID string `json:"run_id,omitempty"`
}
type frpReqWorkConn struct{}
type frpStartWorkConn struct {
	ProxyName string `json:"proxy_name,omitempty"`
	Error     string `json:"error,omitempty"`
}
type frpPing struct{}
type frpPong struct {
	Error string `json:"error,omitempty"`
}
type frpKill struct{}

var frpCtl = func() *jsonMsg.MsgCtl {
	ctl := jsonMsg.NewMsgCtl()
	ctl.RegisterMsg('o', frpLogin{})
	ctl.RegisterMsg('1', frpLoginResp{})
	ctl.RegisterMsg('p', frpNewProxy{})
	ctl.RegisterMsg('2', frpNewProxyResp{})
	ctl.RegisterMsg('w', frpNewWorkConn{})
	ctl.RegisterMsg('r', frpReqWorkConn{})
	ctl.RegisterMsg('s', frpStartWorkConn{})
	ctl.RegisterMsg('h', frpPing{})
	ctl.RegisterMsg('4', frpPong{})
	ctl.RegisterMsg('k', frpKill{})
	return ctl
}()

type gradioServer struct {
	Host   string `json:"host"`
	Port   int    `json:"port"`
	RootCA string `json:"root_ca"`
}

var gradioURLRe = regexp.MustCompile(`^https://[a-zA-Z0-9-]+\.gradio\.live/?$`)

func fetchGradioServer(ctx context.Context) (gradioServer, error) {
	var out gradioServer
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, gradioAPI, nil)
	if err != nil {
		return out, err
	}
	client := &http.Client{Timeout: 35 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redireccion inesperada de Gradio") }}
	res, err := client.Do(req)
	if err != nil {
		return out, fmt.Errorf("api de Gradio: %w", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return out, fmt.Errorf("api de Gradio: HTTP %d", res.StatusCode)
	}
	var servers []gradioServer
	if err := json.NewDecoder(io.LimitReader(res.Body, 64<<10)).Decode(&servers); err != nil || len(servers) == 0 {
		return out, errors.New("respuesta invalida de la api de Gradio")
	}
	out = servers[0]
	if out.Port < 1 || out.Port > 65535 || !validGradioHost(out.Host) {
		return gradioServer{}, errors.New("servidor FRP de Gradio invalido")
	}
	if !x509.NewCertPool().AppendCertsFromPEM([]byte(out.RootCA)) {
		return gradioServer{}, errors.New("CA TLS de Gradio invalida")
	}
	return out, nil
}

func validGradioHost(host string) bool {
	if len(host) > 253 || !strings.Contains(host, ".") || strings.Contains(host, "..") ||
		strings.EqualFold(host, "localhost") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return !ip.IsLoopback() && !ip.IsPrivate() && !ip.IsUnspecified()
	}
	return true
}

func randomProxyName() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// gradioSession mantiene una sesion FRP hasta que ctx se cancela o el
// servidor corta. onURL recibe la URL publica al registrar el proxy.
func gradioSession(ctx context.Context, srv gradioServer, localAddr, proxy string, onURL func(string)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(srv.RootCA)) {
		return errors.New("CA TLS de Gradio invalida")
	}
	conn, err := (&net.Dialer{Timeout: 12 * time.Second, KeepAlive: 30 * time.Second}).
		DialContext(ctx, "tcp", net.JoinHostPort(srv.Host, fmt.Sprint(srv.Port)))
	if err != nil {
		return fmt.Errorf("conexion FRP: %w", err)
	}
	defer conn.Close()
	if _, err := conn.Write([]byte{0x17}); err != nil { // byte inicial del listener TLS de Gradio
		return err
	}
	tlsConn := tls.Client(conn, &tls.Config{RootCAs: pool, ServerName: srv.Host, MinVersion: tls.VersionTLS12})
	hctx, hcancel := context.WithTimeout(ctx, 15*time.Second)
	err = tlsConn.HandshakeContext(hctx)
	hcancel()
	if err != nil {
		return fmt.Errorf("handshake TLS FRP: %w", err)
	}
	cfg := yamux.DefaultConfig()
	cfg.LogOutput = io.Discard
	cfg.KeepAliveInterval = 60 * time.Second
	mux, err := yamux.Client(tlsConn, cfg)
	if err != nil {
		return err
	}
	defer mux.Close()
	go func() {
		select {
		case <-ctx.Done():
			mux.Close()
		case <-mux.CloseChan():
		}
	}()
	control, err := mux.OpenStream()
	if err != nil {
		return err
	}
	defer control.Close()
	ts := time.Now().Unix()
	key := md5.Sum([]byte(fmt.Sprintf("%s%d", gradioToken, ts)))
	login := &frpLogin{Version: "0.44.0", Os: runtime.GOOS, Arch: runtime.GOARCH,
		PoolCount: 5, Timestamp: ts, PrivilegeKey: hex.EncodeToString(key[:])}
	if err := frpCtl.WriteMsg(control, login); err != nil {
		return fmt.Errorf("login FRP: %w", err)
	}
	_ = control.SetReadDeadline(time.Now().Add(12 * time.Second))
	var resp frpLoginResp
	if err := frpCtl.ReadMsgInto(control, &resp); err != nil {
		return fmt.Errorf("respuesta de login FRP: %w", err)
	}
	_ = control.SetReadDeadline(time.Time{})
	if resp.Error != "" {
		return fmt.Errorf("servidor FRP rechazo el login: %s", resp.Error)
	}
	if resp.RunID == "" {
		return errors.New("servidor FRP no devolvio RunID")
	}
	reader := frpcrypto.NewReader(control, []byte(gradioToken))
	writer, err := frpcrypto.NewWriter(control, []byte(gradioToken))
	if err != nil {
		return err
	}
	outgoing := make(chan any, 16)
	fault := make(chan error, 1)
	var once sync.Once
	stop := func(err error) { once.Do(func() { fault <- err; control.Close() }) }
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case m := <-outgoing:
				if err := frpCtl.WriteMsg(writer, m); err != nil {
					stop(fmt.Errorf("escritura FRP: %w", err))
					return
				}
			}
		}
	}()
	select {
	case outgoing <- &frpNewProxy{ProxyName: proxy, ProxyType: "http",
		UseEncryption: true, UseCompression: true,
		CustomDomains: []string{""}, SubDomain: "random"}:
	case <-ctx.Done():
		return ctx.Err()
	}
	received := make(chan jsonMsg.Message, 8)
	go func() {
		for {
			m, err := frpCtl.ReadMsg(reader)
			if err != nil {
				stop(fmt.Errorf("lectura FRP: %w", err))
				return
			}
			select {
			case received <- m:
			case <-ctx.Done():
				return
			}
		}
	}()
	workSem := make(chan struct{}, maxWorkConns)
	heartbeat := time.NewTicker(30 * time.Second)
	defer heartbeat.Stop()
	pongLast := time.Now()
	ready := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-fault:
			return err
		case <-heartbeat.C:
			if time.Since(pongLast) > 90*time.Second {
				return errors.New("FRP: heartbeat perdido")
			}
			select {
			case outgoing <- &frpPing{}:
			case <-ctx.Done():
				return ctx.Err()
			}
		case packet := <-received:
			switch v := packet.(type) {
			case *frpNewProxyResp:
				if v.Error != "" {
					return fmt.Errorf("FRP rechazo el proxy: %s", v.Error)
				}
				digest := sha256.Sum256([]byte(proxy))
				if v.ProxyName != hex.EncodeToString(digest[:])[:18] {
					return errors.New("respuesta FRP de proxy incorrecto")
				}
				if !gradioURLRe.MatchString(v.RemoteAddr) {
					return fmt.Errorf("URL publica inesperada: %s", v.RemoteAddr)
				}
				if !ready {
					ready = true
					onURL(strings.TrimSuffix(v.RemoteAddr, "/"))
				}
			case *frpReqWorkConn:
				// Limite por tunel: quien tenga la URL no puede
				// agotar FD/goroutines ni saturar el servicio local
				// abriendo work conns sin parar. Sin hueco, se
				// descarta la peticion (el relay reintentara).
				if release, ok := tryAcquireWork(workSem); ok {
					go func() {
						defer release()
						gradioWorkConn(ctx, mux, resp.RunID, localAddr)
					}()
				}
			case *frpPong:
				if v.Error != "" {
					return fmt.Errorf("FRP heartbeat rechazado: %s", v.Error)
				}
				pongLast = time.Now()
			case *frpKill:
				return errors.New("el servidor FRP pidio cerrar el tunel")
			}
		}
	}
}

// Limites de work conns por tunel: concurrencia maxima, plazo para
// completar el handshake FRP y plazo de inactividad una vez
// empalmada (una conexion que no mueve bytes no retiene FD para
// siempre). Son variables para poder bajarlas en tests.
var (
	maxWorkConns        = 64
	workHandshakeTTL    = 10 * time.Second
	workIdleTTL         = 5 * time.Minute
	workIdleCheckPeriod = 30 * time.Second
)

// tryAcquireWork toma un hueco del semaforo de work conns sin
// bloquear: sin hueco, la peticion se descarta.
func tryAcquireWork(sem chan struct{}) (func(), bool) {
	select {
	case sem <- struct{}{}:
		return func() { <-sem }, true
	default:
		return nil, false
	}
}

// gradioWorkConn empalma una peticion publica con el puerto local.
func gradioWorkConn(ctx context.Context, mux *yamux.Session, runID, localAddr string) {
	stream, err := mux.OpenStream()
	if err != nil {
		return
	}
	defer stream.Close()
	// Handshake con plazo: un relay que no responde no cuelga la
	// goroutine ni el hueco del semaforo.
	_ = stream.SetDeadline(time.Now().Add(workHandshakeTTL))
	if err := frpCtl.WriteMsg(stream, &frpNewWorkConn{RunID: runID}); err != nil {
		return
	}
	var started frpStartWorkConn
	if err := frpCtl.ReadMsgInto(stream, &started); err != nil || started.Error != "" {
		return
	}
	_ = stream.SetDeadline(time.Time{})
	local, err := (&net.Dialer{Timeout: 8 * time.Second}).DialContext(ctx, "tcp", localAddr)
	if err != nil {
		return
	}
	defer local.Close()
	remote, err := frpio.WithEncryption(stream, []byte(gradioToken))
	if err != nil {
		return
	}
	joinWithIdleTimeout(local, frpio.WithCompression(remote), stream)
}

// activityConn cuenta bytes movidos para detectar inactividad.
type activityConn struct {
	net.Conn
	last *atomic.Int64
}

func (c activityConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c activityConn) Write(b []byte) (int, error) {
	n, err := c.Conn.Write(b)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// joinWithIdleTimeout empalma local<->remoto y corta ambas puntas
// si no se mueve ningun byte durante workIdleTTL. extra es el
// stream yamux subyacente, para cerrarlo tambien al cortar.
func joinWithIdleTimeout(local net.Conn, remote io.ReadWriteCloser, extra io.Closer) {
	var last atomic.Int64
	last.Store(time.Now().UnixNano())
	done := make(chan struct{})
	defer close(done)
	go func() {
		t := time.NewTicker(workIdleCheckPeriod)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case now := <-t.C:
				if now.Sub(time.Unix(0, last.Load())) >= workIdleTTL {
					local.Close()
					remote.Close()
					if extra != nil {
						extra.Close()
					}
					return
				}
			}
		}
	}()
	frpio.Join(activityConn{local, &last}, activityReaderWriter{remote, &last})
}

// activityReaderWriter igual que activityConn para el lado remoto,
// que tras cifrado/compresion ya no es net.Conn.
type activityReaderWriter struct {
	io.ReadWriteCloser
	last *atomic.Int64
}

func (c activityReaderWriter) Read(b []byte) (int, error) {
	n, err := c.ReadWriteCloser.Read(b)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

func (c activityReaderWriter) Write(b []byte) (int, error) {
	n, err := c.ReadWriteCloser.Write(b)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}
