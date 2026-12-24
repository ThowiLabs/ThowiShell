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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	cloudflaredStartupTimeout   = 60 * time.Second
	cloudflaredManagedMaxAge    = 30 * 24 * time.Hour
	cloudflaredMaxBinaryBytes   = 128 << 20
	cloudflaredMaxReleaseMeta   = 4 << 20
	cloudflaredLatestReleaseAPI = "https://api.github.com/repos/cloudflare/cloudflared/releases/latest"
)

var (
	cloudflaredURLRe   = regexp.MustCompile(`https://[a-zA-Z0-9-]+\.trycloudflare\.(?:com|app)`)
	cloudflaredURLFull = regexp.MustCompile(`^https://[a-zA-Z0-9-]+\.trycloudflare\.(?:com|app)$`)
	// cloudflaredBinMu serializa la resolucion/descarga del binario
	// gestionado: dos tuneles a la vez no descargan dos veces.
	cloudflaredBinMu sync.Mutex
)

// cloudflaredManagedPath: copia gestionada dentro de data/bin.
func cloudflaredManagedPath(dataDir string) string {
	name := "thowishell-cloudflared"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dataDir, "bin", name)
}

func esEjecutableRegular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// cloudflaredDisponible: prueba barata de salud para el modo auto
// (sin descargar nada): binario configurado/PATH/copia verificada,
// o plataforma con asset oficial descargable.
func cloudflaredDisponible(configured, dataDir string) bool {
	if configured != "" {
		if p, err := exec.LookPath(configured); err == nil && esEjecutableRegular(p) {
			return true
		}
		return esEjecutableRegular(configured)
	}
	if p, err := exec.LookPath("cloudflared"); err == nil && esEjecutableRegular(p) {
		return true
	}
	if dataDir != "" && verifyCachedCloudflared(cloudflaredManagedPath(dataDir)) == nil {
		return true
	}
	_, err := cloudflaredAsset(runtime.GOOS, runtime.GOARCH)
	return err == nil
}

