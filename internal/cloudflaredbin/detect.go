package cloudflaredbin

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Info describe el cloudflared detectado sin descargar nada.
type Info struct {
	Installed  bool
	Path       string // ruta del binario (no es un secreto)
	Source     string // CLOUDFLARED_BIN, PATH, gestionado o ""
	Version    string // solo si se pidio con Version o Install
	CanInstall bool   // hay asset oficial para este SO/arquitectura
	Asset      string // asset oficial que se descargaria
	Error      string // problema claro (ej. CLOUDFLARED_BIN invalido)
}

// Detect busca cloudflared en CLOUDFLARED_BIN, PATH y la copia
// gestionada verificada de data/bin, en ese orden. No descarga ni
// ejecuta nada: la copia gestionada solo cuenta si su SHA-256
// coincide con el marcador guardado al descargarla.
func Detect(configured, dataDir string) Info {
	info := Info{}
	if asset, err := Asset(runtime.GOOS, runtime.GOARCH); err == nil {
		info.CanInstall = true
		info.Asset = asset
	}
	if configured != "" {
		if p, err := exec.LookPath(configured); err == nil && esEjecutableRegular(p) {
			info.Installed, info.Path, info.Source = true, p, "CLOUDFLARED_BIN"
			return info
		}
		if esEjecutableRegular(configured) {
			info.Installed, info.Path, info.Source = true, configured, "CLOUDFLARED_BIN"
			return info
		}
		info.Error = "CLOUDFLARED_BIN no es un ejecutable accesible; corrige esa ruta o quitala para usar el PATH o la copia gestionada"
		return info
	}
	if p, err := exec.LookPath("cloudflared"); err == nil && esEjecutableRegular(p) {
		info.Installed, info.Path, info.Source = true, p, "PATH"
		return info
	}
	if dataDir != "" {
		path := ManagedPath(dataDir)
		if VerifyCached(path) == nil {
			info.Installed, info.Path, info.Source = true, path, "gestionado"
			return info
		}
	}
	if !info.CanInstall {
		info.Error = fmt.Sprintf("cloudflared gestionado no disponible para %s/%s: instala cloudflared y dejalo en el PATH o define CLOUDFLARED_BIN", runtime.GOOS, runtime.GOARCH)
	}
	return info
}

var reVersion = regexp.MustCompile(`cloudflared version ([0-9][^\s]*)`)

// Version ejecuta `cloudflared --version` con timeout y salida
// acotada, y devuelve solo el numero de version.
func Version(ctx context.Context, path string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--version")
	var buf bytes.Buffer
	cmd.Stdout = &limitedWriter{w: &buf, max: 4096}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("cloudflared --version fallo: %w", err)
	}
	if m := reVersion.FindStringSubmatch(buf.String()); m != nil {
		return m[1], nil
	}
	primera := strings.TrimSpace(strings.SplitN(buf.String(), "\n", 2)[0])
	if primera == "" {
		return "", fmt.Errorf("cloudflared --version no devolvio version")
	}
	if len(primera) > 80 {
		primera = primera[:80]
	}
	return primera, nil
}

type limitedWriter struct {
	w   *bytes.Buffer
	max int
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if resto := l.max - l.w.Len(); resto > 0 {
		if len(p) > resto {
			l.w.Write(p[:resto])
		} else {
			l.w.Write(p)
		}
	}
	return len(p), nil
}

// Install deja cloudflared listo: si ya esta instalado (configurado,
// PATH o gestionado) no descarga nada; si falta, descarga la copia
// gestionada oficial verificada por SHA-256. Con CLOUDFLARED_BIN
// invalido falla claro en vez de ignorar la configuracion.
func Install(ctx context.Context, configured, dataDir string) (Info, error) {
	info := Detect(configured, dataDir)
	if info.Installed {
		if v, err := Version(ctx, info.Path); err == nil {
			info.Version = v
		}
		return info, nil
	}
	if info.Error != "" && configured != "" {
		return info, fmt.Errorf("%s", info.Error)
	}
	path, err := Resolve(ctx, configured, dataDir)
	if err != nil {
		return info, err
	}
	info = Detect(configured, dataDir)
	if !info.Installed {
		info.Installed, info.Path, info.Source = true, path, "gestionado"
	}
	if v, err := Version(ctx, info.Path); err == nil {
		info.Version = v
	}
	return info, nil
}
