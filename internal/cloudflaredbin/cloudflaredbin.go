// Paquete cloudflaredbin resuelve el binario oficial cloudflared:
// CLOUDFLARED_BIN si esta configurado, el del PATH, o una copia
// gestionada en data/bin descargada de la ultima release oficial de
// GitHub con SHA-256 verificado contra el digest que publica la API
// (marcador .sha256, refresco a los 30 dias; si el refresco falla se
// sigue con la copia verificada). Lo usan el proveedor quick tunnel
// del nucleo y el modulo Cloudflared, sin duplicar la descarga.
package cloudflaredbin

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
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	managedMaxAge    = 30 * 24 * time.Hour
	maxBinaryBytes   = 128 << 20
	maxReleaseMeta   = 4 << 20
	latestReleaseAPI = "https://api.github.com/repos/cloudflare/cloudflared/releases/latest"
)

var (
	// binMu serializa la resolucion/descarga del binario
	// gestionado: dos tuneles a la vez no descargan dos veces.
	binMu sync.Mutex
)

// ManagedPath: copia gestionada dentro de data/bin.
func ManagedPath(dataDir string) string {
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

// Available: prueba barata de salud para el modo auto
// (sin descargar nada): binario configurado/PATH/copia verificada,
// o plataforma con asset oficial descargable.
func Available(configured, dataDir string) bool {
	if configured != "" {
		if p, err := exec.LookPath(configured); err == nil && esEjecutableRegular(p) {
			return true
		}
		return esEjecutableRegular(configured)
	}
	if p, err := exec.LookPath("cloudflared"); err == nil && esEjecutableRegular(p) {
		return true
	}
	if dataDir != "" && VerifyCached(ManagedPath(dataDir)) == nil {
		return true
	}
	_, err := Asset(runtime.GOOS, runtime.GOARCH)
	return err == nil
}

// Resolve resuelve el ejecutable a usar (ver cabecera).
func Resolve(ctx context.Context, configured, dataDir string) (string, error) {
	binMu.Lock()
	defer binMu.Unlock()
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
	asset, err := Asset(runtime.GOOS, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	path := ManagedPath(dataDir)
	cacheOK := VerifyCached(path) == nil
	if cacheOK {
		if info, err := os.Stat(path); err == nil && time.Since(info.ModTime()) < managedMaxAge {
			return path, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", fmt.Errorf("crear carpeta del cloudflared gestionado: %w", err)
	}
	if err := download(ctx, asset, path); err != nil {
		if cacheOK {
			log.Printf("cloudflared: refresco fallido (%v); sigo con la copia verificada", err)
			return path, nil
		}
		return "", err
	}
	return path, nil
}

func Asset(goos, goarch string) (string, error) {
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

// --- descarga verificada del binario oficial (adaptado) ---

type ReleaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
	Digest             string `json:"digest"`
	Size               int64  `json:"size"`
}

type Release struct {
	Assets []ReleaseAsset `json:"assets"`
}

func download(ctx context.Context, assetName, destination string) error {
	asset, digest, err := resolveAsset(ctx, assetName)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, asset.BrowserDownloadURL, nil)
	if err != nil {
		return fmt.Errorf("preparar descarga de cloudflared: %w", err)
	}
	req.Header.Set("User-Agent", "ThowiShell")
	resp, err := githubClient(90 * time.Second).Do(req)
	if err != nil {
		return fmt.Errorf("descargar cloudflared: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("descargar cloudflared: HTTP %s", resp.Status)
	}
	if resp.ContentLength > maxBinaryBytes {
		return fmt.Errorf("descargar cloudflared: binario demasiado grande (%d bytes)", resp.ContentLength)
	}
	tmp, err := os.CreateTemp(filepath.Dir(destination), ".cloudflared-*")
	if err != nil {
		return fmt.Errorf("crear temporal de cloudflared: %w", err)
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(tmp, hasher), io.LimitReader(resp.Body, maxBinaryBytes+1))
	closeErr := tmp.Close()
	if copyErr != nil {
		return fmt.Errorf("descargar cloudflared: %w", copyErr)
	}
	if closeErr != nil {
		return fmt.Errorf("cerrar temporal de cloudflared: %w", closeErr)
	}
	if written == 0 || written > maxBinaryBytes {
		return fmt.Errorf("descargar cloudflared: tamano invalido %d", written)
	}
	if asset.Size > 0 && written != asset.Size {
		return fmt.Errorf("descargar cloudflared: tamano %d, esperado %d", written, asset.Size)
	}
	if actual := hex.EncodeToString(hasher.Sum(nil)); actual != digest {
		return fmt.Errorf("descargar cloudflared: SHA-256 no coincide (got %s, esperado %s)", actual, digest)
	}
	if err := validateHeader(tmpPath); err != nil {
		return err
	}
	if err := os.Chmod(tmpPath, 0o755); err != nil {
		return fmt.Errorf("hacer ejecutable cloudflared: %w", err)
	}
	return publishBinary(tmpPath, destination, digest)
}

func resolveAsset(ctx context.Context, assetName string) (ReleaseAsset, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseAPI, nil)
	if err != nil {
		return ReleaseAsset{}, "", fmt.Errorf("preparar consulta de release de cloudflared: %w", err)
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "ThowiShell")
	resp, err := githubClient(30 * time.Second).Do(req)
	if err != nil {
		return ReleaseAsset{}, "", fmt.Errorf("consultar release de cloudflared: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ReleaseAsset{}, "", fmt.Errorf("consultar release de cloudflared: HTTP %s", resp.Status)
	}
	var release Release
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxReleaseMeta)).Decode(&release); err != nil {
		return ReleaseAsset{}, "", fmt.Errorf("leer release de cloudflared: %w", err)
	}
	return SelectAsset(release, assetName)
}

func SelectAsset(release Release, assetName string) (ReleaseAsset, string, error) {
	for _, asset := range release.Assets {
		if asset.Name != assetName {
			continue
		}
		if asset.Size <= 0 || asset.Size > maxBinaryBytes {
			return ReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared con tamano invalido %d", assetName, asset.Size)
		}
		u, err := url.Parse(asset.BrowserDownloadURL)
		if err != nil || u.Scheme != "https" || strings.ToLower(u.Hostname()) != "github.com" ||
			!strings.HasPrefix(u.Path, "/cloudflare/cloudflared/releases/download/") {
			return ReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared con URL de descarga inesperada", assetName)
		}
		digest, err := parseDigest(asset.Digest)
		if err != nil {
			return ReleaseAsset{}, "", fmt.Errorf("asset %q de cloudflared: %w", assetName, err)
		}
		return asset, digest, nil
	}
	return ReleaseAsset{}, "", fmt.Errorf("la release de cloudflared no trae el asset %q", assetName)
}

func parseDigest(value string) (string, error) {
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

func githubClient(timeout time.Duration) *http.Client {
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return errors.New("demasiadas redirecciones")
			}
			if req.URL.Scheme != "https" || !allowedGitHubHost(req.URL.Hostname()) {
				return fmt.Errorf("redireccion de cloudflared rechazada a %q", req.URL.String())
			}
			return nil
		},
	}
}

func allowedGitHubHost(host string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	return host == "api.github.com" || host == "github.com" || strings.HasSuffix(host, ".githubusercontent.com")
}

func VerifyCached(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBinaryBytes {
		return errors.New("cloudflared en cache no es un archivo regular valido")
	}
	marker, err := os.ReadFile(path + ".sha256")
	if err != nil {
		return err
	}
	digest, err := parseDigest(strings.TrimSpace(string(marker)))
	if err != nil {
		return err
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	hasher := sha256.New()
	_, copyErr := io.Copy(hasher, io.LimitReader(f, maxBinaryBytes+1))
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
	return validateHeader(path)
}

// publishBinary instala el binario verificado y su
// marcador, restaurando los anteriores si algo falla a medias.
func publishBinary(tmpPath, destination, digest string) error {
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
	if err := writeMarker(marker, digest); err != nil {
		restore()
		return err
	}
	_ = os.Remove(backup)
	_ = os.Remove(markerBackup)
	return nil
}

func writeMarker(path, digest string) error {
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

func validateHeader(path string) error {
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
