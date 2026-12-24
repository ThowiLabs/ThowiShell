package main

// Instalador Windows: servicio SCM real con golang.org/x/sys/windows/svc,
// sin dependencias nuevas. El mismo binario responde al SCM cuando lo
// arranca el servicio (maybeRunAsService).

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/mgr"
)

func binaryName() string { return "thowishell.exe" }

// La cuenta virtual lleva el nombre exacto del servicio
// (thowishell), no el nombre visible ThowiShell.
const windowsServiceAccount = `NT SERVICE\` + serviceName

type windowsServiceHandler struct{ args []string }

func (h windowsServiceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- runCtx(ctx, h.args) }()
	changes <- svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	for {
		select {
		case err := <-done:
			if err != nil {
				return true, 1
			}
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				changes <- req.CurrentStatus
			case svc.Stop, svc.Shutdown:
				changes <- svc.Status{State: svc.StopPending}
				cancel()
				<-done
				return false, 0
			}
		}
	}
}

// maybeRunAsService: si el SCM nos arranco, correr como servicio.
func maybeRunAsService(args []string) (bool, error) {
	isSvc, err := svc.IsWindowsService()
	if err != nil || !isSvc {
		return false, err
	}
	return true, svc.Run(serviceName, windowsServiceHandler{args: args})
}

func windowsBaseDir(prefix string) string {
	if prefix != "" {
		return filepath.Join(prefix, "Program Files", "ThowiShell")
	}
	pf := os.Getenv("ProgramFiles")
	if pf == "" {
		pf = `C:\Program Files`
	}
	return filepath.Join(pf, "ThowiShell")
}

func isElevated() bool {
	token, err := windows.OpenCurrentProcessToken()
	if err != nil {
		return false
	}
	defer token.Close()
	return token.IsElevated()
}

func runInstallCommand(args []string) error {
	opts, err := parseInstallArgs(args)
	if err != nil {
		return err
	}
	exe, _ := os.Executable()
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	base := windowsBaseDir(opts.Prefix)
	in := &installer{
		opts: opts, manager: "windows", exePath: exe,
		out: os.Stdout, in: os.Stdin, baseDir: base,
	}
	if opts.DryRun {
		in.printPlan()
		fmt.Println("(dry-run: no se toco nada)")
		return nil
	}
	if opts.Prefix == "" && !isElevated() {
		return fmt.Errorf("instalar/eliminar el servicio requiere administrador: abre PowerShell como administrador y repite: .\\thowishell.exe %s",
			strings.Join(args, " "))
	}
	real := opts.Prefix == ""
	if real {
		binPath := filepath.Join(base, binaryName())
		svcArgs := []string{"--env", filepath.Join(base, ".env"),
			"--data-dir", filepath.Join(base, "data")}
		in.svcEnable = func() error { return windowsServiceCreate(binPath, svcArgs) }
		in.svcStart = func() error { return windowsServiceControl("start") }
		in.svcStop = func() error { return windowsServiceControl("stop") }
		in.svcDelete = windowsServiceDelete
		in.chown = func(path string) error { return restrictACL(path, "M") }
		in.chownBase = func(path string) error { return restrictACL(path, "RX") }
		in.healthOK = func(port int) bool {
			client := &http.Client{Timeout: time.Second}
			for i := 0; i < 10; i++ {
				resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/login", port))
				if err == nil {
					resp.Body.Close()
					if resp.StatusCode == http.StatusOK {
						return true
					}
				}
				time.Sleep(500 * time.Millisecond)
			}
			return false
		}
	}
	if opts.Install {
		return in.doInstall()
	}
	return in.doRemove()
}

// restrictACL deja el archivo/carpeta solo para Administradores (SID,
// el nombre va localizado: en Windows en espanol es Administradores),
// SYSTEM y la cuenta virtual del servicio (por SID derivado,
// ver windowsServiceSID) con el permiso dado
// (M en data/.env, RX en base/binario: TS-21). icacls por ruta
// absoluta, nunca PATH/cwd.
func restrictACL(path, perm string) error {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cmd := exec.Command(filepath.Join(sysRoot, "System32", "icacls.exe"), path, "/inheritance:r",
		"/grant:r", "*S-1-5-32-544:F", "*S-1-5-18:F", "*"+windowsServiceSID(serviceName)+":"+perm)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

func windowsServiceCreate(binPath string, args []string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	cfg := mgr.Config{
		DisplayName:      "ThowiShell",
		Description:      "ThowiShell (terminal web y servidor MCP)",
		StartType:        mgr.StartAutomatic,
		ServiceStartName: windowsServiceAccount,
	}
	if s, err := m.OpenService(serviceName); err == nil {
		defer s.Close()
		return s.UpdateConfig(cfg)
	}
	s, err := m.CreateService(serviceName, binPath, cfg, args...)
	if err != nil {
		return err
	}
	return s.Close()
}

func windowsServiceControl(action string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		if action == "stop" {
			return nil // no existe: nada que detener
		}
		return err
	}
	defer s.Close()
	if action == "start" {
		status, err := s.Query()
		if err == nil && status.State == svc.Running {
			return nil
		}
		return s.Start()
	}
	_, err = s.Control(svc.Stop)
	if err != nil {
		return nil // ya detenido
	}
	for i := 0; i < 20; i++ {
		status, err := s.Query()
		if err != nil || status.State == svc.Stopped {
			return nil
		}
		time.Sleep(250 * time.Millisecond)
	}
	return nil
}

func windowsServiceDelete() error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	s, err := m.OpenService(serviceName)
	if err != nil {
		return nil
	}
	defer s.Close()
	return s.Delete()
}
