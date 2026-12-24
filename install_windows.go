package main

// Instalador Windows: servicio SCM real con golang.org/x/sys/windows/svc,
// sin dependencias nuevas. El mismo binario responde al SCM cuando lo
// arranca el servicio (maybeRunAsService).

import (
	"context"
	"fmt"
	"log"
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

type windowsServiceHandler struct{ args []string }

func (h windowsServiceHandler) Execute(_ []string, requests <-chan svc.ChangeRequest, changes chan<- svc.Status) (bool, uint32) {
	changes <- svc.Status{State: svc.StartPending}
	// El SCM arranca con cwd C:\\Windows\\System32: sin esto, todo
	// lo relativo (.env, data) se resolveria ahi y no junto al
	// exe instalado. Log a data/thowishell.log para que el
	// instalador pueda mostrar la causa si no arranca.
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		_ = os.Chdir(dir)
		_ = os.MkdirAll(filepath.Join(dir, "data"), 0o700)
		if lf, err := os.OpenFile(filepath.Join(dir, "data", "thowishell.log"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600); err == nil {
			defer lf.Close()
			log.SetOutput(lf)
		}
	}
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
		in.chown = restrictACL
		in.chownBase = restrictACL
		in.healthOK = func(port int) bool {
			client := &http.Client{Timeout: time.Second}
			for i := 0; i < 30; i++ {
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

// restrictACL deja el archivo/carpeta solo para Administradores y
// SYSTEM (LocalSystem, la cuenta del servicio), por SID: los
// nombres van localizados (en Windows en espanol Administradores
// no es Administrators). icacls por ruta absoluta, nunca PATH/cwd.
func restrictACL(path string) error {
	sysRoot := os.Getenv("SystemRoot")
	if sysRoot == "" {
		sysRoot = `C:\Windows`
	}
	cmd := exec.Command(filepath.Join(sysRoot, "System32", "icacls.exe"), path, "/inheritance:r",
		"/grant:r", "*S-1-5-32-544:F", "*S-1-5-18:F")
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	return cmd.Run()
}

// windowsServiceCreate registra el servicio como ThowiLabs-MCP:
// si ya existe se detiene, se borra y se recrea. UpdateConfig con
// una Config parcial pasa ServiceType/ErrorControl a cero a
// ChangeServiceConfig y Windows responde ERROR_INVALID_PARAMETER
// ("El parametro no es correcto") al reinstalar. CreateService
// entrecomilla la ruta con espacios (Program Files) y los args
// absolutos --env/--data-dir evitan depender del cwd System32.
func windowsServiceCreate(binPath string, args []string) error {
	m, err := mgr.Connect()
	if err != nil {
		return err
	}
	defer m.Disconnect()
	if old, err := m.OpenService(serviceName); err == nil {
		_, _ = old.Control(svc.Stop)
		for i := 0; i < 40; i++ {
			status, qerr := old.Query()
			if qerr != nil || status.State == svc.Stopped {
				break
			}
			time.Sleep(250 * time.Millisecond)
		}
		_ = old.SetRecoveryActions(nil, 0)
		if err := old.Delete(); err != nil {
			old.Close()
			return fmt.Errorf("borrar servicio anterior: %w", err)
		}
		old.Close()
		if err := waitWindowsServiceDeleted(m); err != nil {
			return err
		}
	}
	cfg := mgr.Config{
		DisplayName:      "ThowiShell",
		Description:      "ThowiShell (terminal web y servidor MCP)",
		StartType:        mgr.StartAutomatic,
		DelayedAutoStart: true,
		Dependencies:     windowsServiceDependencies,
		ErrorControl:     mgr.ErrorNormal,
		ServiceStartName: windowsServiceAccount,
	}
	s, err := m.CreateService(serviceName, binPath, cfg, args...)
	if err != nil {
		return err
	}
	defer s.Close()
	_ = s.SetRecoveryActions([]mgr.RecoveryAction{
		{Type: mgr.ServiceRestart, Delay: 2 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 5 * time.Second},
		{Type: mgr.ServiceRestart, Delay: 15 * time.Second},
	}, 3600)
	return nil
}

// waitWindowsServiceDeleted espera a que el SCM suelte el registro
// marcado para borrar; recrear antes da ERROR_SERVICE_MARKED_FOR_DELETE.
func waitWindowsServiceDeleted(m *mgr.Mgr) error {
	for i := 0; i < 40; i++ {
		s, err := m.OpenService(serviceName)
		if err != nil {
			return nil
		}
		s.Close()
		time.Sleep(250 * time.Millisecond)
	}
	return fmt.Errorf("el servicio anterior sigue marcado para borrar; espera unos segundos y repite --install")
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
	_ = s.SetRecoveryActions(nil, 0)
	if err := s.Delete(); err != nil {
		s.Close()
		return err
	}
	s.Close()
	return waitWindowsServiceDeleted(m)
}
