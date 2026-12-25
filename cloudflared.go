package main

// Proveedor cloudflared: quick tunnel de Cloudflare
// (https://<algo>.trycloudflare.com, sin cuenta ni dominio).
// Adaptado del internal/quicktunnel de ThowiLabs-MCP: el protocolo
// del tunel lo habla el binario oficial cloudflared, que aqui se
// resuelve en este orden: CLOUDFLARED_BIN si esta configurado, el
// cloudflared del PATH si existe, o una copia gestionada en
// data/bin descargada de la ultima release oficial de GitHub con
// SHA-256 verificado contra el digest que publica la API (con
// marcador .sha256 y refresco a los 30 dias; si el refresco falla
// se sigue con la copia verificada). Nuestro codigo es Go puro
// (CGO_ENABLED=0); el unico proceso externo es ese binario.
//
// Ojo: la URL de un quick tunnel cambia en cada arranque (no hay
// nombre de proxy que la derive como en Gradio) y Cloudflare no
// soporta SSE en quick tunnels: la terminal no fluye por esa URL,
// aunque panel, login, OAuth y MCP si funcionan.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/ThowiLabs/thowishell/internal/cloudflaredbin"
)

const cloudflaredStartupTimeout = 60 * time.Second

var (
	cloudflaredURLRe   = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.(?:com|app)`)
	cloudflaredURLFull = regexp.MustCompile(`^https://[a-zA-Z0-9-]+\.trycloudflare\.(?:com|app)$`)
)

// La resolucion y descarga verificada del binario vive en
// internal/cloudflaredbin, compartida con el modulo Cloudflared.
type cloudflaredRelease = cloudflaredbin.Release
type cloudflaredReleaseAsset = cloudflaredbin.ReleaseAsset

func cloudflaredManagedPath(dataDir string) string { return cloudflaredbin.ManagedPath(dataDir) }
func cloudflaredDisponible(configured, dataDir string) bool {
	return cloudflaredbin.Available(configured, dataDir)
}
func cloudflaredBinary(ctx context.Context, configured, dataDir string) (string, error) {
	return cloudflaredbin.Resolve(ctx, configured, dataDir)
}
func cloudflaredAsset(goos, goarch string) (string, error) { return cloudflaredbin.Asset(goos, goarch) }
func selectCloudflaredAsset(rel cloudflaredRelease, assetName string) (cloudflaredReleaseAsset, string, error) {
	return cloudflaredbin.SelectAsset(rel, assetName)
}

// cloudflaredSession mantiene un quick tunnel hasta que ctx se
// cancela o el proceso muere. onURL recibe la URL publica al
// aparecer en la salida (cada arranque da una URL nueva).
func cloudflaredSession(ctx context.Context, configured, dataDir, localAddr string, onURL func(string)) error {
	return cloudflaredSessionOpts(ctx, configured, dataDir, localAddr, tunnelOptions{}, onURL)
}

// cloudflaredArgs arma el comando del quick tunnel. Con ajustes
// avanzados localAddr es el proxy local (http) y aun asi se pasan
// --http-host-header / --no-tls-verify al CLI, como se haria a
// mano; el proxy aplica lo mismo hacia el origen.
func cloudflaredArgs(localAddr string, opts tunnelOptions) []string {
	args := []string{"tunnel", "--no-autoupdate", "--url", "http://" + localAddr}
	if opts.HTTPHostHeader != "" {
		args = append(args, "--http-host-header", opts.HTTPHostHeader)
	}
	if opts.NoTLSVerify {
		args = append(args, "--no-tls-verify")
	}
	return args
}

func cloudflaredSessionOpts(ctx context.Context, configured, dataDir, localAddr string, opts tunnelOptions, onURL func(string)) error {
	binary, err := cloudflaredBinary(ctx, configured, dataDir)
	if err != nil {
		return err
	}
	collector := newCloudflaredCollector()
	cmd := exec.CommandContext(ctx, binary, cloudflaredArgs(localAddr, opts)...)
	cmd.Stdout = collector
	cmd.Stderr = collector
	cmd.Env = cloudflaredEnv(dataDir)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("arrancar cloudflared: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(cloudflaredStartupTimeout)
	defer timer.Stop()
	ready := false
	for {
		select {
		case publicURL := <-collector.urlCh:
			if !cloudflaredURLFull.MatchString(publicURL) {
				_ = cmd.Process.Kill()
				<-done
				return fmt.Errorf("URL publica inesperada de cloudflared: %s", publicURL)
			}
			ready = true
			timer.Stop()
			onURL(publicURL)
		case err := <-done:
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err == nil {
				err = errors.New("cloudflared salio sin mas")
			}
			if !ready {
				return fmt.Errorf("cloudflared salio antes de publicar URL: %w: %s", err, collector.diagnostic())
			}
			return fmt.Errorf("cloudflared termino: %w: %s", err, collector.diagnostic())
		case <-timer.C:
			if !ready {
				_ = cmd.Process.Kill()
				<-done
				return fmt.Errorf("timeout esperando la URL de cloudflared (%s): %s", cloudflaredStartupTimeout, collector.diagnostic())
			}
		}
	}
}

// cloudflaredEnv: entorno heredado; si falta HOME (servicio sin
// perfil), apunta al directorio de datos para que cloudflared no
// falle buscando donde escribir su carpeta.
func cloudflaredEnv(dataDir string) []string {
	env := os.Environ()
	if dataDir == "" {
		return env
	}
	if runtime.GOOS == "windows" {
		if os.Getenv("USERPROFILE") == "" {
			env = append(env, "USERPROFILE="+dataDir)
		}
	} else if os.Getenv("HOME") == "" {
		env = append(env, "HOME="+dataDir)
	}
	return env
}

type cloudflaredCollector struct {
	mu    sync.Mutex
	buf   strings.Builder
	urlCh chan string
	once  sync.Once
}

func newCloudflaredCollector() *cloudflaredCollector {
	return &cloudflaredCollector{urlCh: make(chan string, 1)}
}

func (c *cloudflaredCollector) Write(p []byte) (int, error) {
	c.mu.Lock()
	if c.buf.Len() < 32<<10 {
		rest := (32 << 10) - c.buf.Len()
		if len(p) > rest {
			c.buf.Write(p[:rest])
		} else {
			c.buf.Write(p)
		}
	}
	text := c.buf.String()
	c.mu.Unlock()
	if publicURL := cloudflaredURLRe.FindString(text); publicURL != "" {
		c.once.Do(func() { c.urlCh <- publicURL })
	}
	return len(p), nil
}

func (c *cloudflaredCollector) diagnostic() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	text := strings.TrimSpace(c.buf.String())
	if text == "" {
		return "sin salida de cloudflared"
	}
	if len(text) > 4096 {
		text = text[len(text)-4096:]
	}
	return text
}