// cloudflaredBinary resuelve el ejecutable a usar (ver cabecera).
func cloudflaredBinary(ctx context.Context, configured, dataDir string) (string, error) {
	cloudflaredBinMu.Lock()
	defer cloudflaredBinMu.Unlock()
	if configured != "" {
		if p, err := exec.LookPath(configured); err == nil && esEjecutableRegular(p) {
			return p, nil
		}
		if esEjecutableRegular(configured) {
			return configured, nil
		}
		return "", fmt.Errorf("CLOUDFLARED_BIN no es un ejecutable accesible: %s", configured)
	}
	if p, err := exec.LookPath("cloudflared"); err == nil && esEjecutableRegular(p) {
		return p, nil
	}
	if dataDir == "" {
		return "", errors.New("cloudflared no esta en el PATH y no hay directorio de datos para la copia gestionada")
	}
	asset, err := cloudflaredAsset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	path := cloudflaredManagedPath(dataDir)
	cacheOK := verifyCachedCloudflared(path) == nil
	if cacheOK {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < cloudflaredManagedMaxAge {
			return path, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("crear carpeta del cloudflared gestionado: %w", err)
	}
	if err := downloadCloudflared(ctx, asset, path); err != nil {
		if cacheOK {
			log.Printf("cloudflared: refresco fallido (%v); sigo con la copia verificada", err)
			return path, nil
		}
		return "", err
	}
	return path, nil
}

func cloudflaredAsset(goos, goarch string) (string, error) {
	switch goos {
	case "linux":
		switch goarch {
		case "amd64", "386", "arm", "arm64":
			return "cloudflared-linux-" + goarch, nil
		}
	case "windows":
		switch goarch {
		case "amd64", "386":
			return "cloudflared-windows-" + goarch + ".exe", nil
		}
	}
	return "", fmt.Errorf("cloudflared gestionado no disponible para %s/%s: instala cloudflared y dejalo en el PATH o define CLOUDFLARED_BIN", goos, goarch)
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

// --- descarga verificada del binario oficial (adaptado) ---

type cloudflaredReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
}

type cloudflaredRelease struct {
	Assets []cloudflaredReleaseAsset `json:"assets"`
}

func downloadCloudflared(ctx context.Context, assetName, destination string) error {
	asset, digest, err := resolveCloudflaredAsset(ctx, assetName)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return fmt.Errorf("preparar descarga de cloudflared: %w", err)
	}
	req.Header.Set("User-Agent", "ThowiShell")
	resp, err := cloudflaredGitHubClient(90 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("descargar cloudflared: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("descargar cloudflared: HTTP %s", resp.Status)
	}
	if resp.ContentLength > cloudflaredMaxBinaryBytes {
		return fmt.Errorf("descargar cloudflared: binario demasiado grande (%d bytes)", resp.ContentLength)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".cloudflared-*")
	if err != nil {
		return fmt.Errorf("crear temporal de cloudflared: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, cloudflaredMaxBinaryBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return fmt.Errorf("descargar cloudflared: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("cerrar temporal de cloudflared: %w", closeErr)
	}
	if written == 0 || written > cloudflaredMaxBinaryBytes {
		return fmt.Errorf("descargar cloudflared: tamano invalido %d", written)
	}
	if asset.Size > 0 && written != asset.Size {
		return fmt.Errorf("descargar cloudflared: tamano %d, esperado %d", written, asset.Size)
	}
	if actual := hex.EncodeToString(hasher.Sum(nil)); actual != digest {
		return fmt.Errorf("descargar cloudflared: SHA-256 no coincide (got %s, esperado %s)", actual, digest)
	}
	if err := validateCloudflaredHeader(tmpPath); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("hacer ejecutable cloudflared: %w", err)
	}
	return publishCloudflaredBinary(tmpPath, destination, digest)
}

func resolveCloudflaredAsset(ctx context.Context, assetName string) (cloudflaredReleaseAsset, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cloudflaredLatestReleaseAPI, nil)
	if err != nil {
		return cloudflaredReleaseAsset{}, "", fmt.Errorf("preparar consulta de release de cloudflared: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ThowiShell")
	resp, err := cloudflaredGitHubClient(30 * time.Second).Do(req)
	if err != nil {
		return cloudflaredReleaseAsset{}, "", fmt.Errorf("consultar release de cloudflared: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return cloudflaredReleaseAsset{}, "", fmt.Errorf("consultar release de cloudflared: HTTP %s", resp.Status)
	}
	var release cloudflaredRelease
	if err := json.NewDecoder(io.LimitReader(resp.Body, cloudflaredMaxReleaseMeta)).Decode(&release); err != nil {
		return cloudflaredReleaseAsset{}, "", fmt.Errorf("leer release de cloudflared: %w", err)
	}
	return selectCloudflaredAsset(release, assetName)
}

func selectCloudflaredAsset(release cloudflaredRelease, assetName string) (cloudflaredReleaseAsset, string, error) {
	for _, asset := range release.Assets {
		if asset.Name != assetName {
			continue
		}
		if asset.Size <= 0 || asset.Size > cloudflaredMaxBinaryBytes {
			return cloudflaredReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared con tamano invalido %d", assetName, asset.Size)
		}
		u, err := url.Parse(asset.BrowserDownloadURL)
		if err != nil || u.Scheme != "https" || strings.ToLower(u.Hostname()) != "github.com" ||
			!strings.HasPrefix(u.Path, "/cloudflare/cloudflared/releases/download/") {
			return cloudflaredReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared con URL de descarga inesperada", assetName)
		}
		digest, err := parseCloudflaredDigest(asset.Digest)
		if err != nil {
			return cloudflaredReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared: %w", assetName, err)
		}
		return asset, digest, nil
	}
	return cloudflaredReleaseAsset{}, "", fmt.Errorf("la release de cloudflared no trae el asset %q", assetName)
}

func parseCloudflaredDigest(value string) (string, error) {
	const prefix = "sha256:"
	if !strings.HasPrefix(value, prefix) {
		return "", errors.New("falta el digest SHA-256")
	}
	digest := strings.ToLower(strings.TrimPrefix(value, prefix))
	raw, err := hex.DecodeString(digest)
	if err != nil || len(raw) != sha256.Size {
		return "", errors.New("digest SHA-256 invalido")
	}
	return digest, nil
}

func cloudflaredGitHubClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("demasiadas redirecciones")
			}
			if req.URL.Scheme != "https" || !allowedCloudflaredGitHubHost(req.URL.Hostname()) {
				return fmt.Errorf("redireccion de cloudflared rechazada a %q", req.URL.String())
			}
			return nil
		},
	}
}

func allowedCloudflaredGitHubHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "api.github.com" || host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com")
}

func verifyCachedCloudflared(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > cloudflaredMaxBinaryBytes {
		return errors.New("cloudflared en cache no es un archivo regular valido")
	}
	marker, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return err
	}
	digest, err := parseCloudflaredDigest(strings.TrimSpace(string(marker)))
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, io.LimitReader(f, cloudflaredMaxBinaryBytes+1))
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	if closeErr != nil {
		return closeErr
	}
	if hex.EncodeToString(hasher.Sum(nil)) != digest {
		return errors.New("SHA-256 del cloudflared en cache no coincide")
	}
	return validateCloudflaredHeader(path)
}

// publishCloudflaredBinary instala el binario verificado y su
// marcador, restaurando los anteriores si algo falla a medias.
func publishCloudflaredBinary(tmpPath, destination, digest string) error {
	backup := destination + ".previous"
	marker := destination + ".sha256"
	markerBackup := marker + ".previous"
	_ = os.Remove(backup)
	_ = os.Remove(markerBackup)
	hadPrevious := false
	if _, err := os.Stat(destination); err == nil {
		if err := os.Rename(destination, backup); err != nil {
			return fmt.Errorf("respaldar cloudflared anterior: %w", err)
		}
		hadPrevious = true
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("revisar cloudflared anterior: %w", err)
	}
	hadMarker := false
	if _, err := os.Stat(marker); err == nil {
		if err := os.Rename(marker, markerBackup); err != nil {
			if hadPrevious {
				_ = os.Rename(backup, destination)
			}
			return fmt.Errorf("respaldar marcador de cloudflared: %w", err)
		}
		hadMarker = true
	} else if !errors.Is(err, os.ErrNotExist) {
		if hadPrevious {
			_ = os.Rename(backup, destination)
		}
		return fmt.Errorf("revisar marcador de cloudflared: %w", err)
	}
	restore := func() {
		_ = os.Remove(destination)
		_ = os.Remove(marker)
		if hadPrevious {
			_ = os.Rename(backup, destination)
		}
		if hadMarker {
			_ = os.Rename(markerBackup, marker)
		}
	}
	if err := os.Rename(tmpPath, destination); err != nil {
		restore()
		return fmt.Errorf("instalar cloudflared gestionado: %w", err)
	}
	if err := writeCloudflaredMarker(marker, digest); err != nil {
		restore()
		return err
	}
	_ = os.Remove(backup)
	_ = os.Remove(markerBackup)
	return nil
}

func writeCloudflaredMarker(path, digest string) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".cloudflared-digest-*")
	if err != nil {
		return fmt.Errorf("crear marcador de cloudflared: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if _, err := io.WriteString(tmp, "sha256:"+digest+"\n"); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("escribir marcador de cloudflared: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cerrar marcador de cloudflared: %w", err)
	}
	if err := os.Chmod(tmpPath, 0o644); err != nil {
		return fmt.Errorf("chmod marcador de cloudflared: %w", err)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("reemplazar marcador de cloudflared: %w", err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("instalar marcador de cloudflared: %w", err)
	}
	return nil
}

func validateCloudflaredHeader(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("validar cloudflared descargado: %w", err)
	}
	defer f.Close()
	header := make([]byte, 4)
	n, err := io.ReadFull(f, header)
	if err != nil || n != len(header) {
		return errors.New("validar cloudflared descargado: archivo demasiado corto")
	}
	if runtime.GOOS == "windows" {
		if header[0] != 'M' || header[1] != 'Z' {
			return errors.New("validar cloudflared descargado: se esperaba un ejecutable de Windows")
		}
		return nil
	}
	if string(header) != "\x7fELF" {
		return errors.New("validar cloudflared descargado: se esperaba un ejecutable ELF")
	}
	return nil
}
